package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// Auth domain records (pre-v1 auth handover chapter 6, ADR-0011). Secret
// bytes never enter these rows: profiles carry only an opaque SecretRef and
// the generation that is expected to exist in the SecretStore.

// Route is an approved inference destination: protocol, exact base URL and
// the model map an agent may address through it.
type Route struct {
	ID string `json:"id"`
	// ProfileID is the gateway profile the route belongs to (ADR-0032 D1);
	// a profile has at most one route per protocol.
	ProfileID        string            `json:"profile_id,omitempty"`
	Protocol         string            `json:"protocol"`
	BaseURL          string            `json:"base_url"`
	Transport        string            `json:"transport"`
	UpstreamDeclared string            `json:"upstream_declared,omitempty"`
	TrustDomain      string            `json:"trust_domain,omitempty"`
	Models           map[string]string `json:"models,omitempty"`
	// DisableExperimentalBetas makes a launch through the route set
	// CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1 (T-0027).
	DisableExperimentalBetas bool      `json:"disable_experimental_betas,omitempty"`
	CreatedAt                time.Time `json:"created_at"`
	UpdatedAt                time.Time `json:"updated_at"`
}

// AuthProfile is the identity and kind of access, never the credential.
type AuthProfile struct {
	ID               string     `json:"id"`
	Alias            string     `json:"alias"`
	Type             string     `json:"type"`
	AccountLabel     string     `json:"account_label,omitempty"`
	IdentityStatus   string     `json:"identity_status"`
	IdentitySource   string     `json:"identity_source,omitempty"`
	IdentityAt       *time.Time `json:"identity_at,omitempty"`
	SecretRef        string     `json:"-"`
	SecretGeneration int        `json:"secret_generation"`
	MetadataRevision int        `json:"metadata_revision"`
	Enabled          bool       `json:"enabled"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	RemovedAt        *time.Time `json:"removed_at,omitempty"`
	// Credential is the form of a claude-subscription credential, login or
	// setup-token (ADR-0026 D1); empty for other types.
	Credential string `json:"credential,omitempty"`
}

// Project is the trusted host-side project record (ADR-0012).
type Project struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	TrustDomain          string `json:"trust_domain,omitempty"`
	PolicyRevision       int    `json:"policy_revision"`
	ApprovedConfigDigest string `json:"approved_config_digest,omitempty"`
	ApprovedConfig       string `json:"-"`
	// RequiresWorkflows declares that the project's git token must carry
	// the Workflows permission (ADR-0015 Decision 2).
	RequiresWorkflows bool `json:"requires_workflows,omitempty"`
	// Defaults are the operator's defaults for new sandboxes of the project
	// (ADR-0018 D2); sandbox.create fills the fields a request leaves empty.
	Defaults  ProjectDefaults `json:"defaults"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// ProjectDefaults are per-project create defaults (ADR-0018 D2). Empty
// fields mean "no project default": the configuration and then the agent's
// own default apply.
type ProjectDefaults struct {
	Agent  string `json:"agent,omitempty"`
	Model  string `json:"model,omitempty"`
	Egress string `json:"egress,omitempty"`
	// Profile is the trust profile new sandboxes of the project get, in its
	// canonical spelling (ADR-0037 D8); empty follows the configuration.
	Profile string `json:"profile,omitempty"`
	// Setup is the agent setup new sandboxes of the project get (ADR-0025 D8).
	Setup string `json:"setup,omitempty"`
	// Terminal is the terminal provider new interactive sandboxes of the
	// project get (ADR-0038 D3); empty follows the configuration.
	Terminal string `json:"terminal,omitempty"`
	// MemoryMax is in bytes; zero means no project default.
	MemoryMax int64 `json:"memory_max,omitempty"`
}

// IsZero reports whether no default is set.
func (d ProjectDefaults) IsZero() bool { return d == ProjectDefaults{} }

// ProjectGrant allows one profile for one agent within a project, pinned to
// the profile metadata revision that was approved.
type ProjectGrant struct {
	ProjectID       string    `json:"project_id"`
	Agent           string    `json:"agent"`
	ProfileID       string    `json:"profile_id"`
	ProfileRevision int       `json:"profile_revision"`
	Default         bool      `json:"default"`
	CreatedAt       time.Time `json:"created_at"`
}

// SandboxAuthBinding is the resolved profile of a sandbox's agent.
type SandboxAuthBinding struct {
	SandboxID      string    `json:"sandbox_id"`
	Agent          string    `json:"agent"`
	ProfileID      string    `json:"profile_id"`
	Source         string    `json:"source"`
	PolicyRevision int       `json:"policy_revision"`
	ConfigDigest   string    `json:"config_digest,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// AgentExecution is one managed launch of the primary agent.
type AgentExecution struct {
	ID               string     `json:"id"`
	SandboxID        string     `json:"sandbox_id"`
	NativeID         string     `json:"native_id,omitempty"`
	ProfileID        string     `json:"profile_id,omitempty"`
	ProfileRevision  int        `json:"profile_revision,omitempty"`
	SecretGeneration int        `json:"secret_generation,omitempty"`
	Phase            string     `json:"phase"`
	OperationID      string     `json:"operation_id,omitempty"`
	AuthEvidence     string     `json:"auth_evidence,omitempty"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	EndedAt          *time.Time `json:"ended_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

const routeColumns = `id, profile_id, protocol, base_url, transport, upstream_declared, trust_domain, disable_experimental_betas, created_at, updated_at`

// scanRouteRow reads one route row without its model map.
func scanRouteRow(r rowScanner) (*Route, error) {
	var rt Route
	var profileID sql.NullString
	var created, updated string
	var betas int
	if err := r.Scan(&rt.ID, &profileID, &rt.Protocol, &rt.BaseURL, &rt.Transport, &rt.UpstreamDeclared, &rt.TrustDomain, &betas, &created, &updated); err != nil {
		return nil, err
	}
	rt.ProfileID = profileID.String
	rt.DisableExperimentalBetas = betas != 0
	rt.CreatedAt, rt.UpdatedAt = parseTime(created), parseTime(updated)
	return &rt, nil
}

// loadRouteModels fills the model map of a route.
func (s *Store) loadRouteModels(ctx context.Context, rt *Route) error {
	rows, err := s.db.QueryContext(ctx, `SELECT role, model FROM route_models WHERE route_id = ? ORDER BY role`, rt.ID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	rt.Models = map[string]string{}
	for rows.Next() {
		var role, model string
		if err := rows.Scan(&role, &model); err != nil {
			return err
		}
		rt.Models[role] = model
	}
	return rows.Err()
}

func (s *Store) scanRoute(ctx context.Context, r rowScanner) (*Route, error) {
	rt, err := scanRouteRow(r)
	if err != nil {
		return nil, err
	}
	if err := s.loadRouteModels(ctx, rt); err != nil {
		return nil, err
	}
	return rt, nil
}

// RoutesOf lists the routes of a profile, one per protocol, in protocol
// order (ADR-0032 D1).
func (s *Store) RoutesOf(ctx context.Context, profileID string) ([]*Route, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+routeColumns+` FROM routes WHERE profile_id = ? ORDER BY protocol`, profileID)
	if err != nil {
		return nil, wrap(err, "routes of profile "+profileID)
	}
	var out []*Route
	for rows.Next() {
		rt, err := scanRouteRow(rows)
		if err != nil {
			_ = rows.Close()
			return nil, wrap(err, "routes of profile "+profileID)
		}
		out = append(out, rt)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, wrap(err, "routes of profile "+profileID)
	}
	_ = rows.Close()
	for _, rt := range out {
		if err := s.loadRouteModels(ctx, rt); err != nil {
			return nil, wrap(err, "route models "+rt.ID)
		}
	}
	return out, nil
}

// RouteOf loads the route of a profile for one protocol; a profile without
// one is not found.
func (s *Store) RouteOf(ctx context.Context, profileID, protocol string) (*Route, error) {
	rt, err := s.scanRoute(ctx, s.db.QueryRowContext(ctx, `SELECT `+routeColumns+` FROM routes WHERE profile_id = ? AND protocol = ?`, profileID, protocol))
	if err != nil {
		return nil, wrap(err, protocol+" route of profile "+profileID)
	}
	return rt, nil
}

// DeleteRoute removes a route with its model map.
func (s *Store) DeleteRoute(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, "route "+id)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM route_models WHERE route_id = ?`, id); err != nil {
		return wrap(err, "route models "+id)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM routes WHERE id = ?`, id)
	if err != nil {
		return wrap(err, "route "+id)
	}
	if err := requireRows(res, "route "+id); err != nil {
		return err
	}
	return wrap(tx.Commit(), "route "+id)
}

// CreateRoute inserts a route with its model map.
func (s *Store) CreateRoute(ctx context.Context, rt *Route) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, "route "+rt.ID)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO routes (`+routeColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rt.ID, nullString(rt.ProfileID), rt.Protocol, rt.BaseURL, rt.Transport, rt.UpstreamDeclared, rt.TrustDomain, boolInt(rt.DisableExperimentalBetas), formatTime(rt.CreatedAt), formatTime(rt.UpdatedAt)); err != nil {
		return wrap(err, "route "+rt.ID)
	}
	for role, model := range rt.Models {
		if _, err := tx.ExecContext(ctx, `INSERT INTO route_models (route_id, role, model) VALUES (?, ?, ?)`, rt.ID, role, model); err != nil {
			return wrap(err, "route model "+role)
		}
	}
	return wrap(tx.Commit(), "route "+rt.ID)
}

