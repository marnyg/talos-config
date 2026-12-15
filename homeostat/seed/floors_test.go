// Tests for the floors loop: offered only with the owner's entity id,
// its binding against a fixture of Home Assistant's real history shape
// (testdata/ha-history-vacuum.json, invented times), and the whole
// story on the real engine, ledger, sensor and effector — one act-once
// question for the vacuum, and Home Assistant called only after a human
// approved it (invariants 2, 4, 9).
package seed

import (
	"context"
	"encoding/json"
	"io"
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
	"github.com/marnyg/talos-config/homeostat/effector/ha"
	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
	"github.com/marnyg/talos-config/homeostat/sensor/hasince"
	"github.com/marnyg/talos-config/homeostat/sensor/self"
)

const vacuum = "vacuum.robot"

func floorsLoop(t *testing.T) (model.Proposal, model.Loop) {
	t.Helper()
	i := slices.IndexFunc(Proposals(Config{Vacuum: vacuum}), func(p model.Proposal) bool { return p.ID == "seed-floors" })
	if i < 0 {
		t.Fatal("seed-floors not offered with a vacuum")
	}
	p := Proposals(Config{Vacuum: vacuum})[i]
	return p, loops(t, []model.Proposal{p})["floors"]
}

func TestFloorsProposal(t *testing.T) {
	if slices.ContainsFunc(Proposals(full), func(p model.Proposal) bool { return p.ID == "seed-floors" }) {
		t.Error("floors offered without a vacuum: the entity id is the owner's, never a guess")
	}
	p, l := floorsLoop(t)
	if err := l.Validate(); err != nil {
		t.Fatal(err)
	}
	if l.Shadow || !strings.HasSuffix(l.Why, ".") || strings.Count(l.Why, ". ") > 0 || l.Unit != "hours" {
		t.Errorf("loop %+v: one-sentence why, hours, not carrying shadow", l)
	}
	for _, want := range []string{"asks you every time", "raise its tier", "first guess", "budgets first", "shadow"} {
		if !strings.Contains(p.Why, want) {
			t.Errorf("card Why does not say %q: %s", want, p.Why)
		}
	}
	if l.Sensor.Kind != hasince.Kind || l.Sensor.Params["entity_id"] != vacuum || l.Sensor.Params["secret"] != SecretHA {
		t.Errorf("sensor %+v", l.Sensor)
	}
	if len(l.Grants) != 2 {
		t.Fatalf("grants %+v", l.Grants)
	}
	n, v := l.Grants[0], l.Grants[1]
	if n.Effector != effector.Notify || n.Tier != model.Remind || n.Cost[Attention] != 1 || n.Cooldown <= 0 {
		t.Errorf("grant 0 %+v: want a remind-tier notify", n)
	}
	if v.Effector != ha.Kind || v.Tier != model.Propose || v.Cost[Attention] != 1 || v.Cooldown <= 0 {
		t.Errorf("grant 1 %+v: want ha-service at propose", v)
	}
	if v.Params["domain"] != "vacuum" || v.Params["service"] != "start" || v.Params["entity_id"] != vacuum {
		t.Errorf("grant 1 params %v", v.Params)
	}
	if _, err := ha.Check(v.Params); err != nil {
		t.Errorf("the kind refuses the seed's own grant: %v", err)
	}
	var shown []string
	for _, f := range p.Evidence {
		shown = append(shown, f.Label+" "+f.Value)
	}
	all := strings.Join(shown, "\n")
	for _, want := range []string{"history of " + vacuum, "start the vacuum", "asking you each time"} {
		if !strings.Contains(all, want) {
			t.Errorf("evidence does not say %q:\n%s", want, all)
		}
	}
}

// fakeHA serves the history fixture and counts service calls.
type fakeHA struct {
	mu       sync.Mutex
	history  []byte
	gets     []*http.Request
	services []string // "path body authorization"
}

func (f *fakeHA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/history/period/"):
		f.gets = append(f.gets, r)
		w.Header().Set("Content-Type", "application/json")
		w.Write(f.history)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/services/"):
		b, _ := io.ReadAll(r.Body)
		f.services = append(f.services, r.URL.Path+" "+string(b)+" "+r.Header.Get("Authorization"))
		w.Write([]byte(`[]`))
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeHA) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.services)
}

func newFakeHA(t *testing.T) (*fakeHA, *httptest.Server) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "ha-history-vacuum.json"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeHA{history: body}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

var haSec = secrets{SecretHA: "tok-ha"}

