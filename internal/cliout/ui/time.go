package ui

import (
	"fmt"
	"time"
)

// Relative says how long ago t was, for terminal tables and prompts
// (ADR-0030 D6): "just now", "5 min ago", "3 h ago", "yesterday",
// "4 d ago", and the date beyond 30 days. A zero time is "-", and a time
// in the future is shown as it is.
func Relative(t, now time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t)
	switch {
	case d < 0:
		return t.Local().Format("2006-01-02 15:04")
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	case d < 48*time.Hour:
		return "yesterday"
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%d d ago", int(d.Hours()/24))
	}
	return t.Local().Format("2006-01-02")
}
