package ui

import (
	"testing"
	"time"
)

func TestRelative(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	cases := map[time.Duration]string{
		0:                   "just now",
		30 * time.Second:    "just now",
		5 * time.Minute:     "5 min ago",
		3 * time.Hour:       "3 h ago",
		30 * time.Hour:      "yesterday",
		4 * 24 * time.Hour:  "4 d ago",
		40 * 24 * time.Hour: "2026-09-13",
	}
	for ago, want := range cases {
		if got := Relative(now.Add(-ago), now); got != want {
			t.Errorf("%s ago: got %q, want %q", ago, got, want)
		}
	}
	if got := Relative(time.Time{}, now); got != "-" {
		t.Errorf("zero time: %q", got)
	}
}
