// Package ha is the ha-service effector kind: one Home Assistant
// service call (POST /api/services/<domain>/<service>) — the first kind
// that moves something physical.
//
// What a grant may call is bounded twice (invariant 4): the token is a
// mounted secret, and the domain/service pairs are an allow-list
// compiled in here. A grant cannot name homeassistant.restart, a lock
// or an alarm panel, however it is worded; widening Allowed is a code
// change, reviewed like one. A grant also names exactly one entity of
// the service's own domain, and its "data" cannot add a target.
//
// Errors carry the status only: never the token, never a body.
package ha

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/model"
)

// Kind is the grant's effector name for this kind.
const Kind = "ha-service"

// DefaultSecret names the secret holding Home Assistant's long-lived
// access token when a grant has no "secret" param.
const DefaultSecret = "ha-token"

// Allowed are the services a grant may call, as domain.service. Each
// is reversible or harmless to repeat; nothing that unlocks, disarms,
// restarts or reconfigures is here.
var Allowed = []string{
	"vacuum.start", "vacuum.return_to_base", "vacuum.pause", "vacuum.stop",
	"light.turn_on", "light.turn_off",
	"switch.turn_on", "switch.turn_off",
}

// Doc is this kind as the chat and the Integrity page describe it.
var Doc = model.KindDoc{
	Name: Kind,
	Doc:  "call one Home Assistant service on one entity; only " + strings.Join(Allowed, ", "),
	Params: map[string]string{
		"domain":    "service domain: vacuum, light or switch (required)",
		"service":   "service name; domain.service must be one of " + strings.Join(Allowed, ", ") + " (required)",
		"entity_id": "the one entity acted on, in the service's domain, e.g. vacuum.<name> (required)",
		"data":      "a JSON object merged into the call's body (no entity_id, area_id, device_id, floor_id or label_id)",
		"secret":    "NAME of the mounted secret with Home Assistant's long-lived token (default " + DefaultSecret + ")",
	},
	Actuates: true,
}

// targets are the body keys that pick what a call acts on: only the
// entity_id param may say that.
var targets = []string{"entity_id", "area_id", "device_id", "floor_id", "label_id"}

// entityID is Home Assistant's entity id shape: <domain>.<object_id>.
var entityID = regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_]+$`)

// Effector makes one service call per act.
type Effector struct {
	// Base is Home Assistant's base URL (in-cluster
	// http://homeassistant.homeassistant.svc:8123).
	Base   string
	Client *http.Client
}

var _ effector.Effector = (*Effector)(nil)

// New returns an Effector with a bounded client: a hung Home Assistant
// must not hold a tick.
func New(base string) *Effector {
	return &Effector{
		Base:   strings.TrimRight(base, "/"),
		Client: &http.Client{Timeout: 10 * time.Second},
	}
}

func (*Effector) Actuates() bool { return true }

// Check is everything Do refuses before the network: the allow-list,
// the entity, the data. It needs no secret, so a caller can vet a grant.
func Check(p map[string]string) (body []byte, err error) {
	domain, service, entity := p["domain"], p["service"], p["entity_id"]
	call := domain + "." + service
	if !slices.Contains(Allowed, call) {
		return nil, fmt.Errorf("ha: service %q: not one of %s", call, strings.Join(Allowed, ", "))
	}
	if !entityID.MatchString(entity) || !strings.HasPrefix(entity, domain+".") {
		return nil, fmt.Errorf("ha: entity_id %q: want one %s.<name>", entity, domain)
	}
	m := map[string]any{}
	if d := p["data"]; d != "" {
		// Not wrapped: a syntax error quotes the offending byte.
		if json.Unmarshal([]byte(d), &m) != nil || m == nil {
			return nil, fmt.Errorf("ha: data: want a JSON object")
		}
		for _, k := range targets {
			if _, ok := m[k]; ok {
				return nil, fmt.Errorf("ha: data: %q: only the entity_id param names what is acted on", k)
			}
		}
	}
	m["entity_id"] = entity
	return json.Marshal(m)
}

// Do calls the service. Grant params: domain, service, entity_id,
// data, secret.
func (e *Effector) Do(ctx context.Context, req effector.Request, s model.Secrets) (effector.Result, error) {
	p := req.Grant.Params
	body, err := Check(p)
	if err != nil {
		return effector.Result{}, err
	}
	call := p["domain"] + "." + p["service"]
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
		return effector.Result{}, fmt.Errorf("ha: secret %q: not mounted or empty", name)
	}

	url := e.Base + "/api/services/" + p["domain"] + "/" + p["service"]
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return effector.Result{}, fmt.Errorf("ha: %s: %w", call, err)
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Authorization", "Bearer "+tok)
	resp, err := e.Client.Do(hr)
	if err != nil {
		return effector.Result{}, fmt.Errorf("ha: %s %s: %w", call, p["entity_id"], err)
	}
	defer resp.Body.Close()
	// The answer lists the states the call changed: not ours to keep.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode/100 != 2 {
		return effector.Result{}, fmt.Errorf("ha: %s %s: status %d", call, p["entity_id"], resp.StatusCode)
	}
	return effector.Result{Detail: call + " " + p["entity_id"]}, nil
}
