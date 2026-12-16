package seed

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor/httpjson"
)

type oneSecret map[string]string

func (o oneSecret) Secret(name string) (string, error) { return o[name], nil }

// The binding against the parent's real answer shape (invented
// values): days left before the login ends, and negative once it has.
func TestParentTokenBinding(t *testing.T) {
	var p model.Proposal
	for _, q := range Proposals(Config{}) {
		if q.ID == "seed-parent-token" {
			p = q
		}
	}
	if p.ID == "" {
		t.Fatal("seed-parent-token is not offered")
	}
	var l model.Loop
	if err := json.Unmarshal(p.Effect[0].Payload, &l); err != nil {
		t.Fatal(err)
	}
	if err := l.Validate(); err != nil {
		t.Fatal(err)
	}
	if l.Drift.Kind != model.Linear || l.Drift.Rate != -1 {
		t.Errorf("the loop must count down by itself once reads fail: %+v", l.Drift)
	}
	body, err := os.ReadFile("testdata/parent-me.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/me" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("request %s, authorization %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Write(body)
	}))
	defer srv.Close()
	b := l.Sensor
	b.Params = map[string]string{}
	for k, v := range l.Sensor.Params {
		b.Params[k] = v
	}
	b.Params["url"] = srv.URL + "/api/me"

	exp := time.Unix(1798675200, 0)
	for _, c := range []struct {
		now  time.Time
		want float64
	}{
		{exp.Add(-7 * 24 * time.Hour), 7},
		{exp.Add(-36 * time.Hour), 1.5},
		{exp.Add(12 * time.Hour), -0.5},
	} {
		s := &httpjson.Sensor{Now: func() time.Time { return c.now }}
		got, err := s.Read(context.Background(), b, oneSecret{SecretParent: "tok"})
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(got-c.want) > 1e-9 {
			t.Errorf("at %s: %g days left, want %g", c.now.UTC().Format(time.RFC3339), got, c.want)
		}
	}
	// Low is bad: two days is the edge of comfort, half a day is breach.
	if x := l.Band.Excursion(1.5); x <= 0 || x >= 1 {
		t.Errorf("1.5 days left should be out, not breach: x = %g", x)
	}
	if x := l.Band.Excursion(0.25); x < 1 {
		t.Errorf("a quarter day left should be a breach: x = %g", x)
	}
}
