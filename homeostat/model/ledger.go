package model

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
)

// Level is who may write an event (ADR-0001, outcome 1).
type Level string

const (
	Purpose  Level = "purpose"  // a verified human only
	Adapt    Level = "adapt"    // the system: proposals, closed-list tuning
	Regulate Level = "regulate" // the system: acts, outcomes, band changes
)

// Actor is who an event is attributed to.
type Actor struct {
	// Kind is "human", "system" or "model".
	Kind string `json:"kind"`
	// Name is the device name, the component, or the model id.
	Name string `json:"name"`
}

func System(component string) Actor { return Actor{Kind: "system", Name: component} }
func Model(id string) Actor         { return Actor{Kind: "model", Name: id} }

// Event is one line of the ledger. Seq and At are assigned by the
// store; Level is implied by Type and checked by the store.
type Event struct {
	Seq     int64           `json:"seq"`
	At      time.Time       `json:"at"`
	Level   Level           `json:"level"`
	Type    string          `json:"type"`
	Loop    LoopID          `json:"loop,omitempty"`
	Actor   Actor           `json:"actor"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Event types and their payloads. The level of a type is fixed.
const (
	// purpose
	EvLoopSet        = "loop.set"        // Loop (whole spec: new or replacement)
	EvLoopShadow     = "loop.shadow"     // Flag
	EvLoopPaused     = "loop.paused"     // Flag
	EvLoopRetired    = "loop.retired"    // none
	EvValueStated    = "value.stated"    // Text
	EvValueWithdrawn = "value.withdrawn" // Ref (seq of the value.stated)
	EvDecided        = "decided"         // Decided
	EvActOnce        = "act.once"        // ActOnce: one approved act of a propose-tier grant

	// adapt
	EvProposed        = "proposed"         // Proposal
	EvProposalExpired = "proposal.expired" // Ref (by proposal id)
	EvTuned           = "tuned"            // Tuned

	// regulate
	EvBandOut      = "band.out"      // BandChange
	EvBandBreach   = "band.breach"   // BandChange
	EvBandIn       = "band.in"       // BandChange
	EvActed        = "acted"         // Acted
	EvOutcome      = "outcome"       // Outcome
	EvEscalated    = "escalated"     // Escalated
	EvSensorFailed = "sensor.failed" // Text (once per run of failures)
	EvSensorOK     = "sensor.ok"     // none (first success after failures)
	EvMetered      = "metered"       // Metered
)

// LevelOf is the level a type belongs to; "" for an unknown type.
func LevelOf(typ string) Level {
	switch typ {
	case EvLoopSet, EvLoopShadow, EvLoopPaused, EvLoopRetired,
		EvValueStated, EvValueWithdrawn, EvDecided, EvActOnce, EvAgentOnce:
		return Purpose
	case EvProposed, EvProposalExpired, EvTuned:
		return Adapt
	case EvBandOut, EvBandBreach, EvBandIn, EvActed, EvOutcome,
		EvEscalated, EvSensorFailed, EvSensorOK, EvMetered,
		EvAgentStarted, EvAgentOpened, EvAgentFailed:
		return Regulate
	}
	return ""
}

type (
	Flag struct {
		On bool `json:"on"`
	}
	Text struct {
		Text string `json:"text"`
	}
	Ref struct {
		Seq int64  `json:"seq,omitempty"`
		ID  string `json:"id,omitempty"`
	}
	// Decided is the owner's answer to a proposal. On "approve" the
	// store appends the proposal's Effect right after it, in the same
	// transaction, with the same human as actor.
	Decided struct {
		Proposal string `json:"proposal"`
		Choice   string `json:"choice"` // approve | reject | defer
		Note     string `json:"note,omitempty"`
	}
	// ActOnce authorises one act of grant Grant on the event's loop.
	ActOnce struct {
		Grant int `json:"grant"`
	}
	// Tuned records a closed-list parameter change the system made on
	// its own (invariant 3). Field is "drift.rate" or "grant.effect".
	Tuned struct {
		Field string  `json:"field"`
		Grant int     `json:"grant,omitempty"`
		From  float64 `json:"from"`
		To    float64 `json:"to"`
		Why   string  `json:"why"`
	}
	BandChange struct {
		X     float64 `json:"x"`
		Value float64 `json:"value"`
	}
	// Acted is one act, or one would-have-acted when Shadow is set. It
	// is appended BEFORE the effector is called, so its seq is the act's
	// identity (effector.Request.Act); what the effector did follows as
	// an Outcome naming that seq. Every acted counts toward
	// Runtime.Acts — shadow and failed ones too (invariant 10) — except
	// an Inform: the tell after an act-inform act, which is attention
	// spent but not a second act.
	Acted struct {
		Grant    int     `json:"grant"`
		Effector string  `json:"effector"`
		Tier     Tier    `json:"tier"`
		Shadow   bool    `json:"shadow,omitempty"`
		Inform   bool    `json:"inform,omitempty"`
		X        float64 `json:"x"`
		Urgency  float64 `json:"urgency"`
		Text     string  `json:"text,omitempty"`
	}
	// Outcome is what became of an act: first what the effector did
	// (delivered | failed, by the engine), then, maybe, what the human
	// said (done | snoozed | ignored, through Store.Witness).
	Outcome struct {
		Act    int64  `json:"act"` // seq of the acted event
		Result string `json:"result"`
		// Ref is what the effector made: a URL, a task id, a session.
		Ref    string `json:"ref,omitempty"`
		Detail string `json:"detail,omitempty"`
	}
	// Escalated: a loop stopped acting (invariant 10).
	Escalated struct {
		Acts   int    `json:"acts"`
		Reason string `json:"reason"`
	}
	// Metered is one model call's cost (invariant 8).
	Metered struct {
		Model  string  `json:"model"`
		Role   string  `json:"role"` // simple | complex
		In     int     `json:"in"`
		Out    int     `json:"out"`
		USD    float64 `json:"usd"`
		Reason string  `json:"reason,omitempty"`
	}
)

// Outcome results. The first two are the engine's, right after the
// act; the last three are a human's.
const (
	Delivered = "delivered"
	Failed    = "failed"
	Done      = "done"
	Snoozed   = "snoozed"
	Ignored   = "ignored"
)

// Proposal is a question to the owner. Effect is exactly what
// approval appends: purpose-level events, unchanged.
type Proposal struct {
	ID string `json:"id"`
	// Kind is a hint for rendering: loop-set, loop-retire, shadow-off,
	// grant-tier, act-once, spawn-agent, purchase, diagnose.
	Kind  string `json:"kind"`
	Title string `json:"title"` // the question, in plain words
	Why   string `json:"why"`   // the evidence, in plain words
	Loop  LoopID `json:"loop,omitempty"`
	// Evidence is label/value pairs to show under the question.
	Evidence []Fact  `json:"evidence,omitempty"`
	Effect   []Event `json:"effect,omitempty"`
	// Status is derived by the store: open | approved | rejected |
	// deferred | expired.
	Status string    `json:"status,omitempty"`
	Raised time.Time `json:"raised,omitempty"`
	By     Actor     `json:"by"`
}

type Fact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Value is a sentence the owner stated about what matters.
type Value struct {
	Seq  int64     `json:"seq"`
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Runtime is a loop's regulate-level state, reduced from the ledger.
type Runtime struct {
	State BandState `json:"state"`
	// Since is when State was entered.
	Since time.Time `json:"since"`
	// Acts counts acted events (shadow and failed included, Inform
	// not) since the loop last left its band, or since shadow last
	// turned off (invariant 10).
	Acts int `json:"acts"`
	// LastAct is the time of the last act (shadow included), by grant.
	LastAct map[int]time.Time `json:"last_act,omitempty"`
	// Escalated is set from escalated until the next band.in, or until
	// shadow turns off.
	Escalated bool `json:"escalated,omitempty"`
	// Proposed is set once an act-once proposal was raised this
	// excursion (whatever became of it), so that a propose-tier grant
	// asks once. Cleared by band.in and by shadow turning off.
	Proposed bool `json:"proposed,omitempty"`
	// Pending are approved act.once events not yet carried out. A
	// change of shadow, either way, clears them: a yes given for a
	// shadow loop or a live one is not carried into the other.
	Pending []int `json:"pending,omitempty"`
	// Stale are the act-once proposals still open or put off when
	// shadow last changed; the engine expires them at the next tick.
	Stale []string `json:"stale,omitempty"`
	// SensorFailing is set from sensor.failed until sensor.ok.
	SensorFailing bool `json:"sensor_failing,omitempty"`
}

// State is everything reduced from the ledger.
type State struct {
	Loops     map[LoopID]Loop     `json:"loops"`
	Runtime   map[LoopID]Runtime  `json:"runtime"`
	Proposals map[string]Proposal `json:"proposals"`
	Values    []Value             `json:"values"`
	// Agents are the approved agent sessions not yet opened or failed,
	// oldest first (agent.go).
	Agents []AgentRun `json:"agents,omitempty"`
	// Seq is the last event reduced.
	Seq int64 `json:"seq"`
}

// EventFilter selects ledger events; zero fields do not filter.
type EventFilter struct {
	Loop  LoopID
	Level Level
	Types []string
	// ActorKind keeps events by actor kind: human, system or model.
	ActorKind string
	// AfterSeq is exclusive: Seq > AfterSeq.
	AfterSeq int64
	// BeforeSeq, when positive, is exclusive: Seq < BeforeSeq. With Desc
	// and Limit it pages back through the ledger.
	BeforeSeq int64
	// Since is inclusive: At >= Since.
	Since time.Time
	// Limit caps the result; with Desc the newest come first.
	Limit int
	Desc  bool
}

// Store is the ledger and the observation series (invariant 1).
type Store interface {
	// Append records one adapt- or regulate-level event by the system
	// or a model. It refuses a purpose-level type, an unknown type, a
	// level that does not match the type, and an actor of kind "human":
	// only Decree and Witness attribute to a person.
	Append(ctx context.Context, e Event) (Event, error)
	// Witness records one outcome a verified person reported (a "done"
	// tap), attributed to who. It refuses an invalid Human and any
	// type but outcome. An outcome is regulate-level: this is the
	// person's word on an act, not purpose (stated limit: self-reports
	// are trusted).
	Witness(ctx context.Context, who authz.Human, e Event) (Event, error)
	// Decree records purpose-level events as one unit with who as the
	// actor (invariant 2). It refuses an invalid Human, a non-purpose
	// type, a loop.set that fails Loop.Validate, and a resulting set
	// that fails CheckContext. A new loop starts in shadow.
	Decree(ctx context.Context, who authz.Human, events ...Event) ([]Event, error)
	// Decide answers an open proposal: one decided event, followed on
	// approval by the proposal's Effect, all as one Decree.
	Decide(ctx context.Context, who authz.Human, proposal, choice, note string) ([]Event, error)

	Events(ctx context.Context, f EventFilter) ([]Event, error)

	// Observe stores one observation. Observations are not events.
	Observe(ctx context.Context, o Observation) error
	Last(ctx context.Context, loop LoopID) (Observation, bool, error)
	// Observations returns the newest limit observations of a loop at
	// or after since (all of them for limit <= 0), oldest first.
	Observations(ctx context.Context, loop LoopID, since time.Time, limit int) ([]Observation, error)

	// State is the current reduction. Callers must not mutate it.
	State(ctx context.Context) (State, error)
	// StateAt is the reduction as it stood after event seq.
	StateAt(ctx context.Context, seq int64) (State, error)
}

// Maintainer is what a store offers its operator beside the Store:
// retention of the observation series and a backup of the ledger.
type Maintainer interface {
	// Prune deletes observations older than before; never events.
	Prune(before time.Time) (int, error)
	// ExportJSONL writes every event, oldest first, one per line.
	ExportJSONL(w io.Writer) error
}

// NewID is a random 16-hex-digit id, for a proposal raised outside a
// tick (by a model or a page). A tick must not use it: see DerivedID.
func NewID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// DerivedID is a 16-hex-digit id derived from parts (sha256), for
// anything a tick raises: two runs over the same ledger and readings
// must write the same events (invariant 12).
func DerivedID(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:8])
}

// MustPayload marshals v for an event payload.
func MustPayload(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
