// Steps 2, 3, 5 and 6 of a tick: estimates, context, candidates and the
// arbiter. Nothing here calls out of the process except the store, so
// Vitals can run the same code to say what a tick would do.
// Invariant 8 (budgets are loops) is kept in admit.
package engine

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
)

// view is one loop as this run sees it after steps 2 and 3.
type view struct {
	est model.Estimate
	// band is the effective band, after scale rules; nil for a signal.
	band    *model.Band
	x       float64
	urgency float64
	dormant bool
	why     string
}

// Steps 2 and 3. A budget's estimate also carries the costs of the
// acts taken since its last observation, read from the ledger, so a
// budget moves between readings and across restarts alike.
func (r *run) estimate() error {
	for _, id := range r.ids {
		l := r.st.Loops[id]
		est := l.Drift.Estimate(r.last[id], r.seen[id], r.now)
		if l.Budget && l.Band != nil && est.Known {
			spent, err := r.spent(id, r.last[id].At)
			if err != nil {
				return err
			}
			est.Value += toward(*l.Band) * spent
		}
		r.view[id] = &view{est: est}
	}
	for _, id := range r.ids {
		l, v := r.st.Loops[id], r.view[id]
		factor := 1.0
		var activates, activated bool
		for _, c := range l.Context {
			holds := r.holds(c.When)
			switch c.Effect {
			case model.Activate:
				activates = true
				activated = activated || holds
			case model.Pause:
				if holds && !v.dormant {
					v.dormant, v.why = true, "paused while "+cond(c.When)
				}
			case model.Scale:
				if holds {
					factor *= c.Factor
				}
			}
		}
		switch {
		case l.Paused:
			v.dormant, v.why = true, "paused by decision"
		case activates && !activated && !v.dormant:
			v.dormant, v.why = true, "no activate rule holds"
		}
		if l.Band != nil {
			b := l.Band.Scaled(factor)
			v.band = &b
			if v.est.Known {
				v.x = b.Excursion(v.est.Value)
				v.urgency = model.Urgency(l.Weight, v.x)
			}
		}
	}
	return nil
}

func (r *run) holds(c model.Condition) bool {
	t, ok := r.view[c.Loop]
	return ok && t.est.Known && c.Holds(t.est.Value)
}

func cond(c model.Condition) string {
	return fmt.Sprintf("%s %s %s", c.Loop, c.Op, num(c.Value))
}

// toward is +1 when the band's bad side is high, -1 when it is low:
// the direction a cost moves a budget.
func toward(b model.Band) float64 {
	if b.Viable > b.Comfort {
		return 1
	}
	return -1
}

// spent sums what real acts since `since` (inclusive: an act in the
// same instant as the reading counts) cost budget b. A shadow act sent
// nothing, a failed one reached nobody, and the tell after an
// act-inform is part of the act whose grant carries the cost.
func (r *run) spent(b model.LoopID, since time.Time) (float64, error) {
	evs, err := r.e.o.Store.Events(r.ctx, model.EventFilter{Types: []string{model.EvActed, model.EvOutcome}, Since: since})
	if err != nil {
		return 0, fmt.Errorf("budget %s: acts: %w", b, err)
	}
	cost := map[int64]float64{}
	for _, ev := range evs {
		if o, ok := outcome(ev); ok {
			if o.Result == model.Failed {
				delete(cost, o.Act)
			}
			continue
		}
		a, ok := acted(ev)
		if !ok || a.Shadow || a.Inform {
			continue
		}
		l, ok := r.st.Loops[ev.Loop]
		if !ok || a.Grant < 0 || a.Grant >= len(l.Grants) {
			continue
		}
		cost[ev.Seq] = l.Grants[a.Grant].Cost[b]
	}
	var sum float64
	for _, c := range cost {
		sum += c
	}
	return sum, nil
}

// cand is one grant the arbiter may admit.
type cand struct {
	loop  model.LoopID
	grant int
	// pending carries out an approved act.once; ask is the notify that
	// asks for a reading of a stale self-report loop.
	pending, ask bool
	score        float64
}

