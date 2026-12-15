// Package adapt is the homeostat's adapt level: after the ticks, it
// looks at how the loops and the nudges actually behaved and either
// tunes a parameter on the closed list or asks the owner.
//
// The line is invariant 3, and it is absolute. The system changes two
// numbers on its own — a linear loop's drift.rate and a grant's effect —
// through the `tuned` event, which model.State.Apply refuses for any
// other field. Everything else (bands, cooldowns, tiers, sensors,
// retiring a loop) is a proposal whose effect only a person's decision
// appends. An Adapter holds no authz.Human, so it cannot decide; it only
// ever appends `tuned` and `proposed`.
//
// Run calls no model (invariant 12) and is deterministic: it judges the
// ledger and the observations as they stood at the start of the local
// day, so every run in one day over one ledger decides the same, and a
// second run finds its own work done and adds nothing.
//
// The rules, each its own function with its constants beside it:
// tuneRate and tuneEffect (tune.go), retire, widen and hours
// (propose.go). The caps every tune obeys are here: step and the
// one-a-week check in Run.
package adapt

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

// Actor is who every adapt event is attributed to.
var Actor = model.System("adapt")

// The caps on tuning (invariant 3's closed list stays small in effect,
// too) and on the owner's attention.
const (
	// MaxStep is the most one tune moves a value, as a share of it.
	MaxStep = 0.2
	// Range bounds a tuned value to [set/Range, set·Range], where set is
	// what the loop's last loop.set said: tuning refines the owner's
	// number, it does not replace it.
	Range = 2.0
	// TuneDays: at most one tuned per loop in this many local days
	// (today and the six before), whichever field.
	TuneDays = 7
	// MaxOpen is how many adapt proposals may wait on the owner at once
	// (open or put off): the owner's attention is a budget.
	MaxOpen = 2
	// QuietDays: a kind of question about a loop is not asked again
	// within this many days of the last one, whatever its answer.
	QuietDays = 30
)

// Adapter runs the adapt level over one store.
type Adapter struct {
	store model.Store
	loc   *time.Location
	mu    sync.Mutex
}

// Option configures an Adapter.
type Option func(*Adapter)

// WithLocation is where the day begins; the default is UTC.
func WithLocation(loc *time.Location) Option {
	return func(a *Adapter) {
		if loc != nil {
			a.loc = loc
		}
	}
}

// New is an Adapter over store.
func New(store model.Store, opts ...Option) *Adapter {
	a := &Adapter{store: store, loc: time.UTC}
	for _, o := range opts {
		o(a)
	}
	return a
}

// Report is what one run did.
type Report struct {
	// Day is the local midnight the run judged the ledger at.
	Day time.Time
	// Tuned are the tuned events appended.
	Tuned []Tuning
	// Proposed are the proposals raised.
	Proposed []model.Proposal
	// Held are proposals found but not raised: MaxOpen were waiting.
	Held []model.Proposal
	// Hours are loops whose nudges the owner answers at a consistent
	// time other than when they are sent. No loop field can hold an
	// hour yet, so this is reported, neither tuned nor proposed.
	Hours []Hour
}

// Tuning is one tuned event: the loop and its payload.
type Tuning struct {
	Loop model.LoopID
	model.Tuned
}

// Run judges the ledger once at the start of now's local day.
func (a *Adapter) Run(ctx context.Context, now time.Time) (Report, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	y, m, d := now.In(a.loc).Date()
	r := &run{a: a, ctx: ctx, day: time.Date(y, m, d, 0, 0, 0, 0, a.loc)}
	rep := Report{Day: r.day}
	if err := r.load(); err != nil {
		return rep, err
	}

	recent, err := r.tunedSince(r.days(-(TuneDays - 1)))
	if err != nil {
		return rep, err
	}
	for _, id := range r.ids {
		if recent[id] {
			continue
		}
		t, ok, err := r.tune(id)
		if err != nil {
			return rep, fmt.Errorf("adapt: loop %s: %w", id, err)
		}
		if !ok {
			continue
		}
		if _, err := a.store.Append(ctx, model.Event{
			Type: model.EvTuned, Level: model.Adapt, Loop: id, Actor: Actor, Payload: model.MustPayload(t),
		}); err != nil {
			return rep, fmt.Errorf("adapt: tune %s: %w", id, err)
		}
		rep.Tuned = append(rep.Tuned, Tuning{Loop: id, Tuned: t})
	}

	// A proposal's loop.set carries the loop as it is now, tunes
	// included, so approving it does not undo them.
	if len(rep.Tuned) > 0 {
		if err := r.load(); err != nil {
			return rep, err
		}
	}
	ps, err := r.proposals()
	if err != nil {
		return rep, err
	}
	waiting := r.waiting()
	for _, p := range ps {
		if waiting >= MaxOpen {
			rep.Held = append(rep.Held, p)
			continue
		}
		if _, err := a.store.Append(ctx, model.Event{
			Type: model.EvProposed, Level: model.Adapt, Loop: p.Loop, Actor: Actor, Payload: model.MustPayload(p),
		}); err != nil {
			return rep, fmt.Errorf("adapt: propose %s: %w", p.ID, err)
		}
		rep.Proposed = append(rep.Proposed, p)
		waiting++
	}

	rep.Hours, err = r.hours()
	return rep, err
}

