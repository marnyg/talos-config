// The two tunes on invariant 3's closed list: a linear loop's
// drift.rate and a grant's effect. Each moves only on evidence that
// contradicts the current value, by at most MaxStep, within Range of
// the owner's number, at most once a week per loop (adapt.go).
package adapt

import (
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
)

// The drift.rate rule.
const (
	// rateDays of observations are judged.
	rateDays = 14
	// rateMin daily steps are needed: a week's evidence.
	rateMin = 7
	// rateDeadband: a median within this share of the rate agrees with it.
	rateDeadband = 0.1
)

// The grant.effect rule.
const (
	// effectDays of acts are judged.
	effectDays = 28
	// effectMin delivered acts are needed.
	effectMin = 4
	// effectPrior is how many acts' weight the current effect keeps in
	// the smoothed share.
	effectPrior = 2
	// effectDeadband: a smoothed share this close to the effect agrees.
	effectDeadband = 0.05
)

// tune is the one tune a loop gets this run, if any: its drift rate
// first, then its grants in order.
func (r *run) tune(id model.LoopID) (model.Tuned, bool, error) {
	l := r.st.Loops[id]
	set, err := r.lastSet(id)
	if err != nil {
		return model.Tuned{}, false, err
	}
	if t, ok, err := r.tuneRate(l, set); err != nil || ok {
		return t, ok, err
	}
	if len(l.Grants) == 0 {
		return model.Tuned{}, false, nil
	}
	evs, err := r.events(id, r.days(-effectDays), model.EvActed, model.EvOutcome, model.EvBandIn)
	if err != nil {
		return model.Tuned{}, false, err
	}
	for g := range l.Grants {
		if t, ok, err := r.tuneEffect(l, set, g, evs); err != nil || ok {
			return t, ok, err
		}
	}
	return model.Tuned{}, false, nil
}

// tuneRate: a linear loop with a polled sensor (never a self-report:
// a "days since" loop's rate is 1 by definition) whose readings over
// rateDays rise at a median daily rate that differs from the drift
// rate by more than rateDeadband moves its rate toward that median.
// Daily steps are between the last readings of consecutive local days;
// the median ignores the odd reset.
func (r *run) tuneRate(l, set model.Loop) (model.Tuned, bool, error) {
	cur := l.Drift.Rate
	if l.Drift.Kind != model.Linear || cur == 0 || l.Sensor.Kind == sensor.SelfReport || l.Sensor.Every <= 0 {
		return model.Tuned{}, false, nil
	}
	obs, err := r.a.store.Observations(r.ctx, l.ID, r.days(-rateDays), 0)
	if err != nil {
		return model.Tuned{}, false, err
	}
	var daily []model.Observation
	for _, o := range obs {
		if !o.At.Before(r.day) {
			break
		}
		if n := len(daily); n > 0 && sameDay(daily[n-1].At, o.At, r.a.loc) {
			daily[n-1] = o
		} else {
			daily = append(daily, o)
		}
	}
	var slopes []float64
	for i := 1; i < len(daily); i++ {
		dt := daily[i].At.Sub(daily[i-1].At).Hours() / 24
		if daily[i].Reset || dt <= 0 {
			continue
		}
		slopes = append(slopes, (daily[i].Value-daily[i-1].Value)/dt)
	}
	if len(slopes) < rateMin {
		return model.Tuned{}, false, nil
	}
	m := median(slopes)
	if math.Abs(m-cur) <= rateDeadband*math.Abs(cur) {
		return model.Tuned{}, false, nil
	}
	anchor := set.Drift.Rate
	if anchor == 0 {
		anchor = cur
	}
	next, ok := step(cur, m, anchor)
	if !ok {
		return model.Tuned{}, false, nil
	}
	return model.Tuned{
		Field: "drift.rate", From: cur, To: next,
		Why: fmt.Sprintf("Over the %d days to %s the sensor's readings moved by a median of %s a day (%d daily steps), not the %s the drift assumes. "+
			"Moved %s to %s: at most %d%% a week, and within half and twice the %s last set.",
			rateDays, r.day.Format("2 Jan"), num(m), len(slopes), num(cur), num(cur), num(next), int(MaxStep*100), num(anchor)),
	}, true, nil
}

// tuneEffect: of grant g's live acts (not shadow, not the tell after an
// act-inform) in the last effectDays that the effector delivered and
// whose cooldown (a day if none) has run out, the share followed by a
// return to band within that cooldown, smoothed toward the current
// effect by effectPrior acts, is where the effect moves — when there
// are at least effectMin such acts and the smoothed share is more than
// effectDeadband away.
func (r *run) tuneEffect(l, set model.Loop, g int, evs []model.Event) (model.Tuned, bool, error) {
	gr := l.Grants[g]
	cur := effectOf(gr)
	anchor := cur
	if g < len(set.Grants) && set.Grants[g].Effector == gr.Effector {
		anchor = effectOf(set.Grants[g])
	}
	cd := gr.Cooldown.D()
	if cd <= 0 {
		cd = 24 * time.Hour
	}
	sent := map[int64]time.Time{}
	delivered := map[int64]bool{}
	var ins []time.Time
	for _, e := range evs {
		switch e.Type {
		case model.EvActed:
			var a model.Acted
			if err := json.Unmarshal(e.Payload, &a); err != nil {
				return model.Tuned{}, false, fmt.Errorf("event %d: %w", e.Seq, err)
			}
			if a.Grant == g && !a.Shadow && !a.Inform && !e.At.Add(cd).After(r.day) {
				sent[e.Seq] = e.At
			}
		case model.EvOutcome:
			var o model.Outcome
			if err := json.Unmarshal(e.Payload, &o); err != nil {
				return model.Tuned{}, false, fmt.Errorf("event %d: %w", e.Seq, err)
			}
			if o.Result == model.Delivered {
				delivered[o.Act] = true
			}
		case model.EvBandIn:
			ins = append(ins, e.At)
		}
	}
	var n, worked int
	for seq, at := range sent {
		if !delivered[seq] {
			continue
		}
		n++
		for _, in := range ins {
			if in.After(at) && !in.After(at.Add(cd)) {
				worked++
				break
			}
		}
	}
	if n < effectMin {
		return model.Tuned{}, false, nil
	}
	target := (float64(worked) + effectPrior*math.Min(cur, 1)) / float64(n+effectPrior)
	if math.Abs(target-cur) <= effectDeadband {
		return model.Tuned{}, false, nil
	}
	next, ok := step(cur, target, anchor)
	if !ok {
		return model.Tuned{}, false, nil
	}
	return model.Tuned{
		Field: "grant.effect", Grant: g, From: cur, To: next,
		Why: fmt.Sprintf("%d of %d delivered acts of grant %d (%s) in the %d days to %s were followed by a return to band within %s; smoothed toward the current %s, that is %s. "+
			"Moved %s to %s: at most %d%% a week, and within half and twice the %s last set.",
			worked, n, g, gr.Effector, effectDays, r.day.Format("2 Jan"), span(cd), num(cur), num(target),
			num(cur), num(next), int(MaxStep*100), num(anchor)),
	}, true, nil
}

// effectOf is a grant's effect as the arbiter reads it: 0 means 1.
func effectOf(g model.Grant) float64 {
	if g.Effect == 0 {
		return 1
	}
	return g.Effect
}

func sameDay(a, b time.Time, loc *time.Location) bool {
	ay, am, ad := a.In(loc).Date()
	by, bm, bd := b.In(loc).Date()
	return ay == by && am == bm && ad == bd
}
