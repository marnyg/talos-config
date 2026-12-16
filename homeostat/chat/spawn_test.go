// The chat proposing an agent on demand: a spawn-agent card lands and
// can be approved as it stood; a bad repo is refused by the dry run; a
// deployment that could not open the session refuses the draft.
package chat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/marnyg/talos-config/homeostat/llm"
	"github.com/marnyg/talos-config/homeostat/model"
)

type names []string

func (n names) Names() []string { return n }

// spawnRig is the chat rig with the agent kind built in and the
// parent's token mounted (by name).
func spawnRig(t *testing.T, script ...step) *rig {
	r := newRig(t, script...)
	r.chat.kinds.Effectors = append(r.chat.kinds.Effectors, Kind{Name: "agent", Doc: "open a coding-agent session", Actuates: true})
	r.chat.secrets = names{"finance-read", "parent-token"}
	return r
}

func spawnArgs(repo string) string {
	return `{"kind":"spawn-agent","title":"Open an agent to update flake.lock?","why":"you asked for it in the chat",` +
		`"effect":[{"type":"agent.once","payload":{"prompt":"In marnyg/talos-config, run nix flake update, run the gates, open a PR.",` +
		`"repo":"` + repo + `","ref":"main","branch":"agent/flake-lock","title":"Update flake.lock"}}]}`
}

func TestChatProposesASpawnAndTheDryRunRefusesABadRepo(t *testing.T) {
	r := spawnRig(t,
		step{calls: []call{{handToComplex, `{"reason":"a one-off job"}`}}},
		step{calls: []call{{"propose", spawnArgs("talos-config")}}},
		step{text: "It will open one agent session.", calls: []call{{"propose", spawnArgs("marnyg/talos-config")}}},
		step{text: "Proposed: approve the card and an agent starts on it."},
	)
	r.send("get an agent to update the flake lock")
	reqs := r.model.requests()
	if len(reqs) != 4 {
		t.Fatalf("model calls: %d, want 4", len(reqs))
	}
	refusal := reqs[2].toolReplies()[0]
	if !strings.Contains(refusal, "approving this would be refused") || !strings.Contains(refusal, `repo "talos-config": want owner/name`) {
		t.Errorf("bad repo: %s", refusal)
	}
	var ok struct {
		Proposed string `json:"proposed"`
	}
	if err := json.Unmarshal([]byte(reqs[3].toolReplies()[1]), &ok); err != nil || ok.Proposed == "" {
		t.Fatalf("good propose: %s (%v)", reqs[3].toolReplies()[1], err)
	}
	ctx := context.Background()
	st, _ := r.led.State(ctx)
	p := st.Proposals[ok.Proposed]
	if len(st.Proposals) != 1 || p.Kind != model.SpawnAgent || p.Loop != "" || len(p.Effect) != 1 || p.Effect[0].Type != model.EvAgentOnce {
		t.Fatalf("proposals: %+v", st.Proposals)
	}
	if _, err := r.led.Decide(ctx, owner(t), ok.Proposed, "approve", ""); err != nil {
		t.Fatalf("approving the card: %v", err)
	}
	st, _ = r.led.State(ctx)
	if len(st.Agents) != 1 || st.Agents[0].Repo != "marnyg/talos-config" || st.Agents[0].Title != "Update flake.lock" {
		t.Fatalf("waiting sessions: %+v", st.Agents)
	}
}

