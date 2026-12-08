package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Sandbox is the persistent identity of a sandbox (handover chapter 7). The
// desired and observed runtime states are kept separately on purpose.
type Sandbox struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Project string `json:"project"`
	// ProjectID is the trusted Project the sandbox is associated with
	// (ADR-0012); empty means auth-unconfigured / legacy.
	ProjectID            string          `json:"project_id,omitempty"`
	Backend              string          `json:"backend"`
	Profile              string          `json:"profile"`
	Network              string          `json:"network"`
	ImageRef             string          `json:"image_ref"`
	ImageDigest          string          `json:"image_digest"`
	WorkspaceVolume      string          `json:"workspace_volume"`
	HomeVolume           string          `json:"home_volume"`
	CacheVolume          string          `json:"cache_volume,omitempty"`
	DesiredRuntimeState  string          `json:"desired_runtime_state"`
	ObservedRuntimeState string          `json:"observed_runtime_state"`
	Policy               json.RawMessage `json:"policy"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
	// Task is the operator's task text for the agent (ADR-0015 Decision 3).
	// It is loaded with the row but written only through SetSandboxTask, so
	// a stale Sandbox value handed to UpdateSandbox can never clobber it,
	// and it is kept out of the JSON view: inspect shows a bounded preview.
	Task string `json:"-"`
	// TaskSetAt is when the task was last set; TaskHandedAt when it was last
	// handed to an agent as the first prompt of a conversation.
	TaskSetAt    *time.Time `json:"task_set_at,omitempty"`
	TaskHandedAt *time.Time `json:"task_handed_at,omitempty"`
}

const sandboxColumns = `id, name, project, project_id, backend, profile, network, image_ref, image_digest,
	workspace_volume, home_volume, cache_volume, desired_runtime_state, observed_runtime_state,
	policy, created_at, updated_at`

// sandboxSelectColumns adds the task columns, which are read with the row
// but written only by their own methods.
const sandboxSelectColumns = sandboxColumns + `, task, task_set_at, task_handed_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSandbox(r rowScanner) (*Sandbox, error) {
	var s Sandbox
	var policy, created, updated string
	var taskSet, taskHanded sql.NullString
	err := r.Scan(&s.ID, &s.Name, &s.Project, &s.ProjectID, &s.Backend, &s.Profile, &s.Network, &s.ImageRef, &s.ImageDigest,
		&s.WorkspaceVolume, &s.HomeVolume, &s.CacheVolume, &s.DesiredRuntimeState, &s.ObservedRuntimeState,
		&policy, &created, &updated, &s.Task, &taskSet, &taskHanded)
	if err != nil {
		return nil, err
	}
	s.Policy = json.RawMessage(policy)
	s.CreatedAt = parseTime(created)
	s.UpdatedAt = parseTime(updated)
	s.TaskSetAt = scanNullTime(taskSet)
	s.TaskHandedAt = scanNullTime(taskHanded)
	return &s, nil
}

func policyJSON(p json.RawMessage) string {
	if len(p) == 0 {
		return "{}"
	}
	return string(p)
}

// CreateSandbox inserts a new sandbox. Duplicate IDs or names are conflicts.
func (s *Store) CreateSandbox(ctx context.Context, sess *Sandbox) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sandboxes (`+sandboxColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.ID, sess.Name, sess.Project, sess.ProjectID, sess.Backend, sess.Profile, sess.Network, sess.ImageRef, sess.ImageDigest,
		sess.WorkspaceVolume, sess.HomeVolume, sess.CacheVolume, sess.DesiredRuntimeState, sess.ObservedRuntimeState,
		policyJSON(sess.Policy), formatTime(sess.CreatedAt), formatTime(sess.UpdatedAt))
	return wrap(err, "sandbox "+sess.Name)
}

// GetSandbox loads a sandbox by UUID.
func (s *Store) GetSandbox(ctx context.Context, id string) (*Sandbox, error) {
	sess, err := scanSandbox(s.db.QueryRowContext(ctx, `SELECT `+sandboxSelectColumns+` FROM sandboxes WHERE id = ?`, id))
	if err != nil {
		return nil, wrap(err, "sandbox "+id)
	}
	return sess, nil
}

// GetSandboxByName loads a sandbox by its mutable name.
func (s *Store) GetSandboxByName(ctx context.Context, name string) (*Sandbox, error) {
	sess, err := scanSandbox(s.db.QueryRowContext(ctx, `SELECT `+sandboxSelectColumns+` FROM sandboxes WHERE name = ?`, name))
	if err != nil {
		return nil, wrap(err, "sandbox "+name)
	}
	return sess, nil
}

// ListSandboxes returns every sandbox ordered by name.
func (s *Store) ListSandboxes(ctx context.Context) ([]*Sandbox, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+sandboxSelectColumns+` FROM sandboxes ORDER BY name`)
	if err != nil {
		return nil, wrap(err, "sandboxes")
	}
	defer func() { _ = rows.Close() }()
	var out []*Sandbox
	for rows.Next() {
		sess, err := scanSandbox(rows)
		if err != nil {
			return nil, wrap(err, "sandboxes")
		}
		out = append(out, sess)
	}
	return out, wrap(rows.Err(), "sandboxes")
}

// UpdateSandbox writes every mutable column of a sandbox.
func (s *Store) UpdateSandbox(ctx context.Context, sess *Sandbox) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sandboxes SET name = ?, project = ?, project_id = ?, profile = ?, network = ?, image_ref = ?,
		image_digest = ?, cache_volume = ?, desired_runtime_state = ?, observed_runtime_state = ?, policy = ?, updated_at = ?
		WHERE id = ?`,
		sess.Name, sess.Project, sess.ProjectID, sess.Profile, sess.Network, sess.ImageRef, sess.ImageDigest, sess.CacheVolume,
		sess.DesiredRuntimeState, sess.ObservedRuntimeState, policyJSON(sess.Policy), formatTime(sess.UpdatedAt), sess.ID)
	if err != nil {
		return wrap(err, "sandbox "+sess.Name)
	}
	return requireRows(res, "sandbox "+sess.ID)
}

