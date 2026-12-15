// Bridge is the Verifier the app runs with: it asks the cluster's
// identity bridge (siwe-oidc's /authz, the same gate the Ingress uses)
// whether the token a request carries belongs to a device in a group.
// It is the only non-test place a Human is made (invariant 2): the app
// re-asks for every write because pods reach the Service directly and
// nothing in the network stops them (ADR-0032).
package authz

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// errUnreachable is the cause of every "could not ask" error: it wraps
// neither ErrNotHuman nor ErrForbidden, so a caller answers 502.
var errUnreachable = errors.New("authz: the identity bridge did not answer")

// Header names the gateway and the bridge use.
const (
	headerToken    = "X-Mesh-Token"
	headerOriginal = "X-Original-URL"
	headerUser     = "X-Auth-Request-Preferred-Username"
)

// Bridge verifies against URL (e.g.
// http://siwe-oidc.sso.svc.cluster.local/authz) for Group (admins).
// HTTP nil means a client with a five-second timeout.
type Bridge struct {
	URL   string
	Group string
	HTTP  *http.Client
}

var defaultClient = &http.Client{Timeout: 5 * time.Second}

// Verify forwards the request's mesh token, and the URL it was sent to
// (the bridge checks the token's audience against its host), and makes
// a Human of the device name the bridge answers 200 with.
func (b Bridge) Verify(r *http.Request) (Human, error) {
	tok := r.Header.Get(headerToken)
	if tok == "" {
		// A pod, or anything that did not come through the gateway.
		return Human{}, fmt.Errorf("%w: no %s", ErrNotHuman, headerToken)
	}
	u, err := url.Parse(b.URL)
	if err != nil || u.Host == "" {
		return Human{}, fmt.Errorf("%w: bridge url %q is not a url", errUnreachable, b.URL)
	}
	q := u.Query()
	q.Set("group", b.Group)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u.String(), nil)
	if err != nil {
		return Human{}, fmt.Errorf("%w: %v", errUnreachable, err)
	}
	req.Header.Set(headerToken, tok)
	req.Header.Set(headerOriginal, originalURL(r))
	c := b.HTTP
	if c == nil {
		c = defaultClient
	}
	res, err := c.Do(req)
	if err != nil {
		// The cause names a host and a timeout, never the token.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return Human{}, fmt.Errorf("%w: %v", errUnreachable, err)
	}
	res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		name := strings.TrimSpace(res.Header.Get(headerUser))
		if name == "" {
			return Human{}, fmt.Errorf("%w: the bridge said yes but named no device", ErrNotHuman)
		}
		return human(name), nil
	case http.StatusUnauthorized:
		return Human{}, fmt.Errorf("%w (the bridge refused the token)", ErrNotHuman)
	case http.StatusForbidden:
		return Human{}, fmt.Errorf("%w (bridge answered 403)", ErrForbidden)
	}
	// A 5xx or anything unexpected: the bridge could not judge the token.
	return Human{}, fmt.Errorf("%w (bridge answered %d)", errUnreachable, res.StatusCode)
}

// originalURL is where the browser sent r: the gateway terminates TLS,
// so the scheme comes from X-Forwarded-Proto when it says one. Only the
// host matters to the bridge (the token's audience), and the Host
// header is what the gateway signed for.
func originalURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p == "http" || p == "https" {
		scheme = p
	}
	return scheme + "://" + r.Host + r.URL.RequestURI()
}
