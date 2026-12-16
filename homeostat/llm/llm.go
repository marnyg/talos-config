// Package llm is the one way homeostat talks to a hosted model: a small
// client for OpenRouter's OpenAI-compatible chat API, with tool calling
// and streaming. It knows nothing about loops; callers build prompts.
//
// Two rules live here so no caller can forget them (invariant 8): a
// call is refused before any request while the token budget is in
// breach (Gate), and every call that reached the provider is metered
// (Meter). The core never imports this package (invariant 12).
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/marnyg/talos-config/homeostat/model"
)

const DefaultBaseURL = "https://openrouter.ai/api/v1"

// The two roles a caller chooses between; the model behind each is
// configuration, so a cheaper or better model is a deploy, not a code
// change.
const (
	RoleSimple  = "simple"
	RoleComplex = "complex"
)

// Roles maps a role to an OpenRouter model id. An empty field falls back
// to DefaultRoles. Both roles may name the same id: then there is one
// model, and a caller has nothing to hand a turn to (see OneModel).
type Roles struct {
	Simple  string
	Complex string
}

func DefaultRoles() Roles {
	return Roles{
		Simple:  "deepseek/deepseek-v4.1-flash-1214",
		Complex: "deepseek/deepseek-v4.1-flash-1214", // one model since 2026-12-16 (owner)
	}
}

// ErrBudget is returned, before any request, while the token budget is
// in breach (invariant 8).
var ErrBudget = errors.New("llm: token budget in breach")

// Client is safe for concurrent use if its funcs are.
type Client struct {
	BaseURL string                 // "" means DefaultBaseURL
	Key     func() (string, error) // resolved per call, so a rotated Secret is picked up
	HTTP    *http.Client           // nil means http.DefaultClient
	Roles   Roles
	// Meter records one model call. Required: a call that cannot be
	// metered is not made.
	Meter func(model.Metered)
	// Gate reports whether the token budget allows a call. Required:
	// with no gate there is no evidence the budget allows it.
	Gate func() bool
}

// Message is one chat message in the OpenAI shape: an assistant turn
// may carry ToolCalls, and each is answered by a "tool" message with
// the call's ToolCallID.
type Message struct {
	Role       string     `json:"role"` // system | user | assistant | tool
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"` // "function"
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON text, as the model wrote it
}

// ToolSpec is what the model is told about a tool. Parameters is a JSON
// schema; nil means "no arguments".
type ToolSpec struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

