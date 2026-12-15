// Tests for Bridge against a fake identity bridge: what it forwards,
// and that 200, 401, 403 and silence stay distinguishable.
package authz

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type seen struct {
	token, original, group string
	calls                  int
}

func fakeBridge(t *testing.T, status int, user string) (*httptest.Server, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls++
		s.token = r.Header.Get("X-Mesh-Token")
		s.original = r.Header.Get("X-Original-URL")
		s.group = r.URL.Query().Get("group")
		if user != "" {
			w.Header().Set("X-Auth-Request-Preferred-Username", user)
			w.Header().Set("X-Auth-Request-User", "0xabc")
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, s
}

func req(token string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "http://homeostat.gw.mesh.internal/decisions/p1?x=1", nil)
	if token != "" {
		r.Header.Set("X-Mesh-Token", token)
	}
	return r
}

func TestBridgeForwardsTokenAndOriginalURL(t *testing.T) {
	srv, s := fakeBridge(t, http.StatusOK, "phone")
	b := Bridge{URL: srv.URL + "/authz", Group: "admins"}
	h, err := b.Verify(req("tok"))
	if err != nil {
		t.Fatal(err)
	}
	if !h.Valid() || h.Name() != "phone" {
		t.Fatalf("human = %+v, want valid phone", h)
	}
	if s.token != "tok" || s.group != "admins" {
		t.Fatalf("bridge saw token %q group %q", s.token, s.group)
	}
	if want := "http://homeostat.gw.mesh.internal/decisions/p1?x=1"; s.original != want {
		t.Fatalf("X-Original-URL = %q, want %q", s.original, want)
	}
}

func TestBridgeSchemeFromForwardedProto(t *testing.T) {
	srv, s := fakeBridge(t, http.StatusOK, "phone")
	r := req("tok")
	r.Header.Set("X-Forwarded-Proto", "https")
	if _, err := (Bridge{URL: srv.URL, Group: "admins"}).Verify(r); err != nil {
		t.Fatal(err)
	}
	if want := "https://homeostat.gw.mesh.internal/decisions/p1?x=1"; s.original != want {
		t.Fatalf("X-Original-URL = %q, want %q", s.original, want)
	}
}

func TestBridgeRefusals(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		user      string
		token     string
		want      string // human | forbidden | unreachable
		wantCalls int
	}{
		{"401 is not human", http.StatusUnauthorized, "", "tok", "human", 1},
		{"403 is forbidden", http.StatusForbidden, "", "tok", "forbidden", 1},
		{"500 is the bridge failing", http.StatusInternalServerError, "", "tok", "unreachable", 1},
		{"200 naming nobody is not human", http.StatusOK, "", "tok", "human", 1},
		{"no token: the bridge is not asked", http.StatusOK, "phone", "", "human", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, s := fakeBridge(t, c.status, c.user)
			h, err := (Bridge{URL: srv.URL, Group: "admins"}).Verify(req(c.token))
			if h.Valid() {
				t.Fatalf("made a human: %+v", h)
			}
			if got := kindOf(err); got != c.want {
				t.Fatalf("err = %v: %s, want %s", err, got, c.want)
			}
			if s.calls != c.wantCalls {
				t.Fatalf("bridge called %d times, want %d", s.calls, c.wantCalls)
			}
		})
	}
}

func TestBridgeUnreachable(t *testing.T) {
	srv, _ := fakeBridge(t, http.StatusOK, "phone")
	url := srv.URL
	srv.Close()
	h, err := (Bridge{URL: url, Group: "admins"}).Verify(req("tok"))
	if h.Valid() || kindOf(err) != "unreachable" {
		t.Fatalf("human %+v err %v, want neither sentinel (502)", h, err)
	}
}

// kindOf is how a caller maps the error to 401, 403 or 502.
func kindOf(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrNotHuman) && errors.Is(err, ErrForbidden):
		return "both"
	case errors.Is(err, ErrNotHuman):
		return "human"
	case errors.Is(err, ErrForbidden):
		return "forbidden"
	}
	return "unreachable"
}
