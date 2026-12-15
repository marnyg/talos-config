// Command homeostat serves the homeostat: one ledger in SQLite, the
// deterministic tick on a timer, and (from wave 3) the web pages and
// the chat. It is the only place the packages are wired together.
//
// What the process can reach is what is mounted under -secrets
// (invariant 4): the sensors and effectors resolve credentials there by
// NAME, and nothing here adds a credential of its own. The tick gets no
// model hook (engine.Options.Word stays nil), so it runs with every
// model unreachable (invariant 12); the llm client is wired with the
// token budget as its gate and the ledger as its meter (invariant 8).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/effector/agent"
	"github.com/marnyg/talos-config/homeostat/effector/ntfy"
	"github.com/marnyg/talos-config/homeostat/effector/task"
	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/ledger"
	"github.com/marnyg/talos-config/homeostat/llm"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/seed"
	"github.com/marnyg/talos-config/homeostat/sensor"
	"github.com/marnyg/talos-config/homeostat/sensor/httpjson"
	"github.com/marnyg/talos-config/homeostat/sensor/prom"
	"github.com/marnyg/talos-config/homeostat/sensor/self"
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
	bridge, group    string // the identity bridge the web package verifies writes with (wave 3)
	modelSimple      string
	modelComplex     string
	seed             seed.Config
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
	fs.StringVar(&c.bridge, "bridge", "http://siwe-oidc.sso.svc.cluster.local/authz", "identity bridge authz endpoint that verifies a write's gateway token")
	fs.StringVar(&c.group, "group", "admins", "group the bridge must place a writer in")
	fs.StringVar(&c.modelSimple, "model-simple", llm.DefaultRoles().Simple, "OpenRouter model id for the simple role")
	fs.StringVar(&c.modelComplex, "model-complex", llm.DefaultRoles().Complex, "OpenRouter model id for the complex role")
	fs.Float64Var(&c.seed.Lat, "lat", 0, "seed: latitude of the snow forecast (0,0 = not offered)")
	fs.Float64Var(&c.seed.Lon, "lon", 0, "seed: longitude of the snow forecast")
	fs.StringVar(&c.seed.Account, "account", "", "seed: the bank account the cash buffer is, as finance-read names it (empty = not offered)")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() > 0 {
		return c, fmt.Errorf("unexpected arguments: %q", fs.Args())
	}
	if c.tick <= 0 {
		return c, fmt.Errorf("-tick %s: must be positive", c.tick)
	}
	return c, nil
}

// app is the wired process, minus the listener and the ticker.
type app struct {
	store   *ledger.Ledger
	secrets sensor.DirSecrets
	engine  *engine.Engine
	llm     *llm.Client
	mux     *http.ServeMux
}

// newApp opens the ledger and wires everything. ctx bounds the model
// gate's reads; loc is where "today" begins.
func newApp(ctx context.Context, c config, loc *time.Location) (*app, error) {
	if err := os.MkdirAll(c.data, 0o755); err != nil {
		return nil, err
	}
	store, err := ledger.Open(filepath.Join(c.data, "homeostat.db"))
	if err != nil {
		return nil, err
	}
	secrets := sensor.DirSecrets(c.secrets)

	sensors := sensor.Registry{
		httpjson.Kind: httpjson.New(),
		prom.Kind:     prom.New(),
		self.Kind:     self.New(store, loc),
	}
	tasks := task.New(c.tasks, c.tasksPublic)
	tasks.Homeostat = c.public
	effectors := effector.Registry{
		ntfy.Kind:  ntfy.New(c.ntfy, c.public),
		agent.Kind: agent.New(c.parent, c.parentPublic),
		task.Kind:  tasks,
	}
	eng := engine.New(engine.Options{
		Store:     store,
		Sensors:   sensors,
		Effectors: effectors,
		Secrets:   secrets,
		Location:  loc,
		// No Word: the tick stays model-free (invariant 12).
	})

	ai := &llm.Client{
		Key:   func() (string, error) { return secrets.Secret(seed.SecretOpenRouter) },
		Roles: llm.Roles{Simple: c.modelSimple, Complex: c.modelComplex},
		// Gate reads the tokens loop, which may sense; bound it.
		Gate: func() bool {
			gctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			return eng.ModelsAllowed(gctx, time.Now())
		},
		// Meter must land even when the caller's request was cancelled:
		// the provider already spent the tokens.
		Meter: func(m model.Metered) {
			mctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := store.Append(mctx, model.Event{
				Type: model.EvMetered, Level: model.Regulate, Actor: model.System("llm"), Payload: model.MustPayload(m),
			}); err != nil {
				slog.Error("homeostat: meter", "model", m.Model, "err", err)
			}
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })

	// WAVE 3: web — web.New(web.Options{Store: store, Engine: eng,
	// Secrets: secrets, Public: c.public, Bridge: c.bridge, Group: c.group,
	// ChatPanel: true, ...}).Mount(mux). Every write endpoint and the
	// bridge verifier live there.

	// WAVE 3: chat — chat.New(chat.Options{LLM: ai, Store: store,
	// Engine: eng, ...}).Mount(mux). Until then the client is wired but
	// unused.

	return &app{store: store, secrets: secrets, engine: eng, llm: ai, mux: mux}, nil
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

	a, err := newApp(ctx, c, time.Local)
	if err != nil {
		log.Fatal(err)
	}
	if n, err := seed.Install(ctx, a.store, c.seed); err != nil {
		log.Printf("homeostat: seed: %v (added %d)", err, n)
	} else if n > 0 {
		log.Printf("homeostat: seed: raised %d proposals", n)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); a.engine.Run(ctx, c.tick) }()

	srv := &http.Server{Addr: c.listen, Handler: a.mux, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.ListenAndServe() }()
	log.Printf("homeostat: listening on %s, data in %s, tick %s, secrets in %s (%d mounted)",
		c.listen, c.data, c.tick, c.secrets, len(a.secrets.Names()))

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
	if err := a.store.Close(); err != nil {
		log.Printf("homeostat: close ledger: %v", err)
	}
	log.Print("homeostat: stopped")
	if failed {
		os.Exit(1)
	}
}
