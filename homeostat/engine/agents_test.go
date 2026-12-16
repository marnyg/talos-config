// Agents on demand in the tick: an approved session is opened exactly
// once, survives a restart between the approval and the tick, fails in
// plain words without the parent's token, and waits behind the daily
// cap and the tokens budget (invariant 8).
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/effector/agent"
	"github.com/marnyg/talos-config/homeostat/ledger"
	"github.com/marnyg/talos-config/homeostat/model"
)

func agentOnce(title string) model.Event {
	return model.Event{Type: model.EvAgentOnce, Payload: model.MustPayload(model.AgentOnce{
		Prompt: "Update flake.lock, run the gates, open a PR.", Repo: "marnyg/talos-config",
		Ref: "main", Branch: "agent/" + title, Title: title,
	})}
}

func agentRig(t *testing.T, loops ...model.Loop) (*rig, *fakeEff) {
	r := newRig(t, loops...)
	ag := &fakeEff{actuates: true}
	r.opts.Effectors[agentKind] = ag
	r.eng = New(r.opts)
	return r, ag
}

func agentOutcomes(t *testing.T, evs []model.Event) []model.AgentOutcome {
	t.Helper()
	var out []model.AgentOutcome
	for _, e := range evs {
		var o model.AgentOutcome
		if err := json.Unmarshal(e.Payload, &o); err != nil {
			t.Fatal(err)
		}
		out = append(out, o)
	}
	return out
}

func TestAgentOnceIsOpenedOnce(t *testing.T) {
	r, ag := agentRig(t)
	r.decree(agentOnce("lock"))
	rep := r.tick(0)
	if len(ag.calls) != 1 {
		t.Fatalf("%d calls to the agent kind, want 1", len(ag.calls))
	}
	c := ag.calls[0]
	if c.Grant.Effector != agentKind || c.Grant.Params["prompt"] != "Update flake.lock, run the gates, open a PR." ||
		c.Grant.Params["repo"] != "marnyg/talos-config" || c.Grant.Params["ref"] != "main" ||
		c.Grant.Params["branch"] != "agent/lock" || c.Grant.Params["title"] != "lock" || c.Act != 1 {
		t.Fatalf("request: %+v", c)
	}
	if len(rep.Agents) != 1 || rep.Agents[0].Ref != "agent#1" || rep.Agents[0].Once != 1 {
		t.Fatalf("report: %+v", rep.Agents)
	}
	if got := types(r.events(model.EvAgentStarted, model.EvAgentOpened, model.EvAgentFailed)); strings.Join(got, ",") != "agent.started,agent.opened" {
		t.Fatalf("events %v", got)
	}
	if o := agentOutcomes(t, r.events(model.EvAgentOpened)); o[0].Once != 1 || o[0].Ref != "agent#1" {
		t.Fatalf("opened: %+v", o)
	}
	for _, e := range r.events(model.EvAgentStarted, model.EvAgentOpened) {
		if e.Actor != model.System(component) || e.Loop != "" {
			t.Errorf("%s by %+v on %q", e.Type, e.Actor, e.Loop)
		}
	}
	r.tick(time.Minute)
	r.tick(time.Hour)
	if len(ag.calls) != 1 {
		t.Fatalf("%d calls after more ticks, want still 1", len(ag.calls))
	}
	if st, _ := r.store.State(context.Background()); st.Agents != nil {
		t.Fatalf("still waiting: %+v", st.Agents)
	}
}

// A crash after agent.started and before the answer: the next tick
// says so and does not call the parent again.
func TestAgentStartedButUnansweredFailsPlainly(t *testing.T) {
	r, ag := agentRig(t)
	r.decree(agentOnce("lock"))
	if _, err := r.store.Append(context.Background(), model.Event{Type: model.EvAgentStarted, Actor: model.System(component),
		Payload: model.MustPayload(model.AgentOutcome{Once: 1})}); err != nil {
		t.Fatal(err)
	}
	rep := r.tick(0)
	if len(ag.calls) != 0 {
		t.Fatal("a started session was started again")
	}
	o := agentOutcomes(t, r.events(model.EvAgentFailed))
	if len(o) != 1 || o[0].Reason != interrupted || rep.Agents[0].Err != interrupted {
		t.Fatalf("failed: %+v", o)
	}
}

func TestAgentFailureIsRecordedNotRetried(t *testing.T) {
	r, ag := agentRig(t)
	ag.err = errors.New("agent: submit session: status 503")
	r.decree(agentOnce("lock"))
	r.tick(0)
	r.tick(time.Minute)
	if len(ag.calls) != 1 {
		t.Fatalf("%d calls, want 1 (a failure is not retried)", len(ag.calls))
	}
	o := agentOutcomes(t, r.events(model.EvAgentFailed))
	if len(o) != 1 || o[0].Reason != "the parent did not open it: agent: submit session: status 503" {
		t.Fatalf("failed: %+v", o)
	}
}

