// The tool loop and the key status. RunTools is the only loop here:
// call, run what the model asked for, call again, a bounded number of
// times. A tool only answers the model; whatever it may touch is the
// caller's to restrict (invariant 7: a model proposes, never decides).
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
)

// Tool is a function the model may call. Its name is its key in the
// map handed to RunTools. Run gets the arguments as the model wrote
// them (JSON text) and returns the reply the model will read.
type Tool struct {
	Description string
	Parameters  json.RawMessage // JSON schema; nil means no arguments
	Run         func(ctx context.Context, args string) (string, error)
}

// ErrMaxSteps is returned with the last response when the model still
// wanted tools after maxSteps calls.
var ErrMaxSteps = errors.New("llm: tool loop hit its step limit")

// RunTools calls the model, runs the tools it asks for, and calls it
// again with their replies, until it answers without a tool call or
// maxSteps calls were made. If req.Tools is empty it is built from
// tools. An unknown tool or a tool's error is the tool's reply: the
// model sees it and may recover, the loop does not abort. onDelta nil
// means Chat, otherwise Stream. Usage in the result is summed over
// all calls; each call was metered on its own.
func (c *Client) RunTools(ctx context.Context, req Request, tools map[string]Tool, maxSteps int, onDelta func(Delta)) (Response, error) {
	if maxSteps < 1 {
		maxSteps = 1
	}
	if len(req.Tools) == 0 {
		req.Tools = specs(tools)
	}
	req.Messages = append([]Message(nil), req.Messages...)
	var (
		total      Usage
		transcript []Message
	)
	for step := 0; ; step++ {
		var (
			resp Response
			err  error
		)
		if onDelta != nil {
			resp, err = c.Stream(ctx, req, onDelta)
		} else {
			resp, err = c.Chat(ctx, req)
		}
		total.In += resp.Usage.In
		total.Out += resp.Usage.Out
		total.USD += resp.Usage.USD
		resp.Usage = total
		if err != nil {
			resp.Transcript = transcript
			return resp, err
		}
		transcript = append(transcript, resp.Message)
		resp.Transcript = transcript
		if len(resp.Message.ToolCalls) == 0 {
			return resp, nil
		}
		if step+1 >= maxSteps {
			return resp, ErrMaxSteps
		}
		req.Messages = append(req.Messages, resp.Message)
		for _, call := range resp.Message.ToolCalls {
			reply := Message{Role: "tool", ToolCallID: call.ID, Content: runTool(ctx, tools, call)}
			req.Messages = append(req.Messages, reply)
			transcript = append(transcript, reply)
		}
		if err := ctx.Err(); err != nil {
			resp.Transcript = transcript
			return resp, err
		}
	}
}

func runTool(ctx context.Context, tools map[string]Tool, call ToolCall) string {
	t, ok := tools[call.Function.Name]
	if !ok || t.Run == nil {
		return fmt.Sprintf("error: unknown tool %q", call.Function.Name)
	}
	reply, err := t.Run(ctx, call.Function.Arguments)
	if err != nil {
		return "error: " + err.Error()
	}
	return reply
}

// specs is sorted by name so the request, and so the provider's
// prompt cache, does not change with map order.
func specs(tools map[string]Tool) []ToolSpec {
	out := make([]ToolSpec, 0, len(tools))
	for name, t := range tools {
		out = append(out, ToolSpec{Name: name, Description: t.Description, Parameters: t.Parameters})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// KeyStatus is the key's spend as OpenRouter counts it, in USD. Limit
// and LimitRemaining are nil when the key has no cap; LimitReset is the
// cap's window ("daily", "weekly", "monthly", "" for all-time). It is a
// reading for the token-budget sensor, not a model call, so it is
// neither gated nor metered.
type KeyStatus struct {
	Label          string
	Usage          float64
	UsageDaily     float64
	UsageWeekly    float64
	UsageMonthly   float64
	Limit          *float64
	LimitRemaining *float64
	LimitReset     string
	FreeTier       bool
}

// KeyStatus reads GET /key.
func (c *Client) KeyStatus(ctx context.Context) (KeyStatus, error) {
	key, err := c.key()
	if err != nil {
		return KeyStatus{}, err
	}
	resp, err := c.do(ctx, key, http.MethodGet, "/key", nil, false)
	if err != nil {
		return KeyStatus{}, err
	}
	defer resp.Body.Close()
	var w struct {
		Data struct {
			Label          string   `json:"label"`
			Usage          float64  `json:"usage"`
			UsageDaily     float64  `json:"usage_daily"`
			UsageWeekly    float64  `json:"usage_weekly"`
			UsageMonthly   float64  `json:"usage_monthly"`
			Limit          *float64 `json:"limit"`
			LimitRemaining *float64 `json:"limit_remaining"`
			LimitReset     *string  `json:"limit_reset"`
			IsFreeTier     bool     `json:"is_free_tier"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&w); err != nil {
		return KeyStatus{}, fmt.Errorf("llm: decode key status: %w", err)
	}
	d := w.Data
	ks := KeyStatus{
		Label: d.Label, Usage: d.Usage, UsageDaily: d.UsageDaily, UsageWeekly: d.UsageWeekly,
		UsageMonthly: d.UsageMonthly, Limit: d.Limit, LimitRemaining: d.LimitRemaining, FreeTier: d.IsFreeTier,
	}
	if d.LimitReset != nil {
		ks.LimitReset = *d.LimitReset
	}
	return ks, nil
}
