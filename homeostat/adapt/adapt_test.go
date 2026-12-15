// Tests of the adapt level from ledgers built event by event
// (ledger.OpenMemory, a fake clock). Invariant 3 is the subject: each
// tune moves the right way and stops at its caps, and nothing off the
// closed list changes without a proposal and a person's decision.
// Invariant 12: a run is deterministic and idempotent within a day.
package adapt

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/ledger"
	"github.com/marnyg/talos-config/homeostat/model"
)

var t0 = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)

func day(n float64) time.Time { return t0.Add(time.Duration(n * 24 * float64(time.Hour))) }

// recorder is the store the Adapter gets: it records every append and
// fails the test on any attempt to write purpose.
type recorder struct {
	model.Store
	t        *testing.T
	appended []model.Event
}

func (r *recorder) Append(ctx context.Context, e model.Event) (model.Event, error) {
	r.appended = append(r.appended, e)
	return r.Store.Append(ctx, e)
}

var errPurpose = errors.New("adapt must not write purpose")

func (r *recorder) Decree(context.Context, authz.Human, ...model.Event) ([]model.Event, error) {
	r.t.Error("adapt called Decree")
	return nil, errPurpose
}

func (r *recorder) Decide(context.Context, authz.Human, string, string, string) ([]model.Event, error) {
	r.t.Error("adapt called Decide")
	return nil, errPurpose
}

func (r *recorder) Witness(context.Context, authz.Human, model.Event) (model.Event, error) {
	r.t.Error("adapt called Witness")
	return model.Event{}, errPurpose
}

// book is a ledger written in time order, and an Adapter over it.
type book struct {
	t     *testing.T
	ctx   context.Context
	l     *ledger.Ledger
	rec   *recorder
	ad    *Adapter
	now   time.Time
	owner authz.Human
}

