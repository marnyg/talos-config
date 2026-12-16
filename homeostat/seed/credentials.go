// A credential that lapses is a variable like any other: days left,
// low is bad. The bank's consent already is one (bank-login); this is
// the homeostat's own.
package seed

import (
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

const (
	// ParentAPI is the parent actor in the cluster (the agent
	// effector's -parent default).
	ParentAPI = "http://sap-parent.sap.svc"
	// SecretParent is the owner's login at the parent, carried by hand.
	SecretParent = "parent-token"
)

// parentToken watches the days left on the token the agent effector
// uses. The parent answers GET /api/me with the principal the token
// names, and its `exp` is the login's end (unix seconds): the age of a
// time still ahead is negative, so scale -1 makes it days left.
//
// The drift is linear at -1 a day on purpose: once the token has
// lapsed the read fails (401) and nothing new arrives, and a held
// value would sit at its last good reading. Counting down from that
// reading takes the loop through its band and into breach by itself.
func parentToken() model.Proposal {
	return loopProposal("Watch the days left on the agent token?", model.Loop{
		ID: "parent-token", Domain: model.Self,
		Title: "Agent token",
		Why: "Agents are opened with your own login at the parent, which lasts a week, and when it lapses " +
			"every agent grant and every agent on demand fails until a fresh token is sealed.",
		Unit: "days left",
		Sensor: httpJSON(6*time.Hour, map[string]string{"url": ParentAPI + "/api/me", "secret": SecretParent,
			"path": "exp", "as": "age_days", "scale": "-1"}),
		Drift:  model.Drift{Kind: model.Linear, Rate: -1, StaleAfter: d(2 * day)},
		Band:   band(2, 0.5, 0.1),
		Grants: nudge(day, "key"),
	})
}