// Step 5.
func (r *run) candidates() ([]cand, []Held) {
	var cs []cand
	var held []Held
	hold := func(id model.LoopID, g int, why string) { held = append(held, Held{Loop: id, Grant: g, Reason: why}) }
	for _, id := range r.ids {
		l, v, rt := r.st.Loops[id], r.view[id], r.st.Runtime[id]
		if v.band == nil || !v.est.Known {
			continue
		}
		out := rt.State != model.In && rt.State != ""
		if !out && len(rt.Pending) == 0 {
			continue
		}
		if v.dormant {
			hold(id, -1, "dormant: "+v.why)
			continue
		}
		if rt.Escalated || rt.Acts >= limit(l) {
			hold(id, -1, "escalated")
			continue
		}
		mk := func(g int) (cand, bool) {
			if until, cool := r.cooling(l, rt, g); cool {
				hold(id, g, "cooldown until "+r.clock(until))
				return cand{}, false
			}
			return cand{loop: id, grant: g, score: score(v.urgency, l.Grants[g])}, true
		}
		if len(rt.Pending) > 0 {
			// Approved by a human: first, whatever the tier.
			for _, g := range rt.Pending {
				if c, ok := mk(g); ok {
					c.pending = true
					cs = append(cs, c)
				}
			}
			continue
		}
		if v.est.Confidence < 0.5 && l.Sensor.Kind == sensor.SelfReport {
			g := slices.IndexFunc(l.Grants, func(g model.Grant) bool { return g.Effector == notifyKind })
			if g < 0 {
				hold(id, -1, "stale reading and no notify grant to ask for one")
				continue
			}
			if c, ok := mk(g); ok {
				c.ask = true
				cs = append(cs, c)
			}
			continue
		}
		if len(l.Grants) == 0 {
			hold(id, -1, "out of band and nothing granted to move it")
			continue
		}
		for g, gr := range l.Grants {
			if gr.Tier == model.Propose && rt.Proposed && !l.Shadow {
				hold(id, g, "proposal open")
				continue
			}
			if c, ok := mk(g); ok {
				cs = append(cs, c)
			}
		}
	}
	return cs, held
}

func (r *run) cooling(l model.Loop, rt model.Runtime, g int) (time.Time, bool) {
	last, ok := rt.LastAct[g]
	if !ok || l.Grants[g].Cooldown <= 0 {
		return time.Time{}, false
	}
	until := last.Add(l.Grants[g].Cooldown.D())
	return until, r.now.Before(until)
}

// clock is a time as a human reads it on a vitals line.
func (r *run) clock(t time.Time) string {
	loc := r.e.o.Location
	t, now := t.In(loc), r.now.In(loc)
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}

// score is urgency × effect ÷ attention cost, the cost floored at 0.1.
func score(urgency float64, g model.Grant) float64 {
	eff := g.Effect
	if eff == 0 {
		eff = 1
	}
	return urgency * eff / math.Max(g.Cost[attention], 0.1)
}

// attention is the budget loop whose cost divides a candidate's score.
const attention model.LoopID = "attention"

// Step 6. Candidates go highest first (approved acts before all);
// do carries one out and says whether it consumed its costs. The
// working budget values move as acts are taken within the tick.
func (r *run) arbitrate(cs []cand, do func(cand) (bool, error), hold func(Held)) error {
	slices.SortStableFunc(cs, func(a, b cand) int {
		if a.pending != b.pending {
			if a.pending {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		if c := strings.Compare(string(a.loop), string(b.loop)); c != 0 {
			return c
		}
		return cmp.Compare(a.grant, b.grant)
	})
	work := map[model.LoopID]float64{}
	for _, id := range r.ids {
		work[id] = r.view[id].est.Value
	}
	done := map[model.LoopID]bool{}
	for _, c := range cs {
		if done[c.loop] {
			hold(Held{Loop: c.loop, Grant: c.grant, Reason: "one act per loop per tick"})
			continue
		}
		if why := r.admit(c, work); why != "" {
			hold(Held{Loop: c.loop, Grant: c.grant, Reason: why})
			continue
		}
		done[c.loop] = true
		charged, err := do(c)
		if err != nil {
			return err
		}
		if charged {
			for b, cost := range r.st.Loops[c.loop].Grants[c.grant].Cost {
				if bv, ok := r.view[b]; ok && bv.band != nil {
					work[b] += toward(*bv.band) * cost
				}
			}
		}
	}
	return nil
}

// admit is invariant 8: refuse an act that would leave a budget it
// costs at or past its viability edge; while such a budget is outside
// comfort, admit only a loop well out (x >= 0.5) or in breach. An act
// a human approved skips the second rule, never the first.
func (r *run) admit(c cand, work map[model.LoopID]float64) string {
	g := r.st.Loops[c.loop].Grants[c.grant]
	bs := make([]model.LoopID, 0, len(g.Cost))
	for b, cost := range g.Cost {
		if cost > 0 {
			bs = append(bs, b)
		}
	}
	slices.Sort(bs)
	v, state := r.view[c.loop], r.st.Runtime[c.loop].State
	for _, b := range bs {
		bv, ok := r.view[b]
		if !ok || bv.band == nil {
			continue // a budget with no band has no edge to pass
		}
		if !bv.est.Known {
			return string(b) + " budget: never observed"
		}
		now := work[b]
		if bv.band.Excursion(now+toward(*bv.band)*g.Cost[b]) >= 1 {
			return string(b) + " budget: would pass its viability edge"
		}
		if !c.pending && bv.band.Excursion(now) > 0 && v.x < 0.5 && state != model.Breach {
			return string(b) + " budget: outside comfort"
		}
	}
	return ""
}
