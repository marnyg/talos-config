// Tests pin the exact session request, the bearer header, and that
// neither the token nor the parent's answer reaches an error string.
package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/model"
)

const token = "tok-SECRET-VALUE"

type secrets map[string]string

func (s secrets) Secret(name string) (string, error) {
	v, ok := s[name]
	if !ok {
		// A careless resolver that echoes a value must not leak it.
		return "", errors.New("not found; have " + token)
	}
	return v, nil
}

func request(params map[string]string) effector.Request {
	return effector.Request{
		Loop: model.Loop{
			ID: "main-deployable", Title: "main is deployable", Why: "a red main blocks every deploy",
			Unit: "failing", Band: &model.Band{Comfort: 0, Viable: 1},
		},
		Grant:    model.Grant{Effector: Kind, Tier: model.ActInform, Params: params},
		Estimate: model.Estimate{Value: 1, Known: true},
		X:        1,
		Text:     "not used by this kind",
		Act:      7,
	}
}

func TestDo(t *testing.T) {
	tests := []struct {
		name    string
		params  map[string]string
		secrets secrets
		want    string
	}{
		{"default secret",
			map[string]string{
				"prompt": "{title}: {value} {unit} (comfort {comfort}, x={x}). Why: {why}. Fix it.",
				"repo":   "talos-config", "ref": "main", "title": "fix main",
			},
			secrets{DefaultSecret: token},
			`{"prompt":"main is deployable: 1 failing (comfort 0, x=1.00). Why: a red main blocks every deploy. Fix it.","repo":"talos-config","ref":"main","title":"fix main"}`},
		{"named secret, prompt only",
			map[string]string{"prompt": "look at {title}", "secret": "other", "branch": "homeostat/main"},
			secrets{"other": token},
			`{"prompt":"look at main is deployable","branch":"homeostat/main"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got, method, path, auth string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				got, method, path, auth = string(b), r.Method, r.URL.Path, r.Header.Get("Authorization")
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"id":"s-123","status":"queued","owner":"0xabc"}`))
			}))
			defer srv.Close()
			res, err := New(srv.URL+"/", "https://parent.gw.mesh.internal/").Do(context.Background(), request(tc.params), tc.secrets)
			if err != nil {
				t.Fatal(err)
			}
			if method != http.MethodPost || path != "/api/sessions" {
				t.Errorf("request %s %s, want POST /api/sessions", method, path)
			}
			if auth != "Bearer "+token {
				t.Errorf("Authorization = %q", auth)
			}
			if got != tc.want {
				t.Errorf("body\n got %s\nwant %s", got, tc.want)
			}
			if want := "https://parent.gw.mesh.internal/s/s-123"; res.Ref != want {
				t.Errorf("Ref = %q, want %q", res.Ref, want)
			}
		})
	}
}

func TestActuates(t *testing.T) {
	if !New("", "").Actuates() {
		t.Error("agent actuates")
	}
}

func TestPromptIsOnePass(t *testing.T) {
	r := request(nil)
	r.Loop.Why = "{x} literally"
	if got, want := Prompt("{why}", r), "{x} literally"; got != want {
		t.Errorf("Prompt = %q, want %q", got, want)
	}
}

func TestErrors(t *testing.T) {
	const leak = "BODY-MUST-NOT-LEAK"
	check := func(t *testing.T, err error, want string) {
		t.Helper()
		if err == nil {
			t.Fatal("no error")
		}
		s := err.Error()
		if !strings.Contains(s, want) || strings.Contains(s, leak) || strings.Contains(s, token) {
			t.Errorf("err = %q, want it to contain %q and neither body nor token", s, want)
		}
	}
	params := map[string]string{"prompt": "p"}
	ok := secrets{DefaultSecret: token}

	t.Run("missing secret", func(t *testing.T) {
		_, err := New("http://unused.invalid", "").Do(context.Background(), request(map[string]string{"prompt": "p", "secret": "nope"}), ok)
		check(t, err, `"nope"`)
	})
	t.Run("nil secrets", func(t *testing.T) {
		_, err := New("http://unused.invalid", "").Do(context.Background(), request(params), nil)
		check(t, err, `"parent-token"`)
	})
	t.Run("no prompt", func(t *testing.T) {
		_, err := New("http://unused.invalid", "").Do(context.Background(), request(nil), ok)
		check(t, err, "prompt")
	})
	t.Run("500", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, leak+" "+r.Header.Get("Authorization"), http.StatusInternalServerError)
		}))
		defer srv.Close()
		_, err := New(srv.URL, "").Do(context.Background(), request(params), ok)
		check(t, err, "500")
	})
	t.Run("no id", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"error":"` + leak + `"}`))
		}))
		defer srv.Close()
		_, err := New(srv.URL, "").Do(context.Background(), request(params), ok)
		check(t, err, "session id")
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
		_, err := New(srv.URL, "").Do(ctx, request(params), ok)
		check(t, err, "submit session")
	})
}

// An agent on demand: the owner approved this exact text on a card, so
// it is sent as it stands, braces and all.
func TestVerbatimPromptIsSentAsApproved(t *testing.T) {
	const approved = "Rename {title} to {value} in the README; leave {x} alone."
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id":"s-1","status":"queued"}`))
	}))
	defer srv.Close()
	req := request(map[string]string{"prompt": approved, "repo": "mar/talos-config"})
	req.Verbatim = true
	if _, err := New(srv.URL, "").Do(context.Background(), req, secrets{DefaultSecret: token}); err != nil {
		t.Fatal(err)
	}
	if want := `{"prompt":"Rename {title} to {value} in the README; leave {x} alone.","repo":"mar/talos-config"}`; got != want {
		t.Errorf("body\n got %s\nwant %s", got, want)
	}
}
