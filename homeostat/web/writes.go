// The writes (POST). Every handler here is reached only through
// Web.write, so it holds a verified Human from a same-origin request
// (invariant 2). Purpose goes through Store.Decree or Store.Decide;
// readings and "done" taps through the engine, which witnesses them.
// Nothing here appends as the system.
package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/model"
)

// decide answers a proposal: approve, reject or defer (Later).
func (w *Web) decide(rw http.ResponseWriter, r *http.Request, who authz.Human) {
	id := r.PathValue("id")
	choice := r.PostForm.Get("choice")
	switch choice {
	case "approve", "reject", "defer":
	default:
		w.fail(rw, r, http.StatusBadRequest, "Choose approve, reject or later.")
		return
	}
	note := strings.TrimSpace(r.PostForm.Get("note"))
	if choice == "approve" {
		if why := w.approvalBreaksInvariant5(r, id); why != "" {
			w.fail(rw, r, http.StatusConflict, "Not approved: "+why)
			return
		}
	}
	if _, err := w.o.Store.Decide(r.Context(), who, id, choice, note); err != nil {
		status := http.StatusConflict
		if strings.Contains(err.Error(), "no proposal") {
			status = http.StatusNotFound
		}
		w.fail(rw, r, status, plain(err))
		return
	}
	c, _, err := w.cardData(r, id)
	if err != nil {
		w.done(rw, r, "/decisions", "", nil)
		return
	}
	w.done(rw, r, "/decisions", "card", c)
}

// liveLoop is the loop a write names, or a refusal already sent.
func (w *Web) liveLoop(rw http.ResponseWriter, r *http.Request) (model.Loop, model.State, bool) {
	id := model.LoopID(r.PathValue("id"))
	st, err := w.o.Store.State(r.Context())
	if err != nil {
		w.fail(rw, r, http.StatusInternalServerError, "The ledger could not be read: "+plain(err))
		return model.Loop{}, st, false
	}
	l, ok := st.Loops[id]
	if !ok || l.Retired {
		w.fail(rw, r, http.StatusNotFound, fmt.Sprintf("There is no live loop %s.", id))
		return model.Loop{}, st, false
	}
	return l, st, true
}

// afterLoop answers a loop write: its Vitals row for app.js, else back.
func (w *Web) afterLoop(rw http.ResponseWriter, r *http.Request, id model.LoopID) {
	if v, ok := w.vital(r, id); ok {
		row := rowOf(v, w.now())
		row.Back = back(r, row.Back)
		w.done(rw, r, "/loops/"+string(id), "row", row)
		return
	}
	w.done(rw, r, "/", "", nil)
}

// report stores a reading of a self-report loop.
func (w *Web) report(rw http.ResponseWriter, r *http.Request, who authz.Human) {
	l, _, ok := w.liveLoop(rw, r)
	if !ok {
		return
	}
	s := strings.TrimSpace(strings.ReplaceAll(r.PostForm.Get("value"), ",", "."))
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		w.fail(rw, r, http.StatusBadRequest, fmt.Sprintf("%q is not a number.", r.PostForm.Get("value")))
		return
	}
	reset := r.PostForm.Get("reset") != ""
	if err := w.o.Engine.Report(r.Context(), who, l.ID, v, reset, w.o.Now()); err != nil {
		w.fail(rw, r, http.StatusBadRequest, plain(err))
		return
	}
	w.afterLoop(rw, r, l.ID)
}

// loopDoneWrite: "done" on a self-report loop is a reading at the
// sensor's done_value (default 0) from which a linear drift counts —
// the same reading the engine stores for a "done" on an act.
func (w *Web) loopDoneWrite(rw http.ResponseWriter, r *http.Request, who authz.Human) {
	l, _, ok := w.liveLoop(rw, r)
	if !ok {
		return
	}
	v, err := engine.DoneValue(l)
	if err != nil {
		w.fail(rw, r, http.StatusBadRequest, fmt.Sprintf("Loop %s: its sensor's done_value %q is not a number.", l.ID, l.Sensor.Params["done_value"]))
		return
	}
	if err := w.o.Engine.Report(r.Context(), who, l.ID, v, true, w.o.Now()); err != nil {
		w.fail(rw, r, http.StatusBadRequest, plain(err))
		return
	}
	w.afterLoop(rw, r, l.ID)
}

