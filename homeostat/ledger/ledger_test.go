// Tests for the ledger: replay is the truth (invariant 1) and only a
// Human decrees purpose (invariant 2).
package ledger

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/model"
)

var (
	ctx = context.Background()
	t0  = time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
)

// clock ticks one second per reading.
func clock() func() time.Time {
	var n atomic.Int64
	return func() time.Time { return t0.Add(time.Duration(n.Add(1)) * time.Second) }
}

func attention() model.Loop {
	return model.Loop{ID: "attention", Domain: model.Self, Title: "Nudges today", Budget: true,
		Sensor: model.SensorBinding{Kind: "internal"}, Band: &model.Band{Comfort: 5, Viable: 8}}
}

func bathroom() model.Loop {
	return model.Loop{
		ID: "bathroom", Domain: model.Household, Title: "Bathroom cleaned",
		Sensor: model.SensorBinding{Kind: "self-report"},
		Drift:  model.Drift{Kind: model.Linear, Rate: 1},
		Band:   &model.Band{Comfort: 10, Viable: 20, Hysteresis: 0.2},
		Grants: []model.Grant{{Effector: "notify", Tier: model.Remind, Cost: map[model.LoopID]float64{"attention": 1}}},
	}
}

func ev(typ string, loop model.LoopID, payload any) model.Event {
	e := model.Event{Type: typ, Loop: loop, Actor: model.System("test")}
	if payload != nil {
		e.Payload = model.MustPayload(payload)
	}
	return e
}

