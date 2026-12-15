package model

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestExcursionBothDirections(t *testing.T) {
	above := Band{Comfort: 10, Viable: 20}
	below := Band{Comfort: 5000, Viable: 1000}
	for _, c := range []struct {
		b    Band
		v, x float64
	}{
		{above, 10, 0}, {above, 15, 0.5}, {above, 20, 1}, {above, 5, -0.5},
		{below, 5000, 0}, {below, 3000, 0.5}, {below, 1000, 1}, {below, 7000, -0.5},
	} {
		if got := c.b.Excursion(c.v); math.Abs(got-c.x) > 1e-9 {
			t.Errorf("%+v at %g: x = %g, want %g", c.b, c.v, got, c.x)
		}
	}
}

func TestUrgency(t *testing.T) {
	if Urgency(1, -0.2) != 0 || Urgency(1, 0) != 0 {
		t.Error("urgency inside comfort must be 0")
	}
	if got := Urgency(0, 0.5); got != 0.25 {
		t.Errorf("weight 0 means 1: got %g", got)
	}
	if Urgency(2, 1) <= Urgency(2, 0.5)*2 {
		t.Error("urgency must be convex")
	}
}

func TestNextStateHysteresis(t *testing.T) {
	const h = 0.2
	steps := []struct {
		x    float64
		want BandState
	}{
		{-0.5, In}, {-0.1, In}, {0.1, Out}, {-0.1, Out}, // back under the edge but not past hysteresis
		{-0.2, In}, {1.2, Breach}, {-0.05, Out}, {-0.3, In},
	}
	s := BandState("")
	for i, st := range steps {
		s = NextState(s, st.x, h)
		if s != st.want {
			t.Fatalf("step %d (x=%g): %s, want %s", i, st.x, s, st.want)
		}
	}
}

// R2 (Quint FINDING 3): a variable hovering at its viability edge does
// not flap Breach/Out; with h = 0 the edge is sharp as before.
func TestBreachDoesNotFlapAtTheEdge(t *testing.T) {
	for _, c := range []struct {
		h    float64
		xs   []float64
		want []BandState
	}{
		{0.25, []float64{1.0, 0.95, 1.05, 0.76, 1.0, 0.75, 0.9, 1.0},
			[]BandState{Breach, Breach, Breach, Breach, Breach, Out, Out, Breach}},
		{0, []float64{1.0, 0.99, 1.0},
			[]BandState{Breach, Out, Breach}},
		// from breach straight into the in-hysteresis gap is out, then in
		{0.2, []float64{1.5, -0.1, -0.2},
			[]BandState{Breach, Out, In}},
	} {
		s := In
		for i, x := range c.xs {
			s = NextState(s, x, c.h)
			if s != c.want[i] {
				t.Fatalf("h=%g step %d (x=%g): %s, want %s", c.h, i, x, s, c.want[i])
			}
		}
	}
}

func TestDrift(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	last := Observation{At: t0, Value: 0}
	lin := Drift{Kind: Linear, Rate: 1, StaleAfter: Duration(48 * time.Hour)}
	if got := lin.Project(last, t0.Add(36*time.Hour)); math.Abs(got-1.5) > 1e-9 {
		t.Errorf("linear: %g, want 1.5", got)
	}
	if got := (Drift{}).Project(Observation{At: t0, Value: 7}, t0.Add(time.Hour)); got != 7 {
		t.Errorf("hold: %g, want 7", got)
	}
	if got := lin.Confidence(48 * time.Hour); math.Abs(got-0.5) > 1e-9 {
		t.Errorf("confidence at one half-life: %g", got)
	}
	if (Drift{}).Confidence(1000*time.Hour) != 1 {
		t.Error("no stale_after means never stale")
	}
	if e := lin.Estimate(Observation{}, false, t0); e.Known || e.Confidence != 0 {
		t.Errorf("never observed: %+v", e)
	}
}