// GetRoute loads a route with its models.
func (s *Store) GetRoute(ctx context.Context, id string) (*Route, error) {
	rt, err := s.scanRoute(ctx, s.db.QueryRowContext(ctx, `SELECT `+routeColumns+` FROM routes WHERE id = ?`, id))
	if err != nil {
		return nil, wrap(err, "route "+id)
	}
	return rt, nil
}

// UpdateRoute replaces the route metadata and model map.
func (s *Store) UpdateRoute(ctx context.Context, rt *Route) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, "route "+rt.ID)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE routes SET protocol = ?, base_url = ?, transport = ?, upstream_declared = ?, trust_domain = ?, disable_experimental_betas = ?, updated_at = ? WHERE id = ?`,
		rt.Protocol, rt.BaseURL, rt.Transport, rt.UpstreamDeclared, rt.TrustDomain, boolInt(rt.DisableExperimentalBetas), formatTime(rt.UpdatedAt), rt.ID)
	if err != nil {
		return wrap(err, "route "+rt.ID)
	}
	if err := requireRows(res, "route "+rt.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM route_models WHERE route_id = ?`, rt.ID); err != nil {
		return wrap(err, "route models "+rt.ID)
	}
	for role, model := range rt.Models {
		if _, err := tx.ExecContext(ctx, `INSERT INTO route_models (route_id, role, model) VALUES (?, ?, ?)`, rt.ID, role, model); err != nil {
			return wrap(err, "route model "+role)
		}
	}
	return wrap(tx.Commit(), "route "+rt.ID)
}

