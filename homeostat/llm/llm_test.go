// Tests against a fake OpenRouter in httptest; no network. They pin
// the two invariant-8 rules (gate before any request, every call
// metered) and that the key never ends up in an error.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/marnyg/talos-config/homeostat/model"
)

const testKey = "sk-or-v1-secret-test-key"

type fake struct {
	t       *testing.T
	mu      sync.Mutex
	bodies  []map[string]any
	handler func(w http.ResponseWriter, r *http.Request, n int) // n counts requests from 0
}

func newFake(t *testing.T, h func(w http.ResponseWriter, r *http.Request, n int)) (*fake, *httptest.Server) {
	f := &fake{t: t, handler: h}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		n := len(f.bodies)
		var body map[string]any
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			if err := json.Unmarshal(b, &body); err != nil {
				t.Errorf("request body: %v", err)
			}
		}
		f.bodies = append(f.bodies, body)
		f.mu.Unlock()
		if got := r.Header.Get("Authorization"); got != "Bearer "+testKey {
			t.Errorf("authorization = %q", got)
		}
		h(w, r, n)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fake) requests() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.bodies...)
}

type meter struct {
	mu  sync.Mutex
	got []model.Metered
}

func (m *meter) record(x model.Metered) { m.mu.Lock(); m.got = append(m.got, x); m.mu.Unlock() }

func client(srv *httptest.Server, m *meter) *Client {
	return &Client{
		BaseURL: srv.URL,
		Key:     func() (string, error) { return testKey, nil },
		HTTP:    srv.Client(),
		Meter:   m.record,
		Gate:    func() bool { return true },
	}
}

func writeJSON(w http.ResponseWriter, status int, v string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, v)
}

func TestToolRoundTrip(t *testing.T) {
	f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if r.URL.Path != "/chat/completions" || r.Method != http.MethodPost {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		switch n {
		case 0:
			writeJSON(w, 200, `{"model":"deepseek/deepseek-v4.1-flash-1214","choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[
				{"id":"c1","type":"function","function":{"name":"weight","arguments":"{\"days\":7}"}},
				{"id":"c2","type":"function","function":{"name":"nope","arguments":"{}"}},
				{"id":"c3","type":"function","function":{"name":"broken","arguments":"{}"}}]}}],
				"usage":{"prompt_tokens":100,"completion_tokens":20,"cost":0.001}}`)
		case 1:
			writeJSON(w, 200, `{"model":"deepseek/deepseek-v4.1-flash-1214","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"down 0.4 kg"}}],
				"usage":{"prompt_tokens":150,"completion_tokens":5,"cost":0.0005}}`)
		default:
			t.Errorf("unexpected request %d", n)
		}
	})
	m := &meter{}
	var gotArgs string
	tools := map[string]Tool{
		"weight": {Description: "weight trend", Parameters: json.RawMessage(`{"type":"object","properties":{"days":{"type":"integer"}}}`),
			Run: func(_ context.Context, args string) (string, error) { gotArgs = args; return "-0.4", nil }},
		"broken": {Run: func(context.Context, string) (string, error) { return "", errors.New("sensor down") }},
	}
	resp, err := client(srv, m).RunTools(context.Background(), Request{
		Role: RoleSimple, Reason: "test", Messages: []Message{{Role: "user", Content: "how is my weight?"}},
	}, tools, 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.Content != "down 0.4 kg" || resp.FinishReason != "stop" {
		t.Errorf("final = %+v", resp)
	}
	if gotArgs != `{"days":7}` {
		t.Errorf("tool args = %q", gotArgs)
	}
	if resp.Usage.In != 250 || resp.Usage.Out != 25 || !near(resp.Usage.USD, 0.0015) {
		t.Errorf("usage = %+v", resp.Usage)
	}
	if len(resp.Transcript) != 5 {
		t.Fatalf("transcript has %d messages, want 5: %+v", len(resp.Transcript), resp.Transcript)
	}
	if len(m.got) != 2 {
		t.Errorf("metered %d calls, want 2", len(m.got))
	}

	reqs := f.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests", len(reqs))
	}
	tl := reqs[0]["tools"].([]any)
	if len(tl) != 2 || tl[0].(map[string]any)["function"].(map[string]any)["name"] != "broken" {
		t.Errorf("tools sent = %v", tl)
	}
	msgs := reqs[1]["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("second call has %d messages, want 5", len(msgs))
	}
	if tc := msgs[1].(map[string]any)["tool_calls"].([]any); len(tc) != 3 {
		t.Errorf("assistant tool_calls not echoed: %v", msgs[1])
	}
	wantReplies := []struct{ id, content string }{
		{"c1", "-0.4"}, {"c2", `error: unknown tool "nope"`}, {"c3", "error: sensor down"},
	}
	for i, want := range wantReplies {
		m := msgs[2+i].(map[string]any)
		if m["role"] != "tool" || m["tool_call_id"] != want.id || m["content"] != want.content {
			t.Errorf("reply %d = %v, want %+v", i, m, want)
		}
	}
}

