// Package prom is the prometheus sensor kind: one instant query, one
// number. It reads the cluster loops (disk headroom, backup age) and
// anything else PromQL can say, without code per loop.
//
// It shares http-json's fetch (timeout, body cap, bearer policy) and
// reduce. Like it, it never quotes the answer in an error — not even
// Prometheus's own error text, which echoes the query and the series
// (homeostat invariant 6).
//
// Params of a binding:
//
//	url     the Prometheus base URL; "/api/v1/query" is appended
//	query   the PromQL expression (required)
//	reduce  first|last|min|max|sum|avg|count over several samples;
//	        without it, more than one sample is an error
//	empty   the value of an empty result (default: an error)
//	secret  optional, as for http-json
package prom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor/httpjson"
)

// Kind is the name a binding uses for this sensor.
const Kind = "prometheus"

// Doc is this kind as the chat and the Integrity page describe it.
var Doc = model.KindDoc{
	Name: Kind,
	Doc:  "one PromQL instant query against the cluster's Prometheus, one number",
	Params: map[string]string{
		"url":    "the Prometheus base URL; /api/v1/query is appended",
		"query":  "the PromQL expression (required)",
		"reduce": "first|last|min|max|sum|avg|count over several samples; without it more than one is an error",
		"empty":  "the value of an empty result (default: an error)",
		"secret": "optional NAME of a mounted secret, as for http-json",
	},
}

// Sensor reads prometheus bindings. The zero value works.
type Sensor struct {
	// Client is the base client; nil means the default transport.
	Client *http.Client
}

// New is a Sensor on the default transport.
func New() *Sensor { return &Sensor{} }

// Read runs the binding's query and returns one number.
func (s *Sensor) Read(ctx context.Context, b model.SensorBinding, sec model.Secrets) (float64, error) {
	v, err := s.read(ctx, b.Params, sec)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", Kind, err)
	}
	return v, nil
}

func (s *Sensor) read(ctx context.Context, p map[string]string, sec model.Secrets) (float64, error) {
	q := p["query"]
	if q == "" {
		return 0, errors.New("query: empty")
	}
	how := p["reduce"]
	if err := httpjson.CheckReduce(how); err != nil {
		return 0, err
	}
	empty, hasEmpty, err := httpjson.Empty(p)
	if err != nil {
		return 0, err
	}
	u, err := url.Parse(p["url"])
	if err != nil || p["url"] == "" {
		return 0, fmt.Errorf("url %q: want a Prometheus base URL", p["url"])
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/query"
	u.RawPath = ""
	u.RawQuery = url.Values{"query": {q}}.Encode()

	body, err := httpjson.Fetch(ctx, s.Client, httpjson.Request{URL: u.String(), Secret: p["secret"], UserAgent: p["user_agent"]}, sec)
	if err != nil {
		return 0, err
	}
	xs, err := samples(body)
	if err != nil {
		return 0, err
	}
	switch {
	case how == "count":
		return float64(len(xs)), nil
	case len(xs) == 0 && hasEmpty:
		return empty, nil
	case len(xs) == 0:
		return 0, errors.New("empty result")
	case len(xs) > 1 && how == "":
		return 0, fmt.Errorf("%d samples, want one: set reduce or narrow the query", len(xs))
	}
	v, err := httpjson.Reduce(how, xs)
	if err != nil {
		return 0, err
	}
	return httpjson.Finite(v)
}

// samples decodes an instant-query answer: a vector, or a scalar. Its
// errors are fixed strings: the body may hold labels and error text.
func samples(body []byte) ([]float64, error) {
	var r struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string          `json:"resultType"`
			Result     json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, errors.New("answer is not a Prometheus query result")
	}
	if r.Status != "success" {
		return nil, errors.New("answer status is not success")
	}
	switch r.Data.ResultType {
	case "vector":
		var vs []struct {
			Value []json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(r.Data.Result, &vs); err != nil {
			return nil, errors.New("vector result is malformed")
		}
		xs := make([]float64, len(vs))
		for i, v := range vs {
			x, err := sample(v.Value)
			if err != nil {
				return nil, fmt.Errorf("sample %d: %w", i, err)
			}
			xs[i] = x
		}
		return xs, nil
	case "scalar":
		var v []json.RawMessage
		if err := json.Unmarshal(r.Data.Result, &v); err != nil {
			return nil, errors.New("scalar result is malformed")
		}
		x, err := sample(v)
		if err != nil {
			return nil, err
		}
		return []float64{x}, nil
	}
	return nil, errors.New("result is not a vector or a scalar (an instant query of a range?)")
}

// sample reads [<unix time>, "<value>"].
func sample(pair []json.RawMessage) (float64, error) {
	var s string
	if len(pair) != 2 || json.Unmarshal(pair[1], &s) != nil {
		return 0, errors.New("not a [time, value] pair")
	}
	x, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, errors.New("value is not a number")
	}
	return x, nil
}
