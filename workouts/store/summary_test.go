package store

import (
	"context"
	"math"
	"testing"
	"time"
)

func finished(t *testing.T, s *Store, id string, start, end time.Time) {
	t.Helper()
	if err := s.PutWorkout(context.Background(), Workout{ID: id, Name: id, StartedAt: start, EndedAt: &end}); err != nil {
		t.Fatal(err)
	}
}

func TestSummaryEmpty(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	sum, err := s.Summary(context.Background(), now, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Sessions7d != 0 || sum.Sessions28d != 0 || sum.Minutes7d != 0 || sum.LastFinishedAt != nil {
		t.Fatalf("empty store: %+v", sum)
	}
	if d := sum.DaysSinceLast(now); d != -1 {
		t.Fatalf("days since last = %v, want -1", d)
	}
}

func TestSummaryIgnoresInProgress(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	if err := s.PutWorkout(ctx, Workout{ID: "live", Name: "live", StartedAt: now.Add(-30 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	sum, err := s.Summary(ctx, now, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Sessions7d != 0 || sum.Sessions28d != 0 || sum.LastFinishedAt != nil || sum.DaysSinceLast(now) != -1 {
		t.Fatalf("in-progress workout counted: %+v", sum)
	}
}

func TestSummaryWindows(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	hour := time.Hour
	// Each workout lasts an hour and is placed by when it ended.
	at := func(id string, end time.Time) { finished(t, s, id, end.Add(-hour), end) }
	at("yesterday", now.Add(-36*hour))                     // 7d, 28d
	at("exactly7", now.AddDate(0, 0, -7))                  // 7d (inclusive), 28d
	at("past7", now.AddDate(0, 0, -7).Add(-time.Second))   // 28d only
	at("exactly28", now.AddDate(0, 0, -28))                // 28d (inclusive)
	at("past28", now.AddDate(0, 0, -28).Add(-time.Second)) // neither
	if err := s.PutWorkout(ctx, Workout{ID: "live", Name: "live", StartedAt: now.Add(-10 * time.Minute)}); err != nil {
		t.Fatal(err)
	}

	sum, err := s.Summary(ctx, now, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Sessions7d != 2 {
		t.Errorf("sessions 7d = %d, want 2", sum.Sessions7d)
	}
	if sum.Sessions28d != 4 {
		t.Errorf("sessions 28d = %d, want 4", sum.Sessions28d)
	}
	if sum.Minutes7d != 120 {
		t.Errorf("minutes 7d = %v, want 120", sum.Minutes7d)
	}
	if sum.LastFinishedAt == nil || !sum.LastFinishedAt.Equal(now.Add(-36*hour)) {
		t.Fatalf("last finished = %v", sum.LastFinishedAt)
	}
	if d := sum.DaysSinceLast(now); math.Abs(d-1.5) > 1e-9 {
		t.Errorf("days since last = %v, want 1.5", d)
	}
}

func TestSummaryWindowIsLocalCalendarDays(t *testing.T) {
	// A fixed zone keeps the test free of tzdata; the cutoff is computed
	// in loc, so "7 days ago" is the same local wall-clock time.
	loc := time.FixedZone("X", 5*3600)
	s := open(t)
	now := time.Date(2026, 3, 10, 1, 0, 0, 0, loc) // 2026-03-09T20:00Z
	finished(t, s, "w", now.AddDate(0, 0, -7).Add(-time.Hour), now.AddDate(0, 0, -7))
	sum, err := s.Summary(context.Background(), now, loc)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Sessions7d != 1 {
		t.Fatalf("sessions 7d = %d, want 1", sum.Sessions7d)
	}
}
