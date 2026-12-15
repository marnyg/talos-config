// The reducer for agents on demand: what an agent.once must say, and
// that each approved session is carried out at most once.
package model

import (
	"strings"
	"testing"
)

func once() AgentOnce {
	return AgentOnce{Prompt: "Find why CI is red on main and open a PR that fixes it.", Repo: "marnyg/talos-config",
		Ref: "main", Branch: "agent/fix-main", Title: "Fix main"}
}

func TestAgentOnceRefusals(t *testing.T) {
	mut := func(f func(*AgentOnce)) AgentOnce { a := once(); f(&a); return a }
	for name, e := range map[string]Event{
		"no prompt":      ev(9, EvAgentOnce, "", mut(func(a *AgentOnce) { a.Prompt = "  \n" })),
		"no repo":        ev(9, EvAgentOnce, "", mut(func(a *AgentOnce) { a.Repo = "" })),
		"repo a url":     ev(9, EvAgentOnce, "", mut(func(a *AgentOnce) { a.Repo = "https://github.com/marnyg/talos-config" })),
		"repo one part":  ev(9, EvAgentOnce, "", mut(func(a *AgentOnce) { a.Repo = "talos-config" })),
		"repo three":     ev(9, EvAgentOnce, "", mut(func(a *AgentOnce) { a.Repo = "a/b/c" })),
		"repo dotdot":    ev(9, EvAgentOnce, "", mut(func(a *AgentOnce) { a.Repo = "marnyg/.." })),
		"ref with space": ev(9, EvAgentOnce, "", mut(func(a *AgentOnce) { a.Ref = "main; rm" })),
		"long prompt":    ev(9, EvAgentOnce, "", mut(func(a *AgentOnce) { a.Prompt = strings.Repeat("x", MaxAgentPrompt+1) })),
		"bound to loop":  ev(9, EvAgentOnce, "bathroom", once()),
		"no payload":     ev(9, EvAgentOnce, "", nil),
		"start nothing":  ev(9, EvAgentStarted, "", AgentOutcome{Once: 9}),
		"open nothing":   ev(9, EvAgentOpened, "", AgentOutcome{Once: 9, Ref: "x"}),
		"fail nothing":   ev(9, EvAgentFailed, "", AgentOutcome{Once: 9, Reason: "x"}),
	} {
		s := seeded(t).Clone()
		if err := s.Apply(e); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if LevelOf(EvAgentOnce) != Purpose || LevelOf(EvAgentStarted) != Regulate ||
		LevelOf(EvAgentOpened) != Regulate || LevelOf(EvAgentFailed) != Regulate {
		t.Error("levels: agent.once is purpose (a human's), the rest regulate")
	}
}

func TestAgentOnceLifecycle(t *testing.T) {
	s := seeded(t)
	must(t, s.Apply(ev(3, EvAgentOnce, "", once())))
	must(t, s.Apply(ev(4, EvAgentOnce, "", AgentOnce{Prompt: "Update flake.lock.", Repo: "marnyg/talos-config"})))
	if len(s.Agents) != 2 || s.Agents[0].Seq != 3 || s.Agents[0].Repo != "marnyg/talos-config" || s.Agents[1].Seq != 4 {
		t.Fatalf("pending: %+v", s.Agents)
	}
	// Replays survive a clone (a restart is a replay).
	if c := s.Clone(); len(c.Agents) != 2 || c.Agents[0].Prompt != once().Prompt {
		t.Fatalf("clone: %+v", c.Agents)
	}

	if s.Apply(ev(5, EvAgentOpened, "", AgentOutcome{Once: 3, Ref: "http://agents/s/1"})) == nil {
		t.Error("opened before started")
	}
	must(t, s.Apply(ev(5, EvAgentStarted, "", AgentOutcome{Once: 3})))
	if !s.Agents[0].Started {
		t.Fatal("started is not kept")
	}
	if s.Apply(ev(6, EvAgentStarted, "", AgentOutcome{Once: 3})) == nil {
		t.Error("a session was started twice")
	}
	if s.Apply(ev(6, EvAgentOpened, "", AgentOutcome{Once: 3})) == nil {
		t.Error("opened without a ref")
	}
	must(t, s.Apply(ev(6, EvAgentOpened, "", AgentOutcome{Once: 3, Ref: "http://agents/s/1"})))
	if len(s.Agents) != 1 || s.Agents[0].Seq != 4 {
		t.Fatalf("after opening: %+v", s.Agents)
	}
	if s.Apply(ev(7, EvAgentStarted, "", AgentOutcome{Once: 3})) == nil {
		t.Error("an opened session was started again")
	}
	if s.Apply(ev(7, EvAgentFailed, "", AgentOutcome{Once: 4})) == nil {
		t.Error("failed without a reason")
	}
	must(t, s.Apply(ev(7, EvAgentStarted, "", AgentOutcome{Once: 4})))
	must(t, s.Apply(ev(8, EvAgentFailed, "", AgentOutcome{Once: 4, Reason: "the parent's token is not mounted"})))
	if s.Agents != nil {
		t.Fatalf("nothing should wait: %+v", s.Agents)
	}
}

func TestValidRepo(t *testing.T) {
	for s, want := range map[string]bool{
		"marnyg/talos-config": true, "a/b.c_d-e": true, "marnyg/": false, "/x": false,
		"mar nyg/x": false, "-x/y": false, "x/y/z": false, "x/.": false,
	} {
		if ValidRepo(s) != want {
			t.Errorf("ValidRepo(%q) = %v", s, !want)
		}
	}
}
