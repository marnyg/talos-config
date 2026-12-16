// The tools a chat model may call. Every one but propose only reads;
// propose appends one `proposed` event and nothing else (invariant 7).
// What they return is loop metadata, estimates, observation values and
// ledger events — never a sensor payload or a secret's content
// (invariant 6) — and list_capabilities is the whole footprint a draft
// may bind to (invariant 4).
package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/llm"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
)

// tool is one function the model may call. run returns the reply the
// model reads and the quiet line the owner sees in the transcript.
type tool struct {
	spec llm.ToolSpec
	run  func(t *turn, args json.RawMessage) (reply, line string)
}

const handToComplex = "hand_to_complex"

// toolsFor is the tool set of a role: the complex model gets no
// hand-off, so a turn hands off at most once; nor does anyone when both
// roles are one model, where a hand-off would restart the turn on the
// same model and pay for it twice.
func (c *Chat) toolsFor(role string) map[string]tool {
	ts := map[string]tool{
		"list_loops": {
			spec: llm.ToolSpec{Name: "list_loops", Description: "Every loop as the engine sees it now: id, title, domain, band state (in, out, breach), estimated value and unit, excursion x (0 at the comfort edge, 1 at the viability edge), confidence, whether it is in shadow, and what the system would do next or why it holds."},
			run:  (*turn).listLoops,
		},
		"get_loop": {
			spec: llm.ToolSpec{Name: "get_loop", Description: "One loop in full: its spec (sensor binding, drift, band, context rules, grants), its runtime (band state, acts this excursion, escalation, pending approvals), its estimate, its last observation values, and its recent acts, outcomes and band changes.",
				Parameters: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"the loop id"},"observations":{"type":"integer","description":"how many of the newest observation values (default 20, at most 100)"}},"required":["id"]}`)},
			run: (*turn).getLoop,
		},
		"list_proposals": {
			spec: llm.ToolSpec{Name: "list_proposals", Description: "Proposals with their question, evidence, effect and status (open, deferred, approved, rejected, expired), newest first.",
				Parameters: json.RawMessage(`{"type":"object","properties":{"status":{"type":"string","description":"open, deferred, approved, rejected, expired or all (default: open and deferred)"},"limit":{"type":"integer","description":"default 20, at most 50"}}}`)},
			run: (*turn).listProposals,
		},
		"read_ledger": {
			spec: llm.ToolSpec{Name: "read_ledger", Description: "Ledger events, newest first: who (human, system or model), what, when, with the event's payload. Filter to keep it short.",
				Parameters: json.RawMessage(`{"type":"object","properties":{"loop":{"type":"string"},"level":{"type":"string","enum":["purpose","adapt","regulate"]},"types":{"type":"array","items":{"type":"string"},"description":"event types, e.g. acted, outcome, band.out, decided, proposed, metered"},"within":{"type":"string","description":"only events this recent, e.g. \"24h\" or \"7d\""},"after_seq":{"type":"integer"},"limit":{"type":"integer","description":"default 30, at most 100"}}}`)},
			run: (*turn).readLedger,
		},
		"list_values": {
			spec: llm.ToolSpec{Name: "list_values", Description: "The sentences the owner stated about what matters, with their seq."},
			run:  (*turn).listValues,
		},
		"list_budgets": {
			spec: llm.ToolSpec{Name: "list_budgets", Description: "The budget loops (attention, tokens, money): estimate, band and state. An act that would push a budget past its viability edge is not taken; the token budget in breach stops model calls."},
			run:  (*turn).listBudgets,
		},
		"list_capabilities": {
			spec: llm.ToolSpec{Name: "list_capabilities", Description: "What a loop can bind to: the sensor kinds and effector kinds built into this deployment, with their params, and the NAMES of the mounted secrets a param may name; and the repositories an agent can be opened on (agent_repos), as the forge names them. Nothing else exists."},
			run:  (*turn).listCapabilities,
		},
		"propose": {
			spec: llm.ToolSpec{Name: "propose", Description: "Raise a proposal for the owner to approve or reject. The only way to change anything. It is dry-run first: if approving it would be refused, you get the error and nothing is raised. At most 5 open proposals from a model at a time.",
				Parameters: json.RawMessage(`{"type":"object","properties":{` +
					`"kind":{"type":"string","enum":["loop-set","loop-retire","shadow-off","grant-tier","act-once","purchase","diagnose","spawn-agent"]},` +
					`"title":{"type":"string","description":"the question to the owner, in plain words"},` +
					`"why":{"type":"string","description":"the evidence, in plain words"},` +
					`"loop":{"type":"string","description":"the loop it is about, if any"},` +
					`"evidence":{"type":"array","items":{"type":"object","properties":{"label":{"type":"string"},"value":{"type":"string"}},"required":["label","value"]}},` +
					`"effect":{"type":"array","description":"the purpose events approval appends, unchanged","items":{"type":"object","properties":{"type":{"type":"string","enum":["loop.set","loop.shadow","loop.paused","loop.retired","value.stated","value.withdrawn","act.once","agent.once"]},"loop":{"type":"string"},"payload":{"type":"object"}},"required":["type"]}}` +
					`},"required":["kind","title","why"]}`)},
			run: (*turn).propose,
		},
	}
	if role == llm.RoleSimple && !c.llm.OneModel() {
		ts[handToComplex] = tool{
			spec: llm.ToolSpec{Name: handToComplex, Description: "Hand this turn to the stronger model. Use it for drafting or changing a loop and for diagnosing; call it before any other tool.",
				Parameters: json.RawMessage(`{"type":"object","properties":{"reason":{"type":"string","description":"why, in a few words"}},"required":["reason"]}`)},
			run: (*turn).handOff,
		}
	}
	return ts
}

// specs is sorted by name so the request, and so the provider's prompt
// cache, does not change with map order.
func specs(ts map[string]tool) []llm.ToolSpec {
	out := make([]llm.ToolSpec, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.spec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ---- reply shapes ---------------------------------------------------

func round(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*1e4) / 1e4
}

func (t *turn) at(ts time.Time) string {
	if ts.IsZero() {
		return ""
	}
	return ts.In(t.c.loc).Format(time.RFC3339)
}

type loopRow struct {
	ID         model.LoopID    `json:"id"`
	Title      string          `json:"title"`
	Domain     model.Domain    `json:"domain"`
	State      model.BandState `json:"state,omitempty"`
	Value      *float64        `json:"value"` // null: never observed
	Unit       string          `json:"unit,omitempty"`
	X          *float64        `json:"x,omitempty"` // absent for a signal
	Confidence float64         `json:"confidence"`
	Shadow     bool            `json:"shadow,omitempty"`
	Paused     bool            `json:"paused,omitempty"`
	Next       string          `json:"next"`
}

func row(v engine.Vital) loopRow {
	r := loopRow{
		ID: v.Loop.ID, Title: v.Loop.Title, Domain: v.Loop.Domain, State: v.State,
		Unit: v.Loop.Unit, Confidence: round(v.Estimate.Confidence),
		Shadow: v.Loop.Shadow, Paused: v.Loop.Paused, Next: v.Next,
	}
	if v.Estimate.Known {
		x := round(v.Estimate.Value)
		r.Value = &x
	}
	if v.Band != nil && v.Estimate.Known {
		x := round(v.X)
		r.X = &x
	}
	return r
}

// obsRow is all an observation shows a model: a number and when and
// how it was read (invariant 6).
type obsRow struct {
	At     string  `json:"at"`
	Value  float64 `json:"value"`
	Source string  `json:"source"`
	Reset  bool    `json:"reset,omitempty"`
}

type eventRow struct {
	Seq     int64           `json:"seq"`
	At      string          `json:"at"`
	Type    string          `json:"type"`
	Loop    model.LoopID    `json:"loop,omitempty"`
	Actor   string          `json:"actor"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

func (t *turn) eventRows(evs []model.Event) []eventRow {
	out := make([]eventRow, 0, len(evs))
	for _, e := range evs {
		out = append(out, eventRow{
			Seq: e.Seq, At: t.at(e.At), Type: e.Type, Loop: e.Loop,
			Actor: e.Actor.Kind + ":" + e.Actor.Name, Payload: e.Payload,
		})
	}
	return out
}

func reply(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "error: " + err.Error()
	}
	return string(b)
}

