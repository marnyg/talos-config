// One turn of the conversation: the owner's message, answered by the
// simple model — or, after one hand-off, by the complex one; with one
// model for both roles there is no hand-off — reading
// through tools, streamed to the panel as server-sent events. The loop
// is this package's rather than llm.RunTools because a hand-off ends a
// role mid-turn and the panel shows each tool call as it happens.
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/llm"
)

// The events the panel's script reads off /chat/send.
const (
	evDelta    = "delta"    // {"text"}: answer text as it arrives
	evTool     = "tool"     // {"line"}: one quiet line per tool call
	evHandoff  = "handoff"  // {"reason"}: drop the text so far
	evProposal = "proposal" // {"id","card"}: load the card
	evError    = "error"    // {"text"}: a plain sentence
	evDone     = "done"     // {}
)

// budgetSentence is what the owner reads when invariant 8 stops a call.
const budgetSentence = "The token budget is in breach; model calls are stopped."

type sse struct {
	w io.Writer
	f http.Flusher
}

func (s *sse) event(name string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, b)
	if s.f != nil {
		s.f.Flush()
	}
}

type turn struct {
	c   *Chat
	ctx context.Context
	now time.Time
	out *sse
	// model is the id the provider answered with; a proposal's actor.
	model   string
	handoff string
	said    strings.Builder
	entries []entry
}

func (t *turn) line(s string) {
	if s == "" {
		return
	}
	t.out.event(evTool, map[string]string{"line": s})
	t.entries = append(t.entries, entry{Kind: "tool", Text: s})
}

func (t *turn) proposed(id string) {
	t.out.event(evProposal, map[string]string{"id": id, "card": "/decisions/" + id + "/card"})
	t.entries = append(t.entries, entry{Kind: "card", Card: id})
}

func (c *Chat) send(w http.ResponseWriter, r *http.Request) {
	h, ok := c.human(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4*maxInput)
	text := strings.TrimSpace(r.FormValue("text"))
	switch {
	case text == "":
		http.Error(w, "say something", http.StatusBadRequest)
		return
	case len(text) > maxInput:
		http.Error(w, fmt.Sprintf("that is longer than %d bytes", maxInput), http.StatusRequestEntityTooLarge)
		return
	}

	c.mu.Lock()
	cv := c.convLocked(h.Name())
	if cv.busy {
		c.mu.Unlock()
		http.Error(w, "a reply is still being written", http.StatusConflict)
		return
	}
	cv.busy = true
	history := append([]llm.Message(nil), cv.history...)
	cv.add(entry{Kind: "user", Text: text})
	c.mu.Unlock()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	f, _ := w.(http.Flusher)
	out := &sse{w: w, f: f}

	answer, entries := c.turn(r.Context(), history, text, out)

	c.mu.Lock()
	for _, e := range entries {
		cv.add(e)
	}
	if answer != "" {
		cv.remember(llm.Message{Role: "user", Content: text})
		cv.remember(llm.Message{Role: "assistant", Content: answer})
	}
	cv.busy = false
	c.mu.Unlock()
	out.event(evDone, struct{}{})
}

// turn answers one message and returns the answer and the transcript
// entries it made.
func (c *Chat) turn(ctx context.Context, history []llm.Message, text string, out *sse) (string, []entry) {
	t := &turn{c: c, ctx: ctx, now: c.now(), out: out}
	st, err := c.store.State(ctx)
	if err != nil {
		t.fail(err)
		return "", t.entries
	}
	msgs := func(role string) []llm.Message {
		m := []llm.Message{{Role: "system", Content: c.systemPrompt(st, t.now, role)}}
		m = append(m, history...)
		return append(m, llm.Message{Role: "user", Content: text})
	}
	answer, err := t.run(llm.RoleSimple, msgs(llm.RoleSimple))
	if err == nil && t.handoff != "" {
		out.event(evHandoff, map[string]string{"reason": t.handoff})
		t.line("handed to the stronger model: " + t.handoff)
		answer, err = t.run(llm.RoleComplex, msgs(llm.RoleComplex))
	}
	if err != nil {
		t.fail(err)
	}
	if answer != "" {
		t.entries = append(t.entries, entry{Kind: "assistant", Text: answer})
	}
	return answer, t.entries
}

func (t *turn) fail(err error) {
	var s string
	switch {
	case errors.Is(err, llm.ErrBudget):
		s = budgetSentence
	case errors.Is(err, context.Canceled):
		s = "Stopped."
	default:
		s = "The model could not answer: " + firstLine(err.Error())
	}
	t.out.event(evError, map[string]string{"text": s})
	t.entries = append(t.entries, entry{Kind: "error", Text: s})
}

// run lets one role answer: call, run the tools it asked for, call
// again, until it answers in words, hands off, or hits maxSteps. It
// returns all the text the role said this turn (what the panel shows).
func (t *turn) run(role string, msgs []llm.Message) (string, error) {
	t.said.Reset()
	t.handoff = ""
	tools := t.c.toolsFor(role)
	req := llm.Request{Role: role, Reason: "chat", Messages: msgs, Tools: specs(tools)}
	for step := 0; step < maxSteps; step++ {
		resp, err := t.c.llm.Stream(t.ctx, req, func(d llm.Delta) {
			if d.Content != "" {
				t.out.event(evDelta, map[string]string{"text": d.Content})
			}
		})
		if err != nil {
			return t.said.String(), err
		}
		t.model = resp.Model
		t.said.WriteString(resp.Message.Content)
		if len(resp.Message.ToolCalls) == 0 {
			return t.said.String(), nil
		}
		req.Messages = append(req.Messages, resp.Message)
		for _, call := range resp.Message.ToolCalls {
			var reply, line string
			if tl, ok := tools[call.Function.Name]; ok {
				reply, line = tl.run(t, json.RawMessage(call.Function.Arguments))
			} else {
				reply, line = fmt.Sprintf("error: unknown tool %q", call.Function.Name), "asked for an unknown tool: "+call.Function.Name
			}
			t.line(line)
			req.Messages = append(req.Messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: reply})
		}
		if t.handoff != "" {
			return "", nil
		}
		if err := t.ctx.Err(); err != nil {
			return t.said.String(), err
		}
	}
	return t.said.String(), fmt.Errorf("the model kept calling tools; stopped after %d calls", maxSteps)
}
