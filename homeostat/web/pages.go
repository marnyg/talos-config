// The four pages (GET): Vitals, Decisions, a loop, Integrity — plus
// the card fragment chat embeds and the escape-hatch spec form. Each
// reads the store and the engine's Vitals and nothing else (invariant
// 1); none writes.
package web

import (
	"cmp"
	"encoding/json"
	"html/template"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/marnyg/talos-config/homeostat/engine"
	"github.com/marnyg/talos-config/homeostat/model"
)

// ---- Vitals ---------------------------------------------------------

// Flag is a visible mark on a loop: text always, a class for style.
type Flag struct {
	Text string
	Cls  string
}

// Row is one loop on Vitals (and the head of its own page).
type Row struct {
	ID         model.LoopID
	Title      string
	Domain     model.Domain
	Value      string
	Bar        template.HTML
	Band       string // thresholds in words; "" for a signal
	State      string // in words
	StateCls   string
	Flags      []Flag
	Classes    string
	Next       string
	Observed   string
	Confidence string // "" when the estimate is sure
	SelfReport bool
	// Shadow is "in shadow" where it means something: a loop with no
	// grant (a budget, a signal) acts on nothing either way, so it shows
	// no shadow badge and no shadow control (CanAct).
	Shadow bool
	// CanAct is true when the loop has a grant: something to act with.
	CanAct bool
	Paused bool
	Signal bool
	// Back is where a form in the row returns without app.js.
	Back string
}

func rowOf(v engine.Vital, now time.Time) Row {
	l := v.Loop
	r := Row{
		ID: l.ID, Title: l.Title, Domain: l.Domain, Next: v.Next,
		SelfReport: l.Sensor.Kind == "self-report",
		Shadow:     l.Shadow && len(l.Grants) > 0, CanAct: len(l.Grants) > 0,
		Paused: l.Paused, Signal: l.Band == nil,
		Back: "/loops/" + string(l.ID),
	}
	if v.Estimate.Known {
		r.Value = withUnit(v.Estimate.Value, l.Unit)
		r.Observed = ago(now, v.Estimate.Observed)
		if v.Estimate.Confidence < 0.995 {
			r.Confidence = strconv.Itoa(int(v.Estimate.Confidence*100+0.5)) + "%"
		}
	} else {
		r.Value = "—"
	}
	switch {
	case l.Band == nil:
		r.State, r.StateCls = "signal", "signal"
	case !v.Estimate.Known:
		r.State, r.StateCls = "never observed", "unknown"
	case v.State == model.Breach:
		r.State, r.StateCls = "breach", "breach"
	case v.State == model.Out:
		r.State, r.StateCls = "out", "out"
	default:
		r.State, r.StateCls = "in band", "in"
	}
	if v.Band != nil {
		r.Band = bandWords(*v.Band, l.Unit)
		if l.Band != nil && (v.Band.Comfort != l.Band.Comfort || v.Band.Viable != l.Band.Viable) {
			r.Band += " (scaled by context)"
		}
		r.Bar = bandBar(v.Band, v.Estimate.Known, v.X, v.Estimate.Confidence, r.State+", x "+num(v.X))
	}
	classes := []string{"loop", "st-" + r.StateCls}
	add := func(text, cls string) {
		r.Flags = append(r.Flags, Flag{text, cls})
		classes = append(classes, cls)
	}
	if r.Shadow {
		add("shadow", "shadow")
	}
	if l.Paused {
		add("paused", "paused")
	} else if v.Dormant {
		add("dormant: "+v.Why, "dormant")
	}
	if v.Runtime.SensorFailing {
		add("sensor failing", "failing")
	}
	if v.Runtime.Escalated {
		add("stopped acting: asked you", "escalated")
	}
	if r.Confidence != "" && v.Estimate.Confidence < 0.5 {
		add("unsure: confidence "+r.Confidence, "unsure")
	}
	r.Classes = joinSpace(classes)
	return r
}

func joinSpace(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out
}

// Group is the loops of one domain.
type Group struct {
	Name string
	Rows []Row
}

type vitalsPage struct {
	Chrome
	Budgets []Row
	Groups  []Group
	Later   int // put off; the open count is Chrome.Open
	Empty   bool
}

var domains = []model.Domain{model.Household, model.Cluster, model.Code, model.Self}

