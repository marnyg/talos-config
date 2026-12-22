//go:build iroh

package main

import (
	"context"
	"log"
	"net"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/sap/protocol/cert"
	"github.com/marnyg/talos-config/config-server/deviceflow"
	"github.com/marnyg/talos-config/config-server/nodeagent"
)

// A member that slept through a deploy meets a hub it has never beaten
// at, behind a relay that is past its cold window and enforces: it must
// find its own way back (ADR-0056; 2026-12-22, marius-mac could not).
func TestSleeperReturnsThroughEnforcingRelay(t *testing.T) {
	bin := os.Getenv("IROH_RELAY_BIN")
	if bin == "" {
		t.Skip("IROH_RELAY_BIN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// Its Kit is from the hub before, whose key is gone.
	state := nodeagent.State{Dir: t.TempDir()}
	priv, _, err := state.Key()
	if err != nil {
		t.Fatal(err)
	}
	id := cert.NewEdSigner(priv).ActorID()
	before := testHubManager(t, []string{wellKnownAddr})
	if _, err := before.unsealIssuer(speakAsSig(t, before, testKey(t))); err != nil {
		t.Fatal(err)
	}
	kit, err := before.issuer.Mint(id, "sleeper", []string{"admins"})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.SaveKit(kit); err != nil {
		t.Fatal(err)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relayPort := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	home := "http://127.0.0.1:" + strconv.Itoa(relayPort)
	public := strings.Replace(home, "127.0.0.1", "localhost", 1)

	m := testHubManagerOn(t, []string{wellKnownAddr}, irohHubTransport(home, public, "127.0.0.1:0"))
	s := &server{root: m.root, store: deviceflow.NewStore(), sessions: newSessionStore(), adminAddrs: []string{wellKnownAddr}, hub: m}
	mux := s.mux()
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	m.publicURL = ts.URL
	hook, err := relayHookFor(m, ts.Listener.Addr().(*net.TCPAddr).Port, time.Now().Add(-time.Hour), true)
	if err != nil {
		t.Fatal(err)
	}
	// A gated relay builds an HTTPS client and wants a root for it; the
	// nix sandbox has none (as in TestRelayChild).
	t.Setenv("SSL_CERT_FILE", testCABundle(t))
	sup, err := newRelaySupervisor(bin, relayPort, hook)
	if err != nil {
		t.Fatal(err)
	}
	mux.HandleFunc("POST "+relayAccessPath, sup.handleRelayAccess)
	if err := sup.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sup.Close)

	if err := m.unsealWithSignature(unsealSig(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.unsealIssuer(speakAsSig(t, m, testKey(t))); err != nil {
		t.Fatal(err)
	}
	// Someone else has beaten: the gate is warm.
	if _, err := m.issuer.Mint(testMemberID, "awake", []string{"admins"}); err != nil {
		t.Fatal(err)
	}
	go m.listen(ctx)
	fetchCert(t, ctx, ts.URL+wellKnownReachMeAtPath)
	if ok, mode := hook.Admit(id); ok {
		t.Fatalf("the relay already admits the sleeper (%s): this test proves nothing", mode)
	}

	a, err := nodeagent.Start(nodeagent.Options{
		Config: nodeagent.Config{Hub: ts.URL, Relay: public}, State: state,
		BindAddr: "127.0.0.1:0", Log: log.New(testWriter{t}, "sleeper: ", 0), BeatEvery: time.Hour, MinRebeat: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	// Let the relay turn it away first, as it does a daemon that has been
	// awake for a while: the way back has to survive the client's backoff.
	waitFor(t, ctx, "a refusal", func() bool { sup.mu.Lock(); defer sup.mu.Unlock(); return sup.denied > 0 })
	start := time.Now()
	go func() { _ = a.Run(ctx) }()
	waitFor(t, ctx, "the sleeper's beat", func() bool { return a.Beats() >= 1 })
	t.Logf("back in %s", time.Since(start).Round(time.Millisecond))
	if a.BeatAttempts() != 1 {
		t.Errorf("%d beats to get back, want the first to do it", a.BeatAttempts())
	}
	if k := a.Kit(); k.Member.Iss != m.issuer.ID() {
		t.Errorf("not renewed at the new hub: %s", k.Member.Iss)
	}
}
