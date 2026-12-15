// Package engine is the homeostat's deterministic tick: sense, estimate,
// context, band state, candidates, arbitration, acts by tier, and
// escalation — "Engine semantics" in docs/desired-state/domain-model.md.
//
// A tick takes its time from the caller, calls no model of its own
// (invariant 12; Options.Word is the one, optional, hook, asked after
// arbitration and replaced by a template on any failure), starts no
// goroutine, and writes only through model.Store, so that two runs
// over the same ledger and the same readings append the same events.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
)

// Options wires an Engine. Store is required; the rest may be zero.
type Options struct {
	Store     model.Store
	Sensors   sensor.Registry
	Effectors effector.Registry
	Secrets   model.Secrets
	// Word may reword a notification after arbitration; nil or an error means the template.
	Word     func(ctx context.Context, req effector.Request) (string, error)
	Location *time.Location // for "today"; nil means UTC
}

// Engine runs ticks over one store. Its methods that write hold one
// lock, so the engine's own appends never interleave; Vitals does not
// take it, so a page never waits for an effector.
type Engine struct {
	o  Options
	mu sync.Mutex
}

func New(o Options) *Engine {
	if o.Location == nil {
		o.Location = time.UTC
	}
	return &Engine{o: o}
}

// component is the system actor every engine event is attributed to.
const component = "engine"

// Report is what one tick did.
type Report struct {
	At     time.Time
	Sensed []Sensed
	Bands  []BandMove
	Acts   []Act
	Held   []Held
	// Escalated are the loops that escalated in this tick.
	Escalated []model.LoopID
	// Agents are the approved agent sessions this tick dealt with
	// (agents.go).
	Agents []AgentAct
}

// Sensed is one sensor read; Err is set when it failed.
type Sensed struct {
	Loop  model.LoopID
	Value float64
	Err   string
}

// BandMove is one band event the tick appended.
type BandMove struct {
	Loop     model.LoopID
	From, To model.BandState
	X        float64
}

// Act is one admitted candidate: an act, a would-have-acted (Shadow),
// or a proposal raised instead of acting (Proposal set). Ref and Err
// are what the act's outcome event says.
type Act struct {
	Loop     model.LoopID
	Grant    int
	Effector string
	Tier     model.Tier
	Shadow   bool
	Proposal string
	Text     string
	Ref      string
	Err      string
	// Seq is the acted event's; 0 for a proposal.
	Seq int64
	// InformSeq is the acted event of the tell after a successful
	// act-inform act (0 if none), and InformErr its failure.
	InformSeq int64
	InformErr string
}

// Held is a candidate the arbiter did not admit, or a loop that is out
// and has none. Grant is -1 when the reason holds the whole loop.
type Held struct {
	Loop   model.LoopID
	Grant  int
	Reason string
}

// Tick runs the eight steps once at now.
func (e *Engine) Tick(ctx context.Context, now time.Time) (Report, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	rep := Report{At: now}
	r, err := e.begin(ctx, now, false)
	if err != nil {
		return rep, err
	}
	if err := r.expireStale(); err != nil {
		return rep, err
	}
	if err := r.sense(&rep); err != nil {
		return rep, err
	}
	if err := r.estimate(); err != nil {
		return rep, err
	}
	if err := r.bands(&rep); err != nil {
		return rep, err
	}
	// Approved sessions go before any loop acts, once the budgets are
	// this tick's own estimates.
	if err := r.agents(&rep); err != nil {
		return rep, err
	}
	cands, held := r.candidates()
	rep.Held = held
	err = r.arbitrate(cands, func(c cand) (bool, error) {
		a, charged, err := r.act(c)
		if err != nil {
			return false, err
		}
		rep.Acts = append(rep.Acts, a)
		return charged, nil
	}, func(h Held) { rep.Held = append(rep.Held, h) })
	if err != nil {
		return rep, err
	}
	esc, err := r.escalate()
	rep.Escalated = esc
	return rep, err
}

