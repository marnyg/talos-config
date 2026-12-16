// Tests for the http-json kind: the path language against hand-made
// fixtures of every first-loop shape, the canary test for invariant 6,
// and where a bearer may and may not go (invariant 4).
package httpjson

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
)

var _ sensor.Sensor = (*Sensor)(nil)

var now = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

type secrets map[string]string

func (s secrets) Secret(name string) (string, error) {
	if v, ok := s[name]; ok {
		return v, nil
	}
	return "", fmt.Errorf("secret %q: not mounted", name)
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// serve answers every request with body and status, and records the
// Authorization and User-Agent headers it saw.
type served struct {
	*httptest.Server
	mu   sync.Mutex
	hits int
	auth string
	ua   string
}

func serve(t *testing.T, status int, body []byte) *served {
	t.Helper()
	s := &served{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits++
		s.auth = r.Header.Get("Authorization")
		s.ua = r.Header.Get("User-Agent")
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write(body)
	}))
	t.Cleanup(s.Close)
	return s
}

func read(t *testing.T, url string, params map[string]string, sec model.Secrets) (float64, error) {
	t.Helper()
	p := map[string]string{"url": url}
	for k, v := range params {
		p[k] = v
	}
	s := &Sensor{Now: func() time.Time { return now }}
	return s.Read(context.Background(), model.SensorBinding{Kind: Kind, Params: p}, sec)
}

