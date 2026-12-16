// Package httpjson is the http-json sensor kind: GET a URL, pick
// numbers out of the JSON answer with a small path language (path.go),
// reduce them to one. One kind reads every JSON API a loop is declared
// against, so a new loop is a decision, not a deploy.
//
// The payload stays in this package: it is not returned, stored,
// logged, or quoted in an error — not even on a path miss or a body
// that is not JSON (homeostat invariant 6). A credential is a secret
// NAME, sent as a bearer token only to the host the binding names
// (invariant 4).
//
// Params of a binding:
//
//	url         what to GET (required)
//	secret      name of a mounted secret, sent as "Authorization: Bearer"
//	user_agent  User-Agent header (some APIs, e.g. met.no, require one)
//	path        which values (path.go); empty is the whole document
//	minus       a second path into the same document, read with the same
//	            limit, reduce and as, and subtracted before scale — for a
//	            variable an API gives only as two parts ("credit left" =
//	            total_credits − total_usage). It must match: "empty" is
//	            the value when path matches nothing, not when minus does
//	limit       keep the first N matches
//	tail        keep the last N matches ("the last 7 days"); not with limit
//	reduce      first|last|min|max|sum|avg|count (default first)
//	as          number|bool|age_hours|age_days|equals:<text> (default number)
//	scale       multiply the result
//	empty       the value when nothing matches (default: an error)
package httpjson

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

// Kind is the name a binding uses for this sensor.
const Kind = "http-json"

// Doc is this kind as the chat and the Integrity page describe it.
var Doc = model.KindDoc{
	Name: Kind,
	Doc:  "GET a JSON API and pick one number out of the answer with a small path language",
	Params: map[string]string{
		"url":        "what to GET (required)",
		"secret":     "NAME of a mounted secret, sent as a bearer token to that host only",
		"user_agent": "User-Agent header (met.no requires one)",
		"path":       "which values: dot-separated keys, * for every element, [key=value] or [key!=value] to filter (they chain: a[x=1][y!=2]), N or -N to index; empty is the whole document",
		"minus":      "a second path into the same document, subtracted before scale",
		"limit":      "keep the first N matches",
		"tail":       "keep the last N matches (not with limit)",
		"reduce":     "first|last|min|max|sum|avg|count (default first)",
		"as":         "number|bool|age_hours|age_days|equals:<text> (default number)",
		"scale":      "multiply the result",
		"empty":      "the value when nothing matches (default: an error)",
	},
}

const (
	// Timeout bounds one read, connect to last byte.
	Timeout = 10 * time.Second
	// MaxBody is the largest answer read; a longer one is an error,
	// not a truncated document.
	MaxBody = 4 << 20
	// maxRedirects is how many same-host hops a bearer may follow.
	maxRedirects = 5
)

// Sensor reads http-json bindings. The zero value works.
type Sensor struct {
	// Client is the base client; nil means the default transport. Its
	// redirect policy is replaced (see Fetch).
	Client *http.Client
	// Now is the clock ages are measured against; nil means time.Now.
	Now func() time.Time
}

// New is a Sensor on the default transport and the wall clock.
func New() *Sensor { return &Sensor{} }

// ErrNoMatch is returned when the path reaches nothing and the binding
// gives no "empty" value.
var ErrNoMatch = errors.New("no match")

// Read GETs the binding's URL and extracts one number.
func (s *Sensor) Read(ctx context.Context, b model.SensorBinding, sec model.Secrets) (float64, error) {
	v, err := s.read(ctx, b.Params, sec)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", Kind, err)
	}
	return v, nil
}

