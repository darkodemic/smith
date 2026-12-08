package store

import (
	"context"
	"encoding/json"
	"time"
)

// SandboxSetup binds a sandbox to an agent setup (ADR-0025).
type SandboxSetup struct {
	SandboxID string `json:"sandbox_id"`
	Setup     string `json:"setup"`
	// PinnedRevision is empty when the sandbox follows the setup's current
	// revision.
	PinnedRevision  string `json:"pinned_revision,omitempty"`
	AppliedRevision string `json:"applied_revision,omitempty"`
	// HomeConflicts lists home entries the last start left alone because the
	// sandbox has its own file or directory there.
	HomeConflicts []string `json:"home_conflicts,omitempty"`
	// Source says how the setup was chosen: flag, project, repo, default
	// or bind.
	Source    string    `json:"source"`
	UpdatedAt time.Time `json:"updated_at"`
}

// PutSandboxSetup inserts or replaces a sandbox's setup binding.
func (s *Store) PutSandboxSetup(ctx context.Context, b *SandboxSetup) error {
	home, _ := json.Marshal(b.HomeConflicts)
	if b.HomeConflicts == nil {
		home = []byte("[]")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sandbox_setups (sandbox_id, setup, pinned_revision, applied_revision, home_conflicts, source, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(sandbox_id) DO UPDATE SET setup = excluded.setup, pinned_revision = excluded.pinned_revision,
			applied_revision = excluded.applied_revision, home_conflicts = excluded.home_conflicts, source = excluded.source,
			updated_at = excluded.updated_at`,
		b.SandboxID, b.Setup, b.PinnedRevision, b.AppliedRevision, string(home), b.Source, formatTime(b.UpdatedAt))
	return wrap(err, "setup binding of sandbox "+b.SandboxID)
}

// GetSandboxSetup loads a sandbox's setup binding.
func (s *Store) GetSandboxSetup(ctx context.Context, sandboxID string) (*SandboxSetup, error) {
	row := s.db.QueryRowContext(ctx, `SELECT sandbox_id, setup, pinned_revision, applied_revision, home_conflicts, source, updated_at
		FROM sandbox_setups WHERE sandbox_id = ?`, sandboxID)
	b, err := scanSandboxSetup(row.Scan)
	return b, wrap(err, "setup binding of sandbox "+sandboxID)
}

// DeleteSandboxSetup removes a sandbox's setup binding; a missing one is
// not an error.
func (s *Store) DeleteSandboxSetup(ctx context.Context, sandboxID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sandbox_setups WHERE sandbox_id = ?`, sandboxID)
	return wrap(err, "setup binding of sandbox "+sandboxID)
}

// SandboxSetupsOf lists the bindings of one setup.
func (s *Store) SandboxSetupsOf(ctx context.Context, setup string) ([]*SandboxSetup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sandbox_id, setup, pinned_revision, applied_revision, home_conflicts, source, updated_at
		FROM sandbox_setups WHERE setup = ? ORDER BY sandbox_id`, setup)
	if err != nil {
		return nil, wrap(err, "setup bindings")
	}
	defer func() { _ = rows.Close() }()
	var out []*SandboxSetup
	for rows.Next() {
		b, err := scanSandboxSetup(rows.Scan)
		if err != nil {
			return nil, wrap(err, "setup bindings")
		}
		out = append(out, b)
	}
	return out, wrap(rows.Err(), "setup bindings")
}

func scanSandboxSetup(scan func(...any) error) (*SandboxSetup, error) {
	var b SandboxSetup
	var home, updated string
	if err := scan(&b.SandboxID, &b.Setup, &b.PinnedRevision, &b.AppliedRevision, &home, &b.Source, &updated); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(home), &b.HomeConflicts)
	b.UpdatedAt = parseTime(updated)
	return &b, nil
}