func mem(t *testing.T) *Ledger {
	t.Helper()
	l, err := OpenMemory(WithNow(clock()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// must(f())(t) fails t on f's error; written this way because Go
// passes a multi-value call only as the whole argument list.
func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func seed(t *testing.T, l *Ledger) authz.Human {
	t.Helper()
	who := authz.ForTest(t, "phone")
	must(l.Decree(ctx, who,
		ev(model.EvLoopSet, "attention", attention()),
		ev(model.EvLoopSet, "bathroom", bathroom())))(t)
	return who
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	return string(must(json.Marshal(v))(t))
}

func count(t *testing.T, l *Ledger) int {
	t.Helper()
	return len(must(l.Events(ctx, model.EventFilter{}))(t))
}

// history writes 30 events of mixed levels and returns the state after
// each seq, as the live ledger reported it.
func history(t *testing.T, l *Ledger) map[int64]string {
	t.Helper()
	who := seed(t, l)
	live := map[int64]string{2: jsonOf(t, must(l.State(ctx))(t))}
	snap := func() {
		s := must(l.State(ctx))(t)
		live[s.Seq] = jsonOf(t, s)
	}
	must(l.Decree(ctx, who, ev(model.EvLoopShadow, "bathroom", model.Flag{On: false})))(t)
	snap()
	for i := range 4 {
		mid := []model.Event{
			ev(model.EvTuned, "bathroom", model.Tuned{Field: "drift.rate", From: 1, To: 1.1, Why: "faster"}),
			ev(model.EvMetered, "", model.Metered{Model: "m", Role: "simple", In: 3, Out: 4, USD: 0.01}),
		}
		if i%2 == 1 {
			mid = []model.Event{
				ev(model.EvSensorFailed, "bathroom", model.Text{Text: "down"}),
				ev(model.EvSensorOK, "bathroom", nil),
			}
		}
		for _, e := range []model.Event{
			ev(model.EvBandOut, "bathroom", model.BandChange{X: 0.3, Value: 13}),
			ev(model.EvActed, "bathroom", model.Acted{Grant: 0, Effector: "notify", Tier: model.Remind, X: 0.3}),
			ev(model.EvOutcome, "bathroom", model.Outcome{Act: 1, Result: "ignored"}),
			mid[0], mid[1],
			ev(model.EvBandIn, "bathroom", model.BandChange{X: -0.5, Value: 5}),
		} {
			must(l.Append(ctx, e))(t)
			snap()
		}
	}
	must(l.Decree(ctx, who,
		ev(model.EvValueStated, "", model.Text{Text: "a clean flat"}),
		ev(model.EvLoopPaused, "attention", model.Flag{On: true})))(t)
	snap()
	must(l.Decree(ctx, who, ev(model.EvValueWithdrawn, "", model.Ref{Seq: 28})))(t)
	snap()
	if n := count(t, l); n != 30 {
		t.Fatalf("history is %d events, want 30", n)
	}
	return live
}

func TestReplayAfterReopenEqualsLiveState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	l := must(Open(path, WithNow(clock())))(t)
	history(t, l)
	want := jsonOf(t, must(l.State(ctx))(t))
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = must(Open(path))(t)
	defer l.Close()
	if got := jsonOf(t, must(l.State(ctx))(t)); got != want {
		t.Fatalf("replayed state differs from live:\n got %s\nwant %s", got, want)
	}
	// And the ledger keeps counting from where it was.
	e := must(l.Append(ctx, ev(model.EvMetered, "", model.Metered{Model: "m"})))(t)
	if e.Seq != 31 {
		t.Fatalf("seq after reopen %d, want 31", e.Seq)
	}
}

func TestStateAtEqualsReplayToK(t *testing.T) {
	l := mem(t)
	live := history(t, l)
	for k := int64(0); k <= 30; k++ {
		got := jsonOf(t, must(l.StateAt(ctx, k))(t))
		want := jsonOf(t, model.NewState())
		if k > 0 {
			evs := must(l.Events(ctx, model.EventFilter{}))(t)
			s := model.NewState()
			for _, e := range evs[:k] {
				if err := s.Apply(e); err != nil {
					t.Fatal(err)
				}
			}
			want = jsonOf(t, s)
		}
		if got != want {
			t.Fatalf("StateAt(%d) differs from replay to %d", k, k)
		}
		if w, ok := live[k]; ok && got != w {
			t.Fatalf("StateAt(%d) differs from the live state after %d", k, k)
		}
	}
}

func TestAppendRefusesPurpose(t *testing.T) {
	l := mem(t)
	seed(t, l)
	for _, typ := range []string{
		model.EvLoopSet, model.EvLoopShadow, model.EvLoopPaused, model.EvLoopRetired,
		model.EvValueStated, model.EvValueWithdrawn, model.EvDecided, model.EvActOnce,
	} {
		if model.LevelOf(typ) != model.Purpose {
			t.Fatalf("%s is not purpose; the list is stale", typ)
		}
		e := ev(typ, "bathroom", model.Flag{On: false})
		if _, err := l.Append(ctx, e); err == nil {
			t.Errorf("append %s: accepted", typ)
		}
	}
	for name, e := range map[string]model.Event{
		"unknown type":  ev("loop.exploded", "bathroom", nil),
		"wrong level":   {Type: model.EvMetered, Level: model.Adapt, Payload: model.MustPayload(model.Metered{})},
		"apply refuses": ev(model.EvActed, "garage", model.Acted{}),
		"bad payload":   {Type: model.EvMetered, Payload: json.RawMessage(`{`)},
	} {
		if _, err := l.Append(ctx, e); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if n := count(t, l); n != 2 {
		t.Fatalf("%d events after refusals, want 2", n)
	}
}

func TestAppendFills(t *testing.T) {
	l := mem(t)
	seed(t, l)
	e := must(l.Append(ctx, ev(model.EvMetered, "", model.Metered{Model: "m"})))(t)
	if e.Seq != 3 || e.Level != model.Regulate || e.At.IsZero() {
		t.Fatalf("filled %+v", e)
	}
	at := t0.Add(time.Hour)
	e = ev(model.EvMetered, "", model.Metered{Model: "m"})
	e.At, e.Seq = at, 99
	if got := must(l.Append(ctx, e))(t); !got.At.Equal(at) || got.Seq != 4 {
		t.Fatalf("given time or seq mishandled: %+v", got)
	}
}

func TestDecreeRefusesZeroHuman(t *testing.T) {
	l := mem(t)
	if _, err := l.Decree(ctx, authz.Human{}, ev(model.EvLoopSet, "attention", attention())); err == nil {
		t.Fatal("decree by a zero Human accepted")
	}
	if n := count(t, l); n != 0 {
		t.Fatalf("%d events appended", n)
	}
}

func TestDecreeRefusesNonPurpose(t *testing.T) {
	l := mem(t)
	who := seed(t, l)
	if _, err := l.Decree(ctx, who, ev(model.EvMetered, "", model.Metered{})); err == nil {
		t.Fatal("decree of a regulate event accepted")
	}
}

func TestDecreeIsAllOrNothing(t *testing.T) {
	l := mem(t)
	who := authz.ForTest(t, "phone")
	_, err := l.Decree(ctx, who,
		ev(model.EvLoopSet, "attention", attention()),
		ev(model.EvLoopShadow, "garage", model.Flag{On: false})) // no such loop
	if err == nil {
		t.Fatal("decree with an invalid second event accepted")
	}
	if n := count(t, l); n != 0 {
		t.Fatalf("%d events appended", n)
	}
	if s := must(l.State(ctx))(t); len(s.Loops) != 0 || s.Seq != 0 {
		t.Fatalf("state changed: %+v", s)
	}
}

func TestDecreeSetsHumanActor(t *testing.T) {
	l := mem(t)
	who := seed(t, l)
	e := ev(model.EvValueStated, "", model.Text{Text: "rest"})
	e.Actor = model.System("engine") // a forged actor is overwritten
	got := must(l.Decree(ctx, who, e))(t)
	if got[0].Actor != (model.Actor{Kind: "human", Name: "phone"}) {
		t.Fatalf("actor %+v", got[0].Actor)
	}
}

func propose(t *testing.T, l *Ledger, id string) {
	t.Helper()
	p := model.Proposal{ID: id, Kind: "shadow-off", Title: "Let bathroom act?", Loop: "bathroom",
		Effect: []model.Event{ev(model.EvLoopShadow, "bathroom", model.Flag{On: false})}}
	must(l.Append(ctx, model.Event{Type: model.EvProposed, Loop: "bathroom", Actor: model.Model("m"),
		Payload: model.MustPayload(p)}))(t)
}

func TestDecideApproveAppendsEffect(t *testing.T) {
	l := mem(t)
	who := seed(t, l)
	propose(t, l, "p1")
	got := must(l.Decide(ctx, who, "p1", "approve", "go"))(t)
	if len(got) != 2 || got[0].Type != model.EvDecided || got[1].Type != model.EvLoopShadow {
		t.Fatalf("decide appended %+v", got)
	}
	human := model.Actor{Kind: "human", Name: "phone"}
	for _, e := range got {
		if e.Actor != human || e.Level != model.Purpose {
			t.Fatalf("event %s: actor %+v level %s", e.Type, e.Actor, e.Level)
		}
	}
	if string(got[1].Payload) != `{"on":false}` || got[1].Loop != "bathroom" {
		t.Fatalf("effect changed: %+v", got[1])
	}
	s := must(l.State(ctx))(t)
	if s.Loops["bathroom"].Shadow || s.Proposals["p1"].Status != "approved" {
		t.Fatalf("state after approve: shadow %v, status %s", s.Loops["bathroom"].Shadow, s.Proposals["p1"].Status)
	}
	if _, err := l.Decide(ctx, who, "p1", "approve", ""); err == nil {
		t.Fatal("deciding an approved proposal accepted")
	}
}

func TestDecideRejectAndDefer(t *testing.T) {
	l := mem(t)
	who := seed(t, l)
	propose(t, l, "p1")
	if got := must(l.Decide(ctx, who, "p1", "defer", ""))(t); len(got) != 1 {
		t.Fatalf("defer appended %d events", len(got))
	}
	if got := must(l.Decide(ctx, who, "p1", "reject", ""))(t); len(got) != 1 {
		t.Fatalf("reject appended %d events", len(got))
	}
	s := must(l.State(ctx))(t)
	if !s.Loops["bathroom"].Shadow || s.Proposals["p1"].Status != "rejected" {
		t.Fatal("reject must not apply the effect")
	}
	for name, call := range map[string]func() error{
		"rejected":   func() error { _, err := l.Decide(ctx, who, "p1", "approve", ""); return err },
		"missing":    func() error { _, err := l.Decide(ctx, who, "nope", "approve", ""); return err },
		"zero human": func() error { _, err := l.Decide(ctx, authz.Human{}, "p1", "approve", ""); return err },
	} {
		if call() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	propose(t, l, "p2")
	if _, err := l.Decide(ctx, who, "p2", "maybe", ""); err == nil {
		t.Error("unknown choice accepted")
	}
}

func TestConcurrentAppendKeepsSeqDense(t *testing.T) {
	l := mem(t)
	seed(t, l)
	const workers, each = 8, 25
	var wg sync.WaitGroup
	errs := make(chan error, workers*each)
	for range workers {
		wg.Go(func() {
			for range each {
				if _, err := l.Append(ctx, ev(model.EvMetered, "", model.Metered{Model: "m"})); err != nil {
					errs <- err
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	evs := must(l.Events(ctx, model.EventFilter{}))(t)
	if len(evs) != 2+workers*each {
		t.Fatalf("%d events", len(evs))
	}
	for i, e := range evs {
		if e.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d", i, e.Seq)
		}
	}
	if s := must(l.State(ctx))(t); s.Seq != int64(len(evs)) {
		t.Fatalf("state seq %d, want %d", s.Seq, len(evs))
	}
}

func TestEventsFilter(t *testing.T) {
	l := mem(t)
	history(t, l)
	for name, tc := range map[string]struct {
		f    model.EventFilter
		want int
	}{
		"all":      {model.EventFilter{}, 30},
		"loop":     {model.EventFilter{Loop: "attention"}, 2},
		"level":    {model.EventFilter{Level: model.Purpose}, 6},
		"types":    {model.EventFilter{Types: []string{model.EvActed, model.EvOutcome}}, 8},
		"after":    {model.EventFilter{AfterSeq: 25}, 5},
		"since":    {model.EventFilter{Since: t0.Add(28 * time.Second)}, 3},
		"limit":    {model.EventFilter{Limit: 4}, 4},
		"combined": {model.EventFilter{Loop: "bathroom", Types: []string{model.EvBandIn}, AfterSeq: 10}, 3},
		"no match": {model.EventFilter{Loop: "garage"}, 0},
		"desc+lim": {model.EventFilter{Desc: true, Limit: 1}, 1},
	} {
		got := must(l.Events(ctx, tc.f))(t)
		if len(got) != tc.want {
			t.Errorf("%s: %d events, want %d", name, len(got), tc.want)
		}
	}
	if got := must(l.Events(ctx, model.EventFilter{Desc: true, Limit: 1}))(t); got[0].Seq != 30 {
		t.Errorf("desc: newest is seq %d", got[0].Seq)
	}
}

func TestObservations(t *testing.T) {
	l := mem(t)
	if _, ok, err := l.Last(ctx, "bathroom"); ok || err != nil {
		t.Fatalf("last on empty: %v %v", ok, err)
	}
	// Times chosen so that RFC3339Nano text order is not time order.
	for i, at := range []time.Time{t0, t0.Add(500 * time.Millisecond), t0.Add(time.Second), t0.Add(time.Hour)} {
		o := model.Observation{Loop: "bathroom", At: at, Value: float64(i), Source: "self-report", By: "phone", Reset: i == 2}
		if err := l.Observe(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Observe(ctx, model.Observation{Loop: "attention", At: t0.Add(2 * time.Hour), Value: 9, Source: "internal"}); err != nil {
		t.Fatal(err)
	}
	last, ok, err := l.Last(ctx, "bathroom")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || last.Value != 3 || !last.At.Equal(t0.Add(time.Hour)) {
		t.Fatalf("last %+v", last)
	}
	got := must(l.Observations(ctx, "bathroom", t0.Add(time.Millisecond), 0))(t)
	if len(got) != 3 || got[0].Value != 1 || got[1].Value != 2 || !got[1].Reset || got[2].Value != 3 {
		t.Fatalf("series %+v", got)
	}
	// R7: a limit keeps the newest, still oldest first.
	if got := must(l.Observations(ctx, "bathroom", time.Time{}, 2))(t); len(got) != 2 || got[0].Value != 2 || got[1].Value != 3 {
		t.Fatalf("limited series %+v", got)
	}
	if got := must(l.Observations(ctx, "bathroom", t0.Add(time.Second), 5))(t); len(got) != 2 || got[0].Value != 2 {
		t.Fatalf("since is inclusive: %+v", got)
	}
	for name, o := range map[string]model.Observation{
		"no loop":   {Value: 1, Source: "s"},
		"no source": {Loop: "bathroom", Value: 1},
		"nan":       {Loop: "bathroom", Value: nan(), Source: "s"},
	} {
		if l.Observe(ctx, o) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	n, err := l.Prune(t0.Add(time.Second))
	if err != nil || n != 2 {
		t.Fatalf("prune: %d, %v", n, err)
	}
	if got := must(l.Observations(ctx, "bathroom", time.Time{}, 0))(t); len(got) != 2 {
		t.Fatalf("after prune %d observations", len(got))
	}
}

func nan() float64 { var z float64; return z / z }

func TestPruneNeverTouchesTheLedger(t *testing.T) {
	l := mem(t)
	history(t, l)
	if _, err := l.Prune(t0.Add(24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, l); n != 30 {
		t.Fatalf("%d events after prune", n)
	}
}

func TestExportJSONL(t *testing.T) {
	l := mem(t)
	history(t, l)
	var buf bytes.Buffer
	if err := l.ExportJSONL(&buf); err != nil {
		t.Fatal(err)
	}
	s := model.NewState()
	sc := bufio.NewScanner(&buf)
	lines := 0
	for sc.Scan() {
		var e model.Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("line %d: %v", lines+1, err)
		}
		if err := s.Apply(e); err != nil {
			t.Fatalf("line %d: %v", lines+1, err)
		}
		lines++
	}
	if lines != 30 {
		t.Fatalf("%d lines", lines)
	}
	// The backup alone rebuilds the state.
	if jsonOf(t, s) != jsonOf(t, must(l.State(ctx))(t)) {
		t.Fatal("state from export differs from live")
	}
}

func TestStateIsACopy(t *testing.T) {
	l := mem(t)
	seed(t, l)
	s := must(l.State(ctx))(t)
	delete(s.Loops, "bathroom")
	if _, ok := must(l.State(ctx))(t).Loops["bathroom"]; !ok {
		t.Fatal("a caller's write reached the ledger's state")
	}
}

// R5: only a verified person is recorded as a human.
func TestAppendRefusesAHumanActorAndWitnessOnlyOutcomes(t *testing.T) {
	l := mem(t)
	who := seed(t, l)
	out := ev(model.EvOutcome, "bathroom", model.Outcome{Act: 1, Result: model.Done})
	forged := out
	forged.Actor = model.Actor{Kind: "human", Name: "phone"}
	if _, err := l.Append(ctx, forged); err == nil {
		t.Fatal("append with a human actor accepted")
	}
	if _, err := l.Witness(ctx, authz.Human{}, out); !errors.Is(err, authz.ErrNotHuman) {
		t.Fatalf("witness without a human: %v", err)
	}
	for _, e := range []model.Event{
		ev(model.EvMetered, "", model.Metered{Model: "m"}),
		ev(model.EvActed, "bathroom", model.Acted{}),
		ev(model.EvLoopShadow, "bathroom", model.Flag{}),
	} {
		if _, err := l.Witness(ctx, who, e); err == nil {
			t.Errorf("witness %s accepted", e.Type)
		}
	}
	if n := count(t, l); n != 2 {
		t.Fatalf("%d events after refusals, want 2", n)
	}
	out.Actor = model.System("forged") // Witness sets the actor, whatever it was
	got := must(l.Witness(ctx, who, out))(t)
	if got.Actor != (model.Actor{Kind: "human", Name: who.Name()}) || got.Level != model.Regulate || got.Seq != 3 {
		t.Fatalf("witnessed %+v", got)
	}
}

// R7: AfterSeq is exclusive, Since inclusive.
func TestEventFilterBounds(t *testing.T) {
	l := mem(t)
	seed(t, l)
	at := t0.Add(time.Hour)
	for range 3 {
		e := ev(model.EvMetered, "", model.Metered{Model: "m"})
		e.At = at
		must(l.Append(ctx, e))(t)
	}
	if got := must(l.Events(ctx, model.EventFilter{AfterSeq: 3}))(t); len(got) != 2 || got[0].Seq != 4 {
		t.Fatalf("after seq 3: %+v", got)
	}
	if got := must(l.Events(ctx, model.EventFilter{Since: at}))(t); len(got) != 3 {
		t.Fatalf("since: %d events, want the 3 at that instant", len(got))
	}
}

// R20: actor kind and an upper bound are filtered in SQL, so the
// Integrity page pages back without loading the ledger.
func TestEventsFilterActorKindAndBeforeSeq(t *testing.T) {
	l := mem(t)
	history(t, l)
	all := must(l.Events(ctx, model.EventFilter{}))(t)
	humans := 0
	for _, e := range all {
		if e.Actor.Kind == "human" {
			humans++
		}
	}
	got := must(l.Events(ctx, model.EventFilter{ActorKind: "human"}))(t)
	if humans == 0 || len(got) != humans {
		t.Fatalf("actor human: %d events, want %d", len(got), humans)
	}
	for _, e := range got {
		if e.Actor.Kind != "human" {
			t.Fatalf("actor filter kept %+v", e.Actor)
		}
	}
	if got := must(l.Events(ctx, model.EventFilter{BeforeSeq: 10}))(t); len(got) != 9 || got[8].Seq != 9 {
		t.Fatalf("before 10: %d events", len(got))
	}
	page := must(l.Events(ctx, model.EventFilter{BeforeSeq: 20, Desc: true, Limit: 3}))(t)
	if len(page) != 3 || page[0].Seq != 19 || page[2].Seq != 17 {
		t.Fatalf("page before 20: %+v", page)
	}
}

// R20: a decision on a proposal that is no longer open is refused with
// a sentinel, by Decide and by Apply alike.
func TestDecideRefusalIsErrNotDecidable(t *testing.T) {
	l := mem(t)
	who := seed(t, l)
	propose(t, l, "p1")
	must(l.Decide(ctx, who, "p1", "reject", ""))(t)
	if _, err := l.Decide(ctx, who, "p1", "approve", ""); !errors.Is(err, model.ErrNotDecidable) {
		t.Fatalf("decide on a rejected proposal: %v", err)
	}
	ok := ev(model.EvDecided, "", model.Decided{Proposal: "p1", Choice: "approve"})
	if _, err := l.Decree(ctx, who, ok); !errors.Is(err, model.ErrNotDecidable) {
		t.Fatalf("decree on a rejected proposal: %v", err)
	}
}