// SetSandboxTask stores the task text of a sandbox and the time it was set.
// An empty text clears the task. The hand-over timestamp is reset: a new
// task has not been handed to anyone yet.
func (s *Store) SetSandboxTask(ctx context.Context, id, task string, at time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sandboxes SET task = ?, task_set_at = ?, task_handed_at = NULL WHERE id = ?`, task, nullTime(&at), id)
	if err != nil {
		return wrap(err, "sandbox "+id)
	}
	return requireRows(res, "sandbox "+id)
}

// MarkSandboxTaskHanded records when the task reached an agent.
func (s *Store) MarkSandboxTaskHanded(ctx context.Context, id string, at time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sandboxes SET task_handed_at = ? WHERE id = ?`, nullTime(&at), id)
	if err != nil {
		return wrap(err, "sandbox "+id)
	}
	return requireRows(res, "sandbox "+id)
}

// DeleteSandbox removes a sandbox and, through foreign keys, its bindings and
// runs. Operations are kept for audit.
func (s *Store) DeleteSandbox(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sandboxes WHERE id = ?`, id)
	if err != nil {
		return wrap(err, "sandbox "+id)
	}
	return requireRows(res, "sandbox "+id)
}

// Run is one runtime lifetime of a sandbox.
type Run struct {
	ID              string          `json:"id"`
	SandboxID       string          `json:"sandbox_id"`
	RuntimeID       string          `json:"runtime_id"`
	StartedAt       time.Time       `json:"started_at"`
	StoppedAt       *time.Time      `json:"stopped_at,omitempty"`
	EffectivePolicy json.RawMessage `json:"effective_policy"`
	Versions        json.RawMessage `json:"versions"`
	ExitCode        *int            `json:"exit_code,omitempty"`
	OOMKilled       bool            `json:"oom_killed"`
	UncleanStop     bool            `json:"unclean_stop"`
}

const runColumns = `id, sandbox_id, runtime_id, started_at, stopped_at, effective_policy, versions, exit_code, oom_killed, unclean_stop`

func scanRun(r rowScanner) (*Run, error) {
	var run Run
	var started string
	var stopped sql.NullString
	var policy, versions string
	var exit sql.NullInt64
	var oom, unclean int
	if err := r.Scan(&run.ID, &run.SandboxID, &run.RuntimeID, &started, &stopped, &policy, &versions, &exit, &oom, &unclean); err != nil {
		return nil, err
	}
	run.StartedAt = parseTime(started)
	run.StoppedAt = scanNullTime(stopped)
	run.EffectivePolicy = json.RawMessage(policy)
	run.Versions = json.RawMessage(versions)
	if exit.Valid {
		v := int(exit.Int64)
		run.ExitCode = &v
	}
	run.OOMKilled = oom != 0
	run.UncleanStop = unclean != 0
	return &run, nil
}

// CreateRun inserts a run.
func (s *Store) CreateRun(ctx context.Context, run *Run) error {
	var exit any
	if run.ExitCode != nil {
		exit = *run.ExitCode
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO runs (`+runColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, run.SandboxID, run.RuntimeID, formatTime(run.StartedAt), nullTime(run.StoppedAt),
		policyJSON(run.EffectivePolicy), policyJSON(run.Versions), exit, boolInt(run.OOMKilled), boolInt(run.UncleanStop))
	return wrap(err, "run "+run.ID)
}

// UpdateRun writes the mutable columns of a run.
func (s *Store) UpdateRun(ctx context.Context, run *Run) error {
	var exit any
	if run.ExitCode != nil {
		exit = *run.ExitCode
	}
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET runtime_id = ?, stopped_at = ?, effective_policy = ?, versions = ?,
		exit_code = ?, oom_killed = ?, unclean_stop = ? WHERE id = ?`,
		run.RuntimeID, nullTime(run.StoppedAt), policyJSON(run.EffectivePolicy), policyJSON(run.Versions),
		exit, boolInt(run.OOMKilled), boolInt(run.UncleanStop), run.ID)
	if err != nil {
		return wrap(err, "run "+run.ID)
	}
	return requireRows(res, "run "+run.ID)
}

// GetRun loads a run by ID.
func (s *Store) GetRun(ctx context.Context, id string) (*Run, error) {
	run, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE id = ?`, id))
	if err != nil {
		return nil, wrap(err, "run "+id)
	}
	return run, nil
}

// LatestRun returns the most recent run of a sandbox, or not_found.
func (s *Store) LatestRun(ctx context.Context, sandboxID string) (*Run, error) {
	run, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE sandbox_id = ? ORDER BY started_at DESC, id DESC LIMIT 1`, sandboxID))
	if err != nil {
		return nil, wrap(err, "run for sandbox "+sandboxID)
	}
	return run, nil
}

// ListRuns returns the runs of a sandbox, newest first.
func (s *Store) ListRuns(ctx context.Context, sandboxID string) ([]*Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+` FROM runs WHERE sandbox_id = ? ORDER BY started_at DESC, id DESC`, sandboxID)
	if err != nil {
		return nil, wrap(err, "runs")
	}
	defer func() { _ = rows.Close() }()
	var out []*Run
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, wrap(err, "runs")
		}
		out = append(out, run)
	}
	return out, wrap(rows.Err(), "runs")
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
