// Plain words for what the ledger records. The owner reads the system
// through these, so they say what happened in the domain model's terms
// ("in band", "out", "breach", "would have reminded") and never hide a
// number behind a colour.
package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

// hf is fmt.Sprintf into HTML: every argument is escaped unless it is
// already template.HTML. The format is always a constant in this file.
func hf(format string, args ...any) template.HTML {
	esc := make([]any, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case template.HTML:
			esc[i] = string(v)
		case string:
			esc[i] = template.HTMLEscapeString(v)
		case int, int64, float64:
			esc[i] = v
		default:
			esc[i] = template.HTMLEscapeString(fmt.Sprint(v))
		}
	}
	return template.HTML(fmt.Sprintf(format, esc...))
}

// code is an identifier as the owner typed it.
func code(s any) template.HTML { return hf("<code>%s</code>", fmt.Sprint(s)) }

// num is a number without noise: at most two decimals, none trailing.
func num(f float64) string {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return "—"
	}
	return strconv.FormatFloat(math.Round(f*100)/100, 'f', -1, 64)
}

// withUnit is "7 days", "7 %", or "7".
func withUnit(f float64, unit string) string {
	if unit == "" {
		return num(f)
	}
	return num(f) + " " + unit
}

// dur is "1d", "1d 6h", "6h", "30m"; "—" for zero.
func dur(d time.Duration) string {
	if d <= 0 {
		return "—"
	}
	var parts []string
	if days := d / (24 * time.Hour); days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
		d -= days * 24 * time.Hour
	}
	if h := d / time.Hour; h > 0 {
		parts = append(parts, fmt.Sprintf("%dh", h))
		d -= h * time.Hour
	}
	if m := d / time.Minute; m > 0 {
		parts = append(parts, fmt.Sprintf("%dm", m))
		d -= m * time.Minute
	}
	if len(parts) == 0 {
		return d.Round(time.Second).String()
	}
	return strings.Join(parts, " ")
}

// ago is the age of t at now, coarsely: the page is a reload away.
func ago(now, t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t)
	switch {
	case d < 0:
		return "in " + dur(-d)
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}

// notBudget matches the ledger's refusal of a grant that spends a
// budget which does not exist yet (the seed's order: budgets first).
var notBudget = regexp.MustCompile(`costs "([^"]+)", which is not a budget loop`)

// notDecidable says why a proposal can no longer be answered, from the
// status the store named.
func notDecidable(s string) string {
	switch {
	case strings.Contains(s, " is expired"):
		return "This question has expired: the loop is back in its band, or was put in or out of shadow since it was asked, so the yes it asked for is no longer needed."
	case strings.Contains(s, " is approved"):
		return "This question was already answered: it was approved. Nothing changed."
	case strings.Contains(s, " is rejected"):
		return "This question was already answered: it was rejected. Nothing changed."
	}
	return "This question can no longer be answered. Nothing changed."
}

// plain is a store or engine error as the owner should read it: a
// sentence, never the raw chain of a Go error.
func plain(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, model.ErrInBand) {
		// "ledger: laundry is back in its band; nothing to do"
		_, s, _ := strings.Cut(err.Error(), ": ")
		return s + "."
	}
	s := err.Error()
	switch {
	case errors.Is(err, model.ErrNotDecidable):
		return notDecidable(s)
	case strings.Contains(s, "no proposal "):
		return "There is no such question; it may have been removed. Nothing changed."
	}
	if m := notBudget.FindStringSubmatch(s); m != nil {
		return fmt.Sprintf("Not saved: this spends the %s budget, which is not set yet. Approve the budgets first, then this.", m[1])
	}
	for _, p := range []string{"ledger: decree: ", "ledger: decide: ", "ledger: "} {
		s = strings.TrimPrefix(s, p)
	}
	return upper(s) + "."
}

func upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// actorWords says who an event is attributed to, kind first.
func actorWords(a model.Actor) string {
	switch a.Kind {
	case "human":
		return a.Name + " (person)"
	case "system":
		return "system: " + a.Name
	case "model":
		return "model: " + a.Name
	}
	return a.Kind + ": " + a.Name
}

// tierWords is how far a grant may go, as the owner would say it.
func tierWords(t model.Tier) string {
	switch t {
	case model.Remind:
		return "remind"
	case model.Propose:
		return "ask each time"
	case model.ActInform:
		return "act, then tell"
	case model.ActSilent:
		return "act silently"
	}
	return string(t)
}

// actWords is one acted event: what was done, or would have been.
func actWords(a model.Acted) string {
	var did, would string
	switch {
	case a.Inform:
		did, would = "told you about the act via "+a.Effector, "would have told you via "+a.Effector
	case a.Tier == model.Remind:
		did, would = "reminded via "+a.Effector, "would have reminded via "+a.Effector
	case a.Tier == model.Propose:
		did, would = "acted with "+a.Effector+" (approved)", "would have acted with "+a.Effector+" (approved)"
	case a.Tier == model.ActInform:
		did, would = "acted with "+a.Effector+", then told", "would have acted with "+a.Effector+" and told"
	default:
		did, would = "acted silently with "+a.Effector, "would have acted silently with "+a.Effector
	}
	if a.Shadow {
		return would
	}
	return did
}