func TestDurationJSON(t *testing.T) {
	var v struct {
		D Duration `json:"d"`
	}
	if err := json.Unmarshal([]byte(`{"d":"10d"}`), &v); err != nil || v.D.D() != 240*time.Hour {
		t.Fatalf("10d: %v %v", v.D, err)
	}
	b, _ := json.Marshal(v)
	if string(b) != `{"d":"240h0m0s"}` {
		t.Errorf("marshal: %s", b)
	}
	if err := json.Unmarshal([]byte(`{"d":"soon"}`), &v); err == nil {
		t.Error("want an error for a bad duration")
	}
}

func valid() Loop {
	return Loop{
		ID: "bathroom", Domain: Household, Title: "Bathroom cleaned",
		Sensor: SensorBinding{Kind: "self-report"},
		Drift:  Drift{Kind: Linear, Rate: 1},
		Band:   &Band{Comfort: 10, Viable: 20, Hysteresis: 0.2},
		Grants: []Grant{{Effector: "notify", Tier: Remind, Cost: map[LoopID]float64{"attention": 1}}},
	}
}

func TestValidate(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid loop refused: %v", err)
	}
	for name, mut := range map[string]func(*Loop){
		"bad id":          func(l *Loop) { l.ID = "Bath Room" },
		"bad domain":      func(l *Loop) { l.Domain = "garden" },
		"no sensor":       func(l *Loop) { l.Sensor.Kind = "" },
		"flat band":       func(l *Loop) { l.Band.Viable = l.Band.Comfort },
		"hysteresis":      func(l *Loop) { l.Band.Hysteresis = 1 },
		"tier":            func(l *Loop) { l.Grants[0].Tier = "whenever" },
		"grant on signal": func(l *Loop) { l.Band = nil },
		"self context":    func(l *Loop) { l.Context = []ContextRule{{When: Condition{Loop: l.ID, Op: ">"}, Effect: Pause}} },
		"scale factor":    func(l *Loop) { l.Context = []ContextRule{{When: Condition{Loop: "x", Op: ">"}, Effect: Scale}} },
	} {
		l := valid()
		mut(&l)
		if l.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCheckContext(t *testing.T) {
	att := Loop{ID: "attention", Budget: true}
	a := valid()
	if err := CheckContext(map[LoopID]Loop{"bathroom": a, "attention": att}); err != nil {
		t.Fatalf("valid set refused: %v", err)
	}
	if CheckContext(map[LoopID]Loop{"bathroom": a}) == nil {
		t.Error("cost on a missing budget accepted")
	}
	att.Budget = false
	if CheckContext(map[LoopID]Loop{"bathroom": a, "attention": att}) == nil {
		t.Error("cost on a non-budget loop accepted")
	}
	x := Loop{ID: "x", Context: []ContextRule{{When: Condition{Loop: "y", Op: ">"}, Effect: Pause}}}
	y := Loop{ID: "y", Context: []ContextRule{{When: Condition{Loop: "x", Op: ">"}, Effect: Pause}}}
	if CheckContext(map[LoopID]Loop{"x": x, "y": y}) == nil {
		t.Error("cycle accepted")
	}
	y.Context = nil
	if err := CheckContext(map[LoopID]Loop{"x": x, "y": y}); err != nil {
		t.Errorf("chain refused: %v", err)
	}
}

func TestLevelOf(t *testing.T) {
	if LevelOf(EvLoopSet) != Purpose || LevelOf(EvProposed) != Adapt || LevelOf(EvActed) != Regulate || LevelOf("nope") != "" {
		t.Error("levels")
	}
}

func TestDerivedID(t *testing.T) {
	a, b := DerivedID("act-once", "bath", "0", "1"), DerivedID("act-once", "bath", "0", "1")
	if a != b || len(a) != 16 {
		t.Fatalf("%q %q", a, b)
	}
	if DerivedID("a", "bc") == DerivedID("ab", "c") {
		t.Error("parts are not separated")
	}
}
