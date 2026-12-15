// Tests for the wiring: the flag defaults the Deployment relies on, and
// that a fresh data dir boots into a ledger the seed can write to and a
// mux that answers /healthz. No network: nothing here ticks.
package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/seed"
)

func TestFlagDefaults(t *testing.T) {
	c, err := parseFlags(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, got, want string }{
		{"secrets", c.secrets, "/var/run/homeostat/secrets"},
		{"model-simple", c.modelSimple, "deepseek/deepseek-v4.1-flash-1214"},
		{"model-complex", c.modelComplex, "anthropic/claude-fable-5.2"},
		{"group", c.group, "admins"},
		{"tick", c.tick.String(), time.Minute.String()},
	} {
		if tc.got != tc.want {
			t.Errorf("-%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

func TestFlagErrors(t *testing.T) {
	for _, args := range [][]string{
		{"-tick", "0s"},
		{"stray"},
		{"-lat", "north"},
	} {
		if _, err := parseFlags(args, io.Discard); err == nil {
			t.Errorf("parseFlags(%q): want an error", args)
		}
	}
}

func TestBoot(t *testing.T) {
	c, err := parseFlags([]string{"-data", t.TempDir(), "-secrets", t.TempDir()}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := newApp(ctx, c, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer a.store.Close()

	n, err := seed.Install(ctx, a.store, c.seed)
	if err != nil || n == 0 {
		t.Fatalf("seed.Install = %d, %v; want some proposals", n, err)
	}
	if again, err := seed.Install(ctx, a.store, c.seed); err != nil || again != 0 {
		t.Fatalf("second seed.Install = %d, %v; want 0 (idempotent boot)", again, err)
	}

	rec := httptest.NewRecorder()
	a.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz = %d", rec.Code)
	}

	// No openrouter secret is mounted: the key fails by name, before any request.
	if _, err := a.llm.Key(); err == nil {
		t.Fatal("llm key with nothing mounted: want an error")
	}
}
