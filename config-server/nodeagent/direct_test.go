package nodeagent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

type fakeExternal struct {
	bound []string
	addrs []string
	added chan string // when set, every offer is also sent here
}

func (f *fakeExternal) BoundSockets() []string { return f.bound }

func (f *fakeExternal) AddExternalAddr(a string) error {
	f.addrs = append(f.addrs, a)
	if f.added != nil {
		f.added <- a
	}
	return nil
}

func (f *fakeExternal) RemoveExternalAddr(a string) (bool, error) {
	i := slices.Index(f.addrs, a)
	if i < 0 {
		return false, errors.New("not offered")
	}
	f.addrs = slices.Delete(f.addrs, i, i+1)
	return true, nil
}

func TestDirectRefresh(t *testing.T) {
	code, body := http.StatusOK, "203.0.113.7\n"
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != AddrPath {
			t.Errorf("path %q", r.URL.Path)
		}
		w.WriteHeader(code)
		fmt.Fprint(w, body)
	}))
	defer hub.Close()
	ep := &fakeExternal{bound: []string{"[::]:9999", "0.0.0.0:4242"}}
	d := &direct{ep: ep, http: addrClient(), url: hub.URL + AddrPath, logf: t.Logf}

	step := func(what string, wantErr bool, want ...string) {
		t.Helper()
		if err := d.refresh(t.Context()); (err != nil) != wantErr {
			t.Errorf("%s: err = %v, want error %v", what, err, wantErr)
		}
		if !slices.Equal(ep.addrs, want) {
			t.Errorf("%s: offering %v, want %v", what, ep.addrs, want)
		}
	}
	step("first answer, on the IPv4 socket's port", false, "203.0.113.7:4242")
	step("same answer offers nothing twice", false, "203.0.113.7:4242")
	code = http.StatusNotFound // a hub from before ADR-0055, or one mid-deploy
	step("no answer keeps the last", true, "203.0.113.7:4242")
	code, body = http.StatusOK, "2001:db8::1"
	step("IPv6 is not the answer", true, "203.0.113.7:4242")
	body = "198.51.100.4"
	step("a move replaces it", false, "198.51.100.4:4242")
	ep.bound = []string{"[::]:9999"}
	step("no IPv4 socket", true, "198.51.100.4:4242")
}

// The word that the network moved refreshes at once, not next interval.
func TestDirectRunOnMove(t *testing.T) {
	answers := make(chan string, 2)
	answers <- "203.0.113.7"
	answers <- "198.51.100.4"
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, <-answers) }))
	defer hub.Close()
	ep := &fakeExternal{bound: []string{"0.0.0.0:4242"}, added: make(chan string, 2)}
	d := &direct{ep: ep, http: addrClient(), url: hub.URL + AddrPath, logf: t.Logf}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	moved := make(chan struct{}, 1)
	go d.run(ctx, moved)
	for _, want := range []string{"203.0.113.7:4242", "198.51.100.4:4242"} {
		select {
		case got := <-ep.added:
			if got != want {
				t.Fatalf("offered %s, want %s", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s never offered", want)
		}
		moved <- struct{}{}
		if want == "198.51.100.4:4242" {
			answers <- "198.51.100.4" // let the last refresh finish
		}
	}
}
