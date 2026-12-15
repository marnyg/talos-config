// The exact effect of a proposal, in words. A decision appends the
// effect's events unchanged (invariant 2), so the card must say what
// each one will do to the state as it is now — a loop.set on an
// existing loop as a field-by-field diff, a tier promotion as plainly
// as a reminder — with the raw event one tap away.
package web

import (
	"encoding/json"
	"fmt"
	"html/template"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

// Effect is one effect event as a card shows it.
type Effect struct {
	Words template.HTML
	// Lines are the diff of a loop.set, or what a new loop or a
	// shadow-off brings with it.
	Lines []template.HTML
	Raw   string
}

func effectOf(ef model.Event, st model.State) Effect {
	out := Effect{Raw: rawJSON(struct {
		Type    string          `json:"type"`
		Loop    model.LoopID    `json:"loop,omitempty"`
		Payload json.RawMessage `json:"payload,omitempty"`
	}{ef.Type, ef.Loop, ef.Payload})}
	id := code(ef.Loop)
	cur, exists := st.Loops[ef.Loop]
	exists = exists && !cur.Retired
	get := func(v any) bool { return json.Unmarshal(ef.Payload, v) == nil }
	var (
		flag model.Flag
		text model.Text
		ref  model.Ref
		dec  model.Decided
		once model.ActOnce
		l    model.Loop
	)
	switch ef.Type {
	case model.EvAgentOnce:
		return agentOnceWords(ef, out)
	case model.EvLoopSet:
		if !get(&l) {
			break
		}
		old, had := st.Loops[l.ID]
		if !had || old.Retired {
			verb := "create loop"
			if had {
				verb = "bring back retired loop"
			}
			out.Words = hf("%s %s — %s (%s)", verb, code(l.ID), l.Title, string(l.Domain))
			out.Lines = loopSummary(l)
			return out
		}
		cs := loopDiff(old, l)
		switch len(cs) {
		case 0:
			out.Words = hf("set loop %s: no change", code(l.ID))
		case 1:
			out.Words = hf("set loop %s: %s", code(l.ID), cs[0])
		default:
			out.Words = hf("set loop %s: %d changes", code(l.ID), len(cs))
			out.Lines = cs
		}
		return out
	case model.EvLoopShadow:
		if !get(&flag) {
			break
		}
		if flag.On {
			out.Words = hf("put %s in shadow: it records what it would do and does nothing", id)
			return out
		}
		out.Words = hf("take %s out of shadow: it starts acting on its grants", id)
		if exists {
			for i, g := range cur.Grants {
				out.Lines = append(out.Lines, grantWords(i, g))
			}
			if len(cur.Grants) == 0 {
				out.Lines = append(out.Lines, hf("it has no grants: it can only be watched"))
			}
		}
		return out
	case model.EvLoopPaused:
		if !get(&flag) {
			break
		}
		if flag.On {
			out.Words = hf("pause %s: it is not acted on until resumed", id)
		} else {
			out.Words = hf("resume %s", id)
		}
		return out
	case model.EvLoopRetired:
		out.Words = hf("retire %s — %s: it is no longer read or acted on; its history stays in the ledger", id, loopTitle(st, ef.Loop))
		return out
	case model.EvValueStated:
		if get(&text) {
			out.Words = hf("state the value “%s”", text.Text)
			return out
		}
	case model.EvValueWithdrawn:
		if !get(&ref) {
			break
		}
		for _, v := range st.Values {
			if v.Seq == ref.Seq {
				out.Words = hf("withdraw the value “%s”", v.Text)
				return out
			}
		}
		out.Words = hf("withdraw value #%d (no longer stated)", ref.Seq)
		return out
	case model.EvDecided:
		if get(&dec) {
			out.Words = hf("answer “%s”: %s", proposalTitle(st, dec.Proposal), dec.Choice)
			return out
		}
	case model.EvActOnce:
		if !get(&once) {
			break
		}
		if exists && once.Grant >= 0 && once.Grant < len(cur.Grants) {
			g := cur.Grants[once.Grant]
			out.Words = hf("act once on %s with %s (grant %d)", id, g.Effector, once.Grant+1)
			out.Lines = []template.HTML{
				grantWords(once.Grant, g),
				hf("one act, for this excursion only; cooldown and escalation still hold it"),
			}
		} else {
			out.Words = hf("act once on %s with grant %d (no such grant now: approval will be refused)", id, once.Grant+1)
		}
		return out
	}
	out.Words = hf("%s %s (the payload could not be read)", ef.Type, id)
	return out
}

// bandWords is a band's thresholds in the direction they are read.
func bandWords(b model.Band, unit string) string {
	if b.Viable > b.Comfort {
		return fmt.Sprintf("comfort ≤ %s, breach ≥ %s", num(b.Comfort), withUnit(b.Viable, unit))
	}
	return fmt.Sprintf("comfort ≥ %s, breach ≤ %s", num(b.Comfort), withUnit(b.Viable, unit))
}

// grantWords is one grant: what it uses, how far it may go, what it costs.
func grantWords(i int, g model.Grant) template.HTML {
	h := hf("grant %d: %s — %s", i+1, g.Effector, tierWords(g.Tier))
	if g.Cooldown > 0 {
		h += hf(", at most once per %s", dur(g.Cooldown.D()))
	}
	for _, b := range slices.Sorted(maps.Keys(g.Cost)) {
		h += hf(", costs %s %s", string(b), num(g.Cost[b]))
	}
	if s := g.Params["secret"]; s != "" {
		h += hf(", with secret %s", code(s))
	}
	return h
}

// loopSummary is everything a new loop brings, one line per part.
func loopSummary(l model.Loop) []template.HTML {
	var out []template.HTML
	if l.Why != "" {
		out = append(out, hf("why: %s", l.Why))
	}
	s := hf("sensor: %s", l.Sensor.Kind)
	if l.Sensor.Every > 0 {
		s += hf(", read every %s", dur(l.Sensor.Every.D()))
	}
	for _, k := range slices.Sorted(maps.Keys(l.Sensor.Params)) {
		if k == "secret" {
			s += hf(", secret %s", code(l.Sensor.Params[k]))
		} else {
			s += hf(", %s %s", k, code(l.Sensor.Params[k]))
		}
	}
	out = append(out, s)
	if l.Band != nil {
		out = append(out, hf("band: %s", bandWords(*l.Band, l.Unit)))
	} else {
		out = append(out, hf("a signal: observed, never acted on"))
	}
	if l.Drift.Kind == model.Linear {
		out = append(out, hf("drift: grows %s per day between readings", num(l.Drift.Rate)))
	}
	for _, r := range l.Context {
		out = append(out, ruleWords(r))
	}
	for i, g := range l.Grants {
		out = append(out, grantWords(i, g))
	}
	out = append(out, hf("starts in shadow: it acts only after you take it out"))
	return out
}

func ruleWords(r model.ContextRule) template.HTML {
	c := fmt.Sprintf("%s %s %s", r.When.Loop, r.When.Op, num(r.When.Value))
	switch r.Effect {
	case model.Activate:
		return hf("active only while %s", code(c))
	case model.Pause:
		return hf("dormant while %s", code(c))
	case model.Scale:
		return hf("band × %s while %s", num(r.Factor), code(c))
	}
	return hf("%s while %s", r.Effect, code(c))
}

// loopDiff lists what a loop.set changes, field by field. The flags a
// store keeps from their own events (shadow, paused, retired) are not
// part of a loop.set's meaning and are left out.
func loopDiff(old, nu model.Loop) []template.HTML {
	a, b := flatLoop(old), flatLoop(nu)
	keys := slices.Sorted(maps.Keys(a))
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, fieldOrder)
	var out []template.HTML
	for _, k := range keys {
		from, had := a[k]
		to, has := b[k]
		if had && has && from == to {
			continue
		}
		lbl := fieldLabel(k, nu, old)
		unit := ""
		if k == "band.comfort" || k == "band.viable" {
			unit = nu.Unit
		}
		fs, ts := fieldValue(k, from, had), fieldValue(k, to, has)
		if unit != "" && has {
			ts += " " + unit
		} else if unit != "" && had {
			fs += " " + unit
		}
		out = append(out, hf("%s %s → %s", lbl, fs, ts))
	}
	return out
}

