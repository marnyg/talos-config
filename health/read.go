package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // the image is scratch: no zoneinfo on disk

	"github.com/muktihari/fit/profile/typedef"
)

// library follows the archive's index and keeps the current view. It
// only ever reads: the read side runs with the volume mounted
// read-only, and a stored file never changes, so each one is decoded
// once.
type library struct {
	dir string
	loc *time.Location

	offset int64               // bytes of index.jsonl consumed
	files  map[string]*decoded // by sha256
	failed map[string]string   // sha256 → why it would not decode

	cur atomic.Pointer[snapshot]
}

type snapshot struct {
	*view
	files, failed int
	built         time.Time
}

func newLibrary(dir string, loc *time.Location) *library {
	l := &library{dir: dir, loc: loc, files: map[string]*decoded{}, failed: map[string]string{}}
	l.cur.Store(&snapshot{view: assemble(nil, loc), built: time.Now()})
	return l
}

// refresh reads the index lines added since the last call, decodes
// the files they name, and publishes a new view if anything changed.
// Only complete lines are consumed: the archive may be mid-append.
func (l *library) refresh() error {
	f, err := os.Open(filepath.Join(l.dir, "index.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil // an archive that has not stored anything yet
	}
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() == l.offset {
		return nil
	}
	if st.Size() < l.offset {
		// The archive only appends (it cuts a torn last line on
		// start, which was never consumed here). A shorter file is a
		// different archive: start over.
		l.offset, l.files, l.failed = 0, map[string]*decoded{}, map[string]string{}
	}
	if _, err := f.Seek(l.offset, io.SeekStart); err != nil {
		return err
	}
	added := 0
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		l.offset += int64(len(line))
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil || !sumRe.MatchString(e.SHA256) {
			log.Printf("index: skipping a line this build cannot read (ends at byte %d)", l.offset)
			continue
		}
		if l.files[e.SHA256] != nil || l.failed[e.SHA256] != "" {
			continue
		}
		added++
		d, err := l.load(e.SHA256)
		if err != nil {
			l.failed[e.SHA256] = err.Error()
			log.Printf("decode %s (%s %q): %v", e.SHA256[:12], e.Source, e.Path, err)
			continue
		}
		l.files[e.SHA256] = d
	}
	if added == 0 {
		return nil
	}
	all := make([]*decoded, 0, len(l.files))
	for _, d := range l.files {
		all = append(all, d)
	}
	began := time.Now()
	s := &snapshot{view: assemble(all, l.loc), files: len(l.files), failed: len(l.failed), built: time.Now()}
	l.cur.Store(s)
	log.Printf("view: %d new file(s), %d decoded, %d failed, %d night(s), %d day(s), assembled in %s",
		added, s.files, s.failed, len(s.nights), len(s.days), time.Since(began).Round(time.Millisecond))
	return nil
}

func (l *library) load(sum string) (*decoded, error) {
	b, err := os.ReadFile(filepath.Join(l.dir, "fit", sum[:2], sum+".fit"))
	if err != nil {
		return nil, err
	}
	return decodeFIT(b)
}

// ms is how times cross the API: unix milliseconds, what a browser
// and Grafana (${__from}, ${__to}) both speak.
func ms(sec int64) int64 { return sec * 1000 }