// resultWords is an outcome's result.
func resultWords(r string) string {
	switch r {
	case model.Delivered:
		return "delivered"
	case model.Failed:
		return "failed"
	case model.Done:
		return "done"
	case model.Snoozed:
		return "snoozed"
	case model.Ignored:
		return "ignored"
	}
	return r
}

func loopTitle(st model.State, id model.LoopID) string {
	if l, ok := st.Loops[id]; ok && l.Title != "" {
		return l.Title
	}
	return string(id)
}

func proposalTitle(st model.State, id string) string {
	if p, ok := st.Proposals[id]; ok {
		return p.Title
	}
	return id
}

// describe is one ledger event in words. Purpose events in a proposal
// use effectWords instead, which also shows what would change.
func describe(ev model.Event, st model.State) template.HTML {
	var (
		flag  model.Flag
		text  model.Text
		ref   model.Ref
		dec   model.Decided
		once  model.ActOnce
		prop  model.Proposal
		tuned model.Tuned
		band  model.BandChange
		act   model.Acted
		out   model.Outcome
		esc   model.Escalated
		met   model.Metered
		loop  model.Loop
	)
	get := func(v any) bool { return json.Unmarshal(ev.Payload, v) == nil }
	id := code(ev.Loop)
	if h, ok := describeAgent(ev); ok {
		return h
	}
	switch ev.Type {
	case model.EvLoopSet:
		if get(&loop) {
			return hf("set loop %s — %s", code(loop.ID), loop.Title)
		}
	case model.EvLoopShadow:
		if get(&flag) {
			if flag.On {
				return hf("put %s in shadow", id)
			}
			return hf("took %s out of shadow: it acts on its grants", id)
		}
	case model.EvLoopPaused:
		if get(&flag) {
			if flag.On {
				return hf("paused %s", id)
			}
			return hf("resumed %s", id)
		}
	case model.EvLoopRetired:
		return hf("retired %s", id)
	case model.EvValueStated:
		if get(&text) {
			return hf("stated a value: “%s”", text.Text)
		}
	case model.EvValueWithdrawn:
		if get(&ref) {
			return hf("withdrew value #%d", ref.Seq)
		}
	case model.EvDecided:
		if get(&dec) {
			verb := map[string]string{"approve": "approved", "reject": "rejected", "defer": "put off"}[dec.Choice]
			if verb == "" {
				verb = dec.Choice
			}
			h := hf("%s “%s”", verb, proposalTitle(st, dec.Proposal))
			if dec.Note != "" {
				h += hf(" — note: %s", dec.Note)
			}
			return h
		}
	case model.EvActOnce:
		if get(&once) {
			return hf("allowed one act on %s with grant %d", id, once.Grant+1)
		}
	case model.EvProposed:
		if get(&prop) {
			return hf("asked: “%s”", prop.Title)
		}
	case model.EvProposalExpired:
		if get(&ref) {
			return hf("question expired: “%s”", proposalTitle(st, ref.ID))
		}
	case model.EvTuned:
		if get(&tuned) {
			return hf("tuned %s on %s: %s → %s (%s)", tuned.Field, id, num(tuned.From), num(tuned.To), tuned.Why)
		}
	case model.EvBandOut, model.EvBandBreach, model.EvBandIn:
		if get(&band) {
			w := map[string]string{model.EvBandOut: "out of its band", model.EvBandBreach: "in breach", model.EvBandIn: "back in its band"}[ev.Type]
			return hf("%s is %s (value %s, x %s)", id, w, num(band.Value), num(band.X))
		}
	case model.EvActed:
		if get(&act) {
			h := hf("%s: %s", id, actWords(act))
			if act.Text != "" {
				h += hf(" — “%s”", act.Text)
			}
			return h
		}
	case model.EvOutcome:
		if get(&out) {
			h := hf("act #%d: %s", out.Act, resultWords(out.Result))
			if out.Ref != "" {
				h += hf(" (%s)", out.Ref)
			}
			if out.Detail != "" {
				h += hf(" — %s", out.Detail)
			}
			return h
		}
	case model.EvEscalated:
		if get(&esc) {
			return hf("%s stopped acting after %d acts: %s", id, esc.Acts, esc.Reason)
		}
	case model.EvSensorFailed:
		if get(&text) {
			return hf("%s: sensor failing — %s", id, text.Text)
		}
	case model.EvSensorOK:
		return hf("%s: sensor reading again", id)
	case model.EvMetered:
		if get(&met) {
			return hf("model call (%s, %s): %d in, %d out tokens, $%s", met.Model, met.Role, met.In, met.Out, num4(met.USD))
		}
	}
	return hf("%s %s", ev.Type, id)
}

// num4 is money: small amounts matter for model calls.
func num4(f float64) string { return strconv.FormatFloat(f, 'f', 4, 64) }

// rawJSON is an event or payload, indented, for the "raw" disclosure.
func rawJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err.Error()
	}
	return string(b)
}
