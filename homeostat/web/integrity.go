// The Integrity page: the ledger itself, what the system can touch
// (invariant 4's footprint), what the owner said matters, the desired
// state as it stood at any event, and what models cost (invariant 8).
// It is how the owner checks the system against its own record.
package web

import (
	"cmp"
	"encoding/json"
	"html/template"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

const pageSize = 50

// SecretUse is one mounted (or merely named) credential and its users.
type SecretUse struct {
	Name    string
	Mounted bool
	Users   []string
}

// TierUse is every grant at one tier.
type TierUse struct {
	Tier   string
	Grants []string
}

// KindUse is a kind, what its package says it does, whether it is
// built into this binary, and how many loops or grants use it.
type KindUse struct {
	Name     string
	Doc      string
	Params   map[string]string
	Actuates bool
	BuiltIn  bool
	Used     int
}

// SpendRow is model spend by model and role.
type SpendRow struct {
	Model, Role string
	Calls       int
	In, Out     int
	USD         string
}

type integrityPage struct {
	Chrome
	// Ledger, filtered and paged.
	Events             []EventView
	Level, Actor, Loop string
	Before             int64
	Next               int64 // cursor for the older page; 0 when none
	LoopIDs            []model.LoopID
	// Footprint.
	Secrets        []SecretUse
	SecretsUnknown bool
	Tiers          []TierUse
	Sensors        []KindUse
	Effectors      []KindUse
	// Values.
	Values []ValueView
	// Desired state as of an event.
	At       string
	AtSeq    int64
	AtWhen   time.Time
	AtErr    string
	Changes  []template.HTML
	AsOf     bool
	Seq      int64
	SpendDay string
	Spend30  string
	SpendAll string
	Spend    []SpendRow
}

// ValueView is one stated value.
type ValueView struct {
	Seq  int64
	At   time.Time
	Text string
}

func (w *Web) integrity(rw http.ResponseWriter, r *http.Request) {
	ctx, now := r.Context(), w.now()
	q := r.URL.Query()
	st, err := w.o.Store.State(ctx)
	if err != nil {
		w.broken(rw, r, err)
		return
	}
	p := integrityPage{Chrome: w.chrome(r, "Integrity"), Level: q.Get("level"), Actor: q.Get("actor"), Loop: q.Get("loop"), Seq: st.Seq}
	p.Before, _ = strconv.ParseInt(q.Get("before"), 10, 64)
	p.LoopIDs = slices.Sorted(maps.Keys(st.Loops))

	// The ledger, newest first, one page (plus one to know if there is
	// an older page) filtered and bounded in the store.
	evs, err := w.o.Store.Events(ctx, model.EventFilter{
		Level: model.Level(p.Level), Loop: model.LoopID(p.Loop), ActorKind: p.Actor,
		BeforeSeq: p.Before, Desc: true, Limit: pageSize + 1,
	})
	if err != nil {
		w.broken(rw, r, err)
		return
	}
	for _, ev := range evs {
		if len(p.Events) == pageSize {
			p.Next = p.Events[len(p.Events)-1].Seq
			break
		}
		p.Events = append(p.Events, w.eventView(ev, st))
	}

	w.footprint(&p, st)

	for i := len(st.Values) - 1; i >= 0; i-- {
		v := st.Values[i]
		p.Values = append(p.Values, ValueView{Seq: v.Seq, At: v.At.In(w.o.Location), Text: v.Text})
	}

	if p.At = strings.TrimSpace(q.Get("at")); p.At != "" {
		w.asOf(r, &p, st)
	}

	if err := w.spend(r, &p, now); err != nil {
		w.broken(rw, r, err)
		return
	}
	w.page(rw, r, http.StatusOK, "integrity", p)
}

// footprint: every mounted secret and who uses it, every grant by
// tier, every kind built in — the system's reach (invariant 4).
func (w *Web) footprint(p *integrityPage, st model.State) {
	users := map[string][]string{}
	sensorUse, effUse := map[string]int{}, map[string]int{}
	tiers := map[model.Tier][]string{}
	for _, id := range slices.Sorted(maps.Keys(st.Loops)) {
		l := st.Loops[id]
		if l.Retired {
			continue
		}
		sensorUse[l.Sensor.Kind]++
		if s := l.Sensor.Params["secret"]; s != "" {
			users[s] = append(users[s], string(id)+" (sensor)")
		}
		for i, g := range l.Grants {
			effUse[g.Effector]++
			if s := g.Params["secret"]; s != "" {
				users[s] = append(users[s], string(id)+" (grant "+strconv.Itoa(i+1)+", "+g.Effector+")")
			}
			line := string(id) + ": " + g.Effector + " (grant " + strconv.Itoa(i+1) + ")"
			switch {
			case l.Shadow:
				line += " — in shadow"
			case l.Paused:
				line += " — paused"
			}
			tiers[g.Tier] = append(tiers[g.Tier], line)
		}
	}
	var mounted []string
	if w.o.Secrets != nil {
		mounted = w.o.Secrets.Names()
	} else {
		p.SecretsUnknown = true
	}
	names := slices.Clone(mounted)
	for n := range users {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	for _, n := range names {
		p.Secrets = append(p.Secrets, SecretUse{Name: n, Mounted: slices.Contains(mounted, n), Users: users[n]})
	}
	for _, t := range []model.Tier{model.ActSilent, model.ActInform, model.Propose, model.Remind} {
		if len(tiers[t]) > 0 {
			p.Tiers = append(p.Tiers, TierUse{Tier: tierWords(t), Grants: tiers[t]})
		}
	}
	p.Sensors = kindUses(w.o.Kinds.Sensors, sensorUse)
	p.Effectors = kindUses(w.o.Kinds.Effectors, effUse)
}

// kindUses lists every kind built in, then any a loop names that is
// not (it can never work: invariant 4).
func kindUses(built []model.KindDoc, used map[string]int) []KindUse {
	var out []KindUse
	sorted := slices.SortedFunc(slices.Values(built), func(a, b model.KindDoc) int { return strings.Compare(a.Name, b.Name) })
	for _, k := range sorted {
		out = append(out, KindUse{Name: k.Name, Doc: k.Doc, Params: k.Params, Actuates: k.Actuates, BuiltIn: true, Used: used[k.Name]})
	}
	ns := names(built)
	for _, k := range slices.Sorted(maps.Keys(used)) {
		if !slices.Contains(ns, k) {
			out = append(out, KindUse{Name: k, BuiltIn: len(built) == 0, Used: used[k]})
		}
	}
	return out
}

// asOf reduces the ledger up to an event (a seq, or the end of a day)
// and lists how the desired state differs from now.
func (w *Web) asOf(r *http.Request, p *integrityPage, now model.State) {
	ctx := r.Context()
	seq, err := strconv.ParseInt(p.At, 10, 64)
	if err != nil {
		day, derr := time.ParseInLocation("2006-01-02", p.At, w.o.Location)
		if derr != nil {
			p.AtErr = "Give an event number or a day as 2026-12-15."
			return
		}
		// The last event before the day ended.
		evs, err := w.o.Store.Events(ctx, model.EventFilter{Since: day.AddDate(0, 0, 1), Limit: 1})
		if err != nil {
			p.AtErr = plain(err)
			return
		}
		seq = now.Seq
		if len(evs) == 1 {
			seq = evs[0].Seq - 1
		}
	}
	if seq < 0 || seq > now.Seq {
		p.AtErr = "The ledger has events 1 to " + strconv.FormatInt(now.Seq, 10) + "."
		return
	}
	then, err := w.o.Store.StateAt(ctx, seq)
	if err != nil {
		p.AtErr = plain(err)
		return
	}
	p.AsOf, p.AtSeq = true, seq
	if seq > 0 {
		if evs, err := w.o.Store.Events(ctx, model.EventFilter{AfterSeq: seq - 1, Limit: 1}); err == nil && len(evs) == 1 {
			p.AtWhen = evs[0].At.In(w.o.Location)
		}
	}
	p.Changes = stateDiff(then, now)
}

// stateDiff is what changed in the desired state from a to b: loops,
// their flags, and stated values. Runtime is not desired state.
func stateDiff(a, b model.State) []template.HTML {
	var out []template.HTML
	ids := slices.Sorted(maps.Keys(b.Loops))
	for id := range a.Loops {
		if _, ok := b.Loops[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	live := func(s model.State, id model.LoopID) (model.Loop, bool) {
		l, ok := s.Loops[id]
		return l, ok && !l.Retired
	}
	for _, id := range ids {
		la, wasLive := live(a, id)
		lb, isLive := live(b, id)
		switch {
		case !wasLive && isLive:
			out = append(out, hf("loop %s — %s: created since", code(id), lb.Title))
		case wasLive && !isLive:
			out = append(out, hf("loop %s — %s: retired since", code(id), la.Title))
		case wasLive && isLive:
			for _, c := range loopDiff(la, lb) {
				out = append(out, hf("loop %s: %s", code(id), c))
			}
			if la.Shadow != lb.Shadow {
				out = append(out, hf("loop %s: shadow %s → %s", code(id), yesNo(la.Shadow), yesNo(lb.Shadow)))
			}
			if la.Paused != lb.Paused {
				out = append(out, hf("loop %s: paused %s → %s", code(id), yesNo(la.Paused), yesNo(lb.Paused)))
			}
		}
	}
	for _, v := range a.Values {
		if !slices.ContainsFunc(b.Values, func(x model.Value) bool { return x.Seq == v.Seq }) {
			out = append(out, hf("value withdrawn since: “%s”", v.Text))
		}
	}
	for _, v := range b.Values {
		if !slices.ContainsFunc(a.Values, func(x model.Value) bool { return x.Seq == v.Seq }) {
			out = append(out, hf("value stated since: “%s”", v.Text))
		}
	}
	return out
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// spend sums metered model calls: today, 30 days, ever, and by model.
func (w *Web) spend(r *http.Request, p *integrityPage, now time.Time) error {
	evs, err := w.o.Store.Events(r.Context(), model.EventFilter{Types: []string{model.EvMetered}})
	if err != nil {
		return err
	}
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, w.o.Location)
	month := now.AddDate(0, 0, -30)
	var day, d30, all float64
	type key struct{ model, role string }
	rows := map[key]*SpendRow{}
	usd := map[key]float64{}
	for _, ev := range evs {
		var mt model.Metered
		if json.Unmarshal(ev.Payload, &mt) != nil {
			continue
		}
		all += mt.USD
		if !ev.At.Before(today) {
			day += mt.USD
		}
		if !ev.At.Before(month) {
			d30 += mt.USD
		}
		k := key{mt.Model, mt.Role}
		if rows[k] == nil {
			rows[k] = &SpendRow{Model: mt.Model, Role: mt.Role}
		}
		rows[k].Calls++
		rows[k].In += mt.In
		rows[k].Out += mt.Out
		usd[k] += mt.USD
	}
	p.SpendDay, p.Spend30, p.SpendAll = num4(day), num4(d30), num4(all)
	for k, row := range rows {
		row.USD = num4(usd[k])
		p.Spend = append(p.Spend, *row)
	}
	slices.SortFunc(p.Spend, func(a, b SpendRow) int { return cmp.Or(cmp.Compare(a.Model, b.Model), cmp.Compare(a.Role, b.Role)) })
	return nil
}

// export is the whole ledger as JSONL, oldest first: the backup a
// person can read (and the format Maintainer.ExportJSONL writes).
func (w *Web) export(rw http.ResponseWriter, r *http.Request) {
	rw.Header().Set("Content-Type", "application/x-ndjson")
	rw.Header().Set("Content-Disposition", `attachment; filename="homeostat-ledger.jsonl"`)
	if m, ok := w.o.Store.(model.Maintainer); ok {
		if err := m.ExportJSONL(rw); err != nil {
			http.Error(rw, "export failed: "+plain(err), http.StatusInternalServerError)
		}
		return
	}
	evs, err := w.o.Store.Events(r.Context(), model.EventFilter{})
	if err != nil {
		http.Error(rw, "export failed: "+plain(err), http.StatusInternalServerError)
		return
	}
	enc := json.NewEncoder(rw)
	for _, ev := range evs {
		if err := enc.Encode(ev); err != nil {
			return
		}
	}
}
