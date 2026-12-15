// Package hasince is the ha-since sensor kind: hours since a Home
// Assistant entity was last in a given state — 0 while it is — read from
// Home Assistant's history API. It exists for the floors loop ("hours
// since the vacuum last cleaned"), which no single GET of the entity's
// state answers: a vacuum entity has no standard "last cleaned"
// attribute, and its last_changed moves on every transition (docked
// after an error, a manual move) and resets when Home Assistant
// restarts, which would read as freshly cleaned floors. The recorded
// history keeps the transition times across restarts.
//
// One GET per read:
//
//	GET <base>/api/history/period/<now-window>?filter_entity_id=<entity>&end_time=<now>&minimal_response&no_attributes
//
// answers [[{"state","last_changed"}, ...]] oldest first. A stretch is a
// run of consecutive entries in the state; it ends at the next entry's
// time, or is ongoing. A stretch shorter than "min" (a run started and
// cancelled) does not count. The value is 0 while a counting stretch is
// ongoing, else the hours since the last one ended. With no counting
// stretch in the window the value is the window itself — a lower bound
// ("at least ten days"), not an error, so a loop does not go quiet just
// when it has been longest. An empty history is an error: the entity
// does not exist.
//
// The payload stays in this package (invariant 6). The base URL is the
// kind's, not the binding's, so the token is sent only to Home Assistant
// (invariant 4).
//
// Params of a binding:
//
//	entity_id  the entity (required)
//	state      the state measured from (required), e.g. "cleaning"
//	min        shortest stretch that counts, a duration (default 0)
//	window     how far back to look, a duration (default 240h: the
//	           recorder's default keep of ten days)
//	secret     name of a mounted secret, sent as "Authorization: Bearer"
//	           (default ha-token)
package hasince

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor/httpjson"
)

// Kind is the name a binding uses for this sensor.
const Kind = "ha-since"

// DefaultSecret and DefaultWindow apply to a binding without the param.
const (
	DefaultSecret = "ha-token"
	DefaultWindow = 240 * time.Hour
)

// Doc is this kind as the chat and the Integrity page describe it.
var Doc = model.KindDoc{
	Name: Kind,
	Doc:  "hours since a Home Assistant entity was last in a state (0 while it is), from Home Assistant's recorded history",
	Params: map[string]string{
		"entity_id": "the entity, e.g. vacuum.<name> (required)",
		"state":     "the state measured from, e.g. cleaning (required)",
		"min":       "shortest stretch in the state that counts, a duration like 10m (default 0)",
		"window":    "how far back to look, a duration (default 240h); nothing in it reads as the window itself",
		"secret":    "NAME of the mounted secret with Home Assistant's long-lived token (default " + DefaultSecret + ")",
	},
}

var entityID = regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_]+$`)

// Sensor reads ha-since bindings against one Home Assistant.
type Sensor struct {
	// Base is Home Assistant's base URL.
	Base string
	// Client is the base client; nil means the default transport.
	Client *http.Client
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// New reads from the Home Assistant at base.
func New(base string) *Sensor { return &Sensor{Base: strings.TrimRight(base, "/")} }

// Read GETs the entity's history and measures from the state.
func (s *Sensor) Read(ctx context.Context, b model.SensorBinding, sec model.Secrets) (float64, error) {
	v, err := s.read(ctx, b.Params, sec)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", Kind, err)
	}
	return v, nil
}

// entry is one recorded state; minimal_response leaves only these two
// fields on the inner entries.
type entry struct {
	State       string `json:"state"`
	LastChanged string `json:"last_changed"`
	at          time.Time
}

func (s *Sensor) read(ctx context.Context, p map[string]string, sec model.Secrets) (float64, error) {
	entity, state := p["entity_id"], p["state"]
	if !entityID.MatchString(entity) {
		return 0, fmt.Errorf("entity_id %q: want <domain>.<name>", entity)
	}
	if state == "" {
		return 0, errors.New("state: empty")
	}
	window, err := duration(p, "window", DefaultWindow)
	if err != nil {
		return 0, err
	}
	minimum, err := duration(p, "min", 0)
	if err != nil {
		return 0, err
	}
	secret := p["secret"]
	if secret == "" {
		secret = DefaultSecret
	}

	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	t := now()
	start := t.Add(-window).UTC().Format("2006-01-02T15:04:05Z")
	// end_time is required: without it Home Assistant answers for ONE
	// day from start, which for a ten-day window is ten days ago and
	// empty (seen against the live instance, 2026-12-16).
	u := s.Base + "/api/history/period/" + start + "?" +
		url.Values{"filter_entity_id": {entity}, "end_time": {t.UTC().Format("2006-01-02T15:04:05Z")}}.Encode() +
		"&minimal_response&no_attributes"
	body, err := httpjson.Fetch(ctx, s.Client, httpjson.Request{URL: u, Secret: secret}, sec)
	if err != nil {
		return 0, err
	}
	var doc [][]entry
	if err := json.Unmarshal(body, &doc); err != nil {
		// Never wrap: a syntax error quotes the offending byte.
		return 0, errors.New("answer is not a history")
	}
	if len(doc) == 0 || len(doc[0]) == 0 {
		return 0, fmt.Errorf("entity_id %q: no history (no such entity?)", entity)
	}
	es := doc[0]
	for i := range es {
		if es[i].at, err = time.Parse(time.RFC3339Nano, es[i].LastChanged); err != nil {
			return 0, fmt.Errorf("entry %d: last_changed is not a time", i)
		}
	}
	sort.SliceStable(es, func(i, j int) bool { return es[i].at.Before(es[j].at) })
	return since(es, state, minimum, window, t), nil
}

// since is the measure over a history sorted oldest first.
func since(es []entry, state string, minimum, window time.Duration, now time.Time) float64 {
	var end time.Time // end of the last counting stretch; zero if none
	ongoing := false
	for i := 0; i < len(es); {
		if es[i].State != state {
			i++
			continue
		}
		j := i + 1
		for j < len(es) && es[j].State == state {
			j++
		}
		stop, live := now, j == len(es)
		if !live {
			stop = es[j].at
		}
		if stop.Sub(es[i].at) >= minimum {
			end, ongoing = stop, live
		}
		i = j
	}
	switch {
	case ongoing:
		return 0
	case end.IsZero():
		return window.Hours()
	}
	return max(now.Sub(end).Hours(), 0)
}

func duration(p map[string]string, name string, def time.Duration) (time.Duration, error) {
	v, ok := p[name]
	if !ok || v == "" {
		return def, nil
	}
	d, err := model.ParseDuration(v)
	if err != nil || d < 0 || (name == "window" && d == 0) {
		return 0, fmt.Errorf("%s %q: want a duration like \"10m\" or \"10d\"", name, v)
	}
	return d.D(), nil
}
