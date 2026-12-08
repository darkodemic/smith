package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ProjectRotation is a project's account rotation (ADR-0026 D8).
type ProjectRotation struct {
	ProjectID    string    `json:"project_id"`
	Enabled      bool      `json:"enabled"`
	AutoContinue bool      `json:"auto_continue"`
	Strategy     string    `json:"strategy"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// DefaultRotationStrategy is the strategy of a project that set none.
const DefaultRotationStrategy = "best"

// GetProjectRotation loads a project's rotation; a project that never set
// it does not rotate (ADR-0026 D8, amendment of 2026-11-13: rotation is opt-in).
// The automatic continue and the default strategy apply once it is turned on.
func (s *Store) GetProjectRotation(ctx context.Context, projectID string) (*ProjectRotation, error) {
	r := ProjectRotation{ProjectID: projectID}
	var enabled, autoContinue int
	var updated string
	err := s.db.QueryRowContext(ctx, `SELECT enabled, auto_continue, strategy, updated_at FROM project_rotation WHERE project_id = ?`, projectID).
		Scan(&enabled, &autoContinue, &r.Strategy, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return &ProjectRotation{ProjectID: projectID, Enabled: false, AutoContinue: true, Strategy: DefaultRotationStrategy}, nil
	}
	if err != nil {
		return nil, wrap(err, "rotation of project "+projectID)
	}
	r.Enabled, r.AutoContinue, r.UpdatedAt = enabled == 1, autoContinue == 1, parseTime(updated)
	return &r, nil
}

// PutProjectRotation stores a project's rotation.
func (s *Store) PutProjectRotation(ctx context.Context, r *ProjectRotation) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO project_rotation (project_id, enabled, auto_continue, strategy, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(project_id) DO UPDATE SET enabled = excluded.enabled, auto_continue = excluded.auto_continue, strategy = excluded.strategy,
		updated_at = excluded.updated_at`, r.ProjectID, boolInt(r.Enabled), boolInt(r.AutoContinue), r.Strategy, formatTime(r.UpdatedAt))
	return wrap(err, "rotation of project "+r.ProjectID)
}

// ProjectRotations lists the rotation of every project, the projects that
// never set it with the defaults. Rotation reads them all, since a sandbox
// may rotate in a project that does not.
func (s *Store) ProjectRotations(ctx context.Context) ([]*ProjectRotation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.id, COALESCE(r.enabled, 0), COALESCE(r.auto_continue, 1), COALESCE(r.strategy, '`+DefaultRotationStrategy+`'),
		COALESCE(r.updated_at, p.updated_at) FROM projects p LEFT JOIN project_rotation r ON r.project_id = p.id ORDER BY p.id`)
	if err != nil {
		return nil, wrap(err, "project rotation")
	}
	defer func() { _ = rows.Close() }()
	var out []*ProjectRotation
	for rows.Next() {
		var r ProjectRotation
		var enabled, autoContinue int
		var updated string
		if err := rows.Scan(&r.ProjectID, &enabled, &autoContinue, &r.Strategy, &updated); err != nil {
			return nil, wrap(err, "project rotation")
		}
		r.Enabled, r.AutoContinue, r.UpdatedAt = enabled == 1, autoContinue == 1, parseTime(updated)
		out = append(out, &r)
	}
	return out, wrap(rows.Err(), "project rotation")
}

// SetLoginRotation turns a login profile in or out of rotation. It leaves
// the profile's metadata revision alone, so the grants stay valid.
func (s *Store) SetLoginRotation(ctx context.Context, profileID string, on bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE auth_claude_login SET rotation = ? WHERE profile_id = ?`, boolInt(on), profileID)
	if err != nil {
		return wrap(err, "rotation of profile "+profileID)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return wrap(sql.ErrNoRows, "login of profile "+profileID)
	}
	return nil
}

// LoginRotation reports whether a login profile takes part in rotation.
func (s *Store) LoginRotation(ctx context.Context, profileID string) (bool, error) {
	var on int
	err := s.db.QueryRowContext(ctx, `SELECT rotation FROM auth_claude_login WHERE profile_id = ?`, profileID).Scan(&on)
	if err != nil {
		return false, wrap(err, "login of profile "+profileID)
	}
	return on == 1, nil
}

// RotationPool lists a project's pool for an agent: the live, enabled login
// profiles in rotation that the project may use, with a grant at the
// profile's current metadata revision. Whether a login is quarantined or
// ended is the caller's to judge.
func (s *Store) RotationPool(ctx context.Context, projectID, agentName string) ([]*AuthProfile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+authProfileColumns+` FROM auth_profiles WHERE removed_at IS NULL AND enabled = 1 AND credential = 'login'
		AND id IN (SELECT profile_id FROM auth_claude_login WHERE rotation = 1)
		AND id IN (SELECT g.profile_id FROM project_grants g WHERE g.project_id = ? AND g.agent = ? AND g.profile_revision = auth_profiles.metadata_revision)
		ORDER BY alias`, projectID, agentName)
	if err != nil {
		return nil, wrap(err, "rotation pool of project "+projectID)
	}
	defer func() { _ = rows.Close() }()
	var out []*AuthProfile
	for rows.Next() {
		p, err := scanAuthProfile(rows)
		if err != nil {
			return nil, wrap(err, "rotation pool of project "+projectID)
		}
		out = append(out, p)
	}
	return out, wrap(rows.Err(), "rotation pool of project "+projectID)
}

