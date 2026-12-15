// Tests for the internal kind against a fake store that reduces with
// model.State.Apply, like a real one; time is injected.
package self

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
)

var _ sensor.Sensor = (*Sensor)(nil)

// store is the smallest model.Store these metrics need.
type store struct {
	evs []model.Event
	st  model.State
}

func newStore() *store { return &store{st: model.NewState()} }

func (s *store) add(t *testing.T, at time.Time, typ string, loop model.LoopID, payload any) {
	t.Helper()
	e := model.Event{Seq: int64(len(s.evs) + 1), At: at, Level: model.LevelOf(typ), Type: typ, Loop: loop, Actor: model.System("test")}
	if payload != nil {
		e.Payload = model.MustPayload(payload)
	}
	if err := s.st.Apply(e); err != nil {
		t.Fatalf("seed %s: %v", typ, err)
	}
	s.evs = append(s.evs, e)
}

func (s *store) Events(_ context.Context, f model.EventFilter) ([]model.Event, error) {
	var out []model.Event
	for _, e := range s.evs {
		if (len(f.Types) == 0 || slices.Contains(f.Types, e.Type)) && !e.At.Before(f.Since) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *store) State(context.Context) (model.State, error) { return s.st, nil }

var errUnused = errors.New("not used by the internal sensor")

func (s *store) Append(context.Context, model.Event) (model.Event, error) {
	return model.Event{}, errUnused
}
func (s *store) Witness(context.Context, authz.Human, model.Event) (model.Event, error) {
	return model.Event{}, errUnused
}
func (s *store) Decree(context.Context, authz.Human, ...model.Event) ([]model.Event, error) {
	return nil, errUnused
}
func (s *store) Decide(context.Context, authz.Human, string, string, string) ([]model.Event, error) {
	return nil, errUnused
}
func (s *store) Observe(context.Context, model.Observation) error { return errUnused }
func (s *store) Last(context.Context, model.LoopID) (model.Observation, bool, error) {
	return model.Observation{}, false, errUnused
}
func (s *store) Observations(context.Context, model.LoopID, time.Time, int) ([]model.Observation, error) {
	return nil, errUnused
}
func (s *store) StateAt(context.Context, int64) (model.State, error) { return model.State{}, errUnused }

// cet stands in for Europe/Oslo in winter without needing tzdata.
var cet = time.FixedZone("CET", 3600)

// now is 11:00 local; local midnight is 23:00 UTC the day before.
var now = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

func loop(id model.LoopID) model.Loop {
	return model.Loop{
		ID: id, Domain: model.Household, Title: string(id),
		Sensor: model.SensorBinding{Kind: "http-json"},
		Band:   &model.Band{Comfort: 0, Viable: 1},
		Grants: []model.Grant{{Effector: "notify", Tier: model.Remind}, {Effector: "task", Tier: model.ActInform}},
	}
}

func seeded(t *testing.T) *store {
	s := newStore()
	t0 := now.Add(-72 * time.Hour)
	for _, id := range []model.LoopID{"floors", "laundry", "backup-age"} {
		s.add(t, t0, model.EvLoopSet, id, loop(id))
	}
	s.add(t, t0, model.EvLoopSet, "old", loop("old"))

	notify := func(at time.Time, a model.Acted) int64 {
		a.Effector = "notify"
		s.add(t, at, model.EvActed, "floors", a)
		return int64(len(s.evs))
	}
	day := time.Date(2026, 12, 14, 23, 0, 0, 0, time.UTC) // local midnight
	notify(day.Add(-30*time.Minute), model.Acted{})       // yesterday, local
	notify(day, model.Acted{})                            // midnight exactly: today
	notify(day.Add(30*time.Minute), model.Acted{})        // today
	ok := notify(now.Add(-time.Hour), model.Acted{})      // today
	s.add(t, now.Add(-time.Hour), model.EvOutcome, "floors", model.Outcome{Act: ok, Result: model.Delivered})
	notify(now.Add(-time.Hour), model.Acted{Shadow: true}) // would-have: not spent
	failed := notify(now.Add(-time.Hour), model.Acted{})   // never arrived
	s.add(t, now.Add(-time.Hour), model.EvOutcome, "floors", model.Outcome{Act: failed, Result: model.Failed})
	s.add(t, now.Add(-time.Hour), model.EvActed, "laundry", model.Acted{Grant: 1, Effector: "task"})
	// the tell after laundry's act-inform act: attention spent
	notify(now.Add(-time.Hour), model.Acted{Grant: 1, Inform: true})

	meter := func(at time.Time, usd float64) {
		s.add(t, at, model.EvMetered, "", model.Metered{Model: "m", Role: "simple", USD: usd})
	}
	meter(now.Add(-40*24*time.Hour), 9)
	meter(now.Add(-10*24*time.Hour), 2.5)
	meter(now.Add(-2*time.Hour), 0.25)
	meter(now.Add(-time.Minute), 0.125)

	propose := func(id string) {
		s.add(t, t0, model.EvProposed, "", model.Proposal{ID: id, Kind: "loop-set", Title: id})
	}
	propose("p1")
	propose("p2")
	propose("p3")
	propose("p4")
	s.add(t, t0, model.EvDecided, "", model.Decided{Proposal: "p2", Choice: "reject"})
	s.add(t, t0, model.EvDecided, "", model.Decided{Proposal: "p3", Choice: "defer"})

	s.add(t, t0, model.EvSensorFailed, "floors", model.Text{Text: "status 503"})
	s.add(t, t0, model.EvSensorFailed, "laundry", model.Text{Text: "status 503"})
	s.add(t, t0, model.EvSensorOK, "laundry", nil)
	s.add(t, t0, model.EvSensorFailed, "backup-age", model.Text{Text: "timeout"})
	s.add(t, t0, model.EvSensorFailed, "old", model.Text{Text: "timeout"})
	s.add(t, t0, model.EvLoopRetired, "old", nil)
	return s
}

func TestMetrics(t *testing.T) {
	s := New(seeded(t), cet)
	s.Now = func() time.Time { return now }
	cases := []struct {
		params map[string]string
		want   float64
	}{
		{map[string]string{"metric": NotificationsToday}, 4},
		{map[string]string{"metric": USD, "window": "24h"}, 0.375},
		{map[string]string{"metric": USD, "window": "30d"}, 2.875},
		{map[string]string{"metric": USD, "window": "90m"}, 0.125},
		{map[string]string{"metric": OpenProposals}, 2},
		{map[string]string{"metric": SensorsFailing}, 2},
	}
	for _, c := range cases {
		got, err := s.Read(context.Background(), model.SensorBinding{Kind: Kind, Params: c.params}, nil)
		if err != nil || got != c.want {
			t.Errorf("%v: got %v %v, want %v", c.params, got, err, c.want)
		}
	}
}

// "Today" follows the location, not UTC: the two acts between local
// midnight (23:00Z) and UTC midnight count in CET (TestMetrics) and
// not in UTC.
func TestTodayIsLocal(t *testing.T) {
	s := New(seeded(t), time.UTC)
	s.Now = func() time.Time { return now }
	got, err := s.Read(context.Background(), model.SensorBinding{Kind: Kind, Params: map[string]string{"metric": NotificationsToday}}, nil)
	if err != nil || got != 2 {
		t.Fatalf("in UTC: got %v %v, want 2", got, err)
	}
}

func TestErrors(t *testing.T) {
	s := New(newStore(), nil)
	for _, p := range []map[string]string{
		{"metric": "bogus"},
		{},
		{"metric": USD},
		{"metric": USD, "window": "soon"},
		{"metric": USD, "window": "-1h"},
	} {
		_, err := s.Read(context.Background(), model.SensorBinding{Kind: Kind, Params: p}, nil)
		if err == nil || !strings.HasPrefix(err.Error(), Kind+" ") {
			t.Errorf("%v: err %v", p, err)
		}
	}
}
