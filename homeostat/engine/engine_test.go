// Tests of the tick against a fake clock, fake sensors and counting
// effectors. Invariants exercised: 8 (budgets), 9 (shadow), 10
// (escalation), 12 (determinism).
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
)

var t0 = time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

// ---- fakes ----------------------------------------------------------

// fakeSensor reads params["key"] from a table.
type fakeSensor struct {
	vals  map[string]float64
	reads int
}

func (f *fakeSensor) Read(_ context.Context, b model.SensorBinding, _ model.Secrets) (float64, error) {
	f.reads++
	v, ok := f.vals[b.Params["key"]]
	if !ok {
		return 0, fmt.Errorf("sensor %q: no value", b.Params["key"])
	}
	return v, nil
}

// fakeEff counts calls; during, if set, runs inside each call.
type fakeEff struct {
	actuates bool
	calls    []effector.Request
	err      error
	during   func()
}

func (f *fakeEff) Actuates() bool { return f.actuates }
func (f *fakeEff) Do(_ context.Context, req effector.Request, _ model.Secrets) (effector.Result, error) {
	f.calls = append(f.calls, req)
	if f.during != nil {
		f.during()
	}
	if f.err != nil {
		return effector.Result{}, f.err
	}
	return effector.Result{Ref: fmt.Sprintf("%s#%d", req.Grant.Effector, len(f.calls))}, nil
}

type rig struct {
	t      *testing.T
	now    time.Time
	store  *memStore
	sens   *fakeSensor
	reg    sensor.Registry
	notify *fakeEff
	task   *fakeEff
	eng    *Engine
	opts   Options
}

// newRig decrees the loops in order. A loop's Shadow field here means
// "leave it in shadow"; every other loop has shadow turned off.
func newRig(t *testing.T, loops ...model.Loop) *rig {
	t.Helper()
	r := &rig{t: t, now: t0, sens: &fakeSensor{vals: map[string]float64{}},
		notify: &fakeEff{}, task: &fakeEff{actuates: true}}
	r.store = newMemStore(func() time.Time { return r.now })
	r.reg = sensor.Registry{"fake": r.sens}
	r.opts = Options{
		Store: r.store, Sensors: r.reg,
		Effectors: effector.Registry{"notify": r.notify, "task": r.task},
	}
	var evs []model.Event
	for _, l := range loops {
		evs = append(evs, model.Event{Type: model.EvLoopSet, Loop: l.ID, Payload: model.MustPayload(l)})
		if !l.Shadow {
			evs = append(evs, model.Event{Type: model.EvLoopShadow, Loop: l.ID, Payload: model.MustPayload(model.Flag{On: false})})
		}
	}
	r.decree(evs...)
	r.eng = New(r.opts)
	return r
}