func TestStreamToolCallSplitOverChunks(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("accept = %q", r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			": OPENROUTER PROCESSING",
			`data: {"model":"anthropic/claude-fable-5.2","choices":[{"delta":{"role":"assistant","content":"Let me "}}]}`,
			`data: {"choices":[{"delta":{"content":"check."}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"wei","arguments":""}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"ght","arguments":"{\"da"}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ys\":7}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			`data: {"choices":[],"usage":{"prompt_tokens":42,"completion_tokens":17,"cost":0.0123}}`,
			`data: [DONE]`,
		}
		for _, c := range chunks {
			fmt.Fprintf(w, "%s\n\n", c)
			w.(http.Flusher).Flush()
		}
	})
	m := &meter{}
	var deltas []Delta
	resp, err := client(srv, m).Stream(context.Background(), Request{Role: RoleComplex, Reason: "diagnose",
		Messages: []Message{{Role: "user", Content: "?"}}}, func(d Delta) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.Content != "Let me check." {
		t.Errorf("content = %q", resp.Message.Content)
	}
	want := ToolCall{ID: "call_1", Type: "function", Function: FunctionCall{Name: "weight", Arguments: `{"days":7}`}}
	if len(resp.Message.ToolCalls) != 1 || resp.Message.ToolCalls[0] != want {
		t.Errorf("tool calls = %+v", resp.Message.ToolCalls)
	}
	if resp.FinishReason != "tool_calls" {
		t.Errorf("finish = %q", resp.FinishReason)
	}
	wantDeltas := []Delta{{Content: "Let me "}, {Content: "check."}, {Tool: "wei"}}
	if fmt.Sprint(deltas) != fmt.Sprint(wantDeltas) {
		t.Errorf("deltas = %+v, want %+v", deltas, wantDeltas)
	}
	wantM := model.Metered{Model: "anthropic/claude-fable-5.2", Role: RoleComplex, In: 42, Out: 17, USD: 0.0123, Reason: "diagnose"}
	if len(m.got) != 1 || m.got[0] != wantM {
		t.Errorf("metered = %+v, want %+v", m.got, wantM)
	}
}

func TestUsageToMetered(t *testing.T) {
	tests := []struct {
		name   string
		role   string
		roles  Roles
		body   string
		status int
		want   []model.Metered
		err    bool
	}{
		{
			name: "simple role, default model, provider's model id wins", role: RoleSimple,
			body: `{"model":"deepseek/deepseek-v4.1-flash-1214:routed","choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":3,"cost":0.00002}}`,
			want: []model.Metered{{Model: "deepseek/deepseek-v4.1-flash-1214:routed", Role: RoleSimple, In: 10, Out: 3, USD: 0.00002, Reason: "r"}},
		},
		{
			name: "complex role, overridden model, no cost reported", role: RoleComplex, roles: Roles{Complex: "x/big"},
			body: `{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":1}}`,
			want: []model.Metered{{Model: "x/big", Role: RoleComplex, In: 7, Out: 1, Reason: "r"}},
		},
		{
			name: "error in a 200 after tokens were spent is still metered", role: RoleSimple, err: true,
			body: `{"error":{"code":502,"message":"provider died"},"usage":{"prompt_tokens":9,"completion_tokens":4,"cost":0.001}}`,
			want: []model.Metered{{Model: "deepseek/deepseek-v4.1-flash-1214", Role: RoleSimple, In: 9, Out: 4, USD: 0.001, Reason: "r"}},
		},
		{
			name: "a 4xx never reached a model: not metered", role: RoleSimple, status: 400, err: true,
			body: `{"error":{"code":400,"message":"bad request"}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
				st := tt.status
				if st == 0 {
					st = 200
				}
				writeJSON(w, st, tt.body)
			})
			m := &meter{}
			c := client(srv, m)
			c.Roles = tt.roles
			_, err := c.Chat(context.Background(), Request{Role: tt.role, Reason: "r", Messages: []Message{{Role: "user", Content: "x"}}})
			if (err != nil) != tt.err {
				t.Fatalf("err = %v, want error %v", err, tt.err)
			}
			if fmt.Sprint(m.got) != fmt.Sprint(tt.want) {
				t.Errorf("metered = %+v, want %+v", m.got, tt.want)
			}
			wantModel := tt.roles.Complex
			if wantModel == "" {
				wantModel = DefaultRoles().Simple
			}
			if got := f.requests()[0]["model"]; got != wantModel {
				t.Errorf("model sent = %v, want %v", got, wantModel)
			}
		})
	}
}

func TestGate(t *testing.T) {
	f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		t.Errorf("a request went out past a closed gate")
	})
	m := &meter{}
	for name, gate := range map[string]func() bool{"closed": func() bool { return false }, "missing": nil} {
		c := client(srv, m)
		c.Gate = gate
		req := Request{Role: RoleSimple, Messages: []Message{{Role: "user", Content: "x"}}}
		if _, err := c.Chat(context.Background(), req); !errors.Is(err, ErrBudget) {
			t.Errorf("%s gate: Chat err = %v, want ErrBudget", name, err)
		}
		if _, err := c.Stream(context.Background(), req, nil); !errors.Is(err, ErrBudget) {
			t.Errorf("%s gate: Stream err = %v, want ErrBudget", name, err)
		}
		if _, err := c.RunTools(context.Background(), req, nil, 3, nil); !errors.Is(err, ErrBudget) {
			t.Errorf("%s gate: RunTools err = %v, want ErrBudget", name, err)
		}
	}
	if len(f.requests()) != 0 || len(m.got) != 0 {
		t.Errorf("requests %d, metered %d; want none", len(f.requests()), len(m.got))
	}
}

func TestRetry(t *testing.T) {
	ok := `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
	tests := []struct {
		name     string
		statuses []int // per request; 0 means drop the connection
		wantReqs int
		wantErr  int // 0: success; else the APIError status, -1 a transport error
	}{
		{"5xx then ok", []int{503, 200}, 2, 0},
		{"transport error then ok", []int{0, 200}, 2, 0},
		{"two 5xx", []int{502, 500}, 2, 500},
		{"4xx is final", []int{429, 200}, 1, 429},
		{"two transport errors", []int{0, 0}, 2, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
				switch st := tt.statuses[n]; st {
				case 0:
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Fatal(err)
					}
					conn.Close()
				case 200:
					writeJSON(w, 200, ok)
				default:
					writeJSON(w, st, fmt.Sprintf(`{"error":{"code":%d,"message":"status %d"}}`, st, st))
				}
			})
			m := &meter{}
			resp, err := client(srv, m).Chat(context.Background(), Request{Role: RoleSimple, Messages: []Message{{Role: "user", Content: "x"}}})
			if got := len(f.requests()); got != tt.wantReqs {
				t.Errorf("requests = %d, want %d", got, tt.wantReqs)
			}
			var apiErr *APIError
			switch {
			case tt.wantErr == 0:
				if err != nil || resp.Message.Content != "ok" || len(m.got) != 1 {
					t.Errorf("err = %v, resp = %+v, metered %d", err, resp, len(m.got))
				}
			case tt.wantErr == -1:
				if err == nil || errors.As(err, &apiErr) {
					t.Errorf("err = %v, want a transport error", err)
				}
			default:
				if !errors.As(err, &apiErr) || apiErr.Status != tt.wantErr {
					t.Errorf("err = %v, want status %d", err, tt.wantErr)
				}
				if !strings.Contains(err.Error(), fmt.Sprintf("status %d", tt.wantErr)) {
					t.Errorf("err %q lacks the provider's message", err)
				}
			}
			if tt.wantErr != 0 && len(m.got) != 0 {
				t.Errorf("metered %d failed calls that never reached a model", len(m.got))
			}
		})
	}
}

