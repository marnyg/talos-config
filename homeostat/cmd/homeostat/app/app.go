// Package app wires the homeostat into one program: the ledger in
// SQLite, the engine with its sensors and effectors, the web pages and
// every write, the chat, and the model client. It is the only place the
// packages are put together; cmd/homeostat adds flags, the ticker and
// the listener, and homeostat/e2e boots exactly this with fakes behind
// the URLs.
//
// What the process can reach is what is mounted under Config.Secrets
// (invariant 4): sensors and effectors resolve credentials there by
// NAME, and nothing here adds a credential of its own. Every write is
// verified by authz.Bridge against Config.Bridge — there is no other
// way to make a Human here (invariant 2). The tick gets no model hook
// (engine.Options.Word stays nil), so it runs with every model
// unreachable (invariant 12); the model client has the token budget as
// its gate and the ledger as its meter (invariant 8).
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/chat"
	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/effector/agent"
	"github.com/marnyg/talos-config/homeostat/effector/ha"
	"github.com/marnyg/talos-config/homeostat/effector/ntfy"
	"github.com/marnyg/talos-config/homeostat/effector/task"
	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/ledger"
	"github.com/marnyg/talos-config/homeostat/llm"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/seed"
	"github.com/marnyg/talos-config/homeostat/sensor"
	"github.com/marnyg/talos-config/homeostat/sensor/hasince"
	"github.com/marnyg/talos-config/homeostat/sensor/httpjson"
	"github.com/marnyg/talos-config/homeostat/sensor/prom"
	"github.com/marnyg/talos-config/homeostat/sensor/self"
	"github.com/marnyg/talos-config/homeostat/web"
)

// Config is everything the wiring needs. cmd/homeostat fills it from
// flags; the defaults there name the in-cluster services.
type Config struct {
	// Data is the directory that holds homeostat.db, the ledger.
	Data string
	// Secrets is the directory of mounted secrets, one file per name.
	Secrets string
	// Public is this app's base URL as the owner's devices reach it:
	// notification buttons and task links point there.
	Public string
	// Ntfy, Parent and Tasks are the in-cluster URLs of the effectors'
	// services; ParentPublic and TasksPublic are how the owner reaches
	// the latter two.
	Ntfy, Parent, ParentPublic, Tasks, TasksPublic string
	// Bridge is the identity bridge's authz URL, Group the group a
	// writer must be in.
	Bridge, Group string
	// OpenRouter is the model API's base URL; "" is llm.DefaultBaseURL.
	OpenRouter string
	// ModelSimple and ModelComplex are the two roles' model ids.
	ModelSimple, ModelComplex string
	// Chat mounts the chat (/chat/...) and its panel in every page.
	Chat bool
	// HA is Home Assistant's in-cluster base URL: the ha-service
	// effector and the ha-since sensor, both bound to it so its token
	// goes nowhere else.
	HA string
	// Seed is what only the owner knows about the first loops.
	Seed seed.Config
	// Location is where "today" begins; nil is time.Local.
	Location *time.Location

	// HTTP, if set, is the client every outbound call uses (sensors,
	// effectors, the bridge, the model API) in place of each one's own
	// bounded client. Tests route it to fakes; nil in production.
	HTTP *http.Client
	// Now is the clock of the ledger, the pages and the model gate; nil
	// is time.Now. The ticker in cmd/homeostat reads the wall clock.
	Now func() time.Time
}

// App is the wired program, minus the listener and the ticker.
type App struct {
	Store   *ledger.Ledger
	Secrets sensor.DirSecrets
	Engine  *engine.Engine
	LLM     *llm.Client
	// Handler serves /healthz (unverified), the web and, with
	// Config.Chat, the chat.
	Handler http.Handler

	seed seed.Config
}

// sensorKind and effectorKind pair a kind's description with its
// implementation, so the registry the engine uses and the catalogue the
// chat and the web show come from one list and cannot drift apart.
type sensorKind struct {
	doc model.KindDoc
	s   sensor.Sensor // nil for self-report: never polled
}

type effectorKind struct {
	doc model.KindDoc
	e   effector.Effector
}

