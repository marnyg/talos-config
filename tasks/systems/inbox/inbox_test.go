// Tests pin that provenance rides the one core.Created (invariant 2),
// that logs from before inbox replay exactly as they did, and the
// POST /inbox contract the homeostat's task effector speaks.
package inbox

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/tasks/ecs"
	"github.com/marnyg/talos-config/tasks/systems/core"
	"github.com/marnyg/talos-config/tasks/web"
)

var t0 = time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

func world(t *testing.T, lg *ecs.MemLog, systems ...ecs.System) *ecs.World {
	t.Helper()
	w, err := ecs.New(lg, systems...)
	if err != nil {
		t.Fatal(err)
	}
	w.Now = func() time.Time { return t0 }
	return w
}

const loopURL = "https://homeostat.gw.mesh.internal/loops/fridge"

func TestSubmit(t *testing.T) {
	lg := &ecs.MemLog{}
	w := world(t, lg, core.System{}, System{})
	id, err := Submit(w, " buy a fridge camera ", "and install it", Source{From: " homeostat ", Ref: loopURL})
	if err != nil {
		t.Fatal(err)
	}
	if len(lg.Events) != 1 {
		t.Fatalf("one action appended %d events, want 1", len(lg.Events))
	}
	ev := lg.Events[0]
	if ev.Name() != "core.Created" || ev.Entity != id {
		t.Errorf("event = %s on %s", ev.Name(), ev.Entity)
	}
	want := `{"title":"buy a fridge camera","body":"and install it","source":{"from":"homeostat","ref":"` + loopURL + `"}}`
	if string(ev.Payload) != want {
		t.Errorf("payload\n got %s\nwant %s", ev.Payload, want)
	}
	w.Read(func(r ecs.Reader) {
		task, ok := core.Load(r, id)
		if !ok || task.Title != "buy a fridge camera" || task.Body != "and install it" || len(task.Tags) != 0 {
			t.Errorf("task = %+v", task)
		}
		if src, ok := Load(r, id); !ok || src != (Source{From: "homeostat", Ref: loopURL}) {
			t.Errorf("source = %+v, %v", src, ok)
		}
	})
}

func TestRejectStoresNothing(t *testing.T) {
	for _, tc := range []struct {
		name, title string
		src         Source
	}{
		{"no from", "x", Source{Ref: loopURL}},
		{"blank from", "x", Source{From: "  "}},
		{"from with space", "x", Source{From: "home ostat"}},
		{"long from", "x", Source{From: strings.Repeat("a", maxFrom+1)}},
		{"long ref", "x", Source{From: "homeostat", Ref: strings.Repeat("a", maxRef+1)}},
		{"empty title", "  ", Source{From: "homeostat"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lg := &ecs.MemLog{}
			w := world(t, lg, core.System{}, System{})
			if _, err := Submit(w, tc.title, "", tc.src); err == nil {
				t.Error("accepted")
			}
			if len(lg.Events) != 0 {
				t.Errorf("stored %d events", len(lg.Events))
			}
		})
	}
}

// The reducer validates too: a hand-raised Created with a bad source
// is refused whole, so the log never holds one.
func TestReducerRejectsBadSource(t *testing.T) {
	lg := &ecs.MemLog{}
	w := world(t, lg, core.System{}, System{})
	_, err := w.Raise(core.Name, core.EvCreated, ecs.NewEntityID(), core.Created{Title: "x", Source: json.RawMessage(`{"ref":"r"}`)})
	if err == nil || len(lg.Events) != 0 {
		t.Errorf("err = %v, events = %d", err, len(lg.Events))
	}
	if _, err := w.Raise(Name, "Anything", "e", nil); err == nil {
		t.Error("inbox has no events of its own; one was accepted")
	}
}

// A browser-made task does not change shape: core.Create's payload
// has no source key, as before inbox existed.
func TestCoreCreateUnchanged(t *testing.T) {
	lg := &ecs.MemLog{}
	w := world(t, lg, core.System{}, System{})
	id, err := core.Create(w, "plain", "", "home")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(lg.Events[0].Payload), `{"title":"plain","tags":["home"]}`; got != want {
		t.Errorf("payload = %s, want %s", got, want)
	}
	w.Read(func(r ecs.Reader) {
		if r.Has(id, SourceKind) {
			t.Error("user-made task got a Source")
		}
	})
}

// snapshot is every component of every kind, for comparing worlds.
func snapshot(w *ecs.World, kinds ...ecs.Kind) map[ecs.Kind]map[ecs.EntityID]string {
	out := map[ecs.Kind]map[ecs.EntityID]string{}
	w.Read(func(r ecs.Reader) {
		for _, k := range kinds {
			for _, e := range r.Entities(k) {
				raw, _ := r.Get(e, k)
				if out[k] == nil {
					out[k] = map[ecs.EntityID]string{}
				}
				out[k][e] = string(raw)
			}
		}
	})
	return out
}

