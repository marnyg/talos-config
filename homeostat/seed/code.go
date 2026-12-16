// The code domain: a codebase has a desired state too — "main is
// deployable", "the lock file is not ancient" — watched like any
// household variable, with a coding agent as the effector. Both loops
// read GitHub's REST API, which needs no token for a public repository
// (60 requests an hour per address, so no read is more often than every
// 15 minutes), and both have a second grant, at tier propose, that opens
// an agent session at the parent actor: one card per excursion, nothing
// starts until the owner approves it. Offered only when Config.Repo
// names the repository, "owner/name" on GitHub.
//
// The agent's prompt is a template with the loop's values filled in
// (effector/agent): never a record the sensor read (invariant 6).
package seed

import (
	"fmt"
	"time"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/effector/agent"
	"github.com/marnyg/talos-config/homeostat/model"
)

// GitHubAPI is GitHub's REST API.
const GitHubAPI = "https://api.github.com"

// codeProposals are the code domain's cards, if the owner named the
// repository twice: as GitHub knows it (the sensors read GitHub's API)
// and as the parent's forge knows it (the agent clones from there).
// They are different names for the same repository here —
// marnyg/talos-config and mar/talos-config — and the first agent
// session failed at its clone because one was used for both
// (2026-12-16).
func codeProposals(cfg Config) []model.Proposal {
	if cfg.Repo == "" || cfg.ForgeRepo == "" {
		return nil
	}
	return []model.Proposal{mainDeployable(cfg.Repo, cfg.ForgeRepo), lockAge(cfg.Repo, cfg.ForgeRepo)}
}

// MainDeployablePath picks the conclusions of main's red check runs:
// completed, and not success, skipped or neutral.
const MainDeployablePath = "check_runs[status=completed][conclusion!=success][conclusion!=skipped][conclusion!=neutral].conclusion"

// mainDeployable is 1 while no completed check run on main's latest
// commit has ended badly, 0 when one has. The check-runs endpoint, not
// the combined status: this repository's workflows are GitHub Actions,
// which populate check runs only (the combined status stays "pending"
// with no statuses). Badly is any conclusion but success, skipped or
// neutral — failure, timed_out, cancelled, startup_failure,
// action_required, stale all leave main undeployable. A run still in
// progress is not red: it has no conclusion yet. One red run is enough.
func mainDeployable(repo, forge string) model.Proposal {
	l := model.Loop{
		ID: "main-deployable", Domain: model.Code,
		Title: "Main is deployable",
		Why:   "Every deploy is built from main, so a red check on its latest commit blocks the next fix from reaching the cluster.",
		Unit:  yesNo,
		Sensor: httpJSON(15*time.Minute, map[string]string{
			"url":        GitHubAPI + "/repos/" + repo + "/commits/main/check-runs?per_page=100",
			"user_agent": UserAgent,
			// The first red run, read as "is it a success" (no: 0); no
			// red run at all is empty: 1.
			"path": MainDeployablePath, "limit": "1",
			"as": "equals:success", "empty": "1",
		}),
		Drift: model.Drift{Kind: model.Hold, StaleAfter: d(time.Hour)},
		Band:  band(1, 0, 0),
		Grants: append(nudge(12*time.Hour, "x"), agentGrant(forge, "agent/fix-main", "Fix main: a check is red",
			"The latest commit on main of "+forge+" has a failing CI check (GitHub Actions, .github/workflows/verify.yml). "+
				"Find which check fails and why. Fix the cause on a new branch, run the failing check locally where you can, "+
				"and open a pull request against main that makes it green. Do not merge it and do not push to main: the owner "+
				"reviews and signs every merge. If the cause is outside the repository (a flaky runner, an upstream outage), "+
				"open no pull request and say so.")),
	}
	return codeProposal(l, "Watch whether main is deployable, and offer an agent to fix it when it is not?",
		fmt.Sprintf("GitHub: check runs of the latest commit on %s's main, every %s; 1 while none that finished ended other than success, skipped or neutral", repo, span(l.Sensor.Every.D())),
		"open an agent session to find why main is red and open a PR that fixes it")
}

// lockAge is days since flake.lock last changed on the default branch.
func lockAge(repo, forge string) model.Proposal {
	l := model.Loop{
		ID: "lock-age", Domain: model.Code,
		Title: "Lock file age",
		Why:   "A flake.lock left for months makes the next update a large jump with many breakages at once, and security fixes wait with it.",
		Unit:  "days",
		Sensor: httpJSON(6*time.Hour, map[string]string{
			"url":        GitHubAPI + "/repos/" + repo + "/commits?path=flake.lock&per_page=1",
			"user_agent": UserAgent,
			"path":       "0.commit.committer.date", "as": "age_days",
		}),
		// Between reads it ages a day a day.
		Drift: model.Drift{Kind: model.Linear, Rate: 1, StaleAfter: d(day)},
		Band:  band(30, 90, 0.1),
		Grants: append(nudge(day, "lock"), agentGrant(forge, "agent/update-flake-lock", "Update flake.lock",
			"flake.lock in "+forge+" was last updated {value} days ago. On a new branch, run nix flake update, then run "+
				"the checks .github/workflows/verify.yml runs (and the repository's own pre-push gates where they apply). "+
				"Fix what the update breaks, or hold back the one input that breaks it and say which. Open a pull request "+
				"against main listing which inputs moved. Do not merge it and do not push to main.")),
	}
	return codeProposal(l, "Watch how old flake.lock is, and offer an agent to update it?",
		fmt.Sprintf("GitHub: the last commit on %s that touched flake.lock, every %s, in days", repo, span(l.Sensor.Every.D())),
		"open an agent session to update the lock, run the gates and open a PR")
}

// agentGrant opens a session at the parent, asking the owner each time.
func agentGrant(repo, branch, title, prompt string) model.Grant {
	return model.Grant{
		Effector: agent.Kind,
		Params: map[string]string{
			"prompt": prompt, "repo": repo, "ref": "main", "branch": branch, "title": title,
			"secret": agent.DefaultSecret,
		},
		Tier: model.Propose,
		// The question it raises is an interruption like a nudge.
		Cost:     map[model.LoopID]float64{Attention: 1},
		Cooldown: d(day),
	}
}

// codeProposal is the card for a code loop: a reminder, and an agent
// that asks every time.
func codeProposal(l model.Loop, title, reads, does string) model.Proposal {
	ev := facts(l)
	ev[0].Value = reads
	for i, g := range l.Grants {
		if g.Effector == effector.Notify {
			continue
		}
		ev[len(ev)-len(l.Grants)+i] = model.Fact{Label: l.Title + ": agent",
			Value: fmt.Sprintf("%s on %s, asking you each time, at most once every %s; needs the secret %s mounted",
				does, g.Params["repo"], span(g.Cooldown.D()), g.Params["secret"])}
	}
	return model.Proposal{
		ID: "seed-" + string(l.ID), Kind: "loop-set", Loop: l.ID,
		Title: title,
		Why: l.Why + " It reminds you, and it can open a coding-agent session, but that second grant asks you every time — " +
			"one card per excursion, no session until you approve it. " + needBudget + " " + guess + " " + inShadow,
		Evidence: ev,
		Effect:   []model.Event{set(l)},
	}
}
