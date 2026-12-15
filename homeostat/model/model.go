// Package model is the homeostat's vocabulary: the types every other
// package builds against, and the pure arithmetic of bands. It has no
// I/O and no behaviour beyond validation.
//
// The words are defined in homeostat/docs/desired-state/domain-model.md;
// the rules they obey in invariants.md beside it. Change the three
// together.
package model

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"
)

// LoopID is a slug: lower-case letters, digits and dashes.
type LoopID string

var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Domain tags a loop; it selects nothing in the engine.
type Domain string

const (
	Household Domain = "household"
	Cluster   Domain = "cluster"
	Code      Domain = "code"
	Self      Domain = "self"
)

// Loop is one regulated variable and everything about it. A loop with
// no Band is a signal: observed, never acted on.
type Loop struct {
	ID     LoopID `json:"id"`
	Domain Domain `json:"domain"`
	Title  string `json:"title"`
	Why    string `json:"why"`
	Unit   string `json:"unit,omitempty"`

	Sensor SensorBinding `json:"sensor"`
	Drift  Drift         `json:"drift"`
	Band   *Band         `json:"band,omitempty"`
	// Weight scales urgency; 0 means 1.
	Weight  float64       `json:"weight,omitempty"`
	Context []ContextRule `json:"context,omitempty"`
	Grants  []Grant       `json:"grants,omitempty"`
	// EscalateAfter is the number of acts in one excursion after which
	// the loop stops acting and asks (invariant 10); 0 means 3.
	EscalateAfter int `json:"escalate_after,omitempty"`
	// Budget marks a loop other loops' grants may cost (invariant 8).
	Budget bool `json:"budget,omitempty"`

	// The three below are NOT part of a loop.set payload's meaning: a
	// store sets them from their own events (loop.shadow, loop.paused,
	// loop.retired) and ignores them on loop.set. A new loop starts
	// with Shadow true (invariant 9).
	Shadow  bool `json:"shadow,omitempty"`
	Paused  bool `json:"paused,omitempty"`
	Retired bool `json:"retired,omitempty"`
}

// SensorBinding names a sensor kind (code) and binds it (data).
// Params are the kind's own; a credential appears only as the NAME of
// a mounted secret (invariant 4), under the key "secret".
type SensorBinding struct {
	Kind   string            `json:"kind"`
	Params map[string]string `json:"params,omitempty"`
	// Every is how often to read; 0 means the sensor is not polled
	// (self-report).
	Every Duration `json:"every,omitempty"`
}

// Drift is how the variable moves between observations.
type Drift struct {
	// Kind is "hold" (stays where it was seen; the default) or
	// "linear" (grows by Rate per day since the last observation).
	Kind string  `json:"kind,omitempty"`
	Rate float64 `json:"rate,omitempty"`
	// StaleAfter is the half-life of confidence; 0 means never stale.
	StaleAfter Duration `json:"stale_after,omitempty"`
}

const (
	Hold   = "hold"
	Linear = "linear"
)

// Band is the acceptable range. The direction is implied: Viable above
// Comfort means high is bad, below means low is bad.
type Band struct {
	Comfort float64 `json:"comfort"`
	Viable  float64 `json:"viable"`
	// Hysteresis, in excursion units: once out, the loop is out until
	// x <= -Hysteresis. In [0, 1).
	Hysteresis float64 `json:"hysteresis,omitempty"`
}

// Condition compares another loop's estimate with a constant.
type Condition struct {
	Loop  LoopID  `json:"loop"`
	Op    string  `json:"op"` // > >= < <= == !=
	Value float64 `json:"value"`
}

// ContextRule changes this loop while a condition on another holds.
type ContextRule struct {
	When Condition `json:"when"`
	// Effect is "activate" (dormant unless some activate rule holds),
	// "pause" (dormant while it holds) or "scale" (both thresholds
	// multiplied by Factor while it holds).
	Effect string  `json:"effect"`
	Factor float64 `json:"factor,omitempty"`
}

const (
	Activate = "activate"
	Pause    = "pause"
	Scale    = "scale"
)

// Tier is how far the system may go with a grant without asking.
type Tier string