func TestAgentsPerDayCap(t *testing.T) {
	r, ag := agentRig(t)
	for _, n := range []string{"a", "b", "c", "d"} {
		r.decree(agentOnce(n))
	}
	rep := r.tick(0)
	if len(ag.calls) != model.AgentsPerDay {
		t.Fatalf("%d calls, want the cap %d", len(ag.calls), model.AgentsPerDay)
	}
	held := rep.Agents[len(rep.Agents)-1]
	if held.Once != 4 || !strings.Contains(held.Held, "the most a day") {
		t.Fatalf("the fourth: %+v", held)
	}
	r.tick(time.Hour)
	if len(ag.calls) != model.AgentsPerDay {
		t.Fatal("the cap did not hold within the day")
	}
	r.tick(24 * time.Hour) // t0 is 09:00: the next day
	if len(ag.calls) != model.AgentsPerDay+1 || ag.calls[3].Grant.Params["title"] != "d" {
		t.Fatalf("next day: %d calls", len(ag.calls))
	}
}

func TestAgentWaitsWhileTokensInBreach(t *testing.T) {
	tok := loop(string(tokens), 1, 3)
	tok.Domain, tok.Budget = model.Self, true
	r, ag := agentRig(t, tok)
	r.decree(agentOnce("lock"))
	r.set(string(tokens), 3.5)
	rep := r.tick(0)
	if len(ag.calls) != 0 || len(rep.Agents) != 1 || rep.Agents[0].Held != "tokens budget: in breach, no model may run" {
		t.Fatalf("calls %d, report %+v", len(ag.calls), rep.Agents)
	}
	r.set(string(tokens), 0.5)
	r.tick(time.Minute)
	if len(ag.calls) != 1 {
		t.Fatalf("%d calls once tokens is back in band, want 1", len(ag.calls))
	}
}

// The real agent effector with no parent token mounted: a plain
// failure, no request reaches the parent, the tick goes on.
func TestAgentWithoutTokenFailsPlainly(t *testing.T) {
	var hits int
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits++ }))
	defer parent.Close()
	r := newRig(t)
	r.opts.Effectors[agentKind] = agent.New(parent.URL, "http://agents.example")
	r.eng = New(r.opts)
	r.decree(agentOnce("lock"))
	r.tick(0)
	o := agentOutcomes(t, r.events(model.EvAgentFailed))
	if len(o) != 1 || !strings.Contains(o[0].Reason, `secret "parent-token": not mounted`) {
		t.Fatalf("failed: %+v", o)
	}
	if hits != 0 {
		t.Fatalf("the parent got %d requests without a token", hits)
	}
}

// The real agent effector: an approved prompt reaches the parent as the
// owner read it on the card; "{value}" in it is not a placeholder.
func TestAgentOnceSendsTheApprovedPromptVerbatim(t *testing.T) {
	const approved = "Find why {title} reads {value}; open a PR."
	var got struct{ Prompt string }
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id":"s-1","status":"queued"}`))
	}))
	defer parent.Close()
	r := newRig(t)
	r.opts.Effectors[agentKind] = agent.New(parent.URL, "http://agents.example")
	r.opts.Secrets = oneSecret{agent.DefaultSecret: "tok"}
	r.eng = New(r.opts)
	once := agentOnce("why")
	var a model.AgentOnce
	_ = json.Unmarshal(once.Payload, &a)
	a.Prompt = approved
	once.Payload = model.MustPayload(a)
	r.decree(once)
	r.tick(0)
	if got.Prompt != approved {
		t.Fatalf("prompt sent %q, want %q", got.Prompt, approved)
	}
}

type oneSecret map[string]string

func (s oneSecret) Secret(name string) (string, error) {
	if v, ok := s[name]; ok {
		return v, nil
	}
	return "", errors.New("not mounted")
}

// The approval lands, the process stops, a new one opens the same
// ledger: the session is opened by the first tick after, once.
func TestAgentOnceSurvivesARestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "homeostat.db")
	clock := func() time.Time { return t0 }
	l, err := ledger.Open(path, ledger.WithNow(clock))
	if err != nil {
		t.Fatal(err)
	}
	once := agentOnce("lock")
	once.Level = model.Purpose
	if _, err := l.Append(ctx, model.Event{Type: model.EvProposed, Actor: model.Model("test"), Payload: model.MustPayload(model.Proposal{
		ID: "p1", Kind: model.SpawnAgent, Title: "Update the lock?", Why: "it is old", Effect: []model.Event{once},
	})}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Decide(ctx, authz.ForTest(t, "owner"), "p1", "approve", ""); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	l, err = ledger.Open(path, ledger.WithNow(clock))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ag := &countingAgent{}
	eng := New(Options{Store: l, Effectors: effector.Registry{agentKind: ag}})
	for i := range 3 {
		if _, err := eng.Tick(ctx, t0.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if ag.n != 1 {
		t.Fatalf("%d sessions after the restart, want 1", ag.n)
	}
	evs, _ := l.Events(ctx, model.EventFilter{Types: []string{model.EvAgentOpened}})
	if len(evs) != 1 {
		t.Fatalf("%d agent.opened", len(evs))
	}
}

type countingAgent struct {
	mu sync.Mutex
	n  int
}

func (*countingAgent) Actuates() bool { return true }
func (c *countingAgent) Do(context.Context, effector.Request, model.Secrets) (effector.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return effector.Result{Ref: "http://agents.example/s/1"}, nil
}
