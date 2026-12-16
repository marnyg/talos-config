// Command homeostat serves the homeostat: one ledger in SQLite, the
// deterministic tick on a timer, the adapt level hourly (-adapt), the
// web pages with every write, and the chat. The wiring is package app
// (so homeostat/e2e can boot the same program); this file is flags,
// the tickers, the listener and a clean stop.
//
// There is no flag that makes a person without the identity bridge
// (invariant 2): for local use, run cmd/devbridge and point -bridge at
// it (README.md).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/marnyg/talos-config/homeostat/adapt"
	"github.com/marnyg/talos-config/homeostat/cmd/homeostat/app"
	"github.com/marnyg/talos-config/homeostat/llm"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/seed"
)

// config is every flag. Defaults name the in-cluster services, so the
// Deployment's args carry only what differs per install.
type config struct {
	data, listen, tz string
	tick             time.Duration
	secrets          string
	public           string // the homeostat's own URL as the owner's devices reach it
	ntfy             string
	parent           string
	parentPublic     string
	tasks            string
	tasksPublic      string
	ha               string // Home Assistant, in-cluster
	bridge, group    string // the identity bridge every write is verified with
	openrouter       string // the model API's base URL
	chat             bool
	modelSimple      string
	modelComplex     string
	seed             seed.Config
	adapt            bool // run the adapt level hourly (invariant 3)
}