const authProfileColumns = `id, alias, type, account_label, identity_status, identity_source, identity_at,
	secret_ref, secret_generation, metadata_revision, enabled, created_at, updated_at, removed_at, credential`

func scanAuthProfile(r rowScanner) (*AuthProfile, error) {
	var p AuthProfile
	var identityAt, removedAt sql.NullString
	var enabled int
	var created, updated string
	if err := r.Scan(&p.ID, &p.Alias, &p.Type, &p.AccountLabel, &p.IdentityStatus, &p.IdentitySource, &identityAt,
		&p.SecretRef, &p.SecretGeneration, &p.MetadataRevision, &enabled, &created, &updated, &removedAt, &p.Credential); err != nil {
		return nil, err
	}
	p.IdentityAt = scanNullTime(identityAt)
	p.RemovedAt = scanNullTime(removedAt)
	p.Enabled = enabled != 0
	p.CreatedAt, p.UpdatedAt = parseTime(created), parseTime(updated)
	return &p, nil
}

// execer is what a profile write needs: the database or a transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// CreateAuthProfile inserts a profile. A live profile with the same alias is
// a conflict.
func (s *Store) CreateAuthProfile(ctx context.Context, p *AuthProfile) error {
	return createAuthProfile(ctx, s.db, p)
}

