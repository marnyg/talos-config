// Tests pin the one request Home Assistant receives, the measure over
// the histories a vacuum really produces (a cancelled run, a restart,
// a run in progress), and that the payload never reaches an error
// (invariant 6).
package hasince

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

var now = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

type secrets map[string]string

func (s secrets) Secret(name string) (string, error) {
	if v, ok := s[name]; ok {
		return v, nil
	}
	return "", errors.New("not mounted")
}

func bind(p map[string]string) model.SensorBinding {
	q := map[string]string{"entity_id": "vacuum.robot", "state": "cleaning"}
	for k, v := range p {
		q[k] = v
	}
	return model.SensorBinding{Kind: Kind, Params: q}
}

func read(t *testing.T, body string, p map[string]string) (float64, *http.Request, error) {
	t.Helper()
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
	}))
	defer srv.Close()
	s := New(srv.URL + "/")
	s.Now = func() time.Time { return now }
	v, err := s.Read(context.Background(), bind(p), secrets{DefaultSecret: "tok", "other": "tok2"})
	return v, got, err
}

func TestRequest(t *testing.T) {
	_, r, err := read(t, `[[{"state":"docked","last_changed":"2026-12-15T02:00:00+00:00"}]]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.Method != http.MethodGet || r.URL.Path != "/api/history/period/2026-12-05T12:00:00Z" {
		t.Errorf("%s %s, want GET from ten days back", r.Method, r.URL.Path)
	}
	q := r.URL.Query()
	if q.Get("filter_entity_id") != "vacuum.robot" || q.Get("end_time") != "2026-12-15T12:00:00Z" || !q.Has("minimal_response") || !q.Has("no_attributes") {
		t.Errorf("query %q", r.URL.RawQuery)
	}
	if a := r.Header.Get("Authorization"); a != "Bearer tok" {
		t.Errorf("Authorization %q", a)
	}
	_, r, err = read(t, `[[{"state":"docked","last_changed":"2026-12-15T02:00:00+00:00"}]]`, map[string]string{"window": "2d", "secret": "other"})
	if err != nil {
		t.Fatal(err)
	}
	if r.URL.Path != "/api/history/period/2026-12-13T12:00:00Z" || r.Header.Get("Authorization") != "Bearer tok2" {
		t.Errorf("window/secret params: %s %q", r.URL.Path, r.Header.Get("Authorization"))
	}
}

func TestMeasure(t *testing.T) {
	// first and last entries carry the full shape, the rest only two fields
	first := `{"entity_id":"vacuum.robot","state":"docked","attributes":{},"last_changed":"2026-12-05T12:00:00+00:00","last_updated":"2026-12-05T12:00:00+00:00"}`
	e := func(state, at string) string { return `{"state":"` + state + `","last_changed":"` + at + `"}` }
	h := func(es ...string) string { return "[[" + strings.Join(append([]string{first}, es...), ",") + "]]" }
	run := []string{e("cleaning", "2026-12-14T09:00:00.123456+00:00"), e("returning", "2026-12-14T10:00:00+00:00"), e("docked", "2026-12-14T10:03:00+00:00")}
	tests := []struct {
		name string
		body string
		p    map[string]string
		want float64
	}{
		{"since the run ended", h(run...), nil, 26},
		{"a restart does not clean", h(append(run, e("unavailable", "2026-12-15T03:00:00+00:00"), e("docked", "2026-12-15T03:01:00+00:00"))...), nil, 26},
		{"cleaning now", h(append(run, e("cleaning", "2026-12-15T11:30:00+00:00"))...), nil, 0},
		{"cleaning now, short of min", h(append(run, e("cleaning", "2026-12-15T11:55:00+00:00"))...), map[string]string{"min": "10m"}, 26},
		{"a cancelled run does not count", h(append(run, e("cleaning", "2026-12-15T09:00:00+00:00"), e("docked", "2026-12-15T09:03:00+00:00"))...),
			map[string]string{"min": "10m"}, 26},
		{"without min it does", h(append(run, e("cleaning", "2026-12-15T09:00:00+00:00"), e("docked", "2026-12-15T09:03:00+00:00"))...), nil, 2.95},
		{"paused ends the stretch", h(e("cleaning", "2026-12-15T08:00:00+00:00"), e("paused", "2026-12-15T09:00:00+00:00"), e("docked", "2026-12-15T10:00:00+00:00")), nil, 3},
		{"never in the window", h(e("idle", "2026-12-10T00:00:00+00:00")), nil, 240},
		{"never in a shorter window", h(), map[string]string{"window": "3d"}, 72},
		{"out of order", "[[" + e("docked", "2026-12-14T10:00:00+00:00") + "," + e("cleaning", "2026-12-14T09:00:00+00:00") + "]]", nil, 26},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v, _, err := read(t, tc.body, tc.p)
			if err != nil {
				t.Fatal(err)
			}
			if math.Abs(v-tc.want) > 1e-6 {
				t.Errorf("read %v, want %v", v, tc.want)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	const leak = "PAYLOAD-MUST-NOT-LEAK"
	for name, tc := range map[string]struct {
		body string
		p    map[string]string
		want string
	}{
		"no such entity": {`[]`, nil, "no such entity"},
		"not json":       {leak, nil, "not a history"},
		"bad time":       {`[[{"state":"docked","last_changed":"` + leak + `"}]]`, nil, "not a time"},
		"no entity":      {`[]`, map[string]string{"entity_id": ""}, "entity_id"},
		"two entities":   {`[]`, map[string]string{"entity_id": "vacuum.a,vacuum.b"}, "entity_id"},
		"no state":       {`[]`, map[string]string{"state": ""}, "state"},
		"bad window":     {`[]`, map[string]string{"window": "0s"}, "window"},
		"bad min":        {`[]`, map[string]string{"min": "soon"}, "min"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := read(t, tc.body, tc.p)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), leak) || !strings.HasPrefix(err.Error(), Kind+": ") {
				t.Fatalf("err = %v, want %q without the payload", err, tc.want)
			}
		})
	}
	t.Run("500", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, leak, http.StatusInternalServerError)
		}))
		defer srv.Close()
		_, err := New(srv.URL).Read(context.Background(), bind(nil), secrets{DefaultSecret: "tok"})
		if err == nil || !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), leak) {
			t.Fatalf("err = %v", err)
		}
	})
}
