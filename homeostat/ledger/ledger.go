// Package ledger is the SQLite model.Store: an append-only event ledger
// that is the only truth (invariant 1), the prunable observation series
// beside it, and the current model.State, held in memory and derived by
// replaying the ledger through State.Apply. Purpose is written only via
// Decree, with an authz.Human (invariant 2).
package ledger

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/model"
)

var (
	_ model.Store      = (*Ledger)(nil)
	_ model.Maintainer = (*Ledger)(nil)
)

// timeFormat is fixed-width so that TEXT order is time order;
// RFC3339Nano drops trailing zeros and would sort "…:05Z" after
// "…:05.5Z". It still parses as RFC3339Nano.
const timeFormat = "2006-01-02T15:04:05.000000000Z07:00"

const schema = `
CREATE TABLE IF NOT EXISTS events (
	seq     INTEGER PRIMARY KEY,
	at      TEXT NOT NULL,
	level   TEXT NOT NULL,
	type    TEXT NOT NULL,
	loop    TEXT NOT NULL DEFAULT '',
	actor   TEXT NOT NULL,
	name    TEXT NOT NULL,
	payload BLOB
);
CREATE INDEX IF NOT EXISTS events_loop ON events (loop, seq);
CREATE TABLE IF NOT EXISTS observations (
	id     INTEGER PRIMARY KEY AUTOINCREMENT,
	loop   TEXT NOT NULL,
	at     TEXT NOT NULL,
	value  REAL NOT NULL,
	source TEXT NOT NULL,
	by     TEXT NOT NULL DEFAULT '',
	reset  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS observations_loop_at ON observations (loop, at);
`

// Ledger is a model.Store on one SQLite file.
type Ledger struct {
	db  *sql.DB
	now func() time.Time

	// mu serialises writers so that seq order is Apply order, and
	// guards state. state is replaced, never changed in place.
	mu    sync.Mutex
	state model.State
}

// Option configures a Ledger.
type Option func(*Ledger)

// WithNow injects the clock that stamps events and observations whose
// time is zero.
func WithNow(now func() time.Time) Option { return func(l *Ledger) { l.now = now } }

// Open opens (creating if needed) the ledger at path and replays it.
func Open(path string, opts ...Option) (*Ledger, error) {
	return open(path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)", opts)
}

// OpenMemory is an empty ledger that lives as long as it is open; for
// tests of packages that need a Store.
func OpenMemory(opts ...Option) (*Ledger, error) { return open(":memory:", opts) }

func open(dsn string, opts []Option) (*Ledger, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("ledger: open: %w", err)
	}
	// One connection: a single writer, and a :memory: database that
	// is not lost to a second connection.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("ledger: init schema: %w", err)
	}
	l := &Ledger{db: db, now: time.Now}
	for _, o := range opts {
		o(l)
	}
	st, err := l.replay(context.Background(), math.MaxInt64)
	if err != nil {
		db.Close()
		return nil, err
	}
	l.state = st
	return l, nil
}

func (l *Ledger) Close() error { return l.db.Close() }

// replay reduces the stored ledger up to and including seq.
func (l *Ledger) replay(ctx context.Context, upTo int64) (model.State, error) {
	st := model.NewState()
	var want int64 = 1
	err := l.scan(ctx, "WHERE seq <= ? ORDER BY seq", []any{upTo}, func(e model.Event) error {
		if e.Seq != want {
			return fmt.Errorf("ledger: replay: seq %d, want %d", e.Seq, want)
		}
		want++
		if err := st.Apply(e); err != nil {
			return fmt.Errorf("ledger: replay seq %d: %w", e.Seq, err)
		}
		return nil
	})
	return st, err
}

// human is the actor kind only Decree and Witness may write: whoever
// can call Append has no proof of a person behind it (invariant 2).
const human = "human"

