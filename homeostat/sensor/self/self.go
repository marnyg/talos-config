// Package self is the "internal" sensor kind: numbers the homeostat
// reads from its own ledger — the attention and token budgets
// (invariant 8) and its own health. It lives under sensor/self, not
// sensor/internal, because Go would then forbid cmd/homeostat to
// import it.
//
// Every value is derived from ledger events through model.State or
// the events' own payloads (invariant 1); nothing here keeps a count.
//
// Params of a binding:
//
//	metric  notifications_today | usd | open_proposals | sensors_failing |
//	        flapping | chronic | starved | escalated | nudge_response
//	window  for usd: how far back to sum, a model.Duration ("24h", "30d");
//	        for the health metrics (health.go): how far back to look
//	max     for flapping: how many exits from band a window tolerates
package self

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

// Kind is the name a binding uses for this sensor.
const Kind = "internal"

// Doc is this kind as the chat and the Integrity page describe it.
var Doc = model.KindDoc{
	Name: Kind,
	Doc:  "a number the homeostat reads from its own ledger: the budgets and its own health",
	Params: map[string]string{
		"metric": "notifications_today | usd | open_proposals | sensors_failing | flapping | chronic | starved | escalated | nudge_response",
		"window": "for usd: how far back to sum, a duration like 24h or 30d; for flapping, chronic, starved and nudge_response: how far back to look (defaults 7d, 7d, 2d, 14d)",
		"max":    "for flapping: a loop that left its band more than this many times in the window flaps (default 3)",
	},
}

// The metrics this kind knows.
const (
	NotificationsToday = "notifications_today"
	USD                = "usd"
	OpenProposals      = "open_proposals"
	SensorsFailing     = "sensors_failing"
)

// notify is the effector kind whose acts spend attention.
const notify = "notify"

// Sensor reads internal bindings from a store.
type Sensor struct {
	store model.Store
	loc   *time.Location
	// Now is the clock "today" and windows are measured against.
	Now func() time.Time
}

// New reads from store; loc is where "today" begins at midnight (nil
// means time.Local).
func New(store model.Store, loc *time.Location) *Sensor {
	if loc == nil {
		loc = time.Local
	}
	return &Sensor{store: store, loc: loc, Now: time.Now}
}

// Read returns the binding's metric. Secrets are not used.
func (s *Sensor) Read(ctx context.Context, b model.SensorBinding, _ model.Secrets) (float64, error) {
	m := b.Params["metric"]
	v, err := s.read(ctx, m, b.Params)
	if err != nil {
		return 0, fmt.Errorf("%s %s: %w", Kind, m, err)
	}
	return v, nil
}

func (s *Sensor) read(ctx context.Context, m string, p map[string]string) (float64, error) {
	now := s.Now()
	switch m {
	case NotificationsToday:
		y, mo, d := now.In(s.loc).Date()
		return s.notifications(ctx, time.Date(y, mo, d, 0, 0, 0, 0, s.loc))
	case USD:
		w, err := model.ParseDuration(p["window"])
		if err != nil || w <= 0 {
			return 0, fmt.Errorf("window %q: want a positive duration like \"24h\" or \"30d\"", p["window"])
		}
		return s.usd(ctx, now.Add(-w.D()))
	case OpenProposals, SensorsFailing:
		st, err := s.store.State(ctx)
		if err != nil {
			return 0, err
		}
		n := 0
		if m == OpenProposals {
			for _, pr := range st.Proposals {
				if pr.Status == "open" {
					n++
				}
			}
		} else {
			for id, rt := range st.Runtime {
				if l, ok := st.Loops[id]; ok && !l.Retired && rt.SensorFailing {
					n++
				}
			}
		}
		return float64(n), nil
	case Flapping, Chronic, Starved, Escalated, NudgeResponse:
		return s.health(ctx, m, p, now)
	}
	return 0, fmt.Errorf("unknown metric: want %s, %s, %s, %s, %s, %s, %s, %s or %s",
		NotificationsToday, USD, OpenProposals, SensorsFailing, Flapping, Chronic, Starved, Escalated, NudgeResponse)
}

// notifications counts the notify acts that reached the human since
// midnight (Since is inclusive): every non-shadow notify act — a
// remind, an ask for a reading, the tell after an act-inform — minus
// those whose outcome says the effector failed.
func (s *Sensor) notifications(ctx context.Context, since time.Time) (float64, error) {
	evs, err := s.store.Events(ctx, model.EventFilter{Types: []string{model.EvActed, model.EvOutcome}, Since: since})
	if err != nil {
		return 0, err
	}
	sent := map[int64]bool{}
	for _, e := range evs {
		switch e.Type {
		case model.EvActed:
			var a model.Acted
			if err := json.Unmarshal(e.Payload, &a); err != nil {
				return 0, fmt.Errorf("event %d: %w", e.Seq, err)
			}
			if a.Effector == notify && !a.Shadow {
				sent[e.Seq] = true
			}
		case model.EvOutcome:
			var o model.Outcome
			if err := json.Unmarshal(e.Payload, &o); err != nil {
				return 0, fmt.Errorf("event %d: %w", e.Seq, err)
			}
			if o.Result == model.Failed {
				delete(sent, o.Act)
			}
		}
	}
	return float64(len(sent)), nil
}

// usd sums the model spend metered since a time.
func (s *Sensor) usd(ctx context.Context, since time.Time) (float64, error) {
	evs, err := s.store.Events(ctx, model.EventFilter{Types: []string{model.EvMetered}, Since: since})
	if err != nil {
		return 0, err
	}
	var sum float64
	for _, e := range evs {
		if e.Type != model.EvMetered {
			continue
		}
		var m model.Metered
		if err := json.Unmarshal(e.Payload, &m); err != nil {
			return 0, fmt.Errorf("event %d: %w", e.Seq, err)
		}
		sum += m.USD
	}
	return sum, nil
}
