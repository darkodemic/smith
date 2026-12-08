package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Usage window sources (ADR-0026 D5).
const (
	// UsageFromPoll is smithd's own request to Anthropic's usage endpoint.
	UsageFromPoll = "usage"
	// UsageFromStatusline is what a sandbox's statusline reported.
	UsageFromStatusline = "statusline"
)

// UsageWindow is one usage window of a login, with where and when it was
// seen.
type UsageWindow struct {
	Kind     string     `json:"kind"`
	Label    string     `json:"label,omitempty"`
	Percent  float64    `json:"percent"`
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	Severity string     `json:"severity,omitempty"`
	Source   string     `json:"source"`
	At       time.Time  `json:"at"`
	// SandboxID names the sandbox whose statusline reported the window;
	// empty for smithd's own reading. A sandbox's report is kept apart so
	// that it informs rotation about that sandbox alone and never stands
	// in for smithd's reading of the login.
	SandboxID string `json:"sandbox_id,omitempty"`
}

// ClaudeUsage is the usage smithd knows of a login and the state of its
// polling.
type ClaudeUsage struct {
	ProfileID      string        `json:"profile_id"`
	Windows        []UsageWindow `json:"windows"`
	PolledAt       *time.Time    `json:"polled_at,omitempty"`
	PassiveAt      *time.Time    `json:"passive_at,omitempty"`
	PollError      string        `json:"poll_error,omitempty"`
	PollErrorAt    *time.Time    `json:"poll_error_at,omitempty"`
	NextPollAt     *time.Time    `json:"next_poll_at,omitempty"`
	BackoffSeconds int           `json:"backoff_seconds,omitempty"`
}

const claudeUsageColumns = `profile_id, windows, polled_at, passive_at, poll_error, poll_error_at, next_poll_at, backoff_seconds`

// GetClaudeUsage loads the usage of a login; not_found before the first
// report.
func (s *Store) GetClaudeUsage(ctx context.Context, profileID string) (*ClaudeUsage, error) {
	var u ClaudeUsage
	var windows string
	var polled, passive, errAt, next sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT `+claudeUsageColumns+` FROM auth_claude_usage WHERE profile_id = ?`, profileID).
		Scan(&u.ProfileID, &windows, &polled, &passive, &u.PollError, &errAt, &next, &u.BackoffSeconds)
	if err != nil {
		return nil, wrap(err, "usage of profile "+profileID)
	}
	if json.Unmarshal([]byte(windows), &u.Windows) != nil || u.Windows == nil {
		u.Windows = []UsageWindow{}
	}
	u.PolledAt, u.PassiveAt, u.PollErrorAt, u.NextPollAt = scanNullTime(polled), scanNullTime(passive), scanNullTime(errAt), scanNullTime(next)
	return &u, nil
}

// PutClaudeUsage stores the usage of a login.
func (s *Store) PutClaudeUsage(ctx context.Context, u *ClaudeUsage) error {
	windows := u.Windows
	if windows == nil {
		windows = []UsageWindow{}
	}
	b, err := json.Marshal(windows)
	if err != nil {
		return wrap(err, "usage of profile "+u.ProfileID)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO auth_claude_usage (`+claudeUsageColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(profile_id) DO UPDATE SET windows = excluded.windows, polled_at = excluded.polled_at, passive_at = excluded.passive_at,
		poll_error = excluded.poll_error, poll_error_at = excluded.poll_error_at, next_poll_at = excluded.next_poll_at, backoff_seconds = excluded.backoff_seconds`,
		u.ProfileID, string(b), nullTime(u.PolledAt), nullTime(u.PassiveAt), u.PollError, nullTime(u.PollErrorAt), nullTime(u.NextPollAt), u.BackoffSeconds)
	return wrap(err, "usage of profile "+u.ProfileID)
}

// SandboxLimit marks a sandbox whose agent stopped at a usage limit.
type SandboxLimit struct {
	SandboxID string     `json:"sandbox_id"`
	ProfileID string     `json:"profile_id"`
	LimitedAt time.Time  `json:"limited_at"`
	ResetsAt  *time.Time `json:"resets_at,omitempty"`
	Reason    string     `json:"reason"`
}

// PutSandboxLimit records or replaces the limit state of a sandbox.
func (s *Store) PutSandboxLimit(ctx context.Context, l *SandboxLimit) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sandbox_limits (sandbox_id, profile_id, limited_at, resets_at, reason) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(sandbox_id) DO UPDATE SET profile_id = excluded.profile_id, limited_at = excluded.limited_at, resets_at = excluded.resets_at, reason = excluded.reason`,
		l.SandboxID, l.ProfileID, formatTime(l.LimitedAt), nullTime(l.ResetsAt), l.Reason)
	return wrap(err, "limit of sandbox "+l.SandboxID)
}

// DeleteSandboxLimit clears the limit state of a sandbox.
func (s *Store) DeleteSandboxLimit(ctx context.Context, sandboxID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sandbox_limits WHERE sandbox_id = ?`, sandboxID)
	return wrap(err, "limit of sandbox "+sandboxID)
}

// SandboxLimits lists the sandboxes stopped at a usage limit.
func (s *Store) SandboxLimits(ctx context.Context) ([]*SandboxLimit, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sandbox_id, profile_id, limited_at, resets_at, reason FROM sandbox_limits ORDER BY limited_at`)
	if err != nil {
		return nil, wrap(err, "sandbox limits")
	}
	defer func() { _ = rows.Close() }()
	var out []*SandboxLimit
	for rows.Next() {
		var l SandboxLimit
		var at string
		var resets sql.NullString
		if err := rows.Scan(&l.SandboxID, &l.ProfileID, &at, &resets, &l.Reason); err != nil {
			return nil, wrap(err, "sandbox limits")
		}
		l.LimitedAt, l.ResetsAt = parseTime(at), scanNullTime(resets)
		out = append(out, &l)
	}
	return out, wrap(rows.Err(), "sandbox limits")
}

// GetSandboxLimit loads the limit state of a sandbox; not_found when it has
// none.
func (s *Store) GetSandboxLimit(ctx context.Context, sandboxID string) (*SandboxLimit, error) {
	var l SandboxLimit
	var at string
	var resets sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT sandbox_id, profile_id, limited_at, resets_at, reason FROM sandbox_limits WHERE sandbox_id = ?`, sandboxID).
		Scan(&l.SandboxID, &l.ProfileID, &at, &resets, &l.Reason)
	if err != nil {
		return nil, wrap(err, "limit of sandbox "+sandboxID)
	}
	l.LimitedAt, l.ResetsAt = parseTime(at), scanNullTime(resets)
	return &l, nil
}
