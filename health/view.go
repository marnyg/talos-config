package main

import (
	"math"
	"slices"
	"sort"
	"time"

	"github.com/muktihari/fit/profile/typedef"
)

// view is the read side's whole state: everything the stored files
// say, merged, in memory. It is derived — built from the archive and
// thrown away with the process — and immutable once built, so a
// request reads one without locking.
type view struct {
	loc    *time.Location
	series map[string][]point // sorted by time, one point per timestamp
	nights []nightRow         // by end
	hrv    []hrvSummary       // by time
	acts   []activity         // by start
	days   []dayRow           // by day
}

// summed says which series are increments, where a bucket's value is
// the sum of its points and not their mean.
var summed = map[string]bool{mSteps: true, mDistance: true, mActiveKcal: true}

type nightRow struct {
	night
	Dur map[typedef.SleepLevel]int64 // seconds per level
}

// Asleep is the night's sleep time: every level but awake.
func (n *nightRow) Asleep() int64 {
	return n.Dur[typedef.SleepLevelLight] + n.Dur[typedef.SleepLevelDeep] + n.Dur[typedef.SleepLevelRem]
}

// dayRow is one local calendar day.
type dayRow struct {
	Start int64 // local midnight
	Date  string
	Vals  map[string]float64
}

func sortPoints(p []point) []point {
	slices.SortStableFunc(p, func(a, b point) int {
		switch {
		case a.T < b.T:
			return -1
		case a.T > b.T:
			return 1
		}
		return 0
	})
	// Two files often cover the same minutes (the watch's file and
	// Garmin's copy of it, or an export taken twice); a timestamp is
	// one sample.
	return slices.CompactFunc(p, func(a, b point) bool { return a.T == b.T })
}

// dayStart is the local midnight at or before t.
func (v *view) dayStart(t int64) int64 {
	lt := time.Unix(t, 0).In(v.loc)
	return time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, v.loc).Unix()
}

// dayOf is the local day a sample counts toward, as that day's
// midnight. A day is (midnight, next midnight]: the watch closes a day
// with a reading stamped exactly at the midnight that ends it — the
// final step count, the day's resting heart rate.
func (v *view) dayOf(t int64) int64 { return v.dayStart(t - 1) }

// assemble merges the decoded files into a view. Order of files does
// not matter: everything is sorted by the time the watch stamped.
func assemble(files []*decoded, loc *time.Location) *view {
	v := &view{loc: loc, series: map[string][]point{}}
	counters := map[counterKey][]point{}
	for _, d := range files {
		for m, p := range d.series {
			v.series[m] = append(v.series[m], p...)
		}
		for k, p := range d.counters {
			counters[k] = append(counters[k], p...)
		}
		if d.night != nil {
			v.nights = append(v.nights, rowOf(*d.night))
		}
		v.hrv = append(v.hrv, d.hrv...)
		v.acts = append(v.acts, d.acts...)
	}
	for m := range v.series {
		v.series[m] = sortPoints(v.series[m])
	}

	// A day counter becomes increments: the rise since the previous
	// reading of the same activity type on the same local day, or the
	// reading itself when it is the day's first (the watch starts each
	// day at zero). Comparing days and not just "did it drop" keeps a
	// gap of several days from hiding a whole day's count.
	for k, p := range counters {
		p = sortPoints(p)
		var prev point
		prevDay := int64(math.MinInt64)
		for _, cur := range p {
			day := v.dayOf(cur.T)
			inc := cur.V
			if day == prevDay && cur.V >= prev.V {
				inc = cur.V - prev.V
			}
			prev, prevDay = cur, day
			if inc > 0 {
				v.series[k.metric] = append(v.series[k.metric], point{cur.T, inc})
			}
		}
	}
	for m := range summed {
		// Several activity types may report at one timestamp; those
		// are separate increments, so sort without dropping any.
		p := v.series[m]
		sort.SliceStable(p, func(i, j int) bool { return p[i].T < p[j].T })
	}

	v.nights = mergeNights(v.nights)
	sort.SliceStable(v.hrv, func(i, j int) bool { return v.hrv[i].T < v.hrv[j].T })
	v.hrv = slices.CompactFunc(v.hrv, func(a, b hrvSummary) bool { return a.T == b.T })
	sort.SliceStable(v.acts, func(i, j int) bool { return v.acts[i].Start < v.acts[j].Start })
	v.acts = slices.CompactFunc(v.acts, func(a, b activity) bool { return a.Start == b.Start })
	v.days = v.buildDays()
	return v
}

func rowOf(n night) nightRow {
	sort.SliceStable(n.Segs, func(i, j int) bool { return n.Segs[i].End < n.Segs[j].End })
	if n.End == 0 {
		n.End = n.Segs[len(n.Segs)-1].End
	}
	if n.Start == 0 || n.Start > n.Segs[0].End {
		// No start event: the first stretch has no beginning, so it
		// counts for nothing rather than for a guess.
		n.Start = n.Segs[0].End
	}
	r := nightRow{night: n, Dur: map[typedef.SleepLevel]int64{}}
	from := n.Start
	for _, s := range n.Segs {
		if s.End > from {
			r.Dur[s.Level] += s.End - from
			from = s.End
		}
	}
	return r
}

