package client

import (
	"context"
	"time"
)

// The usage of the accounts behind the auth profiles (ADR-0026 D5): how
// much of each window of a claude.ai login is used and when it resets,
// which sandboxes stopped at a limit, and what account rotation waits for.

// Kinds of a usage window (claudeoauth.WindowSession and its siblings), the
// source of a statusline report (store.UsageFromStatusline) and the login
// states in which a login has to be made again (auth.LoginQuarantined,
// auth.LoginEnded); a test holds them equal.
const (
	WindowSession      = "session"
	WindowWeeklyAll    = "weekly_all"
	WindowWeeklyScoped = "weekly_scoped"

	usageFromStatusline = "statusline"

	LoginQuarantined = "quarantined"
	LoginEnded       = "ended"
)

// UsageWindow is one window of a login as smithd knows it
// (store.UsageWindow).
type UsageWindow struct {
	Kind string `json:"kind"`
	// Label names the model of a scoped window.
	Label    string     `json:"label,omitempty"`
	Percent  float64    `json:"percent"`
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	// Source says who reported the window: smithd's own reading of the
	// login, or the statusline of a sandbox; At says when.
	Source string    `json:"source"`
	At     time.Time `json:"at"`
}

// LoginUsage is the usage smithd knows of a login and the state of its
// reading (store.ClaudeUsage).
type LoginUsage struct {
	Windows   []UsageWindow `json:"windows"`
	PollError string        `json:"poll_error,omitempty"`
}

// SandboxLimit says when a sandbox's agent stopped at a usage limit and
// when that limit resets (store.SandboxLimit).
type SandboxLimit struct {
	LimitedAt time.Time  `json:"limited_at"`
	ResetsAt  *time.Time `json:"resets_at,omitempty"`
}

// LimitedSandbox is a sandbox whose agent stopped at a usage limit.
type LimitedSandbox struct {
	Sandbox string        `json:"sandbox"`
	Limit   *SandboxLimit `json:"limit"`
}

// RotationWait is a sandbox account rotation waits for, until an account
// of its project is back, or stopped continuing.
type RotationWait struct {
	Sandbox      string     `json:"sandbox"`
	WaitingUntil *time.Time `json:"waiting_until,omitempty"`
	WaitingFor   string     `json:"waiting_for,omitempty"`
	HaltedAt     *time.Time `json:"halted_at,omitempty"`
	Continues    int        `json:"continues,omitempty"`
}

// ProfileUsage is the usage of one auth profile (auth.UsageView). Only a
// claude.ai login has windows; the other kinds are listed without.
type ProfileUsage struct {
	Alias      string           `json:"alias"`
	Kind       string           `json:"kind"`
	Credential string           `json:"credential,omitempty"`
	Login      *ProfileLogin    `json:"login,omitempty"`
	LoginState string           `json:"login_state,omitempty"`
	Usage      *LoginUsage      `json:"usage,omitempty"`
	Limited    []LimitedSandbox `json:"limited,omitempty"`
	Rotation   []RotationWait   `json:"rotation,omitempty"`
}

// Usage returns the usage of the auth profiles.
func Usage(ctx context.Context, s *Session) ([]ProfileUsage, error) {
	var out []ProfileUsage
	err := UsageInto(ctx, s, &out)
	return out, err
}

// DisplayWindows picks the windows worth showing for a login: smithd's own
// reading of each window, or, where there is none, the newest statusline
// report of it (the reports are kept per sandbox, the usage is per login).
func DisplayWindows(ws []UsageWindow) []UsageWindow {
	best := map[string]UsageWindow{}
	var order []string
	for _, w := range ws {
		key := w.Kind + "\x00" + w.Label
		cur, ok := best[key]
		switch {
		case !ok:
			order = append(order, key)
		case cur.Source != usageFromStatusline && w.Source == usageFromStatusline:
			continue
		case cur.Source == w.Source && !w.At.After(cur.At):
			continue
		}
		best[key] = w
	}
	out := make([]UsageWindow, 0, len(order))
	for _, key := range order {
		out = append(out, best[key])
	}
	return out
}

// WindowName names a window for a person.
func WindowName(w UsageWindow) string {
	switch w.Kind {
	case WindowSession:
		return "session (5h)"
	case WindowWeeklyAll:
		return "week"
	case WindowWeeklyScoped:
		if w.Label != "" {
			return "week · " + w.Label
		}
		return "week · one model"
	}
	return w.Kind
}

// AheadOfPace reports whether the use of a weekly window runs more than
// ten points ahead of an even pace over its seven days.
func AheadOfPace(w UsageWindow, now time.Time) bool {
	if w.ResetsAt == nil || (w.Kind != WindowWeeklyAll && w.Kind != WindowWeeklyScoped) {
		return false
	}
	week := 7 * 24 * time.Hour
	left := w.ResetsAt.Sub(now)
	elapsed := week - left
	if elapsed <= 0 || left <= 0 {
		return false
	}
	return w.Percent > 100*float64(elapsed)/float64(week)+10
}
