package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the image is scratch: no zoneinfo on disk
)

// maxWindows bounds the walk back through an account's history: 8
// requests of 5 years.
const maxWindows = 8

// capturer is one process's hold on the bank: it turns the stored
// refresh token into access tokens, asks for accounts and
// transactions, and appends what is new to the log.
type capturer struct {
	bank       *Bank
	store      TokenStore
	log        *Log
	loc        *time.Location
	overlap    int  // days re-read on every run
	classified bool // also keep the bank's categorised rows
	now        func() time.Time
	logf       func(string, ...any)

	access      string
	accessUntil time.Time
	// unsaved is a refresh token the bank has issued and the store
	// does not hold yet. While it is set, the store's copy is spent
	// and this process's memory is the only place the key exists.
	unsaved    string
	loginUntil time.Time
	soft       []error // failures that do not stop a run
}

// token returns a usable access token, refreshing when the last one is
// about to expire. A refresh replaces the refresh token; the new one
// is saved before anything else is done with the access token.
func (c *capturer) token(ctx context.Context) (string, error) {
	if c.access != "" && c.now().Before(c.accessUntil) {
		return c.access, nil
	}
	refresh := c.unsaved
	if refresh == "" {
		var err error
		if refresh, err = c.store.Load(ctx); err != nil {
			return "", fmt.Errorf("load refresh token: %w", err)
		}
	}
	t, err := c.bank.Refresh(ctx, refresh)
	if err != nil {
		return "", err
	}
	now := c.now()
	c.unsaved = t.Refresh
	c.access, c.accessUntil = t.Access, now.Add(time.Duration(t.ExpiresIn-60)*time.Second)
	if t.RefreshAbsolute > 0 {
		c.loginUntil = now.Add(time.Duration(t.RefreshAbsolute) * time.Second)
	}
	if err := c.save(ctx); err != nil {
		// Keep going: the token works from memory for as long as this
		// process lives, and every later refresh tries the store again.
		c.logf("REFRESH TOKEN NOT SAVED (%v): if this process stops before a save succeeds, a new BankID login is needed", err)
	}
	return c.access, nil
}

func (c *capturer) save(ctx context.Context) error {
	var err error
	for try := 0; try < 4; try++ {
		if err = c.store.Save(ctx, c.unsaved); err == nil {
			c.unsaved = ""
			return nil
		}
		if c.bank.Sleep(ctx, time.Duration(1<<try)*time.Second) != nil {
			break
		}
	}
	return err
}

// observe turns the rows of one response into the records to append:
// an observation for each row whose content is not held yet, and the
// short hash of every row in the bank's order.
func (c *capturer) observe(kind string, rows []json.RawMessage, at time.Time, account func(json.RawMessage) string) (recs []Record, seq []string, err error) {
	batch := map[string]bool{}
	seq = make([]string, 0, len(rows))
	for _, raw := range rows {
		sum, err := sumOf(kind, raw)
		if err != nil {
			return nil, nil, fmt.Errorf("%s row: %w", kind, err)
		}
		seq = append(seq, short(sum))
		if c.log.Has(sum) || batch[sum] {
			continue
		}
		batch[sum] = true
		recs = append(recs, Record{Kind: kind, At: at, SHA256: sum, Account: account(raw), Raw: raw})
	}
	return recs, seq, nil
}

type account struct {
	Key  string `json:"key"`
	Type string `json:"type"`
}

func (c *capturer) accounts(ctx context.Context) ([]account, error) {
	tok, err := c.token(ctx)
	if err != nil {
		return nil, err
	}
	env, err := c.bank.Accounts(ctx, tok)
	if err != nil {
		return nil, err
	}
	var list []account
	for _, raw := range env.Rows {
		var a account
		if err := json.Unmarshal(raw, &a); err != nil || a.Key == "" {
			return nil, fmt.Errorf("account without a key (%v)", err)
		}
		list = append(list, a)
	}
	at := c.now().UTC().Truncate(time.Second)
	recs, seq, err := c.observe(kindAccount, env.Rows, at, func(raw json.RawMessage) string {
		var a account
		json.Unmarshal(raw, &a)
		return a.Key
	})
	if err != nil {
		return nil, err
	}
	recs = append(recs, Record{Kind: kindFetch, At: at, What: "accounts", Seq: seq, New: len(recs), Errors: env.Errors})
	if err := c.log.Append(recs...); err != nil {
		return nil, err
	}
	c.logf("accounts: %d, %d changed", len(list), len(recs)-1)
	if env.Errors != nil {
		// The list may be short; what it does hold is still read.
		c.soft = append(c.soft, fmt.Errorf("accounts: the bank reported %s", snippet(env.Errors)))
	}
	return list, nil
}

