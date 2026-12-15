// The health metrics of the "internal" kind: how the homeostat's own
// loops behave, each one number read from the ledger, so that a system
// failing at its job is a loop in domain self out of its band — shown on
// Vitals and nudging like any other — rather than a log line.
//
// Like the rest of this kind, every number is derived from events
// (invariant 1). Engine semantics are not re-implemented here: a
// metric reads what the tick already wrote (band events, acts,
// outcomes, escalations), never re-judges a band.
package self

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

// The health metrics.
const (
	// Flapping counts loops that left their band more than "max" times
	// in the window: a band too tight, or a hysteresis too small.
	Flapping = "flapping"
	// Chronic counts loops out of band for longer than the window, now,
	// although the system acted (live, not shadow) in that excursion.
	Chronic = "chronic"
	// Starved counts loops out of band for the whole window without one
	// act while other loops acted: held by the budgets, most likely.
	Starved = "starved"
	// Escalated counts loops escalated now (invariant 10).
	Escalated = "escalated"
	// NudgeResponse is the share of delivered notify acts in the window
	// that a person marked done within a day.
	NudgeResponse = "nudge_response"
)

// defaultWindow is each windowed metric's window when the binding
// names none.
var defaultWindow = map[string]time.Duration{
	Flapping:      7 * 24 * time.Hour,
	Chronic:       7 * 24 * time.Hour,
	Starved:       2 * 24 * time.Hour,
	NudgeResponse: 14 * 24 * time.Hour,
}

// defaultMax is how many exits from band a flapping window tolerates.
const defaultMax = 3

// answerWithin is how soon a "done" must follow a nudge to count as
// its answer.
const answerWithin = 24 * time.Hour

var bandTypes = []string{model.EvBandOut, model.EvBandBreach, model.EvBandIn}

func (s *Sensor) health(ctx context.Context, m string, p map[string]string, now time.Time) (float64, error) {
	w := defaultWindow[m]
	if v := p["window"]; v != "" && m != Escalated {
		d, err := model.ParseDuration(v)
		if err != nil || d <= 0 {
			return 0, fmt.Errorf("window %q: want a positive duration like \"2d\" or \"7d\"", v)
		}
		w = d.D()
	}
	since := now.Add(-w)
	if m == NudgeResponse {
		return s.nudgeResponse(ctx, since, now)
	}
	st, err := s.store.State(ctx)
	if err != nil {
		return 0, err
	}
	switch m {
	case Escalated:
		n := 0
		for _, id := range live(st) {
			if st.Runtime[id].Escalated {
				n++
			}
		}
		return float64(n), nil
	case Flapping:
		tolerated := defaultMax
		if v := p["max"]; v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return 0, fmt.Errorf("max %q: want a whole number >= 0", v)
			}
			tolerated = n
		}
		return s.flapping(ctx, st, since, tolerated)
	case Chronic:
		return s.chronic(ctx, st, since)
	}
	return s.starved(ctx, st, since, w)
}