func (r *rig) decree(evs ...model.Event) {
	r.t.Helper()
	if _, err := r.store.Decree(context.Background(), authz.ForTest(r.t, "owner"), evs...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) set(key string, v float64) { r.sens.vals[key] = v }

func (r *rig) tick(at time.Duration) Report {
	r.t.Helper()
	r.now = t0.Add(at)
	rep, err := r.eng.Tick(context.Background(), r.now)
	if err != nil {
		r.t.Fatalf("tick at %s: %v", at, err)
	}
	return rep
}

func (r *rig) events(types ...string) []model.Event {
	evs, _ := r.store.Events(context.Background(), model.EventFilter{Types: types})
	return evs
}

func (r *rig) outcomes() map[int64]model.Outcome {
	out := map[int64]model.Outcome{}
	for _, e := range r.events(model.EvOutcome) {
		o, _ := outcome(e)
		out[o.Act] = o
	}
	return out
}

func (r *rig) runtime(id model.LoopID) model.Runtime {
	st, _ := r.store.State(context.Background())
	return st.Runtime[id]
}

func (r *rig) acts() []model.Acted {
	var out []model.Acted
	for _, e := range r.events(model.EvActed) {
		a, _ := acted(e)
		out = append(out, a)
	}
	return out
}

func (r *rig) vital(id model.LoopID) Vital {
	r.t.Helper()
	vs, err := r.eng.Vitals(context.Background(), r.now)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, v := range vs {
		if v.Loop.ID == id {
			return v
		}
	}
	r.t.Fatalf("no vital %s", id)
	return Vital{}
}

func types(evs []model.Event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

// loop is a polled loop (fake sensor, key = id) with a high-is-bad
// band and a generous escalate_after.
func loop(id string, comfort, viable float64, grants ...model.Grant) model.Loop {
	return model.Loop{
		ID: model.LoopID(id), Domain: model.Household, Title: strings.ToUpper(id[:1]) + id[1:], Unit: "u",
		Sensor:        model.SensorBinding{Kind: "fake", Params: map[string]string{"key": id}, Every: model.Duration(time.Minute)},
		Band:          &model.Band{Comfort: comfort, Viable: viable, Hysteresis: 0.5},
		EscalateAfter: 10,
		Grants:        grants,
	}
}

func signal(id string) model.Loop {
	l := loop(id, 0, 1)
	l.Band = nil
	return l
}

func grant(eff string, tier model.Tier, cooldown time.Duration) model.Grant {
	return model.Grant{Effector: eff, Tier: tier, Cooldown: model.Duration(cooldown)}
}

// ---- tests ----------------------------------------------------------

func TestNoBandEventInsideTheHysteresisGap(t *testing.T) {
	l := loop("bath", 10, 20)
	l.Shadow = true
	r := newRig(t, l)
	// x: .2 out; -.1, -.4 inside the gap (h = .5): still out; -.6 in;
	// -.1 still in; .1 out again.
	for i, v := range []float64{12, 9, 6, 4, 9, 11} {
		r.set("bath", v)
		r.tick(time.Duration(i) * time.Minute)
	}
	got := types(r.events(model.EvBandOut, model.EvBandIn, model.EvBandBreach))
	if want := []string{model.EvBandOut, model.EvBandIn, model.EvBandOut}; !reflect.DeepEqual(got, want) {
		t.Fatalf("band events %v, want %v", got, want)
	}
}

// R1: a shadow loop calls nothing, and shows the bounded trace a live
// one would leave — escalate_after acts, then held — with no question.
func TestShadowTraceIsBoundedAndAsksNothing(t *testing.T) {
	l := loop("bath", 10, 20,
		grant("notify", model.Remind, 0), grant("task", model.ActSilent, 0),
		grant("task", model.ActInform, 0), grant("task", model.Propose, 0))
	l.Shadow = true
	l.EscalateAfter = 3
	r := newRig(t, l)
	r.set("bath", 25)
	r.tick(0)
	if v := r.vital("bath"); !strings.HasPrefix(v.Next, "shadow: would ") {
		t.Errorf("next %q", v.Next)
	}
	var escalated []model.LoopID
	for i := 1; i < 8; i++ {
		escalated = append(escalated, r.tick(time.Duration(i)*time.Minute).Escalated...)
	}
	if n := len(r.notify.calls) + len(r.task.calls); n != 0 {
		t.Fatalf("shadow called effectors %d times", n)
	}
	as := r.acts()
	if len(as) != 3 {
		t.Fatalf("want escalate_after would-have-acts, got %d", len(as))
	}
	for _, a := range as {
		if !a.Shadow {
			t.Fatalf("acted without shadow: %+v", a)
		}
	}
	if !reflect.DeepEqual(escalated, []model.LoopID{"bath"}) || len(r.events(model.EvEscalated)) != 1 {
		t.Fatalf("escalated %v", escalated)
	}
	if n := len(r.events(model.EvProposed, model.EvOutcome)); n != 0 {
		t.Fatalf("shadow raised %d proposals/outcomes", n)
	}
	if v := r.vital("bath"); v.Next != "escalated" {
		t.Errorf("next %q", v.Next)
	}

	// Going live is a fresh start: the live loop acts at once.
	r.decree(model.Event{Type: model.EvLoopShadow, Loop: "bath", Payload: model.MustPayload(model.Flag{On: false})})
	if rt := r.runtime("bath"); rt.Acts != 0 || rt.Escalated {
		t.Fatalf("after shadow off: %+v", rt)
	}
	rep := r.tick(10 * time.Minute)
	if len(rep.Acts) != 1 || rep.Acts[0].Shadow || len(r.task.calls)+len(r.notify.calls) != 1 {
		t.Fatalf("live: acts %+v", rep.Acts)
	}
}

func TestCooldown(t *testing.T) {
	r := newRig(t, loop("bath", 10, 20, grant("notify", model.Remind, time.Hour)))
	r.set("bath", 15)
	r.tick(0)
	rep := r.tick(10 * time.Minute)
	if len(rep.Acts) != 0 || len(rep.Held) != 1 || rep.Held[0].Reason != "cooldown until 10:00" {
		t.Fatalf("at 10m: acts %+v held %+v", rep.Acts, rep.Held)
	}
	if v := r.vital("bath"); v.Next != "cooldown until 10:00" {
		t.Errorf("vitals next %q", v.Next)
	}
	r.tick(61 * time.Minute)
	if n := len(r.notify.calls); n != 2 {
		t.Fatalf("notify calls %d, want 2", n)
	}
	if got := r.notify.calls[0].Text; got != "Bath: 15 u (comfort 10)" {
		t.Errorf("default text %q", got)
	}
}

func TestOneProposalPerExcursionAndPendingActOnceRuns(t *testing.T) {
	r := newRig(t, loop("bath", 10, 20, grant("task", model.Propose, 0)))
	r.set("bath", 15)
	for i := range 3 {
		r.tick(time.Duration(i) * time.Minute)
	}
	ps := r.events(model.EvProposed)
	if len(ps) != 1 || len(r.task.calls) != 0 {
		t.Fatalf("proposals %d, task calls %d", len(ps), len(r.task.calls))
	}
	var p model.Proposal
	_ = json.Unmarshal(ps[0].Payload, &p)
	if p.Kind != "act-once" || len(p.Effect) != 1 || p.Effect[0].Type != model.EvActOnce {
		t.Fatalf("proposal %+v", p)
	}
	if _, err := r.store.Decide(context.Background(), authz.ForTest(t, "owner"), p.ID, "approve", ""); err != nil {
		t.Fatal(err)
	}
	rep := r.tick(3 * time.Minute)
	if len(r.task.calls) != 1 || len(rep.Acts) != 1 || rep.Acts[0].Shadow {
		t.Fatalf("approved act: calls %d, acts %+v", len(r.task.calls), rep.Acts)
	}
	if r.task.calls[0].Act != rep.Acts[0].Seq {
		t.Errorf("request named act %d, acted is %d", r.task.calls[0].Act, rep.Acts[0].Seq)
	}
	r.tick(4 * time.Minute) // pending carried out; proposal already raised
	if len(r.task.calls) != 1 || len(r.events(model.EvProposed)) != 1 {
		t.Fatalf("after: calls %d proposals %d", len(r.task.calls), len(r.events(model.EvProposed)))
	}
	// A new excursion asks again.
	r.set("bath", 0)
	r.tick(5 * time.Minute)
	r.set("bath", 15)
	r.tick(6 * time.Minute)
	if n := len(r.events(model.EvProposed)); n != 2 {
		t.Fatalf("second excursion: %d proposals", n)
	}
}

func budgetRig(t *testing.T, att float64) *rig {
	b := loop("attention", 3, 5)
	b.Domain, b.Budget = model.Self, true
	cost := func() model.Grant {
		g := grant("notify", model.Remind, 0)
		g.Cost = map[model.LoopID]float64{"attention": 1}
		return g
	}
	r := newRig(t, b, loop("a", 10, 20, cost()), loop("b", 10, 20, cost()), loop("c", 10, 20, cost()))
	r.set("attention", att)
	r.set("a", 13) // x .3
	r.set("b", 16) // x .6
	r.set("c", 22) // x 1.2, breach
	return r
}

func heldFor(rep Report, id model.LoopID) string {
	for _, h := range rep.Held {
		if h.Loop == id {
			return h.Reason
		}
	}
	return ""
}

func TestBudgetRefusalAndTheSoftRule(t *testing.T) {
	// 1.5 → c (breach) 2.5 → b 3.5, now outside comfort → a (x .3) held.
	r := budgetRig(t, 1.5)
	rep := r.tick(0)
	var who []model.LoopID
	for _, a := range rep.Acts {
		who = append(who, a.Loop)
	}
	if !reflect.DeepEqual(who, []model.LoopID{"c", "b"}) {
		t.Fatalf("acted %v", who)
	}
	if got := heldFor(rep, "a"); got != "attention budget: outside comfort" {
		t.Fatalf("a held %q", got)
	}
	// Between readings the budget carries the costs from the ledger.
	if v := r.vital("attention"); v.Estimate.Value != 3.5 {
		t.Errorf("attention estimate %g, want 3.5", v.Estimate.Value)
	}

	// 4.5: any act would pass the edge (5.5 > 5).
	r = budgetRig(t, 4.5)
	rep = r.tick(0)
	if len(rep.Acts) != 0 || len(r.notify.calls) != 0 {
		t.Fatalf("acted past the edge: %+v", rep.Acts)
	}
	for _, id := range []model.LoopID{"a", "b", "c"} {
		if got := heldFor(rep, id); got != "attention budget: would pass its viability edge" {
			t.Errorf("%s held %q", id, got)
		}
	}
}

func TestEscalationStopsActs(t *testing.T) {
	l := loop("bath", 10, 20, grant("notify", model.Remind, 0))
	l.EscalateAfter = 2
	r := newRig(t, l)
	r.set("bath", 15)
	r.tick(0)
	rep := r.tick(time.Minute)
	if !reflect.DeepEqual(rep.Escalated, []model.LoopID{"bath"}) {
		t.Fatalf("escalated %v", rep.Escalated)
	}
	ps := r.events(model.EvProposed)
	var p model.Proposal
	if len(ps) == 1 {
		_ = json.Unmarshal(ps[0].Payload, &p)
	}
	if p.Kind != "diagnose" {
		t.Fatalf("want one diagnose proposal, got %v", ps)
	}
	rep = r.tick(2 * time.Minute)
	if len(rep.Acts) != 0 || heldFor(rep, "bath") != "escalated" || len(r.notify.calls) != 2 {
		t.Fatalf("after escalation: acts %+v held %+v", rep.Acts, rep.Held)
	}
	if v := r.vital("bath"); v.Next != "escalated" {
		t.Errorf("next %q", v.Next)
	}
	r.set("bath", 0)
	r.tick(3 * time.Minute) // band.in ends the excursion
	r.set("bath", 15)
	r.tick(4 * time.Minute)
	if len(r.notify.calls) != 3 {
		t.Fatalf("new excursion: calls %d", len(r.notify.calls))
	}
}

func TestContextRules(t *testing.T) {
	car := loop("car", 0, 1, grant("notify", model.Remind, 0))
	car.Context = []model.ContextRule{{When: model.Condition{Loop: "snow", Op: ">", Value: 0}, Effect: model.Activate}}
	lawn := loop("lawn", 10, 20, grant("notify", model.Remind, 0))
	lawn.Context = []model.ContextRule{{When: model.Condition{Loop: "snow", Op: ">", Value: 0}, Effect: model.Pause}}
	tidy := loop("tidy", 10, 20, grant("notify", model.Remind, 0))
	tidy.Context = []model.ContextRule{{When: model.Condition{Loop: "guests", Op: "==", Value: 1}, Effect: model.Scale, Factor: 0.5}}
	r := newRig(t, signal("snow"), signal("guests"), car, lawn, tidy)
	r.set("car", 1) // not parked for snow: breach
	r.set("lawn", 15)
	r.set("tidy", 8) // in with comfort 10; x .6 with comfort 5, viable 10
	r.set("snow", 0)
	r.set("guests", 0)

	rep := r.tick(0)
	if acted := actLoops(rep); !reflect.DeepEqual(acted, []model.LoopID{"lawn"}) {
		t.Fatalf("no snow, no guests: acted %v", acted)
	}
	if v := r.vital("car"); !v.Dormant || v.Why != "no activate rule holds" {
		t.Errorf("car %+v", v)
	}
	if v := r.vital("tidy"); v.State != model.In || v.Band.Comfort != 10 {
		t.Errorf("tidy unscaled %+v", v)
	}

	r.set("snow", 1)
	r.set("guests", 1)
	rep = r.tick(time.Minute)
	if acted := actLoops(rep); !reflect.DeepEqual(acted, []model.LoopID{"car", "tidy"}) {
		t.Fatalf("snow and guests: acted %v (held %+v)", acted, rep.Held)
	}
	if v := r.vital("lawn"); !v.Dormant || v.Why != "paused while snow > 0" || !strings.HasPrefix(v.Next, "dormant") {
		t.Errorf("lawn %+v", v)
	}
	if v := r.vital("tidy"); v.Band.Comfort != 5 || v.Band.Viable != 10 || v.X != 0.6 {
		t.Errorf("tidy scaled %+v", v)
	}

	r.decree(model.Event{Type: model.EvLoopPaused, Loop: "tidy", Payload: model.MustPayload(model.Flag{On: true})})
	rep = r.tick(2 * time.Minute)
	if got := heldFor(rep, "tidy"); got != "dormant: paused by decision" {
		t.Errorf("tidy paused: %q", got)
	}
}

func actLoops(rep Report) []model.LoopID {
	var out []model.LoopID
	for _, a := range rep.Acts {
		out = append(out, a.Loop)
	}
	return out
}

func haircut() model.Loop {
	l := loop("haircut", 30, 45, grant("task", model.ActSilent, 0), grant("notify", model.Remind, 0))
	l.Sensor = model.SensorBinding{Kind: sensor.SelfReport, Params: map[string]string{"done_value": "0"}}
	l.Drift = model.Drift{Kind: model.Linear, Rate: 1, StaleAfter: model.Duration(24 * time.Hour)}
	return l
}

func TestStaleSelfReportOnlyAsksForAReading(t *testing.T) {
	r := newRig(t, haircut())
	ctx := context.Background()
	owner := authz.ForTest(t, "owner")
	if err := r.eng.Report(ctx, owner, "haircut", 40, true, t0.Add(-72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rep := r.tick(0) // 43 days, confidence 1/8
	if len(r.task.calls) != 0 || len(r.notify.calls) != 1 {
		t.Fatalf("task %d notify %d", len(r.task.calls), len(r.notify.calls))
	}
	if txt := r.notify.calls[0].Text; !strings.Contains(txt, "how is it now?") {
		t.Errorf("ask text %q", txt)
	}
	if a := rep.Acts[0]; a.Grant != 1 || a.Tier != model.Remind || a.Effector != "notify" {
		t.Errorf("act %+v", a)
	}
	if sensor := r.sens.reads; sensor != 0 {
		t.Errorf("a self-report loop was polled %d times", sensor)
	}

	// "done" is a reading: back to done_value, counted from now.
	if err := r.eng.Outcome(ctx, owner, rep.Acts[0].Seq, "done", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	said := r.events(model.EvOutcome)
	if last := said[len(said)-1]; last.Actor != (model.Actor{Kind: "human", Name: "owner"}) {
		t.Errorf("done attributed to %+v", last.Actor)
	}
	if last, _, _ := r.store.Last(ctx, "haircut"); !last.Reset || last.Value != 0 || last.By != "owner" {
		t.Errorf("done reading %+v", last)
	}
	r.tick(2 * time.Hour)
	if got := types(r.events(model.EvBandIn)); len(got) != 1 {
		t.Errorf("after done: %v", got)
	}
	if err := r.eng.Outcome(ctx, owner, 9999, "done", t0); err == nil {
		t.Error("outcome for a missing act accepted")
	}
	if err := r.eng.Report(ctx, owner, "nope", 1, false, t0); err == nil {
		t.Error("report on a missing loop accepted")
	}
	// R5: only a verified person is recorded as a human.
	if err := r.eng.Outcome(ctx, authz.Human{}, rep.Acts[0].Seq, "done", t0); !errors.Is(err, authz.ErrNotHuman) {
		t.Errorf("outcome without a human: %v", err)
	}
	if err := r.eng.Report(ctx, authz.Human{}, "haircut", 1, false, t0); !errors.Is(err, authz.ErrNotHuman) {
		t.Errorf("report without a human: %v", err)
	}
	for _, res := range []string{"delivered", "failed", "nope"} {
		if err := r.eng.Outcome(ctx, owner, rep.Acts[0].Seq, res, t0); err == nil {
			t.Errorf("a person reported %q", res)
		}
	}
	forged := model.Event{Type: model.EvOutcome, Loop: "haircut", Actor: model.Actor{Kind: "human", Name: "pod"},
		Payload: model.MustPayload(model.Outcome{Act: rep.Acts[0].Seq, Result: model.Done})}
	if _, err := r.store.Append(ctx, forged); err == nil {
		t.Error("Append recorded a human")
	}
}

func TestUnknownSensorKindFailsThatLoopNotTheTick(t *testing.T) {
	odd := loop("odd", 10, 20)
	odd.Sensor.Kind = "bogus"
	r := newRig(t, odd, loop("bath", 10, 20))
	r.set("bath", 5)
	r.tick(0)
	r.tick(time.Minute)
	if n := len(r.events(model.EvSensorFailed)); n != 1 {
		t.Fatalf("sensor.failed %d, want once per run of failures", n)
	}
	if obs, _ := r.store.Observations(context.Background(), "bath", t0, 0); len(obs) != 2 {
		t.Fatalf("bath observations %d", len(obs))
	}
	r.reg["bogus"] = r.sens
	r.set("odd", 5)
	r.tick(2 * time.Minute)
	r.tick(3 * time.Minute)
	if n := len(r.events(model.EvSensorOK)); n != 1 {
		t.Fatalf("sensor.ok %d", n)
	}
}

func TestPollsOnlyWhenThePeriodElapsed(t *testing.T) {
	l := loop("bath", 10, 20)
	l.Sensor.Every = model.Duration(10 * time.Minute)
	r := newRig(t, l)
	r.set("bath", 5)
	for i := range 12 {
		r.tick(time.Duration(i) * time.Minute)
	}
	if r.sens.reads != 2 {
		t.Fatalf("reads %d, want 2 (at 0 and 10m)", r.sens.reads)
	}
	// A new engine over the same store does not re-read at once.
	r.eng = New(r.opts)
	r.tick(12 * time.Minute)
	if r.sens.reads != 2 {
		t.Fatalf("restart re-read: %d", r.sens.reads)
	}
}

func TestTiersWordingAndEffectorErrors(t *testing.T) {
	txt := grant("notify", model.Remind, 0)
	txt.Params = map[string]string{"text": "{title} at {value}{unit}, comfort {comfort}, x={x}"}
	r := newRig(t,
		loop("a", 10, 20, txt),
		loop("b", 10, 20, grant("task", model.ActInform, 0)),
		loop("c", 10, 20, grant("task", model.ActSilent, 0)),
		loop("d", 10, 20, grant("notify", model.Remind, 0)))
	for _, k := range []string{"a", "b", "c", "d"} {
		r.set(k, 15)
	}
	worded := 0
	r.eng = New(Options{Store: r.store, Sensors: r.reg, Effectors: r.opts.Effectors,
		Word: func(_ context.Context, req effector.Request) (string, error) {
			worded++
			if req.Loop.ID == "d" {
				return "", errors.New("model unreachable")
			}
			if req.Loop.ID == "b" {
				return "reworded", nil
			}
			return req.Text, nil
		}})
	rep := r.tick(0)
	as := map[model.LoopID]model.Acted{}
	var tell model.Acted
	for _, e := range r.events(model.EvActed) {
		a, _ := acted(e)
		if a.Inform {
			tell = a
			continue
		}
		as[e.Loop] = a
	}
	if got := as["a"].Text; got != "A at 15u, comfort 10, x=0.5" {
		t.Errorf("a text %q", got)
	}
	var bAct Act
	for _, a := range rep.Acts {
		if a.Loop == "b" {
			bAct = a
		}
	}
	if b := as["b"]; b.Effector != "task" || b.Text != "reworded" || bAct.Ref != "task#1" {
		t.Errorf("b %+v %+v", b, bAct)
	}
	// R4: the act's outcome carries the Ref; the tell is its own act.
	outs := r.outcomes()
	if o := outs[bAct.Seq]; o.Result != model.Delivered || o.Ref != "task#1" {
		t.Errorf("b outcome %+v", o)
	}
	if tell.Effector != "notify" || tell.Grant != 0 || tell.Text != "reworded (task#1)" || bAct.InformSeq == 0 ||
		outs[bAct.InformSeq].Result != model.Delivered {
		t.Errorf("b's tell %+v (seq %d)", tell, bAct.InformSeq)
	}
	if rt := r.runtime("b"); rt.Acts != 1 {
		t.Errorf("b's tell counted as an act: %d", rt.Acts)
	}
	if got := as["d"].Text; got != "D: 15 u (comfort 10)" {
		t.Errorf("d fell back to %q", got)
	}
	if worded != 3 { // a, b (inform), d; never c (act-silent)
		t.Errorf("worded %d", worded)
	}
	// task: b, c; notify: a, b's inform, d.
	if len(r.task.calls) != 2 || len(r.notify.calls) != 3 {
		t.Errorf("task %d notify %d", len(r.task.calls), len(r.notify.calls))
	}

	r.task.err = errors.New("tasks app down")
	rep = r.tick(time.Minute)
	var errs int
	outs = r.outcomes()
	for _, a := range rep.Acts {
		if a.Err != "" {
			errs++
			if o := outs[a.Seq]; o.Result != model.Failed || o.Detail != "tasks app down" {
				t.Errorf("%s outcome %+v", a.Loop, o)
			}
		}
	}
	if errs != 2 || len(r.task.calls) != 4 || len(r.notify.calls) != 5 {
		t.Errorf("errors %d, task calls %d, notify %d (want each failed once, not retried, no tell)",
			errs, len(r.task.calls), len(r.notify.calls))
	}
	if rt := r.runtime("c"); rt.Acts != 2 {
		t.Errorf("a failed act must count (invariant 10): %d", rt.Acts)
	}
}

// scenario is a run touching every step: sensing, a failing sensor,
// bands, budgets, a proposal and its approval, escalation.
func scenario(t *testing.T) []model.Event {
	b := loop("attention", 3, 5)
	b.Domain, b.Budget = model.Self, true
	g := grant("notify", model.Remind, 2*time.Minute)
	g.Cost = map[model.LoopID]float64{"attention": 0.5}
	odd := loop("odd", 10, 20)
	odd.Sensor.Kind = "bogus"
	r := newRig(t, b, odd, loop("bath", 10, 20, g, grant("task", model.Propose, 0)), haircut())
	r.set("attention", 1)
	ctx := context.Background()
	if err := r.eng.Report(ctx, authz.ForTest(t, "owner"), "haircut", 31, false, t0); err != nil {
		t.Fatal(err)
	}
	for i, v := range []float64{15, 18, 22, 22, 12, 9, 4, 16, 16, 16, 16} {
		r.set("bath", v)
		rep := r.tick(time.Duration(i) * time.Minute)
		for _, a := range rep.Acts {
			if a.Proposal != "" {
				if _, err := r.store.Decide(ctx, authz.ForTest(t, "owner"), a.Proposal, "approve", ""); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	return r.events()
}

func TestTwoIdenticalRunsWriteIdenticalLedgers(t *testing.T) {
	a, b := scenario(t), scenario(t)
	ja, _ := json.MarshalIndent(a, "", " ")
	jb, _ := json.MarshalIndent(b, "", " ")
	if string(ja) != string(jb) {
		t.Fatalf("ledgers differ:\n%s\n---\n%s", ja, jb)
	}
	var seen = map[string]bool{}
	for _, e := range a {
		seen[e.Type] = true
	}
	for _, typ := range []string{model.EvBandOut, model.EvBandBreach, model.EvBandIn, model.EvActed,
		model.EvProposed, model.EvActOnce, model.EvSensorFailed, model.EvEscalated} {
		if !seen[typ] {
			t.Errorf("scenario never wrote %s", typ)
		}
	}
}

func TestRunStopsWithItsContext(t *testing.T) {
	r := newRig(t, loop("bath", 10, 20))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.eng.Run(ctx, time.Hour) // returns; a cancelled tick reads nothing
	if r.sens.reads != 0 || len(r.events(model.EvSensorFailed)) != 0 {
		t.Fatalf("reads %d", r.sens.reads)
	}
}
