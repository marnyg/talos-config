// Tests for the seed: every loop validates, the budgets gate every
// other proposal, Install is idempotent, and every binding — run
// through the real sensor package against a fixture of the real
// answer's shape (testdata/, invented values) — yields the expected
// number.
package seed

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/ledger"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
	"github.com/marnyg/talos-config/homeostat/sensor/httpjson"
	"github.com/marnyg/talos-config/homeostat/sensor/prom"
	"github.com/marnyg/talos-config/homeostat/sensor/self"
)

var (
	now  = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	full = Config{Lat: 59.9139, Lon: 10.7522, Account: "Buffer"}
)

func open(t *testing.T) *ledger.Ledger {
	t.Helper()
	l, err := ledger.OpenMemory(ledger.WithNow(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// loops is every loop the proposals would set, by id.
func loops(t *testing.T, ps []model.Proposal) map[model.LoopID]model.Loop {
	t.Helper()
	out := map[model.LoopID]model.Loop{}
	for _, p := range ps {
		for _, e := range p.Effect {
			var l model.Loop
			if err := json.Unmarshal(e.Payload, &l); err != nil {
				t.Fatalf("%s: %v", p.ID, err)
			}
			out[l.ID] = l
		}
	}
	return out
}

func TestProposalsAreWellFormed(t *testing.T) {
	ps := Proposals(full)
	ids := map[string]bool{}
	for i, p := range ps {
		if !strings.HasPrefix(p.ID, "seed-") || ids[p.ID] {
			t.Errorf("proposal %q: want a unique seed-<slug> id", p.ID)
		}
		ids[p.ID] = true
		if p.Title == "" || p.Why == "" || len(p.Effect) == 0 || len(p.Evidence) == 0 {
			t.Errorf("%s: a card wants a title, a why, evidence and an effect", p.ID)
		}
		if !strings.Contains(p.Why, "first guess") {
			t.Errorf("%s: the card does not say the band is a first guess", p.ID)
		}
		if i == 0 && p.ID != "seed-budgets" {
			t.Errorf("first proposal is %s, want the budgets", p.ID)
		}
		for _, e := range p.Effect {
			if e.Type != model.EvLoopSet || model.LevelOf(e.Type) != model.Purpose {
				t.Errorf("%s: effect %q, want loop.set", p.ID, e.Type)
			}
			var l model.Loop
			if err := json.Unmarshal(e.Payload, &l); err != nil {
				t.Fatal(err)
			}
			if e.Loop != l.ID {
				t.Errorf("%s: event names %q, payload %q", p.ID, e.Loop, l.ID)
			}
			if err := l.Validate(); err != nil {
				t.Errorf("loop %s: %v", l.ID, err)
			}
			if l.Shadow || l.Paused || l.Retired {
				t.Errorf("loop %s: a loop.set does not carry shadow/paused/retired", l.ID)
			}
			if !strings.HasSuffix(l.Why, ".") || strings.Count(l.Why, ". ") > 0 {
				t.Errorf("loop %s: Why %q is not one sentence", l.ID, l.Why)
			}
			if l.Title == "" || l.Unit == "" {
				t.Errorf("loop %s: wants a title and a unit", l.ID)
			}
			if l.Drift.StaleAfter <= 0 {
				t.Errorf("loop %s: no stale_after", l.ID)
			}
			if l.Sensor.Kind == sensor.SelfReport {
				if l.Sensor.Every != 0 {
					t.Errorf("loop %s: a self-report is not polled", l.ID)
				}
			} else if l.Sensor.Every <= 0 {
				t.Errorf("loop %s: a polled sensor wants every", l.ID)
			}
			for _, g := range l.Grants {
				if g.Cost[Attention] != 1 || g.Cooldown <= 0 || g.Tier != model.Remind || g.Effector != effector.Notify {
					t.Errorf("loop %s: grant %+v: want a remind-tier notify costing 1 attention with a cooldown", l.ID, g)
				}
				if g.Cooldown.D() > 24*time.Hour {
					t.Errorf("loop %s: cooldown %s: want at most a day", l.ID, g.Cooldown)
				}
			}
			if len(l.Grants) > 0 && !strings.Contains(p.Why, "budgets first") {
				t.Errorf("%s: the card does not say the budgets come first", p.ID)
			}
		}
	}
	ls := loops(t, ps)
	want := []model.LoopID{"attention", "tokens", "credit", "haircut", "laundry", "steps", "sleep", "training", "cash-buffer",
		"snow-forecast", "car-parked-for-snow", "bank-login", "disk-headroom", "backup-age", "alerts-firing",
		"sensors-failing", "flapping", "chronic", "starved", "parent-token"}
	for _, id := range want {
		if _, ok := ls[id]; !ok {
			t.Errorf("no loop %s", id)
		}
	}
	if len(ls) != len(want) {
		t.Errorf("%d loops, want %d", len(ls), len(want))
	}
	if err := model.CheckContext(ls); err != nil {
		t.Errorf("the seed loops together: %v", err)
	}
	if !ls[Attention].Budget || !ls[Tokens].Budget || ls[Attention].Band == nil || ls[Tokens].Band == nil {
		t.Error("attention and tokens must be budget loops with bands")
	}
	if ls["snow-forecast"].Band != nil {
		t.Error("snow-forecast is a signal: no band")
	}
}

func TestConfigGatesProposals(t *testing.T) {
	has := func(ps []model.Proposal, id string) bool {
		return slices.ContainsFunc(ps, func(p model.Proposal) bool { return p.ID == id })
	}
	bare := Proposals(Config{})
	if has(bare, "seed-cash-buffer") || has(bare, "seed-snow") {
		t.Error("with no config, cash-buffer and snow are offered")
	}
	if !has(bare, "seed-budgets") || !has(bare, "seed-haircut") {
		t.Error("with no config, the rest is not offered")
	}
	if ps := Proposals(Config{Account: "x"}); !has(ps, "seed-cash-buffer") || has(ps, "seed-snow") {
		t.Error("account alone")
	}
	if ps := Proposals(Config{Lat: 1}); has(ps, "seed-cash-buffer") || !has(ps, "seed-snow") {
		t.Error("position alone")
	}
}

func TestInstallAndApprove(t *testing.T) {
	ctx := context.Background()
	l := open(t)
	n, err := Install(ctx, l, full)
	if err != nil || n != len(Proposals(full)) {
		t.Fatalf("install: %d %v", n, err)
	}
	st, _ := l.State(ctx)
	for _, p := range Proposals(full) {
		got := st.Proposals[p.ID]
		if got.Status != "open" || got.By != Actor {
			t.Errorf("%s: status %q by %v", p.ID, got.Status, got.By)
		}
	}

	owner := authz.ForTest(t, "phone")
	// Before the budgets, a nudging loop is refused, and says why.
	_, err = l.Decide(ctx, owner, "seed-haircut", "approve", "")
	if err == nil || !strings.Contains(err.Error(), `"attention"`) || !strings.Contains(err.Error(), "not a budget loop") {
		t.Fatalf("approve before the budgets: %v", err)
	}
	if st, _ := l.State(ctx); st.Proposals["seed-haircut"].Status != "open" {
		t.Fatal("a refused approval changed the proposal")
	}

	for _, p := range Proposals(full) {
		if _, err := l.Decide(ctx, owner, p.ID, "approve", ""); err != nil {
			t.Fatalf("approve %s: %v", p.ID, err)
		}
	}
	st, _ = l.State(ctx)
	if err := model.CheckContext(st.Loops); err != nil {
		t.Fatal(err)
	}
	for id, lp := range loops(t, Proposals(full)) {
		got, ok := st.Loops[id]
		if !ok || !got.Shadow {
			t.Errorf("loop %s: exists %v, shadow %v; want a new loop in shadow", id, ok, got.Shadow)
		}
		if got.Title != lp.Title {
			t.Errorf("loop %s: not as proposed", id)
		}
	}

	// Every boot installs again: nothing is added, whatever was decided.
	for range 2 {
		if n, err := Install(ctx, l, full); err != nil || n != 0 {
			t.Fatalf("install again: %d %v", n, err)
		}
	}
}

func TestInstallIsIdempotent(t *testing.T) {
	ctx := context.Background()
	l := open(t)
	if n, err := Install(ctx, l, Config{}); err != nil || n == 0 {
		t.Fatalf("first: %d %v", n, err)
	}
	if n, err := Install(ctx, l, Config{}); err != nil || n != 0 {
		t.Fatalf("second: %d %v", n, err)
	}
	// A rejected proposal stays rejected.
	if _, err := l.Decide(ctx, authz.ForTest(t, "phone"), "seed-laundry", "reject", "not now"); err != nil {
		t.Fatal(err)
	}
	if n, err := Install(ctx, l, Config{}); err != nil || n != 0 {
		t.Fatalf("after a rejection: %d %v", n, err)
	}
	// Config given later offers exactly what it unlocks.
	if n, err := Install(ctx, l, full); err != nil || n != 2 {
		t.Fatalf("with config: %d %v, want 2 (cash-buffer, snow)", n, err)
	}
}

func TestInstallSkipsLoopsThatExist(t *testing.T) {
	ctx := context.Background()
	l := open(t)
	owner := authz.ForTest(t, "phone")
	ps := Proposals(Config{})
	if _, err := l.Decree(ctx, owner, ps[0].Effect...); err != nil { // the budgets, set by hand
		t.Fatal(err)
	}
	if n, err := Install(ctx, l, Config{}); err != nil || n != len(ps)-1 {
		t.Fatalf("install: %d %v, want %d", n, err, len(ps)-1)
	}
	if st, _ := l.State(ctx); st.Proposals["seed-budgets"].ID != "" {
		t.Fatal("the budgets were proposed although they exist")
	}
}

// ---- bindings ----------------------------------------------------------

type secrets map[string]string

func (s secrets) Secret(name string) (string, error) {
	if v, ok := s[name]; ok {
		return v, nil
	}
	return "", os.ErrNotExist
}

var sec = secrets{SecretOpenRouter: "tok-openrouter", SecretFinance: "tok-finance", SecretHealth: "tok-health"}

// binding is what a polled loop's request must look like, and what the
// sensor must make of the fixture served for it.
type binding struct {
	fixture string
	path    string            // the request path
	query   map[string]string // query values the request must carry
	secret  string            // the secret name sent as bearer, or ""
	ua      bool              // a User-Agent of ours is required
	// server-side filtering finance-read does: ?account= keeps those rows
	byAccount bool
	want      float64
}

var bindings = map[model.LoopID]binding{
	"tokens": {fixture: "openrouter-key.json", path: "/api/v1/key", secret: SecretOpenRouter, want: 0.75},
	"credit": {fixture: "openrouter-credits.json", path: "/api/v1/credits", secret: SecretOpenRouter, want: 38.5},
	// The mean of the last seven days that have a step count, today's
	// partial one included; older days and days without steps are not.
	"steps": {fixture: "health-daily.json", path: "/v1/daily", secret: SecretHealth, want: 7000},
	// Last night, in hours: 6 h 45 m asleep.
	"sleep":    {fixture: "health-sleep.json", path: "/v1/sleep", secret: SecretHealth, want: 6.75},
	"training": {fixture: "workouts-summary.json", path: "/api/summary", want: 4},
	// The latest Buffer row, not the latest row and not Brukskonto.
	"cash-buffer": {fixture: "finance-balances.json", path: "/v1/balances", query: map[string]string{"account": "Buffer"},
		secret: SecretFinance, byAccount: true, want: 18250.5},
	// The coldest of the first 24 hours; colder hours come later.
	"snow-forecast": {fixture: "metno-compact.json", path: "/weatherapi/locationforecast/2.0/compact",
		query: map[string]string{"lat": "59.9139", "lon": "10.7522"}, ua: true, want: -2.3},
	"bank-login": {fixture: "finance-status.json", path: "/v1/status", secret: SecretFinance, want: 47},
	"disk-headroom": {fixture: "prom-disk-headroom.json", path: "/api/v1/query",
		query: map[string]string{"query": `min(100 * node_filesystem_avail_bytes{fstype="xfs"} / node_filesystem_size_bytes{fstype="xfs"})`},
		want:  27.53},
	"backup-age": {fixture: "prom-backup-age.json", path: "/api/v1/query", want: 18.25},
	"alerts-firing": {fixture: "alertmanager-alerts.json", path: "/api/v2/alerts",
		query: map[string]string{"active": "true", "silenced": "false", "inhibited": "false", "filter": `severity!="none"`},
		want:  2},
}

func TestBindings(t *testing.T) {
	ls := loops(t, Proposals(full))
	for id, l := range ls {
		if l.Sensor.Kind == sensor.SelfReport || l.Sensor.Kind == self.Kind {
			continue
		}
		if id == "parent-token" {
			continue // its value depends on the clock: TestParentTokenBinding
		}
		if _, ok := bindings[id]; !ok {
			t.Errorf("loop %s: its binding is not tested against a fixture", id)
		}
	}
	for id, b := range bindings {
		t.Run(string(id), func(t *testing.T) {
			l, ok := ls[id]
			if !ok {
				t.Fatalf("no loop %s", id)
			}
			body, err := os.ReadFile(filepath.Join("testdata", b.fixture))
			if err != nil {
				t.Fatal(err)
			}
			var got *http.Request
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r
				out := body
				if b.byAccount {
					out = filterAccount(t, body, r.URL.Query().Get("account"))
				}
				w.Header().Set("Content-Type", "application/json")
				w.Write(out)
			}))
			defer srv.Close()

			bnd := retarget(t, l.Sensor, srv.URL)
			var s sensor.Sensor
			switch bnd.Kind {
			case httpjson.Kind:
				s = &httpjson.Sensor{Now: func() time.Time { return now }}
			case prom.Kind:
				s = prom.New()
			default:
				t.Fatalf("kind %q", bnd.Kind)
			}
			v, err := s.Read(context.Background(), bnd, sec)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if math.Abs(v-b.want) > 1e-9 {
				t.Errorf("read %v, want %v", v, b.want)
			}

			if got == nil {
				t.Fatal("no request")
			}
			if got.URL.Path != b.path {
				t.Errorf("path %q, want %q", got.URL.Path, b.path)
			}
			for k, want := range b.query {
				if q := got.URL.Query().Get(k); q != want {
					t.Errorf("query %s=%q, want %q", k, q, want)
				}
			}
			wantAuth := ""
			if b.secret != "" {
				wantAuth = "Bearer " + sec[b.secret]
			}
			if a := got.Header.Get("Authorization"); a != wantAuth {
				t.Errorf("Authorization %q, want %q", a, wantAuth)
			}
			if b.ua && got.Header.Get("User-Agent") != UserAgent {
				t.Errorf("User-Agent %q, want ours", got.Header.Get("User-Agent"))
			}
		})
	}
}

