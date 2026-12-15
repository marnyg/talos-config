// Tests pin the exact request Home Assistant receives for every allowed
// service, that anything off the allow-list never reaches the network
// (invariant 4), and that neither the token nor a body reaches an error.
package ha

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/model"
)

const token = "TOKEN-MUST-NOT-LEAK"

type secrets map[string]string

func (s secrets) Secret(name string) (string, error) {
	if v, ok := s[name]; ok {
		return v, nil
	}
	return "", errors.New("not mounted")
}

func request(p map[string]string) effector.Request {
	return effector.Request{
		Loop:  model.Loop{ID: "floors", Title: "Floors"},
		Grant: model.Grant{Effector: Kind, Tier: model.Propose, Params: p},
		Act:   7,
	}
}

type seen struct {
	method, path, ctype, auth, body string
	n                               int
}

func server(t *testing.T, status int, reply string) (*httptest.Server, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.method, s.path, s.ctype, s.auth, s.body = r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("Authorization"), string(b)
		s.n++
		w.WriteHeader(status)
		w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	return srv, s
}

func TestEveryAllowedService(t *testing.T) {
	entity := map[string]string{"vacuum": "vacuum.robot", "light": "light.hall", "switch": "switch.heater"}
	for _, call := range Allowed {
		domain, service, _ := strings.Cut(call, ".")
		t.Run(call, func(t *testing.T) {
			srv, s := server(t, http.StatusOK, `[{"entity_id":"`+entity[domain]+`","state":"cleaning"}]`)
			res, err := New(srv.URL+"/").Do(context.Background(),
				request(map[string]string{"domain": domain, "service": service, "entity_id": entity[domain]}),
				secrets{DefaultSecret: token})
			if err != nil {
				t.Fatal(err)
			}
			if s.method != http.MethodPost || s.path != "/api/services/"+domain+"/"+service {
				t.Errorf("%s %s, want POST /api/services/%s/%s", s.method, s.path, domain, service)
			}
			if s.ctype != "application/json" || s.auth != "Bearer "+token {
				t.Errorf("content-type %q, authorization %q", s.ctype, s.auth)
			}
			if want := `{"entity_id":"` + entity[domain] + `"}`; s.body != want {
				t.Errorf("body %s, want %s", s.body, want)
			}
			if want := call + " " + entity[domain]; res.Detail != want || res.Ref != "" {
				t.Errorf("result %+v, want detail %q", res, want)
			}
		})
	}
}

func TestDataAndSecretParams(t *testing.T) {
	srv, s := server(t, http.StatusOK, `[]`)
	_, err := New(srv.URL).Do(context.Background(), request(map[string]string{
		"domain": "light", "service": "turn_on", "entity_id": "light.hall",
		"data": `{"brightness_pct": 40, "transition": 2}`, "secret": "ha-hall",
	}), secrets{"ha-hall": "other"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"brightness_pct":40,"entity_id":"light.hall","transition":2}`; s.body != want {
		t.Errorf("body %s, want %s", s.body, want)
	}
	if s.auth != "Bearer other" {
		t.Errorf("authorization %q, want the named secret", s.auth)
	}
}

func TestRefusedBeforeTheNetwork(t *testing.T) {
	ok := func(m map[string]string) map[string]string {
		p := map[string]string{"domain": "vacuum", "service": "start", "entity_id": "vacuum.robot"}
		for k, v := range m {
			p[k] = v
		}
		return p
	}
	for name, p := range map[string]map[string]string{
		"restart":            {"domain": "homeassistant", "service": "restart", "entity_id": "homeassistant.x"},
		"unlock":             {"domain": "lock", "service": "unlock", "entity_id": "lock.front_door"},
		"service off list":   ok(map[string]string{"service": "set_fan_speed"}),
		"no domain":          ok(map[string]string{"domain": ""}),
		"no entity":          ok(map[string]string{"entity_id": ""}),
		"entity of a lock":   ok(map[string]string{"entity_id": "lock.front_door"}),
		"two entities":       ok(map[string]string{"entity_id": "vacuum.a,vacuum.b"}),
		"all":                ok(map[string]string{"entity_id": "all"}),
		"data not an object": ok(map[string]string{"data": `[1]`}),
		"data null":          ok(map[string]string{"data": `null`}),
		"data retargets":     ok(map[string]string{"data": `{"entity_id":"lock.front_door"}`}),
		"data adds an area":  ok(map[string]string{"data": `{"area_id":"house"}`}),
	} {
		t.Run(name, func(t *testing.T) {
			srv, s := server(t, http.StatusOK, `[]`)
			_, err := New(srv.URL).Do(context.Background(), request(p), secrets{DefaultSecret: token})
			if err == nil || !strings.HasPrefix(err.Error(), "ha: ") {
				t.Fatalf("err = %v, want a refusal", err)
			}
			if s.n != 0 {
				t.Errorf("Home Assistant was called %d times", s.n)
			}
		})
	}
}

func TestErrorsCarryTheStatusOnly(t *testing.T) {
	const leak = "BODY-MUST-NOT-LEAK"
	p := map[string]string{"domain": "vacuum", "service": "start", "entity_id": "vacuum.robot"}
	t.Run("401", func(t *testing.T) {
		srv, _ := server(t, http.StatusUnauthorized, leak)
		_, err := New(srv.URL).Do(context.Background(), request(p), secrets{DefaultSecret: token})
		if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), leak) || strings.Contains(err.Error(), token) {
			t.Fatalf("err = %v, want status 401 without body or token", err)
		}
	})
	t.Run("no secret", func(t *testing.T) {
		srv, s := server(t, http.StatusOK, `[]`)
		_, err := New(srv.URL).Do(context.Background(), request(p), secrets{})
		if err == nil || !strings.Contains(err.Error(), `"ha-token"`) || s.n != 0 {
			t.Fatalf("err = %v, calls %d: want a named missing secret and no call", err, s.n)
		}
	})
}

func TestDocMatchesTheCode(t *testing.T) {
	if !New("").Actuates() || !Doc.Actuates || Doc.Name != Kind {
		t.Error("ha-service actuates, and its Doc must say so")
	}
	for _, k := range []string{"domain", "service", "entity_id", "data", "secret"} {
		if Doc.Params[k] == "" {
			t.Errorf("Doc has no param %q", k)
		}
	}
}