func createAuthProfile(ctx context.Context, db execer, p *AuthProfile) error {
	_, err := db.ExecContext(ctx, `INSERT INTO auth_profiles (`+authProfileColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Alias, p.Type, p.AccountLabel, p.IdentityStatus, p.IdentitySource, nullTime(p.IdentityAt),
		p.SecretRef, p.SecretGeneration, p.MetadataRevision, boolInt(p.Enabled), formatTime(p.CreatedAt), formatTime(p.UpdatedAt), nullTime(p.RemovedAt), p.Credential)
	return wrap(err, "auth profile "+p.Alias)
}

// GetAuthProfile loads a profile by stable id, including tombstones.
func (s *Store) GetAuthProfile(ctx context.Context, id string) (*AuthProfile, error) {
	p, err := scanAuthProfile(s.db.QueryRowContext(ctx, `SELECT `+authProfileColumns+` FROM auth_profiles WHERE id = ?`, id))
	if err != nil {
		return nil, wrap(err, "auth profile "+id)
	}
	return p, nil
}

// GetAuthProfileByAlias loads the live profile with the alias.
func (s *Store) GetAuthProfileByAlias(ctx context.Context, alias string) (*AuthProfile, error) {
	p, err := scanAuthProfile(s.db.QueryRowContext(ctx, `SELECT `+authProfileColumns+` FROM auth_profiles WHERE alias = ? AND removed_at IS NULL`, alias))
	if err != nil {
		return nil, wrap(err, "auth profile "+alias)
	}
	return p, nil
}

// ListAuthProfiles lists live profiles, or every profile with tombstones.
func (s *Store) ListAuthProfiles(ctx context.Context, includeRemoved bool) ([]*AuthProfile, error) {
	q := `SELECT ` + authProfileColumns + ` FROM auth_profiles`
	if !includeRemoved {
		q += ` WHERE removed_at IS NULL`
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY alias, created_at`)
	if err != nil {
		return nil, wrap(err, "auth profiles")
	}
	defer func() { _ = rows.Close() }()
	var out []*AuthProfile
	for rows.Next() {
		p, err := scanAuthProfile(rows)
		if err != nil {
			return nil, wrap(err, "auth profiles")
		}
		out = append(out, p)
	}
	return out, wrap(rows.Err(), "auth profiles")
}

// UpdateAuthProfile stores the mutable fields of a profile.
// DeleteAuthProfile removes a profile row outright. It exists for the
// creation path alone: a profile whose forge metadata could not be written
// must not stay as a row that no view can render, because `auth list`
// would then fail for every profile. Established profiles are retired with
// RemovedAt, never deleted.
func (s *Store) DeleteAuthProfile(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, "deleting auth profile")
	}
	defer func() { _ = tx.Rollback() }()
	// The profile row goes first: a row migrated from before 0027 may
	// still point at its route through the old route_id column.
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_profiles WHERE id = ?`, id); err != nil {
		return wrap(err, "deleting auth profile")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM route_models WHERE route_id IN (SELECT id FROM routes WHERE profile_id = ?)`, id); err != nil {
		return wrap(err, "deleting auth profile routes")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM routes WHERE profile_id = ?`, id); err != nil {
		return wrap(err, "deleting auth profile routes")
	}
	return wrap(tx.Commit(), "deleting auth profile")
}