// flag sets loop.paused or loop.shadow. The form's "on" says which way
// (1 or 0); without it the flag flips.
func (w *Web) flag(typ string) writeFunc {
	return func(rw http.ResponseWriter, r *http.Request, who authz.Human) {
		l, st, ok := w.liveLoop(rw, r)
		if !ok {
			return
		}
		cur := l.Paused
		if typ == model.EvLoopShadow {
			cur = l.Shadow
		}
		on := !cur
		switch r.PostForm.Get("on") {
		case "1", "true", "on":
			on = true
		case "0", "false", "off":
			on = false
		}
		if typ == model.EvLoopShadow && !on {
			if why := w.cannotGoLive(r, l, st); why != "" {
				w.fail(rw, r, http.StatusConflict, why)
				return
			}
		}
		if _, err := w.o.Store.Decree(r.Context(), who, model.Event{
			At: w.o.Now(), Type: typ, Loop: l.ID, Payload: model.MustPayload(model.Flag{On: on}),
		}); err != nil {
			w.fail(rw, r, http.StatusConflict, plain(err))
			return
		}
		w.afterLoop(rw, r, l.ID)
	}
}

// cannotGoLive is invariant 5 at the one control a person uses to take
// a loop out of shadow: no working sensor, no live loop. It also asks
// that the loop has been observed at all, so the owner has seen what
// it would do (invariant 9).
func (w *Web) cannotGoLive(r *http.Request, l model.Loop, st model.State) string {
	if len(w.o.Kinds.Sensors) > 0 && !slices.Contains(names(w.o.Kinds.Sensors), l.Sensor.Kind) {
		return fmt.Sprintf("%s stays in shadow: its sensor kind %q is not built into this server.", l.ID, l.Sensor.Kind)
	}
	if st.Runtime[l.ID].SensorFailing {
		return fmt.Sprintf("%s stays in shadow: its sensor is failing (invariant 5: no sensor, no loop).", l.ID)
	}
	if _, seen, err := w.o.Store.Last(r.Context(), l.ID); err != nil || !seen {
		return fmt.Sprintf("%s stays in shadow: it has never been observed, so there is nothing to show of what it would do.", l.ID)
	}
	return ""
}

// approvalBreaksInvariant5 holds a proposal to the rule the shadow
// control is held to: an approval must not take a loop with no working
// sensor out of shadow either.
func (w *Web) approvalBreaksInvariant5(r *http.Request, id string) string {
	st, err := w.o.Store.State(r.Context())
	if err != nil {
		return ""
	}
	for _, ef := range st.Proposals[id].Effect {
		var f model.Flag
		if ef.Type != model.EvLoopShadow || json.Unmarshal(ef.Payload, &f) != nil || f.On {
			continue
		}
		if l, ok := st.Loops[ef.Loop]; ok && !l.Retired && l.Shadow {
			if why := w.cannotGoLive(r, l, st); why != "" {
				return why
			}
		}
	}
	return ""
}

func (w *Web) retire(rw http.ResponseWriter, r *http.Request, who authz.Human) {
	l, _, ok := w.liveLoop(rw, r)
	if !ok {
		return
	}
	if _, err := w.o.Store.Decree(r.Context(), who, model.Event{At: w.o.Now(), Type: model.EvLoopRetired, Loop: l.ID}); err != nil {
		w.fail(rw, r, http.StatusConflict, plain(err))
		return
	}
	// The row is gone; whoever asked goes back to Vitals.
	http.Redirect(rw, r, "/", http.StatusSeeOther)
}

// setLoop is the escape hatch: a whole loop spec as JSON, validated,
// decreed as one loop.set. Errors come back in plain words with the
// text the owner typed.
func (w *Web) setLoop(rw http.ResponseWriter, r *http.Request, who authz.Human) {
	text := r.PostForm.Get("spec")
	l, errs := w.parseSpec(r, text)
	if len(errs) == 0 {
		if _, err := w.o.Store.Decree(r.Context(), who, model.Event{At: w.o.Now(), Type: model.EvLoopSet, Loop: l.ID, Payload: model.MustPayload(l)}); err != nil {
			errs = splitErr(err)
		}
	}
	if len(errs) > 0 {
		if htmx(r) {
			http.Error(rw, strings.Join(errs, "\n"), http.StatusUnprocessableEntity)
			return
		}
		w.page(rw, r, http.StatusUnprocessableEntity, "spec", specPage{Chrome: w.chrome(r, "Write a loop"), Spec: text, Errors: errs})
		return
	}
	http.Redirect(rw, r, "/loops/"+string(l.ID), http.StatusSeeOther)
}

