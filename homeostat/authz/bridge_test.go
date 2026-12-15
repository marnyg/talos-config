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
		notIn     bool // ErrNotInGroup (403)
		wantCalls int
	}{
		{"401 is not human", http.StatusUnauthorized, "", "tok", false, 1},
		{"403 is not in the group", http.StatusForbidden, "", "tok", true, 1},
		{"500 is not human", http.StatusInternalServerError, "", "tok", false, 1},
		{"200 naming nobody is not human", http.StatusOK, "", "tok", false, 1},
		{"no token: the bridge is not asked", http.StatusOK, "phone", "", false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, s := fakeBridge(t, c.status, c.user)
			h, err := (Bridge{URL: srv.URL, Group: "admins"}).Verify(req(c.token))
			if h.Valid() {
				t.Fatalf("made a human: %+v", h)
			}
			if !errors.Is(err, ErrNotHuman) {
				t.Fatalf("err = %v, want ErrNotHuman", err)
			}
			if got := errors.Is(err, ErrNotInGroup); got != c.notIn {
				t.Fatalf("ErrNotInGroup = %v, want %v (err %v)", got, c.notIn, err)
			}
			if errors.Is(err, ErrBridgeUnreachable) {
				t.Fatalf("err = %v: the bridge did answer", err)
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
	if h.Valid() || !errors.Is(err, ErrBridgeUnreachable) || !errors.Is(err, ErrNotHuman) {
		t.Fatalf("human %+v err %v, want ErrBridgeUnreachable", h, err)
	}
}