func parseFlags(args []string, out io.Writer) (config, error) {
	var c config
	fs := flag.NewFlagSet("homeostat", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.StringVar(&c.data, "data", "./data", "data directory (holds homeostat.db, the ledger)")
	fs.StringVar(&c.listen, "listen", ":8080", "listen address")
	fs.StringVar(&c.tz, "tz", "", "local time zone for \"today\" (default: system)")
	fs.DurationVar(&c.tick, "tick", time.Minute, "tick period")
	fs.StringVar(&c.secrets, "secrets", "/var/run/homeostat/secrets", "directory of mounted secrets, one file per name: the system's whole reach")
	fs.StringVar(&c.public, "public", "http://homeostat.gw.mesh.internal", "this app's base URL as the owner's devices reach it")
	fs.StringVar(&c.ntfy, "ntfy", "http://ntfy.ntfy.svc", "ntfy base URL (in-cluster)")
	fs.StringVar(&c.parent, "parent", "http://sap-parent.sap.svc", "parent actor API base URL (in-cluster)")
	fs.StringVar(&c.parentPublic, "parent-public", "http://agents.gw.mesh.internal", "parent actor base URL as the owner reaches it")
	fs.StringVar(&c.tasks, "tasks", "http://tasks.tasks.svc:8080", "tasks app base URL (in-cluster)")
	fs.StringVar(&c.tasksPublic, "tasks-public", "http://tasks.gw.mesh.internal", "tasks app base URL as the owner reaches it")
	fs.StringVar(&c.ha, "ha", "http://homeassistant.homeassistant.svc:8123", "Home Assistant base URL (in-cluster): the ha-service effector and ha-since sensor")
	fs.StringVar(&c.bridge, "bridge", "http://siwe-oidc.sso.svc.cluster.local/authz", "identity bridge authz endpoint that verifies a write's gateway token")
	fs.StringVar(&c.group, "group", "admins", "group the bridge must place a writer in")
	fs.StringVar(&c.openrouter, "openrouter", llm.DefaultBaseURL, "model API base URL (OpenRouter's, OpenAI-compatible)")
	fs.BoolVar(&c.chat, "chat", true, "serve the chat (/chat/...) and show its panel on every page")
	fs.StringVar(&c.modelSimple, "model-simple", llm.DefaultRoles().Simple, "OpenRouter model id for the simple role")
	fs.StringVar(&c.modelComplex, "model-complex", llm.DefaultRoles().Complex, "OpenRouter model id for the complex role")
	fs.Float64Var(&c.seed.Lat, "lat", 0, "seed: latitude of the snow forecast (0,0 = not offered)")
	fs.Float64Var(&c.seed.Lon, "lon", 0, "seed: longitude of the snow forecast")
	fs.StringVar(&c.seed.Account, "account", "", "seed: the bank account the cash buffer is, as finance-read names it (empty = not offered)")
	fs.StringVar(&c.seed.Repo, "repo", "marnyg/talos-config", "seed: the code domain's repository on GitHub, owner/name (empty = main-deployable and lock-age are not offered)")
	fs.StringVar(&c.seed.ForgeRepo, "forge-repo", "mar/talos-config", "seed: the same repository as the parent's forge names it, owner/name: what an agent clones and opens its PR on (empty = the code loops are not offered)")
	fs.StringVar(&c.seed.Vacuum, "vacuum", "", "seed: the robot vacuum's Home Assistant entity id, vacuum.<name> (empty = the floors loop is not offered)")
	fs.BoolVar(&c.adapt, "adapt", true, "run the adapt level once an hour: tune drift rates and grant effects, propose the rest (invariant 3)")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() > 0 {
		return c, fmt.Errorf("unexpected arguments: %q", fs.Args())
	}
	if v := c.seed.Vacuum; v != "" && !vacuumID.MatchString(v) {
		return c, fmt.Errorf("-vacuum %q: want a Home Assistant entity id vacuum.<name>", v)
	}
	if v := c.seed.ForgeRepo; v != "" && !model.ValidRepo(v) {
		return c, fmt.Errorf("-forge-repo %q: want owner/name", v)
	}
	if v := c.seed.Repo; v != "" && !model.ValidRepo(v) {
		return c, fmt.Errorf("-repo %q: want a GitHub repository owner/name", v)
	}
	if c.tick <= 0 {
		return c, fmt.Errorf("-tick %s: must be positive", c.tick)
	}
	return c, nil
}

// vacuumID is the shape of a vacuum entity id in Home Assistant.
var vacuumID = regexp.MustCompile(`^vacuum\.[a-z0-9_]+$`)

// appConfig is the wiring's config from the flags.
func (c config) appConfig(loc *time.Location) app.Config {
	return app.Config{
		Data: c.data, Secrets: c.secrets, Public: c.public,
		HA: c.ha, Ntfy: c.ntfy, Parent: c.parent, ParentPublic: c.parentPublic, Tasks: c.tasks, TasksPublic: c.tasksPublic,
		Bridge: c.bridge, Group: c.group,
		OpenRouter: c.openrouter, ModelSimple: c.modelSimple, ModelComplex: c.modelComplex,
		Chat: c.chat, Seed: c.seed, Location: loc,
	}
}

func main() {
	c, err := parseFlags(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	if c.tz != "" {
		loc, err := time.LoadLocation(c.tz)
		if err != nil {
			log.Fatalf("tz: %v", err)
		}
		time.Local = loc
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	a, err := app.New(c.appConfig(time.Local))
	if err != nil {
		log.Fatal(err)
	}
	if n, err := a.Install(ctx); err != nil {
		log.Printf("homeostat: seed: %v (added %d)", err, n)
	} else if n > 0 {
		log.Printf("homeostat: seed: raised %d proposals", n)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); a.Engine.Run(ctx, c.tick) }()
	if c.adapt {
		wg.Add(1)
		go func() { defer wg.Done(); runAdapt(ctx, adapt.New(a.Store, adapt.WithLocation(time.Local)), time.Hour) }()
	}

	srv := &http.Server{Addr: c.listen, Handler: a.Handler, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.ListenAndServe() }()
	log.Printf("homeostat: listening on %s, data in %s, tick %s, secrets in %s (%d mounted), chat %v, adapt %v",
		c.listen, c.data, c.tick, c.secrets, len(a.Secrets.Names()), c.chat, c.adapt)

	failed := false
	select {
	case <-ctx.Done():
	case err := <-served:
		log.Printf("homeostat: serve: %v", err)
		failed = true
		stop()
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		log.Printf("homeostat: shutdown: %v", err)
	}
	wg.Wait() // the ticker sees ctx and returns after its current tick
	if err := a.Close(); err != nil {
		log.Printf("homeostat: close ledger: %v", err)
	}
	log.Print("homeostat: stopped")
	if failed {
		os.Exit(1)
	}
}