func (s *Sensor) read(ctx context.Context, p map[string]string, sec model.Secrets) (float64, error) {
	// Everything the binding says is checked before the network, so a
	// bad binding fails the same way every time.
	expr, err := parsePath(p["path"])
	if err != nil {
		return 0, err
	}
	var minus path
	_, hasMinus := p["minus"]
	if hasMinus {
		if p["minus"] == "" {
			return 0, errors.New("minus: empty (the whole document is not a number to subtract)")
		}
		if minus, err = parsePath(p["minus"]); err != nil {
			return 0, fmt.Errorf("minus: %w", err)
		}
	}
	how := p["reduce"]
	if err := CheckReduce(how); err != nil {
		return 0, err
	}
	conv, err := parseAs(p["as"])
	if err != nil {
		return 0, err
	}
	limit, err := optInt(p, "limit")
	if err != nil {
		return 0, err
	}
	tail, err := optInt(p, "tail")
	if err != nil {
		return 0, err
	}
	if limit > 0 && tail > 0 {
		return 0, errors.New("limit and tail: choose one")
	}
	scale, err := optFloat(p, "scale", 1)
	if err != nil {
		return 0, err
	}
	empty, hasEmpty, err := Empty(p)
	if err != nil {
		return 0, err
	}

	body, err := Fetch(ctx, s.Client, Request{URL: p["url"], Secret: p["secret"], UserAgent: p["user_agent"]}, sec)
	if err != nil {
		return 0, err
	}
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		// Never wrap: a syntax error quotes the offending byte.
		return 0, errors.New("answer is not JSON")
	}

	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	pick := func(name string, x path) (float64, int, error) {
		ms := x.eval(doc)
		if limit > 0 && len(ms) > limit {
			ms = ms[:limit]
		}
		if tail > 0 && len(ms) > tail {
			ms = ms[len(ms)-tail:]
		}
		if how == "count" {
			return float64(len(ms)), len(ms), nil
		}
		if len(ms) == 0 {
			return 0, 0, nil
		}
		xs := make([]float64, len(ms))
		for i, m := range ms {
			var err error
			if xs[i], err = conv(m, now()); err != nil {
				return 0, 0, fmt.Errorf("%s %q: match %d: %w", name, p[name], i, err)
			}
		}
		v, err := Reduce(how, xs)
		return v, len(ms), err
	}

	v, n, err := pick("path", expr)
	if err != nil {
		return 0, err
	}
	if n == 0 && how != "count" {
		if hasEmpty {
			return empty, nil
		}
		return 0, fmt.Errorf("path %q: %w", p["path"], ErrNoMatch)
	}
	if hasMinus {
		m, n, err := pick("minus", minus)
		if err != nil {
			return 0, err
		}
		if n == 0 && how != "count" {
			return 0, fmt.Errorf("minus %q: %w", p["minus"], ErrNoMatch)
		}
		v -= m
	}
	return Finite(v * scale)
}

// ---- reduce ----------------------------------------------------------

// CheckReduce refuses an unknown reduce name; "" is first.
func CheckReduce(how string) error {
	switch how {
	case "", "first", "last", "min", "max", "sum", "avg", "count":
		return nil
	}
	return fmt.Errorf("reduce %q: want first, last, min, max, sum, avg or count", how)
}

// Reduce folds several values into one. Count is the only reduce of
// nothing that has an answer.
func Reduce(how string, xs []float64) (float64, error) {
	if err := CheckReduce(how); err != nil {
		return 0, err
	}
	if how == "count" {
		return float64(len(xs)), nil
	}
	if len(xs) == 0 {
		return 0, ErrNoMatch
	}
	v := xs[0]
	switch how {
	case "last":
		v = xs[len(xs)-1]
	case "min", "max", "sum", "avg":
		for _, x := range xs[1:] {
			switch how {
			case "min":
				v = math.Min(v, x)
			case "max":
				v = math.Max(v, x)
			default:
				v += x
			}
		}
		if how == "avg" {
			v /= float64(len(xs))
		}
	}
	return v, nil
}

// Empty reads the optional "empty" param: the value of an empty result.
func Empty(p map[string]string) (v float64, ok bool, err error) {
	s, ok := p["empty"]
	if !ok {
		return 0, false, nil
	}
	v, err = strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false, fmt.Errorf("empty %q: want a number", s)
	}
	return v, true, nil
}

// Finite refuses NaN and infinities: a loop's variable is a number.
func Finite(v float64) (float64, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, errors.New("result is not a finite number")
	}
	return v, nil
}

// ---- as --------------------------------------------------------------

// converter reads one matched JSON value as a number. Its errors name
// the JSON type, never the value (invariant 6).
type converter func(v any, now time.Time) (float64, error)

func parseAs(as string) (converter, error) {
	switch as {
	case "", "number":
		return asNumber, nil
	case "bool":
		return asBool, nil
	case "age_hours":
		return asAge(time.Hour), nil
	case "age_days":
		return asAge(24 * time.Hour), nil
	}
	if want, ok := strings.CutPrefix(as, "equals:"); ok {
		return func(v any, _ time.Time) (float64, error) {
			t, ok := scalarText(v)
			if !ok {
				return 0, fmt.Errorf("value is %s, not a scalar", typeOf(v))
			}
			return b2f(t == want), nil
		}, nil
	}
	return nil, fmt.Errorf("as %q: want number, bool, age_hours, age_days or equals:<text>", as)
}

