package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// reader follows the log and keeps the current snapshot. It only ever
// reads: the read side runs with the volume mounted read-only and
// holds no bank credential.
type reader struct {
	dir string
	v   *view
	cur atomic.Pointer[snapshot]
}

func newReader(dir string, loc *time.Location) *reader {
	r := &reader{dir: dir, v: newView(loc)}
	r.cur.Store(r.v.snapshot())
	return r
}

func (r *reader) refresh() error {
	f, err := os.Open(filepath.Join(r.dir, "log.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil // nothing captured yet
	}
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() == r.v.offset {
		return nil
	}
	if st.Size() < r.v.offset {
		// The log only grows (the capturer cuts a torn last line on
		// start, which was never consumed here). A shorter file is a
		// different log: start over.
		r.v = newView(r.v.loc)
	}
	changed, err := r.v.advance(f)
	if changed {
		r.cur.Store(r.v.snapshot())
	}
	return err
}

// Month is one category's sums in one calendar month.
type Month struct {
	Month        string  `json:"month"`
	T            int64   `json:"t"` // the month's first midnight, epoch ms
	Category     string  `json:"category"`
	CategoryCode string  `json:"category_code"`
	Out          float64 `json:"out"` // money leaving, as a positive number
	In           float64 `json:"in"`
	Net          float64 `json:"net"`
	Count        int     `json:"count"`
}

// dayOf reads a from/to parameter: a day, or epoch milliseconds (what
// Grafana's ${__from} is), which is the day it falls on.
func dayOf(s string, loc *time.Location) string {
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil && len(s) > 8 {
		return time.UnixMilli(ms).In(loc).Format(dateLayout)
	}
	return s
}

// filter picks the rows a request asks for: from/to (days, included),
// account (its name) and status.
func filter(txs []Tx, q map[string][]string, loc *time.Location) []Tx {
	get := func(k string) string {
		if v := q[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	from, to, account, status := dayOf(get("from"), loc), dayOf(get("to"), loc), get("account"), get("status")
	out := make([]Tx, 0, len(txs))
	for _, t := range txs {
		if (from != "" && t.Date < from) || (to != "" && t.Date > to) ||
			(account != "" && t.Account != account) || (status != "" && t.Status != status) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// noCategory is what a row the bank did not classify is filed under.
const noCategory = "(ingen kategori)"

// months sums the rows per calendar month and bank category; with
// byMonth false, per category over all of them.
func months(txs []Tx, loc *time.Location, byMonth bool) []Month {
	type key struct{ month, code string }
	type sum struct {
		label          string
		out, in, count int64
	}
	sums := map[key]*sum{}
	for _, t := range txs {
		k := key{t.Date[:7], t.CategoryCode}
		if !byMonth {
			k.month = ""
		}
		s := sums[k]
		if s == nil {
			s = &sum{label: t.Category}
			if s.label == "" {
				s.label = noCategory
			}
			sums[k] = s
		}
		if t.ore < 0 {
			s.out -= t.ore
		} else {
			s.in += t.ore
		}
		s.count++
	}
	out := make([]Month, 0, len(sums))
	for k, s := range sums {
		var t int64
		if first, err := time.ParseInLocation("2006-01", k.month, loc); err == nil {
			t = first.UnixMilli()
		}
		out = append(out, Month{
			Month: k.month, T: t, Category: s.label, CategoryCode: k.code,
			Out: float64(s.out) / 100, In: float64(s.in) / 100, Net: float64(s.in-s.out) / 100, Count: int(s.count),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		switch {
		case out[i].Month != out[j].Month:
			return out[i].Month < out[j].Month
		case !byMonth && out[i].Out != out[j].Out:
			return out[i].Out > out[j].Out
		}
		return out[i].CategoryCode < out[j].CategoryCode
	})
	return out
}

// wide turns the months into one object per month with a field per
// category — every category in every month, so a chart can stack them
// without being told their names. which is out, in or net.
func wide(ms []Month, which string) []map[string]any {
	names := map[string]bool{}
	for _, m := range ms {
		names[m.Category] = true
	}
	var out []map[string]any
	for _, m := range ms {
		if len(out) == 0 || out[len(out)-1]["month"] != m.Month {
			row := map[string]any{"month": m.Month, "t": m.T}
			for n := range names {
				row[n] = 0.0
			}
			out = append(out, row)
		}
		v := m.Out
		switch which {
		case "in":
			v = m.In
		case "net":
			v = m.Net
		}
		out[len(out)-1][m.Category] = v
	}
	return out
}

// wideBalances is the balance readings as one object per reading time
// with a field per account, each carrying its last known balance.
func wideBalances(bs []Balance) []map[string]any {
	last := map[string]float64{}
	var out []map[string]any
	for _, b := range bs {
		if b.Balance == nil {
			continue
		}
		last[b.Account] = *b.Balance
		if len(out) == 0 || out[len(out)-1]["t"] != b.T {
			out = append(out, map[string]any{"t": b.T})
		}
		for k, v := range last {
			out[len(out)-1][k] = v
		}
	}
	return out
}

// captureHealth says whether the capturer needs the owner: in words,
// with nothing of the ledger in them. It is what /capturez answers,
// without a token, for the status page.
func captureHealth(st Status, now time.Time, stale, warn time.Duration) (bool, string) {
	switch {
	case st.NeedsLogin:
		return false, "the bank refused the refresh token: a BankID login is needed (finance/README.md)"
	case st.TokenUnsaved:
		return false, "the current refresh token is not saved: do not restart the pod, fix the Secret store"
	case st.LastRun == nil:
		// The first walk takes a quarter of an hour and is not a fault.
		return true, "no run has finished yet"
	case st.LastOK == nil || now.Sub(*st.LastOK) > stale:
		return false, "no complete run for more than " + stale.String()
	case st.LoginUntil != nil && st.LoginUntil.Sub(now) < warn:
		return false, fmt.Sprintf("the bank login expires in %d days: log in again (finance/README.md)", int(st.LoginUntil.Sub(now).Hours()/24))
	}
	return true, "ok"
}

func (r *reader) handler(token string, stale, warn time.Duration) http.Handler {
	loc := r.v.loc
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		s := r.cur.Load()
		pending := 0
		for _, t := range s.Txs {
			if t.Status == "pending" {
				pending++
			}
		}
		st := readStatus(r.dir)
		// The same as numbers, for a panel: -1 where there is none.
		age, left, login := -1.0, -1.0, 0
		if st.LastOK != nil {
			age = math.Round(time.Since(*st.LastOK).Hours()*10) / 10
		}
		if st.LoginUntil != nil {
			left = math.Floor(time.Until(*st.LoginUntil).Hours() / 24)
		}
		if st.NeedsLogin {
			login = 1
		}
		write(w, map[string]any{
			"capture": st, "last_ok_age_hours": age, "login_days_left": left, "needs_login": login,
			"transactions": len(s.Txs), "pending": pending, "accounts": len(s.Accounts),
			"observations": s.Observed, "log_lines": s.Lines, "last_complete_read": s.LastTx, "built": s.Built.UTC().Truncate(time.Second),
		})
	})
	mux.HandleFunc("GET /v1/accounts", func(w http.ResponseWriter, _ *http.Request) { write(w, r.cur.Load().Accounts) })
	mux.HandleFunc("GET /capturez", func(w http.ResponseWriter, _ *http.Request) {
		ok, why := captureHealth(readStatus(r.dir), time.Now(), stale, warn)
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		w.Write([]byte(why + "\n"))
	})
	mux.HandleFunc("GET /v1/balances", func(w http.ResponseWriter, req *http.Request) {
		account := req.URL.Query().Get("account")
		out := []Balance{}
		for _, b := range r.cur.Load().Balances {
			if account == "" || b.Account == account {
				out = append(out, b)
			}
		}
		if req.URL.Query().Get("wide") != "" {
			write(w, wideBalances(out))
			return
		}
		write(w, out)
	})
	// The ledger. ?format=ndjson gives one row a line, which is what
	// DuckDB and jq want; the default is one array, which is what
	// Grafana's Infinity wants.
	mux.HandleFunc("GET /v1/transactions", func(w http.ResponseWriter, req *http.Request) {
		txs := filter(r.cur.Load().Txs, req.URL.Query(), loc)
		if req.URL.Query().Get("format") != "ndjson" {
			write(w, txs)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-store")
		enc := json.NewEncoder(w)
		for _, t := range txs {
			enc.Encode(t)
		}
	})
	// ?wide=out|in|net: one object per month, a field per category.
	mux.HandleFunc("GET /v1/months", func(w http.ResponseWriter, req *http.Request) {
		ms := months(filter(r.cur.Load().Txs, req.URL.Query(), loc), loc, true)
		if which := req.URL.Query().Get("wide"); which != "" {
			write(w, wide(ms, which))
			return
		}
		write(w, ms)
	})
	mux.HandleFunc("GET /v1/categories", func(w http.ResponseWriter, req *http.Request) {
		write(w, months(filter(r.cur.Load().Txs, req.URL.Query(), loc), loc, false))
	})
	if token == "" {
		return mux
	}
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasPrefix(req.URL.Path, "/v1/") {
			got := sha256.Sum256([]byte(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")))
			if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				w.Header().Set("WWW-Authenticate", "Bearer")
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		mux.ServeHTTP(w, req)
	})
}

func readCmd(args []string) error {
	fs := flag.NewFlagSet("read", flag.ExitOnError)
	data := fs.String("data", "", "directory holding log.jsonl")
	listen := fs.String("listen", ":8081", "listen address")
	tz := fs.String("tz", "Europe/Oslo", "the bank's time zone: what day a row is dated")
	tokenFile := fs.String("token-file", "", "file holding the bearer token every /v1 request must carry")
	open := fs.Bool("open", false, "serve without a token (local use)")
	poll := fs.Duration("poll", 30*time.Second, "how often to look for new lines")
	stale := fs.Duration("stale", 13*time.Hour, "/capturez fails when the last complete run is older than this")
	warn := fs.Duration("login-warn", 14*24*time.Hour, "/capturez fails when the bank login has less than this left")
	fs.Parse(args)
	if *data == "" {
		return errors.New("read: -data is required")
	}
	loc, err := time.LoadLocation(*tz)
	if err != nil {
		return err
	}
	token := ""
	switch {
	case *tokenFile != "":
		if token, err = readSecretFile(*tokenFile); err != nil {
			return err
		}
	case !*open:
		// Any pod can reach this port; serving the ledger to all of
		// them must be asked for, not defaulted into.
		return errors.New("read: -token-file is required (or -open to serve without one)")
	}
	r := newReader(*data, loc)
	if err := r.refresh(); err != nil {
		return err
	}
	srv := &http.Server{Addr: *listen, Handler: r.handler(token, *stale, *warn), ReadHeaderTimeout: 10 * time.Second}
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
				if err := r.refresh(); err != nil {
					log.Printf("refresh: %v", err)
				}
			}
		}
	}()
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shut)
	}()
	s := r.cur.Load()
	log.Printf("read side on %s: %d rows from %d log lines", *listen, len(s.Txs), s.Lines)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