func TestPaths(t *testing.T) {
	type P = map[string]string
	cases := []struct {
		fixture string
		params  P
		want    float64
	}{
		// OpenRouter key: tokens budget.
		// OpenRouter key (the real shape: no limit set): tokens budget.
		{"openrouter-key.json", P{"path": "data.usage"}, 338.69},
		{"openrouter-key.json", P{"path": "data.usage_daily"}, 0.75},
		{"openrouter-key.json", P{"path": "data.usage_weekly", "scale": "0.5"}, 2.06},
		{"openrouter-key.json", P{"path": "data.is_free_tier", "as": "bool"}, 0},
		{"openrouter-key.json", P{"path": "data.rate_limit.requests"}, -1},
		// finance-read status: bank-login.
		{"finance-status.json", P{"path": "login_days_left"}, 212},
		{"finance-status.json", P{"path": "needs_login", "as": "bool"}, 0},
		{"finance-status.json", P{"path": "last_sync", "as": "age_hours"}, 6},
		// finance-read balances (one row per account per day): cash-buffer.
		{"finance-balances.json", P{"path": "*.balance", "reduce": "sum"}, 88225.95},
		{"finance-balances.json", P{"path": "*.balance", "reduce": "avg"}, 14704.325},
		{"finance-balances.json", P{"path": "*.balance", "reduce": "min"}, 5310.9},
		{"finance-balances.json", P{"path": "*.balance", "reduce": "max"}, 26000},
		{"finance-balances.json", P{"path": "*.balance", "reduce": "last"}, 18250.5},
		{"finance-balances.json", P{"path": "*.balance"}, 8120.4},
		{"finance-balances.json", P{"path": "*.balance", "limit": "2", "reduce": "sum"}, 34120.4},
		{"finance-balances.json", P{"path": "*.balance", "reduce": "sum", "scale": "0.001"}, 88.22595},
		{"finance-balances.json", P{"path": "[account=Buffer].balance"}, 26000},
		{"finance-balances.json", P{"path": "[account=Buffer].balance", "reduce": "last"}, 18250.5},
		{"finance-balances.json", P{"path": "*.[account=Buffer].balance"}, 26000},
		{"finance-balances.json", P{"path": "[balance=24500].balance"}, 24500},
		{"finance-balances.json", P{"path": "[balance=2.45e4].balance"}, 24500},
		{"finance-balances.json", P{"path": "[t=1797141600000]", "reduce": "count"}, 2},
		{"finance-balances.json", P{"path": "[account=Buffer]", "reduce": "count"}, 3},
		{"finance-balances.json", P{"path": "*", "reduce": "count"}, 6},
		{"finance-balances.json", P{"path": "0.balance"}, 8120.4},
		{"finance-balances.json", P{"path": "-1.balance"}, 18250.5},
		{"finance-balances.json", P{"path": "[account=Brukskonto].available", "reduce": "min"}, 5310.9},
		{"finance-balances.json", P{"path": "[account=nobody].balance", "reduce": "count"}, 0},
		// [k!=v] keeps what [k=v] drops, an absent member included; filters chain.
		{"finance-balances.json", P{"path": "[account!=Buffer].balance", "reduce": "count"}, 3},
		{"finance-balances.json", P{"path": "[account=Brukskonto][available!=5900].balance", "reduce": "sum"}, 13431.3},
		{"finance-balances.json", P{"path": "*.[account!=Buffer][balance!=8120.4]", "reduce": "count"}, 2},
		{"finance-balances.json", P{"path": "[available!=null]", "reduce": "count"}, 5},
		{"finance-balances.json", P{"path": "[nothing!=x]", "reduce": "count"}, 6},
		{"finance-balances.json", P{"path": "[account=Buffer][account!=Buffer]", "reduce": "count"}, 0},
		{"finance-balances.json", P{"path": "[account=nobody].balance", "empty": "-1"}, -1},
		// tail keeps the last N matches; limit the first N.
		{"finance-balances.json", P{"path": "*.balance", "tail": "2", "reduce": "sum"}, 23561.4},
		{"finance-balances.json", P{"path": "[account=Buffer].balance", "tail": "1"}, 18250.5},
		{"finance-balances.json", P{"path": "[account=Brukskonto].balance", "tail": "2", "reduce": "avg"}, 5677.525},
		{"finance-balances.json", P{"path": "[account=Brukskonto].balance", "tail": "7", "reduce": "count"}, 3},
		// met.no: snow-forecast (min of the next 24 hours).
		{"metno-forecast.json", P{"path": "properties.timeseries.*.data.instant.details.air_temperature", "limit": "24", "reduce": "min"}, -3.4},
		{"metno-forecast.json", P{"path": "properties.timeseries.*.data.instant.details.air_temperature", "reduce": "min"}, -9.1},
		{"metno-forecast.json", P{"path": "properties.timeseries.*.data.instant.details.air_temperature", "reduce": "last"}, -6.6},
		{"metno-forecast.json", P{"path": "properties.timeseries", "reduce": "count"}, 1},
		{"metno-forecast.json", P{"path": "properties.timeseries.*", "reduce": "count"}, 30},
		{"metno-forecast.json", P{"path": "properties.timeseries.*.data.next_1_hours.summary.symbol_code", "limit": "24", "as": "equals:snow", "reduce": "max"}, 1},
		{"metno-forecast.json", P{"path": "properties.timeseries.0.data.instant.details.air_temperature"}, -1},
		{"metno-forecast.json", P{"path": "properties.meta.updated_at", "as": "age_hours"}, 6.8},
		// Home Assistant: floors.
		{"ha-vacuum.json", P{"path": "state", "as": "equals:cleaning"}, 0},
		{"ha-vacuum.json", P{"path": "state", "as": "equals:docked"}, 1},
		{"ha-vacuum.json", P{"path": "last_changed", "as": "age_hours"}, 5.5},
		{"ha-vacuum.json", P{"path": "last_changed", "as": "age_days"}, 5.5 / 24},
		{"ha-vacuum.json", P{"path": "last_reset_unix", "as": "age_hours"}, 12},
		{"ha-vacuum.json", P{"path": "attributes.battery_level"}, 100},
		{"ha-vacuum.json", P{"path": "attributes.battery_level", "as": "equals:100"}, 1},
		{"ha-sensor.json", P{"path": "state"}, 21.5},
	}
	files := map[string]*served{}
	for _, c := range cases {
		if files[c.fixture] == nil {
			files[c.fixture] = serve(t, 200, fixture(t, c.fixture))
		}
	}
	for _, c := range cases {
		s := files[c.fixture]
		t.Run(c.fixture+" "+fmt.Sprint(c.params), func(t *testing.T) {
			got, err := read(t, s.URL, c.params, nil)
			if err != nil {
				t.Fatalf("err %v", err)
			}
			if math.Abs(got-c.want) > 1e-9 {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	type P = map[string]string
	s := serve(t, 200, fixture(t, "openrouter-key.json"))
	cases := []struct {
		params P
		want   string
	}{
		{P{"path": "data.usage.x"}, "no match"},
		{P{"path": "data.missing"}, "no match"},
		{P{"path": "data.label"}, "a string that is not a number"},
		{P{"path": "data.rate_limit"}, "an object, not a number"},
		{P{"path": "data.label", "as": "bool"}, "not a bool"},
		{P{"path": "data.label", "as": "age_hours"}, "not RFC 3339"},
		{P{"path": "data", "as": "equals:x"}, "not a scalar"},
		{P{"path": "data.usage", "as": "percent"}, `as "percent"`},
		{P{"path": "data.usage", "reduce": "median"}, `reduce "median"`},
		{P{"path": "data.usage", "limit": "0"}, `limit "0"`},
		{P{"path": "data.usage", "tail": "-1"}, `tail "-1"`},
		{P{"path": "data.usage", "limit": "1", "tail": "1"}, "limit and tail: choose one"},
		{P{"path": "data.limit"}, "null, not a number"},
		{P{"path": "data.limit_remaining", "reduce": "max"}, "null, not a number"},
		{P{"path": "data.usage", "scale": "x"}, `scale "x"`},
		{P{"path": "data.usage", "empty": "none"}, `empty "none"`},
		{P{"path": "data..usage"}, "segment 2: empty"},
		{P{"path": "[usage]"}, "want [key=value]"},
		{P{"path": "[!=x]"}, "want [key=value]"},
		{P{"path": "data[a=1]b[c=2]"}, "want [key=value]"},
		{P{"path": "data=usage"}, "stray"},
	}
	for _, c := range cases {
		t.Run(fmt.Sprint(c.params), func(t *testing.T) {
			_, err := read(t, s.URL, c.params, nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want it to contain %q", err, c.want)
			}
			if !strings.HasPrefix(err.Error(), Kind+": ") {
				t.Fatalf("err %v does not name the kind", err)
			}
		})
	}
	if _, err := read(t, s.URL, P{"path": "data.missing"}, nil); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("path miss: %v, want ErrNoMatch", err)
	}
	for _, u := range []string{"", "ftp://example.org/x", "://"} {
		if _, err := read(t, u, P{"path": "x"}, nil); err == nil {
			t.Fatalf("url %q: no error", u)
		}
	}
}

// Invariant 6: the payload is never quoted — not in an error, not in a
// log line — whatever goes wrong.
func TestCanaryNeverLeaks(t *testing.T) {
	const canary = "CANARY-5ec7e7"
	var logs bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	type P = map[string]string
	good := serve(t, 200, fixture(t, "canary.json"))
	cases := []struct {
		name   string
		srv    *served
		params P
	}{
		{"path miss", good, P{"path": "nested.nope"}},
		{"filter miss", good, P{"path": "accounts.[account=x].balance"}},
		{"string as number", good, P{"path": "secret_field"}},
		{"string as bool", good, P{"path": "secret_field", "as": "bool"}},
		{"string as age", good, P{"path": "when", "as": "age_days"}},
		{"array element as number", good, P{"path": "accounts.*.balance", "reduce": "sum"}},
		{"object as number", good, P{"path": "nested"}},
		{"object as equals", good, P{"path": "nested", "as": "equals:x"}},
		{"invalid json", serve(t, 200, fixture(t, "canary-invalid.json")), P{"path": "value"}},
		{"server error", serve(t, 500, fixture(t, "canary.json")), P{"path": "x"}},
		{"not found", serve(t, 404, []byte(canary)), P{"path": "x"}},
		{"plain text", serve(t, 200, []byte(canary+" is not json")), P{"path": "x"}},
		{"too big", serve(t, 200, bytes.Repeat([]byte(canary), MaxBody/len(canary)+1)), P{"path": "x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := read(t, c.srv.URL, c.params, nil)
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), canary) {
				t.Fatalf("error quotes the payload: %v", err)
			}
		})
	}
	if strings.Contains(logs.String(), canary) {
		t.Fatalf("a log line quotes the payload: %s", logs.String())
	}
	// And the canary did reach us: the cases above exercised a body.
	if v, err := read(t, good.URL, P{"path": "accounts", "reduce": "count"}, nil); err != nil || v != 1 {
		t.Fatalf("sanity: %v %v", v, err)
	}
}

func TestBearerOnlyWithSecret(t *testing.T) {
	body := fixture(t, "openrouter-key.json")
	sec := secrets{"openrouter-key": "tok-123"}
	p := map[string]string{"path": "data.usage", "user_agent": "homeostat/1 owner@example.org"}

	s := serve(t, 200, body)
	if _, err := read(t, s.URL, p, sec); err != nil {
		t.Fatal(err)
	}
	if s.auth != "" {
		t.Fatalf("no secret in binding, yet Authorization %q", s.auth)
	}
	if s.ua != p["user_agent"] {
		t.Fatalf("User-Agent %q", s.ua)
	}

	p["secret"] = "openrouter-key"
	if _, err := read(t, s.URL, p, sec); err != nil {
		t.Fatal(err)
	}
	if s.auth != "Bearer tok-123" {
		t.Fatalf("Authorization %q", s.auth)
	}

	p["secret"] = "not-mounted"
	if _, err := read(t, s.URL, p, sec); err == nil || !strings.Contains(err.Error(), "not mounted") {
		t.Fatalf("unmounted secret: %v", err)
	}
	if _, err := read(t, s.URL, p, nil); err == nil {
		t.Fatal("secret with no Secrets: no error")
	}
}

func TestRedirects(t *testing.T) {
	body := fixture(t, "openrouter-key.json")
	sec := secrets{"k": "tok-123"}
	elsewhere := serve(t, 200, body)
	var mux http.ServeMux
	mux.Handle("/away", http.RedirectHandler(elsewhere.URL+"/x", http.StatusFound))
	mux.Handle("/home", http.RedirectHandler("/final", http.StatusFound))
	mux.HandleFunc("/final", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write(body)
	})
	origin := httptest.NewServer(&mux)
	defer origin.Close()

	// With a bearer, a redirect to another host is refused before any
	// request reaches it.
	_, err := read(t, origin.URL+"/away", map[string]string{"path": "data.usage", "secret": "k"}, sec)
	if err == nil || !strings.Contains(err.Error(), "another host") {
		t.Fatalf("cross-host redirect with bearer: %v", err)
	}
	if elsewhere.hits != 0 {
		t.Fatalf("the other host was asked %d times", elsewhere.hits)
	}

	// Without one, it is followed.
	if v, err := read(t, origin.URL+"/away", map[string]string{"path": "data.usage"}, nil); err != nil || v != 338.69 {
		t.Fatalf("cross-host redirect without bearer: %v %v", v, err)
	}
	if elsewhere.auth != "" {
		t.Fatalf("Authorization %q reached the other host", elsewhere.auth)
	}

	// A same-host redirect keeps the bearer.
	if v, err := read(t, origin.URL+"/home", map[string]string{"path": "data.usage", "secret": "k"}, sec); err != nil || v != 338.69 {
		t.Fatalf("same-host redirect: %v %v", v, err)
	}
}