// parseSpec decodes strictly (a misspelt field is an error, not a
// silently dropped grant) and checks what the store cannot know: that
// the kinds are built in and the secrets mounted (invariant 4).
func (w *Web) parseSpec(r *http.Request, text string) (model.Loop, []string) {
	var l model.Loop
	if strings.TrimSpace(text) == "" {
		return l, []string{"The spec is empty."}
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		var se *json.SyntaxError
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return l, []string{"The spec ends early: a closing brace, bracket or quote is missing."}
		}
		if errors.As(err, &se) {
			line := 1 + bytes.Count([]byte(text[:min(int(se.Offset), len(text))]), []byte("\n"))
			return l, []string{fmt.Sprintf("Not valid JSON near line %d: %s.", line, se.Error())}
		}
		return l, []string{"The spec could not be read: " + strings.TrimPrefix(err.Error(), "json: ") + "."}
	}
	if strings.TrimSpace(text[dec.InputOffset():]) != "" {
		return l, []string{"There is text after the spec's closing brace."}
	}
	errs := splitErr(l.Validate())
	if k := names(w.o.Kinds.Sensors); len(k) > 0 && l.Sensor.Kind != "" && !slices.Contains(k, l.Sensor.Kind) {
		errs = append(errs, fmt.Sprintf("Sensor kind %q is not built in; this server has %s.", l.Sensor.Kind, strings.Join(k, ", ")))
	}
	for i, g := range l.Grants {
		if k := names(w.o.Kinds.Effectors); len(k) > 0 && g.Effector != "" && !slices.Contains(k, g.Effector) {
			errs = append(errs, fmt.Sprintf("Grant %d: effector %q is not built in; this server has %s.", i+1, g.Effector, strings.Join(k, ", ")))
		}
	}
	if w.o.Secrets != nil {
		names := w.o.Secrets.Names()
		check := func(where, s string) {
			if s != "" && !slices.Contains(names, s) {
				errs = append(errs, fmt.Sprintf("%s: secret %q is not mounted; a credential is mounted by a manifest in git, not here.", where, s))
			}
		}
		check("Sensor", l.Sensor.Params["secret"])
		for i, g := range l.Grants {
			check(fmt.Sprintf("Grant %d", i+1), g.Params["secret"])
		}
	}
	return l, errs
}

// splitErr turns an errors.Join into one sentence per line.
func splitErr(err error) []string {
	if err == nil {
		return nil
	}
	var out []string
	for _, s := range strings.Split(err.Error(), "\n") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, plain(errString(s)))
		}
	}
	return out
}

// values states one value (text) or withdraws one (withdraw=seq).
func (w *Web) values(rw http.ResponseWriter, r *http.Request, who authz.Human) {
	var ev model.Event
	if s := r.PostForm.Get("withdraw"); s != "" {
		seq, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			w.fail(rw, r, http.StatusBadRequest, "Which value? The form named none.")
			return
		}
		ev = model.Event{Type: model.EvValueWithdrawn, Payload: model.MustPayload(model.Ref{Seq: seq})}
	} else {
		text := strings.TrimSpace(r.PostForm.Get("text"))
		if text == "" {
			w.fail(rw, r, http.StatusBadRequest, "Write the value first: it is empty.")
			return
		}
		ev = model.Event{Type: model.EvValueStated, Payload: model.MustPayload(model.Text{Text: text})}
	}
	ev.At = w.o.Now()
	if _, err := w.o.Store.Decree(r.Context(), who, ev); err != nil {
		w.fail(rw, r, http.StatusConflict, plain(err))
		return
	}
	st, err := w.o.Store.State(r.Context())
	if err != nil {
		w.done(rw, r, "/integrity#values", "", nil)
		return
	}
	var vs []ValueView
	for i := len(st.Values) - 1; i >= 0; i-- {
		v := st.Values[i]
		vs = append(vs, ValueView{Seq: v.Seq, At: v.At.In(w.o.Location), Text: v.Text})
	}
	w.done(rw, r, "/integrity#values", "values", vs)
}

// actOutcome is the ntfy buttons: a short text body, always, since the
// phone app shows it as is.
func (w *Web) actOutcome(result string) writeFunc {
	return func(rw http.ResponseWriter, r *http.Request, who authz.Human) {
		act, err := strconv.ParseInt(r.PathValue("act"), 10, 64)
		if err != nil || act <= 0 {
			http.Error(rw, "No such act.", http.StatusNotFound)
			return
		}
		if err := w.o.Engine.Outcome(r.Context(), who, act, result, w.o.Now()); err != nil {
			status := http.StatusConflict
			if strings.Contains(err.Error(), "no act") {
				status = http.StatusNotFound
			}
			http.Error(rw, plain(err), status)
			return
		}
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if result == model.Done {
			fmt.Fprintf(rw, "Done: act %d recorded, by %s.\n", act, who.Name())
		} else {
			fmt.Fprintf(rw, "Snoozed: act %d recorded, by %s.\n", act, who.Name())
		}
	}
}
