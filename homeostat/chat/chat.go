// Package chat is the conversation the owner has with the system: asking
// what is going on, and saying in plain words what they want so that a
// model drafts it as a proposal for them to decide (domain model,
// "Models" and "Surfaces: Chat").
//
// The model reads through tools over estimates, observation values and
// the ledger, and writes exactly one thing: a proposal (invariant 7). It
// is given values and metadata, never a sensor's payload or a secret's
// content (invariant 6): it sees mounted secret NAMES only, and this
// package holds no way to read one. Purpose is never written here: the
// package keeps the Store only through a narrower interface with no
// Decree, Decide or Witness, and a source test holds it to that
// (invariant 2). A proposal reaches the owner as the card the web
// package serves at /decisions/{id}/card, whose buttons post to web.
//
// Reads are not verified in-app, like every gated Service in this
// cluster: the Ingress gate covers devices and pods are trusted by
// reachability. The panel is the exception that proves it: it shows a
// person's conversation, so it is shown only to a verified Human. Every
// write (send, reset) needs a Human from the Verifier and passes the
// same-origin rule, because the gateway signs a token for any request
// the owner's device sends, including one a hostile page makes it send.
//
// Conversations live in memory, per Human.Name(), capped; a restart
// forgets them, and the panel says so.
package chat

import (
	"context"
	_ "embed"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/llm"
	"github.com/marnyg/talos-config/homeostat/model"
)