func (s *Store) UpdateAuthProfile(ctx context.Context, p *AuthProfile) error {
	return updateAuthProfile(ctx, s.db, p)
}

func updateAuthProfile(ctx context.Context, db execer, p *AuthProfile) error {
	res, err := db.ExecContext(ctx, `UPDATE auth_profiles SET alias = ?, account_label = ?, identity_status = ?, identity_source = ?, identity_at = ?,
		secret_generation = ?, metadata_revision = ?, enabled = ?, updated_at = ?, removed_at = ? WHERE id = ?`,
		p.Alias, p.AccountLabel, p.IdentityStatus, p.IdentitySource, nullTime(p.IdentityAt), p.SecretGeneration,
		p.MetadataRevision, boolInt(p.Enabled), formatTime(p.UpdatedAt), nullTime(p.RemovedAt), p.ID)
	if err != nil {
		return wrap(err, "auth profile "+p.Alias)
	}
	return requireRows(res, "auth profile "+p.Alias)
}

// SetAuthDefault records the default profile of an agent.
func (s *Store) SetAuthDefault(ctx context.Context, agent, profileID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO auth_defaults (agent, profile_id, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(agent) DO UPDATE SET profile_id = excluded.profile_id, updated_at = excluded.updated_at`, agent, profileID, formatTime(at))
	return wrap(err, "auth default "+agent)
}

// ClearAuthDefault removes the default of an agent; missing is fine.
func (s *Store) ClearAuthDefault(ctx context.Context, agent string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM auth_defaults WHERE agent = ?`, agent)
	return wrap(err, "auth default "+agent)
}

// AuthDefaults returns agent -> profile id.
func (s *Store) AuthDefaults(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT agent, profile_id FROM auth_defaults`)
	if err != nil {
		return nil, wrap(err, "auth defaults")
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var agent, id string
		if err := rows.Scan(&agent, &id); err != nil {
			return nil, wrap(err, "auth defaults")
		}
		out[agent] = id
	}
	return out, wrap(rows.Err(), "auth defaults")
}

const projectColumns = `id, name, trust_domain, policy_revision, approved_config_digest, approved_config, requires_workflows, create_defaults, created_at, updated_at`

func scanProject(r rowScanner) (*Project, error) {
	var p Project
	var created, updated, defaults string
	var requiresWorkflows int
	if err := r.Scan(&p.ID, &p.Name, &p.TrustDomain, &p.PolicyRevision, &p.ApprovedConfigDigest, &p.ApprovedConfig, &requiresWorkflows, &defaults, &created, &updated); err != nil {
		return nil, err
	}
	p.RequiresWorkflows = requiresWorkflows != 0
	if defaults != "" {
		if err := json.Unmarshal([]byte(defaults), &p.Defaults); err != nil {
			return nil, ops.Wrap(ops.CategoryInternal, err, "project "+p.Name+" has unreadable create defaults")
		}
	}
	p.CreatedAt, p.UpdatedAt = parseTime(created), parseTime(updated)
	return &p, nil
}

// defaultsJSON renders the create defaults column; an empty set is `{}`.
func defaultsJSON(d ProjectDefaults) string {
	b, err := json.Marshal(d)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// CreateProject inserts a trusted project.
func (s *Store) CreateProject(ctx context.Context, p *Project) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO projects (`+projectColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.TrustDomain, p.PolicyRevision, p.ApprovedConfigDigest, p.ApprovedConfig, boolInt(p.RequiresWorkflows), defaultsJSON(p.Defaults), formatTime(p.CreatedAt), formatTime(p.UpdatedAt))
	return wrap(err, "project "+p.Name)
}

