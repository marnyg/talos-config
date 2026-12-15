// Tests for the prometheus kind against an httptest server that
// answers by query from testdata/: the shapes, the reduce and empty
// rules, and that no answer is quoted in an error (invariant 6).
package prom

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
)

var _ sensor.Sensor = (*Sensor)(nil)

const canary = "CANARY-5ec7e7"

// server answers /prefix/api/v1/query?query=<fixture name> with that
// fixture, and query "status-500" with a 500 carrying the canary.
func server(t *testing.T, prefix string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != prefix+"/api/v1/query" || r.Method != http.MethodGet {
			http.Error(w, "wrong path "+r.URL.Path, http.StatusNotFound)
			return
		}
		q := r.URL.Query().Get("query")
		if q == "status-500" {
			http.Error(w, canary, http.StatusInternalServerError)
			return
		}
		b, err := os.ReadFile(filepath.Join("testdata", q+".json"))
		if err != nil {
			http.Error(w, "no fixture", http.StatusBadRequest)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(s.Close)
	return s
}

func read(url string, p map[string]string) (float64, error) {
	p["url"] = url
	return New().Read(context.Background(), model.SensorBinding{Kind: Kind, Params: p}, nil)
}

func TestQueries(t *testing.T) {
	type P = map[string]string
	s := server(t, "")
	cases := []struct {
		params P
		want   float64
	}{
		{P{"query": "vector-one"}, 0.4213},
		{P{"query": "vector-many", "reduce": "max"}, 0.81},
		{P{"query": "vector-many", "reduce": "min"}, 0.17},
		{P{"query": "vector-many", "reduce": "sum"}, 1.4},
		{P{"query": "vector-many", "reduce": "count"}, 3},
		{P{"query": "vector-many", "reduce": "first"}, 0.42},
		{P{"query": "vector-empty", "reduce": "count"}, 0},
		{P{"query": "vector-empty", "empty": "0"}, 0},
		{P{"query": "vector-empty", "empty": "-1", "reduce": "max"}, -1},
		{P{"query": "scalar"}, 86400},
	}
	for _, c := range cases {
		t.Run(fmt.Sprint(c.params), func(t *testing.T) {
			got, err := read(s.URL, c.params)
			if err != nil {
				t.Fatal(err)
			}
			if math.Abs(got-c.want) > 1e-9 {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestPrefixAndEscaping(t *testing.T) {
	var got string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + " " + r.URL.Query().Get("query")
		w.Write([]byte(`{"status":"success","data":{"resultType":"scalar","result":[0,"1"]}}`))
	}))
	defer s.Close()
	q := `time() - max(backup_last_success_timestamp{job="velero", ns=~"a|b"})`
	if _, err := read(s.URL+"/prometheus/", map[string]string{"query": q}); err != nil {
		t.Fatal(err)
	}
	if want := "/prometheus/api/v1/query " + q; got != want {
		t.Fatalf("server saw %q, want %q", got, want)
	}
}

func TestErrors(t *testing.T) {
	type P = map[string]string
	s := server(t, "")
	cases := []struct {
		params P
		want   string
	}{
		{P{"query": "vector-many"}, "3 samples"},
		{P{"query": "vector-empty"}, "empty result"},
		{P{"query": "vector-nan"}, "not a finite number"},
		{P{"query": "matrix"}, "not a vector or a scalar"},
		{P{"query": "error-canary"}, "status is not success"},
		{P{"query": "vector-canary"}, "value is not a number"},
		{P{"query": "status-500"}, "status 500"},
		{P{"query": "missing"}, "status 400"},
		{P{"query": "vector-one", "reduce": "median"}, `reduce "median"`},
		{P{"query": "vector-one", "empty": "x"}, `empty "x"`},
		{P{}, "query: empty"},
	}
	for _, c := range cases {
		t.Run(fmt.Sprint(c.params), func(t *testing.T) {
			_, err := read(s.URL, c.params)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want it to contain %q", err, c.want)
			}
			if !strings.HasPrefix(err.Error(), Kind+": ") {
				t.Fatalf("err %v does not name the kind", err)
			}
			if strings.Contains(err.Error(), canary) {
				t.Fatalf("error quotes the answer: %v", err)
			}
		})
	}
	if _, err := read("", map[string]string{"query": "up"}); err == nil {
		t.Fatal("empty url: no error")
	}
}
