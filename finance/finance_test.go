package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var oslo = func() *time.Location {
	l, err := time.LoadLocation("Europe/Oslo")
	if err != nil {
		panic(err)
	}
	return l
}()

// noon on the day the tests call today.
var testNow = time.Date(2026, 12, 13, 12, 0, 0, 0, oslo)

func ms(day string) int64 {
	t, err := time.ParseInLocation(dateLayout, day, oslo)
	if err != nil {
		panic(err)
	}
	return t.UnixMilli()
}

type row map[string]any

func booked(ref, day string, amount float64, text string) row {
	return row{"nonUniqueId": ref, "date": ms(day), "amount": amount, "description": text, "cleanedDescription": text,
		"bookingStatus": "BOOKED", "currencyCode": "NOK", "typeCode": "R_714", "typeText": "VISA Varekjøp", "source": "HISTORIC",
		"classificationInput": map[string]any{"text": text}}
}

func pending(day string, amount float64, text string) row {
	r := booked("000000000", day, amount, text) // the bank gives every pending row the same one
	r["bookingStatus"], r["source"] = "PENDING", "RECENT"
	return r
}

// fakeBank is the bank as measured: rotating refresh tokens, ids that
// change on every call, a date filter, an errors list, and 429s.
type fakeBank struct {
	mu       sync.Mutex
	refresh  string
	access   string
	n        int
	accounts []row
	txs      map[string][]row
	partial  map[string]bool // accountKey → answer with an errors list
	limited  int             // 429s still to serve on /transactions
	noClass  bool            // the classified endpoint is down
	tokens   int
	calls    []string
}

