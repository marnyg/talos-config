package inbox

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"

	"github.com/marnyg/talos-config/tasks/ecs"
	"github.com/marnyg/talos-config/tasks/systems/core"
	"github.com/marnyg/talos-config/tasks/web"
)

//go:embed templates/*.html
var templates embed.FS

var tplPanel = template.Must(template.New("panel.html").Funcs(web.Funcs).ParseFS(templates, "templates/panel.html"))

// maxRequest bounds a POST /inbox body: a title, a body, two labels.
const maxRequest = 64 << 10

// Request is POST /inbox's JSON body.
type Request struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	From  string `json:"from"`
	Ref   string `json:"ref,omitempty"`
}

// Response is POST /inbox's 201 answer. URL is the task's path in this
// app; the sender knows the public base it reaches the app by, this
// app does not.
type Response struct {
	ID  ecs.EntityID `json:"id"`
	URL string       `json:"url"`
}

// Mount serves the inbox endpoint and contributes the Source panel and
// the "from …" gloss on core.Created.
//
//	POST /inbox   {title, body, from, ref} → 201 {id, url}
//
// No auth of its own, like every view here: the Ingress carries the
// admins gate, and an in-cluster caller reaching tasks.tasks.svc:8080
// is trusted by reachability (see domain-model.md, "Inbox").
func (System) Mount(mux *http.ServeMux, w *ecs.World) {
	mux.Handle("POST /inbox", Handler(w))
	web.RegisterGloss(Gloss)
	web.RegisterPanel(web.Panel{Name: "Source", Render: Panel})
}

// Handler is POST /inbox. Unknown fields are refused, not dropped: a
// sender that thinks it can set tags or state should hear no.
func Handler(w *ecs.World) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		dec := json.NewDecoder(http.MaxBytesReader(rw, r.Body, maxRequest))
		dec.DisallowUnknownFields()
		var req Request
		if err := dec.Decode(&req); err != nil {
			web.Fail(rw, errors.New("inbox: body must be JSON {title, body, from, ref}"), http.StatusBadRequest)
			return
		}
		id, err := Submit(w, req.Title, req.Body, Source{From: req.From, Ref: req.Ref})
		if err != nil {
			web.Fail(rw, err, http.StatusBadRequest)
			return
		}
		resp := Response{ID: id, URL: "/tasks/" + string(id)}
		rw.Header().Set("Content-Type", "application/json")
		rw.Header().Set("Location", resp.URL)
		rw.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(rw).Encode(resp)
	})
}

// Gloss tells where a task came from on its core.Created line.
func Gloss(ev ecs.Event, _ ecs.Reader) (string, bool) {
	if !ev.Is(core.Name, core.EvCreated) {
		return "", false
	}
	var p struct {
		Source *Source `json:"source"`
	}
	if ev.Decode(&p) != nil || p.Source == nil {
		return "", false
	}
	return p.Source.String(), true
}

// String is the one wording of a source: "from homeostat: <ref>".
func (s Source) String() string {
	if s.Ref == "" {
		return "from " + s.From
	}
	return "from " + s.From + ": " + s.Ref
}

// Panel renders the task's Source, or nothing for a task the user made.
func Panel(w *ecs.World, id ecs.EntityID) (template.HTML, error) {
	var (
		src Source
		ok  bool
	)
	w.Read(func(r ecs.Reader) { src, ok = Load(r, id) })
	if !ok {
		return "", nil
	}
	data := map[string]any{"From": src.From, "Ref": src.Ref}
	// Link only what is plainly a web address; anything else is shown
	// as text. html/template would neuter a javascript: URL anyway.
	if u, err := url.Parse(src.Ref); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		data["Link"] = src.Ref
	}
	var buf bytes.Buffer
	if err := tplPanel.Execute(&buf, data); err != nil {
		return "", err
	}
	return template.HTML(buf.String()), nil
}
