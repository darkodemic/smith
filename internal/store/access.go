package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// Device key scopes.
const (
	ScopeAllSandboxes = "all-sandboxes"
	ScopeSandboxes    = "sandboxes"
	// ScopeRemoteControl marks an operator key for the smith-operator relay
	// (handover 14.3, A37). It never grants sandbox access.
	ScopeRemoteControl = "remote-control"
)

// AddGrant allows a device key to reach a sandbox. Adding an existing grant
// is a no-op.
func (s *Store) AddGrant(ctx context.Context, keyID, sandboxID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO device_key_grants (device_key_id, sandbox_id, created_at) VALUES (?, ?, ?)`,
		keyID, sandboxID, at.UTC().Format(time.RFC3339Nano))
	return wrap(err, "add grant")
}

// RemoveGrantsForKey deletes every grant of a device key.
func (s *Store) RemoveGrantsForKey(ctx context.Context, keyID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM device_key_grants WHERE device_key_id = ?`, keyID)
	return wrap(err, "remove grants")
}

// GrantsForKey lists the sandbox IDs explicitly granted to a key.
func (s *Store) GrantsForKey(ctx context.Context, keyID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sandbox_id FROM device_key_grants WHERE device_key_id = ? ORDER BY sandbox_id`, keyID)
	if err != nil {
		return nil, wrap(err, "list grants")
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrap(err, "scan grant")
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// PortLeases returns the current port to sandbox mapping.
func (s *Store) PortLeases(ctx context.Context) (map[int]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT port, sandbox_id FROM port_leases`)
	if err != nil {
		return nil, wrap(err, "list port leases")
	}
	defer func() { _ = rows.Close() }()
	out := map[int]string{}
	for rows.Next() {
		var port int
		var sid string
		if err := rows.Scan(&port, &sid); err != nil {
			return nil, wrap(err, "scan lease")
		}
		out[port] = sid
	}
	return out, rows.Err()
}

// ReservePort records a lease; another sandbox holding the port is a
// conflict, and a sandbox moving to a new port releases its old one.
func (s *Store) ReservePort(ctx context.Context, port int, sandboxID string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, "begin lease")
	}
	defer func() { _ = tx.Rollback() }()
	var holder string
	err = tx.QueryRowContext(ctx, `SELECT sandbox_id FROM port_leases WHERE port = ?`, port).Scan(&holder)
	switch {
	case err == nil && holder != sandboxID:
		return ops.Newf(ops.CategoryConflict, "port %d is leased to another sandbox", port)
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return wrap(err, "check lease")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM port_leases WHERE sandbox_id = ? AND port <> ?`, sandboxID, port); err != nil {
		return wrap(err, "release old lease")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO port_leases (port, sandbox_id, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(port) DO UPDATE SET sandbox_id = excluded.sandbox_id, updated_at = excluded.updated_at`,
		port, sandboxID, at.UTC().Format(time.RFC3339Nano)); err != nil {
		return wrap(err, "reserve port")
	}
	return wrap(tx.Commit(), "commit lease")
}

// ReleasePort frees a lease held by the sandbox.
func (s *Store) ReleasePort(ctx context.Context, port int, sandboxID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM port_leases WHERE port = ? AND sandbox_id = ?`, port, sandboxID)
	return wrap(err, "release port")
}

// NextAccessGeneration increments and returns the manifest generation.
func (s *Store) NextAccessGeneration(ctx context.Context) (uint64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, wrap(err, "begin generation")
	}
	defer func() { _ = tx.Rollback() }()
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT value FROM access_meta WHERE key = 'generation'`).Scan(&raw)
	var current uint64
	switch {
	case err == nil:
		current, _ = strconv.ParseUint(raw, 10, 64)
	case !errors.Is(err, sql.ErrNoRows):
		return 0, wrap(err, "read generation")
	}
	next := current + 1
	if _, err := tx.ExecContext(ctx, `INSERT INTO access_meta (key, value) VALUES ('generation', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		strconv.FormatUint(next, 10)); err != nil {
		return 0, wrap(err, "write generation")
	}
	if err := tx.Commit(); err != nil {
		return 0, wrap(err, "commit generation")
	}
	return next, nil
}

// AccessGeneration returns the current manifest generation (0 before any
// publish).
func (s *Store) AccessGeneration(ctx context.Context) (uint64, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM access_meta WHERE key = 'generation'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, wrap(err, "read generation")
	}
	n, _ := strconv.ParseUint(raw, 10, 64)
	return n, nil
}

// PortLeaseStore adapts the store to access.LeaseStore.
type PortLeaseStore struct {
	S   *Store
	Now func() time.Time
}

// Reserved implements access.LeaseStore.
func (p PortLeaseStore) Reserved(ctx context.Context) (map[int]string, error) {
	return p.S.PortLeases(ctx)
}

// Reserve implements access.LeaseStore.
func (p PortLeaseStore) Reserve(ctx context.Context, port int, sandboxID string) error {
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	return p.S.ReservePort(ctx, port, sandboxID, now())
}

// Release implements access.LeaseStore.
func (p PortLeaseStore) Release(ctx context.Context, port int, sandboxID string) error {
	return p.S.ReleasePort(ctx, port, sandboxID)
}
