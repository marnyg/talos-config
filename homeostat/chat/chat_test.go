// Tests of the chat against a scripted fake model behind httptest, a
// real in-memory ledger and a real engine. Invariants exercised: 2
// (send needs a Human; the package never writes purpose), 4 (a draft
// binds only to what exists), 6 (tools return values, never secrets or
// payloads), 7 (propose is the only write, dry-run first), 8 (the token
// budget stops calls, said plainly).
package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/ledger"
	"github.com/marnyg/talos-config/homeostat/llm"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
)

var t0 = time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

const (
	simpleID  = "fake/simple"
	complexID = "fake/complex"
	canary    = "CANARY-s3cr3t-value-7f1e"
)

// ---- the fake model ---------------------------------------------------

type call struct{ name, args string }

// step is one scripted answer: text, tool calls, or both.
type step struct {
	text  string
	calls []call
}

type seenReq struct {
	Model    string        `json:"model"`
	Messages []llm.Message `json:"messages"`
	Tools    []struct {
		Function struct {
			Name       string          `json:"name"`
			Parameters json.RawMessage `json:"parameters"`
		} `json:"function"`
	} `json:"tools"`
}

func (r seenReq) toolNames() []string {
	var out []string
	for _, t := range r.Tools {
		out = append(out, t.Function.Name)
	}
	return out
}

// toolReplies are the contents of every tool message, in order.
func (r seenReq) toolReplies() []string {
	var out []string
	for _, m := range r.Messages {
		if m.Role == "tool" {
			out = append(out, m.Content)
		}
	}
	return out
}

type fakeModel struct {
	t       *testing.T
	mu      sync.Mutex
	script  []step
	reqs    []seenReq
	metered []model.Metered
}

