// Tests for the code domain: offered only with the owner's repository;
// both bindings against fixtures of GitHub's real answers (invented
// values: testdata/github-*.json); and the lock-age story on the real
// engine, ledger, sensor and agent effector — one act-once question,
// and the parent called only after a human approved it, with the
// loop's value in the prompt and nothing else of the answer
// (invariants 2, 6, 9).
package seed

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/effector/agent"
	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
	"github.com/marnyg/talos-config/homeostat/sensor/httpjson"
	"github.com/marnyg/talos-config/homeostat/sensor/self"
)

const repo = "marnyg/talos-config"

// forge is the same repository as the parent's forge names it: a
// different owner, which is the point.
const forge = "mar/talos-config"

func codeLoops(t *testing.T) (map[string]model.Proposal, map[model.LoopID]model.Loop) {
	t.Helper()
	ps := map[string]model.Proposal{}
	var list []model.Proposal
	for _, p := range Proposals(Config{Repo: repo, ForgeRepo: forge}) {
		if p.ID == "seed-main-deployable" || p.ID == "seed-lock-age" {
			ps[p.ID] = p
			list = append(list, p)
		}
	}
	if len(ps) != 2 {
		t.Fatalf("code proposals: %d, want 2", len(ps))
	}
	return ps, loops(t, list)
}

func TestCodeProposals(t *testing.T) {
	if slices.ContainsFunc(Proposals(full), func(p model.Proposal) bool { return strings.HasPrefix(p.ID, "seed-main") || p.ID == "seed-lock-age" }) {
		t.Error("code loops offered without a repo")
	}
	ps, ls := codeLoops(t)
	for id, l := range ls {
		if err := l.Validate(); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		if l.Domain != model.Code || l.Sensor.Kind != httpjson.Kind || l.Sensor.Every.D() < 10*time.Minute ||
			l.Sensor.Params["secret"] != "" || l.Sensor.Params["user_agent"] != UserAgent {
			t.Errorf("%s: want domain code, http-json without a secret, our User-Agent, no read more often than 10m: %+v", id, l)
		}
		if !strings.HasSuffix(l.Why, ".") || strings.Count(l.Why, ". ") > 0 || l.Drift.StaleAfter <= 0 {
			t.Errorf("%s: one-sentence why and a stale_after", id)
		}
		if len(l.Grants) != 2 {
			t.Fatalf("%s: grants %+v", id, l.Grants)
		}
		n, a := l.Grants[0], l.Grants[1]
		if n.Effector != effector.Notify || n.Tier != model.Remind || n.Cost[Attention] != 1 || n.Cooldown <= 0 {
			t.Errorf("%s: first grant %+v: want a remind-tier notify costing 1 attention", id, n)
		}
		p := a.Params
		if a.Effector != agent.Kind || a.Tier != model.Propose || a.Cost[Attention] != 1 || a.Cooldown <= 0 ||
			p["repo"] != forge || p["ref"] != "main" || !strings.HasPrefix(p["branch"], "agent/") || p["title"] == "" ||
			p["secret"] != agent.DefaultSecret {
			t.Errorf("%s: agent grant %+v", id, a)
		}
		for _, want := range []string{forge, "pull request", "Do not merge"} {
			if !strings.Contains(p["prompt"], want) {
				t.Errorf("%s: prompt lacks %q", id, want)
			}
		}
	}
	if b := ls["main-deployable"].Band; b.Comfort != 1 || b.Viable != 0 || ls["main-deployable"].Unit != yesNo {
		t.Errorf("main-deployable: 1 is good, low is bad: %+v", b)
	}
	if b := ls["lock-age"].Band; b.Comfort != 30 || b.Viable != 90 || ls["lock-age"].Drift.Kind != model.Linear {
		t.Errorf("lock-age: comfort 30, viable 90, ages a day a day: %+v", ls["lock-age"])
	}
	for id, p := range ps {
		for _, want := range []string{"asks you every time", "first guess", "budgets first", "shadow"} {
			if !strings.Contains(p.Why, want) {
				t.Errorf("%s: card does not say %q", id, want)
			}
		}
		if !slices.ContainsFunc(p.Evidence, func(f model.Fact) bool { return strings.Contains(f.Value, "parent-token") }) {
			t.Errorf("%s: the card does not name the secret the agent needs", id)
		}
	}
	// Approvable on a fresh ledger, budgets first.
	ctx, l, owner := context.Background(), open(t), authz.ForTest(t, "phone")
	if _, err := Install(ctx, l, Config{Repo: repo, ForgeRepo: forge}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"seed-budgets", "seed-main-deployable", "seed-lock-age"} {
		if _, err := l.Decide(ctx, owner, id, "approve", ""); err != nil {
			t.Fatalf("approve %s: %v", id, err)
		}
	}
}