func (w *Web) vitals(rw http.ResponseWriter, r *http.Request) {
	ctx, now := r.Context(), w.now()
	vs, err := w.o.Engine.Vitals(ctx, now)
	if err != nil {
		w.broken(rw, r, err)
		return
	}
	st, err := w.o.Store.State(ctx)
	if err != nil {
		w.broken(rw, r, err)
		return
	}
	p := vitalsPage{Chrome: w.chrome(r, "Vitals"), Empty: len(vs) == 0}
	by := map[model.Domain][]Row{}
	for _, v := range vs {
		row := rowOf(v, now)
		row.Back = "/"
		if v.Loop.Budget {
			p.Budgets = append(p.Budgets, row)
			continue
		}
		by[v.Loop.Domain] = append(by[v.Loop.Domain], row)
	}
	for _, d := range domains {
		if len(by[d]) > 0 {
			p.Groups = append(p.Groups, Group{string(d), by[d]})
		}
	}
	_, p.Later = counts(st)
	w.page(rw, r, http.StatusOK, "vitals", p)
}

func counts(st model.State) (open, later int) {
	for _, p := range st.Proposals {
		switch p.Status {
		case "open":
			open++
		case "deferred":
			later++
		}
	}
	return
}

// vital is one live loop as Vitals sees it; ok false if retired or gone.
func (w *Web) vital(r *http.Request, id model.LoopID) (engine.Vital, bool) {
	vs, err := w.o.Engine.Vitals(r.Context(), w.now())
	if err != nil {
		return engine.Vital{}, false
	}
	for _, v := range vs {
		if v.Loop.ID == id {
			return v, true
		}
	}
	return engine.Vital{}, false
}

// ---- Decisions ------------------------------------------------------

// Answer is how a proposal was settled, from the ledger.
type Answer struct {
	Choice string // approved | rejected | put off | expired
	By     string
	At     time.Time
	Note   string
}

// Card is one proposal as the owner decides it.
type Card struct {
	ID        string
	Kind      string
	Title     string
	Why       string
	Loop      model.LoopID
	LoopTitle string
	Evidence  []model.Fact
	Effects   []Effect
	Status    string
	Raised    time.Time
	By        string
	Answer    *Answer
	Decidable bool
	NoEffect  bool
}

func cardOf(p model.Proposal, st model.State, answers map[string]Answer) Card {
	c := Card{
		ID: p.ID, Kind: p.Kind, Title: p.Title, Why: p.Why, Loop: p.Loop, Evidence: p.Evidence,
		Status: p.Status, Raised: p.Raised, By: actorWords(p.By),
		Decidable: p.Status == "open" || p.Status == "deferred",
		NoEffect:  len(p.Effect) == 0,
	}
	if p.Loop != "" {
		c.LoopTitle = loopTitle(st, p.Loop)
	}
	for _, ef := range p.Effect {
		if p.Status != "approved" {
			c.Effects = append(c.Effects, effectOf(ef, st))
			continue
		}
		// Approved: a diff against the state now would be against the
		// state the decision itself made. Say what the event did.
		e := effectOf(ef, st)
		e.Words, e.Lines = describe(ef, st), nil
		c.Effects = append(c.Effects, e)
	}
	if a, ok := answers[p.ID]; ok && !c.Decidable {
		c.Answer = &a
	}
	return c
}

// answers reads who settled each proposal, and when. A deferred
// proposal's last answer is "put off"; it stays decidable.
func (w *Web) answers(r *http.Request, st model.State) (map[string]Answer, error) {
	evs, err := w.o.Store.Events(r.Context(), model.EventFilter{Types: []string{model.EvDecided, model.EvProposalExpired}})
	if err != nil {
		return nil, err
	}
	out := map[string]Answer{}
	for _, ev := range evs {
		at := ev.At.In(w.o.Location)
		switch ev.Type {
		case model.EvDecided:
			var d model.Decided
			if json.Unmarshal(ev.Payload, &d) == nil {
				ch := map[string]string{"approve": "approved", "reject": "rejected", "defer": "put off"}[d.Choice]
				out[d.Proposal] = Answer{Choice: ch, By: actorWords(ev.Actor), At: at, Note: d.Note}
			}
		case model.EvProposalExpired:
			var ref model.Ref
			if json.Unmarshal(ev.Payload, &ref) == nil {
				out[ref.ID] = Answer{Choice: "expired", By: actorWords(ev.Actor), At: at}
			}
		}
	}
	return out, nil
}

type decisionsPage struct {
	Chrome
	// Waiting, not Open: Chrome.Open is the nav's count.
	Waiting []Card
	Later   []Card
	Decided []Card
}