// A log written before inbox existed replays to the same core state
// with inbox registered as without, and attaches no Source. A log with
// sourced tasks replays too — even in a build without inbox, since
// core never reads `source`.
func TestReplay(t *testing.T) {
	coreKinds := core.System{}.Kinds()
	old := []ecs.Event{
		{Seq: 1, At: t0, System: "core", Type: "Created", Entity: "a", Payload: json.RawMessage(`{"title":"old","body":"b","tags":["home"]}`)},
		{Seq: 2, At: t0, System: "core", Type: "Created", Entity: "b", Payload: json.RawMessage(`{"title":"older"}`)},
		{Seq: 3, At: t0, System: "core", Type: "Done", Entity: "b"},
		{Seq: 4, At: t0, System: "core", Type: "Tagged", Entity: "a", Payload: json.RawMessage(`{"tag":"work"}`)},
	}
	before := snapshot(world(t, &ecs.MemLog{Events: old}, core.System{}), coreKinds...)
	after := world(t, &ecs.MemLog{Events: old}, core.System{}, System{})
	if got := snapshot(after, coreKinds...); !reflect.DeepEqual(got, before) {
		t.Errorf("core state changed by registering inbox\n got %v\nwant %v", got, before)
	}
	if got := snapshot(after, SourceKind); len(got) != 0 {
		t.Errorf("old log grew sources: %v", got)
	}

	sourced := append(old, ecs.Event{Seq: 5, At: t0, System: "core", Type: "Created", Entity: "c",
		Payload: json.RawMessage(`{"title":"camera","source":{"from":"homeostat","ref":"` + loopURL + `"}}`)})
	w := world(t, &ecs.MemLog{Events: sourced}, core.System{}, System{})
	w.Read(func(r ecs.Reader) {
		if src, ok := Load(r, "c"); !ok || src.From != "homeostat" || src.Ref != loopURL {
			t.Errorf("replayed source = %+v, %v", src, ok)
		}
	})
	bare := world(t, &ecs.MemLog{Events: sourced}, core.System{})
	bare.Read(func(r ecs.Reader) {
		if task, ok := core.Load(r, "c"); !ok || task.Title != "camera" {
			t.Errorf("core alone replayed %+v, %v", task, ok)
		}
	})
}

func post(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/inbox", strings.NewReader(body)))
	return rec
}

func TestHandler(t *testing.T) {
	lg := &ecs.MemLog{}
	w := world(t, lg, core.System{}, System{})
	h := Handler(w)

	rec := post(t, h, `{"title":"buy a fridge camera","body":"why: food waste","from":"homeostat","ref":"`+loopURL+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.ID == "" {
		t.Fatalf("answer %s: %v", rec.Body, err)
	}
	if resp.URL != "/tasks/"+string(resp.ID) || rec.Header().Get("Location") != resp.URL {
		t.Errorf("url = %q, Location = %q", resp.URL, rec.Header().Get("Location"))
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	w.Read(func(r ecs.Reader) {
		task, _ := core.Load(r, resp.ID)
		src, _ := Load(r, resp.ID)
		if task.Body != "why: food waste" || src.From != "homeostat" {
			t.Errorf("task %+v from %+v", task, src)
		}
	})

	for name, body := range map[string]string{
		"not json":      `title=x`,
		"unknown field": `{"title":"x","from":"homeostat","tags":["home"]}`,
		"no from":       `{"title":"x"}`,
		"no title":      `{"from":"homeostat"}`,
		"too big":       `{"title":"` + strings.Repeat("x", maxRequest) + `","from":"homeostat"}`,
	} {
		if rec := post(t, h, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
	if len(lg.Events) != 1 {
		t.Errorf("log has %d events, want the 1 accepted", len(lg.Events))
	}
}

// One test mounts: Mount registers into web's package-level lists.
func TestMountGlossAndPanel(t *testing.T) {
	w := world(t, &ecs.MemLog{}, core.System{}, System{})
	mux := http.NewServeMux()
	core.System{}.Mount(mux, w)
	System{}.Mount(mux, w)

	plain, _ := core.Create(w, "plain", "")
	sourced, _ := Submit(w, "camera", "", Source{From: "homeostat", Ref: loopURL})
	odd, _ := Submit(w, "odd", "", Source{From: "homeostat", Ref: "javascript:alert(1)"})

	told := map[ecs.EntityID]string{}
	w.Read(func(r ecs.Reader) {
		_ = w.History("", func(ev ecs.Event) { told[ev.Entity] = web.Tell(ev, r).Text })
	})
	if got, want := told[plain], "created as “plain”"; got != want {
		t.Errorf("plain story = %q, want %q", got, want)
	}
	if got, want := told[sourced], "created as “camera” — from homeostat: "+loopURL; got != want {
		t.Errorf("sourced story = %q, want %q", got, want)
	}

	if h, err := Panel(w, plain); err != nil || h != "" {
		t.Errorf("plain panel = %q, %v; want nothing", h, err)
	}
	if h, _ := Panel(w, sourced); !strings.Contains(string(h), `<a href="`+loopURL+`">`) {
		t.Errorf("sourced panel has no link: %s", h)
	}
	if h, _ := Panel(w, odd); strings.Contains(string(h), "<a ") {
		t.Errorf("non-web ref linked: %s", h)
	}

	// Through the mux: the route is mounted, and the detail page shows
	// the panel for a sourced task and no empty heading for a plain one.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/inbox", strings.NewReader(`{"title":"t","from":"homeostat"}`)))
	if rec.Code != http.StatusCreated {
		t.Errorf("mounted POST /inbox: %d", rec.Code)
	}
	page := func(id ecs.EntityID) string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tasks/"+string(id), nil))
		return rec.Body.String()
	}
	if p := page(sourced); !strings.Contains(p, "<h2>Source</h2>") {
		t.Error("sourced detail page lacks the Source panel")
	}
	if p := page(plain); strings.Contains(p, "<h2>Source</h2>") {
		t.Error("plain detail page shows an empty Source panel")
	}
}
