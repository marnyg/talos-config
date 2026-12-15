// A thin in-memory model.Store for the engine's tests, built on
// model.State.Apply like the real one (invariant 1: the meaning of an
// event lives only in Apply).
package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/model"
)

type memStore struct {
	mu    sync.Mutex
	st    model.State
	evs   []model.Event
	obs   map[model.LoopID][]model.Observation
	clock func() time.Time
	// after, if set, sees every appended event, outside the lock: a
	// test's way to act "from another request" at a chosen moment.
	after func(model.Event)
}

var _ model.Store = (*memStore)(nil)

func newMemStore(clock func() time.Time) *memStore {
	return &memStore{st: model.NewState(), obs: map[model.LoopID][]model.Observation{}, clock: clock}
}

// commit applies events to a clone and swaps it in: all or nothing.
func (m *memStore) commit(evs []model.Event) ([]model.Event, error) {
	next := m.st.Clone()
	out := make([]model.Event, 0, len(evs))
	for i, e := range evs {
		e.Seq = int64(len(m.evs) + i + 1)
		if e.At.IsZero() {
			e.At = m.clock()
		}
		e.Level = model.LevelOf(e.Type)
		if err := next.Apply(e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	m.st = next
	m.evs = append(m.evs, out...)
	return out, nil
}

func (m *memStore) Append(_ context.Context, e model.Event) (model.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lvl := model.LevelOf(e.Type)
	switch {
	case lvl == "":
		return e, fmt.Errorf("append %q: unknown type", e.Type)
	case lvl == model.Purpose:
		return e, fmt.Errorf("append %q: purpose needs a human", e.Type)
	case e.Level != "" && e.Level != lvl:
		return e, fmt.Errorf("append %q: level %q", e.Type, e.Level)
	case e.Actor.Kind == "human":
		return e, fmt.Errorf("append %q: a human actor needs Witness", e.Type)
	}
	return m.one(e)
}

func (m *memStore) Witness(_ context.Context, who authz.Human, e model.Event) (model.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !who.Valid() {
		return e, authz.ErrNotHuman
	}
	if e.Type != model.EvOutcome {
		return e, fmt.Errorf("witness %q: only an outcome", e.Type)
	}
	e.Actor = model.Actor{Kind: "human", Name: who.Name()}
	return m.one(e)
}

// one commits e; the caller holds mu, which is released before after.
func (m *memStore) one(e model.Event) (model.Event, error) {
	out, err := m.commit([]model.Event{e})
	if err != nil {
		return e, err
	}
	if m.after != nil {
		m.mu.Unlock()
		m.after(out[0])
		m.mu.Lock()
	}
	return out[0], nil
}

func (m *memStore) Decree(_ context.Context, who authz.Human, evs ...model.Event) ([]model.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.decree(who, evs)
}

func (m *memStore) decree(who authz.Human, evs []model.Event) ([]model.Event, error) {
	if !who.Valid() {
		return nil, authz.ErrNotHuman
	}
	in := slices.Clone(evs)
	for i := range in {
		if model.LevelOf(in[i].Type) != model.Purpose {
			return nil, fmt.Errorf("decree %q: not purpose", in[i].Type)
		}
		in[i].Actor = model.Actor{Kind: "human", Name: who.Name()}
	}
	return m.commit(in)
}

func (m *memStore) Decide(_ context.Context, who authz.Human, proposal, choice, note string) ([]model.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.st.Proposals[proposal]
	if !ok {
		return nil, errors.New("no proposal")
	}
	evs := []model.Event{{Type: model.EvDecided, Payload: model.MustPayload(model.Decided{Proposal: proposal, Choice: choice, Note: note})}}
	if choice == "approve" {
		evs = append(evs, p.Effect...)
	}
	return m.decree(who, evs)
}

func (m *memStore) Events(_ context.Context, f model.EventFilter) ([]model.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []model.Event
	for _, e := range m.evs {
		if (f.Loop != "" && e.Loop != f.Loop) || (f.Level != "" && e.Level != f.Level) ||
			(len(f.Types) > 0 && !slices.Contains(f.Types, e.Type)) || e.Seq <= f.AfterSeq ||
			(f.BeforeSeq > 0 && e.Seq >= f.BeforeSeq) || (f.ActorKind != "" && e.Actor.Kind != f.ActorKind) ||
			(!f.Since.IsZero() && e.At.Before(f.Since)) {
			continue
		}
		out = append(out, e)
	}
	if f.Desc {
		slices.Reverse(out)
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (m *memStore) Observe(_ context.Context, o model.Observation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.obs[o.Loop] = append(m.obs[o.Loop], o)
	return nil
}

func (m *memStore) Last(_ context.Context, loop model.LoopID) (model.Observation, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.obs[loop]
	if len(s) == 0 {
		return model.Observation{}, false, nil
	}
	return s[len(s)-1], true, nil
}

func (m *memStore) Observations(_ context.Context, loop model.LoopID, since time.Time, limit int) ([]model.Observation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []model.Observation
	for _, o := range m.obs[loop] {
		if !o.At.Before(since) {
			out = append(out, o)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:] // the newest, oldest first
	}
	return out, nil
}

func (m *memStore) State(context.Context) (model.State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st.Clone(), nil
}

func (m *memStore) StateAt(_ context.Context, seq int64) (model.State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := model.NewState()
	for _, e := range m.evs {
		if e.Seq > seq {
			break
		}
		if err := s.Apply(e); err != nil {
			return s, err
		}
	}
	return s, nil
}