func TestCodeBindings(t *testing.T) {
	_, ls := codeLoops(t)
	for _, tc := range []struct {
		loop    model.LoopID
		fixture string
		path    string
		query   map[string]string
		want    float64
	}{
		{"main-deployable", "github-check-runs-red.json", "/repos/" + repo + "/commits/main/check-runs", map[string]string{"per_page": "100"}, 0},
		// Skipped and in-progress runs are not failures.
		{"main-deployable", "github-check-runs-green.json", "/repos/" + repo + "/commits/main/check-runs", nil, 1},
		// Red is any completed run that is not success, skipped or neutral.
		{"main-deployable", "github-check-runs-timed-out.json", "/repos/" + repo + "/commits/main/check-runs", nil, 0},
		{"main-deployable", "github-check-runs-cancelled.json", "/repos/" + repo + "/commits/main/check-runs", nil, 0},
		// A run still queued has no conclusion yet: not red.
		{"main-deployable", "github-check-runs-in-progress.json", "/repos/" + repo + "/commits/main/check-runs", nil, 1},
		// 2026-11-05 12:00 to now (2026-12-15 12:00).
		{"lock-age", "github-commits-flake-lock.json", "/repos/" + repo + "/commits", map[string]string{"path": "flake.lock", "per_page": "1"}, 40},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join("testdata", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			var got *http.Request
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r
				w.Header().Set("Content-Type", "application/json")
				w.Write(body)
			}))
			defer srv.Close()
			s := &httpjson.Sensor{Now: func() time.Time { return now }}
			v, err := s.Read(context.Background(), retarget(t, ls[tc.loop].Sensor, srv.URL), sec)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if math.Abs(v-tc.want) > 1e-9 {
				t.Errorf("read %v, want %v", v, tc.want)
			}
			if got.URL.Path != tc.path {
				t.Errorf("path %q, want %q", got.URL.Path, tc.path)
			}
			for k, want := range tc.query {
				if q := got.URL.Query().Get(k); q != want {
					t.Errorf("query %s=%q, want %q", k, q, want)
				}
			}
			if a := got.Header.Get("Authorization"); a != "" {
				t.Errorf("Authorization %q: a public repository needs none", a)
			}
			if got.Header.Get("User-Agent") != UserAgent {
				t.Errorf("User-Agent %q, want ours (GitHub refuses none)", got.Header.Get("User-Agent"))
			}
		})
	}
}

// fakeParent is sap's parent actor: POST /api/sessions answers 201.
type fakeParent struct {
	mu     sync.Mutex
	bodies []map[string]string
	auth   []string
}

func (f *fakeParent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var b map[string]string
	json.NewDecoder(r.Body).Decode(&b)
	f.mu.Lock()
	f.bodies = append(f.bodies, b)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	w.Write([]byte(`{"id":"s-1","status":"queued"}`))
}

func (f *fakeParent) seen() ([]map[string]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]string(nil), f.bodies...), append([]string(nil), f.auth...)
}