func asNumber(v any, _ time.Time) (float64, error) {
	switch v := v.(type) {
	case float64:
		return v, nil
	case bool:
		return b2f(v), nil
	case string:
		// Home Assistant and others give numbers as strings.
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return f, nil
		}
		return 0, errors.New("value is a string that is not a number")
	}
	return 0, fmt.Errorf("value is %s, not a number", typeOf(v))
}

func asBool(v any, _ time.Time) (float64, error) {
	switch v := v.(type) {
	case bool:
		return b2f(v), nil
	case float64:
		return b2f(v != 0), nil
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "on", "yes", "1":
			return 1, nil
		case "false", "off", "no", "0":
			return 0, nil
		}
		return 0, errors.New("value is a string that is not a bool")
	}
	return 0, fmt.Errorf("value is %s, not a bool", typeOf(v))
}

// asAge reads an RFC 3339 time or unix seconds and returns how long
// ago it was, in units of unit.
func asAge(unit time.Duration) converter {
	return func(v any, now time.Time) (float64, error) {
		var at time.Time
		switch v := v.(type) {
		case float64:
			at = unix(v)
		case string:
			if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(v)); err == nil {
				at = t
			} else if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				at = unix(f)
			} else {
				return 0, errors.New("value is a string that is not RFC 3339 or unix seconds")
			}
		default:
			return 0, fmt.Errorf("value is %s, not a time", typeOf(v))
		}
		return float64(now.Sub(at)) / float64(unit), nil
	}
}

func unix(sec float64) time.Time {
	whole, frac := math.Modf(sec)
	return time.Unix(int64(whole), int64(frac*1e9))
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func typeOf(v any) string {
	switch v.(type) {
	case map[string]any:
		return "an object"
	case []any:
		return "an array"
	case string:
		return "a string"
	case float64:
		return "a number"
	case bool:
		return "a bool"
	case nil:
		return "null"
	}
	return "unknown"
}

func optInt(p map[string]string, k string) (int, error) {
	s, ok := p[k]
	if !ok {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s %q: want a positive integer", k, s)
	}
	return n, nil
}

func optFloat(p map[string]string, k string, def float64) (float64, error) {
	s, ok := p[k]
	if !ok {
		return def, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("%s %q: want a number", k, s)
	}
	return f, nil
}

// ---- fetch -----------------------------------------------------------

// Request is one GET a sensor makes.
type Request struct {
	URL       string
	Secret    string // a NAME; resolved through model.Secrets
	UserAgent string
}

// Fetch GETs r.URL and returns at most MaxBody bytes of a 2xx answer.
// It is shared by the kinds that speak HTTP.
//
// With a secret, the bearer goes only to the URL's own scheme and
// host: a redirect anywhere else is refused, not followed without the
// header, so that a misbehaving server cannot learn where a token is
// accepted. Its errors carry the status code, never the body.
func Fetch(ctx context.Context, base *http.Client, r Request, sec model.Secrets) ([]byte, error) {
	if r.URL == "" {
		return nil, errors.New("url: empty")
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("url %q: %w", r.URL, err)
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return nil, fmt.Errorf("url %q: want http or https", r.URL)
	}
	req.Header.Set("Accept", "application/json")
	if r.UserAgent != "" {
		req.Header.Set("User-Agent", r.UserAgent)
	}
	if r.Secret != "" {
		if sec == nil {
			return nil, fmt.Errorf("secret %q: no secrets mounted", r.Secret)
		}
		tok, err := sec.Secret(r.Secret)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	c := http.Client{Timeout: Timeout}
	if base != nil {
		c = *base
		if c.Timeout == 0 || c.Timeout > Timeout {
			c.Timeout = Timeout
		}
	}
	bearer := r.Secret != ""
	c.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errors.New("too many redirects")
		}
		first := via[0].URL
		if bearer && (next.URL.Host != first.Host || next.URL.Scheme != first.Scheme) {
			return errors.New("redirect to another host refused: it would carry the bearer")
		}
		return nil
	}

	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return nil, fmt.Errorf("reading the answer: %w", err)
	}
	if len(body) > MaxBody {
		return nil, fmt.Errorf("answer is over %d bytes", MaxBody)
	}
	return body, nil
}