const (
	Remind    Tier = "remind"
	Propose   Tier = "propose"
	ActInform Tier = "act-inform"
	ActSilent Tier = "act-silent"
)

// Rank orders tiers; -1 for an unknown one.
func (t Tier) Rank() int {
	switch t {
	case Remind:
		return 0
	case Propose:
		return 1
	case ActInform:
		return 2
	case ActSilent:
		return 3
	}
	return -1
}

// Grant binds an effector kind to a loop.
type Grant struct {
	Effector string            `json:"effector"`
	Params   map[string]string `json:"params,omitempty"`
	Tier     Tier              `json:"tier"`
	// Effect is the predicted drop in excursion per act (tunable by
	// the adapt level, invariant 3); 0 means 1.
	Effect float64 `json:"effect,omitempty"`
	// Cost is what one act consumes, by budget loop.
	Cost     map[LoopID]float64 `json:"cost,omitempty"`
	Cooldown Duration           `json:"cooldown,omitempty"`
}

// Observation is a number read from the world at a time.
type Observation struct {
	Loop  LoopID    `json:"loop"`
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
	// Source is the sensor kind, or "self-report".
	Source string `json:"source"`
	// By names the human for a self-report.
	By string `json:"by,omitempty"`
	// Reset marks the event a linear drift counts from.
	Reset bool `json:"reset,omitempty"`
}

// Estimate is where a variable is believed to be now.
type Estimate struct {
	Value      float64   `json:"value"`
	Confidence float64   `json:"confidence"`
	At         time.Time `json:"at"`
	Observed   time.Time `json:"observed"`
	// Known is false when the loop has never been observed.
	Known bool `json:"known"`
}

// BandState is a loop's position with hysteresis applied.
type BandState string

const (
	In     BandState = "in"
	Out    BandState = "out"
	Breach BandState = "breach"
)

// Secrets resolves a mounted credential by name (invariant 4).
type Secrets interface {
	Secret(name string) (string, error)
}

// ---- arithmetic -----------------------------------------------------

// Excursion is x: <= 0 inside comfort, >= 1 at or past the viability
// edge. It works for both directions.
func (b Band) Excursion(v float64) float64 {
	return (v - b.Comfort) / (b.Viable - b.Comfort)
}

// Scaled is the band with both thresholds multiplied by f.
func (b Band) Scaled(f float64) Band {
	b.Comfort *= f
	b.Viable *= f
	return b
}

// Urgency is weight * x^2 outside comfort, else 0.
func Urgency(weight, x float64) float64 {
	if x <= 0 {
		return 0
	}
	if weight == 0 {
		weight = 1
	}
	return weight * x * x
}

// NextState applies hysteresis: from prev, given excursion x. It holds
// at both edges, so a variable hovering at either one does not flap:
// once out, out until x <= -h; once in breach, in breach until
// x <= 1-h (the Quint model's FINDING 3). h = 0 is no hysteresis.
func NextState(prev BandState, x, hysteresis float64) BandState {
	switch {
	case x >= 1:
		return Breach
	case prev == Breach && x > 1-hysteresis:
		return Breach
	case x > 0:
		return Out
	case x <= -hysteresis:
		return In
	case prev == In || prev == "":
		return In
	}
	return Out
}

// Project is the variable's value at now, given its last observation.
func (d Drift) Project(last Observation, now time.Time) float64 {
	if d.Kind != Linear {
		return last.Value
	}
	days := now.Sub(last.At).Hours() / 24
	if days < 0 {
		days = 0
	}
	return last.Value + d.Rate*days
}

// Confidence halves every StaleAfter of age.
func (d Drift) Confidence(age time.Duration) float64 {
	if d.StaleAfter <= 0 || age <= 0 {
		return 1
	}
	return math.Pow(0.5, float64(age)/float64(d.StaleAfter))
}

// Estimate combines the two. With ok false (never observed) the
// result has Known false and Confidence 0.
func (d Drift) Estimate(last Observation, ok bool, now time.Time) Estimate {
	if !ok {
		return Estimate{At: now}
	}
	return Estimate{
		Value:      d.Project(last, now),
		Confidence: d.Confidence(now.Sub(last.At)),
		At:         now,
		Observed:   last.At,
		Known:      true,
	}
}

