// Tests pin the exact inbox request the tasks app receives, the task
// link the act records, and that a failing app's answer never reaches
// an error string.
package task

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

func request(params map[string]string) effector.Request {
	return effector.Request{
		Loop: model.Loop{
			ID: "fridge", Title: "Food waste", Why: "spoiled food is money in the bin",
			Unit: "kg/week", Band: &model.Band{Comfort: 0.5, Viable: 2},
		},
		Grant:    model.Grant{Effector: Kind, Tier: model.ActInform, Params: params},
		Estimate: model.Estimate{Value: 1.5, Known: true},
		X:        0.67,
		Text:     "Food waste is at 1.5 kg/week.",
		Act:      9,
	}
}

func TestDo(t *testing.T) {
	const loop = `"from":"homeostat","ref":"https://homeostat.gw.mesh.internal/loops/fridge"`
	tests := []struct {
		name   string
		params map[string]string
		want   string
	}{
		{"defaults", nil,
			`{"title":"Food waste","body":"Food waste is at 1.5 kg/week.",` + loop + `}`},
		{"templates", map[string]string{
			"title": "Buy and install a fridge camera ({title})",
			"body":  "{value} {unit} against {comfort}, x={x}. Why: {why}",
		},
			`{"title":"Buy and install a fridge camera (Food waste)","body":"1.5 kg/week against 0.5, x=0.67. Why: spoiled food is money in the bin",` + loop + `}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got, method, path, ctype string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				got, method, path, ctype = string(b), r.Method, r.URL.Path, r.Header.Get("Content-Type")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"id":"0123abcd","url":"/tasks/0123abcd"}`))
			}))
			defer srv.Close()
			e := New(srv.URL+"/", "https://tasks.gw.mesh.internal/")
			e.Homeostat = "https://homeostat.gw.mesh.internal/"
			res, err := e.Do(context.Background(), request(tc.params), nil)
			if err != nil {
				t.Fatal(err)
			}
			if method != http.MethodPost || path != "/inbox" || ctype != "application/json" {
				t.Errorf("sent %s %s as %q, want POST /inbox as application/json", method, path, ctype)
			}
			if got != tc.want {
				t.Errorf("body\n got %s\nwant %s", got, tc.want)
			}
			if want := "https://tasks.gw.mesh.internal/tasks/0123abcd"; res.Ref != want {
				t.Errorf("Ref = %q, want %q", res.Ref, want)
			}
		})
	}
}

// Without a Homeostat base the ref is still the loop's page, as a path.
func TestRefWithoutHomeostat(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id":"x"}`))
	}))
	defer srv.Close()
	if _, err := New(srv.URL, "").Do(context.Background(), request(nil), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `"ref":"/loops/fridge"`) {
		t.Errorf("body %s lacks the bare loop ref", got)
	}
}

func TestActuates(t *testing.T) {
	if !New("", "").Actuates() {
		t.Error("task creates work in the world: it actuates")
	}
}

func TestEmptyTitle(t *testing.T) {
	req := request(map[string]string{"title": "{unit}"})
	req.Loop.Unit = ""
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	if _, err := New(srv.URL, "").Do(context.Background(), req, nil); err == nil {
		t.Error("an empty title was sent")
	}
	if called {
		t.Error("the inbox was called for a task it must refuse")
	}
}

// The error names the status only: the inbox's 400 echoes our words.
func TestErrorsCarryStatusOnly(t *testing.T) {
	const echo = "inbox: bad source: Food waste is at 1.5 kg/week."
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"refused", http.StatusBadRequest, echo, "status 400"},
		{"ok but not created", http.StatusOK, `{"id":"x"}`, "status 200"},
		{"no id", http.StatusCreated, `{"url":"/tasks/"}`, "no task id"},
		{"not json", http.StatusCreated, echo, "no task id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			_, err := New(srv.URL, "").Do(context.Background(), request(nil), nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "Food waste is") {
				t.Errorf("error quotes the answer: %v", err)
			}
		})
	}
}

// A hung tasks app is cut off by the caller's context, not waited on.
func TestContext(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := New(srv.URL, "").Do(ctx, request(nil), nil); err == nil {
		t.Error("no error from a cancelled request")
	}
}

func TestRegistry(t *testing.T) {
	reg := effector.Registry{Kind: New("", "")}
	if _, ok := reg[Kind]; !ok || Kind != "task" {
		t.Errorf("kind %q not registered", Kind)
	}
}
