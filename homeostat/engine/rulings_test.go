// Tests of the 2026-12-15 rulings (talos-config-geon.19) that the Quint
// model's findings forced: failed acts escalate (R1, invariant 10), the
// breach edge has hysteresis (R2), a yes does not outlive its excursion
// (R3), an act's identity is its acted seq (R4), and the token budget
// gates models (R9, invariant 8).
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/model"
)

// R1: an effector that always fails escalates; it is not retried
// forever.
func TestFailingEffectorEscalates(t *testing.T) {
	l := loop("bath", 10, 20, grant("task", model.ActSilent, 0))
	l.EscalateAfter = 2
	r := newRig(t, l)
	r.task.err = errors.New("tasks app down")
	r.set("bath", 15)
	var escalated []model.LoopID
	for i := range 6 {
		escalated = append(escalated, r.tick(time.Duration(i)*time.Minute).Escalated...)
	}
	if len(r.task.calls) != 2 {
		t.Fatalf("task called %d times, want escalate_after = 2", len(r.task.calls))
	}
	if !reflect.DeepEqual(escalated, []model.LoopID{"bath"}) {
		t.Fatalf("escalated %v", escalated)
	}
	ps := r.events(model.EvProposed)
	var p model.Proposal
	if len(ps) == 1 {
		_ = json.Unmarshal(ps[0].Payload, &p)
	}
	if p.Kind != diagnose || len(p.Effect) != 0 {
		t.Fatalf("want one diagnose proposal with no effect, got %+v", p)
	}
	for _, o := range r.outcomes() {
		if o.Result != model.Failed {
			t.Errorf("outcome %+v", o)
		}
	}
}

// R2: a variable hovering at its viability edge breaches once.
func TestBreachDoesNotFlapAroundTheEdge(t *testing.T) {
	l := loop("bath", 10, 20) // hysteresis .5
	l.Shadow = true
	r := newRig(t, l)
	// x: 1, .9, 1.05, .6 — all breach; .5 out; 1 breach again.
	for i, v := range []float64{20, 19, 20.5, 16, 15, 20} {
		r.set("bath", v)
		r.tick(time.Duration(i) * time.Minute)
	}
	got := types(r.events(model.EvBandOut, model.EvBandIn, model.EvBandBreach))
	if want := []string{model.EvBandBreach, model.EvBandOut, model.EvBandBreach}; !reflect.DeepEqual(got, want) {
		t.Fatalf("band events %v, want %v", got, want)
	}
}

// R3: at band.in the open act-once proposal expires, so a later yes is
// refused; and a yes that races the band.in is refused by Apply with a
// sentence a person can read.
func TestApprovalAfterRecoveryIsRefused(t *testing.T) {
	ctx := context.Background()
	owner := authz.ForTest(t, "owner")
	raise := func(r *rig, at time.Duration) string {
		t.Helper()
		r.set("bath", 15)
		rep := r.tick(at)
		if len(rep.Acts) != 1 || rep.Acts[0].Proposal == "" {
			t.Fatalf("no proposal: %+v", rep.Acts)
		}
		return rep.Acts[0].Proposal
	}

	r := newRig(t, loop("bath", 10, 20, grant("task", model.Propose, 0)))
	p := raise(r, 0)
	r.set("bath", 0)
	r.tick(time.Minute)
	st, _ := r.store.State(ctx)
	if got := st.Proposals[p].Status; got != "expired" {
		t.Fatalf("proposal %s after band.in, want expired", got)
	}
	if _, err := r.store.Decide(ctx, owner, p, "approve", ""); err == nil {
		t.Fatal("an expired act-once was approved")
	}

	// The race: the owner taps yes between band.in and the expiry.
	r = newRig(t, loop("bath", 10, 20, grant("task", model.Propose, 0)))
	p = raise(r, 0)
	var raced error
	r.store.after = func(e model.Event) {
		if e.Type == model.EvBandIn {
			_, raced = r.store.Decide(ctx, owner, p, "approve", "")
		}
	}
	r.set("bath", 0)
	r.tick(time.Minute)
	if !errors.Is(raced, model.ErrInBand) || raced.Error() != "bath is back in its band; nothing to do" {
		t.Fatalf("racing approval: %v", raced)
	}
	if rt := r.runtime("bath"); len(rt.Pending) != 0 {
		t.Fatalf("pending %+v", rt.Pending)
	}
	if len(r.task.calls) != 0 {
		t.Fatal("a stale yes acted")
	}
}