func (w *Web) decisions(rw http.ResponseWriter, r *http.Request) {
	st, err := w.o.Store.State(r.Context())
	if err != nil {
		w.broken(rw, r, err)
		return
	}
	ans, err := w.answers(r, st)
	if err != nil {
		w.broken(rw, r, err)
		return
	}
	p := decisionsPage{Chrome: w.chrome(r, "Decisions")}
	for _, pr := range st.Proposals {
		c := cardOf(pr, st, ans)
		switch pr.Status {
		case "open":
			p.Waiting = append(p.Waiting, c)
		case "deferred":
			p.Later = append(p.Later, c)
		default:
			p.Decided = append(p.Decided, c)
		}
	}
	// The question waiting longest first; the latest answer first.
	byRaised := func(a, b Card) int { return cmp.Or(a.Raised.Compare(b.Raised), cmp.Compare(a.ID, b.ID)) }
	slices.SortFunc(p.Waiting, byRaised)
	slices.SortFunc(p.Later, byRaised)
	slices.SortFunc(p.Decided, func(a, b Card) int {
		var ta, tb time.Time
		if a.Answer != nil {
			ta = a.Answer.At
		}
		if b.Answer != nil {
			tb = b.Answer.At
		}
		return cmp.Or(tb.Compare(ta), cmp.Compare(a.ID, b.ID))
	})
	if len(p.Decided) > 50 {
		p.Decided = p.Decided[:50]
	}
	w.page(rw, r, http.StatusOK, "decisions", p)
}

// cardData is one card, decidable or settled; ok false if unknown.
func (w *Web) cardData(r *http.Request, id string) (Card, bool, error) {
	st, err := w.o.Store.State(r.Context())
	if err != nil {
		return Card{}, false, err
	}
	pr, ok := st.Proposals[id]
	if !ok {
		return Card{}, false, nil
	}
	ans, err := w.answers(r, st)
	if err != nil {
		return Card{}, false, err
	}
	return cardOf(pr, st, ans), true, nil
}

func (w *Web) card(rw http.ResponseWriter, r *http.Request) {
	c, ok, err := w.cardData(r, r.PathValue("id"))
	switch {
	case err != nil:
		http.Error(rw, "The ledger could not be read.", http.StatusInternalServerError)
	case !ok:
		http.Error(rw, "There is no such question.", http.StatusNotFound)
	default:
		w.render(rw, r, http.StatusOK, w.frag, "card", c)
	}
}

// ---- a loop ---------------------------------------------------------

// SensorView is a loop's sensor: kind, binding, health.
type SensorView struct {
	Kind      string
	BuiltIn   bool
	Every     string
	Params    []model.Fact
	Secret    string
	Mounted   string // "mounted", "NOT mounted", or "" when unknown
	Last      string
	LastAt    time.Time
	LastAge   string
	LastBy    string
	Failing   bool
	FailText  string
	Confident string
}

// GrantView is one grant and its record.
type GrantView struct {
	N        int
	Effector string
	Tier     string
	Effect   string
	Cost     string
	Cooldown string
	LastAct  string
	Cooling  string
	Params   []model.Fact
}

// ActView is one acted event with its outcomes.
type ActView struct {
	Seq      int64
	At       time.Time
	Words    string
	Text     string
	Shadow   bool
	Outcomes []OutcomeView
}

type OutcomeView struct {
	Result string
	Ref    string
	Detail string
	By     string
	At     time.Time
}

// EventView is one ledger line.
type EventView struct {
	Seq   int64
	At    time.Time
	Level model.Level
	Actor string
	Kind  string
	Loop  model.LoopID
	Words template.HTML
	Raw   string
}

type loopPage struct {
	Chrome
	Row
	// Title resolves the clash of Chrome's and Row's: both are the loop's.
	Title     string
	Loop      model.Loop
	Retired   bool
	Sensor    SensorView
	Chart     template.HTML
	Grants    []GrantView
	Rules     []template.HTML
	Acts      []ActView
	Shadowed  int // would-have-acted events shown
	History   []EventView
	Proposals []Card
	DoneValue string
}