// window reads ?from=&to= (unix ms) as a [from, to) range in seconds.
// Absent bounds mean everything.
func window(r *http.Request) (from, to int64, err error) {
	from, to = 0, math.MaxInt64/2
	q := r.URL.Query()
	if s := q.Get("from"); s != "" {
		n, perr := strconv.ParseInt(s, 10, 64)
		if perr != nil {
			return 0, 0, errors.New("from: want unix milliseconds")
		}
		from = n / 1000
	}
	if s := q.Get("to"); s != "" {
		n, perr := strconv.ParseInt(s, 10, 64)
		if perr != nil {
			return 0, 0, errors.New("to: want unix milliseconds")
		}
		to = (n + 999) / 1000
	}
	return from, to, nil
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

var levelNames = map[typedef.SleepLevel]string{
	typedef.SleepLevelUnmeasurable: "unmeasurable",
	typedef.SleepLevelAwake:        "awake",
	typedef.SleepLevelLight:        "light",
	typedef.SleepLevelDeep:         "deep",
	typedef.SleepLevelRem:          "rem",
}

// stageDepth orders the levels for a hypnogram: deeper is lower.
var stageDepth = map[typedef.SleepLevel]int{
	typedef.SleepLevelAwake: 4,
	typedef.SleepLevelRem:   3,
	typedef.SleepLevelLight: 2,
	typedef.SleepLevelDeep:  1,
}

// readHandler is the read surface: series and summaries derived from
// the stored files, as JSON. It has no route that returns a stored
// file, and none that returns a position — activities are listed, not
// traced. With a token set, every /v1 route wants it as a bearer.
func readHandler(l *library, token string) http.Handler {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if err := json.NewEncoder(w).Encode(v); err != nil {
			log.Printf("encode: %v", err)
		}
	}
	// ranged wraps a handler that answers for a time window.
	ranged := func(f func(s *snapshot, from, to int64, r *http.Request) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			from, to, err := window(r)
			if err == nil {
				var v any
				if v, err = f(l.cur.Load(), from, to, r); err == nil {
					write(w, v)
					return
				}
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	}

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })

	mux.HandleFunc("GET /v1/stats", func(w http.ResponseWriter, _ *http.Request) {
		s := l.cur.Load()
		type ser struct {
			Points int   `json:"points"`
			First  int64 `json:"first"`
			Last   int64 `json:"last"`
		}
		series := map[string]ser{}
		var newest int64
		for m, p := range s.series {
			if len(p) == 0 {
				continue
			}
			series[m] = ser{len(p), ms(p[0].T), ms(p[len(p)-1].T)}
			newest = max(newest, p[len(p)-1].T)
		}
		write(w, map[string]any{
			"files": s.files, "failed": s.failed, "built": s.built.UnixMilli(),
			"newest": ms(newest), "timezone": l.loc.String(),
			"nights": len(s.nights), "days": len(s.days), "activities": len(s.acts),
			"series": series,
		})
	})

	// One series, downsampled to ?step= milliseconds. v is the mean of
	// a step, or its sum for steps/distance/active_kcal.
	mux.HandleFunc("GET /v1/series/{metric}", ranged(func(s *snapshot, from, to int64, r *http.Request) (any, error) {
		metric := r.PathValue("metric")
		if _, ok := s.series[metric]; !ok && !knownMetric(metric) {
			return nil, fmt.Errorf("unknown series %q", metric)
		}
		var step int64
		if q := r.URL.Query().Get("step"); q != "" {
			n, err := strconv.ParseInt(q, 10, 64)
			if err != nil || n < 0 {
				return nil, errors.New("step: want milliseconds")
			}
			step = (n + 999) / 1000
		}
		type row struct {
			T   int64    `json:"t"`
			V   *float64 `json:"v"`
			Min *float64 `json:"min"`
			Max *float64 `json:"max"`
		}
		out := []row{}
		bs, step := s.buckets(metric, from, to, step)
		// A stretch with no readings (watch off the wrist, stress
		// while moving, HRV by day) is marked with one null row, so
		// a chart breaks its line there instead of bridging it.
		// Samples are irregular, so "no readings" is 20 minutes or
		// two steps, whichever is longer. Increments have no line.
		var gap int64
		if !summed[metric] {
			gap = max(2*step, 20*60)
		}
		for i, b := range bs {
			if gap > 0 && i > 0 && b.T-bs[i-1].T >= gap {
				out = append(out, row{T: ms(bs[i-1].T + gap/2)})
			}
			v, lo, hi := round1(b.V), b.Min, b.Max
			out = append(out, row{ms(b.T), &v, &lo, &hi})
		}
		return out, nil
	}))

	// One row per local day; a value the day has no data for is absent.
	mux.HandleFunc("GET /v1/daily", ranged(func(s *snapshot, from, to int64, _ *http.Request) (any, error) {
		out := []map[string]any{}
		for _, d := range s.days {
			if d.Start < s.dayStart(from) || d.Start >= to {
				continue
			}
			// mid is the day's noon: where a chart centres its bar.
			row := map[string]any{"t": ms(d.Start), "mid": ms(d.Start + 12*3600), "date": d.Date}
			for k, v := range d.Vals {
				row[k] = v
			}
			out = append(out, row)
		}
		return out, nil
	}))

	// One row per night, placed at the time it ended.
	mux.HandleFunc("GET /v1/sleep", ranged(func(s *snapshot, from, to int64, _ *http.Request) (any, error) {
		out := []map[string]any{}
		for i := range s.nights {
			n := &s.nights[i]
			if n.End < from || n.End >= to {
				continue
			}
			row := map[string]any{
				"t": ms(n.End), "start": ms(n.Start), "end": ms(n.End),
				"date":     time.Unix(n.End, 0).In(s.loc).Format("2006-01-02"),
				"asleep_s": n.Asleep(),
				"deep_s":   n.Dur[typedef.SleepLevelDeep], "light_s": n.Dur[typedef.SleepLevelLight],
				"rem_s": n.Dur[typedef.SleepLevelRem], "awake_s": n.Dur[typedef.SleepLevelAwake],
			}
			for k, v := range n.Scores {
				row[k] = v
			}
			out = append(out, row)
		}
		return out, nil
	}))

	// The levels of every night in the window as a step series: each
	// row is where a stretch starts; a row with stage 0 closes a night.
	mux.HandleFunc("GET /v1/sleep/stages", ranged(func(s *snapshot, from, to int64, _ *http.Request) (any, error) {
		type row struct {
			T     int64  `json:"t"`
			Stage int    `json:"stage"`
			Level string `json:"level"`
		}
		out := []row{}
		for i := range s.nights {
			n := &s.nights[i]
			if n.End < from || n.Start >= to {
				continue
			}
			at := n.Start
			for _, seg := range n.Segs {
				if seg.End <= at {
					continue
				}
				if k := len(out); k > 0 && out[k-1].T == ms(at) {
					out = out[:k-1] // the previous night's closing row, when two nights touch
				}
				out = append(out, row{ms(at), stageDepth[seg.Level], levelNames[seg.Level]})
				at = seg.End
			}
			out = append(out, row{ms(at), 0, ""})
		}
		return out, nil
	}))

	// The watch's HRV status, one row per night it wrote one.
	mux.HandleFunc("GET /v1/hrv", ranged(func(s *snapshot, from, to int64, _ *http.Request) (any, error) {
		out := []map[string]any{}
		for _, h := range s.hrv {
			if h.T < from || h.T >= to {
				continue
			}
			row := map[string]any{"t": ms(h.T), "status": h.Status}
			for k, v := range h.Vals {
				row[k] = round1(v)
			}
			out = append(out, row)
		}
		return out, nil
	}))

	mux.HandleFunc("GET /v1/activities", ranged(func(s *snapshot, from, to int64, _ *http.Request) (any, error) {
		out := []map[string]any{}
		for _, a := range s.acts {
			if a.Start < from || a.Start >= to {
				continue
			}
			row := map[string]any{
				"t": ms(a.Start), "sport": a.Sport, "sub_sport": a.SubSport, "name": a.Name,
				"elapsed_s": math.Round(a.Elapsed), "moving_s": math.Round(a.Timer),
				"distance_m": math.Round(a.Distance), "avg_speed": math.Round(a.AvgSpeed*100) / 100,
			}
			for k, v := range map[string]int{"avg_hr": a.AvgHR, "max_hr": a.MaxHR, "kcal": a.Kcal, "ascent_m": a.Ascent} {
				if v > 0 {
					row[k] = v
				}
			}
			out = append(out, row)
		}
		return out, nil
	}))

	if token == "" {
		return mux
	}
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			got := sha256.Sum256([]byte(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
			if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				w.Header().Set("WWW-Authenticate", "Bearer")
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func knownMetric(m string) bool {
	switch m {
	case mHeartRate, mRestingHR, mRestingHRDay, mStress, mBodyBattery, mRespiration, mSpO2, mHRV, mSteps, mDistance, mActiveKcal:
		return true
	}
	return false
}

func readCmd(args []string) error {
	fs := flag.NewFlagSet("read", flag.ExitOnError)
	data := fs.String("data", "", "archive directory, read-only is enough (required)")
	listen := fs.String("listen", ":8081", "listen address")
	tz := fs.String("tz", "Europe/Oslo", "time zone a day is counted in")
	tokenFile := fs.String("token-file", "", "file holding the bearer token every /v1 request must carry")
	open := fs.Bool("open", false, "serve without a token (local use)")
	poll := fs.Duration("poll", 30*time.Second, "how often to look for newly stored files")
	fs.Parse(args)
	if *data == "" {
		return errors.New("read: -data is required")
	}
	loc, err := time.LoadLocation(*tz)
	if err != nil {
		return fmt.Errorf("read: -tz: %w", err)
	}
	var token string
	switch {
	case *tokenFile != "":
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			return err
		}
		if token = strings.TrimSpace(string(b)); len(token) < 32 {
			return fmt.Errorf("read: %s: token shorter than 32 characters", *tokenFile)
		}
	case !*open:
		// Any pod can reach this port; serving health data to all of
		// them must be asked for, not defaulted into.
		return errors.New("read: -token-file is required (or -open to serve without one)")
	}

	l := newLibrary(*data, loc)
	if err := l.refresh(); err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              *listen,
		Handler:           readHandler(l, token),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		t := time.NewTicker(*poll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := l.refresh(); err != nil {
					log.Printf("refresh: %v", err)
				}
			}
		}
	}()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Printf("read side listening on %s (days in %s)", *listen, loc)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return srv.Shutdown(shut)
}