// Append records one adapt- or regulate-level event by the system or a
// model.
func (l *Ledger) Append(ctx context.Context, e model.Event) (model.Event, error) {
	lvl := model.LevelOf(e.Type)
	switch {
	case lvl == "":
		return model.Event{}, fmt.Errorf("ledger: append %q: unknown type", e.Type)
	case lvl == model.Purpose:
		return model.Event{}, fmt.Errorf("ledger: append %q: a purpose event needs a decree", e.Type)
	case e.Level != "" && e.Level != lvl:
		return model.Event{}, fmt.Errorf("ledger: append %q: level %q, want %q", e.Type, e.Level, lvl)
	case e.Actor.Kind == human:
		return model.Event{}, fmt.Errorf("ledger: append %q: a human actor needs Witness or Decree", e.Type)
	}
	return l.one(ctx, e)
}

// Witness records one outcome a verified person reported, attributed
// to who.
func (l *Ledger) Witness(ctx context.Context, who authz.Human, e model.Event) (model.Event, error) {
	if !who.Valid() {
		return model.Event{}, fmt.Errorf("ledger: witness: %w", authz.ErrNotHuman)
	}
	if e.Type != model.EvOutcome {
		return model.Event{}, fmt.Errorf("ledger: witness %q: only an outcome is witnessed", e.Type)
	}
	if e.Level != "" && e.Level != model.Regulate {
		return model.Event{}, fmt.Errorf("ledger: witness %q: level %q, want regulate", e.Type, e.Level)
	}
	e.Actor = model.Actor{Kind: human, Name: who.Name()}
	return l.one(ctx, e)
}

func (l *Ledger) one(ctx context.Context, e model.Event) (model.Event, error) {
	out, err := l.commit(ctx, []model.Event{e})
	if err != nil {
		return model.Event{}, err
	}
	return out[0], nil
}

// Decree records purpose-level events as one unit, attributed to who
// (invariant 2).
func (l *Ledger) Decree(ctx context.Context, who authz.Human, events ...model.Event) ([]model.Event, error) {
	if !who.Valid() {
		return nil, fmt.Errorf("ledger: decree: %w", authz.ErrNotHuman)
	}
	if len(events) == 0 {
		return nil, errors.New("ledger: decree: no events")
	}
	evs := make([]model.Event, len(events))
	for i, e := range events {
		if lvl := model.LevelOf(e.Type); lvl != model.Purpose {
			return nil, fmt.Errorf("ledger: decree: event[%d] %q is not a purpose event", i, e.Type)
		}
		if e.Level != "" && e.Level != model.Purpose {
			return nil, fmt.Errorf("ledger: decree: event[%d] %q: level %q, want purpose", i, e.Type, e.Level)
		}
		e.Actor = model.Actor{Kind: human, Name: who.Name()}
		evs[i] = e
	}
	return l.commit(ctx, evs)
}

// Decide answers an open or deferred proposal: one decided event and,
// on approval, the proposal's Effect unchanged, as one Decree.
func (l *Ledger) Decide(ctx context.Context, who authz.Human, proposal, choice, note string) ([]model.Event, error) {
	l.mu.Lock()
	p, ok := l.state.Proposals[proposal]
	l.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("ledger: decide: no proposal %q", proposal)
	}
	if p.Status != "open" && p.Status != "deferred" {
		return nil, fmt.Errorf("ledger: decide: proposal %q is %s: %w", proposal, p.Status, model.ErrNotDecidable)
	}
	evs := []model.Event{{
		Type:    model.EvDecided,
		Loop:    p.Loop,
		Payload: model.MustPayload(model.Decided{Proposal: proposal, Choice: choice, Note: note}),
	}}
	if choice == "approve" {
		for _, ef := range p.Effect {
			// The store numbers and stamps; what the event says is
			// exactly what the owner was shown.
			ef.Seq, ef.At = 0, time.Time{}
			evs = append(evs, ef)
		}
	}
	// Decree re-checks the status under the lock (Apply on decided), so
	// a race with another decision is refused, not doubled.
	return l.Decree(ctx, who, evs...)
}

