package imagerefresh

import (
	"path/filepath"
	"testing"
	"time"
)

func TestNextWindowIsTheFirstWindowAfterNow(t *testing.T) {
	loc := time.FixedZone("CEST", 2*3600)
	start, end := 2*time.Hour, 5*time.Hour
	first := func(int64) int64 { return 0 }
	last := func(n int64) int64 { return n - 1 }
	cases := []struct {
		now  time.Time
		pick func(int64) int64
		want time.Time
	}{
		// Before today's window: today.
		{time.Date(2026, 10, 20, 1, 0, 0, 0, loc), first, time.Date(2026, 10, 20, 2, 0, 0, 0, loc)},
		// Inside or after today's window: tomorrow, never "right now".
		{time.Date(2026, 10, 20, 3, 0, 0, 0, loc), first, time.Date(2026, 10, 21, 2, 0, 0, 0, loc)},
		{time.Date(2026, 10, 20, 23, 0, 0, 0, loc), last, time.Date(2026, 10, 21, 5, 0, 0, 0, loc).Add(-time.Nanosecond)},
	}
	for _, c := range cases {
		if got := NextWindow(c.now, start, end, c.pick); !got.Equal(c.want) {
			t.Errorf("NextWindow(%s) = %s, want %s", c.now, got, c.want)
		}
	}
	// A window across midnight.
	got := NextWindow(time.Date(2026, 10, 20, 12, 0, 0, 0, loc), 23*time.Hour, time.Hour, last)
	if want := time.Date(2026, 10, 21, 1, 0, 0, 0, loc).Add(-time.Nanosecond); !got.Equal(want) {
		t.Fatalf("wrapping window = %s, want %s", got, want)
	}
	for range 50 {
		got := NextWindow(time.Date(2026, 10, 20, 12, 0, 0, 0, loc), start, end, nil)
		if got.Before(time.Date(2026, 10, 21, 2, 0, 0, 0, loc)) || !got.Before(time.Date(2026, 10, 21, 5, 0, 0, 0, loc)) {
			t.Fatalf("random pick %s outside tomorrow's window", got)
		}
	}
}

func TestDueWaitsForTheTimeAndForSmithdToSettle(t *testing.T) {
	now := time.Date(2026, 10, 21, 7, 30, 0, 0, time.UTC)
	s := State{NextRun: time.Date(2026, 10, 21, 3, 10, 0, 0, time.UTC)}
	// The machine slept through the window: the run comes after waking.
	if !Due(now, now.Add(-time.Hour), s) {
		t.Fatal("a missed window must run")
	}
	if Due(now, now.Add(-time.Minute), s) {
		t.Fatal("not before smithd has settled")
	}
	if Due(now, now.Add(-time.Hour), State{NextRun: now.Add(time.Minute)}) || Due(now, now.Add(-time.Hour), State{}) {
		t.Fatal("not before its time, and never without one")
	}
}

func TestStateRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "refresh-state.json")
	if s, err := LoadState(path); err != nil || !s.LastAttempt.IsZero() {
		t.Fatalf("missing state = %+v %v", s, err)
	}
	want := State{LastAttempt: time.Date(2026, 10, 21, 3, 10, 0, 0, time.UTC), LastResult: ResultBuilt, LastTrigger: TriggerDaily,
		LastChanges: "claude-code 2.1.296 -> 2.1.304", NextRun: time.Date(2026, 10, 22, 2, 40, 0, 0, time.UTC)}
	if err := want.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(path)
	if err != nil || !got.LastAttempt.Equal(want.LastAttempt) || got.LastChanges != want.LastChanges || !got.NextRun.Equal(want.NextRun) {
		t.Fatalf("state = %+v %v", got, err)
	}
}