func newBook(t *testing.T) *book {
	t.Helper()
	b := &book{t: t, ctx: context.Background(), now: t0, owner: authz.ForTest(t, "phone")}
	l, err := ledger.OpenMemory(ledger.WithNow(func() time.Time { return b.now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	b.l = l
	b.rec = &recorder{Store: l, t: t}
	b.ad = New(b.rec, WithLocation(time.UTC))
	return b
}

func (b *book) at(t time.Time) *book { b.now = t; return b }

func (b *book) decree(evs ...model.Event) {
	b.t.Helper()
	if _, err := b.l.Decree(b.ctx, b.owner, evs...); err != nil {
		b.t.Fatal(err)
	}
}

func (b *book) set(l model.Loop, live bool) {
	b.t.Helper()
	b.decree(model.Event{Type: model.EvLoopSet, Loop: l.ID, Payload: model.MustPayload(l)})
	if live {
		b.decree(model.Event{Type: model.EvLoopShadow, Loop: l.ID, Payload: model.MustPayload(model.Flag{On: false})})
	}
}

func (b *book) add(typ string, loop model.LoopID, payload any) int64 {
	b.t.Helper()
	e := model.Event{Type: typ, Loop: loop, Actor: model.System("engine")}
	if payload != nil {
		e.Payload = model.MustPayload(payload)
	}
	out, err := b.l.Append(b.ctx, e)
	if err != nil {
		b.t.Fatalf("%s %s: %v", typ, loop, err)
	}
	return out.Seq
}

func (b *book) observe(loop model.LoopID, at time.Time, v float64, reset bool) {
	b.t.Helper()
	if err := b.l.Observe(b.ctx, model.Observation{Loop: loop, At: at, Value: v, Source: "test", Reset: reset}); err != nil {
		b.t.Fatal(err)
	}
}

func (b *book) run(at time.Time) Report {
	b.t.Helper()
	b.now = at
	rep, err := b.ad.Run(b.ctx, at)
	if err != nil {
		b.t.Fatalf("run at %s: %v", at.Format(time.DateTime), err)
	}
	return rep
}

func (b *book) loop(id model.LoopID) model.Loop {
	b.t.Helper()
	st, err := b.l.State(b.ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	return st.Loops[id]
}

func (b *book) state() model.State {
	b.t.Helper()
	st, err := b.l.State(b.ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	return st
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

// ---- fixtures -------------------------------------------------------

func polled(id model.LoopID, drift model.Drift, grants ...model.Grant) model.Loop {
	return model.Loop{
		ID: id, Domain: model.Cluster, Title: string(id), Unit: "items",
		Sensor: model.SensorBinding{Kind: "prometheus", Params: map[string]string{"query": "q"}, Every: model.Duration(time.Hour)},
		Drift:  drift,
		Band:   &model.Band{Comfort: 50, Viable: 100},
		Grants: grants,
	}
}

func nudge(cooldown time.Duration, effect float64) model.Grant {
	return model.Grant{Effector: "notify", Tier: model.Remind, Effect: effect, Cooldown: model.Duration(cooldown)}
}

// rising puts one noon reading a day on days [from, to), growing by
// perDay.
func (b *book) rising(id model.LoopID, from, to int, perDay float64) {
	for d := from; d < to; d++ {
		b.observe(id, day(float64(d)+0.5), perDay*float64(d), false)
	}
}

// ---- drift.rate -----------------------------------------------------

func TestRateFollowsReadingsByCappedWeeklySteps(t *testing.T) {
	for _, c := range []struct {
		name   string
		perDay float64
		want   []float64 // the rate after each weekly run
	}{
		{"faster", 3, []float64{1.2, 1.44, 1.728, 2, 2, 2}},
		{"slower", 0.2, []float64{0.8, 0.64, 0.512, 0.5, 0.5, 0.5}},
		{"agrees", 1.05, []float64{1, 1, 1, 1, 1, 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBook(t)
			b.set(polled("queue", model.Drift{Kind: model.Linear, Rate: 1}), false)
			b.rising("queue", 0, 14, c.perDay)
			for i, want := range c.want {
				d := 14 + 7*i
				b.rising("queue", d-7, d, c.perDay)
				rep := b.run(day(float64(d)).Add(9 * time.Hour))
				if got := b.loop("queue").Drift.Rate; !near(got, want) {
					t.Fatalf("week %d: rate %v, want %v", i, got, want)
				}
				for _, tu := range rep.Tuned {
					if tu.Field != "drift.rate" || tu.Why == "" || math.Abs(tu.To-tu.From) > MaxStep*tu.From+1e-6 {
						t.Errorf("week %d: tuned %+v", i, tu)
					}
				}
				// The day after: the week's tune is spent.
				if rep := b.run(day(float64(d + 1))); len(rep.Tuned) != 0 {
					t.Fatalf("day after week %d: tuned again: %+v", i, rep.Tuned)
				}
			}
		})
	}
}

// A "days since" loop is a self-report: its rate is 1 by definition,
// whatever the owner reports.
func TestRateOfASelfReportNeverMoves(t *testing.T) {
	b := newBook(t)
	l := polled("haircut", model.Drift{Kind: model.Linear, Rate: 1})
	l.Sensor = model.SensorBinding{Kind: "self-report"}
	b.set(l, true)
	b.rising("haircut", 0, 28, 3)
	for d := 14; d < 60; d += 7 {
		if rep := b.run(day(float64(d))); len(rep.Tuned) != 0 {
			t.Fatalf("day %d: %+v", d, rep.Tuned)
		}
	}
}

// ---- grant.effect ---------------------------------------------------

// acts puts one delivered act a day at 10:00 on days [from, to); with
// back, the loop returns to band at 14:00 and leaves it at 20:00.
func (b *book) acts(id model.LoopID, from, to int, shadow, back bool) {
	for d := from; d < to; d++ {
		b.at(day(float64(d)).Add(10 * time.Hour))
		seq := b.add(model.EvActed, id, model.Acted{Effector: "notify", Tier: model.Remind, Shadow: shadow})
		if !shadow {
			b.add(model.EvOutcome, id, model.Outcome{Act: seq, Result: model.Delivered})
		}
		if back {
			b.at(day(float64(d)).Add(14 * time.Hour))
			b.add(model.EvBandIn, id, model.BandChange{})
			b.at(day(float64(d)).Add(20 * time.Hour))
			b.add(model.EvBandOut, id, model.BandChange{X: 0.2})
		}
	}
}

func TestEffectFollowsOutcomesByCappedWeeklySteps(t *testing.T) {
	for _, c := range []struct {
		name   string
		effect float64 // as set; 0 means 1
		shadow bool
		back   bool
		check  func(prev, got float64) bool
		want   float64 // after the last run
	}{
		// Nudges never followed by a return to band: down to half of 1.
		{"ignored", 0, false, false, func(p, g float64) bool { return g < p || near(g, 0.5) }, 0.5},
		// Every nudge works: up from 0.5, never past twice it nor 1.
		{"works", 0.5, false, true, func(p, g float64) bool { return g >= p && g <= 1 }, 0.99},
		// Shadow acts moved nothing: no evidence either way.
		{"shadow", 0.5, true, true, func(p, g float64) bool { return g == p }, 0.5},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBook(t)
			b.set(polled("dishes", model.Drift{}, nudge(24*time.Hour, c.effect)), !c.shadow)
			b.at(day(0)).add(model.EvBandOut, "dishes", model.BandChange{X: 0.2})
			b.acts("dishes", 0, 28, c.shadow, c.back)
			prev := effectOf(b.loop("dishes").Grants[0])
			for d := 28; d <= 70; d += 7 {
				rep := b.run(day(float64(d)).Add(9 * time.Hour))
				got := effectOf(b.loop("dishes").Grants[0])
				if !c.check(prev, got) || math.Abs(got-prev) > MaxStep*prev+1e-6 {
					t.Fatalf("day %d: effect %v after %v (%+v)", d, got, prev, rep.Tuned)
				}
				prev = got
				b.acts("dishes", d, d+7, c.shadow, c.back)
			}
			if math.Abs(prev-c.want) > 0.01 {
				t.Errorf("effect ends at %v, want %v", prev, c.want)
			}
		})
	}
}

// ---- proposals ------------------------------------------------------

// haircut is a self-report "days since" loop with a 10-day comfort.
func haircut(id model.LoopID) model.Loop {
	return model.Loop{
		ID: id, Domain: model.Household, Title: "Haircut", Unit: "days",
		Sensor: model.SensorBinding{Kind: "self-report"},
		Drift:  model.Drift{Kind: model.Linear, Rate: 1, StaleAfter: model.Duration(30 * 24 * time.Hour)},
		Band:   &model.Band{Comfort: 10, Viable: 20, Hysteresis: 0.2},
		Grants: []model.Grant{nudge(24*time.Hour, 0)},
	}
}

// reports puts a done report every gap days, starting on day from.
func (b *book) reports(id model.LoopID, from float64, gaps ...float64) float64 {
	d := from
	b.observe(id, day(d), 0, true)
	for _, g := range gaps {
		d += g
		b.observe(id, day(d), 0, true)
	}
	return d
}

func TestWidenWhenTheOwnerActsPastComfort(t *testing.T) {
	b := newBook(t)
	b.set(haircut("haircut"), true)
	last := b.reports("haircut", 1, 12, 13, 11, 12)
	rep := b.run(day(last + 1))
	if len(rep.Proposed) != 1 {
		t.Fatalf("proposed %+v", rep.Proposed)
	}
	p := rep.Proposed[0]
	if p.Kind != "loop-set" || p.Loop != "haircut" || !strings.HasSuffix(p.Title, "make comfort 12?") {
		t.Errorf("proposal %q (%s)", p.Title, p.Kind)
	}
	if len(p.Effect) != 1 || p.Effect[0].Type != model.EvLoopSet {
		t.Fatalf("effect %+v", p.Effect)
	}
	var got model.Loop
	if err := json.Unmarshal(p.Effect[0].Payload, &got); err != nil {
		t.Fatal(err)
	}
	want := haircut("haircut")
	want.Band.Comfort = 12
	if !reflect.DeepEqual(got, want) {
		t.Errorf("effect loop.set:\n got %+v\nwant %+v", got, want)
	}
	// Proposed is all: the band stays until a person decides.
	if c := b.loop("haircut").Band.Comfort; c != 10 {
		t.Fatalf("comfort %v before a decision", c)
	}
	if _, err := b.l.Decide(b.ctx, b.owner, p.ID, "approve", ""); err != nil {
		t.Fatal(err)
	}
	if c := b.loop("haircut").Band.Comfort; c != 12 {
		t.Errorf("comfort %v after approval, want 12", c)
	}
	// Asked and answered: not asked again, by the next run or a later one.
	for _, d := range []float64{last + 2, last + 40} {
		if rep := b.run(day(d)); len(rep.Proposed) != 0 {
			t.Errorf("day %v: asked again: %+v", d, rep.Proposed)
		}
	}
}

func TestNoWidenWhenOneReportCameInComfort(t *testing.T) {
	b := newBook(t)
	b.set(haircut("haircut"), true)
	last := b.reports("haircut", 1, 12, 8, 13, 12)
	if rep := b.run(day(last + 1)); len(rep.Proposed) != 0 {
		t.Errorf("proposed %+v", rep.Proposed)
	}
	// Past viable is no band to widen to: that is a loop to diagnose.
	b2 := newBook(t)
	b2.set(haircut("haircut"), true)
	last = b2.reports("haircut", 1, 25, 30, 22)
	if rep := b2.run(day(last + 1)); len(rep.Proposed) != 0 {
		t.Errorf("past viable: proposed %+v", rep.Proposed)
	}
}

// failing gives a loop a run of sensor failures starting on day d.
func (b *book) failing(id model.LoopID, d float64) {
	b.at(day(d)).add(model.EvSensorFailed, id, model.Text{Text: "status 503"})
}

func TestRetireAfterAWeekOfFailures(t *testing.T) {
	b := newBook(t)
	b.set(polled("disk", model.Drift{}), true)
	budget := polled("money", model.Drift{})
	budget.Budget = true
	b.set(budget, true)
	b.failing("disk", 1)
	b.failing("money", 1)
	if rep := b.run(day(7.5)); len(rep.Proposed) != 0 {
		t.Fatalf("six days: %+v", rep.Proposed)
	}
	rep := b.run(day(8.5))
	if len(rep.Proposed) != 1 || rep.Proposed[0].Loop != "disk" || rep.Proposed[0].Kind != "loop-retire" {
		t.Fatalf("a week: %+v (a budget is not retired: other loops cost it)", rep.Proposed)
	}
	if ef := rep.Proposed[0].Effect; len(ef) != 1 || ef[0].Type != model.EvLoopRetired || ef[0].Loop != "disk" {
		t.Errorf("effect %+v", ef)
	}
	if b.loop("disk").Retired {
		t.Fatal("retired without a decision")
	}
}

func TestAtMostTwoProposalsWait(t *testing.T) {
	b := newBook(t)
	for _, id := range []model.LoopID{"a", "b", "c"} {
		b.set(polled(id, model.Drift{}), true)
		b.failing(id, 1)
	}
	b.set(haircut("haircut"), true)
	b.reports("haircut", 1, 12, 13, 12)
	rep := b.run(day(40))
	ids := func(ps []model.Proposal) (out []model.LoopID) {
		for _, p := range ps {
			out = append(out, p.Loop)
		}
		return out
	}
	if got := ids(rep.Proposed); !slices.Equal(got, []model.LoopID{"a", "b"}) {
		t.Fatalf("proposed %v, want a and b (retire first, by loop)", got)
	}
	if got := ids(rep.Held); !slices.Equal(got, []model.LoopID{"c", "haircut"}) {
		t.Fatalf("held %v", got)
	}
	if rep := b.run(day(41)); len(rep.Proposed) != 0 {
		t.Fatalf("two wait; proposed %v", ids(rep.Proposed))
	}
	// A deferred question still waits.
	if _, err := b.l.Decide(b.ctx, b.owner, b.proposalFor("a"), "defer", ""); err != nil {
		t.Fatal(err)
	}
	if rep := b.run(day(42)); len(rep.Proposed) != 0 {
		t.Fatalf("a deferred one waits; proposed %v", ids(rep.Proposed))
	}
	if _, err := b.l.Decide(b.ctx, b.owner, b.proposalFor("b"), "reject", "the service is moving"); err != nil {
		t.Fatal(err)
	}
	if got := ids(b.run(day(43)).Proposed); !slices.Equal(got, []model.LoopID{"c"}) {
		t.Fatalf("after a reject: proposed %v, want c", got)
	}
	waiting := 0
	for _, p := range b.state().Proposals {
		if p.By == Actor && (p.Status == "open" || p.Status == "deferred") {
			waiting++
		}
	}
	if waiting != MaxOpen {
		t.Errorf("%d adapt proposals wait, want %d", waiting, MaxOpen)
	}
	// b was rejected: not asked again while it stays quiet.
	if _, err := b.l.Decide(b.ctx, b.owner, b.proposalFor("c"), "reject", ""); err != nil {
		t.Fatal(err)
	}
	if got := ids(b.run(day(44)).Proposed); !slices.Equal(got, []model.LoopID{"haircut"}) {
		t.Fatalf("proposed %v, want haircut only", got)
	}
}

func (b *book) proposalFor(loop model.LoopID) string {
	for id, p := range b.state().Proposals {
		if p.Loop == loop && p.By == Actor && (p.Status == "open" || p.Status == "deferred") {
			return id
		}
	}
	b.t.Fatalf("no adapt proposal for %s", loop)
	return ""
}

// ---- hours ----------------------------------------------------------

func TestHoursAreReportedNotActedOn(t *testing.T) {
	b := newBook(t)
	b.set(haircut("laundry"), true)
	for d := 0; d < 6; d++ {
		b.at(day(float64(d)).Add(9 * time.Hour))
		seq := b.add(model.EvActed, "laundry", model.Acted{Effector: "notify", Tier: model.Remind})
		b.add(model.EvOutcome, "laundry", model.Outcome{Act: seq, Result: model.Delivered})
		b.at(day(float64(d)).Add(17*time.Hour + time.Duration(30+10*d)*time.Minute))
		if _, err := b.l.Witness(b.ctx, b.owner, model.Event{Type: model.EvOutcome, Loop: "laundry",
			Payload: model.MustPayload(model.Outcome{Act: seq, Result: model.Done})}); err != nil {
			t.Fatal(err)
		}
	}
	before := len(b.rec.appended)
	rep := b.run(day(7))
	want := []Hour{{Loop: "laundry", Answered: "18:00", Sent: "09:00", Answers: 6}}
	if !reflect.DeepEqual(rep.Hours, want) {
		t.Errorf("hours %+v, want %+v", rep.Hours, want)
	}
	// The laundry nudges were ignored, so its effect may be tuned; but
	// the hour is not a question to the owner while nothing can hold it.
	for _, e := range b.rec.appended[before:] {
		if e.Type != model.EvTuned {
			t.Errorf("an hour was written: %s %s", e.Type, e.Payload)
		}
	}
}

// ---- invariant 3: only the closed list moves on its own --------------

// everything is a ledger where every rule has something to do.
func everything(t *testing.T) *book {
	b := newBook(t)
	b.set(polled("queue", model.Drift{Kind: model.Linear, Rate: 1}), false)
	b.rising("queue", 0, 60, 3)
	b.set(polled("dishes", model.Drift{}, nudge(24*time.Hour, 0)), true)
	b.at(day(0)).add(model.EvBandOut, "dishes", model.BandChange{X: 0.2})
	b.acts("dishes", 0, 60, false, false)
	b.set(polled("disk", model.Drift{}), true)
	b.failing("disk", 1)
	b.set(haircut("haircut"), true)
	b.reports("haircut", 1, 12, 13, 12)
	return b
}

// spec is a loop with the closed list zeroed.
func spec(l model.Loop) model.Loop {
	l.Drift.Rate = 0
	l.Grants = slices.Clone(l.Grants)
	for i := range l.Grants {
		l.Grants[i].Effect = 0
	}
	return l
}

func TestOnlyTheClosedListChangesWithoutADecision(t *testing.T) {
	b := everything(t)
	before := b.state()
	var tuned, proposed int
	for d := 40; d < 100; d++ {
		rep := b.run(day(float64(d)).Add(8 * time.Hour))
		tuned += len(rep.Tuned)
		proposed += len(rep.Proposed)
	}
	if tuned == 0 || proposed == 0 {
		t.Fatalf("the fixture exercised nothing: %d tuned, %d proposed", tuned, proposed)
	}
	for _, e := range b.rec.appended {
		switch e.Type {
		case model.EvTuned:
			var tu model.Tuned
			if err := json.Unmarshal(e.Payload, &tu); err != nil || (tu.Field != "drift.rate" && tu.Field != "grant.effect") || tu.Why == "" {
				t.Errorf("tuned %s: %+v %v", e.Loop, tu, err)
			}
		case model.EvProposed:
		default:
			t.Errorf("adapt appended %s", e.Type)
		}
		if e.Actor != Actor {
			t.Errorf("%s by %+v", e.Type, e.Actor)
		}
	}
	after := b.state()
	for id, l := range before.Loops {
		if !reflect.DeepEqual(spec(l), spec(after.Loops[id])) {
			t.Errorf("loop %s changed off the closed list:\n%+v\n%+v", id, l, after.Loops[id])
		}
	}
	evs, err := b.l.Events(b.ctx, model.EventFilter{ActorKind: "human", AfterSeq: before.Seq})
	if err != nil || len(evs) != 0 {
		t.Errorf("purpose written during the runs: %v %v", evs, err)
	}
	// Even State.Apply refuses a tune off the list.
	st := after.Clone()
	if err := st.Apply(model.Event{Type: model.EvTuned, Loop: "haircut", Payload: model.MustPayload(model.Tuned{Field: "band.comfort", To: 12})}); err == nil {
		t.Error("Apply took a band.comfort tune")
	}
}

// ---- invariant 12: deterministic, idempotent in a day ---------------

func TestIdempotentWithinADay(t *testing.T) {
	a, b := everything(t), everything(t)
	ra := a.run(day(40).Add(7 * time.Hour))
	rb := b.run(day(40).Add(19 * time.Hour))
	if len(ra.Tuned) == 0 || len(ra.Proposed) == 0 {
		t.Fatalf("nothing to compare: %+v", ra)
	}
	if !reflect.DeepEqual(ra.Tuned, rb.Tuned) || !reflect.DeepEqual(ra.Proposed, rb.Proposed) || !reflect.DeepEqual(ra.Held, rb.Held) {
		t.Errorf("two runs on one day decided differently:\n%+v\n%+v", ra, rb)
	}
	n := len(a.rec.appended)
	again := a.run(day(40).Add(23 * time.Hour))
	if len(again.Tuned) != 0 || len(again.Proposed) != 0 || len(a.rec.appended) != n {
		t.Errorf("a second run on the same day wrote: %+v", again)
	}
}