func TestFloorsBinding(t *testing.T) {
	_, l := floorsLoop(t)
	f, srv := newFakeHA(t)
	s := hasince.New(srv.URL)
	s.Now = func() time.Time { return now }
	v, err := s.Read(context.Background(), l.Sensor, haSec)
	if err != nil {
		t.Fatal(err)
	}
	// The last run that lasted 10 minutes ended when it turned to
	// return on the 13th at 10:00 — a pause split it, the 3-minute run
	// on the 14th was cancelled, and neither the restart nor the error
	// since cleaned anything.
	if math.Abs(v-50) > 1e-9 {
		t.Errorf("read %v, want 50", v)
	}
	if len(f.gets) != 1 {
		t.Fatalf("%d requests", len(f.gets))
	}
	r := f.gets[0]
	if r.URL.Path != "/api/history/period/2026-12-05T12:00:00Z" || r.URL.Query().Get("filter_entity_id") != vacuum {
		t.Errorf("request %s?%s", r.URL.Path, r.URL.RawQuery)
	}
	if a := r.Header.Get("Authorization"); a != "Bearer tok-ha" {
		t.Errorf("Authorization %q", a)
	}
}

// countNotify stands in for ntfy: it only informs.
type countNotify struct{ n int }

func (*countNotify) Actuates() bool { return false }
func (c *countNotify) Do(context.Context, effector.Request, model.Secrets) (effector.Result, error) {
	c.n++
	return effector.Result{}, nil
}

func TestFloorsEngineAsksOnceThenStartsTheVacuum(t *testing.T) {
	ctx := context.Background()
	clock := now
	at := func() time.Time { return clock }
	l := open(t) // the ledger's clock is now; the tick's is passed in
	owner := authz.ForTest(t, "phone")
	if _, err := Install(ctx, l, Config{Vacuum: vacuum}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"seed-budgets", "seed-floors"} {
		if _, err := l.Decide(ctx, owner, id, "approve", ""); err != nil {
			t.Fatalf("approve %s: %v", id, err)
		}
	}
	if _, err := l.Decree(ctx, owner, model.Event{Type: model.EvLoopShadow, Loop: "floors", Payload: model.MustPayload(model.Flag{On: false})}); err != nil {
		t.Fatal(err)
	}

	f, srv := newFakeHA(t)
	hs := hasince.New(srv.URL)
	hs.Now = at
	ss := self.New(l, time.UTC)
	ss.Now = at
	notify := &countNotify{}
	eng := engine.New(engine.Options{
		Store: l,
		// tokens' http-json is not registered: that loop fails, not the tick.
		Sensors:   sensor.Registry{hasince.Kind: hs, self.Kind: ss},
		Effectors: effector.Registry{effector.Notify: notify, ha.Kind: ha.New(srv.URL)},
		Secrets:   haSec,
	})
	tick := func(d time.Duration) engine.Report {
		t.Helper()
		clock = now.Add(d)
		rep, err := eng.Tick(ctx, clock)
		if err != nil {
			t.Fatalf("tick at %s: %v", d, err)
		}
		return rep
	}
	actOnce := func() []model.Proposal {
		st, _ := l.State(ctx)
		var out []model.Proposal
		for _, p := range st.Proposals {
			if p.Kind == "act-once" && p.Loop == "floors" {
				out = append(out, p)
			}
		}
		return out
	}

	// 50 h since the floors were cleaned: out of band. The reminder goes
	// first (one act per loop per tick), then the vacuum's question.
	for i := range 4 {
		tick(time.Duration(i) * time.Minute)
	}
	if notify.n != 1 {
		t.Errorf("reminders %d, want 1", notify.n)
	}
	ps := actOnce()
	if len(ps) != 1 {
		t.Fatalf("act-once proposals %d, want 1", len(ps))
	}
	if n := len(f.calls()); n != 0 {
		t.Fatalf("Home Assistant called %d times before any approval", n)
	}
	var once model.ActOnce
	if len(ps[0].Effect) != 1 || json.Unmarshal(ps[0].Effect[0].Payload, &once) != nil || once.Grant != 1 {
		t.Fatalf("proposal %+v: want one act of grant 1", ps[0])
	}

	if _, err := l.Decide(ctx, owner, ps[0].ID, "approve", ""); err != nil {
		t.Fatal(err)
	}
	rep := tick(4 * time.Minute)
	want := []string{"/api/services/vacuum/start " + `{"entity_id":"vacuum.robot"}` + " Bearer tok-ha"}
	if got := f.calls(); !slices.Equal(got, want) {
		t.Fatalf("service calls %q, want %q", got, want)
	}
	if len(rep.Acts) != 1 || rep.Acts[0].Effector != ha.Kind || rep.Acts[0].Err != "" || rep.Acts[0].Shadow {
		t.Errorf("acts %+v", rep.Acts)
	}
	// Approved once is once.
	tick(5 * time.Minute)
	tick(6 * time.Minute)
	if n := len(f.calls()); n != 1 || len(actOnce()) != 1 {
		t.Errorf("after: %d service calls, %d proposals; want 1 and 1", n, len(actOnce()))
	}
}