func (w *Web) loop(rw http.ResponseWriter, r *http.Request) {
	ctx, now := r.Context(), w.now()
	id := model.LoopID(r.PathValue("id"))
	st, err := w.o.Store.State(ctx)
	if err != nil {
		w.broken(rw, r, err)
		return
	}
	l, ok := st.Loops[id]
	if !ok {
		w.page(rw, r, http.StatusNotFound, "error", errorPage{Chrome: w.chrome(r, "No such loop"), Message: "There is no loop " + string(id) + ".", Back: "/"})
		return
	}
	p := loopPage{Chrome: w.chrome(r, l.Title), Title: l.Title, Loop: l, Retired: l.Retired}
	band := l.Band
	if !l.Retired {
		v, ok := w.vital(r, id)
		if !ok {
			w.broken(rw, r, errString("the engine could not estimate "+string(id)))
			return
		}
		p.Row, band = rowOf(v, now), v.Band
	} else {
		p.Row = Row{ID: id, Title: l.Title, Domain: l.Domain, State: "retired", StateCls: "retired", Classes: "loop retired"}
	}
	p.DoneValue = l.Sensor.Params["done_value"]
	if p.DoneValue == "" {
		p.DoneValue = "0"
	}
	for _, c := range l.Context {
		p.Rules = append(p.Rules, ruleWords(c))
	}

	// Sensor.
	rt := st.Runtime[id]
	sv := SensorView{Kind: l.Sensor.Kind, Secret: l.Sensor.Params["secret"], Failing: rt.SensorFailing,
		BuiltIn: len(w.o.Kinds.Sensors) == 0 || slices.Contains(names(w.o.Kinds.Sensors), l.Sensor.Kind)}
	if l.Sensor.Every > 0 {
		sv.Every = dur(l.Sensor.Every.D())
	}
	for _, k := range slices.Sorted(maps.Keys(l.Sensor.Params)) {
		if k != "secret" {
			sv.Params = append(sv.Params, model.Fact{Label: k, Value: l.Sensor.Params[k]})
		}
	}
	sv.Mounted = w.mounted(sv.Secret)
	if o, ok, err := w.o.Store.Last(ctx, id); err == nil && ok {
		sv.Last, sv.LastAt, sv.LastAge, sv.LastBy = withUnit(o.Value, l.Unit), o.At.In(w.o.Location), ago(now, o.At), o.By
		sv.Confident = p.Row.Confidence
		if sv.Confident == "" {
			sv.Confident = "100%"
		}
	}
	if rt.SensorFailing {
		if evs, err := w.o.Store.Events(ctx, model.EventFilter{Loop: id, Types: []string{model.EvSensorFailed}, Desc: true, Limit: 1}); err == nil && len(evs) == 1 {
			var t model.Text
			_ = json.Unmarshal(evs[0].Payload, &t)
			sv.FailText = t.Text + " (since " + ago(now, evs[0].At) + ")"
		}
	}
	p.Sensor = sv

	// Chart: the last 30 days (at most 500 readings); a loop read
	// less often than that shows its newest 20, however old.
	obs, err := w.o.Store.Observations(ctx, id, now.AddDate(0, 0, -30), 500)
	if err == nil && len(obs) < 2 {
		obs, err = w.o.Store.Observations(ctx, id, time.Time{}, 20)
	}
	if err != nil {
		w.broken(rw, r, err)
		return
	}
	p.Chart = chart(obs, l.Drift, band, l.Unit, now)

	// Grants.
	for i, g := range l.Grants {
		gv := GrantView{N: i + 1, Effector: g.Effector, Tier: tierWords(g.Tier), Cooldown: dur(g.Cooldown.D())}
		eff := g.Effect
		if eff == 0 {
			eff = 1
		}
		gv.Effect = "−" + num(eff) + " x per act"
		for _, b := range slices.Sorted(maps.Keys(g.Cost)) {
			if gv.Cost != "" {
				gv.Cost += ", "
			}
			gv.Cost += string(b) + " " + num(g.Cost[b])
		}
		if gv.Cost == "" {
			gv.Cost = "nothing"
		}
		if t, ok := rt.LastAct[i]; ok {
			gv.LastAct = ago(now, t)
			if until := t.Add(g.Cooldown.D()); until.After(now) {
				gv.Cooling = "cooling down until " + until.In(w.o.Location).Format("Mon 15:04")
			}
		} else {
			gv.LastAct = "never"
		}
		for _, k := range slices.Sorted(maps.Keys(g.Params)) {
			gv.Params = append(gv.Params, model.Fact{Label: k, Value: g.Params[k]})
		}
		p.Grants = append(p.Grants, gv)
	}

	// Acts and outcomes, newest first.
	evs, err := w.o.Store.Events(ctx, model.EventFilter{Loop: id, Types: []string{model.EvActed, model.EvOutcome}, Desc: true, Limit: 200})
	if err != nil {
		w.broken(rw, r, err)
		return
	}
	outs := map[int64][]OutcomeView{}
	for _, ev := range evs {
		var o model.Outcome
		if ev.Type == model.EvOutcome && json.Unmarshal(ev.Payload, &o) == nil {
			outs[o.Act] = append([]OutcomeView{{Result: resultWords(o.Result), Ref: o.Ref, Detail: o.Detail, By: actorWords(ev.Actor), At: ev.At.In(w.o.Location)}}, outs[o.Act]...)
		}
	}
	for _, ev := range evs {
		var a model.Acted
		if ev.Type != model.EvActed || json.Unmarshal(ev.Payload, &a) != nil {
			continue
		}
		p.Acts = append(p.Acts, ActView{Seq: ev.Seq, At: ev.At.In(w.o.Location), Words: actWords(a), Text: a.Text, Shadow: a.Shadow, Outcomes: outs[ev.Seq]})
		if a.Shadow {
			p.Shadowed++
		}
		if len(p.Acts) == 50 {
			break
		}
	}

	// Everything else that happened to it.
	hist, err := w.o.Store.Events(ctx, model.EventFilter{Loop: id, Desc: true, Limit: 120})
	if err != nil {
		w.broken(rw, r, err)
		return
	}
	for _, ev := range hist {
		if ev.Type == model.EvActed || ev.Type == model.EvOutcome {
			continue
		}
		p.History = append(p.History, w.eventView(ev, st))
		if len(p.History) == 40 {
			break
		}
	}
	for _, pr := range st.Proposals {
		if pr.Loop == id && (pr.Status == "open" || pr.Status == "deferred") {
			p.Proposals = append(p.Proposals, cardOf(pr, st, nil))
		}
	}
	slices.SortFunc(p.Proposals, func(a, b Card) int { return a.Raised.Compare(b.Raised) })
	w.page(rw, r, http.StatusOK, "loop", p)
}