// Options wires a Chat. Engine, Store, LLM and Verifier are required.
type Options struct {
	Engine   *engine.Engine
	Store    model.Store
	LLM      *llm.Client
	Verifier authz.Verifier
	// Kinds is what the deployment's code can sense and do with; a
	// drafted loop may bind only to these (invariant 4).
	Kinds Kinds
	// Secrets lists the mounted secret NAMES (sensor.DirSecrets does).
	Secrets interface{ Names() []string }
	// Location is for times shown to the model and the owner; nil means UTC.
	Location *time.Location
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Kinds is the code side of the footprint: sensor and effector kinds
// and the params each understands.
type Kinds struct {
	Sensors   []Kind
	Effectors []Kind
}

// Kind is one sensor or effector kind.
type Kind struct {
	Name string `json:"name"`
	// Doc is one line on what the kind does.
	Doc string `json:"doc,omitempty"`
	// Params maps each param to what it means. A credential param
	// takes a secret NAME, never a value.
	Params map[string]string `json:"params,omitempty"`
	// Actuates is false for an effector that only tells the human.
	Actuates bool `json:"actuates,omitempty"`
}

// store is all of model.Store this package may touch: no Decree,
// Decide or Witness (invariants 2 and 7).
type store interface {
	Append(ctx context.Context, e model.Event) (model.Event, error)
	Events(ctx context.Context, f model.EventFilter) ([]model.Event, error)
	Observations(ctx context.Context, loop model.LoopID, since time.Time, limit int) ([]model.Observation, error)
	State(ctx context.Context) (model.State, error)
}

// Chat serves /chat/... over one store.
type Chat struct {
	engine   *engine.Engine
	store    store
	llm      *llm.Client
	verifier authz.Verifier
	kinds    Kinds
	secrets  interface{ Names() []string }
	loc      *time.Location
	now      func() time.Time

	mu    sync.Mutex
	convs map[string]*conv
	order []string // names, least recently used first
}

// Limits on what memory and one turn may hold.
const (
	maxConvs       = 16   // people (devices) remembered
	maxEntries     = 60   // transcript entries per conversation
	maxHistory     = 20   // user/assistant messages resent to the model
	maxInput       = 4000 // bytes of one message from the owner
	maxSteps       = 8    // model calls per role per turn
	maxOpenByModel = 5    // open proposals a model may have raised
)

func New(o Options) *Chat {
	if o.Location == nil {
		o.Location = time.UTC
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Secrets == nil {
		o.Secrets = noSecrets{}
	}
	return &Chat{
		engine: o.Engine, store: o.Store, llm: o.LLM, verifier: o.Verifier,
		kinds: o.Kinds, secrets: o.Secrets, loc: o.Location, now: o.Now,
		convs: map[string]*conv{},
	}
}

type noSecrets struct{}

func (noSecrets) Names() []string { return nil }

// Mount registers the chat routes.
func (c *Chat) Mount(mux *http.ServeMux) {
	mux.HandleFunc("GET /chat/panel", c.panel)
	mux.HandleFunc("GET /chat/chat.js", c.script)
	mux.HandleFunc("POST /chat/send", c.send)
	mux.HandleFunc("POST /chat/reset", c.reset)
}

// ---- identity -------------------------------------------------------

// sameOrigin is the rule every write passes: a browser that says where
// a request came from must say it came from this host. A client that
// says nothing (the ntfy app, curl) passes; the token still gates it.
func sameOrigin(r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || u.Host != r.Host {
			return false
		}
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return true
	}
	return false
}

// human answers 401 (no person), 403 (not in the group or another
// site) or 502 (the bridge could not be asked) and returns false unless the request is a
// verified, same-origin write.
func (c *Chat) human(w http.ResponseWriter, r *http.Request) (authz.Human, bool) {
	if !sameOrigin(r) {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return authz.Human{}, false
	}
	h, err := c.verify(r)
	switch {
	case err == nil:
		return h, true
	case errors.Is(err, authz.ErrForbidden):
		http.Error(w, "this device is verified, but it is not in the admins group", http.StatusForbidden)
	case errors.Is(err, authz.ErrNotHuman):
		http.Error(w, "sign in on a device of the admins group", http.StatusUnauthorized)
	default:
		http.Error(w, "the identity bridge did not answer, so nobody could be verified; try again", http.StatusBadGateway)
	}
	return authz.Human{}, false
}

func (c *Chat) verify(r *http.Request) (authz.Human, error) {
	if c.verifier == nil {
		return authz.Human{}, authz.ErrNotHuman
	}
	h, err := c.verifier.Verify(r)
	if err != nil {
		return authz.Human{}, err
	}
	if !h.Valid() {
		return authz.Human{}, authz.ErrNotHuman
	}
	return h, nil
}

// ---- conversations --------------------------------------------------

// entry is one line of a transcript as the panel shows it.
type entry struct {
	Kind string // user | assistant | tool | card | error
	Text string
	// Card is the proposal id, for Kind "card".
	Card string
}

type conv struct {
	entries []entry
	// history is what the model is resent: the owner's words and the
	// final answers, without tool traffic (it is re-read each turn).
	history []llm.Message
	busy    bool
}

// convLocked returns the person's conversation, making it if needed, and
// marks it most recently used. The caller holds c.mu.
func (c *Chat) convLocked(name string) *conv {
	cv := c.convs[name]
	if cv == nil {
		cv = &conv{}
		c.convs[name] = cv
	}
	for i, n := range c.order {
		if n == name {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	c.order = append(c.order, name)
	for len(c.order) > maxConvs {
		old := c.order[0]
		if c.convs[old] != nil && c.convs[old].busy {
			break
		}
		delete(c.convs, old)
		c.order = c.order[1:]
	}
	return cv
}

func (cv *conv) add(e entry) {
	cv.entries = append(cv.entries, e)
	if n := len(cv.entries) - maxEntries; n > 0 {
		cv.entries = append([]entry(nil), cv.entries[n:]...)
	}
}

func (cv *conv) remember(m llm.Message) {
	cv.history = append(cv.history, m)
	if n := len(cv.history) - maxHistory; n > 0 {
		cv.history = append([]llm.Message(nil), cv.history[n:]...)
	}
}

// ---- handlers -------------------------------------------------------

//go:embed panel.html
var panelHTML string

//go:embed chat.js
var chatJS string

var panelTmpl = template.Must(template.New("panel").Parse(panelHTML))

type panelData struct {
	Signed  bool
	Entries []entry
	Script  template.JS
}

func (c *Chat) panel(w http.ResponseWriter, r *http.Request) {
	d := panelData{Script: template.JS(chatJS)}
	// A transcript is a person's: shown only to them (see package doc).
	if h, err := c.verify(r); err == nil {
		d.Signed = true
		c.mu.Lock()
		if cv := c.convs[h.Name()]; cv != nil {
			d.Entries = append([]entry(nil), cv.entries...)
		}
		c.mu.Unlock()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := panelTmpl.Execute(w, d); err != nil {
		http.Error(w, "panel: "+err.Error(), http.StatusInternalServerError)
	}
}

func (c *Chat) script(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	_, _ = w.Write([]byte(chatJS))
}

func (c *Chat) reset(w http.ResponseWriter, r *http.Request) {
	h, ok := c.human(w, r)
	if !ok {
		return
	}
	c.mu.Lock()
	if cv := c.convs[h.Name()]; cv != nil && cv.busy {
		c.mu.Unlock()
		http.Error(w, "a reply is still being written", http.StatusConflict)
		return
	}
	delete(c.convs, h.Name())
	c.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}