func (f *fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/chat/completions" {
		http.NotFound(w, r)
		return
	}
	var req seenReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.t.Errorf("fake model: decode: %v", err)
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	var rep step
	if len(f.script) == 0 {
		f.t.Errorf("fake model: request %d past the end of the script", len(f.reqs))
		rep = step{text: "(no script)"}
	} else {
		rep, f.script = f.script[0], f.script[1:]
	}
	f.mu.Unlock()

	w.Header().Set("Content-Type", "text/event-stream")
	chunk := func(v any) {
		b, _ := json.Marshal(v)
		io.WriteString(w, "data: "+string(b)+"\n\n")
	}
	type fn struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	}
	type tc struct {
		Index    int    `json:"index"`
		ID       string `json:"id,omitempty"`
		Type     string `json:"type,omitempty"`
		Function fn     `json:"function"`
	}
	type delta struct {
		Content   string `json:"content,omitempty"`
		ToolCalls []tc   `json:"tool_calls,omitempty"`
	}
	type choice struct {
		Delta        delta   `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	}
	if rep.text != "" {
		// Two pieces, so streaming is exercised.
		h := len(rep.text) / 2
		chunk(map[string]any{"model": req.Model, "choices": []choice{{Delta: delta{Content: rep.text[:h]}}}})
		chunk(map[string]any{"model": req.Model, "choices": []choice{{Delta: delta{Content: rep.text[h:]}}}})
	}
	for i, c := range rep.calls {
		chunk(map[string]any{"model": req.Model, "choices": []choice{{Delta: delta{ToolCalls: []tc{{
			Index: i, ID: "call-" + c.name + "-" + string(rune('a'+i)), Type: "function", Function: fn{Name: c.name, Arguments: c.args},
		}}}}}})
	}
	stop := "stop"
	if len(rep.calls) > 0 {
		stop = "tool_calls"
	}
	chunk(map[string]any{"model": req.Model, "choices": []choice{{FinishReason: &stop}},
		"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 10, "cost": 0.0001}})
	io.WriteString(w, "data: [DONE]\n\n")
}

func (f *fakeModel) requests() []seenReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

// ---- the rig ----------------------------------------------------------

type fakeVerifier struct {
	t   *testing.T
	err error
}

func (v fakeVerifier) Verify(*http.Request) (authz.Human, error) {
	if v.err != nil {
		return authz.Human{}, v.err
	}
	return authz.ForTest(v.t, "owner-phone"), nil
}

type rig struct {
	t     *testing.T
	led   *ledger.Ledger
	model *fakeModel
	chat  *Chat
	mux   *http.ServeMux
	gate  bool
	ver   *fakeVerifier
}

func newRig(t *testing.T, script ...step) *rig {
	t.Helper()
	led, err := ledger.OpenMemory(ledger.WithNow(func() time.Time { return t0 }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { led.Close() })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "finance-read"), []byte(canary), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := sensor.DirSecrets(dir)
	fm := &fakeModel{t: t, script: script}
	srv := httptest.NewServer(fm)
	t.Cleanup(srv.Close)
	r := &rig{t: t, led: led, model: fm, gate: true, ver: &fakeVerifier{t: t}}
	client := &llm.Client{
		BaseURL: srv.URL,
		Key:     func() (string, error) { return "test-key", nil },
		HTTP:    srv.Client(),
		Roles:   llm.Roles{Simple: simpleID, Complex: complexID},
		Meter: func(m model.Metered) {
			fm.mu.Lock()
			fm.metered = append(fm.metered, m)
			fm.mu.Unlock()
		},
		Gate: func() bool { return r.gate },
	}
	r.chat = New(Options{
		Engine:   engine.New(engine.Options{Store: led, Secrets: secrets}),
		Store:    led,
		LLM:      client,
		Verifier: r.ver,
		Kinds: Kinds{
			Sensors: []Kind{{Name: "http-json", Doc: "GET a URL, pick a number out of the JSON",
				Params: map[string]string{"url": "what to GET", "secret": "a mounted secret NAME, sent as a bearer token", "path": "which value"}}},
			Effectors: []Kind{{Name: "notify", Doc: "tell the owner through ntfy", Params: map[string]string{"text": "the message"}}},
		},
		Secrets: secrets,
		Now:     func() time.Time { return t0 },
	})
	r.mux = http.NewServeMux()
	r.chat.Mount(r.mux)
	return r
}

func owner(t *testing.T) authz.Human { return authz.ForTest(t, "owner-phone") }

// laundry: self-report, linear drift, last done 7 days ago — out.
func laundry() model.Loop {
	return model.Loop{
		ID: "laundry", Domain: model.Household, Title: "Laundry", Why: "clean clothes", Unit: "days",
		Sensor: model.SensorBinding{Kind: sensor.SelfReport},
		Drift:  model.Drift{Kind: model.Linear, Rate: 1},
		Band:   &model.Band{Comfort: 5, Viable: 9},
		Grants: []model.Grant{{Effector: "notify", Tier: model.Remind}},
	}
}

// cash: http-json with a secret, observed.
func cash() model.Loop {
	return model.Loop{
		ID: "cash-buffer", Domain: model.Household, Title: "Cash buffer", Why: "a cushion", Unit: "NOK",
		Sensor: model.SensorBinding{Kind: "http-json", Params: map[string]string{
			"url": "http://finance-read.finance.svc:8081/v1/balances", "secret": "finance-read", "path": "[account=x].balance"}},
		Band: &model.Band{Comfort: 20000, Viable: 5000},
	}
}

func (r *rig) decree(loops ...model.Loop) {
	r.t.Helper()
	var evs []model.Event
	for _, l := range loops {
		evs = append(evs, model.Event{Type: model.EvLoopSet, Loop: l.ID, Payload: model.MustPayload(l)})
	}
	if _, err := r.led.Decree(context.Background(), owner(r.t), evs...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) observe(loop model.LoopID, at time.Time, v float64, reset bool) {
	r.t.Helper()
	src := sensor.SelfReport
	if loop == "cash-buffer" {
		src = "http-json"
	}
	if err := r.led.Observe(context.Background(), model.Observation{Loop: loop, At: at, Value: v, Source: src, By: "owner-phone", Reset: reset}); err != nil {
		r.t.Fatal(err)
	}
}

type sseEvent struct {
	name string
	data map[string]string
}

func (r *rig) post(path string, form url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "http://homeostat.gw.mesh.internal"+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

// send posts a message the way the panel does and parses the stream.
func (r *rig) send(text string) []sseEvent {
	r.t.Helper()
	rec := r.post("/chat/send", url.Values{"text": {text}}, map[string]string{
		"Origin": "http://homeostat.gw.mesh.internal", "Sec-Fetch-Site": "same-origin"})
	if rec.Code != http.StatusOK {
		r.t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		r.t.Fatalf("send: content type %q", ct)
	}
	var out []sseEvent
	sc := bufio.NewScanner(rec.Body)
	var ev sseEvent
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.HasPrefix(l, "event: "):
			ev.name = strings.TrimPrefix(l, "event: ")
		case strings.HasPrefix(l, "data: "):
			if err := json.Unmarshal([]byte(strings.TrimPrefix(l, "data: ")), &ev.data); err != nil {
				r.t.Fatalf("send: data %q: %v", l, err)
			}
		case l == "":
			out = append(out, ev)
			ev = sseEvent{}
		}
	}
	if len(out) == 0 || out[len(out)-1].name != evDone {
		r.t.Fatalf("send: stream does not end in done: %+v", out)
	}
	return out
}

func lines(evs []sseEvent, name, key string) []string {
	var out []string
	for _, e := range evs {
		if e.name == name {
			out = append(out, e.data[key])
		}
	}
	return out
}

func text(evs []sseEvent) string { return strings.Join(lines(evs, evDelta, "text"), "") }

// ---- tests ------------------------------------------------------------

func TestStatusQuestionAnsweredFromTools(t *testing.T) {
	r := newRig(t,
		step{calls: []call{{"list_loops", `{}`}}},
		step{calls: []call{{"get_loop", `{"id":"laundry"}`}}},
		step{text: "Laundry is out: 7 days since it was done; you will be reminded."},
	)
	r.decree(laundry())
	r.observe("laundry", t0.Add(-7*24*time.Hour), 0, true)

	evs := r.send("how is the laundry?")
	if got := lines(evs, evTool, "line"); !slices.Equal(got, []string{"read the loops", "read loop laundry"}) {
		t.Errorf("tool lines: %q", got)
	}
	if got := text(evs); !strings.Contains(got, "Laundry is out") {
		t.Errorf("answer: %q", got)
	}
	reqs := r.model.requests()
	if len(reqs) != 3 {
		t.Fatalf("model calls: %d, want 3", len(reqs))
	}
	for i, q := range reqs {
		if q.Model != simpleID {
			t.Errorf("call %d: model %q, want the simple one", i, q.Model)
		}
	}
	// The loop list the model read carries the estimate, x and state.
	var rows []loopRow
	if err := json.Unmarshal([]byte(reqs[1].toolReplies()[0]), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Value == nil || *rows[0].Value != 7 || rows[0].X == nil || *rows[0].X != 0.5 || rows[0].State != model.Out {
		t.Errorf("list_loops: %+v", rows)
	}
	if !strings.Contains(reqs[2].toolReplies()[1], `"observations":[{"at":"2026-12-08T09:00:00Z","value":0,"source":"self-report","reset":true}]`) {
		t.Errorf("get_loop: %s", reqs[2].toolReplies()[1])
	}
	if sys := reqs[0].Messages[0]; sys.Role != "system" || !strings.Contains(sys.Content, "You propose; the owner decides") {
		t.Errorf("system prompt: %+v", sys)
	}
	if n := len(r.model.metered); n != 3 {
		t.Errorf("metered: %d calls, want 3", n)
	}

	// The panel shows the transcript to its person, and to no one else.
	get := func() string {
		rec := httptest.NewRecorder()
		r.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/chat/panel", nil))
		return rec.Body.String()
	}
	if p := get(); !strings.Contains(p, "how is the laundry?") || !strings.Contains(p, "read loop laundry") ||
		!strings.Contains(p, "Laundry is out") || !strings.Contains(p, "restart forgets them") {
		t.Errorf("panel lacks the transcript:\n%s", p)
	}
	// The next turn resends the owner's words and the answer, not the tools.
	r.model.script = []step{{text: "ok"}}
	r.send("thanks")
	reqs = r.model.requests()
	last := reqs[len(reqs)-1].Messages
	if len(last) != 4 || last[1].Content != "how is the laundry?" || last[2].Role != "assistant" || last[3].Content != "thanks" {
		t.Errorf("history resent: %+v", last)
	}

	r.ver.err = authz.ErrNotHuman
	if p := get(); strings.Contains(p, "laundry") || strings.Contains(p, "<form") {
		t.Errorf("panel shows a transcript without a Human:\n%s", p)
	}
	r.ver.err = nil
	if rec := r.post("/chat/reset", nil, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("reset: %d", rec.Code)
	}
	if p := get(); strings.Contains(p, "laundry") {
		t.Errorf("panel after reset:\n%s", p)
	}
}

func TestDraftRefusedByDryRunThenCorrectedThenProposed(t *testing.T) {
	floors := func(cost string) string {
		return `{"kind":"loop-set","title":"Keep the floors clean?","why":"you said a clean home matters",` +
			`"effect":[{"type":"loop.set","payload":{"id":"floors","domain":"household","title":"Floors","why":"clean home","unit":"days",` +
			`"sensor":{"kind":"self-report"},"drift":{"kind":"linear","rate":1},"band":{"comfort":4,"viable":8},` +
			`"grants":[{"effector":"notify","tier":"remind"` + cost + `}]}}]}`
	}
	r := newRig(t,
		step{calls: []call{{handToComplex, `{"reason":"draft a loop"}`}}},
		step{calls: []call{{"list_capabilities", `{}`}}},
		step{text: "I will propose a floors loop that reminds you after 4 days.", calls: []call{{"propose", floors(`,"cost":{"attention":1}`)}}},
		step{calls: []call{{"propose", floors("")}}},
		step{text: "Proposed: approve the card to start it in shadow."},
	)
	evs := r.send("I want the floors kept clean")

	reqs := r.model.requests()
	if len(reqs) != 5 {
		t.Fatalf("model calls: %d, want 5", len(reqs))
	}
	refusal := reqs[3].toolReplies()[1]
	if !strings.Contains(refusal, "approving this would be refused") || !strings.Contains(refusal, `costs "attention", which is not a budget loop`) {
		t.Errorf("first propose: %s", refusal)
	}
	var ok struct {
		Proposed string `json:"proposed"`
	}
	if err := json.Unmarshal([]byte(reqs[4].toolReplies()[2]), &ok); err != nil || ok.Proposed == "" {
		t.Fatalf("second propose: %s (%v)", reqs[4].toolReplies()[2], err)
	}
	st, _ := r.led.State(context.Background())
	if len(st.Proposals) != 1 {
		t.Fatalf("proposals: %d, want 1 (the refused draft must not be raised)", len(st.Proposals))
	}
	p := st.Proposals[ok.Proposed]
	if p.Status != "open" || p.By != model.Model(complexID) || p.Kind != "loop-set" || p.Loop != "floors" || len(p.Effect) != 1 {
		t.Errorf("proposal: %+v", p)
	}
	if got := lines(evs, evProposal, "card"); !slices.Equal(got, []string{"/decisions/" + ok.Proposed + "/card"}) {
		t.Errorf("card events: %q", got)
	}
	wantLines := []string{"handed to the stronger model: draft a loop", "read what loops can bind to",
		"propose refused: approving this would be refused: loop floors: grants[0] costs \"attention\", which is not a budget loop",
		"proposed: Keep the floors clean?"}
	if got := lines(evs, evTool, "line"); !slices.Equal(got, wantLines) {
		t.Errorf("tool lines:\n got %q\nwant %q", got, wantLines)
	}
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/chat/panel", nil))
	if p := rec.Body.String(); !strings.Contains(p, `data-card="/decisions/`+ok.Proposed+`/card"`) || !strings.Contains(p, "loadCard") {
		t.Errorf("panel lacks the card or the script:\n%s", p)
	}
	// The card can be approved as it stood: the dry run was the truth.
	if _, err := r.led.Decide(context.Background(), owner(t), ok.Proposed, "approve", ""); err != nil {
		t.Fatalf("approving the proposed card: %v", err)
	}
	st, _ = r.led.State(context.Background())
	if l, ok := st.Loops["floors"]; !ok || !l.Shadow {
		t.Errorf("approved loop: %+v (want it, in shadow)", l)
	}
}

func TestDraftBindsOnlyToWhatExistsAndIsApprovable(t *testing.T) {
	r := newRig(t)
	r.decree(laundry())
	loopSet := func(mut func(*model.Loop)) []effectArg {
		l := laundry()
		l.ID = "new-loop"
		mut(&l)
		return []effectArg{{Type: model.EvLoopSet, Payload: model.MustPayload(l)}}
	}
	cases := []struct {
		name string
		a    proposeArgs
		want string
	}{
		{"unknown sensor kind", proposeArgs{Kind: "loop-set", Title: "q", Why: "w",
			Effect: loopSet(func(l *model.Loop) { l.Sensor.Kind = "home-assistant" })}, `sensor kind "home-assistant" is not built in`},
		{"unknown effector", proposeArgs{Kind: "loop-set", Title: "q", Why: "w",
			Effect: loopSet(func(l *model.Loop) { l.Grants[0].Effector = "ha-service" })}, `effector kind "ha-service" is not built in`},
		{"unmounted secret", proposeArgs{Kind: "loop-set", Title: "q", Why: "w",
			Effect: loopSet(func(l *model.Loop) {
				l.Sensor = model.SensorBinding{Kind: "http-json", Params: map[string]string{"url": "http://x", "secret": "bank-password"}}
			})}, `secret "bank-password" is not mounted`},
		{"misspelt field", proposeArgs{Kind: "loop-set", Title: "q", Why: "w",
			Effect: []effectArg{{Type: model.EvLoopSet, Payload: json.RawMessage(`{"id":"x","domain":"self","title":"x","sensor":{"kind":"self-report"},"bnad":{}}`)}}}, `unknown field "bnad"`},
		{"invalid loop", proposeArgs{Kind: "loop-set", Title: "q", Why: "w",
			Effect: loopSet(func(l *model.Loop) { l.Band = &model.Band{Comfort: 3, Viable: 3} })}, "comfort and viable are equal"},
		{"decides", proposeArgs{Kind: "loop-set", Title: "q", Why: "w",
			Effect: []effectArg{{Type: model.EvDecided, Payload: json.RawMessage(`{"proposal":"x","choice":"approve"}`)}}}, "cannot decide another proposal"},
		{"not purpose", proposeArgs{Kind: "loop-set", Title: "q", Why: "w",
			Effect: []effectArg{{Type: model.EvActed, Loop: "laundry"}}}, `"acted" is not a purpose event`},
		{"no effect", proposeArgs{Kind: "shadow-off", Title: "q", Why: "w"}, "needs the events approval appends"},
		{"no question", proposeArgs{Kind: "diagnose", Why: "w"}, "title"},
		{"unknown kind", proposeArgs{Kind: "launch-rocket", Title: "q", Why: "w"}, `kind "launch-rocket"`},
		{"act once in band", proposeArgs{Kind: "act-once", Title: "q", Why: "w",
			Effect: []effectArg{{Type: model.EvActOnce, Loop: "laundry", Payload: json.RawMessage(`{"grant":0}`)}}}, "back in its band"},
		{"no such loop", proposeArgs{Kind: "shadow-off", Title: "q", Why: "w",
			Effect: []effectArg{{Type: model.EvLoopShadow, Loop: "nope", Payload: json.RawMessage(`{"on":false}`)}}}, `no loop "nope"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.chat.draft(context.Background(), tc.a, t0, model.Model(complexID))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to say %q", err, tc.want)
			}
		})
	}
	// And the good ones pass: a mounted secret, shadow-off, a purchase.
	good := []proposeArgs{
		{Kind: "loop-set", Title: "q", Why: "w", Effect: loopSet(func(l *model.Loop) {
			l.Sensor = model.SensorBinding{Kind: "http-json", Params: map[string]string{"url": "http://x", "secret": "finance-read"}}
		})},
		{Kind: "shadow-off", Title: "q", Why: "w", Effect: []effectArg{{Type: model.EvLoopShadow, Loop: "laundry", Payload: json.RawMessage(`{"on":false}`)}}},
		{Kind: "purchase", Title: "Buy a fridge camera?", Why: "no sensor can see the fridge"},
	}
	for i, a := range good {
		if _, err := r.chat.draft(context.Background(), a, t0, model.Model(complexID)); err != nil {
			t.Errorf("good[%d]: %v", i, err)
		}
	}
}