// GetProject loads a project by id.
func (s *Store) GetProject(ctx context.Context, id string) (*Project, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects WHERE id = ?`, id))
	if err != nil {
		return nil, wrap(err, "project "+id)
	}
	return p, nil
}

// GetProjectByName loads a project by name.
func (s *Store) GetProjectByName(ctx context.Context, name string) (*Project, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects WHERE name = ?`, name))
	if err != nil {
		return nil, wrap(err, "project "+name)
	}
	return p, nil
}

// ListProjects lists projects by name.
func (s *Store) ListProjects(ctx context.Context) ([]*Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+projectColumns+` FROM projects ORDER BY name`)
	if err != nil {
		return nil, wrap(err, "projects")
	}
	defer func() { _ = rows.Close() }()
	var out []*Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, wrap(err, "projects")
		}
		out = append(out, p)
	}
	return out, wrap(rows.Err(), "projects")
}

// UpdateProject stores the mutable project fields.
func (s *Store) UpdateProject(ctx context.Context, p *Project) error {
	res, err := s.db.ExecContext(ctx, `UPDATE projects SET trust_domain = ?, policy_revision = ?, approved_config_digest = ?, approved_config = ?, requires_workflows = ?, create_defaults = ?, updated_at = ? WHERE id = ?`,
		p.TrustDomain, p.PolicyRevision, p.ApprovedConfigDigest, p.ApprovedConfig, boolInt(p.RequiresWorkflows), defaultsJSON(p.Defaults), formatTime(p.UpdatedAt), p.ID)
	if err != nil {
		return wrap(err, "project "+p.Name)
	}
	return requireRows(res, "project "+p.Name)
}

// PutProjectGrant inserts or updates a grant.
func (s *Store) PutProjectGrant(ctx context.Context, g *ProjectGrant) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO project_grants (project_id, agent, profile_id, profile_revision, is_default, created_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id, agent, profile_id) DO UPDATE SET profile_revision = excluded.profile_revision, is_default = excluded.is_default`,
		g.ProjectID, g.Agent, g.ProfileID, g.ProfileRevision, boolInt(g.Default), formatTime(g.CreatedAt))
	return wrap(err, "project grant")
}

// ClearProjectDefault unsets the default flag of every grant of an agent.
func (s *Store) ClearProjectDefault(ctx context.Context, projectID, agent string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE project_grants SET is_default = 0 WHERE project_id = ? AND agent = ?`, projectID, agent)
	return wrap(err, "project grants")
}

// DeleteProjectGrant removes one grant.
func (s *Store) DeleteProjectGrant(ctx context.Context, projectID, agent, profileID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM project_grants WHERE project_id = ? AND agent = ? AND profile_id = ?`, projectID, agent, profileID)
	if err != nil {
		return wrap(err, "project grant")
	}
	return requireRows(res, "project grant")
}

// ProjectGrants lists the grants of a project.
func (s *Store) ProjectGrants(ctx context.Context, projectID string) ([]*ProjectGrant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT project_id, agent, profile_id, profile_revision, is_default, created_at FROM project_grants WHERE project_id = ? ORDER BY agent, created_at`, projectID)
	if err != nil {
		return nil, wrap(err, "project grants")
	}
	defer func() { _ = rows.Close() }()
	var out []*ProjectGrant
	for rows.Next() {
		var g ProjectGrant
		var def int
		var created string
		if err := rows.Scan(&g.ProjectID, &g.Agent, &g.ProfileID, &g.ProfileRevision, &def, &created); err != nil {
			return nil, wrap(err, "project grants")
		}
		g.Default = def != 0
		g.CreatedAt = parseTime(created)
		out = append(out, &g)
	}
	return out, wrap(rows.Err(), "project grants")
}

