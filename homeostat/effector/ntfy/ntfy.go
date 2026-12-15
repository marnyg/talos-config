// Package ntfy is the notify effector kind: it tells the human, through
// the cluster's ntfy (k8s/apps/ntfy). It only informs — Actuates is
// false — so it is the one kind a remind-tier grant may use.
//
// The notification carries two HTTP action buttons, Done and Later.
// The phone's ntfy app performs them itself, through the device tunnel,
// so they land on the homeostat's mesh URL with the gateway-signed
// token: tapping Done is a human's self-report (invariant 2), never a
// pod's.
package ntfy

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
const Kind = effector.Notify

// Doc is this kind as the chat and the Integrity page describe it.
var Doc = model.KindDoc{
	Name: Kind,
	Doc:  "tell the human: a phone notification through ntfy, with Done and Later buttons; acts on nothing",
	Params: map[string]string{
		"topic":    "ntfy topic (default " + DefaultTopic + ")",
		"priority": "1-5 (default 4 in breach, else 3)",
		"tags":     "comma-separated ntfy tags (emoji short names)",
		"actions":  `"none" drops the Done and Later buttons`,
	},
}

// DefaultTopic is the topic a grant without a "topic" param publishes to.
const DefaultTopic = "homeostat"

// Effector publishes one notification per act.
type Effector struct {
	// Server is ntfy's base URL (in-cluster http://ntfy.ntfy.svc; no auth).
	Server string
	// Public is the homeostat's own base URL as the phone reaches it;
	// the click target and the action buttons point there.
	Public string
	Client *http.Client
}

var _ effector.Effector = (*Effector)(nil)

// New returns an Effector with a bounded client: a hung ntfy must not
// hold a tick.
func New(server, public string) *Effector {
	return &Effector{
		Server: strings.TrimRight(server, "/"),
		Public: strings.TrimRight(public, "/"),
		Client: &http.Client{Timeout: 10 * time.Second},
	}
}

func (*Effector) Actuates() bool { return false }

// message is ntfy's JSON publish form (POST to the server root).
type message struct {
	Topic    string   `json:"topic"`
	Title    string   `json:"title,omitempty"`
	Message  string   `json:"message"`
	Priority int      `json:"priority"`
	Tags     []string `json:"tags,omitempty"`
	Click    string   `json:"click"`
	Actions  []action `json:"actions,omitempty"`
}

type action struct {
	Action string `json:"action"`
	Label  string `json:"label"`
	URL    string `json:"url"`
	Method string `json:"method"`
	Clear  bool   `json:"clear"`
}

// Do publishes the notification. Grant params: topic, priority (1-5),
// tags (comma-separated), actions ("none" drops the buttons). Without
// a priority param a breach is 4, anything else 3.
func (e *Effector) Do(ctx context.Context, req effector.Request, _ model.Secrets) (effector.Result, error) {
	p := req.Grant.Params
	m := message{
		Topic:   p["topic"],
		Title:   req.Loop.Title,
		Message: req.Text,
		Click:   fmt.Sprintf("%s/loops/%s", e.Public, req.Loop.ID),
	}
	if m.Topic == "" {
		m.Topic = DefaultTopic
	}
	switch s := p["priority"]; {
	case s != "":
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 5 {
			return effector.Result{}, fmt.Errorf("ntfy: priority %q: want 1-5", s)
		}
		m.Priority = n
	case req.State == model.Breach:
		m.Priority = 4
	default:
		m.Priority = 3
	}
	for _, t := range strings.Split(p["tags"], ",") {
		if t = strings.TrimSpace(t); t != "" {
			m.Tags = append(m.Tags, t)
		}
	}
	if p["actions"] != "none" {
		act := fmt.Sprintf("%s/acts/%d", e.Public, req.Act)
		m.Actions = []action{
			{Action: "http", Label: "Done", URL: act + "/done", Method: http.MethodPost, Clear: true},
			{Action: "http", Label: "Later", URL: act + "/snooze", Method: http.MethodPost, Clear: true},
		}
	}

	body, err := json.Marshal(m)
	if err != nil {
		return effector.Result{}, fmt.Errorf("ntfy: %w", err)
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, e.Server+"/", bytes.NewReader(body))
	if err != nil {
		return effector.Result{}, fmt.Errorf("ntfy: %w", err)
	}
	hr.Header.Set("Content-Type", "application/json")
	resp, err := e.Client.Do(hr)
	if err != nil {
		return effector.Result{}, fmt.Errorf("ntfy: publish to topic %q: %w", m.Topic, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	// The body is not quoted in the error: it may echo the message.
	if resp.StatusCode/100 != 2 {
		return effector.Result{}, fmt.Errorf("ntfy: publish to topic %q: status %d", m.Topic, resp.StatusCode)
	}
	return effector.Result{Ref: m.Click, Detail: "ntfy topic " + m.Topic}, nil
}
