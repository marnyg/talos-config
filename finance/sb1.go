package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// What is known about SpareBank 1's personal API, measured 2026-12-13
// (spike talos-config-z7jp) and relied on here:
//
//   - OAuth2 code flow behind BankID. The access token lives 10
//     minutes. The refresh token is replaced on every use, dies after
//     60 days unused and 365 days after the login whatever happens.
//   - No scopes: the token that reads transactions can also move money
//     between the owner's accounts. This file has no code path that
//     sends anything but a GET to the banking API.
//   - One request spans at most 5 years. History reaches back about
//     14 years.
//   - /transactions* allows a burst of 20 calls and refills about one
//     a minute; the only signal is x-ratelimit-remaining.
//   - A 200 can be partial: the body carries an errors list.
const (
	accept     = "application/vnd.sparebank1.v1+json; charset=utf-8"
	userAgent  = "talos-config-finance/0 (personal client)"
	maxBody    = 64 << 20
	maxSpan    = 1820 // days in one request, safely under the bank's 5 years
	ratePause  = 61 * time.Second
	rateRetry  = 6
	dateLayout = "2006-01-02"
)

// Bank is the client. It holds the client credentials; tokens are
// passed in and handed back, never kept.
type Bank struct {
	Base         string // https://api.sparebank1.no
	ClientID     string
	ClientSecret string
	HTTP         *http.Client
	// Sleep waits or returns the context's error; a test replaces it.
	Sleep func(context.Context, time.Duration) error
	Logf  func(string, ...any)

	notBefore map[string]time.Time // per rate bucket
}

// Token is what the token endpoint returns.
type Token struct {
	Access          string `json:"access_token"`
	Refresh         string `json:"refresh_token"`
	ExpiresIn       int64  `json:"expires_in"`
	RefreshIdle     int64  `json:"refresh_token_expires_in"`
	RefreshAbsolute int64  `json:"refresh_token_absolute_expires_in"`
}

// errLogin means the bank no longer accepts the refresh token: only a
// BankID login by the owner fixes it.
var errLogin = errors.New("the bank rejected the refresh token: a new BankID login is needed (finance login)")

func (b *Bank) token(ctx context.Context, form url.Values) (Token, error) {
	form.Set("client_id", b.ClientID)
	form.Set("client_secret", b.ClientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.Base+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := b.HTTP.Do(req)
	if err != nil {
		return Token{}, fmt.Errorf("token endpoint: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Token{}, fmt.Errorf("token endpoint: %w", err)
	}
	// The body of a failure is not reported: it is not known to be
	// free of what was sent.
	if resp.StatusCode != http.StatusOK {
		return Token{}, fmt.Errorf("token endpoint: %w", &httpError{resp.StatusCode, "(body withheld)"})
	}
	var t Token
	if err := json.Unmarshal(body, &t); err != nil {
		return Token{}, fmt.Errorf("token endpoint: %w", err)
	}
	if t.Access == "" || t.Refresh == "" {
		return Token{}, errors.New("token endpoint: response without access_token or refresh_token")
	}
	return t, nil
}

// Refresh trades a refresh token for an access token and the NEXT
// refresh token. The one passed in must be considered spent.
func (b *Bank) Refresh(ctx context.Context, refresh string) (Token, error) {
	t, err := b.token(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	var he *httpError
	if errors.As(err, &he) && (he.status == http.StatusBadRequest || he.status == http.StatusUnauthorized) {
		return Token{}, fmt.Errorf("%w (%v)", errLogin, err)
	}
	return t, err
}

// Exchange trades the code of a BankID login for the first tokens.
func (b *Bank) Exchange(ctx context.Context, code, state, redirect string) (Token, error) {
	return b.token(ctx, url.Values{
		"grant_type": {"authorization_code"}, "code": {code},
		"state": {state}, "redirect_uri": {redirect},
	})
}

// AuthorizeURL is where the owner logs in.
func (b *Bank) AuthorizeURL(state, redirect, finInst string) string {
	q := url.Values{"client_id": {b.ClientID}, "state": {state}, "redirect_uri": {redirect}, "response_type": {"code"}}
	if finInst != "" {
		q.Set("finInst", finInst)
	}
	return b.Base + "/oauth/authorize?" + q.Encode()
}

type httpError struct {
	status int
	body   string
}

func (e *httpError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.status, e.body) }

// get is the only request this software makes to the banking API. It
// waits out the rate limit: before a call when the last answer in the
// same bucket said nothing is left, and after a 429.
func (b *Bank) get(ctx context.Context, access, path string, q url.Values) ([]byte, error) {
	bucket := "other"
	if strings.Contains(path, "/transactions") {
		bucket = "transactions"
	}
	u := b.Base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	for try := 0; ; try++ {
		if wait := time.Until(b.notBefore[bucket]); wait > 0 {
			if err := b.Sleep(ctx, wait); err != nil {
				return nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+access)
		req.Header.Set("Accept", accept)
		req.Header.Set("User-Agent", userAgent)
		resp, err := b.HTTP.Do(req)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if len(body) > maxBody {
			return nil, fmt.Errorf("%s: response larger than %d bytes", path, maxBody)
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.Header.Get("x-ratelimit-remaining") == "0" {
			if b.notBefore == nil {
				b.notBefore = map[string]time.Time{}
			}
			b.notBefore[bucket] = time.Now().Add(ratePause)
		}
		switch {
		case resp.StatusCode == http.StatusOK:
			return body, nil
		case resp.StatusCode == http.StatusTooManyRequests && try < rateRetry:
			b.Logf("%s: rate limited, waiting %s", path, ratePause)
			continue
		}
		return nil, fmt.Errorf("%s: %w", path, &httpError{resp.StatusCode, snippet(body)})
	}
}

// envelope is the shape of every list the banking API returns: the
// rows under one key, and the bank's own account of what it could not
// fetch.
type envelope struct {
	Rows   []json.RawMessage
	Errors json.RawMessage // nil when the list is empty or absent
}

func parseEnvelope(body []byte, key string) (envelope, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return envelope{}, err
	}
	var env envelope
	if raw, ok := m[key]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &env.Rows); err != nil {
			return envelope{}, fmt.Errorf("%s: %w", key, err)
		}
	} else if !ok {
		return envelope{}, fmt.Errorf("response has no %q", key)
	}
	if raw, ok := m["errors"]; ok {
		var list []json.RawMessage
		if err := json.Unmarshal(raw, &list); err != nil || len(list) > 0 {
			env.Errors = raw
		}
	}
	return env, nil
}

// Accounts lists the owner's accounts, the credit card's among them.
func (b *Bank) Accounts(ctx context.Context, access string) (envelope, error) {
	body, err := b.get(ctx, access, "/personal/banking/accounts", url.Values{"includeCreditCardAccounts": {"true"}})
	if err != nil {
		return envelope{}, err
	}
	return parseEnvelope(body, "accounts")
}

// Transactions returns one account's rows for the days from..to, both
// included. classified asks the endpoint that adds the bank's
// categories; its rows wrap the same transaction.
func (b *Bank) Transactions(ctx context.Context, access, account, from, to string, classified bool) (envelope, error) {
	path := "/personal/banking/transactions"
	if classified {
		path += "/classified"
	}
	body, err := b.get(ctx, access, path, url.Values{
		"accountKey": {account}, "fromDate": {from}, "toDate": {to},
		"source": {"ALL"}, "rowLimit": {"100000"},
	})
	if err != nil {
		return envelope{}, err
	}
	return parseEnvelope(body, "transactions")
}

func snippet(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