// GrantsForProfile counts the projects that grant a profile.
func (s *Store) GrantsForProfile(ctx context.Context, profileID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_grants WHERE profile_id = ?`, profileID).Scan(&n)
	return n, wrap(err, "project grants")
}

// PutSandboxAuthBinding stores the binding of a sandbox.
func (s *Store) PutSandboxAuthBinding(ctx context.Context, b *SandboxAuthBinding) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sandbox_auth_bindings (sandbox_id, agent, profile_id, source, policy_revision, config_digest, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(sandbox_id) DO UPDATE SET agent = excluded.agent, profile_id = excluded.profile_id, source = excluded.source,
		policy_revision = excluded.policy_revision, config_digest = excluded.config_digest, updated_at = excluded.updated_at`,
		b.SandboxID, b.Agent, b.ProfileID, b.Source, b.PolicyRevision, b.ConfigDigest, formatTime(b.UpdatedAt))
	return wrap(err, "sandbox auth binding")
}

// GetSandboxAuthBinding loads a binding; not_found when absent.
func (s *Store) GetSandboxAuthBinding(ctx context.Context, sandboxID string) (*SandboxAuthBinding, error) {
	var b SandboxAuthBinding
	var updated string
	err := s.db.QueryRowContext(ctx, `SELECT sandbox_id, agent, profile_id, source, policy_revision, config_digest, updated_at FROM sandbox_auth_bindings WHERE sandbox_id = ?`, sandboxID).
		Scan(&b.SandboxID, &b.Agent, &b.ProfileID, &b.Source, &b.PolicyRevision, &b.ConfigDigest, &updated)
	if err != nil {
		return nil, wrap(err, "sandbox auth binding "+sandboxID)
	}
	b.UpdatedAt = parseTime(updated)
	return &b, nil
}

// DeleteSandboxAuthBinding removes a binding; missing is fine.
func (s *Store) DeleteSandboxAuthBinding(ctx context.Context, sandboxID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sandbox_auth_bindings WHERE sandbox_id = ?`, sandboxID)
	return wrap(err, "sandbox auth binding "+sandboxID)
}

// SandboxesBoundToProfile lists sandbox ids bound to a profile.
func (s *Store) SandboxesBoundToProfile(ctx context.Context, profileID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sandbox_id FROM sandbox_auth_bindings WHERE profile_id = ? ORDER BY sandbox_id`, profileID)
	if err != nil {
		return nil, wrap(err, "sandbox auth bindings")
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrap(err, "sandbox auth bindings")
		}
		out = append(out, id)
	}
	return out, wrap(rows.Err(), "sandbox auth bindings")
}

const executionColumns = `id, sandbox_id, native_id, profile_id, profile_revision, secret_generation, phase, operation_id, auth_evidence, started_at, ended_at, created_at, updated_at`

func scanExecution(r rowScanner) (*AgentExecution, error) {
	var e AgentExecution
	var started, ended sql.NullString
	var created, updated string
	if err := r.Scan(&e.ID, &e.SandboxID, &e.NativeID, &e.ProfileID, &e.ProfileRevision, &e.SecretGeneration, &e.Phase, &e.OperationID, &e.AuthEvidence, &started, &ended, &created, &updated); err != nil {
		return nil, err
	}
	e.StartedAt, e.EndedAt = scanNullTime(started), scanNullTime(ended)
	e.CreatedAt, e.UpdatedAt = parseTime(created), parseTime(updated)
	return &e, nil
}

