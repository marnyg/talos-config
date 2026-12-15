// Step 7 of a tick: carry out an admitted candidate by its tier, and
// the default wording. A shadow loop's act is recorded and nothing else
// happens (invariant 9). A live act is `acted` first — its seq is the
// act's identity, handed to the effector — then one effector call, then
// an `outcome` saying delivered or failed. A failure is recorded, never
// retried here; it counts toward escalation like any act (invariant 10).
package engine

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/model"
)

const notifyKind = effector.Notify

// actOnce is the proposal kind a propose-tier grant raises.
const actOnce = "act-once"

func acted(ev model.Event) (model.Acted, bool) {
	var a model.Acted
	if ev.Type != model.EvActed || json.Unmarshal(ev.Payload, &a) != nil {
		return a, false
	}
	return a, true
}

func outcome(ev model.Event) (model.Outcome, bool) {
	var o model.Outcome
	if ev.Type != model.EvOutcome || json.Unmarshal(ev.Payload, &o) != nil {
		return o, false
	}
	return o, true
}

// how is what an admitted candidate does.
type how int

const (
	tell    how = iota // send a notification only (remind; ask for a reading)
	propose            // raise one act-once proposal
	inform             // act, then tell
	silent             // act (act-silent; an approved act.once)
)

func howOf(c cand, g model.Grant) how {
	switch {
	case c.pending:
		return silent
	case c.ask || g.Tier == model.Remind:
		return tell
	case g.Tier == model.Propose:
		return propose
	case g.Tier == model.ActInform:
		return inform
	}
	return silent
}

// act carries out c and says whether it consumed the grant's costs:
// only a real act that reached its effector without error does.
func (r *run) act(c cand) (Act, bool, error) {
	l, v, state := r.st.Loops[c.loop], r.view[c.loop], r.st.Runtime[c.loop].State
	g := l.Grants[c.grant]
	h := howOf(c, g)
	call := g
	if h == tell {
		call = r.notifier(g)
	}
	tier := g.Tier
	if c.ask {
		tier = model.Remind
	}
	a := Act{Loop: c.loop, Grant: c.grant, Effector: call.Effector, Tier: tier, Shadow: l.Shadow}
	text := r.text(l, g, v, c.ask)
	rec := model.Acted{Grant: c.grant, Effector: call.Effector, Tier: tier, X: v.x, Urgency: v.urgency}

	if l.Shadow {
		rec.Shadow, rec.Text = true, text
		ev, err := r.emit(model.EvActed, c.loop, rec)
		a.Text, a.Seq = text, ev.Seq
		return a, false, err
	}

	if h == propose {
		p := r.proposal(l, c.grant, v, text)
		_, err := r.emit(model.EvProposed, c.loop, p)
		a.Proposal, a.Text = p.ID, text
		return a, false, err
	}

	req := effector.Request{Loop: l, Grant: call, Estimate: v.est, X: v.x, State: state, Text: text}
	if h == tell || h == inform {
		req.Text = r.word(req)
	}
	rec.Text = req.Text
	seq, res, derr, err := r.do(c.loop, rec, req)
	a.Text, a.Seq, a.Ref = rec.Text, seq, res.Ref
	if derr != nil {
		a.Err = derr.Error()
	}
	if err != nil {
		return a, false, err
	}
	// act-inform: a successful act on an actuating kind is followed by
	// its own tell — an acted event of its own, so the attention it
	// spends is in the ledger — which does not count as a second act.
	if tg := r.notifier(g); h == inform && derr == nil && tg.Effector != g.Effector {
		tell := req
		tell.Grant = tg
		if res.Ref != "" {
			tell.Text = req.Text + " (" + res.Ref + ")"
		}
		irec := rec
		irec.Effector, irec.Inform, irec.Text = tg.Effector, true, tell.Text
		iseq, _, ierr, err := r.do(c.loop, irec, tell)
		a.InformSeq = iseq
		if ierr != nil {
			a.InformErr = ierr.Error()
		}
		if err != nil {
			return a, true, err
		}
	}
	return a, derr == nil, nil
}

