package model

import (
	"errors"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

func ev(seq int64, typ string, loop LoopID, payload any) Event {
	e := Event{Seq: seq, At: t0.Add(time.Duration(seq) * time.Minute), Level: LevelOf(typ), Type: typ, Loop: loop}
	if payload != nil {
		e.Payload = MustPayload(payload)
	}
	return e
}

func seeded(t *testing.T) State {
	t.Helper()
	s := NewState()
	att := Loop{ID: "attention", Domain: Self, Title: "Nudges today", Budget: true,
		Sensor: SensorBinding{Kind: "internal"}, Band: &Band{Comfort: 5, Viable: 8}}
	for i, l := range []Loop{att, valid()} {
		if err := s.Apply(ev(int64(i+1), EvLoopSet, l.ID, l)); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestNewLoopStartsInShadowAndKeepsItsFlags(t *testing.T) {
	s := seeded(t)
	if !s.Loops["bathroom"].Shadow {
		t.Fatal("a new loop must start in shadow (invariant 9)")
	}
	must(t, s.Apply(ev(3, EvLoopShadow, "bathroom", Flag{On: false})))
	l := valid()
	l.Band.Comfort = 12
	l.Shadow = true // a loop.set must not be able to change the flag
	must(t, s.Apply(ev(4, EvLoopSet, "bathroom", l)))
	if got := s.Loops["bathroom"]; got.Shadow || got.Band.Comfort != 12 {
		t.Fatalf("replacement: %+v", got)
	}
	if s.Seq != 4 {
		t.Errorf("seq %d", s.Seq)
	}
}

func TestRefusals(t *testing.T) {
	bad := valid()
	bad.Band.Viable = bad.Band.Comfort
	orphan := valid()
	orphan.ID = "orphan"
	orphan.Grants[0].Cost = map[LoopID]float64{"money": 1}
	for name, e := range map[string]Event{
		"unknown type":       ev(9, "loop.exploded", "bathroom", nil),
		"wrong level":        {Seq: 9, Type: EvActed, Level: Purpose, Loop: "bathroom", Payload: MustPayload(Acted{})},
		"invalid loop":       ev(9, EvLoopSet, "bathroom", bad),
		"missing budget":     ev(9, EvLoopSet, "orphan", orphan),
		"no such loop":       ev(9, EvLoopShadow, "garage", Flag{}),
		"retire a budget":    ev(9, EvLoopRetired, "attention", nil),
		"untunable":          ev(9, EvTuned, "bathroom", Tuned{Field: "band.comfort", To: 99}),
		"no such proposal":   ev(9, EvDecided, "", Decided{Proposal: "nope", Choice: "approve"}),
		"effect not purpose": ev(9, EvProposed, "", Proposal{ID: "p", Title: "?", Effect: []Event{{Type: EvActed}}}),
		"act.once bad grant": ev(9, EvActOnce, "bathroom", ActOnce{Grant: 4}),
		"act.once while in":  ev(9, EvActOnce, "bathroom", ActOnce{Grant: 0}),
		"outcome result":     ev(9, EvOutcome, "bathroom", Outcome{Act: 1, Result: "sent"}),
		"outcome of nothing": ev(9, EvOutcome, "bathroom", Outcome{Act: 9, Result: Delivered}),
	} {
		s := seeded(t).Clone()
		if err := s.Apply(e); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestExcursionLifecycle(t *testing.T) {
	s := seeded(t)
	must(t, s.Apply(ev(3, EvBandOut, "bathroom", BandChange{X: 0.2})))
	must(t, s.Apply(ev(4, EvActed, "bathroom", Acted{Grant: 0, Shadow: true})))
	must(t, s.Apply(ev(5, EvActed, "bathroom", Acted{Grant: 0})))
	must(t, s.Apply(ev(6, EvOutcome, "bathroom", Outcome{Act: 5, Result: Failed, Detail: "ntfy down"})))
	must(t, s.Apply(ev(7, EvActed, "bathroom", Acted{Grant: 0, Effector: "notify", Inform: true})))
	rt := s.Runtime["bathroom"]
	if rt.State != Out || rt.Acts != 2 || rt.LastAct[0].IsZero() {
		t.Fatalf("after acts: %+v (shadow and failed acts count, an inform does not)", rt)
	}
	must(t, s.Apply(ev(7, EvBandBreach, "bathroom", BandChange{X: 1.1})))
	if s.Runtime["bathroom"].Acts != 2 {
		t.Error("out -> breach is the same excursion")
	}
	p := Proposal{ID: "p1", Kind: "act-once", Title: "Book the cleaner?", Loop: "bathroom",
		Effect: []Event{{Type: EvActOnce, Loop: "bathroom", Payload: MustPayload(ActOnce{Grant: 0})}}}
	must(t, s.Apply(ev(8, EvProposed, "bathroom", p)))
	must(t, s.Apply(ev(9, EvEscalated, "bathroom", Escalated{Acts: 3})))
	if rt := s.Runtime["bathroom"]; !rt.Proposed || !rt.Escalated || s.Proposals["p1"].Status != "open" {
		t.Fatalf("proposed/escalated: %+v", rt)
	}
	must(t, s.Apply(ev(10, EvDecided, "", Decided{Proposal: "p1", Choice: "approve"})))
	must(t, s.Apply(ev(11, EvActOnce, "bathroom", ActOnce{Grant: 0})))
	if rt := s.Runtime["bathroom"]; len(rt.Pending) != 1 {
		t.Fatalf("pending: %+v", rt)
	}
	must(t, s.Apply(ev(12, EvActed, "bathroom", Acted{Grant: 0})))
	if rt := s.Runtime["bathroom"]; len(rt.Pending) != 0 || rt.Acts != 3 {
		t.Fatalf("after the approved act: %+v", rt)
	}
	if s.Apply(ev(13, EvDecided, "", Decided{Proposal: "p1", Choice: "reject"})) == nil {
		t.Error("a decided proposal was decided again")
	}
	must(t, s.Apply(ev(14, EvBandIn, "bathroom", BandChange{X: -0.3})))
	rt = s.Runtime["bathroom"]
	if rt.State != In || rt.Acts != 0 || rt.Escalated || rt.Proposed || rt.LastAct[0].IsZero() {
		t.Fatalf("after recovery: %+v (cooldown memory must survive)", rt)
	}
}

func TestTunedTouchesOnlyTheClosedList(t *testing.T) {
	s := seeded(t)
	must(t, s.Apply(ev(3, EvTuned, "bathroom", Tuned{Field: "drift.rate", From: 1, To: 0.8})))
	must(t, s.Apply(ev(4, EvTuned, "bathroom", Tuned{Field: "grant.effect", Grant: 0, To: 0.4})))
	l := s.Loops["bathroom"]
	if l.Drift.Rate != 0.8 || l.Grants[0].Effect != 0.4 || l.Band.Comfort != 10 {
		t.Fatalf("%+v", l)
	}
}

func TestCloneIsDeep(t *testing.T) {
	s := seeded(t)
	c := s.Clone()
	must(t, c.Apply(ev(3, EvLoopRetired, "bathroom", nil)))
	if s.Loops["bathroom"].Retired {
		t.Error("clone shares state")
	}
	if c.Apply(ev(4, EvLoopRetired, "attention", nil)) != nil {
		t.Error("a budget nothing costs any more should be retirable")
	}
}

func TestValues(t *testing.T) {
	s := NewState()
	must(t, s.Apply(ev(1, EvValueStated, "", Text{Text: "Sleep comes before everything else."})))
	must(t, s.Apply(ev(2, EvValueStated, "", Text{Text: "No nudges after 22:00."})))
	must(t, s.Apply(ev(3, EvValueWithdrawn, "", Ref{Seq: 1})))
	if len(s.Values) != 1 || s.Values[0].Seq != 2 {
		t.Fatalf("%+v", s.Values)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// R3 (Quint FINDING 4): a yes must not outlive its excursion.
func TestActOnceRefusedInBandReadably(t *testing.T) {
	s := seeded(t)
	err := s.Apply(ev(3, EvActOnce, "bathroom", ActOnce{Grant: 0}))
	if !errors.Is(err, ErrInBand) || err.Error() != "bathroom is back in its band; nothing to do" {
		t.Fatalf("err %v", err)
	}
}

// R1: going live is a fresh start; going back into shadow is not.
func TestShadowOffResetsTheExcursionsCount(t *testing.T) {
	s := seeded(t)
	must(t, s.Apply(ev(3, EvBandOut, "bathroom", BandChange{X: 0.2})))
	for i := range 3 {
		must(t, s.Apply(ev(int64(4+i), EvActed, "bathroom", Acted{Grant: 0, Shadow: true})))
	}
	must(t, s.Apply(ev(7, EvEscalated, "bathroom", Escalated{Acts: 3})))
	if rt := s.Runtime["bathroom"]; rt.Acts != 3 || !rt.Escalated {
		t.Fatalf("shadow trace: %+v", rt)
	}
	must(t, s.Apply(ev(8, EvLoopShadow, "bathroom", Flag{On: false})))
	if rt := s.Runtime["bathroom"]; rt.Acts != 0 || rt.Escalated || rt.Proposed || rt.State != Out {
		t.Fatalf("after going live: %+v", rt)
	}
	must(t, s.Apply(ev(9, EvActed, "bathroom", Acted{Grant: 0})))
	must(t, s.Apply(ev(10, EvLoopShadow, "bathroom", Flag{On: true})))
	must(t, s.Apply(ev(11, EvLoopShadow, "bathroom", Flag{On: true})))
	if rt := s.Runtime["bathroom"]; rt.Acts != 1 {
		t.Fatalf("shadow on must not reset: %+v", rt)
	}
}
