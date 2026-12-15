// Vitals: every loop as a tick at that moment would see it, and what
// the arbiter would do with it — read-only. It runs steps 2-6 on a
// private copy of the state: no sensor is read, no event is stored,
// no effector or model is called.
package engine

import (
	"context"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

// Vital is one loop on the Vitals page.
type Vital struct {
	Loop     model.Loop
	Estimate model.Estimate
	// Band is the effective band, after scale rules; nil for a signal.
	Band    *model.Band
	X       float64
	Urgency float64
	State   model.BandState
	Dormant bool
	Why     string // why it is dormant
	Runtime model.Runtime
	// Next says what the arbiter would do, or why it holds.
	Next string
}

func (e *Engine) Vitals(ctx context.Context, now time.Time) ([]Vital, error) {
	r, err := e.begin(ctx, now, true)
	if err != nil {
		return nil, err
	}
	if err := r.sense(nil); err != nil {
		return nil, err
	}
	if err := r.estimate(); err != nil {
		return nil, err
	}
	if err := r.bands(nil); err != nil {
		return nil, err
	}
	cands, held := r.candidates()
	next := map[model.LoopID]string{}
	whys := map[model.LoopID][]string{}
	for _, h := range held {
		whys[h.Loop] = append(whys[h.Loop], h.Reason)
	}
	err = r.arbitrate(cands, func(c cand) (bool, error) {
		next[c.loop] = r.would(c)
		h := howOf(c, r.st.Loops[c.loop].Grants[c.grant])
		return !r.st.Loops[c.loop].Shadow && h != propose, nil
	}, func(h Held) { whys[h.Loop] = append(whys[h.Loop], h.Reason) })
	if err != nil {
		return nil, err
	}
	out := make([]Vital, 0, len(r.ids))
	for _, id := range r.ids {
		l, v, rt := r.st.Loops[id], r.view[id], r.st.Runtime[id]
		vt := Vital{
			Loop: l, Estimate: v.est, Band: v.band, X: v.x, Urgency: v.urgency,
			State: rt.State, Dormant: v.dormant, Why: v.why, Runtime: rt,
		}
		switch {
		case next[id] != "":
			vt.Next = next[id]
		case len(whys[id]) > 0:
			vt.Next = strings.Join(dedupe(whys[id]), "; ")
		case l.Band == nil:
			vt.Next = "signal: observed, never acted on"
		case !v.est.Known:
			vt.Next = "never observed"
		case v.dormant:
			vt.Next = "dormant: " + v.why
		default:
			vt.Next = "in band"
		}
		out = append(out, vt)
	}
	return out, nil
}

// would is what a tick would do with an admitted candidate.
func (r *run) would(c cand) string {
	l := r.st.Loops[c.loop]
	g := l.Grants[c.grant]
	var s string
	switch howOf(c, g) {
	case tell:
		s = "remind via " + r.notifier(g).Effector
		if c.ask {
			s = "ask for a reading"
		}
	case propose:
		s = "propose acting with " + g.Effector
	case inform:
		s = "act with " + g.Effector + " and tell"
	case silent:
		s = "act with " + g.Effector
		if c.pending {
			s = "carry out the approved act with " + g.Effector
		}
	}
	if l.Shadow {
		return "shadow: would " + s
	}
	return s
}

func dedupe(ss []string) []string {
	var out []string
	for _, s := range ss {
		if len(out) == 0 || out[len(out)-1] != s {
			out = append(out, s)
		}
	}
	return out
}
