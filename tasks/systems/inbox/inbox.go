// Package inbox is the way in for work that does not come from this
// app's own forms: another in-cluster program (the homeostat, when the
// owner approves one-off work — its invariant 11) POSTs a task and says
// where it came from.
//
// Provenance is a component inbox owns (inbox.Source), not a tag:
// core.Tags is the user's vocabulary, written only from a user action
// (local invariant 7). The task is born in ONE event, core.Created
// carrying an opaque `source` (invariant 2); inbox reduces that event
// into its own kind, the way kanban reduces core.Done. Core does not
// know inbox exists; the arrow points at core.
package inbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/marnyg/talos-config/tasks/ecs"
	"github.com/marnyg/talos-config/tasks/systems/core"
)

// Name is the system namespace.
const Name = "inbox"

// SourceKind is the one component inbox owns, on the task entity.
const SourceKind ecs.Kind = "inbox.Source"

// Source is SourceKind's payload and core.Created's `source` object:
// which program sent the task (From) and its own pointer back to why
// (Ref — for the homeostat, the loop's URL). Both are the sender's
// words; inbox only checks they are there and bounded.
type Source struct {
	From string `json:"from"`
	Ref  string `json:"ref,omitempty"`
}

// Bounds on a sender's words: a label and a URL, not a document.
const (
	maxFrom = 64
	maxRef  = 2048
)

// ErrBadSource is returned for a source without a sender or over bounds.
var ErrBadSource = errors.New("inbox: bad source")

func (s Source) validate() error {
	switch {
	case s.From == "":
		return fmt.Errorf("%w: no from", ErrBadSource)
	case len(s.From) > maxFrom || strings.ContainsAny(s.From, " \t\n"):
		return fmt.Errorf("%w: from %q", ErrBadSource, s.From)
	case len(s.Ref) > maxRef:
		return fmt.Errorf("%w: ref longer than %d", ErrBadSource, maxRef)
	}
	return nil
}

// System implements ecs.System.
type System struct{}

func (System) Name() string      { return Name }
func (System) Kinds() []ecs.Kind { return []ecs.Kind{SourceKind} }

// Reduce attaches Source when a core.Created carries one. A Created
// without `source` — every event logged before inbox existed, and
// every task made in the browser — touches nothing here.
func (System) Reduce(ev ecs.Event, _ ecs.Reader, w ecs.Writer) error {
	switch {
	case ev.Is(core.Name, core.EvCreated):
		var p struct {
			Source *Source `json:"source"`
		}
		if err := ev.Decode(&p); err != nil {
			return err
		}
		if p.Source == nil {
			return nil
		}
		if err := p.Source.validate(); err != nil {
			return err
		}
		return w.Set(ev.Entity, SourceKind, *p.Source)
	case ev.System == Name:
		return fmt.Errorf("unknown event %s", ev.Name())
	}
	return nil
}

// Submit raises the one core.Created for a task from src. Inputs are
// trimmed; core rejects an empty title, inbox a bad source, and either
// rejection stores nothing.
func Submit(w *ecs.World, title, body string, src Source) (ecs.EntityID, error) {
	src.From, src.Ref = strings.TrimSpace(src.From), strings.TrimSpace(src.Ref)
	if err := src.validate(); err != nil {
		return "", err
	}
	raw, err := json.Marshal(src)
	if err != nil {
		return "", err
	}
	id := ecs.NewEntityID()
	_, err = w.Raise(core.Name, core.EvCreated, id, core.Created{
		Title:  strings.TrimSpace(title),
		Body:   strings.TrimSpace(body),
		Source: raw,
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// Load returns where task id came from, if it came through the inbox.
func Load(r ecs.Reader, id ecs.EntityID) (Source, bool) {
	return ecs.Get[Source](r, id, SourceKind)
}
