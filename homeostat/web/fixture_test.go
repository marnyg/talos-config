// A seeded ledger with one loop in each state the pages must tell
// apart, a fake verifier, and request helpers.
package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/effector/ntfy"
	"github.com/marnyg/talos-config/homeostat/effector/task"
	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/ledger"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
	"github.com/marnyg/talos-config/homeostat/sensor/httpjson"
	"github.com/marnyg/talos-config/homeostat/sensor/prom"
	"github.com/marnyg/talos-config/homeostat/sensor/self"
)

var t0 = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// verifier: X-Test-Who names the person; "outsider" is verified but
// not in the group; no header is nobody.
type verifier struct{ t testing.TB }

func (v verifier) Verify(r *http.Request) (authz.Human, error) {
	switch who := r.Header.Get("X-Test-Who"); who {
	case "":
		return authz.Human{}, authz.ErrNotHuman
	case "outsider":
		return authz.Human{}, authz.ErrForbidden
	case "down":
		return authz.Human{}, errors.New("authz: the identity bridge did not answer")
	default:
		return authz.ForTest(v.t, who), nil
	}
}

type secrets []string

func (s secrets) Names() []string { return s }

type fixture struct {
	t   *testing.T
	led *ledger.Ledger
	mux *http.ServeMux
	now time.Time
}

func band(c, v float64) *model.Band { return &model.Band{Comfort: c, Viable: v} }

func selfReport() model.SensorBinding { return model.SensorBinding{Kind: "self-report"} }

var remind = []model.Grant{{Effector: "notify", Tier: model.Remind, Cooldown: model.Duration(24 * time.Hour)}}

