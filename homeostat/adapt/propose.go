// What adapt asks instead of tuning (invariant 3): retire a loop whose
// sensor has failed for a week, and widen a band the owner reliably
// acts past. Each is a proposal whose effect is exactly the purpose
// events approval appends; nothing here appends one. And when the owner
// answers a loop's nudges, which no loop field can hold yet: reported
// only.
package adapt

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
)

// The retire rule.
const failedDays = 7

// The widen rule.
const (
	// widenDays of reports are judged; the reading before the first may
	// be up to widenLookback days older.
	widenDays     = 90
	widenLookback = 60
	// widenMin reports are needed; the last widenLast are judged.
	widenMin  = 3
	widenLast = 4
)

// The hours rule.
const (
	hourDays   = 28
	hourMin    = 5
	hourSpread = 90  // minutes: every answer this close to their mean
	hourShift  = 120 // minutes: the mean this far from when nudges go out
)

// Proposal kinds adapt raises (model.Proposal.Kind).
const (
	kindRetire = "loop-retire"
	kindWiden  = "loop-set"
)

// proposals are this run's questions, most urgent kind first, by loop
// within a kind; ones already asked, or asked about the same loop and
// kind within QuietDays, or about a loop with a question still waiting,
// are left out.
func (r *run) proposals() ([]model.Proposal, error) {
	var out []model.Proposal
	for _, rule := range []func(model.LoopID) (model.Proposal, bool, error){r.retire, r.widen} {
		for _, id := range r.ids {
			p, ok, err := rule(id)
			if err != nil {
				return nil, fmt.Errorf("adapt: loop %s: %w", id, err)
			}
			if ok && r.fresh(p) && !slices.ContainsFunc(out, func(q model.Proposal) bool { return q.Loop == p.Loop }) {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

func (r *run) fresh(p model.Proposal) bool {
	if _, seen := r.st.Proposals[p.ID]; seen {
		return false
	}
	quiet := r.days(-QuietDays)
	for _, q := range r.st.Proposals {
		if q.By != Actor || q.Loop != p.Loop {
			continue
		}
		if q.Status == "open" || q.Status == "deferred" || (q.Kind == p.Kind && !q.Raised.Before(quiet)) {
			return false
		}
	}
	return true
}

// retire: a loop whose polled sensor has failed without a success for
// failedDays is asked to be retired — not a budget (other loops' grants
// cost it) and not a loop another's context rule reads, which the
// store would refuse to retire.
func (r *run) retire(id model.LoopID) (model.Proposal, bool, error) {
	l, rt := r.st.Loops[id], r.st.Runtime[id]
	if !rt.SensorFailing || l.Sensor.Kind == sensor.SelfReport || l.Budget || r.read(id) {
		return model.Proposal{}, false, nil
	}
	evs, err := r.a.store.Events(r.ctx, model.EventFilter{Loop: id, Types: []string{model.EvSensorFailed}, Desc: true, Limit: 1})
	if err != nil || len(evs) == 0 {
		return model.Proposal{}, false, err
	}
	f := evs[0]
	if f.At.After(r.days(-failedDays)) {
		return model.Proposal{}, false, nil
	}
	var why model.Text
	_ = json.Unmarshal(f.Payload, &why)
	days := int(r.day.Sub(f.At).Hours() / 24)
	return model.Proposal{
		ID:    model.DerivedID("adapt", kindRetire, string(id), strconv.FormatInt(f.Seq, 10)),
		Kind:  kindRetire,
		Loop:  id,
		Title: fmt.Sprintf("%s has read nothing for %d days: retire the loop?", l.Title, days),
		Why: "Its sensor has failed since " + f.At.In(r.a.loc).Format("2 Jan 15:04") + ", so its estimate is stale and it cannot regulate. " +
			"Retiring it stops the nudges about it; a loop.set brings it back, and its history stays in the ledger.",
		Evidence: []model.Fact{
			{Label: "failing since", Value: f.At.In(r.a.loc).Format("2 Jan 2006 15:04")},
			{Label: "last error", Value: why.Text},
		},
		Effect: []model.Event{{Level: model.Purpose, Type: model.EvLoopRetired, Loop: id}},
	}, true, nil
}

// read is whether a live loop's context rule reads id.
func (r *run) read(id model.LoopID) bool {
	for _, o := range r.ids {
		for _, c := range r.st.Loops[o].Context {
			if c.When.Loop == id {
				return true
			}
		}
	}
	return false
}

// widen: a self-report loop whose last widenLast reports in widenDays
// (at least widenMin) each came with the variable past comfort — the
// owner acts later than the band says — is asked to move comfort to
// the median value at those reports, rounded, when that lies short of
// viable. The effect is the loop as it is with only that number
// changed.
func (r *run) widen(id model.LoopID) (model.Proposal, bool, error) {
	l := r.st.Loops[id]
	if l.Band == nil || l.Sensor.Kind != sensor.SelfReport {
		return model.Proposal{}, false, nil
	}
	from := r.days(-widenDays)
	obs, err := r.a.store.Observations(r.ctx, id, from.AddDate(0, 0, -widenLookback), 0)
	if err != nil {
		return model.Proposal{}, false, err
	}
	var at []float64
	for i := 1; i < len(obs); i++ {
		o := obs[i]
		if o.Reset && !o.At.Before(from) && o.At.Before(r.day) {
			at = append(at, l.Drift.Project(obs[i-1], o.At))
		}
	}
	if len(at) < widenMin {
		return model.Proposal{}, false, nil
	}
	if len(at) > widenLast {
		at = at[len(at)-widenLast:]
	}
	b := *l.Band
	for _, v := range at {
		if b.Excursion(v) <= 0 {
			return model.Proposal{}, false, nil
		}
	}
	med := median(at)
	comfort := roundLike(med)
	if x := b.Excursion(comfort); x <= 0 || x >= 1 {
		return model.Proposal{}, false, nil
	}
	nl, err := clone(l)
	if err != nil {
		return model.Proposal{}, false, err
	}
	nl.Band.Comfort = comfort
	nl.Shadow, nl.Paused, nl.Retired = false, false, false
	if nl.Validate() != nil {
		return model.Proposal{}, false, nil
	}
	vals := make([]string, len(at))
	for i, v := range at {
		vals[i] = num(math.Round(v*10) / 10)
	}
	unit := ""
	if l.Unit != "" {
		unit = " " + l.Unit
	}
	return model.Proposal{
		ID:    model.DerivedID("adapt", "widen", string(id), num(comfort)),
		Kind:  kindWiden,
		Loop:  id,
		Title: fmt.Sprintf("You act on %s at about %s%s, past its comfort of %s: make comfort %s?", l.Title, num(med), unit, num(b.Comfort), num(comfort)),
		Why: fmt.Sprintf("Your last %d reports each came with it past comfort, so the nudges before them asked for something you were going to do later anyway. "+
			"Only comfort changes; viable stays %s.", len(at), num(b.Viable)),
		Evidence: []model.Fact{
			{Label: "value at your reports", Value: strings.Join(vals, ", ") + unit},
			{Label: "comfort now", Value: num(b.Comfort) + unit},
			{Label: "comfort proposed", Value: num(comfort) + unit},
			{Label: "viable", Value: num(b.Viable) + unit},
		},
		Effect: []model.Event{{Level: model.Purpose, Type: model.EvLoopSet, Loop: id, Payload: model.MustPayload(nl)}},
	}, true, nil
}

// roundLike rounds a band edge the way a person writes one: whole
// numbers from 10 up, one decimal below.
func roundLike(v float64) float64 {
	if math.Abs(v) >= 10 {
		return math.Round(v)
	}
	return math.Round(v*10) / 10
}

func clone(l model.Loop) (model.Loop, error) {
	var out model.Loop
	b, err := json.Marshal(l)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(b, &out)
}

// Hour is when the owner answers a loop's nudges, against when they
// are sent, both local "15:04" to the quarter hour.
//
// Invariant 3 lists "the hour a nudge works" on the closed list, but no
// loop field holds an hour today, so this is reported only. The
// smallest addition that would carry it: an `After` time of day on
// model.Grant (the earliest local hour a grant may act) and "grant.after"
// on Apply's closed list; then this becomes a tune.
type Hour struct {
	Loop     model.LoopID
	Answered string
	Sent     string
	Answers  int
}

// hours: for a loop with a notify grant, at least hourMin "done"
// answers by a person in hourDays, all within hourSpread minutes of
// their circular mean, which is hourShift or more from the mean time
// the answered nudges were sent.
func (r *run) hours() ([]Hour, error) {
	var out []Hour
	for _, id := range r.ids {
		if !slices.ContainsFunc(r.st.Loops[id].Grants, func(g model.Grant) bool { return g.Effector == notifyKind }) {
			continue
		}
		evs, err := r.events(id, r.days(-hourDays), model.EvActed, model.EvOutcome)
		if err != nil {
			return nil, fmt.Errorf("adapt: loop %s: %w", id, err)
		}
		sent := map[int64]time.Time{}
		var answered, asked []float64
		for _, e := range evs {
			switch e.Type {
			case model.EvActed:
				var a model.Acted
				if json.Unmarshal(e.Payload, &a) == nil && a.Effector == notifyKind && !a.Shadow && !a.Inform {
					sent[e.Seq] = e.At
				}
			case model.EvOutcome:
				var o model.Outcome
				if json.Unmarshal(e.Payload, &o) != nil || e.Actor.Kind != "human" || o.Result != model.Done {
					continue
				}
				if at, ok := sent[o.Act]; ok {
					answered = append(answered, r.minute(e.At))
					asked = append(asked, r.minute(at))
				}
			}
		}
		if len(answered) < hourMin {
			continue
		}
		mean, spread := circular(answered)
		if spread > hourSpread {
			continue
		}
		sentMean, _ := circular(asked)
		if dist(mean, sentMean) < hourShift {
			continue
		}
		out = append(out, Hour{Loop: id, Answered: clock(mean), Sent: clock(sentMean), Answers: len(answered)})
	}
	return out, nil
}

// notifyKind is the effector kind that nudges.
const notifyKind = "notify"

func (r *run) minute(t time.Time) float64 {
	t = t.In(r.a.loc)
	return float64(t.Hour()*60 + t.Minute())
}

// circular is the mean minute of the day (23:30 and 00:30 average to
// midnight) and the farthest any is from it.
func circular(ms []float64) (mean, spread float64) {
	var s, c float64
	for _, m := range ms {
		a := m / 1440 * 2 * math.Pi
		s, c = s+math.Sin(a), c+math.Cos(a)
	}
	mean = math.Mod(math.Atan2(s, c)/(2*math.Pi)*1440+1440, 1440)
	for _, m := range ms {
		spread = math.Max(spread, dist(m, mean))
	}
	return mean, spread
}

func dist(a, b float64) float64 {
	d := math.Mod(math.Abs(a-b), 1440)
	return math.Min(d, 1440-d)
}

// clock is a minute of the day, to the quarter hour.
func clock(m float64) string {
	q := int(math.Round(m/15)*15) % 1440
	return fmt.Sprintf("%02d:%02d", q/60, q%60)
}

// span says a duration as a person would: "1 day", "6h".
func span(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		if n := int(d / (24 * time.Hour)); n != 1 {
			return strconv.Itoa(n) + " days"
		}
		return "a day"
	}
	return strings.TrimSuffix(strings.TrimSuffix(d.String(), "0s"), "0m")
}