func TestSpawnDraftRefusals(t *testing.T) {
	r := spawnRig(t)
	once := func(payload string) []effectArg {
		return []effectArg{{Type: model.EvAgentOnce, Payload: json.RawMessage(payload)}}
	}
	good := `{"prompt":"Bump Go to 1.25 in homeostat/go.mod and open a PR.","repo":"marnyg/talos-config"}`
	for _, tc := range []struct {
		name string
		a    proposeArgs
		want string
	}{
		{"no effect", proposeArgs{Kind: "spawn-agent", Title: "q", Why: "w"}, "needs the events approval appends"},
		{"two effects", proposeArgs{Kind: "spawn-agent", Title: "q", Why: "w", Effect: append(once(good), once(good)...)}, "exactly one effect"},
		{"other effect", proposeArgs{Kind: "spawn-agent", Title: "q", Why: "w",
			Effect: []effectArg{{Type: model.EvValueStated, Payload: json.RawMessage(`{"text":"x"}`)}}}, "exactly one effect"},
		{"smuggled", proposeArgs{Kind: "act-once", Title: "q", Why: "w", Effect: once(good)}, "goes in a spawn-agent proposal"},
		{"no prompt", proposeArgs{Kind: "spawn-agent", Title: "q", Why: "w", Effect: once(`{"repo":"marnyg/talos-config"}`)}, "prompt: empty"},
		{"misspelt", proposeArgs{Kind: "spawn-agent", Title: "q", Why: "w", Effect: once(`{"promt":"x","repo":"a/b"}`)}, `unknown field "promt"`},
		{"on a loop", proposeArgs{Kind: "spawn-agent", Title: "q", Why: "w",
			Effect: []effectArg{{Type: model.EvAgentOnce, Loop: "laundry", Payload: json.RawMessage(good)}}}, "belongs to no loop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.chat.draft(context.Background(), tc.a, t0, model.Model(complexID))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to say %q", err, tc.want)
			}
		})
	}
	ok := proposeArgs{Kind: "spawn-agent", Title: "q", Why: "w", Effect: once(good)}
	if _, err := r.chat.draft(context.Background(), ok, t0, model.Model(complexID)); err != nil {
		t.Fatalf("good: %v", err)
	}
	// Without the parent's token, or without the kind, no card.
	r.chat.secrets = names{"finance-read"}
	if _, err := r.chat.draft(context.Background(), ok, t0, model.Model(complexID)); err == nil || !strings.Contains(err.Error(), `secret "parent-token" is not mounted`) {
		t.Errorf("no token: %v", err)
	}
	plain := newRig(t)
	if _, err := plain.chat.draft(context.Background(), ok, t0, model.Model(complexID)); err == nil || !strings.Contains(err.Error(), `"agent" is not built in`) {
		t.Errorf("no kind: %v", err)
	}
}

func TestSystemPromptOffersAgentsOnDemand(t *testing.T) {
	r := newRig(t)
	p := r.chat.systemPrompt(model.NewState(), t0, llm.RoleComplex)
	for _, want := range []string{"spawn-agent", "agent.once", "a job that is work, not a variable to hold", "whole brief the agent gets",
		"must stand alone", "values only", "never a record"} {
		if !strings.Contains(strings.ToLower(p), strings.ToLower(want)) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
}

// The forge names this repository mar/talos-config, GitHub
// marnyg/talos-config; the first session was sent to GitHub's name and
// failed at its clone. With the forge's names known, the chat says them
// and refuses any other, in words the model can act on.
func TestSpawnNamesOnlyTheForgesRepos(t *testing.T) {
	r := spawnRig(t, step{text: "ok"})
	r.chat.repos = []string{"mar/talos-config"}
	once := func(repo string) proposeArgs {
		return proposeArgs{Kind: "spawn-agent", Title: "q", Why: "w", Effect: []effectArg{{Type: model.EvAgentOnce,
			Payload: json.RawMessage(`{"prompt":"Bump Go and open a PR.","repo":"` + repo + `"}`)}}}
	}
	_, err := r.chat.draft(context.Background(), once("marnyg/talos-config"), t0, model.Model(complexID))
	if err == nil || !strings.Contains(err.Error(), "agents can be opened on: mar/talos-config") {
		t.Errorf("GitHub's name: %v", err)
	}
	if _, err := r.chat.draft(context.Background(), once("mar/talos-config"), t0, model.Model(complexID)); err != nil {
		t.Errorf("the forge's name: %v", err)
	}
	if p := r.chat.systemPrompt(model.NewState(), t0, llm.RoleSimple); !strings.Contains(p, "Agents can be opened on: mar/talos-config") {
		t.Errorf("system prompt does not name the forge's repos")
	}
	reply, _ := (&turn{c: r.chat}).listCapabilities(nil)
	if !strings.Contains(reply, `"agent_repos":["mar/talos-config"]`) {
		t.Errorf("list_capabilities: %s", reply)
	}
	// With no list, nothing is checked and nothing is said.
	r.chat.repos = nil
	if _, err := r.chat.draft(context.Background(), once("marnyg/talos-config"), t0, model.Model(complexID)); err != nil {
		t.Errorf("unchecked: %v", err)
	}
	if p := r.chat.systemPrompt(model.NewState(), t0, llm.RoleSimple); strings.Contains(p, "Agents can be opened on") {
		t.Errorf("system prompt names repos it was not given")
	}
}