// Run ticks now and then every interval until ctx ends. It is the only
// place the engine reads the wall clock, and the only goroutine it
// needs (the caller's).
func (e *Engine) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := e.Tick(ctx, time.Now()); err != nil && ctx.Err() == nil {
			slog.Warn("homeostat tick", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Report stores a verified person's reading of a self-report loop.
// Self-reports are trusted (a stated limit) but attributed: the
// observation's By is who.Name().
func (e *Engine) Report(ctx context.Context, who authz.Human, loop model.LoopID, value float64, reset bool, now time.Time) error {
	if !who.Valid() {
		return fmt.Errorf("loop %q: report: %w", loop, authz.ErrNotHuman)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	st, err := e.o.Store.State(ctx)
	if err != nil {
		return err
	}
	l, ok := st.Loops[loop]
	if !ok || l.Retired {
		return fmt.Errorf("loop %q: no such loop", loop)
	}
	if l.Sensor.Kind != sensor.SelfReport {
		return fmt.Errorf("loop %q: sensor is %s, not %s", loop, l.Sensor.Kind, sensor.SelfReport)
	}
	return e.o.Store.Observe(ctx, model.Observation{
		Loop: loop, At: now, Value: value, Source: sensor.SelfReport, By: who.Name(), Reset: reset,
	})
}

// Outcome records what a verified person says became of an act: done,
// snoozed or ignored (delivered and failed are the engine's own, right
// after the act). It is witnessed, not appended: only a person is
// recorded as a human (Store.Witness). "done" on a self-report loop is
// also a reading: the variable is back at the sensor's done_value
// (default 0) and a linear drift counts from now.
func (e *Engine) Outcome(ctx context.Context, who authz.Human, act int64, result string, now time.Time) error {
	if !who.Valid() {
		return fmt.Errorf("outcome: %w", authz.ErrNotHuman)
	}
	switch result {
	case model.Done, model.Snoozed, model.Ignored:
	default:
		return fmt.Errorf("outcome %q: want done, snoozed or ignored", result)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	evs, err := e.o.Store.Events(ctx, model.EventFilter{Types: []string{model.EvActed}, AfterSeq: act - 1, Limit: 1})
	if err != nil {
		return err
	}
	if len(evs) == 0 || evs[0].Seq != act {
		return fmt.Errorf("outcome: no act %d", act)
	}
	st, err := e.o.Store.State(ctx)
	if err != nil {
		return err
	}
	l, ok := st.Loops[evs[0].Loop]
	if !ok || l.Retired {
		return fmt.Errorf("outcome: act %d: loop %q is gone", act, evs[0].Loop)
	}
	var reading *model.Observation
	if result == "done" && l.Sensor.Kind == sensor.SelfReport {
		v, err := DoneValue(l)
		if err != nil {
			return err
		}
		reading = &model.Observation{Loop: l.ID, At: now, Value: v, Source: sensor.SelfReport, By: who.Name(), Reset: true}
	}
	if _, err := e.o.Store.Witness(ctx, who, model.Event{
		At: now, Level: model.Regulate, Type: model.EvOutcome, Loop: l.ID,
		Payload: model.MustPayload(model.Outcome{Act: act, Result: result}),
	}); err != nil {
		return err
	}
	if reading != nil {
		return e.o.Store.Observe(ctx, *reading)
	}
	return nil
}

// DoneValue is the reading a "done" puts on a self-report loop: the
// sensor's done_value param, 0 when it has none.
func DoneValue(l model.Loop) (float64, error) {
	s, ok := l.Sensor.Params["done_value"]
	if !ok || s == "" {
		return 0, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("loop %q: sensor done_value %q: not a number", l.ID, s)
	}
	return v, nil
}

// ---- one run --------------------------------------------------------

// run is the working state of one Tick or one Vitals. st is a clone of
// the store's state with every event this run appended applied to it,
// so later steps see earlier ones without re-reading the store.
type run struct {
	e    *Engine
	ctx  context.Context
	now  time.Time
	dry  bool // Vitals: apply events locally, store and call nothing
	st   model.State
	ids  []model.LoopID
	last map[model.LoopID]model.Observation
	seen map[model.LoopID]bool
	view map[model.LoopID]*view
}

func (e *Engine) begin(ctx context.Context, now time.Time, dry bool) (*run, error) {
	if e.o.Store == nil {
		return nil, errors.New("engine: no store")
	}
	st, err := e.o.Store.State(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: state: %w", err)
	}
	r := &run{
		e: e, ctx: ctx, now: now, dry: dry, st: st.Clone(),
		last: map[model.LoopID]model.Observation{},
		seen: map[model.LoopID]bool{},
		view: map[model.LoopID]*view{},
	}
	for id, l := range r.st.Loops {
		if !l.Retired {
			r.ids = append(r.ids, id)
		}
	}
	slices.Sort(r.ids)
	return r, nil
}

// emit appends one system event and applies it to the run's state.
func (r *run) emit(typ string, loop model.LoopID, payload any) (model.Event, error) {
	ev := model.Event{At: r.now, Level: model.LevelOf(typ), Type: typ, Loop: loop, Actor: model.System(component)}
	if payload != nil {
		ev.Payload = model.MustPayload(payload)
	}
	if r.dry {
		ev.Seq = r.st.Seq + 1
	} else {
		out, err := r.e.o.Store.Append(r.ctx, ev)
		if err != nil {
			return ev, fmt.Errorf("append %s %s: %w", typ, loop, err)
		}
		ev = out
	}
	if err := r.st.Apply(ev); err != nil {
		return ev, fmt.Errorf("apply %s %s: %w", typ, loop, err)
	}
	return ev, nil
}

// Step 1. A loop is read when its period has elapsed since its last
// observation in the store, so a restart does not re-read everything.
func (r *run) sense(rep *Report) error {
	for _, id := range r.ids {
		if err := r.ctx.Err(); err != nil {
			return err // a cancelled read is not a sensor failure
		}
		l := r.st.Loops[id]
		last, ok, err := r.e.o.Store.Last(r.ctx, id)
		if err != nil {
			return fmt.Errorf("loop %s: last observation: %w", id, err)
		}
		if ok {
			r.last[id], r.seen[id] = last, true
		}
		if r.dry || l.Sensor.Kind == sensor.SelfReport || l.Sensor.Every <= 0 {
			continue
		}
		if ok && r.now.Sub(last.At) < l.Sensor.Every.D() {
			continue
		}
		v, rerr := r.e.o.Sensors.Read(r.ctx, l.Sensor, r.e.o.Secrets)
		failing := r.st.Runtime[id].SensorFailing
		if rerr != nil {
			rep.Sensed = append(rep.Sensed, Sensed{Loop: id, Err: rerr.Error()})
			if !failing {
				if _, err := r.emit(model.EvSensorFailed, id, model.Text{Text: rerr.Error()}); err != nil {
					return err
				}
			}
			continue
		}
		o := model.Observation{Loop: id, At: r.now, Value: v, Source: l.Sensor.Kind}
		if err := r.e.o.Store.Observe(r.ctx, o); err != nil {
			return fmt.Errorf("loop %s: observe: %w", id, err)
		}
		r.last[id], r.seen[id] = o, true
		rep.Sensed = append(rep.Sensed, Sensed{Loop: id, Value: v})
		if failing {
			if _, err := r.emit(model.EvSensorOK, id, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// Step 4. Band events only on a change of model.NextState.
func (r *run) bands(rep *Report) error {
	for _, id := range r.ids {
		v := r.view[id]
		if v.band == nil || !v.est.Known {
			continue
		}
		prev := r.st.Runtime[id].State
		if prev == "" {
			prev = model.In
		}
		next := model.NextState(prev, v.x, v.band.Hysteresis)
		if next == prev {
			continue
		}
		typ := map[model.BandState]string{model.In: model.EvBandIn, model.Out: model.EvBandOut, model.Breach: model.EvBandBreach}[next]
		if _, err := r.emit(typ, id, model.BandChange{X: v.x, Value: v.est.Value}); err != nil {
			return err
		}
		if rep != nil {
			rep.Bands = append(rep.Bands, BandMove{Loop: id, From: prev, To: next, X: v.x})
		}
		if next == model.In {
			if err := r.expireActOnce(id); err != nil {
				return err
			}
		}
	}
	return nil
}

// expireActOnce: a yes must not outlive its excursion (Quint FINDING
// 4). At band.in every undecided act-once proposal of the loop expires;
// State.Apply also refuses an act.once for a loop in its band, which
// covers a decision racing this tick.
func (r *run) expireActOnce(id model.LoopID) error {
	var ps []string
	for pid, p := range r.st.Proposals {
		if p.Loop == id && p.Kind == actOnce && (p.Status == "open" || p.Status == "deferred") {
			ps = append(ps, pid)
		}
	}
	slices.Sort(ps)
	for _, pid := range ps {
		if _, err := r.emit(model.EvProposalExpired, id, model.Ref{ID: pid}); err != nil {
			return err
		}
	}
	return nil
}

// expireStale (R13): an act-once question asked before the loop's
// shadow last changed is about the other side of that change; it
// expires at the first tick after it, in sorted order.
func (r *run) expireStale() error {
	for _, id := range r.ids {
		for _, pid := range slices.Clone(r.st.Runtime[id].Stale) {
			if p := r.st.Proposals[pid]; p.Status != "open" && p.Status != "deferred" {
				continue
			}
			if _, err := r.emit(model.EvProposalExpired, id, model.Ref{ID: pid}); err != nil {
				return err
			}
		}
	}
	return nil
}

// Step 8 (invariant 10): a loop that acted escalate_after times in one
// excursion stops and asks. Acts counts every act, shadow and failed
// included, so a failing effector escalates and a shadow loop shows the
// bounded trace a live one would leave. A shadow loop escalates without
// asking: its diagnose question belongs to the live loop, if any.
func (r *run) escalate() ([]model.LoopID, error) {
	var out []model.LoopID
	for _, id := range r.ids {
		l, rt := r.st.Loops[id], r.st.Runtime[id]
		if rt.Escalated || rt.State == model.In || rt.Acts < limit(l) {
			continue
		}
		if _, err := r.emit(model.EvEscalated, id, model.Escalated{
			Acts: rt.Acts, Reason: fmt.Sprintf("acted %d times in this excursion without returning to band", rt.Acts),
		}); err != nil {
			return out, err
		}
		out = append(out, id)
		if l.Shadow {
			continue
		}
		v := r.view[id]
		p := model.Proposal{
			ID:    r.proposalID(diagnose, id, -1),
			Kind:  diagnose,
			Loop:  id,
			Title: fmt.Sprintf("%s stays out of band after %d acts: what is wrong?", l.Title, rt.Acts),
			Why:   "The loop stopped acting (escalate_after reached). Its acts are not moving the variable; the sensor, the band or the grants may be wrong.",
			Evidence: []model.Fact{
				{Label: "value", Value: num(v.est.Value) + unitSuffix(l.Unit)},
				{Label: "comfort", Value: num(v.band.Comfort)},
				{Label: "viable", Value: num(v.band.Viable)},
				{Label: "x", Value: num(v.x)},
				{Label: "acts", Value: strconv.Itoa(rt.Acts)},
			},
		}
		if _, err := r.emit(model.EvProposed, id, p); err != nil {
			return out, err
		}
	}
	return out, nil
}

func limit(l model.Loop) int {
	if l.EscalateAfter > 0 {
		return l.EscalateAfter
	}
	return 3
}

// proposalID is derived, not random, so that identical runs write
// identical ledgers. A loop raises at most one proposal of a kind per
// tick, so kind, loop, grant and time are unique.
func (r *run) proposalID(kind string, loop model.LoopID, grant int) string {
	return model.DerivedID(kind, string(loop), strconv.Itoa(grant), strconv.FormatInt(r.now.UnixNano(), 10))
}

// ModelsAllowed is invariant 8's gate on model calls, for cmd to wire
// into the llm client: true when there is no live `tokens` loop; false
// when there is one and it is unobserved or in breach as a tick at now
// would see it. It reads only the store; any error says no.
func (e *Engine) ModelsAllowed(ctx context.Context, now time.Time) bool {
	r, err := e.begin(ctx, now, true)
	if err != nil {
		return false
	}
	if !slices.Contains(r.ids, tokens) {
		return true
	}
	if r.sense(nil) != nil || r.estimate() != nil {
		return false
	}
	v := r.view[tokens]
	switch {
	case !v.est.Known:
		return false
	case v.band == nil:
		return true // a signal has no breach
	}
	return model.NextState(r.st.Runtime[tokens].State, v.x, v.band.Hysteresis) != model.Breach
}

// diagnose is the proposal kind escalation raises. It has no Effect:
// approving it records that the owner saw it; the fix is theirs.
const diagnose = "diagnose"

// tokens is the budget loop of model spend.
const tokens model.LoopID = "tokens"