func TestHandOffRestartsTheTurnOnceWithTheComplexModel(t *testing.T) {
	r := newRig(t,
		step{text: "Let me look at that properly.", calls: []call{{"list_loops", `{}`}, {handToComplex, `{"reason":"diagnose"}`}}},
		step{calls: []call{{handToComplex, `{"reason":"again"}`}}},
		step{text: "The sensor has been failing since Tuesday."},
	)
	evs := r.send("why does bank-login keep nagging me?")
	reqs := r.model.requests()
	if len(reqs) != 3 {
		t.Fatalf("model calls: %d, want 3", len(reqs))
	}
	if reqs[0].Model != simpleID || reqs[1].Model != complexID || reqs[2].Model != complexID {
		t.Errorf("models: %s, %s, %s", reqs[0].Model, reqs[1].Model, reqs[2].Model)
	}
	if !slices.Contains(reqs[0].toolNames(), handToComplex) || slices.Contains(reqs[1].toolNames(), handToComplex) {
		t.Errorf("hand-off tool: simple has %v, complex has %v", reqs[0].toolNames(), reqs[1].toolNames())
	}
	// The complex model starts from the owner's words, not the simple
	// model's half-turn.
	if m := reqs[1].Messages; len(m) != 2 || m[0].Role != "system" || m[1].Content != "why does bank-login keep nagging me?" ||
		!strings.Contains(m[0].Content, "this turn was handed to you") {
		t.Errorf("complex model's messages: %+v", m)
	}
	// A second hand-off is not a tool the complex model has.
	if got := reqs[2].toolReplies(); len(got) != 1 || !strings.Contains(got[0], `unknown tool "hand_to_complex"`) {
		t.Errorf("second hand-off: %q", got)
	}
	if n := len(lines(evs, evHandoff, "reason")); n != 1 {
		t.Errorf("handoff events: %d, want 1", n)
	}
	r.chat.mu.Lock()
	cv := r.chat.convs["owner-phone"]
	r.chat.mu.Unlock()
	if len(cv.history) != 2 || cv.history[1].Content != "The sensor has been failing since Tuesday." {
		t.Errorf("remembered answer: %+v (want only the complex model's)", cv.history)
	}
}

