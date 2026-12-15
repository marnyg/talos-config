// Package web is the owner's surface: Vitals, Decisions, a page per
// loop, Integrity — and every write the owner makes. It is where a
// person decides what the system may do (invariant 2) and checks what
// it did; everything it shows is derived from the ledger (invariant 1).
//
// Reads are not verified in-app: the Ingress gate admits only the
// owner's devices, and pods are trusted by reachability, like every
// gated Service in this cluster. Writes are verified here, each one:
// an authz.Human from Options.Verifier (401 without one, 403 when the
// device is not in the group, 502 when the bridge could not be asked) AND a same-origin request, because the
// gateway signs a token for anything the owner's device sends to this
// host — including a request a hostile page makes the browser send.
//
// Pages are server-rendered html/template with embedded assets: no
// CDN and no build step, since some mesh devices have no internet.
// Forms post and redirect back; app.js, when it runs, posts them with
// an HX-Request header instead and swaps in the fragment returned.
package web

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/model"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Kinds are the sensor and effector kinds built into this binary: what
// git allows the system to read and to do (invariant 4), as each kind's
// package describes it.
type Kinds struct {
	Sensors   []model.KindDoc
	Effectors []model.KindDoc
}

// names are the kind names of ks.
func names(ks []model.KindDoc) []string {
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = k.Name
	}
	return out
}

// Options wires the surface. Store, Engine and Verifier are required;
// a nil Verifier refuses every write.
type Options struct {
	Engine   *engine.Engine
	Store    model.Store
	Verifier authz.Verifier
	// Secrets lists the mounted credential names (sensor.DirSecrets).
	Secrets interface{ Names() []string }
	Kinds   Kinds
	// Location is for "today" and for times shown; nil means UTC.
	Location *time.Location
	// ChatPanel loads GET /chat/panel into every page's aside.
	ChatPanel bool
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Web serves the pages and the writes.
type Web struct {
	o     Options
	pages map[string]*template.Template
	frag  *template.Template
}

// New parses the templates; it panics on a template error, which is a
// bug in this package, not a runtime condition.
func New(o Options) *Web {
	if o.Location == nil {
		o.Location = time.UTC
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	w := &Web{o: o, pages: map[string]*template.Template{}}
	base := template.Must(template.New("").Funcs(w.funcs()).ParseFS(templateFS, "templates/layout.html", "templates/parts.html"))
	w.frag = base
	for _, p := range []string{"vitals", "decisions", "loop", "spec", "integrity", "error"} {
		w.pages[p] = template.Must(template.Must(base.Clone()).ParseFS(templateFS, "templates/"+p+".html"))
	}
	return w
}

// Mount registers every route on mux.
func (w *Web) Mount(mux *http.ServeMux) {
	static, _ := fs.Sub(staticFS, "static")
	// no-cache: the files are embedded (no modification time, no ETag),
	// and a deploy must reach the browser on the next load — a stale
	// app.js once kept a fixed bug alive in the owner's tab.
	files := http.StripPrefix("/static/", http.FileServerFS(static))
	mux.Handle("GET /static/", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(rw, r)
	}))

	mux.HandleFunc("GET /{$}", w.vitals)
	mux.HandleFunc("GET /decisions", w.decisions)
	mux.HandleFunc("GET /decisions/{id}/card", w.card)
	mux.HandleFunc("GET /loops", w.specForm)
	mux.HandleFunc("GET /loops/{id}", w.loop)
	mux.HandleFunc("GET /integrity", w.integrity)
	mux.HandleFunc("GET /integrity/ledger.jsonl", w.export)

	mux.HandleFunc("POST /decisions/{id}", w.write(w.decide))
	mux.HandleFunc("POST /loops", w.write(w.setLoop))
	mux.HandleFunc("POST /loops/{id}/report", w.write(w.report))
	mux.HandleFunc("POST /loops/{id}/done", w.write(w.loopDoneWrite))
	mux.HandleFunc("POST /loops/{id}/pause", w.write(w.flag(model.EvLoopPaused)))
	mux.HandleFunc("POST /loops/{id}/shadow", w.write(w.flag(model.EvLoopShadow)))
	mux.HandleFunc("POST /loops/{id}/retire", w.write(w.retire))
	mux.HandleFunc("POST /values", w.write(w.values))
	mux.HandleFunc("POST /acts/{act}/done", w.write(w.actOutcome(model.Done)))
	mux.HandleFunc("POST /acts/{act}/snooze", w.write(w.actOutcome(model.Snoozed)))
}

// ---- the write guard ------------------------------------------------

type writeFunc func(rw http.ResponseWriter, r *http.Request, who authz.Human)