func (t ToolSpec) MarshalJSON() ([]byte, error) {
	params := t.Parameters
	if len(params) == 0 {
		params = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return json.Marshal(struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description,omitempty"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	}{Type: "function", Function: struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters"`
	}{t.Name, t.Description, params}})
}

type Request struct {
	Role        string // RoleSimple | RoleComplex
	Reason      string // why the call is made; goes into the meter
	Messages    []Message
	Tools       []ToolSpec
	MaxTokens   int      // 0 means the provider's default
	Temperature *float64 // nil means the provider's default
}

// Usage is what one call (or, from RunTools, all its calls) cost.
type Usage struct {
	In  int
	Out int
	USD float64
}

type Response struct {
	Message      Message // the final assistant message
	FinishReason string
	Model        string // the model id the provider answered with
	Usage        Usage
	// Transcript is set by RunTools: every message after the request's,
	// in order (assistant turns, tool replies, the final answer), so a
	// caller can continue the conversation.
	Transcript []Message
}

// Delta is one piece of a streamed answer: text as it arrives, or the
// name of a tool the model started calling.
type Delta struct {
	Content string
	Tool    string
}

// APIError is a non-2xx answer or an error the provider reported in a
// body. It carries the provider's message, never the key or the request.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("llm: openrouter %d", e.Status)
	}
	return fmt.Sprintf("llm: openrouter %d: %s", e.Status, e.Message)
}

// Chat makes one call and returns the whole answer.
func (c *Client) Chat(ctx context.Context, req Request) (Response, error) {
	return c.call(ctx, req, nil)
}

// Stream makes one call and hands each piece of the answer to onDelta
// as it arrives; the returned Response is the assembled whole.
func (c *Client) Stream(ctx context.Context, req Request, onDelta func(Delta)) (Response, error) {
	if onDelta == nil {
		onDelta = func(Delta) {}
	}
	return c.call(ctx, req, onDelta)
}

// wire types: the OpenAI chat completion shape, plus OpenRouter's cost.
type (
	wireRequest struct {
		Model       string     `json:"model"`
		Messages    []Message  `json:"messages"`
		Tools       []ToolSpec `json:"tools,omitempty"`
		MaxTokens   int        `json:"max_tokens,omitempty"`
		Temperature *float64   `json:"temperature,omitempty"`
		Stream      bool       `json:"stream,omitempty"`
	}
	wireUsage struct {
		PromptTokens     int     `json:"prompt_tokens"`
		CompletionTokens int     `json:"completion_tokens"`
		Cost             float64 `json:"cost"` // USD (1 credit = 1 USD)
	}
	wireError struct {
		Code    any    `json:"code"` // a number or a string, depending on origin
		Message string `json:"message"`
	}
	wireResponse struct {
		Model   string `json:"model"`
		Choices []struct {
			Message      Message `json:"message"`
			FinishReason string  `json:"finish_reason"`
		} `json:"choices"`
		Usage *wireUsage `json:"usage"`
		Error *wireError `json:"error"`
	}
)

func (c *Client) call(ctx context.Context, req Request, onDelta func(Delta)) (Response, error) {
	if c.Gate == nil || !c.Gate() {
		return Response{}, ErrBudget
	}
	if c.Meter == nil {
		return Response{}, errors.New("llm: no meter; refusing an unmetered call")
	}
	modelID, err := c.modelFor(req.Role)
	if err != nil {
		return Response{}, err
	}
	body, err := json.Marshal(wireRequest{
		Model:       modelID,
		Messages:    req.Messages,
		Tools:       req.Tools,
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
		Stream:      onDelta != nil,
	})
	if err != nil {
		return Response{}, fmt.Errorf("llm: encode request: %w", err)
	}
	key, err := c.key()
	if err != nil {
		return Response{}, err
	}
	resp, err := c.do(ctx, key, http.MethodPost, "/chat/completions", body, onDelta != nil)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()

	// From here the provider accepted the call and may have spent
	// tokens, so it is metered exactly once whatever happens next.
	var out Response
	if onDelta != nil {
		out, err = readStream(resp.Body, onDelta)
	} else {
		out, err = readResponse(resp.Body)
	}
	if out.Model == "" {
		out.Model = modelID
	}
	c.Meter(model.Metered{
		Model:  out.Model,
		Role:   req.Role,
		In:     out.Usage.In,
		Out:    out.Usage.Out,
		USD:    out.Usage.USD,
		Reason: req.Reason,
	})
	if err != nil {
		return out, redact(err, key)
	}
	return out, nil
}

// OneModel reports whether both roles resolve to the same model id, so
// that handing a turn from one to the other would only pay for it twice.
func (c *Client) OneModel() bool {
	s, _ := c.modelFor(RoleSimple)
	x, _ := c.modelFor(RoleComplex)
	return s == x
}

func (c *Client) modelFor(role string) (string, error) {
	r, d := c.Roles, DefaultRoles()
	switch role {
	case RoleSimple:
		if r.Simple != "" {
			return r.Simple, nil
		}
		return d.Simple, nil
	case RoleComplex:
		if r.Complex != "" {
			return r.Complex, nil
		}
		return d.Complex, nil
	}
	return "", fmt.Errorf("llm: unknown role %q", role)
}

func (c *Client) key() (string, error) {
	if c.Key == nil {
		return "", errors.New("llm: no key source")
	}
	k, err := c.Key()
	if err != nil {
		return "", fmt.Errorf("llm: key: %w", err)
	}
	if k == "" {
		return "", errors.New("llm: key: empty")
	}
	return k, nil
}

// do sends one request and returns a 2xx response with its body open.
// It retries once on a transport error or a 5xx, never on a 4xx: a 4xx
// will not get better, and a second 5xx is the provider's answer.
func (c *Client) do(ctx context.Context, key, method, path string, body []byte, stream bool) (*http.Response, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := c.once(ctx, key, method, path, body, stream)
		if err == nil {
			return resp, nil
		}
		lastErr = redact(err, key)
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status < 500 {
			return nil, lastErr
		}
		if ctx.Err() != nil {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

func (c *Client) once(ctx context.Context, key, method, path string, body []byte, stream bool) (*http.Response, error) {
	base := c.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	hreq, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, rd)
	if err != nil {
		return nil, fmt.Errorf("llm: build request: %w", err)
	}
	hreq.Header.Set("Authorization", "Bearer "+key)
	if body != nil {
		hreq.Header.Set("Content-Type", "application/json")
	}
	if stream {
		hreq.Header.Set("Accept", "text/event-stream")
	} else {
		hreq.Header.Set("Accept", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(hreq)
	if err != nil {
		return nil, fmt.Errorf("llm: %s %s: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, apiError(resp)
	}
	return resp, nil
}

// apiError reads the provider's error.message from a failed answer. A
// body that is not the documented error shape is not quoted: it could
// be anything, including an echo of what was sent.
func apiError(resp *http.Response) error {
	e := &APIError{Status: resp.StatusCode}
	var w struct {
		Error *wireError `json:"error"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if json.Unmarshal(b, &w) == nil && w.Error != nil {
		e.Message = clip(w.Error.Message)
	}
	if e.Message == "" {
		e.Message = http.StatusText(resp.StatusCode)
	}
	return e
}

func readResponse(r io.Reader) (Response, error) {
	var w wireResponse
	if err := json.NewDecoder(io.LimitReader(r, 16<<20)).Decode(&w); err != nil {
		return Response{}, fmt.Errorf("llm: decode response: %w", err)
	}
	out := Response{Model: w.Model}
	if w.Usage != nil {
		out.Usage = Usage{In: w.Usage.PromptTokens, Out: w.Usage.CompletionTokens, USD: w.Usage.Cost}
	}
	if w.Error != nil {
		return out, bodyError(w.Error)
	}
	if len(w.Choices) == 0 {
		return out, errors.New("llm: response has no choices")
	}
	out.Message = w.Choices[0].Message
	out.FinishReason = w.Choices[0].FinishReason
	if out.Message.Role == "" {
		out.Message.Role = "assistant"
	}
	return out, nil
}

// bodyError is an error the provider reported inside a 200 (a failure
// after the headers went out, e.g. a provider disconnecting mid-stream).
func bodyError(w *wireError) error {
	status := 0
	if f, ok := w.Code.(float64); ok {
		status = int(f)
	}
	return &APIError{Status: status, Message: clip(w.Message)}
}

func clip(s string) string {
	const max = 300
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}

// redact keeps the key out of an error, whatever wrapped what: a
// provider message or a transport error could in principle echo it.
func redact(err error, key string) error {
	if err == nil || key == "" || !strings.Contains(err.Error(), key) {
		return err
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return &APIError{Status: apiErr.Status, Message: strings.ReplaceAll(apiErr.Message, key, "[redacted]")}
	}
	return errors.New(strings.ReplaceAll(err.Error(), key, "[redacted]"))
}
