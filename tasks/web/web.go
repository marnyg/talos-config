// Package web is the shared HTML plumbing: one layout, a render
// helper, and the mount hook systems implement to expose views.
// Views are plain server-rendered forms (POST → redirect back).
package web

import (
	"embed"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/marnyg/talos-config/tasks/ecs"
)

//go:embed layout.html
var layoutFS embed.FS

// Mounter is implemented by systems that expose HTTP views.
type Mounter interface {
	Mount(mux *http.ServeMux, w *ecs.World)
}

// Panel is a fragment another system contributes to the task detail
// page. Registration lets core render dag's dependency editor without
// core depending on dag: the arrow stays view → owner.
type Panel struct {
	Name   string
	Render func(w *ecs.World, id ecs.EntityID) (template.HTML, error)
}

var panels []Panel

// RegisterPanel adds a detail-page panel; call from Mount.
func RegisterPanel(p Panel) { panels = append(panels, p) }

// Panels returns the registered panels in registration order.
func Panels() []Panel { return panels }

// Story is one event told in prose, plus the entities it touches so a
// per-task narrative can be filtered without knowing event shapes.
type Story struct {
	Text     string
	Entities []ecs.EntityID
}

// Narrator turns one of its own system's events into a Story; ok=false
// for events it does not own.
type Narrator func(ev ecs.Event, r ecs.Reader) (s Story, ok bool)

var narrators []Narrator

// RegisterNarrator adds a narrator; call from Mount. The event
// vocabulary stays with the system that owns it.
func RegisterNarrator(n Narrator) { narrators = append(narrators, n) }

// Chrome contributes keys to every page's data "Scope", "Scopes" —
// what the shared layout (nav) needs that web itself does not own.
// core registers the active-scope selector here so the layout can
// show it without web importing core.
type Chrome func(r *http.Request) map[string]any

var chromes []Chrome

// RegisterChrome adds a chrome contributor; call from Mount.
func RegisterChrome(c Chrome) { chromes = append(chromes, c) }

// Gloss adds a clause to the story of an event another system owns,
// for a system that reduces that event into its own kinds: inbox says
// "from homeostat" of a core.Created without core knowing inbox
// exists. ok=false when the system has nothing to add.
type Gloss func(ev ecs.Event, r ecs.Reader) (clause string, ok bool)

var glosses []Gloss

// RegisterGloss adds a gloss; call from Mount.
func RegisterGloss(g Gloss) { glosses = append(glosses, g) }

// Tell runs the narrators over ev (falling back to the raw event
// name), then appends every gloss's clause.
func Tell(ev ecs.Event, r ecs.Reader) Story {
	s := Story{Text: ev.Name(), Entities: []ecs.EntityID{ev.Entity}}
	for _, n := range narrators {
		if told, ok := n(ev, r); ok {
			s = told
			break
		}
	}
	for _, g := range glosses {
		if c, ok := g(ev, r); ok {
			s.Text += " — " + c
		}
	}
	return s
}

// Funcs are available to every page.
var Funcs = template.FuncMap{
	"date": func(t time.Time) string { return t.Local().Format("Mon 2 Jan") },
	"when": func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") },
	"q":    url.QueryEscape,
}

// Page parses files from fsys on top of the shared layout. Each page
// template must define "content"; executing the result renders the
// layout with it.
func Page(fsys fs.FS, files ...string) *template.Template {
	t := template.Must(template.New("layout").Funcs(Funcs).ParseFS(layoutFS, "layout.html"))
	return template.Must(t.ParseFS(fsys, files...))
}

// Render executes the page layout with data (a map[string]any or nil),
// merged with every registered Chrome's contribution for r.
func Render(w http.ResponseWriter, r *http.Request, t *template.Template, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	for _, c := range chromes {
		for k, v := range c(r) {
			data[k] = v
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, "layout.html", data); err != nil {
		log.Printf("render: %v", err)
	}
}

// Back redirects to ?back=, else the Referer, else fallback.
func Back(w http.ResponseWriter, r *http.Request, fallback string) {
	to := r.FormValue("back")
	if to == "" {
		to = r.Referer()
	}
	if to == "" {
		to = fallback
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// Fail writes a 4xx/5xx with the error text.
func Fail(w http.ResponseWriter, err error, code int) {
	log.Printf("http %d: %v", code, err)
	http.Error(w, err.Error(), code)
}
