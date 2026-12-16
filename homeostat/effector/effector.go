// Package effector is the contract for acting on the world. An
// effector kind is code; what a loop may do with it is a Grant
// (homeostat invariant 4). Kinds live in sub-packages
// (effector/ntfy, ...) and are put in a Registry by cmd/homeostat.
//
// An effector does what it is told once. Whether to act, at which
// tier, in shadow or not, is the engine's business: an effector is
// never called for a shadow act, and never decides anything.
package effector

import (
	"context"
	"errors"
	"fmt"

	"github.com/marnyg/talos-config/homeostat/model"
)

// Request is one act the arbiter chose.
type Request struct {
	Loop     model.Loop
	Grant    model.Grant
	Estimate model.Estimate
	X        float64
	// State is the loop's band state with hysteresis applied: what an
	// effector should read "breach" from, not X.
	State model.BandState
	// Text is the message for the human, already worded.
	Text string
	// Act is the seq of the acted event, appended before this call, for
	// callbacks (a notification's "done" button names it).
	Act int64
	// Verbatim says the grant's params are text the owner approved
	// exactly as it stands (an agent.once on a card): an effector sends
	// it unchanged and fills no placeholder. Only the engine sets it;
	// no ledger field reaches it.
	Verbatim bool
}

// Result is what the act made.
type Result struct {
	// Ref is a URL or id of what was created, if anything.
	Ref    string
	Detail string
}

// Effector carries out a Request.
type Effector interface {
	// Actuates is false for a kind that only informs the human
	// (notify): such a kind is all a remind-tier grant may use.
	Actuates() bool
	Do(ctx context.Context, req Request, s model.Secrets) (Result, error)
}

// Registry maps a kind name to its implementation.
type Registry map[string]Effector

// ErrUnknownKind is returned for a grant whose kind is not built in.
var ErrUnknownKind = errors.New("effector: unknown kind")

// Do dispatches on the grant's effector kind.
func (r Registry) Do(ctx context.Context, req Request, s model.Secrets) (Result, error) {
	k, ok := r[req.Grant.Effector]
	if !ok {
		return Result{}, fmt.Errorf("%w %q", ErrUnknownKind, req.Grant.Effector)
	}
	return k.Do(ctx, req, s)
}

// Notify is the kind name every deployment has: it tells the human.
const Notify = "notify"