func TestReduce(t *testing.T) {
	xs := []float64{3, 1, 2}
	for how, want := range map[string]float64{"": 3, "first": 3, "last": 2, "min": 1, "max": 3, "sum": 6, "avg": 2, "count": 3} {
		if got, err := Reduce(how, xs); err != nil || got != want {
			t.Errorf("%q: %v %v, want %v", how, got, err, want)
		}
	}
	if got, err := Reduce("count", nil); err != nil || got != 0 {
		t.Errorf("count of nothing: %v %v", got, err)
	}
	if _, err := Reduce("sum", nil); !errors.Is(err, ErrNoMatch) {
		t.Errorf("sum of nothing: %v", err)
	}
	if _, err := Reduce("median", xs); err == nil {
		t.Error("median: no error")
	}
}

// minus: a variable an API gives only as two parts of one document.
func TestMinus(t *testing.T) {
	type P = map[string]string
	credits := serve(t, 200, fixture(t, "openrouter-credits.json"))
	balances := serve(t, 200, fixture(t, "finance-balances.json"))
	cases := []struct {
		srv    *served
		params P
		want   float64
	}{
		{credits, P{"path": "data.total_credits", "minus": "data.total_usage"}, 37.75},
		// Subtracted before scale: (50 - 12.25) * 100.
		{credits, P{"path": "data.total_credits", "minus": "data.total_usage", "scale": "100"}, 3775},
		{credits, P{"path": "data.total_usage", "minus": "data.total_credits"}, -37.75},
		// The same reduce and limit apply to both sides.
		{balances, P{"path": "*.balance", "minus": "[account=Buffer].balance", "reduce": "sum"}, 19475.45},
		{balances, P{"path": "*.balance", "minus": "*.balance", "limit": "1", "reduce": "sum"}, 0},
		{balances, P{"path": "*", "minus": "[account=Buffer]", "reduce": "count"}, 3},
		// A miss of path with empty set is the empty value; minus is not read.
		{balances, P{"path": "[account=nobody].balance", "minus": "[account=nobody].balance", "empty": "7"}, 7},
	}
	for _, c := range cases {
		t.Run(fmt.Sprint(c.params), func(t *testing.T) {
			got, err := read(t, c.srv.URL, c.params, nil)
			if err != nil {
				t.Fatalf("err %v", err)
			}
			if math.Abs(got-c.want) > 1e-9 {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}

	errs := []struct {
		params P
		want   string
	}{
		{P{"path": "data.total_credits", "minus": "data.nope"}, `minus "data.nope": no match`},
		// empty covers path only: a minus that misses is still an error.
		{P{"path": "data.total_credits", "minus": "data.nope", "empty": "0"}, "no match"},
		{P{"path": "data.total_credits", "minus": ""}, "minus: empty"},
		{P{"path": "data.total_credits", "minus": "data..x"}, "minus: path"},
		{P{"path": "data.total_credits", "minus": "data"}, `minus "data": match 0: value is an object`},
	}
	for _, c := range errs {
		t.Run(fmt.Sprint(c.params), func(t *testing.T) {
			_, err := read(t, credits.URL, c.params, nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want it to contain %q", err, c.want)
			}
		})
	}
	if _, err := read(t, credits.URL, P{"path": "data.total_credits", "minus": "data.nope"}, nil); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("minus miss: %v, want ErrNoMatch", err)
	}
}