// commit numbers, stamps and validates evs against the current state,
// writes them in one transaction, and only then publishes the state.
func (l *Ledger) commit(ctx context.Context, evs []model.Event) ([]model.Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	next := l.state.Clone()
	out := make([]model.Event, len(evs))
	for i, e := range evs {
		e.Level = model.LevelOf(e.Type)
		e.Seq = next.Seq + 1
		if e.At.IsZero() {
			e.At = l.now()
		}
		// UTC also drops the monotonic reading, so the live state is
		// the one a replay after reopen produces.
		e.At = e.At.UTC()
		if len(e.Payload) > 0 {
			var buf bytes.Buffer
			if err := json.Compact(&buf, e.Payload); err != nil {
				return nil, fmt.Errorf("ledger: event %q: payload: %w", e.Type, err)
			}
			e.Payload = buf.Bytes()
		}
		if err := next.Apply(e); err != nil {
			return nil, fmt.Errorf("ledger: %w", err)
		}
		// Apply moves Seq only forward from e.Seq; keep it dense even
		// if it ever stops doing so.
		next.Seq = e.Seq
		out[i] = e
	}

	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("ledger: begin: %w", err)
	}
	defer tx.Rollback()
	for _, e := range out {
		var payload any
		if len(e.Payload) > 0 {
			payload = []byte(e.Payload)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO events (seq, at, level, type, loop, actor, name, payload) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			e.Seq, e.At.Format(timeFormat), string(e.Level), e.Type, string(e.Loop), e.Actor.Kind, e.Actor.Name, payload,
		); err != nil {
			return nil, fmt.Errorf("ledger: insert seq %d: %w", e.Seq, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ledger: commit: %w", err)
	}
	l.state = next
	return out, nil
}

// Events returns ledger events matching f, oldest first unless f.Desc.
func (l *Ledger) Events(ctx context.Context, f model.EventFilter) ([]model.Event, error) {
	var (
		where []string
		args  []any
	)
	if f.Loop != "" {
		where, args = append(where, "loop = ?"), append(args, string(f.Loop))
	}
	if f.Level != "" {
		where, args = append(where, "level = ?"), append(args, string(f.Level))
	}
	if len(f.Types) > 0 {
		where = append(where, "type IN (?"+strings.Repeat(", ?", len(f.Types)-1)+")")
		for _, t := range f.Types {
			args = append(args, t)
		}
	}
	if f.ActorKind != "" {
		where, args = append(where, "actor = ?"), append(args, f.ActorKind)
	}
	if f.AfterSeq > 0 {
		where, args = append(where, "seq > ?"), append(args, f.AfterSeq)
	}
	if f.BeforeSeq > 0 {
		where, args = append(where, "seq < ?"), append(args, f.BeforeSeq)
	}
	if !f.Since.IsZero() {
		where, args = append(where, "at >= ?"), append(args, f.Since.UTC().Format(timeFormat))
	}
	q := ""
	if len(where) > 0 {
		q = "WHERE " + strings.Join(where, " AND ")
	}
	if f.Desc {
		q += " ORDER BY seq DESC"
	} else {
		q += " ORDER BY seq"
	}
	if f.Limit > 0 {
		q, args = q+" LIMIT ?", append(args, f.Limit)
	}
	var out []model.Event
	err := l.scan(ctx, q, args, func(e model.Event) error { out = append(out, e); return nil })
	return out, err
}

func (l *Ledger) scan(ctx context.Context, tail string, args []any, fn func(model.Event) error) error {
	rows, err := l.db.QueryContext(ctx, `SELECT seq, at, level, type, loop, actor, name, payload FROM events `+tail, args...)
	if err != nil {
		return fmt.Errorf("ledger: query events: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			e            model.Event
			at, lvl, loc string
			payload      []byte
		)
		if err := rows.Scan(&e.Seq, &at, &lvl, &e.Type, &loc, &e.Actor.Kind, &e.Actor.Name, &payload); err != nil {
			return fmt.Errorf("ledger: scan event: %w", err)
		}
		if e.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return fmt.Errorf("ledger: seq %d: bad time %q", e.Seq, at)
		}
		e.Level, e.Loop = model.Level(lvl), model.LoopID(loc)
		if len(payload) > 0 {
			e.Payload = payload
		}
		if err := fn(e); err != nil {
			return err
		}
	}
	return rows.Err()
}