// The budget loop that is not HTTP: attention reads the ledger.
func TestAttentionBinding(t *testing.T) {
	ctx := context.Background()
	l := open(t)
	if _, err := Install(ctx, l, Config{}); err != nil {
		t.Fatal(err)
	}
	owner := authz.ForTest(t, "phone")
	for _, id := range []string{"seed-budgets", "seed-haircut"} {
		if _, err := l.Decide(ctx, owner, id, "approve", ""); err != nil {
			t.Fatal(err)
		}
	}
	acted := func(a model.Acted) {
		t.Helper()
		if _, err := l.Append(ctx, model.Event{Type: model.EvActed, Loop: "haircut", Actor: model.System("engine"), Payload: model.MustPayload(a)}); err != nil {
			t.Fatal(err)
		}
	}
	acted(model.Acted{Effector: effector.Notify, Tier: model.Remind})
	acted(model.Acted{Effector: effector.Notify, Tier: model.Remind})
	acted(model.Acted{Effector: effector.Notify, Tier: model.Remind, Shadow: true})

	s := self.New(l, time.UTC)
	s.Now = func() time.Time { return now }
	v, err := s.Read(ctx, loops(t, Proposals(Config{}))[Attention].Sensor, nil)
	if err != nil || v != 2 {
		t.Fatalf("attention: %v %v, want 2 (the shadow act reached no one)", v, err)
	}
}

// retarget points a binding at the test server, keeping path and query.
func retarget(t *testing.T, b model.SensorBinding, to string) model.SensorBinding {
	t.Helper()
	srv, _ := url.Parse(to)
	u, err := url.Parse(b.Params["url"])
	if err != nil {
		t.Fatal(err)
	}
	u.Scheme, u.Host = srv.Scheme, srv.Host
	p := map[string]string{}
	for k, v := range b.Params {
		p[k] = v
	}
	p["url"] = u.String()
	b.Params = p
	return b
}

// filterAccount does what finance-read does with ?account=. It runs
// in the server's goroutine: t.Error, not t.Fatal.
func filterAccount(t *testing.T, body []byte, account string) []byte {
	var rows []map[string]any
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Error(err)
		return body
	}
	rows = slices.DeleteFunc(rows, func(r map[string]any) bool { return account != "" && r["account"] != account })
	return model.MustPayload(rows)
}