func TestUnauthorizedErrorHasNoKey(t *testing.T) {
	// The fake echoes the Authorization header back, the worst a
	// provider could do; the error must still not carry the key.
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		msg, _ := json.Marshal("invalid credentials: " + r.Header.Get("Authorization"))
		writeJSON(w, 401, fmt.Sprintf(`{"error":{"code":401,"message":%s}}`, msg))
	})
	m := &meter{}
	c := client(srv, m)
	req := Request{Role: RoleSimple, Messages: []Message{{Role: "user", Content: "body-marker"}}}
	_, err := c.Chat(context.Background(), req)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 401 {
		t.Fatalf("err = %v, want a 401", err)
	}
	if !strings.Contains(err.Error(), "invalid credentials") {
		t.Errorf("err %q lacks the provider's message", err)
	}
	for _, leak := range []string{testKey, "body-marker"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("err %q contains %q", err, leak)
		}
	}
	if _, err := c.KeyStatus(context.Background()); err == nil || strings.Contains(err.Error(), testKey) {
		t.Errorf("KeyStatus err = %v", err)
	}
}

func TestStreamMidStreamError(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"par\"}}]}\n\n")
		io.WriteString(w, "data: {\"error\":{\"code\":502,\"message\":\"Provider disconnected mid-stream\"}}\n\n")
	})
	m := &meter{}
	resp, err := client(srv, m).Stream(context.Background(), Request{Role: RoleSimple, Messages: []Message{{Role: "user", Content: "x"}}}, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 502 {
		t.Fatalf("err = %v", err)
	}
	if resp.Message.Content != "par" {
		t.Errorf("partial content = %q", resp.Message.Content)
	}
	if len(m.got) != 1 {
		t.Errorf("metered %d, want 1: the call reached a model", len(m.got))
	}
}