// window reads one account's rows for from..to and appends what is
// new. It reports how many rows the bank returned. A response the bank
// itself calls partial is kept and is an error.
func (c *capturer) window(ctx context.Context, a account, label, from, to string) (int, error) {
	rows := -1
	for _, classified := range []bool{false, true} {
		if classified && !c.classified {
			break
		}
		kind, what := kindTransaction, "transactions"
		if classified {
			kind, what = kindClassified, "classified"
		}
		tok, err := c.token(ctx)
		if err != nil {
			return rows, err
		}
		env, err := c.bank.Transactions(ctx, tok, a.Key, from, to, classified)
		if err == nil && env.Errors != nil {
			err = fmt.Errorf("the bank reported %s", snippet(env.Errors))
		}
		if env.Rows != nil || err == nil {
			at := c.now().UTC().Truncate(time.Second)
			recs, seq, oerr := c.observe(kind, env.Rows, at, func(json.RawMessage) string { return a.Key })
			if oerr != nil {
				return rows, oerr
			}
			recs = append(recs, Record{Kind: kindFetch, At: at, What: what, Account: a.Key, From: from, To: to, Seq: seq, New: len(recs), Errors: env.Errors})
			if aerr := c.log.Append(recs...); aerr != nil {
				return rows, aerr
			}
			c.logf("%s %s %s..%s: %d rows, %d new", label, what, from, to, len(seq), len(recs)-1)
			if !classified {
				rows = len(seq)
			}
		}
		if err != nil {
			if !classified {
				return rows, fmt.Errorf("%s..%s: %w", from, to, err)
			}
			// The categories are the bank's opinion about rows that are
			// already held; missing them does not make the run a failure
			// of the record.
			c.soft = append(c.soft, fmt.Errorf("%s classified %s..%s: %w", label, from, to, err))
		}
	}
	return rows, nil
}

// history reads one account. The first time, it walks back in 5-year
// requests until one comes back empty and then marks the account as
// walked; after that it re-reads the overlap days before the last
// complete read, which is where pending rows settle and late bookings
// land.
func (c *capturer) history(ctx context.Context, a account, label string, today time.Time) error {
	day := func(back int) string { return today.AddDate(0, 0, -back).Format(dateLayout) }
	if c.log.Walked(a.Key) {
		// After an outage the request reaches back over it as well: the
		// overlap is counted from the last complete read, not from today.
		back := c.overlap
		if last := c.log.LastRead(a.Key); !last.IsZero() {
			// Calendar days, counted at noon so a clock change in
			// between does not cost one.
			noon := func(t time.Time) time.Time {
				y, m, d := t.In(c.loc).Date()
				return time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
			}
			back += max(0, int(noon(today).Sub(noon(last)).Hours()/24))
		}
		_, err := c.window(ctx, a, label, day(min(back, maxSpan-1)), day(0))
		return err
	}
	for i := 0; i < maxWindows; i++ {
		n, err := c.window(ctx, a, label, day((i+1)*maxSpan-1), day(i*maxSpan))
		if err != nil {
			return err
		}
		// An empty first request is an account that has been quiet for
		// five years, not one without a past: look one further.
		if n == 0 && i > 0 {
			break
		}
	}
	return c.log.Append(Record{Kind: kindMark, At: c.now().UTC().Truncate(time.Second), What: "walked", Account: a.Key})
}

