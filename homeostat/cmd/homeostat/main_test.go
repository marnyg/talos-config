// Tests for the wiring: the flag defaults the Deployment relies on, and
// that a fresh data dir boots into a ledger the seed can write to and a
// mux that answers /healthz. No network: nothing here ticks.
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/cmd/homeostat/app"
)

func TestFlagDefaults(t *testing.T) {
	c, err := parseFlags(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, got, want string }{
		{"secrets", c.secrets, "/var/run/homeostat/secrets"},
		{"model-simple", c.modelSimple, "deepseek/deepseek-v4.1-flash-1214"},
		{"model-complex", c.modelComplex, "deepseek/deepseek-v4.1-flash-1214"},
		{"group", c.group, "admins"},
		{"tick", c.tick.String(), time.Minute.String()},
		{"openrouter", c.openrouter, "https://openrouter.ai/api/v1"},
		{"chat", fmt.Sprint(c.chat), "true"},
		{"repo", c.seed.Repo, "marnyg/talos-config"},
		{"forge-repo", c.seed.ForgeRepo, "mar/talos-config"},
		{"ha", c.ha, "http://homeassistant.homeassistant.svc:8123"},
		{"vacuum", c.seed.Vacuum, ""},
		{"adapt", fmt.Sprint(c.adapt), "true"},
	} {
		if tc.got != tc.want {
			t.Errorf("-%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

func TestAdaptCanBeTurnedOff(t *testing.T) {
	c, err := parseFlags([]string{"-adapt=false"}, io.Discard)
	if err != nil || c.adapt {
		t.Fatalf("-adapt=false: %v %v", c.adapt, err)
	}
}

func TestFlagErrors(t *testing.T) {
	for _, args := range [][]string{
		{"-tick", "0s"},
		{"stray"},
		{"-lat", "north"},
		{"-repo", "https://github.com/marnyg/talos-config"},
		{"-vacuum", "robot"},
		{"-vacuum", "light.hall"},
	} {
		if _, err := parseFlags(args, io.Discard); err == nil {
			t.Errorf("parseFlags(%q): want an error", args)
		}
	}
}

func TestBoot(t *testing.T) {
	c, err := parseFlags([]string{"-data", t.TempDir(), "-secrets", t.TempDir(), "-bridge", "http://127.0.0.1:1/authz"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := app.New(c.appConfig(time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	n, err := a.Install(ctx)
	if err != nil || n == 0 {
		t.Fatalf("Install = %d, %v; want some proposals", n, err)
	}
	if again, err := a.Install(ctx); err != nil || again != 0 {
		t.Fatalf("second Install = %d, %v; want 0 (idempotent boot)", again, err)
	}

	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/healthz", http.StatusOK},
		{http.MethodGet, "/", http.StatusOK},
		{http.MethodGet, "/decisions", http.StatusOK},
		{http.MethodGet, "/chat/chat.js", http.StatusOK},
		// No token: refused before the bridge is asked.
		{http.MethodPost, "/decisions/seed-budgets", http.StatusUnauthorized},
		{http.MethodPost, "/chat/reset", http.StatusUnauthorized},
	} {
		rec := httptest.NewRecorder()
		a.Handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
	}

	// No openrouter secret is mounted: the key fails by name, before any request.
	if _, err := a.LLM.Key(); err == nil {
		t.Fatal("llm key with nothing mounted: want an error")
	}
}

func TestChatOff(t *testing.T) {
	c, err := parseFlags([]string{"-data", t.TempDir(), "-secrets", t.TempDir(), "-chat=false"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(c.appConfig(time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	rec := httptest.NewRecorder()
	a.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/chat/panel", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("/chat/panel with -chat=false = %d, want 404", rec.Code)
	}
	rec = httptest.NewRecorder()
	a.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if strings.Contains(rec.Body.String(), "/chat/panel") {
		t.Error("the layout loads a chat panel with -chat=false")
	}
}
