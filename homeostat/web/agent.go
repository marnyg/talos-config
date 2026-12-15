// Agents on demand in words: the card of a spawn-agent proposal says
// exactly which session approval opens, with the whole prompt one tap
// away (a decision appends the effect unchanged, invariant 2), and the
// ledger links the session the parent opened.
package web

import (
	"encoding/json"
	"html/template"
	"net/url"

	"github.com/marnyg/talos-config/homeostat/model"
)

// agentOnceWords is an agent.once on a card.
func agentOnceWords(ef model.Event, out Effect) Effect {
	var a model.AgentOnce
	if json.Unmarshal(ef.Payload, &a) != nil {
		out.Words = hf("agent.once (the payload could not be read)")
		return out
	}
	at := hf("its default branch")
	if a.Ref != "" {
		at = code(a.Ref)
	}
	title := a.Title
	if title == "" {
		title = firstLine(a.Prompt, 80)
	}
	out.Words = hf("open an agent session on %s at %s: %s", code(a.Repo), at, title)
	if err := a.Validate(); err != nil {
		out.Words += hf(" (approval will be refused: %s)", err.Error())
	}
	if a.Branch != "" {
		out.Lines = append(out.Lines, hf("it pushes to %s", code(a.Branch)))
	}
	out.Lines = append(out.Lines,
		hf("<details><summary>the prompt: the whole brief the agent gets</summary><pre>%s</pre></details>", a.Prompt),
		hf("one session at the parent actor, opened at the next tick; at most %d start a day, and none while the tokens budget is in breach", model.AgentsPerDay))
	return out
}

// describeAgent is an agent event on a ledger line; ok is false for
// any other type.
func describeAgent(ev model.Event) (template.HTML, bool) {
	get := func(v any) bool { return json.Unmarshal(ev.Payload, v) == nil }
	var (
		a model.AgentOnce
		o model.AgentOutcome
	)
	switch ev.Type {
	case model.EvAgentOnce:
		if get(&a) {
			return hf("allowed one agent session on %s: %s", code(a.Repo), a.Title), true
		}
	case model.EvAgentStarted:
		if get(&o) {
			return hf("asked the parent to open agent session #%d", o.Once), true
		}
	case model.EvAgentOpened:
		if get(&o) {
			h := hf("agent session #%d opened: %s", o.Once, link(o.Ref))
			if o.Detail != "" {
				h += hf(" — %s", o.Detail)
			}
			return h, true
		}
	case model.EvAgentFailed:
		if get(&o) {
			return hf("agent session #%d not opened — %s", o.Once, o.Reason), true
		}
	default:
		return "", false
	}
	return hf("%s (the payload could not be read)", ev.Type), true
}

// link is an http(s) URL as a link, anything else as text.
func link(ref string) template.HTML {
	if u, err := url.Parse(ref); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return hf(`<a href="%s">%s</a>`, ref, ref)
	}
	return hf("%s", ref)
}

// firstLine is the first line of s, cut to n runes.
func firstLine(s string, n int) string {
	for i, r := range s {
		if r == '\n' {
			s = s[:i]
			break
		}
	}
	if rs := []rune(s); len(rs) > n {
		s = string(rs[:n]) + "…"
	}
	return s
}
