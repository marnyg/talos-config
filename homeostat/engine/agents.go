// Agents on demand: the approved agent.once sessions (model/agent.go),
// carried out by the tick through the registry's agent kind, before any
// loop acts. Each is started at most once: agent.started is appended
// before the parent is called, so a crash between the call and its
// answer turns into a plain failure at the next tick, never a second
// session. A failure is recorded, never retried: asking again is the
// owner's decision.
//
// Gates, like any act that costs attention 0: the attention budget
// never holds one (it tells no one), the tokens budget in breach or
// never observed does (a session is model calls, invariant 8), and a
// hard cap of model.AgentsPerDay sessions started per day does. A held
// session waits; it is not dropped.
package engine

import (
	"fmt"
	"time"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/model"
)

// agentKind is the effector kind that opens a session at the parent.
const agentKind = "agent"

// AgentAct is one approved session a tick dealt with: opened (Ref),
// failed (Err), or held (Held says why it waits).
type AgentAct struct {
	Once int64
	Ref  string
	Err  string
	Held string
}

// interrupted is the reason for a session started by an earlier run
// that never recorded an answer.
const interrupted = "interrupted: the homeostat stopped while asking the parent, so the session may or may not have opened; look at the parent before asking again"

func (r *run) agents(rep *Report) error {
	if r.dry || len(r.st.Agents) == 0 {
		return nil
	}
	started, err := r.agentsToday()
	if err != nil {
		return err
	}
	for _, a := range append([]model.AgentRun(nil), r.st.Agents...) {
		if a.Started {
			if _, err := r.emit(model.EvAgentFailed, "", model.AgentOutcome{Once: a.Seq, Reason: interrupted}); err != nil {
				return err
			}
			rep.Agents = append(rep.Agents, AgentAct{Once: a.Seq, Err: interrupted})
			continue
		}
		if why := r.agentHeld(started); why != "" {
			rep.Agents = append(rep.Agents, AgentAct{Once: a.Seq, Held: why})
			continue
		}
		if _, err := r.emit(model.EvAgentStarted, "", model.AgentOutcome{Once: a.Seq}); err != nil {
			return err
		}
		started++
		res, derr := r.e.o.Effectors.Do(r.ctx, agentRequest(a), r.e.o.Secrets)
		if derr != nil {
			reason := "the parent did not open it: " + derr.Error()
			rep.Agents = append(rep.Agents, AgentAct{Once: a.Seq, Err: reason})
			if _, err := r.emit(model.EvAgentFailed, "", model.AgentOutcome{Once: a.Seq, Reason: reason}); err != nil {
				return err
			}
			continue
		}
		if res.Ref == "" {
			res.Ref = "(the parent gave no link)"
		}
		rep.Agents = append(rep.Agents, AgentAct{Once: a.Seq, Ref: res.Ref})
		if _, err := r.emit(model.EvAgentOpened, "", model.AgentOutcome{Once: a.Seq, Ref: res.Ref, Detail: res.Detail}); err != nil {
			return err
		}
	}
	return nil
}

// agentRequest is the session as the agent effector takes it: a grant
// whose params are the approved payload, and nothing about any loop.
// Verbatim: the owner approved this exact prompt on a card, so a "{x}"
// in it is text, not a placeholder to fill.
func agentRequest(a model.AgentRun) effector.Request {
	p := map[string]string{"prompt": a.Prompt, "repo": a.Repo}
	for k, v := range map[string]string{"ref": a.Ref, "branch": a.Branch, "title": a.Title} {
		if v != "" {
			p[k] = v
		}
	}
	return effector.Request{
		Grant:    model.Grant{Effector: agentKind, Params: p, Tier: model.ActSilent},
		Loop:     model.Loop{Title: a.Title},
		Text:     a.Title,
		Act:      a.Seq,
		Verbatim: true,
	}
}

// agentHeld says why an approved session waits, or "".
func (r *run) agentHeld(startedToday int) string {
	if startedToday >= model.AgentsPerDay {
		return fmt.Sprintf("%d sessions started today, the most a day; it waits for tomorrow", startedToday)
	}
	if l, ok := r.st.Loops[tokens]; ok && !l.Retired {
		v := r.view[tokens]
		switch {
		case v == nil || !v.est.Known:
			return "tokens budget: never observed"
		case r.st.Runtime[tokens].State == model.Breach:
			return "tokens budget: in breach, no model may run"
		}
	}
	return ""
}

// agentsToday counts the sessions started since today began.
func (r *run) agentsToday() (int, error) {
	n := r.now.In(r.e.o.Location)
	day := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, r.e.o.Location)
	evs, err := r.e.o.Store.Events(r.ctx, model.EventFilter{Types: []string{model.EvAgentStarted}, Since: day})
	if err != nil {
		return 0, fmt.Errorf("agents: started today: %w", err)
	}
	return len(evs), nil
}
