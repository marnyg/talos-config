// Tests pin the exact JSON ntfy receives and that a failing server's
// answer never reaches an error string.
package ntfy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/model"
)

func request(params map[string]string, x float64, st model.BandState) effector.Request {
	return effector.Request{
		Loop:  model.Loop{ID: "laundry", Title: "Laundry"},
		Grant: model.Grant{Effector: Kind, Tier: model.Remind, Params: params},
		X:     x,
		State: st,
		Text:  "Laundry has waited 4 days.",
		Act:   42,
	}
}

func TestDo(t *testing.T) {
	buttons := `"actions":[` +
		`{"action":"http","label":"Done","url":"https://homeostat.gw.mesh.internal/acts/42/done","method":"POST","clear":true},` +
		`{"action":"http","label":"Later","url":"https://homeostat.gw.mesh.internal/acts/42/snooze","method":"POST","clear":true}]`
	click := `"click":"https://homeostat.gw.mesh.internal/loops/laundry"`
	tests := []struct {
		name   string
		params map[string]string
		x      float64
		state  model.BandState
		want   string
	}{
		{"defaults out", nil, 0.5, model.Out,
			`{"topic":"homeostat","title":"Laundry","message":"Laundry has waited 4 days.","priority":3,` + click + `,` + buttons + `}`},
		{"defaults breach", nil, 1, model.Breach,
			`{"topic":"homeostat","title":"Laundry","message":"Laundry has waited 4 days.","priority":4,` + click + `,` + buttons + `}`},
		// R8: held in breach by hysteresis below the edge is still a breach
		{"breach under the edge", nil, 0.9, model.Breach,
			`{"topic":"homeostat","title":"Laundry","message":"Laundry has waited 4 days.","priority":4,` + click + `,` + buttons + `}`},
		{"params", map[string]string{"topic": "house", "priority": "5", "tags": "basket, warning", "actions": "none"}, 2, model.Breach,
			`{"topic":"house","title":"Laundry","message":"Laundry has waited 4 days.","priority":5,"tags":["basket","warning"],` + click + `}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got, path, ctype string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				got, path, ctype = string(b), r.URL.Path, r.Header.Get("Content-Type")
				w.Write([]byte(`{"id":"abc"}`))
			}))
			defer srv.Close()
			e := New(srv.URL+"/", "https://homeostat.gw.mesh.internal/")
			res, err := e.Do(context.Background(), request(tc.params, tc.x, tc.state), nil)
			if err != nil {
				t.Fatal(err)
			}
			if path != "/" || ctype != "application/json" {
				t.Errorf("posted to %q as %q, want / as application/json", path, ctype)
			}
			if got != tc.want {
				t.Errorf("body\n got %s\nwant %s", got, tc.want)
			}
			if want := "https://homeostat.gw.mesh.internal/loops/laundry"; res.Ref != want {
				t.Errorf("Ref = %q, want %q", res.Ref, want)
			}
		})
	}
}

func TestActuates(t *testing.T) {
	if New("", "").Actuates() {
		t.Error("notify must not actuate: it is what a remind-tier grant may use")
	}
}

func TestBadPriority(t *testing.T) {
	for _, p := range []string{"0", "6", "high"} {
		_, err := New("http://unused.invalid", "").Do(context.Background(), request(map[string]string{"priority": p}, 1, model.Breach), nil)
		if err == nil || !strings.Contains(err.Error(), "priority") {
			t.Errorf("priority %q: err = %v, want a priority error", p, err)
		}
	}
}

func TestErrors(t *testing.T) {
	const leak = "BODY-MUST-NOT-LEAK"
	t.Run("500", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, leak, http.StatusInternalServerError)
		}))
		defer srv.Close()
		_, err := New(srv.URL, "https://h").Do(context.Background(), request(nil, 1, model.Breach), nil)
		if err == nil || !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), leak) {
			t.Fatalf("err = %v, want status 500 without the body", err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			w.Write([]byte(leak))
		}))
		defer srv.Close()
		defer close(release)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err := New(srv.URL, "https://h").Do(ctx, request(nil, 1, model.Breach), nil)
		if err == nil || strings.Contains(err.Error(), leak) {
			t.Fatalf("err = %v, want a timeout without the body", err)
		}
	})
}