func fail(err error) string { return "error: " + err.Error() }

// args decodes a tool's arguments strictly, so a misspelt field is the
// model's error to fix rather than a silent default.
func args(raw json.RawMessage, v any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("{}")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("arguments: %w", err)
	}
	return nil
}

func clamp(n, def, max int) int {
	if n <= 0 {
		return def
	}
	return min(n, max)
}

// ---- read tools -----------------------------------------------------

func (t *turn) vitals() ([]engine.Vital, error) {
	return t.c.engine.Vitals(t.ctx, t.now)
}

func (t *turn) listLoops(json.RawMessage) (string, string) {
	vs, err := t.vitals()
	if err != nil {
		return fail(err), "read the loops: failed"
	}
	rows := make([]loopRow, 0, len(vs))
	for _, v := range vs {
		rows = append(rows, row(v))
	}
	return reply(rows), "read the loops"
}

func (t *turn) getLoop(raw json.RawMessage) (string, string) {
	var a struct {
		ID           model.LoopID `json:"id"`
		Observations int          `json:"observations"`
	}
	if err := args(raw, &a); err != nil {
		return fail(err), "read a loop: bad arguments"
	}
	line := "read loop " + string(a.ID)
	st, err := t.c.store.State(t.ctx)
	if err != nil {
		return fail(err), line + ": failed"
	}
	l, ok := st.Loops[a.ID]
	if !ok || l.Retired {
		return fail(fmt.Errorf("no loop %q; list_loops shows which exist", a.ID)), line + ": no such loop"
	}
	out := struct {
		Spec         model.Loop    `json:"spec"`
		Runtime      model.Runtime `json:"runtime"`
		Estimate     *loopRow      `json:"estimate,omitempty"`
		Observations []obsRow      `json:"observations"`
		Recent       []eventRow    `json:"recent"`
	}{Spec: l, Runtime: st.Runtime[a.ID]}
	vs, err := t.vitals()
	if err != nil {
		return fail(err), line + ": failed"
	}
	for _, v := range vs {
		if v.Loop.ID == a.ID {
			r := row(v)
			out.Estimate = &r
		}
	}
	obs, err := t.c.store.Observations(t.ctx, a.ID, time.Time{}, clamp(a.Observations, 20, 100))
	if err != nil {
		return fail(err), line + ": failed"
	}
	out.Observations = make([]obsRow, 0, len(obs))
	for _, o := range obs {
		out.Observations = append(out.Observations, obsRow{At: t.at(o.At), Value: round(o.Value), Source: o.Source, Reset: o.Reset})
	}
	evs, err := t.c.store.Events(t.ctx, model.EventFilter{
		Loop: a.ID, Desc: true, Limit: 30,
		Types: []string{model.EvActed, model.EvOutcome, model.EvEscalated, model.EvBandOut,
			model.EvBandBreach, model.EvBandIn, model.EvSensorFailed, model.EvSensorOK},
	})
	if err != nil {
		return fail(err), line + ": failed"
	}
	out.Recent = t.eventRows(evs)
	return reply(out), line
}