// mergeNights keeps one row per night. The watch writes a sleep file
// more than once as it refines the night; of rows whose windows
// overlap, the one with Garmin's assessment wins, then the longer one.
func mergeNights(rows []nightRow) []nightRow {
	better := func(a, b *nightRow) bool {
		if (a.Scores != nil) != (b.Scores != nil) {
			return a.Scores != nil
		}
		return a.End-a.Start > b.End-b.Start
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Start < rows[j].Start })
	var out []nightRow
	for i := range rows {
		if n := len(out); n > 0 && rows[i].Start < out[n-1].End {
			if better(&rows[i], &out[n-1]) {
				out[n-1] = rows[i]
			}
			continue
		}
		out = append(out, rows[i])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].End < out[j].End })
	return out
}

// buildDays folds the series into one row per local day.
func (v *view) buildDays() []dayRow {
	rows := map[int64]map[string]float64{}
	row := func(day int64) map[string]float64 {
		r := rows[day]
		if r == nil {
			r = map[string]float64{}
			rows[day] = r
		}
		return r
	}
	// eachDay walks a sorted series one local day at a time.
	eachDay := func(p []point, f func(day int64, pts []point)) {
		for i := 0; i < len(p); {
			day := v.dayOf(p[i].T)
			next := v.dayStart(day + 36*3600) // past any DST shift, into the next day
			j := i + sort.Search(len(p)-i, func(k int) bool { return p[i+k].T > next })
			f(day, p[i:j])
			i = j
		}
	}
	stats := func(metric, prefix string, want ...string) {
		eachDay(v.series[metric], func(day int64, pts []point) {
			lo, hi, sum := math.Inf(1), math.Inf(-1), 0.0
			for _, p := range pts {
				lo, hi, sum = math.Min(lo, p.V), math.Max(hi, p.V), sum+p.V
			}
			r := row(day)
			for _, w := range want {
				switch w {
				case "min":
					r[prefix+"_min"] = lo
				case "max":
					r[prefix+"_max"] = hi
				case "avg":
					r[prefix+"_avg"] = math.Round(sum/float64(len(pts))*10) / 10
				case "sum":
					r[prefix] = math.Round(sum)
				case "last":
					r[prefix] = pts[len(pts)-1].V
				}
			}
		})
	}
	stats(mHeartRate, "hr", "min", "max", "avg")
	stats(mRestingHR, mRestingHR, "last")
	stats(mRestingHRDay, mRestingHRDay, "last")
	stats(mStress, "stress", "avg", "max")
	stats(mBodyBattery, "body_battery", "min", "max")
	stats(mRespiration, "respiration", "avg")
	stats(mSpO2, "spo2", "avg", "min")
	stats(mSteps, mSteps, "sum")
	stats(mDistance, mDistance, "sum")
	stats(mActiveKcal, mActiveKcal, "sum")

	out := make([]dayRow, 0, len(rows))
	for day, vals := range rows {
		out = append(out, dayRow{Start: day, Date: time.Unix(day, 0).In(v.loc).Format("2006-01-02"), Vals: vals})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// span returns the part of a sorted series inside [from, to).
func span(p []point, from, to int64) []point {
	i := sort.Search(len(p), func(k int) bool { return p[k].T >= from })
	j := i + sort.Search(len(p)-i, func(k int) bool { return p[i+k].T >= to })
	return p[i:j]
}

// bucket is one step of a downsampled series.
type bucket struct {
	T           int64
	V, Min, Max float64
	N           int
}

// maxBuckets bounds one answer. A chart has a couple of thousand
// pixels; a request for more is a request with the wrong step.
const maxBuckets = 5000

// buckets downsamples a series over [from, to) into steps of `step`
// seconds (aligned to the unix epoch). V is the mean, or the sum for a
// series of increments. Empty steps are left out. A step of 0, or one
// that would give more than maxBuckets, is widened to fit; the step
// used is returned.
func (v *view) buckets(metric string, from, to, step int64) ([]bucket, int64) {
	pts := span(v.series[metric], from, to)
	if len(pts) == 0 {
		return nil, step
	}
	lo, hi := pts[0].T, pts[len(pts)-1].T
	if step < 1 {
		step = 1
	}
	if need := (hi-lo)/maxBuckets + 1; step < need {
		step = need
	}
	sum := summed[metric]
	var out []bucket
	for _, p := range pts {
		t := p.T - p.T%step
		if n := len(out); n > 0 && out[n-1].T == t {
			b := &out[n-1]
			b.V += p.V
			b.Min, b.Max = math.Min(b.Min, p.V), math.Max(b.Max, p.V)
			b.N++
			continue
		}
		out = append(out, bucket{T: t, V: p.V, Min: p.V, Max: p.V, N: 1})
	}
	if !sum {
		for i := range out {
			out[i].V /= float64(out[i].N)
		}
	}
	return out, step
}