func TestLockAgeAsksOnceThenOpensASession(t *testing.T) {
	ctx := context.Background()
	clock := now
	at := func() time.Time { return clock }
	l := open(t)
	owner := authz.ForTest(t, "phone")
	if _, err := Install(ctx, l, Config{Repo: repo, ForgeRepo: forge}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"seed-budgets", "seed-lock-age"} {
		if _, err := l.Decide(ctx, owner, id, "approve", ""); err != nil {
			t.Fatalf("approve %s: %v", id, err)
		}
	}
	if _, err := l.Decree(ctx, owner, model.Event{Type: model.EvLoopShadow, Loop: "lock-age", Payload: model.MustPayload(model.Flag{On: false})}); err != nil {
		t.Fatal(err)
	}

	body, err := os.ReadFile(filepath.Join("testdata", "github-commits-flake-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(body) }))
	defer gh.Close()
	parent := &fakeParent{}
	ps := httptest.NewServer(parent)
	defer ps.Close()

	// The loop as approved, pointed at the fake GitHub.
	st, _ := l.State(ctx)
	lock := st.Loops["lock-age"]
	lock.Sensor = retarget(t, lock.Sensor, gh.URL)
	if _, err := l.Decree(ctx, owner, model.Event{Type: model.EvLoopSet, Loop: lock.ID, Payload: model.MustPayload(lock)}); err != nil {
		t.Fatal(err)
	}

	hj := &httpjson.Sensor{Now: at}
	ss := self.New(l, time.UTC)
	ss.Now = at
	eng := engine.New(engine.Options{
		Store:     l,
		Sensors:   sensor.Registry{httpjson.Kind: hj, self.Kind: ss},
		Effectors: effector.Registry{effector.Notify: &countNotify{}, agent.Kind: agent.New(ps.URL, "http://agents.example")},
		Secrets:   secrets{agent.DefaultSecret: "tok-parent", SecretOpenRouter: "tok-openrouter"},
	})
	tick := func(d time.Duration) {
		t.Helper()
		clock = now.Add(d)
		if _, err := eng.Tick(ctx, clock); err != nil {
			t.Fatalf("tick at %s: %v", d, err)
		}
	}
	for i := range 3 {
		tick(time.Duration(i) * time.Minute)
	}
	st, _ = l.State(ctx)
	var ask []model.Proposal
	for _, p := range st.Proposals {
		if p.Kind == "act-once" && p.Loop == "lock-age" {
			ask = append(ask, p)
		}
	}
	if bodies, _ := parent.seen(); len(ask) != 1 || len(bodies) != 0 {
		t.Fatalf("questions %d, sessions %d before approval; want 1 and 0", len(ask), len(bodies))
	}
	if _, err := l.Decide(ctx, owner, ask[0].ID, "approve", ""); err != nil {
		t.Fatal(err)
	}
	tick(3 * time.Minute)
	tick(4 * time.Minute)
	bodies, auth := parent.seen()
	if len(bodies) != 1 {
		t.Fatalf("sessions %d, want 1", len(bodies))
	}
	b := bodies[0]
	if b["repo"] != forge || b["ref"] != "main" || b["branch"] != "agent/update-flake-lock" || auth[0] != "Bearer tok-parent" {
		t.Errorf("session %+v (auth %q)", b, auth[0])
	}
	// The value, not the record: the age is in, the commit is not.
	if !strings.Contains(b["prompt"], "last updated 40.00") || strings.Contains(b["prompt"], "flake.lock: update nixpkgs") ||
		strings.Contains(b["prompt"], "owner@example.invalid") {
		t.Errorf("prompt %q", b["prompt"])
	}
}

// The sensors read GitHub under GitHub's name; the agent is sent to the
// forge under the forge's name. One name for both sent the first real
// session to a repository that does not exist (2026-12-16).
func TestCodeLoopsNameTheRepoTwice(t *testing.T) {
	if len(Proposals(Config{Repo: repo})) != len(Proposals(Config{})) {
		t.Error("the code loops must not be offered without the forge's name")
	}
	seen := 0
	for _, p := range Proposals(Config{Repo: repo, ForgeRepo: forge}) {
		if p.ID != "seed-main-deployable" && p.ID != "seed-lock-age" {
			continue
		}
		var l model.Loop
		if err := json.Unmarshal(p.Effect[0].Payload, &l); err != nil {
			t.Fatal(err)
		}
		if u := l.Sensor.Params["url"]; !strings.Contains(u, "/repos/"+repo+"/") {
			t.Errorf("%s: the sensor must read GitHub's %s: %s", l.ID, repo, u)
		}
		for _, g := range l.Grants {
			if g.Effector != agent.Kind {
				continue
			}
			seen++
			if g.Params["repo"] != forge {
				t.Errorf("%s: the agent must be sent to %s, not %q", l.ID, forge, g.Params["repo"])
			}
			if strings.Contains(g.Params["prompt"], repo) {
				t.Errorf("%s: the prompt names GitHub's %s; the agent works on the forge", l.ID, repo)
			}
		}
	}
	if seen != 2 {
		t.Errorf("%d agent grants checked, want 2", seen)
	}
}