func (f *fakeBank) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	if r.URL.Path == "/oauth/token" {
		r.ParseForm()
		if r.Method != http.MethodPost || r.Form.Get("client_id") != "id" || r.Form.Get("client_secret") != "secret" ||
			r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != f.refresh {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		f.tokens++
		f.refresh, f.access = fmt.Sprintf("refresh-%d", f.n), fmt.Sprintf("access-%d", f.n)
		json.NewEncoder(w).Encode(map[string]any{"access_token": f.access, "refresh_token": f.refresh, "expires_in": 600,
			"refresh_token_expires_in": 5183999, "refresh_token_absolute_expires_in": 31535999})
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "this software only reads", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.access || r.Header.Get("Accept") != accept {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	q := r.URL.Query()
	f.calls = append(f.calls, strings.TrimPrefix(r.URL.Path, "/personal/banking/")+" "+q.Get("accountKey")+" "+q.Get("fromDate")+".."+q.Get("toDate"))
	switch r.URL.Path {
	case "/personal/banking/accounts":
		out := []row{}
		for _, a := range f.accounts {
			c := row{"owner": map[string]any{"name": "Owner", "ssnKey": fmt.Sprint("ssn-", f.n)}}
			for k, v := range a {
				c[k] = v
			}
			out = append(out, c)
		}
		json.NewEncoder(w).Encode(map[string]any{"accounts": out, "errors": []string{}})
	case "/personal/banking/transactions", "/personal/banking/transactions/classified":
		classified := strings.HasSuffix(r.URL.Path, "/classified")
		if f.limited > 0 {
			f.limited--
			w.Header().Set("x-ratelimit-remaining", "0")
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
		if classified && f.noClass {
			http.Error(w, `{"message":"classifier is down"}`, http.StatusBadGateway)
			return
		}
		key := q.Get("accountKey")
		from, to := ms(q.Get("fromDate")), ms(q.Get("toDate"))
		out := []any{}
		for i, t := range f.txs[key] {
			if d := t["date"].(int64); d < from || d > to {
				continue
			}
			c := row{"id": fmt.Sprint("id-", f.n, "-", i), "detailsUrl": fmt.Sprint("/details/id-", f.n, "-", i), "accountKey": key}
			for k, v := range t {
				c[k] = v
			}
			c["classificationInput"] = map[string]any{"id": fmt.Sprint("ci-", f.n, "-", i), "text": t["description"]}
			if classified {
				out = append(out, map[string]any{"transaction": c, "recurring": false, "subscription": t["description"] == "Netflix",
					"categories": []map[string]any{{"main": "diverse", "mainI18n": "Diverse", "confidence": 10}, {"main": "dagligvarer", "mainI18n": "Dagligvarer", "subI18n": "Mat", "confidence": 90}}})
			} else {
				out = append(out, c)
			}
		}
		errs := []string{}
		if f.partial[key] {
			errs = append(errs, "RECENT_TRANSACTIONS_FAILED")
		}
		json.NewEncoder(w).Encode(map[string]any{"transactions": out, "errors": errs})
	default:
		http.NotFound(w, r)
	}
}

type memStore struct {
	token string
	fail  int // Saves still to fail
	saves int
}

func (s *memStore) Load(context.Context) (string, error) { return s.token, nil }
func (s *memStore) Save(_ context.Context, t string) error {
	if s.fail > 0 {
		s.fail--
		return errors.New("store is away")
	}
	s.token = t
	s.saves++
	return nil
}

type rig struct {
	t     *testing.T
	bank  *fakeBank
	store *memStore
	dir   string
	log   *Log
	c     *capturer
	slept []time.Duration
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, dir: t.TempDir(), store: &memStore{token: "refresh-0"}}
	r.bank = &fakeBank{refresh: "refresh-0", txs: map[string][]row{}, partial: map[string]bool{},
		accounts: []row{{"key": "A", "type": "USER", "name": "Brukskonto", "balance": 1000.5, "availableBalance": 900, "currencyCode": "NOK"}}}
	srv := httptest.NewServer(r.bank)
	t.Cleanup(srv.Close)
	l, err := OpenLog(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	r.log = l
	bank := &Bank{Base: srv.URL, ClientID: "id", ClientSecret: "secret", HTTP: srv.Client(), Logf: t.Logf,
		Sleep: func(_ context.Context, d time.Duration) error { r.slept = append(r.slept, d); return nil }}
	r.c = &capturer{bank: bank, store: r.store, log: l, loc: oslo, overlap: 90, classified: true,
		now: func() time.Time { return testNow }, logf: t.Logf}
	return r
}

// ledger reads the log the way the read side does.
func (r *rig) ledger() *snapshot {
	r.t.Helper()
	f, err := os.Open(filepath.Join(r.dir, "log.jsonl"))
	if err != nil {
		r.t.Fatal(err)
	}
	defer f.Close()
	v := newView(oslo)
	if _, err := v.advance(f); err != nil {
		r.t.Fatal(err)
	}
	return v.snapshot()
}

func (r *rig) lines() []Record {
	r.t.Helper()
	f, err := os.Open(filepath.Join(r.dir, "log.jsonl"))
	if err != nil {
		r.t.Fatal(err)
	}
	defer f.Close()
	var out []Record
	if _, err := scanLog(f, 0, func(rec Record) { out = append(out, rec) }); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func count(recs []Record, kind string) int {
	n := 0
	for _, r := range recs {
		if r.Kind == kind {
			n++
		}
	}
	return n
}

func describe(txs []Tx) string {
	var b strings.Builder
	for _, t := range txs {
		fmt.Fprintf(&b, "%s %s %.2f %s %s|", t.Date, t.Status, t.Amount, t.Text, t.Category)
	}
	return b.String()
}

func TestHashIgnoresWhatTheBankChangesEveryCall(t *testing.T) {
	a := `{"id":"x1","detailsUrl":"/d/x1","nonUniqueId":"7","amount":-12.50,"classificationInput":{"id":"c1","text":"KIWI"}}`
	b := `{"classificationInput":{"text":"KIWI","id":"c2"},"amount":-12.50,"nonUniqueId":"7","detailsUrl":"/d/x2","id":"x2"}`
	c := `{"id":"x1","detailsUrl":"/d/x1","nonUniqueId":"7","amount":-12.5,"classificationInput":{"id":"c1","text":"KIWI"}}`
	sa, _ := sumOf(kindTransaction, []byte(a))
	sb, _ := sumOf(kindTransaction, []byte(b))
	sc, _ := sumOf(kindTransaction, []byte(c))
	if sa != sb {
		t.Error("the same row with new ids and another key order is a new observation")
	}
	if sa == sc {
		t.Error("the bank writing an amount differently went unnoticed")
	}
	if other, _ := sumOf(kindClassified, []byte(a)); other == sa {
		t.Error("the same bytes under another kind share a hash")
	}
	if _, err := sumOf(kindTransaction, []byte(`{"id":`)); err == nil {
		t.Error("broken JSON hashed")
	}
}

func TestLogSurvivesATornLastLineAndKeepsTheBanksBytes(t *testing.T) {
	dir := t.TempDir()
	l, err := OpenLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"description":"A & B <AS>","amount":-1.50}`)
	sum, _ := sumOf(kindTransaction, raw)
	if err := l.Append(Record{Kind: kindTransaction, At: testNow, SHA256: sum, Account: "A", Raw: raw},
		Record{Kind: kindMark, At: testNow, What: "walked", Account: "A"}); err != nil {
		t.Fatal(err)
	}
	l.Close()
	path := filepath.Join(dir, "log.jsonl")
	whole, _ := os.ReadFile(path)
	if !strings.Contains(string(whole), string(raw)) {
		t.Errorf("the row was rewritten on its way to disk:\n%s", whole)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"kind":"transaction","sha256":"torn`)
	f.Close()

	l, err = OpenLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if !l.Has(sum) || !l.Walked("A") || l.Walked("B") {
		t.Error("the log forgot what it held")
	}
	if now, _ := os.ReadFile(path); string(now) != string(whole) {
		t.Error("the torn tail was not cut back to the last complete line")
	}

	os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte("{not json}\n"+string(whole)), 0o640)
	if _, err := OpenLog(dir); err == nil {
		t.Error("a bad line in the middle was skipped")
	}
}

func TestFirstRunWalksHistoryThenRunsAddOnlyWhatChanged(t *testing.T) {
	r := newRig(t)
	r.bank.accounts = append(r.bank.accounts, row{"key": "B", "type": "SAVING", "name": "Spar", "balance": 5, "currencyCode": "NOK"})
	r.bank.txs["A"] = []row{
		pending("2026-12-12", -45, "Kaffe"),
		pending("2026-12-12", -45, "Kaffe"), // the same purchase twice: nothing tells them apart
		booked("3", "2026-12-10", -120.5, "KIWI"),
		booked("2", "2026-11-02", 30000, "Lønn"),
		booked("1", "2020-05-05", -99, "Netflix"),
	}
	ctx := context.Background()
	if err := r.c.run(ctx); err != nil {
		t.Fatal(err)
	}
	// A: two requests with rows and the empty one that ends the walk.
	// B: quiet for five years is not the end, so one more is asked.
	want := []string{"accounts  ..",
		"transactions A 2021-12-20..2026-12-13", "transactions/classified A 2021-12-20..2026-12-13",
		"transactions A 2016-12-26..2021-12-19", "transactions/classified A 2016-12-26..2021-12-19",
		"transactions A 2012-01-02..2016-12-25", "transactions/classified A 2012-01-02..2016-12-25",
		"transactions B 2021-12-20..2026-12-13", "transactions/classified B 2021-12-20..2026-12-13",
		"transactions B 2016-12-26..2021-12-19", "transactions/classified B 2016-12-26..2021-12-19"}
	if got := strings.Join(r.bank.calls, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if !r.log.Walked("A") || !r.log.Walked("B") {
		t.Error("an account was not marked as walked")
	}
	if r.store.token != r.bank.refresh || r.store.token == "refresh-0" {
		t.Errorf("the store holds %q, the bank expects %q", r.store.token, r.bank.refresh)
	}
	recs := r.lines()
	if n := count(recs, kindTransaction); n != 4 { // the two identical pending rows are one observation
		t.Errorf("%d transaction observations, want 4", n)
	}
	got := describe(r.ledger().Txs)
	if want := "2026-12-12 pending -45.00 Kaffe Dagligvarer|2026-12-12 pending -45.00 Kaffe Dagligvarer|2026-12-10 booked -120.50 KIWI Dagligvarer|2026-11-02 booked 30000.00 Lønn Dagligvarer|2020-05-05 booked -99.00 Netflix Dagligvarer|"; got != want {
		t.Errorf("ledger:\n%s\nwant:\n%s", got, want)
	}

	// Nothing happened at the bank: every id is new, no observation is.
	r.bank.calls = nil
	before := len(recs)
	if err := r.c.run(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(r.bank.calls, "\n"), "accounts  ..\ntransactions A 2026-09-14..2026-12-13\ntransactions/classified A 2026-09-14..2026-12-13\ntransactions B 2026-09-14..2026-12-13\ntransactions/classified B 2026-09-14..2026-12-13"; got != want {
		t.Errorf("second run calls:\n%s", got)
	}
	recs = r.lines()
	if added := recs[before:]; len(added) != 5 || count(added, kindFetch) != 5 {
		t.Errorf("a run with nothing new added %d lines, %d of them fetches; want 5 fetches", len(added), count(added, kindFetch))
	}
	if r.bank.tokens != 1 {
		t.Errorf("%d refreshes while the access token was still good", r.bank.tokens)
	}

	// One coffee is booked, the other withdrawn; the bank re-keys KIWI
	// and the balance moves.
	r.bank.txs["A"] = []row{
		booked("4", "2026-12-12", -45, "Kaffe"),
		booked("3b", "2026-12-10", -120.5, "KIWI"),
		booked("2", "2026-11-02", 30000, "Lønn"),
		booked("1", "2020-05-05", -99, "Netflix"),
	}
	r.bank.accounts[0]["balance"] = 955.5
	if err := r.c.run(ctx); err != nil {
		t.Fatal(err)
	}
	s := r.ledger()
	if got, want := describe(s.Txs), "2026-12-12 booked -45.00 Kaffe Dagligvarer|2026-12-10 booked -120.50 KIWI Dagligvarer|2026-11-02 booked 30000.00 Lønn Dagligvarer|2020-05-05 booked -99.00 Netflix Dagligvarer|"; got != want {
		t.Errorf("ledger after the bank moved on:\n%s\nwant:\n%s", got, want)
	}
	if len(s.Balances) != 3 || *s.Balances[2].Balance != 955.5 || s.Balances[2].Account != "Brukskonto" {
		t.Errorf("balances: %+v", s.Balances)
	}
	if n := count(r.lines(), kindTransaction); n != 6 {
		t.Errorf("%d transaction observations, want 6: nothing is ever removed from the log", n)
	}
}

func TestARowBookedJustInsideARequestsOldEdgeIsNotDropped(t *testing.T) {
	r := newRig(t)
	edge := booked("9", "2026-09-16", -10, "Kant") // booked two days into the 90-day request
	r.bank.txs["A"] = []row{edge}
	if err := r.c.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The bank filters on the day it was made (before the request) and
	// stops returning it; a row well inside the request really is gone.
	r.bank.txs["A"] = nil
	if err := r.c.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := describe(r.ledger().Txs); !strings.Contains(got, "Kant") {
		t.Errorf("the row at the edge was dropped: %q", got)
	}
}

func TestAfterAnOutageTheRequestReachesBackOverIt(t *testing.T) {
	r := newRig(t)
	now := testNow
	r.c.now = func() time.Time { return now }
	r.c.classified = false
	ctx := context.Background()
	if err := r.c.run(ctx); err != nil {
		t.Fatal(err)
	}
	// 200 days of nothing (no login, say), most of it with the bank
	// answering only in part: those reads do not count as reads.
	r.bank.partial["A"] = true
	now = now.AddDate(0, 0, 150)
	r.c.run(ctx)
	r.bank.partial["A"] = false
	now = now.AddDate(0, 0, 50)
	r.bank.calls = nil
	if err := r.c.run(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := r.bank.calls[1], "transactions A 2026-09-14..2027-07-01"; got != want {
		t.Errorf("after 200 days away: %q, want %q", got, want)
	}
	now = now.Add(6 * time.Hour)
	r.bank.calls = nil
	r.c.run(ctx)
	if got, want := r.bank.calls[1], "transactions A 2027-04-02..2027-07-01"; got != want {
		t.Errorf("the run after: %q, want %q", got, want)
	}
}

func TestAccessTokenIsRenewedAndTheNewRefreshTokenSavedFirst(t *testing.T) {
	r := newRig(t)
	now := testNow
	r.c.now = func() time.Time { return now }
	ctx := context.Background()
	if _, err := r.c.token(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(8 * time.Minute)
	if _, err := r.c.token(ctx); err != nil || r.bank.tokens != 1 {
		t.Fatalf("refreshed with two minutes left on the token (%v, %d)", err, r.bank.tokens)
	}
	now = now.Add(90 * time.Second)
	if _, err := r.c.token(ctx); err != nil || r.bank.tokens != 2 || r.store.token != r.bank.refresh {
		t.Fatalf("no refresh inside the last minute (%v, %d refreshes)", err, r.bank.tokens)
	}

	// The store is away: the run goes on with the token in memory, and
	// the next refresh uses that one, not the store's spent copy.
	r.store.fail = 100
	now = now.Add(time.Hour)
	if _, err := r.c.token(ctx); err != nil {
		t.Fatal(err)
	}
	if r.c.unsaved != r.bank.refresh || r.store.token == r.bank.refresh {
		t.Fatal("the unsaved token is not kept in memory")
	}
	r.store.fail = 0
	now = now.Add(time.Hour)
	if _, err := r.c.token(ctx); err != nil {
		t.Fatalf("refresh from the in-memory token: %v", err)
	}
	if r.c.unsaved != "" || r.store.token != r.bank.refresh {
		t.Error("the store did not catch up")
	}

	// Someone else used the stored token: only the owner can fix that.
	r.bank.refresh = "used-elsewhere"
	now = now.Add(time.Hour)
	if _, err := r.c.token(ctx); !errors.Is(err, errLogin) {
		t.Errorf("a rejected refresh token gave %v, want errLogin", err)
	}
}

func TestRateLimitIsWaitedOutAndPartialAnswersAreKeptButNotTrusted(t *testing.T) {
	r := newRig(t)
	r.bank.txs["A"] = []row{pending("2026-12-12", -45, "Kaffe"), booked("3", "2026-12-10", -120.5, "KIWI")}
	r.bank.limited = 2
	r.bank.noClass = true
	ctx := context.Background()
	if err := r.c.run(ctx); err != nil {
		t.Fatal(err)
	}
	waits := 0
	for _, d := range r.slept {
		if d > 30*time.Second {
			waits++
		}
	}
	if waits < 2 {
		t.Errorf("two 429s, %d waits of about a minute (%v)", waits, r.slept)
	}
	if len(r.c.soft) == 0 || !r.log.Walked("A") {
		t.Errorf("the classifier being down should be reported and stop nothing (soft=%v)", r.c.soft)
	}
	if got := describe(r.ledger().Txs); got != "2026-12-12 pending -45.00 Kaffe |2026-12-10 booked -120.50 KIWI |" {
		t.Errorf("ledger without categories: %q", got)
	}

	// The bank says its answer is incomplete and leaves the pending
	// row and a new booked one out... then returns only the new one.
	r.bank.partial["A"] = true
	r.bank.txs["A"] = []row{booked("5", "2026-12-11", -7, "Bane")}
	err := r.c.run(ctx)
	if err == nil || !strings.Contains(err.Error(), "RECENT_TRANSACTIONS_FAILED") {
		t.Fatalf("a partial answer was not an error: %v", err)
	}
	if got := describe(r.ledger().Txs); got != "2026-12-12 pending -45.00 Kaffe |2026-12-11 booked -7.00 Bane |2026-12-10 booked -120.50 KIWI |" {
		t.Errorf("a partial answer removed rows or lost the new one: %q", got)
	}

	// An account whose first walk hit a partial answer is walked again.
	r2 := newRig(t)
	r2.bank.partial["A"] = true
	if err := r2.c.run(ctx); err == nil || r2.log.Walked("A") {
		t.Errorf("walk over a partial answer: err=%v walked=%v", err, r2.log.Walked("A"))
	}
}

func TestKubeStoreReadsAndPatchesOneSecret(t *testing.T) {
	var auth, ctype, method, path string
	data := map[string]string{"refresh_token": "b2xk"} // "old"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, method, path = r.Header.Get("Authorization"), r.Method, r.URL.Path
		if r.Method == http.MethodPatch {
			ctype = r.Header.Get("Content-Type")
			var p struct{ Data map[string]string }
			b, _ := io.ReadAll(r.Body)
			json.Unmarshal(b, &p)
			for k, v := range p.Data {
				data[k] = v
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"kind": "Secret", "data": data})
	}))
	defer srv.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte("sa-token\n"), 0o600)
	s, err := newKubeStore(srv.URL+"/", "finance", "sb1-token", "refresh_token", tok, ca)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Load(context.Background())
	if err != nil || got != "old" {
		t.Fatalf("Load = %q, %v", got, err)
	}
	if auth != "Bearer sa-token" || path != "/api/v1/namespaces/finance/secrets/sb1-token" {
		t.Errorf("request: %s %s with %q", method, path, auth)
	}
	if err := s.Save(context.Background(), "new"); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPatch || ctype != "application/merge-patch+json" || data["refresh_token"] != "bmV3" {
		t.Errorf("save: %s %s %v", method, ctype, data)
	}
	if got, _ := s.Load(context.Background()); got != "new" {
		t.Errorf("Load after Save = %q", got)
	}
}

func TestCaptureHealthSaysWhenTheOwnerIsNeeded(t *testing.T) {
	now := testNow
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	in := func(d time.Duration) *time.Time { t := now.Add(d); return &t }
	for _, c := range []struct {
		st   Status
		ok   bool
		want string
	}{
		{Status{}, true, "no run"},
		{Status{LastRun: ago(time.Hour), LastOK: ago(time.Hour), LoginUntil: in(300 * 24 * time.Hour)}, true, "ok"},
		{Status{LastRun: ago(time.Hour), Error: "x"}, false, "no complete run"},
		{Status{LastRun: ago(time.Hour), LastOK: ago(14 * time.Hour)}, false, "no complete run"},
		{Status{LastRun: ago(time.Hour), LastOK: ago(20 * time.Hour), NeedsLogin: true}, false, "BankID"},
		{Status{LastRun: ago(time.Hour), LastOK: ago(time.Hour), TokenUnsaved: true}, false, "not saved"},
		{Status{LastRun: ago(time.Hour), LastOK: ago(time.Hour), LoginUntil: in(10*24*time.Hour + time.Hour)}, false, "expires in 10 days"},
	} {
		ok, why := captureHealth(c.st, now, 13*time.Hour, 14*24*time.Hour)
		if ok != c.ok || !strings.Contains(why, c.want) {
			t.Errorf("%+v: %v %q, want %v %q", c.st, ok, why, c.ok, c.want)
		}
	}
}

func TestFileStoreIsPrivateAndAtomic(t *testing.T) {
	p := filepath.Join(t.TempDir(), "token")
	s := fileStore{p}
	if _, err := s.Load(context.Background()); err == nil {
		t.Error("a missing file loaded")
	}
	if err := s.Save(context.Background(), "abc"); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if got, _ := s.Load(context.Background()); got != "abc" || st.Mode().Perm() != 0o600 {
		t.Errorf("token %q, mode %v", got, st.Mode().Perm())
	}
}

func TestReadSideWantsTheTokenAndSumsMonths(t *testing.T) {
	r := newRig(t)
	r.bank.txs["A"] = []row{
		pending("2026-12-12", -45, "Kaffe"),
		booked("3", "2026-12-10", -120.5, "KIWI"),
		booked("2", "2026-11-02", 30000, "Lønn"),
		booked("1", "2026-11-01", -0.1, "Netflix"),
		booked("0", "2026-11-01", -0.2, "Netflix"),
	}
	if err := r.c.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	writeStatus(r.dir, Status{NeedsLogin: true})
	rd := newReader(r.dir, oslo)
	if err := rd.refresh(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rd.handler("s3cret", 13*time.Hour, 14*24*time.Hour))
	defer srv.Close()
	get := func(path, token string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := get("/healthz", ""); code != 200 {
		t.Errorf("healthz: %d", code)
	}
	for _, p := range []string{"/v1/transactions", "/v1/months", "/v1/accounts", "/v1/balances", "/v1/status"} {
		if code, body := get(p, ""); code != 401 || strings.Contains(body, "KIWI") {
			t.Errorf("%s without a token: %d", p, code)
		}
		if code, _ := get(p, "wrong"); code != 401 {
			t.Errorf("%s with a wrong token: %d", p, code)
		}
	}
	_, body := get("/v1/months?from=2026-11-01&to=2026-11-30", "s3cret")
	var mo []Month
	json.Unmarshal([]byte(body), &mo)
	if len(mo) != 1 || mo[0].Month != "2026-11" || mo[0].Out != 0.3 || mo[0].In != 30000 || mo[0].Net != 29999.7 || mo[0].Count != 3 || mo[0].T != ms("2026-11-01") {
		t.Errorf("months: %s", body)
	}
	// Grafana sends its time range as epoch milliseconds.
	_, body = get(fmt.Sprintf("/v1/months?wide=out&from=%d&to=%d", ms("2026-11-01"), ms("2026-12-13")+3600_000), "s3cret")
	var w []map[string]any
	json.Unmarshal([]byte(body), &w)
	if len(w) != 2 || w[0]["Dagligvarer"] != 0.3 || w[1]["Dagligvarer"] != 165.5 || w[0]["t"] != float64(ms("2026-11-01")) {
		t.Errorf("wide months: %s", body)
	}
	_, body = get("/v1/categories", "s3cret")
	if !strings.Contains(body, `"out":165.8`) || strings.Count(body, "month") != 1 {
		t.Errorf("categories: %s", body)
	}
	_, body = get("/v1/balances?wide=1", "s3cret")
	if !strings.Contains(body, `"Brukskonto":1000.5`) {
		t.Errorf("wide balances: %s", body)
	}
	// The status page's check: no token, and nothing of the ledger.
	if code, body := get("/capturez", ""); code != 503 || !strings.Contains(body, "BankID") || strings.Contains(body, "KIWI") {
		t.Errorf("capturez with a refused token: %d %q", code, body)
	}
	_, body = get("/v1/transactions?status=pending&format=ndjson", "s3cret")
	if strings.Count(body, "\n") != 1 || !strings.Contains(body, `"text":"Kaffe"`) || !strings.Contains(body, `"account":"Brukskonto"`) {
		t.Errorf("ndjson: %q", body)
	}
	_, body = get("/v1/status", "s3cret")
	if !strings.Contains(body, `"needs_login":true`) || !strings.Contains(body, `"transactions":5`) {
		t.Errorf("status: %s", body)
	}
	// A request must not be able to turn the read side into a writer.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/transactions", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", resp.StatusCode)
	}
}
