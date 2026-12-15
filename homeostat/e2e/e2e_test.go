// Package e2e boots the real wiring (cmd/homeostat/app) on a temp dir
// with fakes behind httptest — an identity bridge that accepts one
// token, OpenRouter (the tokens budget's sensor and the model API),
// and ntfy — and walks the owner's story through HTTP: the seed's
// questions, a refused write, the budgets, a loop in shadow, its first
// real nudge, the Done tap, and a loop the chat drafted. Invariants 2,
// 9 and 12 are checked on the way.
package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/cmd/homeostat/app"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/seed"
)

const (
	token  = "the-owners-token" // the one token the fake bridge accepts
	device = "owner-phone"      // the name it vouches for
	public = "http://homeostat.gw.mesh.internal"
)

var t0 = time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

// ---- fakes ----------------------------------------------------------

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// bridge is siwe-oidc's /authz: 200 with a device name for the one
// token it knows, 401 for any other.
type bridge struct {
	mu    sync.Mutex
	calls int
}

func (b *bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()
	if r.URL.Path != "/authz" || r.URL.Query().Get("group") != "admins" || r.Header.Get("X-Mesh-Token") != token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("X-Auth-Request-Preferred-Username", device)
}

// ntfyMsg is what the ntfy effector publishes.
type ntfyMsg struct {
	Topic    string `json:"topic"`
	Title    string `json:"title"`
	Message  string `json:"message"`
	Priority int    `json:"priority"`
	Actions  []struct {
		Label  string `json:"label"`
		URL    string `json:"url"`
		Method string `json:"method"`
	} `json:"actions"`
}

type ntfy struct {
	mu   sync.Mutex
	msgs []ntfyMsg
}

func (n *ntfy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var m ntfyMsg
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	n.mu.Lock()
	n.msgs = append(n.msgs, m)
	n.mu.Unlock()
	io.WriteString(w, `{"id":"n1"}`)
}

func (n *ntfy) published() []ntfyMsg {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]ntfyMsg(nil), n.msgs...)
}

// openrouter serves /api/v1/key (the tokens budget reads usage_daily
// there) and /api/v1/chat/completions from a script. down makes it
// answer 503 to everything: every model unreachable.
type openrouter struct {
	t      *testing.T
	key    []byte
	mu     sync.Mutex
	down   bool
	script [][]toolCall // one model answer per call: tool calls, or a text when empty
	text   []string
	calls  int
}

type toolCall struct{ name, args string }

