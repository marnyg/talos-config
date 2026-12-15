package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// ErrInBand is why an act.once is refused for a loop in its band: a
// yes must not outlive the excursion it was given for (Quint FINDING 4).
var ErrInBand = errors.New("back in its band; nothing to do")

// ErrNotDecidable is why a decision is refused for a proposal that is
// no longer open or put off: it was answered, or it expired.
var ErrNotDecidable = errors.New("not open for a decision")

// unstale drops a proposal that was decided or expired from its loop's
// Stale list.
func (s *State) unstale(loop LoopID, id string) {
	rt, ok := s.Runtime[loop]
	if !ok || len(rt.Stale) == 0 {
		return
	}
	if i := slices.Index(rt.Stale, id); i >= 0 {
		rt.Stale = slices.Delete(slices.Clone(rt.Stale), i, i+1)
		if len(rt.Stale) == 0 {
			rt.Stale = nil
		}
		s.Runtime[loop] = rt
	}
}

// NewState is the reduction of an empty ledger.
func NewState() State {
	return State{
		Loops:     map[LoopID]Loop{},
		Runtime:   map[LoopID]Runtime{},
		Proposals: map[string]Proposal{},
	}
}

// Clone is a deep copy.
func (s State) Clone() State {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	out := NewState()
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return out
}