type proposalRow struct {
	ID       string        `json:"id"`
	Kind     string        `json:"kind"`
	Title    string        `json:"title"`
	Why      string        `json:"why"`
	Loop     model.LoopID  `json:"loop,omitempty"`
	Status   string        `json:"status"`
	Raised   string        `json:"raised"`
	By       string        `json:"by"`
	Evidence []model.Fact  `json:"evidence,omitempty"`
	Effect   []model.Event `json:"effect,omitempty"`
}

func (t *turn) listProposals(raw json.RawMessage) (string, string) {
	var a struct {
		Status string `json:"status"`
		Limit  int    `json:"limit"`
	}
	if err := args(raw, &a); err != nil {
		return fail(err), "read the proposals: bad arguments"
	}
	st, err := t.c.store.State(t.ctx)
	if err != nil {
		return fail(err), "read the proposals: failed"
	}
	want := func(s string) bool {
		switch a.Status {
		case "":
			return s == "open" || s == "deferred"
		case "all":
			return true
		}
		return s == a.Status
	}
	var ps []model.Proposal
	for _, p := range st.Proposals {
		if want(p.Status) {
			ps = append(ps, p)
		}
	}
	sort.Slice(ps, func(i, j int) bool {
		if !ps[i].Raised.Equal(ps[j].Raised) {
			return ps[i].Raised.After(ps[j].Raised)
		}
		return ps[i].ID < ps[j].ID
	})
	ps = ps[:min(len(ps), clamp(a.Limit, 20, 50))]
	rows := make([]proposalRow, 0, len(ps))
	for _, p := range ps {
		rows = append(rows, proposalRow{
			ID: p.ID, Kind: p.Kind, Title: p.Title, Why: p.Why, Loop: p.Loop, Status: p.Status,
			Raised: t.at(p.Raised), By: p.By.Kind + ":" + p.By.Name, Evidence: p.Evidence, Effect: p.Effect,
		})
	}
	return reply(rows), "read the proposals"
}