// R4: the effector is told the seq of the acted event appended before
// the call, even when another request appends while it runs; the
// outcome names the same seq; Request.State is the band state (R8).
func TestRequestActIsTheAppendedSeq(t *testing.T) {
	r := newRig(t, loop("bath", 10, 20, grant("task", model.ActInform, 0)))
	var other []int64
	during := func() {
		var wg sync.WaitGroup
		wg.Go(func() {
			e, err := r.store.Append(context.Background(), model.Event{
				Type: model.EvMetered, Actor: model.Model("m"),
				Payload: model.MustPayload(model.Metered{Model: "m", Role: "simple"}),
			})
			if err != nil {
				t.Error(err)
			}
			other = append(other, e.Seq)
		})
		wg.Wait()
	}
	r.task.during, r.notify.during = during, during
	r.set("bath", 22)
	rep := r.tick(0)
	if len(rep.Acts) != 1 || len(r.task.calls) != 1 || len(r.notify.calls) != 1 || len(other) != 2 {
		t.Fatalf("acts %+v, other %v", rep.Acts, other)
	}
	a := rep.Acts[0]
	if req := r.task.calls[0]; req.Act != a.Seq || req.State != model.Breach {
		t.Fatalf("task request act %d state %s; acted %d", req.Act, req.State, a.Seq)
	}
	if req := r.notify.calls[0]; req.Act != a.InformSeq || req.State != model.Breach {
		t.Fatalf("tell request act %d; acted %d", req.Act, a.InformSeq)
	}
	outs := r.outcomes()
	for _, seq := range []int64{a.Seq, a.InformSeq} {
		evs, _ := r.store.Events(context.Background(), model.EventFilter{AfterSeq: seq - 1, Limit: 1})
		if len(evs) != 1 || evs[0].Type != model.EvActed {
			t.Fatalf("seq %d is %+v, want acted", seq, evs)
		}
		if outs[seq].Result != model.Delivered {
			t.Errorf("outcome of %d: %+v", seq, outs[seq])
		}
	}
	if !(a.Seq < other[0] && other[0] < a.InformSeq && a.InformSeq < other[1]) {
		t.Errorf("order: act %d, tell %d, other %v", a.Seq, a.InformSeq, other)
	}
}

// R9 (invariant 8): models are allowed with no tokens loop, refused
// while it is unobserved or in breach.
func TestModelsAllowed(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, loop("bath", 10, 20))
	if !r.eng.ModelsAllowed(ctx, t0) {
		t.Fatal("no tokens loop: refused")
	}
	tok := loop("tokens", 1, 2) // usd
	tok.Domain, tok.Budget = model.Self, true
	r = newRig(t, tok)
	if r.eng.ModelsAllowed(ctx, t0) {
		t.Fatal("unobserved tokens: allowed")
	}
	r.set("tokens", 1.5)
	r.tick(0)
	if !r.eng.ModelsAllowed(ctx, t0) {
		t.Fatal("tokens out, not in breach: refused")
	}
	r.set("tokens", 2.5)
	r.tick(time.Minute)
	if r.eng.ModelsAllowed(ctx, t0.Add(time.Minute)) {
		t.Fatal("tokens in breach: allowed")
	}
	// Breach holds until x <= 1-h (h = .5): 1.6 is x .6.
	r.set("tokens", 1.6)
	r.tick(2 * time.Minute)
	if r.eng.ModelsAllowed(ctx, t0.Add(2*time.Minute)) {
		t.Fatal("tokens held in breach: allowed")
	}
	r.decree(model.Event{Type: model.EvLoopRetired, Loop: "tokens"})
	if !r.eng.ModelsAllowed(ctx, t0) {
		t.Fatal("retired tokens loop: refused")
	}
}