// fieldOrder puts what the owner judges by first: band, grants, sensor.
func fieldOrder(a, b string) int {
	rank := func(k string) int {
		for i, p := range []string{"band.", "grants", "sensor.", "context", "drift.", "budget", "escalate_after", "weight"} {
			if strings.HasPrefix(k, p) {
				return i
			}
		}
		return 99
	}
	if ra, rb := rank(a), rank(b); ra != rb {
		return ra - rb
	}
	return strings.Compare(a, b)
}

func flatLoop(l model.Loop) map[string]any {
	l.Shadow, l.Paused, l.Retired = false, false, false
	b, _ := json.Marshal(l)
	var v any
	_ = json.Unmarshal(b, &v)
	out := map[string]any{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, x := range t {
				p := k
				if prefix != "" {
					p = prefix + "." + k
				}
				walk(p, x)
			}
		case []any:
			for i, x := range t {
				walk(fmt.Sprintf("%s[%d]", prefix, i), x)
			}
		default:
			out[prefix] = v
		}
	}
	walk("", v)
	return out
}

// fieldLabel names a flattened path in the owner's words.
func fieldLabel(k string, nu, old model.Loop) string {
	switch k {
	case "band.comfort":
		return "comfort"
	case "band.viable":
		return "breach at"
	case "band.hysteresis":
		return "hysteresis"
	case "escalate_after":
		return "escalate after"
	case "sensor.kind":
		return "sensor kind"
	case "sensor.every":
		return "sensor read every"
	case "drift.kind":
		return "drift"
	case "drift.rate":
		return "drift rate per day"
	case "drift.stale_after":
		return "goes stale after"
	}
	if rest, ok := strings.CutPrefix(k, "sensor.params."); ok {
		return "sensor " + rest
	}
	if strings.HasPrefix(k, "grants[") {
		i, rest, _ := strings.Cut(strings.TrimPrefix(k, "grants["), "].")
		n, _ := strconv.Atoi(i)
		eff := ""
		if n < len(nu.Grants) {
			eff = nu.Grants[n].Effector
		} else if n < len(old.Grants) {
			eff = old.Grants[n].Effector
		}
		switch {
		case rest == "effect":
			rest = "predicted effect"
		case strings.HasPrefix(rest, "cost."):
			rest = "cost in " + strings.TrimPrefix(rest, "cost.")
		case strings.HasPrefix(rest, "params."):
			rest = strings.TrimPrefix(rest, "params.")
		}
		return fmt.Sprintf("grant %d (%s) %s", n+1, eff, rest)
	}
	return strings.ReplaceAll(k, "_", " ")
}

func fieldValue(k string, v any, ok bool) string {
	if !ok {
		return "none"
	}
	switch t := v.(type) {
	case float64:
		return num(t)
	case bool:
		if t {
			return "yes"
		}
		return "no"
	case string:
		if strings.HasSuffix(k, "every") || strings.HasSuffix(k, "cooldown") || strings.HasSuffix(k, "stale_after") {
			if d, err := time.ParseDuration(t); err == nil {
				return dur(d)
			}
		}
		if strings.HasSuffix(k, ".tier") {
			return tierWords(model.Tier(t))
		}
		if t == "" {
			return "none"
		}
		return t
	}
	return fmt.Sprint(v)
}
