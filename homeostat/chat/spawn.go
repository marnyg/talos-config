// Agents on demand from the chat: a spawn-agent proposal whose one
// effect is an agent.once (model/agent.go). The model drafts the brief;
// the owner approves it as a decision (invariant 7). A draft is refused
// when the deployment could not carry it out — no agent kind built in,
// or the parent's token not mounted (invariant 4), or a repository the
// forge does not know by that name — so the owner is never handed a
// card that can only fail.
package chat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/marnyg/talos-config/homeostat/effector/agent"
	"github.com/marnyg/talos-config/homeostat/model"
)

// spawnable checks the shape of a spawn-agent draft, and that no other
// kind carries an agent.once.
func (c *Chat) spawnable(a proposeArgs) error {
	spawns := slices.ContainsFunc(a.Effect, func(e effectArg) bool { return e.Type == model.EvAgentOnce })
	if a.Kind != model.SpawnAgent {
		if spawns {
			return fmt.Errorf("effect: an agent.once goes in a %s proposal, alone", model.SpawnAgent)
		}
		return nil
	}
	if len(a.Effect) != 1 || !spawns {
		return fmt.Errorf("effect: a %s proposal has exactly one effect, an agent.once", model.SpawnAgent)
	}
	if !slices.ContainsFunc(c.kinds.Effectors, func(k Kind) bool { return k.Name == agent.Kind }) {
		return fmt.Errorf("effector kind %q is not built in: no agent can be opened here", agent.Kind)
	}
	if !slices.Contains(c.secretNames(), agent.DefaultSecret) {
		return fmt.Errorf("secret %q is not mounted: the parent would refuse the session; tell the owner it must be mounted first", agent.DefaultSecret)
	}
	// The forge's name, not GitHub's: the first session was sent to the
	// other one and failed at its clone (2026-12-16). A payload that does
	// not decode is agentEffect's to refuse.
	var p struct {
		Repo string `json:"repo"`
	}
	if len(c.repos) > 0 && json.Unmarshal(a.Effect[0].Payload, &p) == nil && !slices.Contains(c.repos, p.Repo) {
		return fmt.Errorf("agent.once: repo %q: agents can be opened on: %s", p.Repo, strings.Join(c.repos, ", "))
	}
	return nil
}

// agentEffect decodes an agent.once's payload strictly, so a misspelt
// field is an error the model can fix rather than a field dropped from
// the brief. What the payload must say (a prompt, an owner/name repo)
// is Apply's to judge, in the dry run.
func agentEffect(e model.Event) (model.Event, error) {
	if e.Loop != "" {
		return model.Event{}, errors.New("agent.once: an agent session belongs to no loop; leave loop out")
	}
	if e.Payload == nil {
		return model.Event{}, errors.New("agent.once: the payload is {prompt, repo, ref, branch, title}")
	}
	var a model.AgentOnce
	d := json.NewDecoder(bytes.NewReader(e.Payload))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return model.Event{}, fmt.Errorf("agent.once: %w", err)
	}
	return e, nil
}