// Apply reduces one event into the state. It is the only place the
// meaning of an event lives: a store replays with it, and validates
// with it before appending (an event Apply refuses is not appended).
//
// On error the state may be half-changed: apply to a Clone and swap.
// Apply does not know who the actor is; that a purpose event comes
// from a human is the store's check (Store.Decree).
func (s *State) Apply(e Event) error {
	lvl := LevelOf(e.Type)
	if lvl == "" {
		return fmt.Errorf("event %q: unknown type", e.Type)
	}
	if e.Level != "" && e.Level != lvl {
		return fmt.Errorf("event %q: level %q, want %q", e.Type, e.Level, lvl)
	}
	get := func(v any) error {
		if len(e.Payload) == 0 {
			return fmt.Errorf("event %q: no payload", e.Type)
		}
		if err := json.Unmarshal(e.Payload, v); err != nil {
			return fmt.Errorf("event %q: payload: %w", e.Type, err)
		}
		return nil
	}
	// loop returns the live loop the event names.
	loop := func() (Loop, error) {
		l, ok := s.Loops[e.Loop]
		if !ok || l.Retired {
			return Loop{}, fmt.Errorf("event %q: no loop %q", e.Type, e.Loop)
		}
		return l, nil
	}

	switch e.Type {
	case EvLoopSet:
		var l Loop
		if err := get(&l); err != nil {
			return err
		}
		if e.Loop != "" && e.Loop != l.ID {
			return fmt.Errorf("loop.set: event names %q, payload %q", e.Loop, l.ID)
		}
		if err := l.Validate(); err != nil {
			return fmt.Errorf("loop.set %s: %w", l.ID, err)
		}
		if old, ok := s.Loops[l.ID]; ok && !old.Retired {
			l.Shadow, l.Paused, l.Retired = old.Shadow, old.Paused, false
		} else {
			// New, or revived: starts in shadow (invariant 9).
			l.Shadow, l.Paused, l.Retired = true, false, false
			s.Runtime[l.ID] = Runtime{State: In, Since: e.At}
		}
		s.Loops[l.ID] = l
		if err := CheckContext(s.Loops); err != nil {
			return err
		}

	case EvLoopShadow, EvLoopPaused:
		l, err := loop()
		if err != nil {
			return err
		}
		var f Flag
		if err := get(&f); err != nil {
			return err
		}
		if e.Type == EvLoopShadow {
			rt := s.Runtime[e.Loop]
			if l.Shadow && !f.On {
				// Going live is a fresh start: what the loop would have
				// done in shadow does not count against it (invariant 9
				// shows it; invariant 10 judges the live loop).
				rt.Acts, rt.Escalated, rt.Proposed = 0, false, false
			}
			if l.Shadow != f.On {
				// A yes asked or given on one side of a shadow change
				// does not cross it: approved acts not yet done are
				// dropped, and undecided act-once questions go stale.
				rt.Pending = nil
				rt.Stale = nil
				for pid, p := range s.Proposals {
					if p.Loop == e.Loop && p.Kind == "act-once" && (p.Status == "open" || p.Status == "deferred") {
						rt.Stale = append(rt.Stale, pid)
					}
				}
				slices.Sort(rt.Stale)
			}
			s.Runtime[e.Loop] = rt
			l.Shadow = f.On
		} else {
			l.Paused = f.On
		}
		s.Loops[e.Loop] = l

	case EvLoopRetired:
		l, err := loop()
		if err != nil {
			return err
		}
		l.Retired = true
		s.Loops[e.Loop] = l
		delete(s.Runtime, e.Loop)
		if err := CheckContext(s.Loops); err != nil {
			return err
		}

	case EvValueStated:
		var t Text
		if err := get(&t); err != nil {
			return err
		}
		if t.Text == "" {
			return fmt.Errorf("value.stated: empty")
		}
		s.Values = append(s.Values, Value{Seq: e.Seq, At: e.At, Text: t.Text})

	case EvValueWithdrawn:
		var r Ref
		if err := get(&r); err != nil {
			return err
		}
		i := slices.IndexFunc(s.Values, func(v Value) bool { return v.Seq == r.Seq })
		if i < 0 {
			return fmt.Errorf("value.withdrawn: no value %d", r.Seq)
		}
		s.Values = slices.Delete(s.Values, i, i+1)

	case EvDecided:
		var d Decided
		if err := get(&d); err != nil {
			return err
		}
		p, ok := s.Proposals[d.Proposal]
		if !ok {
			return fmt.Errorf("decided: no proposal %q", d.Proposal)
		}
		if p.Status != "open" && p.Status != "deferred" {
			return fmt.Errorf("decided: proposal %q is %s: %w", d.Proposal, p.Status, ErrNotDecidable)
		}
		switch d.Choice {
		case "approve":
			p.Status = "approved"
		case "reject":
			p.Status = "rejected"
		case "defer":
			p.Status = "deferred"
		default:
			return fmt.Errorf("decided: choice %q", d.Choice)
		}
		s.Proposals[d.Proposal] = p
		if p.Status != "deferred" {
			s.unstale(p.Loop, d.Proposal)
		}

	case EvActOnce:
		l, err := loop()
		if err != nil {
			return err
		}
		var a ActOnce
		if err := get(&a); err != nil {
			return err
		}
		if a.Grant < 0 || a.Grant >= len(l.Grants) {
			return fmt.Errorf("act.once: loop %s has no grant %d", e.Loop, a.Grant)
		}
		rt := s.Runtime[e.Loop]
		if rt.State == In || rt.State == "" {
			return fmt.Errorf("%s is %w", e.Loop, ErrInBand)
		}
		rt.Pending = append(rt.Pending, a.Grant)
		s.Runtime[e.Loop] = rt

	case EvProposed:
		var p Proposal
		if err := get(&p); err != nil {
			return err
		}
		if p.ID == "" || p.Title == "" {
			return fmt.Errorf("proposed: wants an id and a title")
		}
		if _, dup := s.Proposals[p.ID]; dup {
			return fmt.Errorf("proposed: %q exists", p.ID)
		}
		for i, ef := range p.Effect {
			if LevelOf(ef.Type) != Purpose {
				return fmt.Errorf("proposed: effect[%d] %q is not a purpose event", i, ef.Type)
			}
		}
		p.Status, p.Raised, p.By = "open", e.At, e.Actor
		s.Proposals[p.ID] = p
		if p.Kind == "act-once" && p.Loop != "" {
			if rt, ok := s.Runtime[p.Loop]; ok {
				rt.Proposed = true
				s.Runtime[p.Loop] = rt
			}
		}

	case EvProposalExpired:
		var r Ref
		if err := get(&r); err != nil {
			return err
		}
		p, ok := s.Proposals[r.ID]
		if !ok {
			return fmt.Errorf("proposal.expired: no proposal %q", r.ID)
		}
		if p.Status == "open" || p.Status == "deferred" {
			p.Status = "expired"
			s.Proposals[r.ID] = p
		}
		s.unstale(p.Loop, r.ID)

	case EvTuned:
		l, err := loop()
		if err != nil {
			return err
		}
		var t Tuned
		if err := get(&t); err != nil {
			return err
		}
		// The closed list (invariant 3). Nothing else is tunable.
		switch t.Field {
		case "drift.rate":
			l.Drift.Rate = t.To
		case "grant.effect":
			if t.Grant < 0 || t.Grant >= len(l.Grants) || t.To < 0 {
				return fmt.Errorf("tuned: loop %s grant %d effect %g", e.Loop, t.Grant, t.To)
			}
			l.Grants = slices.Clone(l.Grants)
			l.Grants[t.Grant].Effect = t.To
		default:
			return fmt.Errorf("tuned: field %q is not tunable", t.Field)
		}
		s.Loops[e.Loop] = l

	case EvBandOut, EvBandBreach, EvBandIn:
		if _, err := loop(); err != nil {
			return err
		}
		rt := s.Runtime[e.Loop]
		was := rt.State
		rt.Since = e.At
		switch e.Type {
		case EvBandIn:
			// The excursion is over: everything about it is forgotten.
			rt = Runtime{State: In, Since: e.At, LastAct: rt.LastAct, SensorFailing: rt.SensorFailing}
		case EvBandOut:
			rt.State = Out
		case EvBandBreach:
			rt.State = Breach
		}
		if (was == In || was == "") && rt.State != In {
			rt.Acts = 0
		}
		s.Runtime[e.Loop] = rt

	case EvActed:
		if _, err := loop(); err != nil {
			return err
		}
		var a Acted
		if err := get(&a); err != nil {
			return err
		}
		rt := s.Runtime[e.Loop]
		if rt.LastAct == nil {
			rt.LastAct = map[int]time.Time{}
		}
		rt.LastAct[a.Grant] = e.At
		// Invariant 10: an effector that always fails must escalate, and
		// a shadow loop must show the bounded trace a live one would
		// leave; so every act counts but the tell after an act-inform.
		if !a.Inform {
			rt.Acts++
		}
		if i := slices.Index(rt.Pending, a.Grant); i >= 0 && !a.Shadow {
			rt.Pending = slices.Delete(rt.Pending, i, i+1)
		}
		s.Runtime[e.Loop] = rt

	case EvEscalated:
		if _, err := loop(); err != nil {
			return err
		}
		rt := s.Runtime[e.Loop]
		rt.Escalated = true
		s.Runtime[e.Loop] = rt

	case EvSensorFailed, EvSensorOK:
		if _, err := loop(); err != nil {
			return err
		}
		rt := s.Runtime[e.Loop]
		rt.SensorFailing = e.Type == EvSensorFailed
		s.Runtime[e.Loop] = rt

	case EvOutcome:
		// A fact for readers of the ledger; no state.
		var o Outcome
		if err := get(&o); err != nil {
			return err
		}
		switch o.Result {
		case Delivered, Failed, Done, Snoozed, Ignored:
		default:
			return fmt.Errorf("outcome: result %q: want delivered, failed, done, snoozed or ignored", o.Result)
		}
		if o.Act <= 0 || o.Act > s.Seq {
			return fmt.Errorf("outcome: act %d: not an earlier event", o.Act)
		}

	case EvMetered:
		// A fact for readers of the ledger; no state.

	case EvAgentOnce, EvAgentStarted, EvAgentOpened, EvAgentFailed:
		if err := s.applyAgent(e, get); err != nil {
			return err
		}
	}
	if e.Seq > s.Seq {
		s.Seq = e.Seq
	}
	return nil
}
