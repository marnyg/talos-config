// Agents on demand on the pages: the spawn-agent card words the session
// with the whole prompt one tap away, and the Integrity ledger links the
// session the parent opened.
package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/marnyg/talos-config/homeostat/model"
)

const spawnPrompt = "Find why CI is red on main in marnyg/talos-config and open a PR that fixes it.\nDo not merge."

func spawnProposal() model.Proposal {
	return model.Proposal{ID: "sp", Kind: model.SpawnAgent, Title: "Open an agent to fix main?", Why: "main is red",
		Effect: []model.Event{{Level: model.Purpose, Type: model.EvAgentOnce, Payload: model.MustPayload(model.AgentOnce{
			Prompt: spawnPrompt, Repo: "marnyg/talos-config", Ref: "main", Branch: "agent/fix-main", Title: "Fix main",
		})}}}
}

func TestSpawnCardWordsTheSession(t *testing.T) {
	f := newFixture(t)
	f.propose(spawnProposal())
	_, card := f.get("/decisions/sp/card")
	for _, want := range []string{
		"open an agent session on <code>marnyg/talos-config</code> at <code>main</code>: Fix main",
		"it pushes to <code>agent/fix-main</code>",
		"<details><summary>the prompt: the whole brief the agent gets</summary><pre>Find why CI is red on main in marnyg/talos-config and open a PR that fixes it.\nDo not merge.</pre></details>",
		`action="/decisions/sp"`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("card lacks %q:\n%s", want, card)
		}
	}
	// No ref, no title: the default branch and the prompt's first line.
	e := effectOf(model.Event{Type: model.EvAgentOnce, Payload: model.MustPayload(model.AgentOnce{Prompt: spawnPrompt, Repo: "a/b"})}, f.state())
	if want := "open an agent session on <code>a/b</code> at its default branch: Find why CI is red on main in marnyg/talos-config and open a PR that fixes it."; string(e.Words) != want {
		t.Errorf("words %s", e.Words)
	}
	// A bad one says approval will be refused.
	e = effectOf(model.Event{Type: model.EvAgentOnce, Payload: model.MustPayload(model.AgentOnce{Prompt: "x", Repo: "talos-config"})}, f.state())
	if !strings.Contains(string(e.Words), "approval will be refused: repo &#34;talos-config&#34;: want owner/name") {
		t.Errorf("bad words %s", e.Words)
	}
}

func TestIntegrityLinksTheSession(t *testing.T) {
	f := newFixture(t)
	f.propose(spawnProposal())
	rec := f.post(post{path: "/decisions/sp", form: url.Values{"choice": {"approve"}}, who: "phone"})
	if rec.Code != 303 && rec.Code != 200 {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	st := f.state()
	if len(st.Agents) != 1 {
		t.Fatalf("waiting: %+v", st.Agents)
	}
	once := st.Agents[0].Seq
	ctx := context.Background()
	for _, e := range []model.Event{
		{Type: model.EvAgentStarted, Payload: model.MustPayload(model.AgentOutcome{Once: once})},
		{Type: model.EvAgentOpened, Payload: model.MustPayload(model.AgentOutcome{Once: once, Ref: "http://agents.gw.mesh.internal/s/abc123", Detail: "session queued"})},
	} {
		e.Actor = model.System("engine")
		if _, err := f.led.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	_, page := f.get("/integrity")
	for _, want := range []string{
		"allowed one agent session on <code>marnyg/talos-config</code>: Fix main",
		"asked the parent to open agent session #",
		`opened: <a href="http://agents.gw.mesh.internal/s/abc123">http://agents.gw.mesh.internal/s/abc123</a> — session queued`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("integrity lacks %q", want)
		}
	}
	// A ref that is not an http(s) URL is text, never a link.
	if h := link("javascript:alert(1)"); strings.Contains(string(h), "<a") {
		t.Errorf("link %s", h)
	}
	if h, _ := describeAgent(model.Event{Type: model.EvAgentFailed, Payload: model.MustPayload(model.AgentOutcome{Once: 7, Reason: `agent: secret "parent-token": not mounted or empty`})}); !strings.Contains(string(h), "agent session #7 not opened — agent: secret &#34;parent-token&#34;: not mounted or empty") {
		t.Errorf("failed: %s", h)
	}
}
