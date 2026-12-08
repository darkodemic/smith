package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// AgentBinding ties a sandbox to its primary agent adapter and native
// conversation reference. The native ID is opaque and never cleared by an
// agent stop.
type AgentBinding struct {
	SandboxID       string          `json:"sandbox_id"`
	Adapter         string          `json:"adapter"`
	Version         string          `json:"version"`
	NativeSessionID string          `json:"native_session_id"`
	NativeSource    string          `json:"native_source"`
	LaunchConfig    json.RawMessage `json:"launch_config"`
	// ConversationGeneration is the nonce that makes a fresh conversation
	// differ from the one before it; adapters derive the native ID from the
	// sandbox UUID and this number. It starts at 1 and only ever grows.
	ConversationGeneration int `json:"conversation_generation"`
	// ConversationSeen is true once the conversation's saved state was
	// found; until then a missing state means the agent never got a
	// message, and the conversation starts fresh under its ID (finding #93).
	ConversationSeen   bool      `json:"conversation_seen,omitempty"`
	DesiredAgentState  string    `json:"desired_agent_state"`
	ObservedAgentState string    `json:"observed_agent_state"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// UpsertAgentBinding inserts or replaces the binding of a sandbox.
func (s *Store) UpsertAgentBinding(ctx context.Context, b *AgentBinding) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_bindings (sandbox_id, adapter, version, native_session_id, native_source,
		launch_config, desired_agent_state, observed_agent_state, updated_at, conversation_generation, conversation_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(sandbox_id) DO UPDATE SET adapter = excluded.adapter, version = excluded.version,
		native_session_id = excluded.native_session_id, native_source = excluded.native_source,
		launch_config = excluded.launch_config, desired_agent_state = excluded.desired_agent_state,
		observed_agent_state = excluded.observed_agent_state, updated_at = excluded.updated_at,
		conversation_generation = excluded.conversation_generation, conversation_seen = excluded.conversation_seen`,
		b.SandboxID, b.Adapter, b.Version, b.NativeSessionID, b.NativeSource, policyJSON(b.LaunchConfig),
		b.DesiredAgentState, b.ObservedAgentState, formatTime(b.UpdatedAt), generationOrOne(b.ConversationGeneration), b.ConversationSeen)
	return wrap(err, "agent binding for sandbox "+b.SandboxID)
}

// GetAgentBinding loads the agent binding of a sandbox.
func (s *Store) GetAgentBinding(ctx context.Context, sandboxID string) (*AgentBinding, error) {
	var b AgentBinding
	var launch, updated string
	err := s.db.QueryRowContext(ctx, `SELECT sandbox_id, adapter, version, native_session_id, native_source, launch_config,
		desired_agent_state, observed_agent_state, updated_at, conversation_generation, conversation_seen FROM agent_bindings WHERE sandbox_id = ?`, sandboxID).
		Scan(&b.SandboxID, &b.Adapter, &b.Version, &b.NativeSessionID, &b.NativeSource, &launch, &b.DesiredAgentState, &b.ObservedAgentState, &updated, &b.ConversationGeneration, &b.ConversationSeen)
	if err != nil {
		return nil, wrap(err, "agent binding for sandbox "+sandboxID)
	}
	b.LaunchConfig = json.RawMessage(launch)
	b.UpdatedAt = parseTime(updated)
	return &b, nil
}

// TerminalBinding records the provider server and primary agent pane.
type TerminalBinding struct {
	SandboxID  string    `json:"sandbox_id"`
	Provider   string    `json:"provider"`
	ServerName string    `json:"server_name"`
	SocketPath string    `json:"socket_path"`
	PaneID     string    `json:"pane_id"`
	PaneTitle  string    `json:"pane_title"`
	Version    string    `json:"version"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// UpsertTerminalBinding inserts or replaces the terminal binding.
func (s *Store) UpsertTerminalBinding(ctx context.Context, b *TerminalBinding) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO terminal_bindings (sandbox_id, provider, server_name, socket_path, pane_id, pane_title, version, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(sandbox_id) DO UPDATE SET provider = excluded.provider, server_name = excluded.server_name,
		socket_path = excluded.socket_path, pane_id = excluded.pane_id, pane_title = excluded.pane_title, version = excluded.version, updated_at = excluded.updated_at`,
		b.SandboxID, b.Provider, b.ServerName, b.SocketPath, b.PaneID, b.PaneTitle, b.Version, formatTime(b.UpdatedAt))
	return wrap(err, "terminal binding for sandbox "+b.SandboxID)
}

// GetTerminalBinding loads the terminal binding of a sandbox.
func (s *Store) GetTerminalBinding(ctx context.Context, sandboxID string) (*TerminalBinding, error) {
	var b TerminalBinding
	var updated string
	err := s.db.QueryRowContext(ctx, `SELECT sandbox_id, provider, server_name, socket_path, pane_id, pane_title, version, updated_at
		FROM terminal_bindings WHERE sandbox_id = ?`, sandboxID).
		Scan(&b.SandboxID, &b.Provider, &b.ServerName, &b.SocketPath, &b.PaneID, &b.PaneTitle, &b.Version, &updated)
	if err != nil {
		return nil, wrap(err, "terminal binding for sandbox "+sandboxID)
	}
	b.UpdatedAt = parseTime(updated)
	return &b, nil
}

