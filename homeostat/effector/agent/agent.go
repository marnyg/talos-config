// Package agent is the agent effector kind: it opens a coding session
// at the parent actor (sap's agent/parent, in-cluster
// http://sap-parent.sap.svc) with a prompt the grant spells out.
//
// A loop's grant gives a template with a handful of the loop's values
// filled in — never a record a sensor read (invariant 6): the session
// runs a hosted model. An agent on demand (agent.once) gives the prompt
// the owner approved on a card, sent verbatim. The credential is the NAME of a mounted
// secret (invariant 4); its value appears only in the request header.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/model"
)

// Kind is the grant's effector name for this kind.
const Kind = "agent"

// DefaultSecret names the secret holding the parent's bearer token when
// a grant has no "secret" param.
const DefaultSecret = "parent-token"

// Doc is this kind as the chat and the Integrity page describe it.
var Doc = model.KindDoc{
	Name: Kind,
	Doc:  "open a coding-agent session at the parent actor with a prompt the grant spells out",
	Params: map[string]string{
		"prompt": "the session's prompt (required); placeholders {title} {why} {value} {unit} {comfort} {x}",
		"secret": "NAME of the mounted secret with the parent's token (default " + DefaultSecret + ")",
		"repo":   "repository the session works in",
		"ref":    "git ref to start from",
		"branch": "branch to push to",
		"title":  "the session's title",
	},
	Actuates: true,
}

// Effector submits one session per act.
type Effector struct {
	// Parent is the parent actor's API base URL.
	Parent string
	// Public is the parent's base URL as the human reaches it; the
	// session page /s/{id} is under it.
	Public string
	Client *http.Client
}

var _ effector.Effector = (*Effector)(nil)

// New returns an Effector with a bounded client: a hung parent must not
// hold a tick.
func New(parent, public string) *Effector {
	return &Effector{
		Parent: strings.TrimRight(parent, "/"),
		Public: strings.TrimRight(public, "/"),
		Client: &http.Client{Timeout: 20 * time.Second},
	}
}

func (*Effector) Actuates() bool { return true }

// taskRequest mirrors sap's child.TaskRequest, the body of
// POST /api/sessions.
type taskRequest struct {
	Prompt string `json:"prompt"`
	Repo   string `json:"repo,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Branch string `json:"branch,omitempty"`
	Title  string `json:"title,omitempty"`
}

// Prompt fills the template's placeholders {title} {why} {value} {unit}
// {comfort} {x}. Nothing else about the loop reaches the session.
func Prompt(tmpl string, req effector.Request) string {
	num := func(v float64) string { return strconv.FormatFloat(v, 'g', 6, 64) }
	comfort := ""
	if b := req.Loop.Band; b != nil {
		comfort = num(b.Comfort)
	}
	return strings.NewReplacer(
		"{title}", req.Loop.Title,
		"{why}", req.Loop.Why,
		"{value}", num(req.Estimate.Value),
		"{unit}", req.Loop.Unit,
		"{comfort}", comfort,
		"{x}", strconv.FormatFloat(req.X, 'f', 2, 64),
	).Replace(tmpl)
}

// Do submits the session. Grant params: prompt (required), secret,
// repo, ref, branch, title.
func (e *Effector) Do(ctx context.Context, req effector.Request, s model.Secrets) (effector.Result, error) {
	p := req.Grant.Params
	if p["prompt"] == "" {
		return effector.Result{}, fmt.Errorf("agent: grant has no prompt")
	}
	name := p["secret"]
	if name == "" {
		name = DefaultSecret
	}
	var tok string
	if s != nil {
		// The resolver's own error is dropped: only the name is ours
		// to repeat.
		if t, err := s.Secret(name); err == nil {
			tok = t
		}
	}
	if tok == "" {
		return effector.Result{}, fmt.Errorf("agent: secret %q: not mounted or empty", name)
	}

	prompt := p["prompt"]
	if !req.Verbatim {
		prompt = Prompt(prompt, req) // a loop's grant: a template
	}
	body, err := json.Marshal(taskRequest{
		Prompt: prompt,
		Repo:   p["repo"],
		Ref:    p["ref"],
		Branch: p["branch"],
		Title:  p["title"],
	})
	if err != nil {
		return effector.Result{}, fmt.Errorf("agent: %w", err)
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, e.Parent+"/api/sessions", bytes.NewReader(body))
	if err != nil {
		return effector.Result{}, fmt.Errorf("agent: %w", err)
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Authorization", "Bearer "+tok)
	resp, err := e.Client.Do(hr)
	if err != nil {
		// *url.Error carries method and URL, never headers.
		return effector.Result{}, fmt.Errorf("agent: submit session: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		// The body is not quoted: it may echo the prompt.
		return effector.Result{}, fmt.Errorf("agent: submit session: status %d", resp.StatusCode)
	}
	var sess struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&sess); err != nil || sess.ID == "" {
		return effector.Result{}, fmt.Errorf("agent: submit session: answer has no session id")
	}
	return effector.Result{Ref: e.Public + "/s/" + sess.ID, Detail: "session " + sess.Status}, nil
}