// live is the loops not retired, sorted.
func live(st model.State) []model.LoopID {
	var ids []model.LoopID
	for id, l := range st.Loops {
		if !l.Retired {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func out(rt model.Runtime) bool { return rt.State == model.Out || rt.State == model.Breach }

// flapping counts exits: a band.out or band.breach whose loop's previous
// band event was a band.in (or that is its first). Breach back to out is
// the same excursion, not a second exit.
func (s *Sensor) flapping(ctx context.Context, st model.State, since time.Time, tolerated int) (float64, error) {
	evs, err := s.store.Events(ctx, model.EventFilter{Types: bandTypes, Since: since})
	if err != nil {
		return 0, err
	}
	byLoop := map[model.LoopID][]model.Event{}
	for _, e := range evs {
		byLoop[e.Loop] = append(byLoop[e.Loop], e)
	}
	n := 0
	for _, id := range live(st) {
		es := byLoop[id]
		if len(es) == 0 {
			continue
		}
		before, err := s.store.Events(ctx, model.EventFilter{Loop: id, Types: bandTypes, BeforeSeq: es[0].Seq, Desc: true, Limit: 1})
		if err != nil {
			return 0, err
		}
		wasIn := len(before) == 0 || before[0].Type == model.EvBandIn
		exits := 0
		for _, e := range es {
			if e.Type != model.EvBandIn && wasIn {
				exits++
			}
			wasIn = e.Type == model.EvBandIn
		}
		if exits > tolerated {
			n++
		}
	}
	return float64(n), nil
}

// excursion is the event that began a loop's current excursion: the
// first exit after its last band.in. ok is false when the ledger has
// none (a loop that was revived out of band).
func (s *Sensor) excursion(ctx context.Context, id model.LoopID) (model.Event, bool, error) {
	in, err := s.store.Events(ctx, model.EventFilter{Loop: id, Types: []string{model.EvBandIn}, Desc: true, Limit: 1})
	if err != nil {
		return model.Event{}, false, err
	}
	var after int64
	if len(in) > 0 {
		after = in[0].Seq
	}
	exit, err := s.store.Events(ctx, model.EventFilter{Loop: id, Types: []string{model.EvBandOut, model.EvBandBreach}, AfterSeq: after, Limit: 1})
	if err != nil || len(exit) == 0 {
		return model.Event{}, false, err
	}
	return exit[0], true, nil
}

// acts are a loop's acts (the tell after an act-inform is not one)
// since an event; live only when shadow is false.
func (s *Sensor) acts(ctx context.Context, f model.EventFilter, shadow bool) ([]model.Event, error) {
	f.Types = []string{model.EvActed}
	evs, err := s.store.Events(ctx, f)
	if err != nil {
		return nil, err
	}
	var outs []model.Event
	for _, e := range evs {
		var a model.Acted
		if err := json.Unmarshal(e.Payload, &a); err != nil {
			return nil, fmt.Errorf("event %d: %w", e.Seq, err)
		}
		if !a.Inform && (shadow || !a.Shadow) {
			outs = append(outs, e)
		}
	}
	return outs, nil
}

// chronic: out of band now, the excursion began before the window, and
// at least one live act was taken in it. A shadow act moved nothing, so
// a shadow loop is not failing at regulating; escalation already judges
// one excursion's acts, this one judges its length.
func (s *Sensor) chronic(ctx context.Context, st model.State, since time.Time) (float64, error) {
	n := 0
	for _, id := range live(st) {
		if !out(st.Runtime[id]) {
			continue
		}
		start, ok, err := s.excursion(ctx, id)
		if err != nil {
			return 0, err
		}
		if !ok || start.At.After(since) {
			continue
		}
		as, err := s.acts(ctx, model.EventFilter{Loop: id, AfterSeq: start.Seq}, false)
		if err != nil {
			return 0, err
		}
		if len(as) > 0 {
			n++
		}
	}
	return float64(n), nil
}

// starved: out of band for the whole window, not one act in it (shadow
// acts count: a shadow loop the arbiter admits leaves a would-have),
// while some other loop acted. The ledger does not record why a
// candidate was held, so the loops that are quiet for a known reason
// are left out: escalated (invariant 10), waiting on an act-once
// question, paused, without grants, every grant cooling for longer than
// the window, or bound by context rules that may make it dormant (only
// a tick can tell). What is left was held by the arbiter: the budgets.
func (s *Sensor) starved(ctx context.Context, st model.State, since time.Time, w time.Duration) (float64, error) {
	recent, err := s.acts(ctx, model.EventFilter{Since: since}, true)
	if err != nil {
		return 0, err
	}
	if len(recent) == 0 {
		return 0, nil // nothing acted: a quiet system, not a starved loop
	}
	acted := map[model.LoopID]bool{}
	for _, e := range recent {
		acted[e.Loop] = true
	}
	n := 0
	for _, id := range live(st) {
		l, rt := st.Loops[id], st.Runtime[id]
		if !out(rt) || rt.Escalated || rt.Proposed || l.Paused || acted[id] || !canAct(l, w) {
			continue
		}
		start, ok, err := s.excursion(ctx, id)
		if err != nil {
			return 0, err
		}
		if ok && !start.At.After(since) {
			n++
		}
	}
	return float64(n), nil
}

// canAct is false for a loop the engine may hold for reasons of its
// own design within a window of w.
func canAct(l model.Loop, w time.Duration) bool {
	for _, r := range l.Context {
		if r.Effect == model.Activate || r.Effect == model.Pause {
			return false
		}
	}
	return slices.ContainsFunc(l.Grants, func(g model.Grant) bool { return g.Cooldown.D() < w })
}

// nudgeResponse: of the live notify acts (not the tell after an
// act-inform) delivered in the window, the share marked done within a
// day. An act less than a day old counts only once it is done, so a
// fresh nudge does not read as ignored. With no such act the share is
// 1: no nudge went unanswered.
func (s *Sensor) nudgeResponse(ctx context.Context, since, now time.Time) (float64, error) {
	evs, err := s.store.Events(ctx, model.EventFilter{Types: []string{model.EvActed, model.EvOutcome}, Since: since})
	if err != nil {
		return 0, err
	}
	sent := map[int64]time.Time{}
	delivered, done := map[int64]bool{}, map[int64]bool{}
	for _, e := range evs {
		switch e.Type {
		case model.EvActed:
			var a model.Acted
			if err := json.Unmarshal(e.Payload, &a); err != nil {
				return 0, fmt.Errorf("event %d: %w", e.Seq, err)
			}
			if a.Effector == notify && !a.Shadow && !a.Inform {
				sent[e.Seq] = e.At
			}
		case model.EvOutcome:
			var o model.Outcome
			if err := json.Unmarshal(e.Payload, &o); err != nil {
				return 0, fmt.Errorf("event %d: %w", e.Seq, err)
			}
			at, ok := sent[o.Act]
			switch {
			case !ok:
			case o.Result == model.Delivered:
				delivered[o.Act] = true
			case o.Result == model.Done && e.At.Sub(at) <= answerWithin:
				done[o.Act] = true
			}
		}
	}
	var asked, answered int
	for seq, at := range sent {
		if !delivered[seq] {
			continue
		}
		if done[seq] {
			asked++
			answered++
		} else if now.Sub(at) >= answerWithin {
			asked++
		}
	}
	if asked == 0 {
		return 1, nil
	}
	return float64(answered) / float64(asked), nil
}