type errString string

func (e errString) Error() string { return string(e) }

// mounted says whether a secret name is in the mounted set.
func (w *Web) mounted(name string) string {
	if name == "" || w.o.Secrets == nil {
		return ""
	}
	if slices.Contains(w.o.Secrets.Names(), name) {
		return "mounted"
	}
	return "NOT mounted"
}

func (w *Web) eventView(ev model.Event, st model.State) EventView {
	return EventView{
		Seq: ev.Seq, At: ev.At.In(w.o.Location), Level: ev.Level, Actor: actorWords(ev.Actor), Kind: ev.Actor.Kind,
		Loop: ev.Loop, Words: describe(ev, st), Raw: rawJSON(ev),
	}
}

// ---- the spec form (escape hatch) ------------------------------------

type specPage struct {
	Chrome
	Spec   string
	From   model.LoopID
	Errors []string
}

// specSkeleton is what an empty form starts from: every field a person
// usually needs, with a self-report sensor so it validates as is.
const specSkeleton = `{
  "id": "laundry",
  "domain": "household",
  "title": "Laundry",
  "why": "Clean clothes without a weekend lost to it.",
  "unit": "days",
  "sensor": {"kind": "self-report"},
  "drift": {"kind": "linear", "rate": 1, "stale_after": "14d"},
  "band": {"comfort": 7, "viable": 14, "hysteresis": 0.2},
  "grants": [{"effector": "notify", "tier": "remind", "cooldown": "24h"}]
}`

func (w *Web) specForm(rw http.ResponseWriter, r *http.Request) {
	p := specPage{Chrome: w.chrome(r, "Write a loop"), Spec: specSkeleton}
	if from := model.LoopID(r.URL.Query().Get("from")); from != "" {
		st, err := w.o.Store.State(r.Context())
		if err != nil {
			w.broken(rw, r, err)
			return
		}
		if l, ok := st.Loops[from]; ok {
			p.Spec, p.From = specJSON(l), from
		}
	}
	w.page(rw, r, http.StatusOK, "spec", p)
}

// specJSON is a loop as a loop.set payload means it: without the flags
// a store keeps from their own events.
func specJSON(l model.Loop) string {
	l.Shadow, l.Paused, l.Retired = false, false, false
	b, _ := json.MarshalIndent(l, "", "  ")
	return string(b)
}