// Sandbox rotation settings: the sandbox's own choice over the project's.
const (
	RotationOn  = "on"
	RotationOff = "off"
)

// SandboxRotation is rotation's state of one sandbox.
type SandboxRotation struct {
	SandboxID string `json:"sandbox_id"`
	// Setting is the sandbox's own RotationOn or RotationOff; empty
	// follows the project.
	Setting      string     `json:"setting,omitempty"`
	FromProfile  string     `json:"from_profile,omitempty"`
	ToProfile    string     `json:"to_profile,omitempty"`
	MovedAt      *time.Time `json:"moved_at,omitempty"`
	Trigger      string     `json:"trigger,omitempty"`
	LeftHeadroom *float64   `json:"left_headroom,omitempty"`
	LeftRecovery *time.Time `json:"left_recovery,omitempty"`
	// Continues counts the automatic continues in a row without a turn
	// that ended normally.
	Continues    int        `json:"continues,omitempty"`
	HaltedAt     *time.Time `json:"halted_at,omitempty"`
	WaitingUntil *time.Time `json:"waiting_until,omitempty"`
	WaitingFor   string     `json:"waiting_for,omitempty"`
	// LastError and FailedAt are the last move that failed.
	LastError string     `json:"last_error,omitempty"`
	FailedAt  *time.Time `json:"failed_at,omitempty"`
	UpdatedAt time.Time  `json:"updated_at"`
}

const sandboxRotationColumns = `sandbox_id, setting, from_profile, to_profile, moved_at, move_trigger, left_headroom, left_recovery, continues, halted_at,
	waiting_until, waiting_for, last_error, failed_at, updated_at`

// GetSandboxRotation loads a sandbox's rotation state; nil before the
// first.
func (s *Store) GetSandboxRotation(ctx context.Context, sandboxID string) (*SandboxRotation, error) {
	var r SandboxRotation
	var moved, recovery, halted, waiting, failed sql.NullString
	var headroom sql.NullFloat64
	var updated string
	err := s.db.QueryRowContext(ctx, `SELECT `+sandboxRotationColumns+` FROM sandbox_rotation WHERE sandbox_id = ?`, sandboxID).
		Scan(&r.SandboxID, &r.Setting, &r.FromProfile, &r.ToProfile, &moved, &r.Trigger, &headroom, &recovery, &r.Continues, &halted, &waiting, &r.WaitingFor, &r.LastError, &failed, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrap(err, "rotation of sandbox "+sandboxID)
	}
	r.MovedAt, r.LeftRecovery, r.HaltedAt, r.WaitingUntil = scanNullTime(moved), scanNullTime(recovery), scanNullTime(halted), scanNullTime(waiting)
	r.FailedAt = scanNullTime(failed)
	if headroom.Valid {
		r.LeftHeadroom = &headroom.Float64
	}
	r.UpdatedAt = parseTime(updated)
	return &r, nil
}

// PutSandboxRotation stores a sandbox's rotation state.
func (s *Store) PutSandboxRotation(ctx context.Context, r *SandboxRotation) error {
	var headroom any
	if r.LeftHeadroom != nil {
		headroom = *r.LeftHeadroom
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sandbox_rotation (`+sandboxRotationColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(sandbox_id) DO UPDATE SET setting = excluded.setting, from_profile = excluded.from_profile, to_profile = excluded.to_profile, moved_at = excluded.moved_at,
		move_trigger = excluded.move_trigger, left_headroom = excluded.left_headroom, left_recovery = excluded.left_recovery,
		continues = excluded.continues, halted_at = excluded.halted_at, waiting_until = excluded.waiting_until, waiting_for = excluded.waiting_for,
		last_error = excluded.last_error, failed_at = excluded.failed_at, updated_at = excluded.updated_at`,
		r.SandboxID, r.Setting, r.FromProfile, r.ToProfile, nullTime(r.MovedAt), r.Trigger, headroom, nullTime(r.LeftRecovery), r.Continues,
		nullTime(r.HaltedAt), nullTime(r.WaitingUntil), r.WaitingFor, r.LastError, nullTime(r.FailedAt), formatTime(r.UpdatedAt))
	return wrap(err, "rotation of sandbox "+r.SandboxID)
}

// SandboxRotationNotes lists the sandboxes rotation is waiting for or gave
// up on, for `smith usage`.
func (s *Store) SandboxRotationNotes(ctx context.Context) ([]*SandboxRotation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sandbox_id FROM sandbox_rotation WHERE waiting_until IS NOT NULL OR halted_at IS NOT NULL ORDER BY sandbox_id`)
	if err != nil {
		return nil, wrap(err, "sandbox rotation")
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, wrap(err, "sandbox rotation")
		}
		ids = append(ids, id)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, wrap(err, "sandbox rotation")
	}
	out := make([]*SandboxRotation, 0, len(ids))
	for _, id := range ids {
		r, err := s.GetSandboxRotation(ctx, id)
		if err != nil {
			return nil, err
		}
		if r != nil {
			out = append(out, r)
		}
	}
	return out, nil
}