func (t *turn) readLedger(raw json.RawMessage) (string, string) {
	var a struct {
		Loop     model.LoopID `json:"loop"`
		Level    model.Level  `json:"level"`
		Types    []string     `json:"types"`
		Within   string       `json:"within"`
		AfterSeq int64        `json:"after_seq"`
		Limit    int          `json:"limit"`
	}
	if err := args(raw, &a); err != nil {
		return fail(err), "read the ledger: bad arguments"
	}
	f := model.EventFilter{Loop: a.Loop, Level: a.Level, Types: a.Types, AfterSeq: a.AfterSeq,
		Limit: clamp(a.Limit, 30, 100), Desc: true}
	if a.Within != "" {
		d, err := model.ParseDuration(a.Within)
		if err != nil || d <= 0 {
			return fail(fmt.Errorf("within %q: want a duration like \"24h\" or \"7d\"", a.Within)), "read the ledger: bad arguments"
		}
		f.Since = t.now.Add(-d.D())
	}
	evs, err := t.c.store.Events(t.ctx, f)
	if err != nil {
		return fail(err), "read the ledger: failed"
	}
	line := "read the ledger"
	if a.Loop != "" {
		line += " for " + string(a.Loop)
	}
	return reply(t.eventRows(evs)), line
}

func (t *turn) listValues(json.RawMessage) (string, string) {
	st, err := t.c.store.State(t.ctx)
	if err != nil {
		return fail(err), "read the stated values: failed"
	}
	type valueRow struct {
		Seq  int64  `json:"seq"`
		At   string `json:"at"`
		Text string `json:"text"`
	}
	rows := make([]valueRow, 0, len(st.Values))
	for _, v := range st.Values {
		rows = append(rows, valueRow{v.Seq, t.at(v.At), v.Text})
	}
	return reply(rows), "read the stated values"
}

func (t *turn) listBudgets(json.RawMessage) (string, string) {
	vs, err := t.vitals()
	if err != nil {
		return fail(err), "read the budgets: failed"
	}
	type budgetRow struct {
		loopRow
		Comfort *float64 `json:"comfort,omitempty"`
		Viable  *float64 `json:"viable,omitempty"`
	}
	rows := []budgetRow{}
	for _, v := range vs {
		if !v.Loop.Budget {
			continue
		}
		r := budgetRow{loopRow: row(v)}
		if v.Band != nil {
			c, vi := round(v.Band.Comfort), round(v.Band.Viable)
			r.Comfort, r.Viable = &c, &vi
		}
		rows = append(rows, r)
	}
	return reply(rows), "read the budgets"
}

// selfReport is the sensor kind every deployment has: the owner
// reports, nothing is polled.
var selfReport = sensor.SelfReportDoc

func (c *Chat) sensorKinds() []Kind {
	ks := slices.Clone(c.kinds.Sensors)
	if !slices.ContainsFunc(ks, func(k Kind) bool { return k.Name == sensor.SelfReport }) {
		ks = append(ks, selfReport)
	}
	return ks
}

func (c *Chat) secretNames() []string {
	ns := slices.Clone(c.secrets.Names())
	sort.Strings(ns)
	return ns
}