// CreateAgentExecution inserts an execution record.
func (s *Store) CreateAgentExecution(ctx context.Context, e *AgentExecution) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_executions (`+executionColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.SandboxID, e.NativeID, e.ProfileID, e.ProfileRevision, e.SecretGeneration, e.Phase, e.OperationID, e.AuthEvidence,
		nullTime(e.StartedAt), nullTime(e.EndedAt), formatTime(e.CreatedAt), formatTime(e.UpdatedAt))
	return wrap(err, "agent execution "+e.ID)
}

// UpdateAgentExecution stores phase, evidence and timestamps.
func (s *Store) UpdateAgentExecution(ctx context.Context, e *AgentExecution) error {
	res, err := s.db.ExecContext(ctx, `UPDATE agent_executions SET native_id = ?, phase = ?, auth_evidence = ?, started_at = ?, ended_at = ?, updated_at = ? WHERE id = ?`,
		e.NativeID, e.Phase, e.AuthEvidence, nullTime(e.StartedAt), nullTime(e.EndedAt), formatTime(e.UpdatedAt), e.ID)
	if err != nil {
		return wrap(err, "agent execution "+e.ID)
	}
	return requireRows(res, "agent execution "+e.ID)
}

// LatestAgentExecution returns the newest execution of a sandbox, or nil.
func (s *Store) LatestAgentExecution(ctx context.Context, sandboxID string) (*AgentExecution, error) {
	e, err := scanExecution(s.db.QueryRowContext(ctx, `SELECT `+executionColumns+` FROM agent_executions WHERE sandbox_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, sandboxID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrap(err, "agent execution")
	}
	return e, nil
}

// ExecutionsForProfileGeneration lists active executions launched with a
// given profile and secret generation, for rotate and disable warnings.
// ActiveExecutionsOfProfile lists the agent executions of any credential
// kind that still run with the profile: what a revoked grant leaves in
// place until the agents are resumed or switched.
func (s *Store) ActiveExecutionsOfProfile(ctx context.Context, profileID string) ([]*AgentExecution, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+executionColumns+` FROM agent_executions WHERE profile_id = ? AND ended_at IS NULL AND phase NOT IN ('FAILED', 'ENDED') ORDER BY created_at`, profileID)
	if err != nil {
		return nil, wrap(err, "agent executions")
	}
	defer func() { _ = rows.Close() }()
	var out []*AgentExecution
	for rows.Next() {
		e, err := scanExecution(rows)
		if err != nil {
			return nil, wrap(err, "agent executions")
		}
		out = append(out, e)
	}
	return out, wrap(rows.Err(), "agent executions")
}

func (s *Store) ExecutionsForProfileGeneration(ctx context.Context, profileID string, generation int) ([]*AgentExecution, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+executionColumns+` FROM agent_executions WHERE profile_id = ? AND secret_generation = ? AND ended_at IS NULL ORDER BY created_at`, profileID, generation)
	if err != nil {
		return nil, wrap(err, "agent executions")
	}
	defer func() { _ = rows.Close() }()
	var out []*AgentExecution
	for rows.Next() {
		e, err := scanExecution(rows)
		if err != nil {
			return nil, wrap(err, "agent executions")
		}
		out = append(out, e)
	}
	return out, wrap(rows.Err(), "agent executions")
}

// ErrNotFound reports whether a store error is a not_found category.
func ErrNotFound(err error) bool { return ops.CategoryOf(err) == ops.CategoryNotFound }

// OpenExecutions lists executions that are between phases: a daemon restart
// in the middle of a launch or switch leaves them behind for reconciliation.
func (s *Store) OpenExecutions(ctx context.Context) ([]*AgentExecution, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+executionColumns+` FROM agent_executions WHERE ended_at IS NULL AND phase IN ('PREPARED', 'STOPPING_OLD', 'OLD_STOPPED', 'STARTING_NEW') ORDER BY created_at`)
	if err != nil {
		return nil, wrap(err, "agent executions")
	}
	defer func() { _ = rows.Close() }()
	var out []*AgentExecution
	for rows.Next() {
		e, err := scanExecution(rows)
		if err != nil {
			return nil, wrap(err, "agent executions")
		}
		out = append(out, e)
	}
	return out, wrap(rows.Err(), "agent executions")
}

// GetAgentExecution loads one execution by id.
func (s *Store) GetAgentExecution(ctx context.Context, id string) (*AgentExecution, error) {
	e, err := scanExecution(s.db.QueryRowContext(ctx, `SELECT `+executionColumns+` FROM agent_executions WHERE id = ?`, id))
	if err != nil {
		return nil, wrap(err, "agent execution "+id)
	}
	return e, nil
}