// run is one pass over every account. One account failing does not
// stop the others. What it returns is a failure of the record; what
// it leaves in c.soft is not (the bank's categories, a short account
// list).
func (c *capturer) run(ctx context.Context) error {
	c.soft = nil
	today := c.now().In(c.loc)
	accounts, err := c.accounts(ctx)
	if err != nil {
		return err
	}
	errs := []error{}
	for i, a := range accounts {
		label := fmt.Sprintf("%s#%d", strings.ToLower(a.Type), i)
		if err := c.history(ctx, a, label, today); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			errs = append(errs, fmt.Errorf("%s: %w", label, err))
		}
	}
	return errors.Join(errs...)
}

// Status is what the capturer says about itself, in status.json beside
// the log. It is rewritten after every run and is not part of the
// record: losing it loses nothing.
type Status struct {
	LastRun *time.Time `json:"last_run,omitempty"`
	LastOK  *time.Time `json:"last_ok,omitempty"`
	Error   string     `json:"error,omitempty"`
	// NeedsLogin: the bank refused the refresh token; nothing will be
	// captured until the owner logs in with BankID again.
	NeedsLogin bool `json:"needs_login"`
	// LoginUntil: when the current login stops being refreshable (365
	// days after it was made), whatever this software does.
	LoginUntil *time.Time `json:"login_until,omitempty"`
	// TokenUnsaved: the current refresh token exists only in the
	// capturer's memory.
	TokenUnsaved bool `json:"token_unsaved"`
}

func readStatus(dir string) Status {
	var s Status
	if b, err := os.ReadFile(filepath.Join(dir, "status.json")); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

func writeStatus(dir string, s Status) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".status.json.tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "status.json"))
}

func readSecretFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if s := strings.TrimSpace(string(b)); s != "" {
		return s, nil
	}
	return "", fmt.Errorf("%s is empty", path)
}

func newBank(api, idFile, secretFile string) (*Bank, error) {
	if idFile == "" || secretFile == "" {
		return nil, errors.New("-client-id-file and -client-secret-file are required")
	}
	id, err := readSecretFile(idFile)
	if err != nil {
		return nil, err
	}
	secret, err := readSecretFile(secretFile)
	if err != nil {
		return nil, err
	}
	return &Bank{
		Base: strings.TrimSuffix(api, "/"), ClientID: id, ClientSecret: secret,
		HTTP:  &http.Client{Timeout: 90 * time.Second},
		Sleep: sleepCtx, Logf: log.Printf,
	}, nil
}

