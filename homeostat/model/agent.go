// Agents on demand: one-off work the owner approved, carried out as one
// coding-agent session at the parent actor. It is not a loop — there
// is no variable to hold — so it has its own purpose event (agent.once,
// invariant 2) and its own regulate events for what became of it. One-
// off work goes to the parent actor, never to a queue here (invariant
// 11): State keeps only the approved sessions not yet opened.
//
// The prompt is the whole brief a hosted model gets: values only, never
// a record a sensor read (invariant 6). That is the drafter's duty (the
// chat's system prompt says so); Apply checks the shape.
package model

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Event types of an agent on demand.
const (
	// EvAgentOnce (purpose) approves one session; payload AgentOnce.
	// It names no loop.
	EvAgentOnce = "agent.once"
	// EvAgentStarted (regulate) is appended right before the parent is
	// called, so a crash between the call and its answer cannot call
	// twice: a started session is never started again. Payload
	// AgentOutcome with Once only.
	EvAgentStarted = "agent.started"
	// EvAgentOpened (regulate): the parent opened the session; Ref is
	// its page. Payload AgentOutcome.
	EvAgentOpened = "agent.opened"
	// EvAgentFailed (regulate): it was not opened, and Reason says why
	// in plain words. Payload AgentOutcome.
	EvAgentFailed = "agent.failed"
)

// SpawnAgent is the proposal kind whose one effect is an agent.once.
const SpawnAgent = "spawn-agent"

// AgentsPerDay is the hard cap on sessions started per day (in the
// engine's time zone). An approved session past it waits for the next
// day; it is not dropped. Three is a few honest jobs a day and not a
// runaway: each session spends the parent's model budget.
const AgentsPerDay = 3

// Limits on an agent.once payload.
const (
	MaxAgentPrompt = 16000
	maxAgentField  = 200
)

// AgentOnce is one approved session: the body of the parent's
// POST /api/sessions, nothing else.
type AgentOnce struct {
	// Prompt is the whole brief; it must stand alone.
	Prompt string `json:"prompt"`
	// Repo is "owner/name".
	Repo string `json:"repo"`
	// Ref is where the session starts (a branch, tag or commit); empty
	// is the repository's default branch.
	Ref string `json:"ref,omitempty"`
	// Branch is where it pushes; empty lets the parent choose.
	Branch string `json:"branch,omitempty"`
	Title  string `json:"title,omitempty"`
}

// AgentOutcome is what became of an agent.once (by its seq).
type AgentOutcome struct {
	Once   int64  `json:"once"`
	Ref    string `json:"ref,omitempty"`
	Detail string `json:"detail,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// AgentRun is an approved session not yet opened or failed.
type AgentRun struct {
	// Seq and At are the agent.once's.
	Seq int64     `json:"seq"`
	At  time.Time `json:"at"`
	AgentOnce
	// Started is set by agent.started: the parent may have been
	// called, so the engine must not call it again.
	Started bool `json:"started,omitempty"`
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)

// ValidRepo says whether s looks like a repository, "owner/name".
func ValidRepo(s string) bool {
	if !repoName.MatchString(s) {
		return false
	}
	_, name, _ := strings.Cut(s, "/")
	return name != "." && name != ".."
}

// Validate checks the shape of an agent.once payload.
func (a AgentOnce) Validate() error {
	field := func(name, v string) error {
		if len(v) > maxAgentField {
			return fmt.Errorf("%s: longer than %d bytes", name, maxAgentField)
		}
		if strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return fmt.Errorf("%s %q: no spaces", name, v)
		}
		return nil
	}
	switch {
	case strings.TrimSpace(a.Prompt) == "":
		return fmt.Errorf("prompt: empty (it is the whole brief the agent gets)")
	case len(a.Prompt) > MaxAgentPrompt:
		return fmt.Errorf("prompt: longer than %d bytes", MaxAgentPrompt)
	case !ValidRepo(a.Repo):
		return fmt.Errorf("repo %q: want owner/name", a.Repo)
	case len(a.Title) > maxAgentField:
		return fmt.Errorf("title: longer than %d bytes", maxAgentField)
	case strings.ContainsFunc(a.Title, unicode.IsControl):
		return fmt.Errorf("title: one line")
	}
	if err := field("ref", a.Ref); err != nil {
		return err
	}
	return field("branch", a.Branch)
}

// applyAgent is Apply for the four agent events.
func (s *State) applyAgent(e Event, get func(any) error) error {
	if e.Loop != "" {
		return fmt.Errorf("event %q: names loop %q; an agent session belongs to no loop", e.Type, e.Loop)
	}
	if e.Type == EvAgentOnce {
		var a AgentOnce
		if err := get(&a); err != nil {
			return err
		}
		if err := a.Validate(); err != nil {
			return fmt.Errorf("agent.once: %w", err)
		}
		s.Agents = append(s.Agents, AgentRun{Seq: e.Seq, At: e.At, AgentOnce: a})
		return nil
	}
	var o AgentOutcome
	if err := get(&o); err != nil {
		return err
	}
	i := slices.IndexFunc(s.Agents, func(r AgentRun) bool { return r.Seq == o.Once })
	if i < 0 {
		return fmt.Errorf("%s: no approved session %d waiting", e.Type, o.Once)
	}
	switch e.Type {
	case EvAgentStarted:
		if s.Agents[i].Started {
			return fmt.Errorf("agent.started: session %d was started already", o.Once)
		}
		s.Agents = slices.Clone(s.Agents)
		s.Agents[i].Started = true
	case EvAgentOpened:
		if !s.Agents[i].Started || o.Ref == "" {
			return fmt.Errorf("agent.opened: session %d: wants agent.started first and a ref", o.Once)
		}
		s.Agents = slices.Delete(slices.Clone(s.Agents), i, i+1)
	case EvAgentFailed:
		if strings.TrimSpace(o.Reason) == "" {
			return fmt.Errorf("agent.failed: session %d: wants a reason", o.Once)
		}
		s.Agents = slices.Delete(slices.Clone(s.Agents), i, i+1)
	}
	if len(s.Agents) == 0 {
		s.Agents = nil
	}
	return nil
}