// The gate is asked before every model call, so it must not reach the
// network: it reads only the store, even when the tokens sensor is due
// (a tick reads it; the gate never does).
func TestModelsAllowedNeverReadsASensor(t *testing.T) {
	ctx := context.Background()
	tok := loop("tokens", 1, 2)
	tok.Domain, tok.Budget = model.Self, true
	r := newRig(t, tok)
	r.set("tokens", 0.5)
	r.tick(0)
	before := r.sens.reads
	// An hour on, the per-minute sensor is long due.
	if !r.eng.ModelsAllowed(ctx, t0.Add(time.Hour)) {
		t.Fatal("tokens in band: refused")
	}
	if n := r.sens.reads - before; n != 0 {
		t.Fatalf("the gate read a sensor %d times", n)
	}
}

// R13: a change of shadow, either way, drops approved acts not yet
// done and expires the loop's undecided act-once questions at the next
// tick.
func TestShadowChangeClearsPendingAndExpiresQuestions(t *testing.T) {
	ctx := context.Background()
	owner := authz.ForTest(t, "owner")
	shadow := func(on bool) model.Event {
		return model.Event{Type: model.EvLoopShadow, Loop: "bath", Payload: model.MustPayload(model.Flag{On: on})}
	}
	raise := func(r *rig, at time.Duration) string {
		t.Helper()
		rep := r.tick(at)
		if len(rep.Acts) != 1 || rep.Acts[0].Proposal == "" {
			t.Fatalf("no proposal: %+v", rep.Acts)
		}
		return rep.Acts[0].Proposal
	}

	// An open question, then the loop goes back into shadow.
	r := newRig(t, loop("bath", 10, 20, grant("task", model.Propose, 24*time.Hour)))
	r.set("bath", 15)
	p := raise(r, 0)
	r.decree(shadow(true))
	if got := r.runtime("bath").Stale; !reflect.DeepEqual(got, []string{p}) {
		t.Fatalf("stale after shadow on = %v, want [%s]", got, p)
	}
	r.tick(time.Minute)
	st, _ := r.store.State(ctx)
	if got := st.Proposals[p].Status; got != "expired" {
		t.Fatalf("proposal %s after the shadow change, want expired", got)
	}
	if got := r.runtime("bath").Stale; got != nil {
		t.Fatalf("stale after the tick = %v", got)
	}

	// An approved act not yet done does not survive the change.
	r = newRig(t, loop("bath", 10, 20, grant("task", model.Propose, 24*time.Hour)))
	r.set("bath", 15)
	p = raise(r, 0)
	if _, err := r.store.Decide(ctx, owner, p, "approve", ""); err != nil {
		t.Fatal(err)
	}
	if got := r.runtime("bath").Pending; len(got) != 1 {
		t.Fatalf("pending after approval = %v", got)
	}
	r.decree(shadow(true))
	if got := r.runtime("bath").Pending; got != nil {
		t.Fatalf("pending after shadow on = %v, want none", got)
	}
	r.decree(shadow(false))
	r.tick(time.Minute)
	if len(r.task.calls) != 0 {
		t.Fatalf("a yes crossed the shadow change: task called %d times", len(r.task.calls))
	}

	// A put-off question goes stale too; a decided one does not.
	r = newRig(t, loop("bath", 10, 20, grant("task", model.Propose, 24*time.Hour)))
	r.set("bath", 15)
	p = raise(r, 0)
	if _, err := r.store.Decide(ctx, owner, p, "defer", ""); err != nil {
		t.Fatal(err)
	}
	r.decree(shadow(true))
	r.tick(time.Minute)
	st, _ = r.store.State(ctx)
	if got := st.Proposals[p].Status; got != "expired" {
		t.Fatalf("put-off proposal %s after the shadow change, want expired", got)
	}
}
