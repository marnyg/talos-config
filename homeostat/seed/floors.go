// The floors loop: hours since the robot vacuum last cleaned, measured
// from Home Assistant's history, with a reminder and — at tier propose —
// the first grant that moves something physical (effector/ha). Offered
// only when the owner has named the vacuum's entity (Config.Vacuum):
// the entity id is the owner's to give, never a guess.
package seed

import (
	"fmt"
	"time"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/effector/ha"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor/hasince"
)

// SecretHA names the secret with Home Assistant's long-lived token:
// the floors loop's sensor and its vacuum grant.
const SecretHA = "ha-token"

// The vacuum's activity in Home Assistant's vacuum entity model (one of
// cleaning, docked, idle, paused, returning, error) that counts as the
// floors being cleaned, and the shortest run that counts: a run started
// and cancelled within minutes cleaned nothing.
const (
	vacuumCleaning = "cleaning"
	vacuumMinRun   = 10 * time.Minute
)

// floors is the floors proposal, if the owner named the vacuum.
func floors(cfg Config) []model.Proposal {
	if cfg.Vacuum == "" {
		return nil
	}
	l := model.Loop{
		ID: "floors", Domain: model.Household,
		Title: "Floors",
		Why:   "The robot vacuum usually runs once a day, and a run that was cancelled or interrupted is easy to miss until the floors show it.",
		Unit:  "hours",
		Sensor: model.SensorBinding{Kind: hasince.Kind, Every: d(30 * time.Minute), Params: map[string]string{
			"entity_id": cfg.Vacuum, "state": vacuumCleaning, "min": vacuumMinRun.String(), "secret": SecretHA}},
		Drift: model.Drift{Kind: model.Hold, StaleAfter: d(3 * time.Hour)},
		// A daily run with slack is comfortable; two missed days are not.
		Band: band(30, 54, 0.1),
		Grants: append(nudge(day, "broom"), model.Grant{
			Effector: ha.Kind,
			Params:   map[string]string{"domain": "vacuum", "service": "start", "entity_id": cfg.Vacuum, "secret": SecretHA},
			Tier:     model.Propose,
			// The question it raises is an interruption like a nudge.
			Cost:     map[model.LoopID]float64{Attention: 1},
			Cooldown: d(12 * time.Hour),
		}),
	}
	ev := facts(l)
	ev[0].Value = fmt.Sprintf("Home Assistant's history of %s: hours since it was last %s for %s or more, every %s",
		cfg.Vacuum, vacuumCleaning, span(vacuumMinRun), span(l.Sensor.Every.D()))
	for i, g := range l.Grants {
		if g.Effector == effector.Notify {
			continue
		}
		ev[len(ev)-len(l.Grants)+i] = model.Fact{Label: l.Title + ": start the vacuum",
			Value: fmt.Sprintf("vacuum.start on %s, asking you each time, at most once every %s", cfg.Vacuum, span(g.Cooldown.D()))}
	}
	return []model.Proposal{{
		ID: "seed-" + string(l.ID), Kind: "loop-set", Loop: l.ID,
		Title: "Watch hours since the vacuum last cleaned, and offer to start it?",
		Why: l.Why + " It reminds you, and it can start the vacuum, but that second grant asks you every time — one card per excursion, " +
			"nothing moves until you approve it — until you raise its tier. " + needBudget + " " + guess + " " + inShadow,
		Evidence: ev,
		Effect:   []model.Event{set(l)},
	}}
}