func captureCmd(args []string) error {
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	data := fs.String("data", "", "directory holding log.jsonl")
	api := fs.String("api", "https://api.sparebank1.no", "bank API base URL")
	idFile := fs.String("client-id-file", "", "file holding the personal client's id")
	secretFile := fs.String("client-secret-file", "", "file holding the personal client's secret")
	tokenFile := fs.String("token-file", "", "keep the refresh token in this file (local use)")
	tokenSecret := fs.String("token-secret", "", "keep the refresh token in this Kubernetes Secret, as namespace/name")
	tokenKey := fs.String("token-key", "refresh_token", "the Secret's key")
	kubeAPI := fs.String("kube-api", "https://kubernetes.default.svc", "kube API base URL")
	kubeToken := fs.String("kube-token-file", "/var/run/secrets/kubernetes.io/serviceaccount/token", "ServiceAccount token file")
	kubeCA := fs.String("kube-ca-file", "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt", "kube API CA file")
	every := fs.Duration("every", 6*time.Hour, "time between runs")
	retry := fs.Duration("retry", 15*time.Minute, "time until the next run after a failed one")
	overlap := fs.Int("overlap", 90, "days re-read on every run")
	classified := fs.Bool("classified", true, "also keep the bank's categorised rows")
	tz := fs.String("tz", "Europe/Oslo", "the bank's time zone: what day it is")
	once := fs.Bool("once", false, "run once and exit")
	fs.Parse(args)
	if *data == "" {
		return errors.New("capture: -data is required")
	}
	if *overlap < 1 || *overlap >= maxSpan {
		return fmt.Errorf("capture: -overlap must be 1..%d days", maxSpan-1)
	}
	loc, err := time.LoadLocation(*tz)
	if err != nil {
		return err
	}
	bank, err := newBank(*api, *idFile, *secretFile)
	if err != nil {
		return fmt.Errorf("capture: %w", err)
	}
	var store TokenStore
	switch {
	case *tokenFile != "" && *tokenSecret == "":
		store = fileStore{*tokenFile}
	case *tokenSecret != "" && *tokenFile == "":
		ns, name, ok := strings.Cut(*tokenSecret, "/")
		if !ok || ns == "" || name == "" {
			return errors.New("capture: -token-secret wants namespace/name")
		}
		if store, err = newKubeStore(*kubeAPI, ns, name, *tokenKey, *kubeToken, *kubeCA); err != nil {
			return fmt.Errorf("capture: %w", err)
		}
	default:
		return fmt.Errorf("capture: %w", errNoStore)
	}
	l, err := OpenLog(*data)
	if err != nil {
		return err
	}
	defer l.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	c := &capturer{bank: bank, store: store, log: l, loc: loc, overlap: *overlap, classified: *classified, now: time.Now, logf: log.Printf}
	st := readStatus(*data)
	for {
		err := c.run(ctx)
		if ctx.Err() != nil {
			return nil
		}
		now := time.Now().UTC().Truncate(time.Second)
		st.LastRun, st.Error, st.NeedsLogin, st.TokenUnsaved = &now, "", errors.Is(err, errLogin), c.unsaved != ""
		if !c.loginUntil.IsZero() {
			until := c.loginUntil.UTC().Truncate(time.Second)
			st.LoginUntil = &until
		}
		wait := *every
		switch soft := errors.Join(c.soft...); {
		case err != nil:
			st.Error, wait = err.Error(), min(*every, *retry)
			log.Printf("run failed: %v", err)
		case soft != nil:
			st.LastOK, st.Error = &now, "partial: "+soft.Error()
			log.Printf("run complete, partial: %v", soft)
		default:
			st.LastOK = &now
			log.Printf("run complete")
		}
		if werr := writeStatus(*data, st); werr != nil {
			log.Printf("status: %v", werr)
		}
		if *once {
			return err
		}
		if sleepCtx(ctx, wait) != nil {
			return nil
		}
	}
}

// loginCmd is the one act that needs the owner: a BankID login in a
// browser, once a year. It leaves the first refresh token in a file
// and prints nothing secret.
func loginCmd(args []string) error {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	api := fs.String("api", "https://api.sparebank1.no", "bank API base URL")
	idFile := fs.String("client-id-file", "", "file holding the personal client's id")
	secretFile := fs.String("client-secret-file", "", "file holding the personal client's secret")
	redirect := fs.String("redirect-uri", "https://localhost", "the redirect URI registered for the client")
	finInst := fs.String("fin-inst", "", "the bank, e.g. fid-smn (optional: chosen in the browser otherwise)")
	out := fs.String("token-file", "", "where to leave the refresh token (0600)")
	fs.Parse(args)
	if *out == "" {
		return errors.New("login: -token-file is required")
	}
	bank, err := newBank(*api, *idFile, *secretFile)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	state := hex.EncodeToString(nonce)
	fmt.Printf("Open this in a browser and log in with BankID:\n\n  %s\n\n", bank.AuthorizeURL(state, *redirect, *finInst))
	fmt.Println("The browser ends on the redirect URI with ?code=…&state=… in the address bar")
	fmt.Println("(the page itself may fail to load). The code works once, for 2 minutes.")
	fmt.Print("\nPaste the full address: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return err
	}
	u, err := url.Parse(strings.TrimSpace(line))
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	if u.Query().Get("code") == "" {
		return errors.New("login: no code= in that address")
	}
	if u.Query().Get("state") != state {
		return errors.New("login: that address belongs to another login attempt; start again")
	}
	t, err := bank.Exchange(context.Background(), u.Query().Get("code"), state, *redirect)
	if err != nil {
		return fmt.Errorf("login: %w (the code is spent; start again)", err)
	}
	if err := (fileStore{*out}).Save(context.Background(), t.Refresh); err != nil {
		return err
	}
	fmt.Printf("\nRefresh token written to %s.\n", *out)
	fmt.Printf("It must be used within %d days and stops working %d days from now.\n", t.RefreshIdle/86400, t.RefreshAbsolute/86400)
	return nil
}