func TestModelProposalsAreCapped(t *testing.T) {
	r := newRig(t,
		step{calls: []call{{"propose", `{"kind":"diagnose","title":"Look at the disk?","why":"it is filling"}`}}},
		step{text: "You have five questions waiting; please decide some first."},
	)
	ctx := context.Background()
	raise := func(by model.Actor, i int) {
		p := model.Proposal{ID: model.DerivedID("cap", by.Name, string(rune('a'+i))), Kind: "diagnose", Title: "q", Why: "w"}
		if _, err := r.led.Append(ctx, model.Event{Type: model.EvProposed, Actor: by, Payload: model.MustPayload(p)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < maxOpenByModel; i++ {
		raise(model.Model(complexID), i)
	}
	raise(model.System("engine"), 0) // the engine's do not count
	r.send("is the disk ok?")
	got := r.model.requests()[1].toolReplies()[0]
	if !strings.Contains(got, "ask the owner to decide some of them first") {
		t.Errorf("propose past the cap: %s", got)
	}
	st, _ := r.led.State(ctx)
	if len(st.Proposals) != maxOpenByModel+1 {
		t.Errorf("proposals: %d", len(st.Proposals))
	}
	// Decide one, and the model may ask again.
	for id, p := range st.Proposals {
		if p.By.Kind == "model" {
			if _, err := r.led.Decide(ctx, owner(t), id, "reject", ""); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if _, err := r.chat.draft(ctx, proposeArgs{Kind: "diagnose", Title: "q", Why: "w"}, t0, model.Model(complexID)); err != nil {
		t.Errorf("after a decision: %v", err)
	}
}

func TestWritesNeedAHumanAndTheSameOrigin(t *testing.T) {
	r := newRig(t)
	same := map[string]string{"Origin": "http://homeostat.gw.mesh.internal", "Sec-Fetch-Site": "same-origin"}
	cases := []struct {
		name string
		err  error
		hdr  map[string]string
		want int
	}{
		{"no human", authz.ErrNotHuman, same, http.StatusUnauthorized},
		{"not in the group", fmt.Errorf("%w (bridge answered 403)", authz.ErrForbidden), same, http.StatusForbidden},
		{"bridge down", errors.New("authz: the identity bridge did not answer"), same, http.StatusBadGateway},
		{"other origin", nil, map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"cross-site fetch", nil, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same-site is not same-origin", nil, map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
	}
	for _, tc := range cases {
		for _, path := range []string{"/chat/send", "/chat/reset"} {
			r.ver.err = tc.err
			rec := r.post(path, url.Values{"text": {"hi"}}, tc.hdr)
			if rec.Code != tc.want {
				t.Errorf("%s %s: %d, want %d", tc.name, path, rec.Code, tc.want)
			}
		}
	}
	if n := len(r.model.requests()); n != 0 {
		t.Errorf("model called %d times for refused requests", n)
	}
	// A client that names no origin (curl, the ntfy app) passes the rule.
	r.ver.err = nil
	if rec := r.post("/chat/reset", nil, nil); rec.Code != http.StatusNoContent {
		t.Errorf("reset with no origin headers: %d", rec.Code)
	}
}

func TestTokenBudgetInBreachIsAPlainSentence(t *testing.T) {
	r := newRig(t)
	r.gate = false
	evs := r.send("hello")
	if got := lines(evs, evError, "text"); !slices.Equal(got, []string{budgetSentence}) {
		t.Errorf("error events: %q", got)
	}
	if n := len(r.model.requests()); n != 0 {
		t.Errorf("model called %d times while the budget is in breach", n)
	}
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/chat/panel", nil))
	if !strings.Contains(rec.Body.String(), "model calls are stopped") {
		t.Errorf("panel lacks the budget sentence:\n%s", rec.Body)
	}
}

// Every tool result is metadata and numbers: no secret value, and an
// observation is a number with when and how it was read (invariant 6).
func TestToolResultsCarryNoSecretOrPayload(t *testing.T) {
	r := newRig(t)
	r.decree(laundry(), cash())
	r.observe("cash-buffer", t0.Add(-time.Hour), 12345.678, false)
	r.observe("laundry", t0.Add(-3*24*time.Hour), 0, true)
	ctx := context.Background()
	// A model's proposal and a sensor failure are in the ledger too.
	if _, err := r.led.Append(ctx, model.Event{Type: model.EvSensorFailed, Loop: "cash-buffer", Actor: model.System("engine"),
		Payload: model.MustPayload(model.Text{Text: "sensor \"http-json\": 401"})}); err != nil {
		t.Fatal(err)
	}
	tr := &turn{c: r.chat, ctx: ctx, now: t0, out: &sse{w: io.Discard}, model: complexID}
	argsFor := map[string]string{
		"get_loop":       `{"id":"cash-buffer","observations":100}`,
		"read_ledger":    `{"limit":100}`,
		"list_proposals": `{"status":"all"}`,
		handToComplex:    `{"reason":"x"}`,
		"propose": `{"kind":"loop-set","title":"q","why":"w","effect":[{"type":"loop.set","payload":` +
			string(model.MustPayload(func() model.Loop { l := cash(); l.ID = "cash-2"; return l }())) + `}]}`,
	}
	tools := r.chat.toolsFor(llm.RoleSimple)
	if len(tools) != 9 {
		t.Errorf("tools: %d, want 9", len(tools))
	}
	var all strings.Builder
	for _, name := range []string{"propose", "list_loops", "get_loop", "list_proposals", "read_ledger", "list_values", "list_budgets", "list_capabilities", handToComplex} {
		got, _ := tools[name].run(tr, json.RawMessage(argsFor[name]))
		if strings.HasPrefix(got, "error:") {
			t.Errorf("%s: %s", name, got)
		}
		if strings.Contains(got, canary) {
			t.Errorf("%s leaks the secret's value: %s", name, got)
		}
		all.WriteString(got)
	}
	if !strings.Contains(all.String(), `"finance-read"`) {
		t.Error("the secret's NAME should be visible (list_capabilities, the binding)")
	}
	got, _ := tools["get_loop"].run(tr, json.RawMessage(argsFor["get_loop"]))
	var gl struct {
		Observations []map[string]any `json:"observations"`
	}
	if err := json.Unmarshal([]byte(got), &gl); err != nil {
		t.Fatal(err)
	}
	if len(gl.Observations) != 1 {
		t.Fatalf("observations: %v", gl.Observations)
	}
	for k, v := range gl.Observations[0] {
		switch k {
		case "value":
			if _, ok := v.(float64); !ok {
				t.Errorf("value is %T", v)
			}
		case "at", "source", "reset":
		default:
			t.Errorf("an observation shows %q=%v: only a number and its metadata may", k, v)
		}
	}
}

// The package can append exactly one kind of thing, a proposal; it
// never calls Decree, Decide or Witness, and never makes a Human
// (invariants 2 and 7).
func TestSourceNeverWritesPurpose(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		ast.Inspect(file, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok {
				switch s.Sel.Name {
				case "Decree", "Decide", "Witness", "ForTest":
					t.Errorf("%s: calls %s", fset.Position(s.Pos()), s.Sel.Name)
				}
			}
			// Event types other than proposed may be named (to read or
			// to check an effect) but never appended.
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Append" {
				if len(c.Args) != 2 || !strings.Contains(exprString(fset, c.Args[1]), "Type: model.EvProposed") {
					t.Errorf("%s: Append of something other than a proposal", fset.Position(c.Pos()))
				}
			}
			return true
		})
	}
	if checked < 4 {
		t.Errorf("checked %d files; the glob is wrong", checked)
	}
}

func exprString(fset *token.FileSet, e ast.Expr) string {
	src, err := os.ReadFile(fset.File(e.Pos()).Name())
	if err != nil {
		return ""
	}
	return string(src[fset.Position(e.Pos()).Offset:fset.Position(e.End()).Offset])
}

func TestOneModelOffersNoHandOff(t *testing.T) {
	r := newRig(t, step{text: "Everything is in band."})
	r.chat.llm.Roles = llm.Roles{Simple: simpleID, Complex: simpleID}
	r.send("how are things?")
	reqs := r.model.requests()
	if len(reqs) != 1 {
		t.Fatalf("model calls: %d, want 1", len(reqs))
	}
	if slices.Contains(reqs[0].toolNames(), handToComplex) {
		t.Errorf("one model was offered %s: %v", handToComplex, reqs[0].toolNames())
	}
	if sys := reqs[0].Messages[0].Content; strings.Contains(sys, handToComplex) || strings.Contains(sys, "stronger model") {
		t.Errorf("one model's system prompt speaks of handing off:\n%s", sys)
	}
}
