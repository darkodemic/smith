package store

import (
	"context"
	"encoding/json"
	"time"
)

// Repository records (ADR-0015 Decision 1, milestone M10b): the ordered list
// a project carries and what a sandbox's workspace init did with each
// repository of its policy. URLs here never carry credentials.

// ProjectRepo is one repository of a project, in operator order.
type ProjectRepo struct {
	ProjectID string `json:"-"`
	Position  int    `json:"position"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Ref       string `json:"ref,omitempty"`
	Primary   bool   `json:"primary"`
}

// SandboxRepo is the recorded state of one repository of a sandbox.
type SandboxRepo struct {
	SandboxID string    `json:"-"`
	Position  int       `json:"position"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Ref       string    `json:"ref,omitempty"`
	Primary   bool      `json:"primary"`
	Status    string    `json:"status"`
	Reason    string    `json:"reason,omitempty"`
	Warnings  []string  `json:"warnings,omitempty"`
	Head      string    `json:"head,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Sandbox repository statuses.
const (
	RepoStatusPending = "pending"
	RepoStatusCloned  = "cloned"
	RepoStatusExists  = "exists"
	RepoStatusFailed  = "failed"
)

// SetProjectRepos replaces the repository list of a project in one
// transaction. Positions are assigned from the slice order.
func (s *Store) SetProjectRepos(ctx context.Context, projectID string, repos []ProjectRepo) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, "project repos")
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_repos WHERE project_id = ?`, projectID); err != nil {
		return wrap(err, "project repos")
	}
	for i, r := range repos {
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_repos (project_id, position, name, url, ref, is_primary) VALUES (?, ?, ?, ?, ?, ?)`,
			projectID, i, r.Name, r.URL, r.Ref, boolInt(r.Primary)); err != nil {
			return wrap(err, "project repo "+r.Name)
		}
	}
	return wrap(tx.Commit(), "project repos")
}

// ProjectRepos lists the repositories of a project in operator order.
func (s *Store) ProjectRepos(ctx context.Context, projectID string) ([]ProjectRepo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT project_id, position, name, url, ref, is_primary FROM project_repos WHERE project_id = ? ORDER BY position`, projectID)
	if err != nil {
		return nil, wrap(err, "project repos")
	}
	defer func() { _ = rows.Close() }()
	var out []ProjectRepo
	for rows.Next() {
		var r ProjectRepo
		var primary int
		if err := rows.Scan(&r.ProjectID, &r.Position, &r.Name, &r.URL, &r.Ref, &primary); err != nil {
			return nil, wrap(err, "project repos")
		}
		r.Primary = primary != 0
		out = append(out, r)
	}
	return out, wrap(rows.Err(), "project repos")
}

// SetSandboxRepos replaces the repository rows of a sandbox, keeping the
// recorded status of a repository that is still in the list (a policy is
// fixed at create time, so in practice this seeds every row as pending).
func (s *Store) SetSandboxRepos(ctx context.Context, sandboxID string, repos []SandboxRepo, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, "sandbox repos")
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM sandbox_repos WHERE sandbox_id = ?`, sandboxID); err != nil {
		return wrap(err, "sandbox repos")
	}
	for i, r := range repos {
		status := r.Status
		if status == "" {
			status = RepoStatusPending
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO sandbox_repos (sandbox_id, position, name, url, ref, is_primary, status, reason, warnings, head, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sandboxID, i, r.Name, r.URL, r.Ref, boolInt(r.Primary), status, r.Reason, warningsJSON(r.Warnings), r.Head, formatTime(at)); err != nil {
			return wrap(err, "sandbox repo "+r.Name)
		}
	}
	return wrap(tx.Commit(), "sandbox repos")
}

// UpdateSandboxRepoStatus records the outcome of a workspace init for one
// repository. A repository the sandbox does not carry is not_found.
func (s *Store) UpdateSandboxRepoStatus(ctx context.Context, sandboxID, name, status, reason string, warnings []string, head string, at time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sandbox_repos SET status = ?, reason = ?, warnings = ?, head = ?, updated_at = ? WHERE sandbox_id = ? AND name = ?`,
		status, reason, warningsJSON(warnings), head, formatTime(at), sandboxID, name)
	if err != nil {
		return wrap(err, "sandbox repo "+name)
	}
	return requireRows(res, "sandbox repo "+name)
}

// SandboxRepos lists the repositories of a sandbox in policy order.
func (s *Store) SandboxRepos(ctx context.Context, sandboxID string) ([]SandboxRepo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sandbox_id, position, name, url, ref, is_primary, status, reason, warnings, head, updated_at FROM sandbox_repos WHERE sandbox_id = ? ORDER BY position`, sandboxID)
	if err != nil {
		return nil, wrap(err, "sandbox repos")
	}
	defer func() { _ = rows.Close() }()
	var out []SandboxRepo
	for rows.Next() {
		var r SandboxRepo
		var primary int
		var warnings, updated string
		if err := rows.Scan(&r.SandboxID, &r.Position, &r.Name, &r.URL, &r.Ref, &primary, &r.Status, &r.Reason, &warnings, &r.Head, &updated); err != nil {
			return nil, wrap(err, "sandbox repos")
		}
		r.Primary = primary != 0
		r.UpdatedAt = parseTime(updated)
		_ = json.Unmarshal([]byte(warnings), &r.Warnings)
		out = append(out, r)
	}
	return out, wrap(rows.Err(), "sandbox repos")
}

func warningsJSON(w []string) string {
	if len(w) == 0 {
		return "[]"
	}
	b, err := json.Marshal(w)
	if err != nil {
		return "[]"
	}
	return string(b)
}
