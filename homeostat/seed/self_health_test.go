// Tests for the meta-loops: each binding reads through the real
// internal sensor, and a loop that flaps raises the flapping meta-loop
// out of its band through the real engine and ledger.
package seed

import (
	"context"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/ledger"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
	"github.com/marnyg/talos-config/homeostat/sensor/self"
)

var metaLoops = []model.LoopID{"sensors-failing", "flapping", "chronic", "starved"}

func TestSelfHealthBindingsRead(t *testing.T) {
	ls := loops(t, []model.Proposal{selfHealth()})
	s := self.New(open(t), time.UTC)
	s.Now = func() time.Time { return now }
	for _, id := range metaLoops {
		l, ok := ls[id]
		if !ok {
			t.Fatalf("no loop %s", id)
		}
		if l.Domain != model.Self || l.Band == nil || l.Band.Comfort != 0 || len(l.Grants) != 1 {
			t.Errorf("%s: want a self loop with comfort 0 and one grant", id)
		}
		if v, err := s.Read(context.Background(), l.Sensor, nil); err != nil || v != 0 {
			t.Errorf("%s on an empty ledger: %v %v, want 0", id, v, err)
		}
	}
}

// tableSensor reads params["key"]; a binding without one reads 0.
type tableSensor map[string]float64

func (f tableSensor) Read(_ context.Context, b model.SensorBinding, _ model.Secrets) (float64, error) {
	return f[b.Params["key"]], nil
}

func TestFlappingLoopRaisesTheMetaLoop(t *testing.T) {
	ctx := context.Background()
	clock := now
	l, err := ledger.OpenMemory(ledger.WithNow(func() time.Time { return clock }))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := Install(ctx, l, Config{}); err != nil {
		t.Fatal(err)
	}
	owner := authz.ForTest(t, "phone")
	for _, id := range []string{"seed-budgets", "seed-self-health"} {
		if _, err := l.Decide(ctx, owner, id, "approve", ""); err != nil {
			t.Fatal(err)
		}
	}
	door := model.Loop{
		ID: "door", Domain: model.Household, Title: "Door open",
		Sensor: model.SensorBinding{Kind: "fake", Params: map[string]string{"key": "door"}, Every: model.Duration(time.Minute)},
		Band:   &model.Band{Comfort: 0, Viable: 10},
	}
	if _, err := l.Decree(ctx, owner, model.Event{Type: model.EvLoopSet, Loop: door.ID, Payload: model.MustPayload(door)}); err != nil {
		t.Fatal(err)
	}

	vals := tableSensor{}
	internal := self.New(l, time.UTC)
	internal.Now = func() time.Time { return clock }
	// The budgets' http-json binding reads 0 here: this test is about
	// the band, not the network.
	eng := engine.New(engine.Options{Store: l, Sensors: sensor.Registry{"fake": vals, "http-json": vals, self.Kind: internal}})

	state := func(id model.LoopID) model.BandState {
		st, err := l.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st.Runtime[id].State
	}
	// The door opens and shuts every other tick, 20 minutes apart: one
	// exit from its band per 40 minutes. The fourth exit is one more
	// than the meta-loop tolerates in a week.
	exits := 0
	for i := 0; i < 12; i++ {
		if i%2 == 0 {
			vals["door"] = 5
		} else {
			vals["door"] = -1
		}
		// Sense comes before the band step, so the meta-loop counts the
		// exits of earlier ticks: it is out from the tick after the fourth.
		seen := exits
		if _, err := eng.Tick(ctx, clock); err != nil {
			t.Fatal(err)
		}
		if i%2 == 0 {
			exits++
		}
		if got, want := state("flapping") == model.Out, seen > 3; got != want {
			t.Fatalf("tick %d, %d exits before it: flapping out = %v, want %v", i, seen, got, want)
		}
		clock = clock.Add(20 * time.Minute)
	}
	if state("door") != model.In {
		t.Error("the door should end in its band")
	}
}