func (o *openrouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	down := o.down
	o.mu.Unlock()
	if down {
		http.Error(w, "upstream down", http.StatusServiceUnavailable)
		return
	}
	switch r.URL.Path {
	case "/api/v1/key":
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write(o.key)
	case "/api/v1/chat/completions":
		var req struct {
			Model string `json:"model"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		o.mu.Lock()
		i := o.calls
		o.calls++
		o.mu.Unlock()
		if i >= len(o.script) {
			o.t.Errorf("model call %d past the end of the script", i+1)
			http.Error(w, "no script", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunk := func(v any) {
			b, _ := json.Marshal(v)
			io.WriteString(w, "data: "+string(b)+"\n\n")
		}
		finish := "stop"
		if calls := o.script[i]; len(calls) > 0 {
			finish = "tool_calls"
			for j, c := range calls {
				chunk(map[string]any{"model": req.Model, "choices": []any{map[string]any{"delta": map[string]any{
					"tool_calls": []any{map[string]any{"index": j, "id": "call-" + c.name, "type": "function",
						"function": map[string]any{"name": c.name, "arguments": c.args}}},
				}}}})
			}
		} else {
			chunk(map[string]any{"model": req.Model, "choices": []any{map[string]any{"delta": map[string]any{"content": o.text[i]}}}})
		}
		chunk(map[string]any{"model": req.Model, "choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": finish}},
			"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 12, "cost": 0.0002}})
		io.WriteString(w, "data: [DONE]\n\n")
	default:
		http.NotFound(w, r)
	}
}

// routes sends a request for a named host to a fake: the seed's loops
// name the real hosts (openrouter.ai), and so does the model client.
type routes map[string]*url.URL

func (rt routes) RoundTrip(r *http.Request) (*http.Response, error) {
	if u, ok := rt[r.URL.Host]; ok {
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = u.Scheme, u.Host
	}
	return http.DefaultTransport.RoundTrip(r)
}

// ---- the rig --------------------------------------------------------

type rig struct {
	t      *testing.T
	ctx    context.Context
	clock  *clock
	app    *app.App
	srv    *httptest.Server
	bridge *bridge
	ntfy   *ntfy
	or     *openrouter
	http   *http.Client // does not follow redirects
	// secrets is the mounted secrets directory; routes the fakes the
	// app's client reaches by host name.
	secrets string
	routes  routes
}

func boot(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, ctx: context.Background(), clock: &clock{now: t0}, bridge: &bridge{}, ntfy: &ntfy{}}
	key, err := os.ReadFile(filepath.Join("..", "seed", "testdata", "openrouter-key.json"))
	if err != nil {
		t.Fatal(err)
	}
	r.or = &openrouter{t: t, key: key}
	start := func(h http.Handler) *httptest.Server {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		return s
	}
	bsrv, nsrv, osrv := start(r.bridge), start(r.ntfy), start(r.or)
	ou, _ := url.Parse(osrv.URL)

	secrets := t.TempDir()
	if err := os.WriteFile(filepath.Join(secrets, seed.SecretOpenRouter), []byte("sk-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.secrets, r.routes = secrets, routes{"openrouter.ai": ou}
	a, err := app.New(app.Config{
		Data: t.TempDir(), Secrets: secrets, Public: public,
		Ntfy: nsrv.URL, Parent: "http://parent.invalid", ParentPublic: "http://agents.invalid",
		Tasks: "http://tasks.invalid", TasksPublic: "http://tasks-public.invalid",
		Bridge: bsrv.URL + "/authz", Group: "admins",
		ModelSimple: "test/simple", ModelComplex: "test/complex",
		Chat:     true,
		Location: time.UTC,
		HTTP:     &http.Client{Transport: r.routes},
		Now:      r.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	r.app = a
	r.srv = start(a.Handler)
	r.http = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return r
}

type req struct {
	method, path string
	form         url.Values
	token        bool // carry the owner's gateway token
	wrongToken   bool // carry a token the bridge refuses
	origin       string
	sameOrigin   bool // as a browser's fetch from this site would
	htmx         bool // as app.js posts a data-swap form
}

func (r *rig) do(q req) (int, string) {
	r.t.Helper()
	var body io.Reader
	if q.form != nil {
		body = strings.NewReader(q.form.Encode())
	}
	hr, err := http.NewRequest(q.method, r.srv.URL+q.path, body)
	if err != nil {
		r.t.Fatal(err)
	}
	if q.form != nil {
		hr.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if q.token {
		hr.Header.Set("X-Mesh-Token", token)
	}
	if q.wrongToken {
		hr.Header.Set("X-Mesh-Token", "someone-elses")
	}
	if q.sameOrigin {
		hr.Header.Set("Origin", r.srv.URL)
		hr.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if q.htmx {
		hr.Header.Set("HX-Request", "true")
	}
	if q.origin != "" {
		hr.Header.Set("Origin", q.origin)
	}
	res, err := r.http.Do(hr)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func (r *rig) get(path string) string {
	r.t.Helper()
	code, body := r.do(req{method: http.MethodGet, path: path})
	if code != http.StatusOK {
		r.t.Fatalf("GET %s = %d: %s", path, code, body)
	}
	return body
}

// post is a verified, same-origin form post that must succeed.
func (r *rig) post(path string, form url.Values) string {
	r.t.Helper()
	code, body := r.do(req{method: http.MethodPost, path: path, form: form, token: true, sameOrigin: true})
	if code != http.StatusOK && code != http.StatusSeeOther {
		r.t.Fatalf("POST %s = %d: %s", path, code, body)
	}
	return body
}

func (r *rig) state() model.State {
	r.t.Helper()
	st, err := r.app.Store.State(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return st
}

func (r *rig) tick() {
	r.t.Helper()
	if _, err := r.app.Engine.Tick(r.ctx, r.clock.Now()); err != nil {
		r.t.Fatalf("tick: %v", err)
	}
}

func (r *rig) events(f model.EventFilter) []model.Event {
	r.t.Helper()
	evs, err := r.app.Store.Events(r.ctx, f)
	if err != nil {
		r.t.Fatal(err)
	}
	return evs
}

func (r *rig) acts(loop model.LoopID) []model.Acted {
	var out []model.Acted
	for _, e := range r.events(model.EventFilter{Loop: loop, Types: []string{model.EvActed}}) {
		var a model.Acted
		if err := json.Unmarshal(e.Payload, &a); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// ---- the story ------------------------------------------------------

func TestFromSeedToDoneAndAChatDraft(t *testing.T) {
	r := boot(t)

	// First boot: the seed's questions, budgets first.
	if n, err := r.app.Install(r.ctx); err != nil || n == 0 {
		t.Fatalf("Install = %d, %v", n, err)
	}
	dec := r.get("/decisions")
	for _, want := range []string{"Set the two budgets", "Keep track of days since your last haircut?", "Watch how long you sleep?"} {
		if !strings.Contains(dec, want) {
			t.Errorf("/decisions lacks %q", want)
		}
	}

	// A write without a token is refused, and nothing is stored.
	before := r.state().Seq
	if code, _ := r.do(req{method: http.MethodPost, path: "/decisions/seed-budgets", form: url.Values{"choice": {"approve"}}, sameOrigin: true}); code != http.StatusUnauthorized {
		t.Fatalf("approve without a token = %d, want 401", code)
	}
	if code, _ := r.do(req{method: http.MethodPost, path: "/chat/send", form: url.Values{"text": {"hi"}}, sameOrigin: true}); code != http.StatusUnauthorized {
		t.Fatalf("chat without a token = %d, want 401", code)
	}
	if r.bridge.calls != 0 {
		t.Fatalf("the bridge was asked %d times for requests with no token", r.bridge.calls)
	}
	// A token the bridge does not accept is no better.
	if code, _ := r.do(req{method: http.MethodPost, path: "/decisions/seed-budgets", form: url.Values{"choice": {"approve"}}, wrongToken: true, sameOrigin: true}); code != http.StatusUnauthorized {
		t.Fatalf("approve with a refused token = %d, want 401", code)
	}
	// Nor is the owner's token on a request another site made the
	// browser send.
	hostile := req{method: http.MethodPost, path: "/decisions/seed-budgets", form: url.Values{"choice": {"approve"}}, token: true, origin: "https://evil.example"}
	if code, _ := r.do(hostile); code != http.StatusForbidden {
		t.Fatalf("approve from another site = %d, want 403", code)
	}
	if r.state().Seq != before {
		t.Fatal("a refused write changed the ledger")
	}
	// Haircut before the budgets: refused in a sentence, not an error chain.
	code, body := r.do(req{method: http.MethodPost, path: "/decisions/seed-haircut", form: url.Values{"choice": {"approve"}}, token: true, sameOrigin: true, htmx: true})
	if code != http.StatusConflict || !strings.Contains(body, "Approve the budgets first") || strings.Contains(body, "ledger:") {
		t.Fatalf("haircut before the budgets = %d %q", code, body)
	}

	// The budgets, then haircut: it exists, in shadow (invariant 9).
	r.post("/decisions/seed-budgets", url.Values{"choice": {"approve"}})
	r.post("/decisions/seed-haircut", url.Values{"choice": {"approve"}})
	st := r.state()
	if !st.Loops[seed.Attention].Budget || !st.Loops[seed.Tokens].Budget {
		t.Fatal("the budgets were not set")
	}
	if h, ok := st.Loops["haircut"]; !ok || !h.Shadow {
		t.Fatalf("haircut after approval: %+v, want it in shadow", h)
	}

	// 40 days since the last haircut: out of its band (35..56).
	r.post("/loops/haircut/report", url.Values{"value": {"40"}, "reset": {"1"}})
	r.tick()
	if rt := r.state().Runtime["haircut"]; rt.State != model.Out {
		t.Fatalf("haircut after the report: %s, want out", rt.State)
	}
	// The tokens budget read OpenRouter's /key through its mounted secret.
	if last, ok, err := r.app.Store.Last(r.ctx, seed.Tokens); err != nil || !ok || last.Value != 0.75 {
		t.Fatalf("tokens observation: %+v %v %v, want 0.75 USD", last, ok, err)
	}
	acts := r.acts("haircut")
	if len(acts) != 1 || !acts[0].Shadow {
		t.Fatalf("haircut acts after the first tick: %+v, want one shadow act", acts)
	}
	if n := len(r.ntfy.published()); n != 0 {
		t.Fatalf("ntfy got %d publishes from a shadow loop", n)
	}
	if !strings.Contains(r.get("/loops/haircut"), "would have") {
		t.Error("the loop page does not say what the shadow loop would have done")
	}

	// Shadow off; a day later (past the cooldown) the nudge is real.
	r.post("/loops/haircut/shadow", url.Values{"on": {"0"}})
	if r.state().Loops["haircut"].Shadow {
		t.Fatal("shadow is still on")
	}
	r.clock.add(25 * time.Hour)
	r.tick()
	pub := r.ntfy.published()
	if len(pub) != 1 {
		t.Fatalf("ntfy got %d publishes, want 1", len(pub))
	}
	var done string
	labels := []string{}
	for _, a := range pub[0].Actions {
		labels = append(labels, a.Label)
		if a.Label == "Done" {
			done = a.URL
		}
	}
	if strings.Join(labels, ",") != "Done,Later" || !strings.HasPrefix(done, public+"/acts/") {
		t.Fatalf("publish actions %v, Done URL %q", labels, done)
	}

	// The phone's ntfy app POSTs the Done URL itself: no Origin, the
	// gateway's token. The loop is back in its band at the next tick.
	du, _ := url.Parse(done)
	code, body = r.do(req{method: http.MethodPost, path: du.Path, token: true})
	if code != http.StatusOK || !strings.Contains(body, "by "+device) {
		t.Fatalf("POST %s = %d %q", du.Path, code, body)
	}
	r.tick()
	if rt := r.state().Runtime["haircut"]; rt.State != model.In {
		t.Fatalf("haircut after Done: %s, want in", rt.State)
	}

	// Who did each purpose event: the person, every one (invariant 2).
	purpose := r.events(model.EventFilter{Level: model.Purpose})
	if len(purpose) < 5 {
		t.Fatalf("%d purpose events", len(purpose))
	}
	for _, e := range purpose {
		if e.Actor != (model.Actor{Kind: "human", Name: device}) {
			t.Errorf("purpose event %d %s by %+v", e.Seq, e.Type, e.Actor)
		}
	}
	outs := r.events(model.EventFilter{Types: []string{model.EvOutcome}, ActorKind: "human"})
	if len(outs) != 1 || outs[0].Actor.Name != device {
		t.Fatalf("the Done outcome: %+v", outs)
	}
	integ := r.get("/integrity?actor=human")
	if !strings.Contains(integ, device+" (person)") || !strings.Contains(integ, "http-json") || !strings.Contains(integ, "acts on the world") {
		t.Error("the Integrity page lacks the person or the kinds catalogue")
	}

	t.Run("chat", func(t *testing.T) { chatDraft(t, r) })
	t.Run("ticks act with every model down", func(t *testing.T) { modelsDown(t, r) })
}

// chatDraft: a scripted model drafts a loop, propose lands, the card is
// web's fragment, and approving it from the panel creates the loop in
// shadow (R18, at the HTTP level).
func chatDraft(t *testing.T, r *rig) {
	// The layout loads the panel and the panel's script.
	home := r.get("/")
	if !strings.Contains(home, `data-src="/chat/panel"`) {
		t.Fatal("the layout has no chat panel")
	}
	if js := r.get("/static/app.js"); !strings.Contains(js, `"/chat/chat.js"`) {
		t.Fatal("app.js does not load the chat's script")
	}
	if js := r.get("/chat/chat.js"); !strings.Contains(js, "/chat/send") {
		t.Fatal("/chat/chat.js is not the chat's script")
	}
	if code, panel := r.do(req{method: http.MethodGet, path: "/chat/panel", token: true}); code != http.StatusOK || !strings.Contains(panel, `class="chat-form"`) {
		t.Fatalf("panel for the owner = %d, no form", code)
	}

	floors := `{"kind":"loop-set","title":"Keep the floors clean?","why":"you said a clean home matters",` +
		`"effect":[{"type":"loop.set","payload":{"id":"floors","domain":"household","title":"Floors","why":"clean home","unit":"days",` +
		`"sensor":{"kind":"self-report"},"drift":{"kind":"linear","rate":1},"band":{"comfort":4,"viable":8},` +
		`"grants":[{"effector":"notify","tier":"remind","cost":{"attention":1},"cooldown":"24h"}]}}]}`
	r.or.mu.Lock()
	r.or.script = [][]toolCall{{{"hand_to_complex", `{"reason":"draft a loop"}`}}, {{"list_capabilities", `{}`}}, {{"propose", floors}}, nil}
	r.or.text = []string{"", "", "", "Proposed: approve the card to start it in shadow."}
	r.or.mu.Unlock()

	code, stream := r.do(req{method: http.MethodPost, path: "/chat/send", form: url.Values{"text": {"I want the floors kept clean"}}, token: true, sameOrigin: true})
	if code != http.StatusOK {
		t.Fatalf("chat send = %d %q", code, stream)
	}
	var prop struct{ ID, Card string }
	sc := bufio.NewScanner(strings.NewReader(stream))
	ev := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			ev = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: ") && ev == "proposal":
			json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &prop)
		case strings.HasPrefix(line, "data: ") && ev == "error":
			t.Errorf("chat error: %s", line)
		}
	}
	if prop.ID == "" || prop.Card != "/decisions/"+prop.ID+"/card" {
		t.Fatalf("no proposal event in the stream:\n%s", stream)
	}
	p := r.state().Proposals[prop.ID]
	if p.Status != "open" || p.By.Kind != "model" || p.Loop != "floors" {
		t.Fatalf("the drafted proposal: %+v", p)
	}

	// The card the panel loads is web's, and its buttons post to web.
	card := r.get(prop.Card)
	if !strings.Contains(card, `action="/decisions/`+prop.ID+`"`) || !strings.Contains(card, "Keep the floors clean?") {
		t.Fatalf("card fragment:\n%s", card)
	}
	// Approve as app.js posts the card's form from inside the panel.
	code, frag := r.do(req{method: http.MethodPost, path: "/decisions/" + prop.ID, form: url.Values{"choice": {"approve"}}, token: true, sameOrigin: true, htmx: true})
	if code != http.StatusOK || !strings.Contains(frag, "approved") {
		t.Fatalf("approve from the panel = %d %q", code, frag)
	}
	if f, ok := r.state().Loops["floors"]; !ok || !f.Shadow {
		t.Fatalf("floors after approval: %+v, want it in shadow", f)
	}
	if n := len(r.events(model.EventFilter{Types: []string{model.EvMetered}})); n != 4 {
		t.Errorf("%d metered events, want one per model call (4)", n)
	}
}

// modelsDown: with the model API unreachable the tick still senses,
// judges and acts (invariant 12); only the tokens budget's own sensor
// fails.
func modelsDown(t *testing.T, r *rig) {
	r.or.mu.Lock()
	r.or.down = true
	r.or.mu.Unlock()
	before := len(r.ntfy.published())
	r.post("/loops/haircut/report", url.Values{"value": {"50"}, "reset": {"1"}})
	r.clock.add(25 * time.Hour)
	r.tick()
	if got := len(r.ntfy.published()); got != before+1 {
		t.Fatalf("ntfy publishes with the models down: %d, want %d", got, before+1)
	}
	if !r.state().Runtime[seed.Tokens].SensorFailing {
		t.Error("the tokens sensor does not show as failing with OpenRouter down")
	}
	// And the chat says so in words, without a model call.
	code, stream := r.do(req{method: http.MethodPost, path: "/chat/send", form: url.Values{"text": {"how am I doing?"}}, token: true, sameOrigin: true})
	if code != http.StatusOK || !strings.Contains(stream, "event: error") {
		t.Errorf("chat with the models down = %d %q", code, stream)
	}
}