// run is one Run's working state.
type run struct {
	a   *Adapter
	ctx context.Context
	day time.Time
	st  model.State
	ids []model.LoopID
}

func (r *run) load() error {
	st, err := r.a.store.State(r.ctx)
	if err != nil {
		return fmt.Errorf("adapt: state: %w", err)
	}
	r.st, r.ids = st, nil
	for id, l := range st.Loops {
		if !l.Retired {
			r.ids = append(r.ids, id)
		}
	}
	slices.Sort(r.ids)
	return nil
}

// days is local midnight n days from the run's day.
func (r *run) days(n int) time.Time { return r.day.AddDate(0, 0, n) }

// events are the loop's events of types at or after since and before
// the run's day: what the run judges.
func (r *run) events(loop model.LoopID, since time.Time, types ...string) ([]model.Event, error) {
	evs, err := r.a.store.Events(r.ctx, model.EventFilter{Loop: loop, Types: types, Since: since})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(evs, func(e model.Event) bool { return !e.At.Before(r.day) }), nil
}

func (r *run) tunedSince(since time.Time) (map[model.LoopID]bool, error) {
	evs, err := r.a.store.Events(r.ctx, model.EventFilter{Types: []string{model.EvTuned}, Since: since})
	if err != nil {
		return nil, fmt.Errorf("adapt: tuned: %w", err)
	}
	out := map[model.LoopID]bool{}
	for _, e := range evs {
		out[e.Loop] = true
	}
	return out, nil
}

// lastSet is the loop as its last loop.set said: the owner's numbers,
// which tuning stays within Range of.
func (r *run) lastSet(id model.LoopID) (model.Loop, error) {
	evs, err := r.a.store.Events(r.ctx, model.EventFilter{Loop: id, Types: []string{model.EvLoopSet}, Desc: true, Limit: 1})
	if err != nil {
		return model.Loop{}, err
	}
	if len(evs) == 0 {
		return r.st.Loops[id], nil
	}
	var l model.Loop
	if err := json.Unmarshal(evs[0].Payload, &l); err != nil {
		return model.Loop{}, fmt.Errorf("loop.set %d: %w", evs[0].Seq, err)
	}
	return l, nil
}

// waiting counts adapt proposals still waiting on the owner.
func (r *run) waiting() int {
	n := 0
	for _, p := range r.st.Proposals {
		if p.By == Actor && (p.Status == "open" || p.Status == "deferred") {
			n++
		}
	}
	return n
}

// step moves cur toward target by at most MaxStep of cur, and keeps the
// result within Range of anchor; ok is false when that is no move
// toward target at all (already at a cap, or the target is cur).
func step(cur, target, anchor float64) (float64, bool) {
	lo, hi := order(cur*(1-MaxStep), cur*(1+MaxStep))
	alo, ahi := order(anchor/Range, anchor*Range)
	next := clamp(clamp(clamp(target, lo, hi), alo, ahi), lo, hi)
	next = round(next)
	if (next-cur)*(target-cur) <= 0 || math.Abs(next-cur) < 1e-9 {
		return cur, false
	}
	return next, true
}

func order(a, b float64) (float64, float64) {
	if a > b {
		return b, a
	}
	return a, b
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

// round keeps six significant digits, so a tuned value reads plainly in
// the ledger; it never takes a step past its cap by more than that.
func round(v float64) float64 {
	f, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'g', 6, 64), 64)
	return f
}

func median(vs []float64) float64 {
	s := slices.Clone(vs)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func num(v float64) string { return strconv.FormatFloat(v, 'g', 4, 64) }
