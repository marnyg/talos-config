// Package authz holds the one thing that may write purpose into the
// ledger: a Human. A Human is proof that a request carried a
// gateway-signed token the bridge accepted (ADR-0032, homeostat
// invariant 2). Its fields are unexported so that no other package can
// make one: an engine, a model tool or a sensor has no way to decide.
//
// This package must not import homeostat/model (model imports it).
package authz

import (
	"errors"
	"net/http"
	"testing"
)

// Human is a verified person-side caller. The zero value is not valid.
type Human struct {
	name string
	ok   bool
}

// Name is the device name the gateway vouched for (X-Mesh-Name).
func (h Human) Name() string { return h.name }

// Valid reports whether h came from a Verifier (or a test).
func (h Human) Valid() bool { return h.ok }

// Why a Verifier refused. A caller answers 401 for ErrNotHuman, 403 for
// ErrForbidden, and 502 for any other error: the verifier could not ask
// (the identity bridge did not answer), so nobody was verified either way.
var (
	// ErrNotHuman: the request carries no token the bridge accepts.
	ErrNotHuman = errors.New("authz: no human behind this request")
	// ErrForbidden: the token is good, but the device is not in the group.
	ErrForbidden = errors.New("authz: the device is verified but not in the group")
)

// Verifier turns a request into a Human, or refuses.
type Verifier interface {
	Verify(r *http.Request) (Human, error)
}

// human is the only constructor; implementations of Verifier live in
// this package for that reason.
func human(name string) Human { return Human{name: name, ok: true} }

// ForTest makes a Human in tests. It takes a testing.TB so that
// non-test code cannot call it; `rg 'authz\.ForTest' --glob
// '!*_test.go'` must stay empty (ADR-0001, Confirmation).
func ForTest(t testing.TB, name string) Human {
	t.Helper()
	return human(name)
}
