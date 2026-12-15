// The meta-loops: the homeostat's own health as ordinary loops in
// domain self, read from the ledger by the internal sensor. A failing
// sensor, a flapping band, a chronic excursion or a loop the budgets
// starve then shows on Vitals and nudges like any other variable,
// instead of waiting for someone to read the ledger.
package seed

import (
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor/self"
)

// selfHealth is one card for the four meta-loops: each counts loops in
// some trouble, so comfort is 0 and one loop in trouble is already out.
func selfHealth() model.Proposal {
	meta := func(id model.LoopID, title, why, metric string, params map[string]string, viable float64) model.Loop {
		p := map[string]string{"metric": metric}
		for k, v := range params {
			p[k] = v
		}
		return model.Loop{
			ID: id, Domain: model.Self,
			Title: title, Why: why, Unit: "loops",
			Sensor: model.SensorBinding{Kind: self.Kind, Params: p, Every: d(15 * time.Minute)},
			Drift:  model.Drift{Kind: model.Hold, StaleAfter: d(2 * time.Hour)},
			Band:   band(0, viable, 0),
			Grants: nudge(day, "stethoscope"),
		}
	}
	ls := []model.Loop{
		meta("sensors-failing", "Sensors failing",
			"A loop whose sensor fails is blind: its estimate goes stale and it cannot leave shadow.",
			self.SensorsFailing, nil, 3),
		meta("flapping", "Loops flapping",
			"A loop that leaves its band more than three times a week has a band too tight or a hysteresis too small, and its nudges become noise.",
			self.Flapping, map[string]string{"window": "7d", "max": "3"}, 2),
		meta("chronic", "Loops chronically out",
			"A loop out of band for a week although the system acted is not being regulated: the grants do not move it.",
			self.Chronic, map[string]string{"window": "7d"}, 2),
		meta("starved", "Loops starved",
			"A loop out of band for two days without one act while others acted is being held by the budgets, which may be set too tight.",
			self.Starved, map[string]string{"window": "2d"}, 2),
	}
	p := model.Proposal{
		ID: "seed-self-health", Kind: "loop-set",
		Title: "Watch the system's own health: failing sensors, flapping, chronic and starved loops?",
		Why: "Four loops that read the ledger and count loops in trouble, so a homeostat failing at its job shows on Vitals and nudges you like any other loop. " +
			needBudget + " " + guess + " " + inShadow,
	}
	for _, l := range ls {
		p.Evidence = append(p.Evidence, facts(l)...)
		p.Effect = append(p.Effect, set(l))
	}
	return p
}