// DeleteTerminalBinding removes the terminal binding of a sandbox.
func (s *Store) DeleteTerminalBinding(ctx context.Context, sandboxID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM terminal_bindings WHERE sandbox_id = ?`, sandboxID)
	return wrap(err, "terminal binding for sandbox "+sandboxID)
}

// AccessBinding records the SSH identity and endpoint lease of a sandbox.
type AccessBinding struct {
	SandboxID          string    `json:"sandbox_id"`
	HostKeyFingerprint string    `json:"host_key_fingerprint"`
	EndpointPort       int       `json:"endpoint_port"`
	GrantGeneration    int64     `json:"grant_generation"`
	State              string    `json:"state"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// UpsertAccessBinding inserts or replaces the access binding.
func (s *Store) UpsertAccessBinding(ctx context.Context, b *AccessBinding) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO access_bindings (sandbox_id, host_key_fingerprint, endpoint_port, grant_generation, state, updated_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(sandbox_id) DO UPDATE SET host_key_fingerprint = excluded.host_key_fingerprint,
		endpoint_port = excluded.endpoint_port, grant_generation = excluded.grant_generation, state = excluded.state, updated_at = excluded.updated_at`,
		b.SandboxID, b.HostKeyFingerprint, b.EndpointPort, b.GrantGeneration, b.State, formatTime(b.UpdatedAt))
	return wrap(err, "access binding for sandbox "+b.SandboxID)
}

// GetAccessBinding loads the access binding of a sandbox.
func (s *Store) GetAccessBinding(ctx context.Context, sandboxID string) (*AccessBinding, error) {
	var b AccessBinding
	var updated string
	err := s.db.QueryRowContext(ctx, `SELECT sandbox_id, host_key_fingerprint, endpoint_port, grant_generation, state, updated_at
		FROM access_bindings WHERE sandbox_id = ?`, sandboxID).
		Scan(&b.SandboxID, &b.HostKeyFingerprint, &b.EndpointPort, &b.GrantGeneration, &b.State, &updated)
	if err != nil {
		return nil, wrap(err, "access binding for sandbox "+sandboxID)
	}
	b.UpdatedAt = parseTime(updated)
	return &b, nil
}

// DeviceKey is an operator device's public key. Only public material is
// stored; private keys never reach the host.
type DeviceKey struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	PublicKey   string     `json:"public_key"`
	Fingerprint string     `json:"fingerprint"`
	Scope       string     `json:"scope"`
	CreatedAt   time.Time  `json:"created_at"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
}

const deviceKeyColumns = `id, name, public_key, fingerprint, scope, created_at, revoked_at`

func scanDeviceKey(r rowScanner) (*DeviceKey, error) {
	var k DeviceKey
	var created string
	var revoked sql.NullString
	if err := r.Scan(&k.ID, &k.Name, &k.PublicKey, &k.Fingerprint, &k.Scope, &created, &revoked); err != nil {
		return nil, err
	}
	k.CreatedAt = parseTime(created)
	k.RevokedAt = scanNullTime(revoked)
	return &k, nil
}

// CreateDeviceKey inserts a device key. Duplicate names or fingerprints are
// conflicts.
func (s *Store) CreateDeviceKey(ctx context.Context, k *DeviceKey) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO device_keys (`+deviceKeyColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		k.ID, k.Name, k.PublicKey, k.Fingerprint, k.Scope, formatTime(k.CreatedAt), nullTime(k.RevokedAt))
	return wrap(err, "device key "+k.Name)
}

// GetDeviceKey loads a key by ID.
func (s *Store) GetDeviceKey(ctx context.Context, id string) (*DeviceKey, error) {
	k, err := scanDeviceKey(s.db.QueryRowContext(ctx, `SELECT `+deviceKeyColumns+` FROM device_keys WHERE id = ?`, id))
	if err != nil {
		return nil, wrap(err, "device key "+id)
	}
	return k, nil
}

// GetDeviceKeyByName loads a key by device name.
func (s *Store) GetDeviceKeyByName(ctx context.Context, name string) (*DeviceKey, error) {
	k, err := scanDeviceKey(s.db.QueryRowContext(ctx, `SELECT `+deviceKeyColumns+` FROM device_keys WHERE name = ?`, name))
	if err != nil {
		return nil, wrap(err, "device key "+name)
	}
	return k, nil
}

// ListDeviceKeys returns keys ordered by name; revoked keys are included only
// when requested.
func (s *Store) ListDeviceKeys(ctx context.Context, includeRevoked bool) ([]*DeviceKey, error) {
	q := `SELECT ` + deviceKeyColumns + ` FROM device_keys`
	if !includeRevoked {
		q += ` WHERE revoked_at IS NULL`
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY name`)
	if err != nil {
		return nil, wrap(err, "device keys")
	}
	defer func() { _ = rows.Close() }()
	var out []*DeviceKey
	for rows.Next() {
		k, err := scanDeviceKey(rows)
		if err != nil {
			return nil, wrap(err, "device keys")
		}
		out = append(out, k)
	}
	return out, wrap(rows.Err(), "device keys")
}

// RevokeDeviceKey marks a key revoked. Revoking twice is a no-op that still
// succeeds; the key row is kept for audit.
func (s *Store) RevokeDeviceKey(ctx context.Context, id string, at time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE device_keys SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, formatTime(at), id)
	if err != nil {
		return wrap(err, "device key "+id)
	}
	return requireRows(res, "device key "+id)
}

// generationOrOne keeps a binding written before the column existed, or by
// code that does not care, on the first generation.
func generationOrOne(g int) int {
	if g < 1 {
		return 1
	}
	return g
}