// do is one live act: append rec, call the effector with the appended
// seq as the act's identity, append the outcome. derr is the effector's
// error; err is the store's, which stops the tick.
func (r *run) do(loop model.LoopID, rec model.Acted, req effector.Request) (seq int64, res effector.Result, derr, err error) {
	ev, err := r.emit(model.EvActed, loop, rec)
	if err != nil {
		return 0, res, nil, err
	}
	req.Act = ev.Seq
	res, derr = r.e.o.Effectors.Do(r.ctx, req, r.e.o.Secrets)
	o := model.Outcome{Act: ev.Seq, Result: model.Delivered, Ref: res.Ref, Detail: res.Detail}
	if derr != nil {
		o = model.Outcome{Act: ev.Seq, Result: model.Failed, Detail: derr.Error()}
	}
	_, err = r.emit(model.EvOutcome, loop, o)
	return ev.Seq, res, derr, err
}

// notifier is the grant to tell the human with: the grant itself when
// its kind only informs, else the same grant on the notify kind (a
// remind-tier grant may use nothing else).
func (r *run) notifier(g model.Grant) model.Grant {
	if k, ok := r.e.o.Effectors[g.Effector]; ok && !k.Actuates() {
		return g
	}
	g.Effector = notifyKind
	return g
}

// word asks Options.Word, after arbitration; the template stands on
// any failure, so a tick never depends on a model (invariant 12).
func (r *run) word(req effector.Request) string {
	if r.e.o.Word == nil {
		return req.Text
	}
	w, err := r.e.o.Word(r.ctx, req)
	if err != nil || strings.TrimSpace(w) == "" {
		return req.Text
	}
	return w
}

func (r *run) proposal(l model.Loop, g int, v *view, text string) model.Proposal {
	gr := l.Grants[g]
	ev := []model.Fact{
		{Label: "value", Value: num(v.est.Value) + unitSuffix(l.Unit)},
		{Label: "comfort", Value: num(v.band.Comfort)},
		{Label: "viable", Value: num(v.band.Viable)},
		{Label: "x", Value: num(v.x)},
		{Label: "confidence", Value: num(v.est.Confidence)},
	}
	for _, b := range sortedKeys(gr.Cost) {
		ev = append(ev, model.Fact{Label: "cost " + string(b), Value: num(gr.Cost[b])})
	}
	return model.Proposal{
		ID:       r.proposalID(actOnce, l.ID, g),
		Kind:     actOnce,
		Loop:     l.ID,
		Title:    fmt.Sprintf("%s: act once with %s?", l.Title, gr.Effector),
		Why:      text,
		Evidence: ev,
		Effect: []model.Event{{
			Level: model.Purpose, Type: model.EvActOnce, Loop: l.ID,
			Payload: model.MustPayload(model.ActOnce{Grant: g}),
		}},
	}
}

// text is the template wording: grant param "text" with {title}
// {value} {unit} {comfort} {x}, else "<Title>: <value> <unit> (comfort
// <comfort>)". The ask for a reading has its own.
func (r *run) text(l model.Loop, g model.Grant, v *view, ask bool) string {
	if ask {
		return fmt.Sprintf("%s: how is it now? (last reported %s%s, %s)",
			l.Title, num(r.last[l.ID].Value), unitSuffix(l.Unit), r.clock(r.last[l.ID].At))
	}
	comfort := 0.0
	if v.band != nil {
		comfort = v.band.Comfort
	}
	t, ok := g.Params["text"]
	if !ok || t == "" {
		return fmt.Sprintf("%s: %s%s (comfort %s)", l.Title, num(v.est.Value), unitSuffix(l.Unit), num(comfort))
	}
	return strings.NewReplacer(
		"{title}", l.Title, "{value}", num(v.est.Value), "{unit}", l.Unit,
		"{comfort}", num(comfort), "{x}", num(v.x),
	).Replace(t)
}

// num shows a number to two decimals at most.
func num(f float64) string {
	f = math.Round(f*100) / 100
	if f == 0 {
		f = 0 // no "-0"
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func unitSuffix(u string) string {
	if u == "" {
		return ""
	}
	return " " + u
}

func sortedKeys[V any](m map[model.LoopID]V) []model.LoopID {
	ks := make([]model.LoopID, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}
