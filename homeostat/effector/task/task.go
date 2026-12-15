// Package task is the task effector kind: it hands one-off work the
// owner approved ("buy and install a fridge camera") to the tasks app
// (k8s/apps/tasks, in-cluster http://tasks.tasks.svc:8080) through its
// inbox, and carries where it came from — the loop's URL — as the
// task's source. The homeostat keeps no queue of emitted work
// (invariant 11): once the task exists, it is the tasks app's.
//
// The title and body are the grant's templates with a handful of the
// loop's values filled in, or the already-worded req.Text — never a
// record a sensor read (invariant 6). The tasks app has no auth of its
// own; in-cluster callers are trusted by reachability, so no
// credential is involved here.
package task

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/effector/agent"
	"github.com/marnyg/talos-config/homeostat/model"
)

// Kind is the grant's effector name for this kind.
const Kind = "task"

// From is how the tasks app names this sender (inbox.Source.from).
const From = "homeostat"

// DefaultTitle is the title template of a grant without a "title" param.
const DefaultTitle = "{title}"

// Doc is this kind as the chat and the Integrity page describe it.
var Doc = model.KindDoc{
	Name: Kind,
	Doc:  "hand one-off work to the tasks app's inbox, linked back to the loop",
	Params: map[string]string{
		"title": "title template (default {title}); placeholders as for agent's prompt",
		"body":  "body template (default: the worded message)",
	},
	Actuates: true,
}

// Effector creates one task per act.
type Effector struct {
	// Tasks is the tasks app's base URL as this pod reaches it.
	Tasks string
	// Public is the tasks app's base URL as the human reaches it; the
	// task page /tasks/{id} is under it.
	Public string
	// Homeostat is the homeostat's own base URL as the human reaches
	// it; a task's source ref is its loop page /loops/{id} under it.
	// Empty leaves the ref a bare path.
	Homeostat string
	Client    *http.Client
}

var _ effector.Effector = (*Effector)(nil)

// New returns an Effector with a bounded client: a hung tasks app must
// not hold a tick. Set Homeostat for absolute loop links.
func New(tasks, public string) *Effector {
	return &Effector{
		Tasks:  strings.TrimRight(tasks, "/"),
		Public: strings.TrimRight(public, "/"),
		Client: &http.Client{Timeout: 10 * time.Second},
	}
}

func (*Effector) Actuates() bool { return true }

// inboxRequest mirrors the tasks app's inbox.Request, the body of
// POST /inbox.
type inboxRequest struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	From  string `json:"from"`
	Ref   string `json:"ref"`
}

// Do creates the task. Grant params: title (template, default
// "{title}"), body (template, default req.Text). Placeholders are
// agent.Prompt's.
func (e *Effector) Do(ctx context.Context, req effector.Request, _ model.Secrets) (effector.Result, error) {
	p := req.Grant.Params
	title := p["title"]
	if title == "" {
		title = DefaultTitle
	}
	body := req.Text
	if p["body"] != "" {
		body = agent.Prompt(p["body"], req)
	}
	in := inboxRequest{
		Title: strings.TrimSpace(agent.Prompt(title, req)),
		Body:  body,
		From:  From,
		Ref:   strings.TrimRight(e.Homeostat, "/") + "/loops/" + string(req.Loop.ID),
	}
	if in.Title == "" {
		return effector.Result{}, fmt.Errorf("task: title template %q is empty for loop %q", title, req.Loop.ID)
	}

	raw, err := json.Marshal(in)
	if err != nil {
		return effector.Result{}, fmt.Errorf("task: %w", err)
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, e.Tasks+"/inbox", bytes.NewReader(raw))
	if err != nil {
		return effector.Result{}, fmt.Errorf("task: %w", err)
	}
	hr.Header.Set("Content-Type", "application/json")
	resp, err := e.Client.Do(hr)
	if err != nil {
		// *url.Error carries method and URL, never the body.
		return effector.Result{}, fmt.Errorf("task: create task: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		// The body is not quoted: the inbox's 400 may echo our words.
		return effector.Result{}, fmt.Errorf("task: create task: status %d", resp.StatusCode)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&created); err != nil || created.ID == "" {
		return effector.Result{}, fmt.Errorf("task: create task: answer has no task id")
	}
	return effector.Result{Ref: e.Public + "/tasks/" + url.PathEscape(created.ID), Detail: "task " + created.ID}, nil
}