// newFixture seeds:
//
//	laundry  in band (self-report, linear)    dishes  out
//	disk     breach (prometheus, secret)      haircut shadow, out
//	floors   paused                           car     dormant (activate on snow)
//	snow     signal                           backup  sensor failing
//	tokens   budget                           bank    never observed
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, now: t0}
	led, err := ledger.OpenMemory(ledger.WithNow(func() time.Time { return f.now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { led.Close() })
	f.led = led
	ctx := context.Background()
	owner := authz.ForTest(t, "laptop")
	loops := []model.Loop{
		{ID: "snow", Domain: model.Household, Title: "Snow forecast", Sensor: model.SensorBinding{Kind: "http-json"}},
		{ID: "laundry", Domain: model.Household, Title: "Laundry", Why: "Clean clothes.", Unit: "days", Sensor: selfReport(),
			Drift: model.Drift{Kind: model.Linear, Rate: 1}, Band: band(7, 14), Grants: remind},
		{ID: "dishes", Domain: model.Household, Title: "Dishes", Sensor: selfReport(), Band: band(1, 3), Grants: remind},
		{ID: "disk", Domain: model.Cluster, Title: "Disk used", Unit: "%",
			Sensor: model.SensorBinding{Kind: "prometheus", Params: map[string]string{"secret": "prom-token", "query": "disk"}, Every: model.Duration(time.Hour)},
			Band:   band(80, 95), Grants: remind},
		{ID: "haircut", Domain: model.Household, Title: "Haircut", Unit: "days", Sensor: selfReport(),
			Drift: model.Drift{Kind: model.Linear, Rate: 1}, Band: band(30, 45), Grants: remind},
		{ID: "floors", Domain: model.Household, Title: "Floors", Sensor: selfReport(), Band: band(1, 2), Grants: remind},
		{ID: "car", Domain: model.Household, Title: "Car parked for snow", Sensor: selfReport(), Band: band(0.5, 1),
			Context: []model.ContextRule{{When: model.Condition{Loop: "snow", Op: ">", Value: 0}, Effect: model.Activate}}, Grants: remind},
		{ID: "backup", Domain: model.Cluster, Title: "Backup age", Unit: "h",
			Sensor: model.SensorBinding{Kind: "prometheus", Every: model.Duration(time.Hour)}, Band: band(24, 48), Grants: remind},
		{ID: "tokens", Domain: model.Self, Title: "Token spend", Unit: "USD", Budget: true, Sensor: model.SensorBinding{Kind: "internal"}, Band: band(5, 10)},
		{ID: "bank", Domain: model.Cluster, Title: "Bank login", Sensor: model.SensorBinding{Kind: "http-json"}, Band: band(7, 2), Grants: remind},
	}
	var evs []model.Event
	for _, l := range loops {
		evs = append(evs, model.Event{Type: model.EvLoopSet, Loop: l.ID, Payload: model.MustPayload(l)})
	}
	for _, id := range []model.LoopID{"laundry", "dishes", "disk", "floors", "car", "backup", "tokens", "bank"} {
		evs = append(evs, model.Event{Type: model.EvLoopShadow, Loop: id, Payload: model.MustPayload(model.Flag{On: false})})
	}
	evs = append(evs, model.Event{Type: model.EvLoopPaused, Loop: "floors", Payload: model.MustPayload(model.Flag{On: true})})
	evs = append(evs, model.Event{Type: model.EvValueStated, Payload: model.MustPayload(model.Text{Text: "Sleep before chores."})})
	if _, err := led.Decree(ctx, owner, evs...); err != nil {
		t.Fatal(err)
	}
	obs := []model.Observation{
		{Loop: "snow", At: t0.Add(-time.Hour), Value: 0, Source: "http-json"},
		{Loop: "laundry", At: t0.Add(-48 * time.Hour), Value: 0, Source: "self-report", Reset: true},
		{Loop: "dishes", At: t0.Add(-time.Hour), Value: 2, Source: "self-report"},
		{Loop: "disk", At: t0.Add(-10 * time.Minute), Value: 97, Source: "prometheus"},
		{Loop: "haircut", At: t0.Add(-40 * 24 * time.Hour), Value: 0, Source: "self-report", Reset: true},
		{Loop: "floors", At: t0.Add(-time.Hour), Value: 3, Source: "self-report"},
		{Loop: "car", At: t0.Add(-time.Hour), Value: 1, Source: "self-report"},
		{Loop: "backup", At: t0.Add(-3 * time.Hour), Value: 10, Source: "prometheus"},
		{Loop: "tokens", At: t0.Add(-time.Hour), Value: 1, Source: "internal"},
	}
	for _, o := range obs {
		if err := led.Observe(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := led.Append(ctx, model.Event{Type: model.EvSensorFailed, Loop: "backup", Actor: model.System("engine"),
		Payload: model.MustPayload(model.Text{Text: "prometheus: connection refused"})}); err != nil {
		t.Fatal(err)
	}
	if _, err := led.Append(ctx, model.Event{Type: model.EvMetered, Actor: model.System("llm"),
		Payload: model.MustPayload(model.Metered{Model: "deepseek/x", Role: "simple", In: 100, Out: 20, USD: 0.0012})}); err != nil {
		t.Fatal(err)
	}
	w := New(Options{
		Engine:   engine.New(engine.Options{Store: led}),
		Store:    led,
		Verifier: verifier{t},
		Secrets:  secrets{"prom-token", "openrouter"},
		Kinds: Kinds{Sensors: []model.KindDoc{httpjson.Doc, self.Doc, prom.Doc, sensor.SelfReportDoc},
			Effectors: []model.KindDoc{ntfy.Doc, task.Doc}},
		Now: func() time.Time { return f.now },
	})
	f.mux = http.NewServeMux()
	w.Mount(f.mux)
	return f
}

// propose appends a proposal the way the engine or a model would.
func (f *fixture) propose(p model.Proposal) {
	f.t.Helper()
	if _, err := f.led.Append(context.Background(), model.Event{Type: model.EvProposed, Loop: p.Loop, Actor: model.System("engine"), Payload: model.MustPayload(p)}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) state() model.State {
	f.t.Helper()
	st, err := f.led.State(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return st
}

func (f *fixture) get(path string) (int, string) {
	f.t.Helper()
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://homeostat.gw.mesh.internal"+path, nil))
	return rec.Code, rec.Body.String()
}

type post struct {
	path    string
	form    url.Values
	who     string
	origin  string
	site    string
	htmx    bool
	headers map[string]string
}

func (f *fixture) post(p post) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://homeostat.gw.mesh.internal"+p.path, strings.NewReader(p.form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if p.who != "" {
		r.Header.Set("X-Test-Who", p.who)
	}
	if p.origin != "" {
		r.Header.Set("Origin", p.origin)
	}
	if p.site != "" {
		r.Header.Set("Sec-Fetch-Site", p.site)
	}
	if p.htmx {
		r.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, r)
	return rec
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