// write is the only way a POST handler is reached: same origin first
// (no bridge call for a forged request), then a Human.
func (w *Web) write(h writeFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			http.Error(rw, "Refused: this request came from another site.", http.StatusForbidden)
			return
		}
		if w.o.Verifier == nil {
			http.Error(rw, "Refused: this server has no way to verify a person.", http.StatusUnauthorized)
			return
		}
		who, err := w.o.Verifier.Verify(r)
		switch {
		case err == nil && who.Valid():
		case errors.Is(err, authz.ErrForbidden):
			http.Error(rw, "Refused: this device is verified, but it is not in the admins group.", http.StatusForbidden)
			return
		case err == nil || errors.Is(err, authz.ErrNotHuman):
			http.Error(rw, "Refused: no verified person is behind this request.", http.StatusUnauthorized)
			return
		default:
			slog.Warn("homeostat web: verify", "path", r.URL.Path, "err", err)
			http.Error(rw, "Not saved: the identity bridge did not answer, so nobody could be verified. Try again.", http.StatusBadGateway)
			return
		}
		r.Body = http.MaxBytesReader(rw, r.Body, 1<<20)
		if err := r.ParseForm(); err != nil {
			http.Error(rw, "Refused: the form could not be read.", http.StatusBadRequest)
			return
		}
		h(rw, r, who)
	}
}

// sameOrigin: the gateway's token proves the device, not the page that
// made it send the request. A present Origin must name this host; a
// present Sec-Fetch-Site must say same-origin or none (typed or
// bookmarked). The ntfy app sends neither, and passes.
func sameOrigin(r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" {
		host, ok := strings.CutPrefix(o, "https://")
		if !ok {
			host, ok = strings.CutPrefix(o, "http://")
		}
		if !ok || host != r.Host {
			return false
		}
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return true
	}
	return false
}

func htmx(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// back is the local path a form asked to return to, or def.
func back(r *http.Request, def string) string {
	b := r.PostForm.Get("back")
	if strings.HasPrefix(b, "/") && !strings.HasPrefix(b, "//") && !strings.Contains(b, "\\") {
		return b
	}
	return def
}

// done answers a successful write: the fragment for app.js, else a
// redirect back.
func (w *Web) done(rw http.ResponseWriter, r *http.Request, def, fragment string, data any) {
	if htmx(r) && fragment != "" {
		w.render(rw, r, http.StatusOK, w.frag, fragment, data)
		return
	}
	http.Redirect(rw, r, back(r, def), http.StatusSeeOther)
}

// fail answers a refused or failed write in plain words: as text for
// app.js (it shows the text under the form), else as a page.
func (w *Web) fail(rw http.ResponseWriter, r *http.Request, status int, msg string) {
	if htmx(r) || r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/acts/") {
		http.Error(rw, msg, status)
		return
	}
	w.page(rw, r, status, "error", errorPage{Chrome: w.chrome(r, "Not done"), Message: msg, Back: back(r, "/")})
}

// ---- rendering ------------------------------------------------------

// Chrome is what the layout needs on every page.
type Chrome struct {
	Title     string
	Path      string
	Open      int // open decisions, for the nav
	ChatPanel bool
	Now       time.Time
}

func (w *Web) chrome(r *http.Request, title string) Chrome {
	c := Chrome{Title: title, Path: r.URL.Path, ChatPanel: w.o.ChatPanel, Now: w.now()}
	if st, err := w.o.Store.State(r.Context()); err == nil {
		for _, p := range st.Proposals {
			if p.Status == "open" {
				c.Open++
			}
		}
	}
	return c
}

func (w *Web) now() time.Time { return w.o.Now().In(w.o.Location) }

func (w *Web) page(rw http.ResponseWriter, r *http.Request, status int, name string, data any) {
	w.render(rw, r, status, w.pages[name], "layout", data)
}

// render executes into a buffer first, so a template error is a 500
// and never half a page.
func (w *Web) render(rw http.ResponseWriter, r *http.Request, status int, t *template.Template, name string, data any) {
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		slog.Error("homeostat web: render", "template", name, "path", r.URL.Path, "err", err)
		http.Error(rw, "This page could not be drawn; the error is in the server log.", http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	rw.WriteHeader(status)
	_, _ = buf.WriteTo(rw)
}

// broken answers a read whose data could not be loaded.
func (w *Web) broken(rw http.ResponseWriter, r *http.Request, err error) {
	slog.Error("homeostat web: read", "path", r.URL.Path, "err", err)
	w.page(rw, r, http.StatusInternalServerError, "error", errorPage{
		Chrome: w.chrome(r, "Unavailable"), Message: "The ledger could not be read: " + plain(err), Back: "/",
	})
}

type errorPage struct {
	Chrome
	Message string
	Back    string
}

func (w *Web) funcs() template.FuncMap {
	return template.FuncMap{
		"when": func(t time.Time) string {
			if t.IsZero() {
				return "—"
			}
			return t.In(w.o.Location).Format("Mon 2 Jan 15:04")
		},
		"iso": func(t time.Time) string { return t.In(w.o.Location).Format(time.RFC3339) },
		"ago": func(t time.Time) string { return ago(w.now(), t) },
		"num": num,
	}
}