// Holds evaluates the condition against a value.
func (c Condition) Holds(v float64) bool {
	switch c.Op {
	case ">":
		return v > c.Value
	case ">=":
		return v >= c.Value
	case "<":
		return v < c.Value
	case "<=":
		return v <= c.Value
	case "==":
		return v == c.Value
	case "!=":
		return v != c.Value
	}
	return false
}

// ---- validation -----------------------------------------------------

// Validate checks one loop in isolation.
func (l Loop) Validate() error {
	var errs []error
	bad := func(f string, a ...any) { errs = append(errs, fmt.Errorf(f, a...)) }
	if !slug.MatchString(string(l.ID)) {
		bad("id %q: want a slug [a-z0-9-]", l.ID)
	}
	switch l.Domain {
	case Household, Cluster, Code, Self:
	default:
		bad("domain %q: want household, cluster, code or self", l.Domain)
	}
	if l.Title == "" {
		bad("title: empty")
	}
	if l.Sensor.Kind == "" {
		bad("sensor.kind: empty (invariant 5: no sensor, no loop)")
	}
	switch l.Drift.Kind {
	case "", Hold, Linear:
	default:
		bad("drift.kind %q: want hold or linear", l.Drift.Kind)
	}
	if l.Weight < 0 {
		bad("weight: negative")
	}
	if b := l.Band; b != nil {
		if b.Comfort == b.Viable {
			bad("band: comfort and viable are equal")
		}
		if b.Hysteresis < 0 || b.Hysteresis >= 1 {
			bad("band.hysteresis %g: want [0, 1)", b.Hysteresis)
		}
	} else if len(l.Grants) > 0 {
		bad("grants on a loop with no band (a signal is never acted on)")
	}
	for i, r := range l.Context {
		switch r.When.Op {
		case ">", ">=", "<", "<=", "==", "!=":
		default:
			bad("context[%d].when.op %q", i, r.When.Op)
		}
		if r.When.Loop == l.ID || r.When.Loop == "" {
			bad("context[%d]: must name another loop", i)
		}
		switch r.Effect {
		case Activate, Pause:
		case Scale:
			if r.Factor <= 0 {
				bad("context[%d]: scale wants factor > 0", i)
			}
		default:
			bad("context[%d].effect %q", i, r.Effect)
		}
	}
	for i, g := range l.Grants {
		if g.Effector == "" {
			bad("grants[%d].effector: empty", i)
		}
		if g.Tier.Rank() < 0 {
			bad("grants[%d].tier %q", i, g.Tier)
		}
		if g.Effect < 0 {
			bad("grants[%d].effect: negative", i)
		}
		for b, c := range g.Cost {
			if c < 0 {
				bad("grants[%d].cost[%s]: negative", i, b)
			}
		}
	}
	return errors.Join(errs...)
}

// CheckContext refuses a set of loops whose context rules point at a
// loop that is missing or retired, whose grants cost a loop that is
// not a budget, or whose rules form a cycle.
func CheckContext(loops map[LoopID]Loop) error {
	for id, l := range loops {
		if l.Retired {
			continue
		}
		for _, r := range l.Context {
			if t, ok := loops[r.When.Loop]; !ok || t.Retired {
				return fmt.Errorf("loop %s: context names %q, which does not exist", id, r.When.Loop)
			}
		}
		for i, g := range l.Grants {
			for b := range g.Cost {
				if t, ok := loops[b]; !ok || t.Retired || !t.Budget {
					return fmt.Errorf("loop %s: grants[%d] costs %q, which is not a budget loop", id, i, b)
				}
			}
		}
	}
	const (
		white = iota
		grey
		black
	)
	colour := map[LoopID]int{}
	var visit func(LoopID) error
	visit = func(id LoopID) error {
		switch colour[id] {
		case grey:
			return fmt.Errorf("context rules form a cycle through %s", id)
		case black:
			return nil
		}
		colour[id] = grey
		for _, r := range loops[id].Context {
			if err := visit(r.When.Loop); err != nil {
				return err
			}
		}
		colour[id] = black
		return nil
	}
	for id, l := range loops {
		if l.Retired {
			continue
		}
		if err := visit(id); err != nil {
			return err
		}
	}
	return nil
}