// New opens the ledger under c.Data and wires everything.
func New(c Config) (*App, error) {
	if c.Location == nil {
		c.Location = time.Local
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if err := os.MkdirAll(c.Data, 0o755); err != nil {
		return nil, err
	}
	store, err := ledger.Open(filepath.Join(c.Data, "homeostat.db"), ledger.WithNow(c.Now))
	if err != nil {
		return nil, err
	}
	secrets := sensor.DirSecrets(c.Secrets)

	hj, pr := httpjson.New(), prom.New()
	hj.Client, pr.Client = c.HTTP, c.HTTP
	hj.Now = c.Now
	notify := ntfy.New(c.Ntfy, c.Public)
	agents := agent.New(c.Parent, c.ParentPublic)
	tasks := task.New(c.Tasks, c.TasksPublic)
	tasks.Homeostat = c.Public
	if c.HTTP != nil {
		notify.Client, agents.Client, tasks.Client = c.HTTP, c.HTTP, c.HTTP
	}
	hass, haSince := ha.New(c.HA), hasince.New(c.HA)
	haSince.Now = c.Now
	if c.HTTP != nil {
		hass.Client, haSince.Client = c.HTTP, c.HTTP
	}
	sensors := []sensorKind{
		{httpjson.Doc, hj},
		{prom.Doc, pr},
		{self.Doc, self.New(store, c.Location)},
		{sensor.SelfReportDoc, nil},
		{hasince.Doc, haSince},
	}
	effectors := []effectorKind{
		{ntfy.Doc, notify},
		{agent.Doc, agents},
		{task.Doc, tasks},
		{ha.Doc, hass},
	}
	sreg, ereg := sensor.Registry{}, effector.Registry{}
	var sdocs, edocs []model.KindDoc
	for _, k := range sensors {
		if k.s != nil {
			sreg[k.doc.Name] = k.s
		}
		sdocs = append(sdocs, k.doc)
	}
	for _, k := range effectors {
		if k.doc.Actuates != k.e.Actuates() {
			store.Close()
			return nil, fmt.Errorf("effector %s: its Doc says actuates=%v, the code %v", k.doc.Name, k.doc.Actuates, k.e.Actuates())
		}
		ereg[k.doc.Name] = k.e
		edocs = append(edocs, k.doc)
	}

	eng := engine.New(engine.Options{
		Store:     store,
		Sensors:   sreg,
		Effectors: ereg,
		Secrets:   secrets,
		Location:  c.Location,
		// No Word: the tick stays model-free (invariant 12).
	})

	ai := &llm.Client{
		BaseURL: c.OpenRouter,
		Key:     func() (string, error) { return secrets.Secret(seed.SecretOpenRouter) },
		HTTP:    c.HTTP,
		Roles:   llm.Roles{Simple: c.ModelSimple, Complex: c.ModelComplex},
		// Gate reads the tokens loop from the store only (a dry run
		// never calls a sensor; engine's TestModelsAllowedNeverReadsASensor),
		// so it costs no network per call. Bound it anyway: it is a query.
		Gate: func() bool {
			gctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			return eng.ModelsAllowed(gctx, c.Now())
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

	// The only Verifier: the identity bridge (invariant 2).
	verifier := authz.Bridge{URL: c.Bridge, Group: c.Group, HTTP: c.HTTP}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	web.New(web.Options{
		Engine:    eng,
		Store:     store,
		Verifier:  verifier,
		Secrets:   secrets,
		Kinds:     web.Kinds{Sensors: sdocs, Effectors: edocs},
		Location:  c.Location,
		ChatPanel: c.Chat,
		Now:       c.Now,
	}).Mount(mux)
	if c.Chat {
		chat.New(chat.Options{
			Engine:   eng,
			Store:    store,
			LLM:      ai,
			Verifier: verifier,
			Kinds:    chat.Kinds{Sensors: sdocs, Effectors: edocs},
			Secrets:  secrets,
			Repos:    agentRepos(c.Seed.ForgeRepo),
			Location: c.Location,
			Now:      c.Now,
		}).Mount(mux)
	}

	return &App{Store: store, Secrets: secrets, Engine: eng, LLM: ai, Handler: mux, seed: c.Seed}, nil
}

// agentRepos is the list of repositories an agent can be opened on:
// the forge's name of this one, if it is set (one forge, one repository
// today).
func agentRepos(forge string) []string {
	if forge == "" {
		return nil
	}
	return []string{forge}
}

// Install raises the seed proposals the ledger has not seen; it is safe
// on every boot.
func (a *App) Install(ctx context.Context) (int, error) {
	return seed.Install(ctx, a.Store, a.seed)
}

// Close closes the ledger.
func (a *App) Close() error {
	if a.Store == nil {
		return errors.New("app: not open")
	}
	return a.Store.Close()
}
