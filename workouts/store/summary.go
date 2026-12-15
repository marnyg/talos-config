package store

import (
	"context"
	"time"
)

// TrainingSummary is a derived, flat view of how training is going:
// counts and minutes of finished workouts in rolling windows ending at
// a given instant, plus how long ago the last one finished. Read by
// GET /api/summary for callers that extract one number per request.
// Never stored (domain-model invariant 4).
type TrainingSummary struct {
	Sessions7d     int
	Sessions28d    int
	Minutes7d      float64
	LastFinishedAt *time.Time // nil when no workout has been finished
}

// DaysSinceLast is the time since LastFinishedAt in days (hours/24),
// never negative, or -1 when there is none.
func (t TrainingSummary) DaysSinceLast(now time.Time) float64 {
	if t.LastFinishedAt == nil {
		return -1
	}
	d := now.Sub(*t.LastFinishedAt).Hours() / 24
	if d < 0 {
		return 0
	}
	return d
}

// Summary computes the TrainingSummary at now. Only finished workouts
// (ended_at set) count: the one in progress has no ended_at, and a
// cancelled workout is deleted, so neither is seen. A workout belongs
// to a window by when it finished; a window is "the last 7 (28) days"
// in loc's calendar — now.AddDate(0, 0, -7) — inclusive at the cutoff,
// so a DST change makes it 167 or 169 hours, not 168.
//
// The scan is over every finished workout and filters in Go: stored
// timestamps mix second and nanosecond precision, so comparing them as
// strings in SQL is not order-preserving within a second, and the
// table is small (one person's log).
func (s *Store) Summary(ctx context.Context, now time.Time, loc *time.Location) (TrainingSummary, error) {
	var out TrainingSummary
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	cut7, cut28 := local.AddDate(0, 0, -7), local.AddDate(0, 0, -28)
	rows, err := s.db.QueryContext(ctx, `SELECT started_at, ended_at FROM workout WHERE ended_at IS NOT NULL`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var started, ended string
		if err := rows.Scan(&started, &ended); err != nil {
			return out, err
		}
		st, err := ParseTime(started)
		if err != nil {
			return out, err
		}
		en, err := ParseTime(ended)
		if err != nil {
			return out, err
		}
		if out.LastFinishedAt == nil || en.After(*out.LastFinishedAt) {
			e := en
			out.LastFinishedAt = &e
		}
		if !en.Before(cut28) {
			out.Sessions28d++
		}
		if !en.Before(cut7) {
			out.Sessions7d++
			if d := en.Sub(st); d > 0 {
				out.Minutes7d += d.Minutes()
			}
		}
	}
	return out, rows.Err()
}
