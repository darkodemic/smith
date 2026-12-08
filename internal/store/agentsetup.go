package store

import (
	"context"
	"database/sql"
	"time"
)

// Agent setup records (ADR-0025). Content bytes live in the
// content-addressed blob directory of the state dir, never in these rows.

// AgentSetup is one named setup and the revision sandboxes currently get.
type AgentSetup struct {
	Name            string    `json:"name"`
	Owner           string    `json:"owner"`
	Origin          string    `json:"origin"`
	Mode            string    `json:"mode"`
	CurrentRevision string    `json:"current_revision,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// AgentSetupRevision is one immutable published version of a setup.
type AgentSetupRevision struct {
	ID        string    `json:"id"`
	Setup     string    `json:"setup"`
	Manifest  string    `json:"-"`
	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
	CreatedAt time.Time `json:"created_at"`
}

// GlobalSetupScope is the scope of the host-wide default setup.
const GlobalSetupScope = "global"

// PutAgentSetup inserts a setup or updates its mode, origin and current
// revision. The owner of an existing setup never changes here.
func (s *Store) PutAgentSetup(ctx context.Context, a *AgentSetup) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_setups (name, owner, origin, mode, current_revision, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET origin = excluded.origin, mode = excluded.mode,
			current_revision = excluded.current_revision, updated_at = excluded.updated_at`,
		a.Name, a.Owner, a.Origin, a.Mode, a.CurrentRevision, formatTime(a.CreatedAt), formatTime(a.UpdatedAt))
	return wrap(err, "setup "+a.Name)
}

// GetAgentSetup loads a setup.
func (s *Store) GetAgentSetup(ctx context.Context, name string) (*AgentSetup, error) {
	row := s.db.QueryRowContext(ctx, `SELECT name, owner, origin, mode, current_revision, created_at, updated_at FROM agent_setups WHERE name = ?`, name)
	a, err := scanAgentSetup(row.Scan)
	return a, wrap(err, "setup "+name)
}

// ListAgentSetups lists setups by name.
func (s *Store) ListAgentSetups(ctx context.Context) ([]*AgentSetup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, owner, origin, mode, current_revision, created_at, updated_at FROM agent_setups ORDER BY name`)
	if err != nil {
		return nil, wrap(err, "setups")
	}
	defer func() { _ = rows.Close() }()
	var out []*AgentSetup
	for rows.Next() {
		a, err := scanAgentSetup(rows.Scan)
		if err != nil {
			return nil, wrap(err, "setups")
		}
		out = append(out, a)
	}
	return out, wrap(rows.Err(), "setups")
}

// DeleteAgentSetup removes a setup, its revisions and a default that names
// it.
func (s *Store) DeleteAgentSetup(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM agent_setups WHERE name = ?`, name)
	if err != nil {
		return wrap(err, "setup "+name)
	}
	return requireRows(res, "setup "+name)
}

func scanAgentSetup(scan func(...any) error) (*AgentSetup, error) {
	var a AgentSetup
	var created, updated string
	if err := scan(&a.Name, &a.Owner, &a.Origin, &a.Mode, &a.CurrentRevision, &created, &updated); err != nil {
		return nil, err
	}
	a.CreatedAt, a.UpdatedAt = parseTime(created), parseTime(updated)
	return &a, nil
}

// PutAgentSetupRevision records a revision; an existing ID is kept as is,
// because equal IDs mean equal content.
func (s *Store) PutAgentSetupRevision(ctx context.Context, r *AgentSetupRevision) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_setup_revisions (id, setup, manifest, files, bytes, created_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
		r.ID, r.Setup, r.Manifest, r.Files, r.Bytes, formatTime(r.CreatedAt))
	return wrap(err, "setup revision "+r.ID)
}

// GetAgentSetupRevision loads a revision with its manifest.
func (s *Store) GetAgentSetupRevision(ctx context.Context, id string) (*AgentSetupRevision, error) {
	var r AgentSetupRevision
	var created string
	err := s.db.QueryRowContext(ctx, `SELECT id, setup, manifest, files, bytes, created_at FROM agent_setup_revisions WHERE id = ?`, id).
		Scan(&r.ID, &r.Setup, &r.Manifest, &r.Files, &r.Bytes, &created)
	if err != nil {
		return nil, wrap(err, "setup revision "+id)
	}
	r.CreatedAt = parseTime(created)
	return &r, nil
}

// ListAgentSetupRevisions lists a setup's revisions, newest first, without
// their manifests.
func (s *Store) ListAgentSetupRevisions(ctx context.Context, setup string) ([]*AgentSetupRevision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, setup, files, bytes, created_at FROM agent_setup_revisions WHERE setup = ? ORDER BY created_at DESC, id`, setup)
	if err != nil {
		return nil, wrap(err, "setup revisions")
	}
	defer func() { _ = rows.Close() }()
	var out []*AgentSetupRevision
	for rows.Next() {
		var r AgentSetupRevision
		var created string
		if err := rows.Scan(&r.ID, &r.Setup, &r.Files, &r.Bytes, &created); err != nil {
			return nil, wrap(err, "setup revisions")
		}
		r.CreatedAt = parseTime(created)
		out = append(out, &r)
	}
	return out, wrap(rows.Err(), "setup revisions")
}

// SetAgentSetupDefault sets (or with an empty setup clears) the default
// setup of a scope.
func (s *Store) SetAgentSetupDefault(ctx context.Context, scope, setup string, at time.Time) error {
	if setup == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM agent_setup_defaults WHERE scope = ?`, scope)
		return wrap(err, "default setup")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_setup_defaults (scope, setup, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(scope) DO UPDATE SET setup = excluded.setup, updated_at = excluded.updated_at`, scope, setup, formatTime(at))
	return wrap(err, "default setup")
}

// AgentSetupDefault returns the default setup of a scope, "" when none.
func (s *Store) AgentSetupDefault(ctx context.Context, scope string) (string, error) {
	var name string
	err := s.db.QueryRowContext(ctx, `SELECT setup FROM agent_setup_defaults WHERE scope = ?`, scope).Scan(&name)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return name, wrap(err, "default setup")
}

// DeleteAgentSetupRevision removes one revision; its content stays in the
// blob store until a sweep finds no revision that names it.
func (s *Store) DeleteAgentSetupRevision(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM agent_setup_revisions WHERE id = ?`, id)
	if err != nil {
		return wrap(err, "setup revision "+id)
	}
	return requireRows(res, "setup revision "+id)
}
