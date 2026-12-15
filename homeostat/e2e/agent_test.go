// The agent-on-demand scene: the owner asks the chat for an agent, the
// model proposes a spawn-agent card, the owner approves it, and the
// next tick opens exactly one session at a fake parent actor; the
// Integrity page links it. Invariants 2 (the approval is the person's)
// and 7 (the model only proposed) are checked on the way.
package e2e

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

// parent is sap's parent actor: POST /api/sessions with a bearer.
type parent struct {
	mu    sync.Mutex
	posts []map[string]string
	auth  []string
}

func (p *parent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/api/sessions" {
		http.NotFound(w, r)
		return
	}
	var b map[string]string
	json.NewDecoder(r.Body).Decode(&b)
	p.mu.Lock()
	p.posts = append(p.posts, b)
	p.auth = append(p.auth, r.Header.Get("Authorization"))
	p.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	w.Write([]byte(`{"id":"s-42","status":"queued"}`))
}

func (p *parent) seen() ([]map[string]string, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]map[string]string(nil), p.posts...), append([]string(nil), p.auth...)
}

func TestOwnerAsksTheChatForAnAgent(t *testing.T) {
	r := boot(t)
	fp := &parent{}
	ps := httptest.NewServer(fp)
	t.Cleanup(ps.Close)
	pu, _ := url.Parse(ps.URL)
	r.routes["parent.invalid"] = pu
	if err := os.WriteFile(filepath.Join(r.secrets, "parent-token"), []byte("tok-parent\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	spawn := `{"kind":"spawn-agent","title":"Open an agent to bump Go in homeostat?","why":"you asked for it",` +
		`"effect":[{"type":"agent.once","payload":{"prompt":"In marnyg/talos-config, bump the go directive in homeostat/go.mod to 1.27, run the homeostat checks, open a PR. Do not merge.",` +
		`"repo":"marnyg/talos-config","ref":"main","branch":"agent/go-bump","title":"Bump Go in homeostat"}}]}`
	r.or.mu.Lock()
	r.or.script = [][]toolCall{{{"hand_to_complex", `{"reason":"a one-off job"}`}}, {{"propose", spawn}}, nil}
	r.or.text = []string{"", "", "Proposed: approve the card and an agent starts on it."}
	r.or.mu.Unlock()

	code, stream := r.do(req{method: http.MethodPost, path: "/chat/send", form: url.Values{"text": {"get an agent to bump Go in homeostat"}}, token: true, sameOrigin: true})
	if code != http.StatusOK {
		t.Fatalf("chat send = %d %q", code, stream)
	}
	var prop struct{ ID, Card string }
	sc := bufio.NewScanner(strings.NewReader(stream))
	ev := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			ev = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: ") && ev == "proposal":
			json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &prop)
		case strings.HasPrefix(line, "data: ") && ev == "error":
			t.Errorf("chat error: %s", line)
		}
	}
	if prop.ID == "" {
		t.Fatalf("no proposal in the stream:\n%s", stream)
	}
	if p := r.state().Proposals[prop.ID]; p.Kind != model.SpawnAgent || p.By.Kind != "model" || p.Status != "open" {
		t.Fatalf("proposal %+v", p)
	}
	// Nothing reaches the parent on a model's word (invariant 7).
	r.tick()
	if posts, _ := fp.seen(); len(posts) != 0 {
		t.Fatal("the parent was called before the owner decided")
	}

	card := r.get(prop.Card)
	for _, want := range []string{"open an agent session on <code>marnyg/talos-config</code> at <code>main</code>: Bump Go in homeostat",
		"the whole brief the agent gets", "bump the go directive in homeostat/go.mod"} {
		if !strings.Contains(card, want) {
			t.Errorf("card lacks %q:\n%s", want, card)
		}
	}
	code, frag := r.do(req{method: http.MethodPost, path: "/decisions/" + prop.ID, form: url.Values{"choice": {"approve"}}, token: true, sameOrigin: true, htmx: true})
	if code != http.StatusOK || !strings.Contains(frag, "approved") {
		t.Fatalf("approve = %d %q", code, frag)
	}
	once := r.events(model.EventFilter{Types: []string{model.EvAgentOnce}})
	if len(once) != 1 || once[0].Actor != (model.Actor{Kind: "human", Name: device}) {
		t.Fatalf("agent.once: %+v (want one, by the person)", once)
	}

	r.clock.add(time.Minute)
	r.tick()
	r.clock.add(time.Minute)
	r.tick()
	posts, auth := fp.seen()
	if len(posts) != 1 {
		t.Fatalf("the parent got %d sessions, want 1", len(posts))
	}
	b := posts[0]
	if auth[0] != "Bearer tok-parent" || b["repo"] != "marnyg/talos-config" || b["ref"] != "main" ||
		b["branch"] != "agent/go-bump" || b["title"] != "Bump Go in homeostat" || !strings.HasPrefix(b["prompt"], "In marnyg/talos-config, bump") {
		t.Errorf("session %+v (auth %q)", b, auth[0])
	}
	integ := r.get("/integrity")
	if !strings.Contains(integ, `<a href="http://agents.invalid/s/s-42">`) {
		t.Error("the Integrity ledger does not link the session")
	}
}