func (t *turn) listCapabilities(json.RawMessage) (string, string) {
	return reply(struct {
		Sensors   []Kind   `json:"sensor_kinds"`
		Effectors []Kind   `json:"effector_kinds"`
		Secrets   []string `json:"secret_names"`
		Repos     []string `json:"agent_repos,omitempty"`
	}{t.c.sensorKinds(), t.c.kinds.Effectors, t.c.secretNames(), t.c.repos}), "read what loops can bind to"
}

func (t *turn) handOff(raw json.RawMessage) (string, string) {
	var a struct {
		Reason string `json:"reason"`
	}
	_ = args(raw, &a) // a hand-off without a reason is still a hand-off
	if a.Reason == "" {
		a.Reason = "asked for the stronger model"
	}
	t.handoff = a.Reason
	return "handing the turn over", ""
}

// ---- propose: the one write -----------------------------------------

type effectArg struct {
	Type    string          `json:"type"`
	Loop    model.LoopID    `json:"loop,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type proposeArgs struct {
	Kind     string       `json:"kind"`
	Title    string       `json:"title"`
	Why      string       `json:"why"`
	Loop     model.LoopID `json:"loop,omitempty"`
	Evidence []model.Fact `json:"evidence,omitempty"`
	Effect   []effectArg  `json:"effect,omitempty"`
}

var proposalKinds = []string{"loop-set", "loop-retire", "shadow-off", "grant-tier", "act-once", "purchase", "diagnose", model.SpawnAgent}

// errCap is the answer past the cap; the model is to relay it.
var errCap = fmt.Errorf("there are already %d open proposals from a model; ask the owner to decide some of them first", maxOpenByModel)

func (t *turn) propose(raw json.RawMessage) (string, string) {
	var a proposeArgs
	if err := args(raw, &a); err != nil {
		return fail(err), "propose refused: bad arguments"
	}
	p, err := t.c.draft(t.ctx, a, t.now, model.Model(t.model))
	if err != nil {
		return fail(err), "propose refused: " + firstLine(err.Error())
	}
	e, err := t.c.store.Append(t.ctx, model.Event{
		At: t.now, Level: model.Adapt, Type: model.EvProposed, Loop: p.Loop,
		Actor: model.Model(t.model), Payload: model.MustPayload(p),
	})
	if err != nil {
		return fail(err), "propose refused: " + firstLine(err.Error())
	}
	t.proposed(p.ID)
	return reply(map[string]any{
		"proposed": p.ID, "seq": e.Seq, "status": "open",
		"note": "the owner sees it as a card in this chat and decides; nothing has changed yet",
	}), "proposed: " + p.Title
}

// draft checks a model's proposal and returns it ready to append, or
// says why the owner could not approve it.
func (c *Chat) draft(ctx context.Context, a proposeArgs, now time.Time, by model.Actor) (model.Proposal, error) {
	a.Title, a.Why = strings.TrimSpace(a.Title), strings.TrimSpace(a.Why)
	switch {
	case !slices.Contains(proposalKinds, a.Kind):
		return model.Proposal{}, fmt.Errorf("kind %q: want one of %s", a.Kind, strings.Join(proposalKinds, ", "))
	case a.Title == "":
		return model.Proposal{}, errors.New("title: the question to the owner is empty")
	case a.Why == "":
		return model.Proposal{}, errors.New("why: the evidence is empty")
	case len(a.Effect) == 0 && a.Kind != "purchase" && a.Kind != "diagnose":
		return model.Proposal{}, fmt.Errorf("effect: a %s proposal needs the events approval appends", a.Kind)
	}
	if err := c.spawnable(a); err != nil {
		return model.Proposal{}, err
	}
	st, err := c.store.State(ctx)
	if err != nil {
		return model.Proposal{}, err
	}
	open := 0
	for _, p := range st.Proposals {
		if p.Status == "open" && p.By.Kind == "model" {
			open++
		}
	}
	if open >= maxOpenByModel {
		return model.Proposal{}, errCap
	}
	p := model.Proposal{
		ID: model.NewID(), Kind: a.Kind, Title: a.Title, Why: a.Why, Loop: a.Loop, Evidence: a.Evidence,
	}
	for i, ef := range a.Effect {
		e, err := c.effect(ef)
		if err != nil {
			return model.Proposal{}, fmt.Errorf("effect[%d]: %w", i, err)
		}
		if p.Loop == "" {
			p.Loop = e.Loop
		}
		p.Effect = append(p.Effect, e)
	}
	if err := dryRun(st, p, by, now); err != nil {
		return model.Proposal{}, fmt.Errorf("approving this would be refused: %w", err)
	}
	return p, nil
}

// effect turns one drafted event into the purpose event approval
// appends, checking what Apply cannot: that a loop binds only to kinds
// that are code and secrets that are mounted (invariant 4).
func (c *Chat) effect(ef effectArg) (model.Event, error) {
	if model.LevelOf(ef.Type) != model.Purpose {
		return model.Event{}, fmt.Errorf("type %q is not a purpose event", ef.Type)
	}
	if ef.Type == model.EvDecided {
		return model.Event{}, errors.New("a proposal cannot decide another proposal")
	}
	e := model.Event{Level: model.Purpose, Type: ef.Type, Loop: ef.Loop}
	if p := bytes.TrimSpace(ef.Payload); len(p) > 0 && !bytes.Equal(p, []byte("null")) {
		e.Payload = ef.Payload
	}
	if ef.Type == model.EvAgentOnce {
		return agentEffect(e)
	}
	if ef.Type != model.EvLoopSet {
		return e, nil
	}
	if e.Payload == nil {
		return model.Event{}, errors.New("loop.set: the payload is the whole loop")
	}
	var l model.Loop
	d := json.NewDecoder(bytes.NewReader(e.Payload))
	d.DisallowUnknownFields()
	if err := d.Decode(&l); err != nil {
		return model.Event{}, fmt.Errorf("loop.set: %w", err)
	}
	if e.Loop == "" {
		e.Loop = l.ID
	}
	if err := c.bindable(l); err != nil {
		return model.Event{}, fmt.Errorf("loop.set %s: %w", l.ID, err)
	}
	return e, nil
}

func (c *Chat) bindable(l model.Loop) error {
	mounted := c.secretNames()
	secret := func(where string, params map[string]string) error {
		if s, ok := params["secret"]; ok && !slices.Contains(mounted, s) {
			return fmt.Errorf("%s: secret %q is not mounted; list_capabilities shows the names that are", where, s)
		}
		return nil
	}
	if !slices.ContainsFunc(c.sensorKinds(), func(k Kind) bool { return k.Name == l.Sensor.Kind }) {
		return fmt.Errorf("sensor kind %q is not built in; list_capabilities shows the kinds that are", l.Sensor.Kind)
	}
	if err := secret("sensor", l.Sensor.Params); err != nil {
		return err
	}
	for i, g := range l.Grants {
		if !slices.ContainsFunc(c.kinds.Effectors, func(k Kind) bool { return k.Name == g.Effector }) {
			return fmt.Errorf("grants[%d]: effector kind %q is not built in; list_capabilities shows the kinds that are", i, g.Effector)
		}
		if err := secret(fmt.Sprintf("grants[%d]", i), g.Params); err != nil {
			return err
		}
	}
	return nil
}

// dryRun replays what the ledger would do on raising p and approving
// it — proposed, decided, the effect — with State.Apply on a clone, the
// only place an event's meaning lives. A card the owner sees can be
// approved as it stood.
func dryRun(st model.State, p model.Proposal, by model.Actor, now time.Time) error {
	next := st.Clone()
	seq := next.Seq
	apply := func(e model.Event) error {
		seq++
		e.Seq, e.At, e.Level = seq, now.UTC(), model.LevelOf(e.Type)
		return next.Apply(e)
	}
	if err := apply(model.Event{Type: model.EvProposed, Loop: p.Loop, Actor: by, Payload: model.MustPayload(p)}); err != nil {
		return err
	}
	if err := apply(model.Event{Type: model.EvDecided, Loop: p.Loop, Actor: model.Actor{Kind: "human", Name: "dry-run"},
		Payload: model.MustPayload(model.Decided{Proposal: p.ID, Choice: "approve"})}); err != nil {
		return err
	}
	for _, e := range p.Effect {
		e.Actor = model.Actor{Kind: "human", Name: "dry-run"}
		if err := apply(e); err != nil {
			return err
		}
	}
	return nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}