func TestMaxSteps(t *testing.T) {
	f, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		writeJSON(w, 200, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"c","type":"function","function":{"name":"again","arguments":"{}"}}]}}]}`)
	})
	m := &meter{}
	tools := map[string]Tool{"again": {Run: func(context.Context, string) (string, error) { return "more", nil }}}
	_, err := client(srv, m).RunTools(context.Background(), Request{Role: RoleSimple, Messages: []Message{{Role: "user", Content: "x"}}}, tools, 3, nil)
	if !errors.Is(err, ErrMaxSteps) {
		t.Errorf("err = %v, want ErrMaxSteps", err)
	}
	if len(f.requests()) != 3 || len(m.got) != 3 {
		t.Errorf("requests %d, metered %d; want 3 and 3", len(f.requests()), len(m.got))
	}
}

func TestKeyStatus(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if r.Method != http.MethodGet || r.URL.Path != "/key" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		writeJSON(w, 200, `{"data":{"label":"sk-or-v1-abc...xyz","usage":12.5,"usage_daily":0.5,"usage_weekly":3,"usage_monthly":10,
			"limit":20,"limit_remaining":7.5,"limit_reset":"monthly","is_free_tier":false}}`)
	})
	m := &meter{}
	c := client(srv, m)
	c.Gate = func() bool { return false } // a breached budget must still be readable
	ks, err := c.KeyStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ks.Usage != 12.5 || ks.UsageMonthly != 10 || ks.Limit == nil || *ks.Limit != 20 ||
		ks.LimitRemaining == nil || *ks.LimitRemaining != 7.5 || ks.LimitReset != "monthly" {
		t.Errorf("key status = %+v", ks)
	}
	if len(m.got) != 0 {
		t.Errorf("KeyStatus was metered")
	}
}

func TestUnknownRole(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { t.Error("request sent") })
	_, err := client(srv, &meter{}).Chat(context.Background(), Request{Role: "medium"})
	if err == nil || !strings.Contains(err.Error(), `"medium"`) {
		t.Errorf("err = %v", err)
	}
}

func near(a, b float64) bool { d := a - b; return d < 1e-12 && d > -1e-12 }

func TestOneModel(t *testing.T) {
	for _, tc := range []struct {
		name  string
		roles Roles
		want  bool
	}{
		{"defaults are one model", Roles{}, true},
		{"same id named twice", Roles{Simple: "a/x", Complex: "a/x"}, true},
		{"two ids", Roles{Simple: "a/x", Complex: "b/y"}, false},
		{"one id against the default", Roles{Complex: "b/y"}, false},
	} {
		c := &Client{Roles: tc.roles}
		if got := c.OneModel(); got != tc.want {
			t.Errorf("%s: OneModel() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