// State is the current reduction, as a copy: the in-memory state is
// derived truth, and a caller's stray write must not change it.
func (l *Ledger) State(ctx context.Context) (model.State, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state.Clone(), nil
}

// StateAt replays the ledger afresh up to and including seq.
func (l *Ledger) StateAt(ctx context.Context, seq int64) (model.State, error) {
	if seq < 0 {
		return model.State{}, fmt.Errorf("ledger: state at %d: negative seq", seq)
	}
	return l.replay(ctx, seq)
}

// Observe stores one observation. Observations are not events.
func (l *Ledger) Observe(ctx context.Context, o model.Observation) error {
	if o.Loop == "" {
		return errors.New("ledger: observe: no loop")
	}
	if math.IsNaN(o.Value) || math.IsInf(o.Value, 0) {
		return fmt.Errorf("ledger: observe %s: value %g is not a number", o.Loop, o.Value)
	}
	if o.Source == "" {
		return fmt.Errorf("ledger: observe %s: no source", o.Loop)
	}
	if o.At.IsZero() {
		o.At = l.now()
	}
	_, err := l.db.ExecContext(ctx,
		`INSERT INTO observations (loop, at, value, source, by, reset) VALUES (?, ?, ?, ?, ?, ?)`,
		string(o.Loop), o.At.UTC().Format(timeFormat), o.Value, o.Source, o.By, o.Reset,
	)
	if err != nil {
		return fmt.Errorf("ledger: observe %s: %w", o.Loop, err)
	}
	return nil
}

// Last is a loop's latest observation by time (ties: latest stored).
func (l *Ledger) Last(ctx context.Context, loop model.LoopID) (model.Observation, bool, error) {
	obs, err := l.observations(ctx, `WHERE loop = ? ORDER BY at DESC, id DESC LIMIT 1`, string(loop))
	if err != nil || len(obs) == 0 {
		return model.Observation{}, false, err
	}
	return obs[0], true, nil
}

// Observations returns a loop's series at or after since, oldest
// first; limit > 0 keeps the newest limit of them (a chart of the
// latest N).
func (l *Ledger) Observations(ctx context.Context, loop model.LoopID, since time.Time, limit int) ([]model.Observation, error) {
	args := []any{string(loop), since.UTC().Format(timeFormat)}
	if limit <= 0 {
		return l.observations(ctx, `WHERE loop = ? AND at >= ? ORDER BY at, id`, args...)
	}
	out, err := l.observations(ctx, `WHERE loop = ? AND at >= ? ORDER BY at DESC, id DESC LIMIT ?`, append(args, limit)...)
	slices.Reverse(out)
	return out, err
}

func (l *Ledger) observations(ctx context.Context, tail string, args ...any) ([]model.Observation, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT loop, at, value, source, by, reset FROM observations `+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("ledger: query observations: %w", err)
	}
	defer rows.Close()
	var out []model.Observation
	for rows.Next() {
		var (
			o        model.Observation
			loop, at string
		)
		if err := rows.Scan(&loop, &at, &o.Value, &o.Source, &o.By, &o.Reset); err != nil {
			return nil, fmt.Errorf("ledger: scan observation: %w", err)
		}
		if o.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("ledger: observation %s: bad time %q", loop, at)
		}
		o.Loop = model.LoopID(loop)
		out = append(out, o)
	}
	return out, rows.Err()
}

// Prune deletes observations older than before. The ledger itself is
// never pruned (invariant 1): only the series beside it is.
func (l *Ledger) Prune(before time.Time) (int, error) {
	res, err := l.db.Exec(`DELETE FROM observations WHERE at < ?`, before.UTC().Format(timeFormat))
	if err != nil {
		return 0, fmt.Errorf("ledger: prune: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ExportJSONL writes every event, oldest first, one JSON object a line:
// the backup is the ledger itself (ADR-0001).
func (l *Ledger) ExportJSONL(w io.Writer) error {
	enc := json.NewEncoder(w)
	return l.scan(context.Background(), "ORDER BY seq", nil, func(e model.Event) error {
		if err := enc.Encode(e); err != nil {
			return fmt.Errorf("ledger: export seq %d: %w", e.Seq, err)
		}
		return nil
	})
}
