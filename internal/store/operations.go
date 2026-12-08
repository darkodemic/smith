package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Operation states.
const (
	OpQueued    = "queued"
	OpRunning   = "running"
	OpSucceeded = "succeeded"
	OpFailed    = "failed"
)

// Operation is one journaled request. The idempotency key lets a client
// retry after a lost connection and receive the recorded outcome.
type Operation struct {
	ID             string          `json:"id"`
	Kind           string          `json:"kind"`
	SandboxID      string          `json:"sandbox_id"`
	Principal      string          `json:"principal"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	State          string          `json:"state"`
	Request        json.RawMessage `json:"request"`
	Result         json.RawMessage `json:"result,omitempty"`
	Error          json.RawMessage `json:"error,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	Deadline       *time.Time      `json:"deadline,omitempty"`
}

const operationColumns = `id, kind, sandbox_id, principal, idempotency_key, state, request, result, error, created_at, updated_at, deadline`

func scanOperation(r rowScanner) (*Operation, error) {
	var op Operation
	var key, result, errJSON, deadline sql.NullString
	var request, created, updated string
	if err := r.Scan(&op.ID, &op.Kind, &op.SandboxID, &op.Principal, &key, &op.State, &request, &result, &errJSON, &created, &updated, &deadline); err != nil {
		return nil, err
	}
	op.IdempotencyKey = key.String
	op.Request = json.RawMessage(request)
	if result.Valid {
		op.Result = json.RawMessage(result.String)
	}
	if errJSON.Valid {
		op.Error = json.RawMessage(errJSON.String)
	}
	op.CreatedAt = parseTime(created)
	op.UpdatedAt = parseTime(updated)
	op.Deadline = scanNullTime(deadline)
	return &op, nil
}

// CreateOperation journals a new operation. A duplicate idempotency key is a
// conflict, which callers resolve by returning the recorded outcome.
func (s *Store) CreateOperation(ctx context.Context, op *Operation) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO operations (`+operationColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		op.ID, op.Kind, op.SandboxID, op.Principal, nullString(op.IdempotencyKey), op.State, policyJSON(op.Request),
		rawOrNil(op.Result), rawOrNil(op.Error), formatTime(op.CreatedAt), formatTime(op.UpdatedAt), nullTime(op.Deadline))
	return wrap(err, "operation "+op.ID)
}

func rawOrNil(r json.RawMessage) any {
	if len(r) == 0 {
		return nil
	}
	return string(r)
}

// GetOperation loads an operation by ID.
func (s *Store) GetOperation(ctx context.Context, id string) (*Operation, error) {
	op, err := scanOperation(s.db.QueryRowContext(ctx, `SELECT `+operationColumns+` FROM operations WHERE id = ?`, id))
	if err != nil {
		return nil, wrap(err, "operation "+id)
	}
	return op, nil
}

// GetOperationByKey loads an operation by idempotency key.
func (s *Store) GetOperationByKey(ctx context.Context, key string) (*Operation, error) {
	op, err := scanOperation(s.db.QueryRowContext(ctx, `SELECT `+operationColumns+` FROM operations WHERE idempotency_key = ?`, key))
	if err != nil {
		return nil, wrap(err, "operation with key "+key)
	}
	return op, nil
}

// UpdateOperation records a state change with its result or error.
func (s *Store) UpdateOperation(ctx context.Context, id, state string, result, errJSON json.RawMessage, at time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE operations SET state = ?, result = ?, error = ?, updated_at = ? WHERE id = ?`,
		state, rawOrNil(result), rawOrNil(errJSON), formatTime(at), id)
	if err != nil {
		return wrap(err, "operation "+id)
	}
	return requireRows(res, "operation "+id)
}

// ListOperations returns the newest operations of a sandbox (or of all
// sandboxes when sandboxID is empty), limited to limit rows.
func (s *Store) ListOperations(ctx context.Context, sandboxID string, limit int) ([]*Operation, error) {
	if limit <= 0 {
		limit = 100
	}
	var rows *sql.Rows
	var err error
	if sandboxID == "" {
		rows, err = s.db.QueryContext(ctx, `SELECT `+operationColumns+` FROM operations ORDER BY created_at DESC LIMIT ?`, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT `+operationColumns+` FROM operations WHERE sandbox_id = ? ORDER BY created_at DESC LIMIT ?`, sandboxID, limit)
	}
	if err != nil {
		return nil, wrap(err, "operations")
	}
	defer func() { _ = rows.Close() }()
	var out []*Operation
	for rows.Next() {
		op, err := scanOperation(rows)
		if err != nil {
			return nil, wrap(err, "operations")
		}
		out = append(out, op)
	}
	return out, wrap(rows.Err(), "operations")
}

// FailInFlightOperations marks queued and running operations as failed with
// the given error JSON. It runs at daemon start so that a crash never leaves
// an operation that looks in progress forever.
func (s *Store) FailInFlightOperations(ctx context.Context, errJSON json.RawMessage, at time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE operations SET state = ?, error = ?, updated_at = ? WHERE state IN (?, ?)`,
		OpFailed, string(errJSON), formatTime(at), OpQueued, OpRunning)
	if err != nil {
		return 0, wrap(err, "operations")
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, wrap(err, "operations")
	}
	return int(n), nil
}

// Lock is a persisted per-sandbox lock used to serialize operations across
// daemon restarts and to detect stale holders.
type Lock struct {
	SandboxID  string    `json:"sandbox_id"`
	Holder     string    `json:"holder"`
	AcquiredAt time.Time `json:"acquired_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// AcquireLock takes the sandbox lock for holder. A live lock held by someone
// else is a conflict; an expired lock or one held by the same holder is taken
// over.
func (s *Store) AcquireLock(ctx context.Context, sandboxID, holder string, now time.Time, ttl time.Duration) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, "lock for sandbox "+sandboxID)
	}
	defer func() { _ = tx.Rollback() }()
	var curHolder, expires string
	err = tx.QueryRowContext(ctx, `SELECT holder, expires_at FROM sandbox_locks WHERE sandbox_id = ?`, sandboxID).Scan(&curHolder, &expires)
	switch {
	case err == sql.ErrNoRows:
		if _, err := tx.ExecContext(ctx, `INSERT INTO sandbox_locks (sandbox_id, holder, acquired_at, expires_at) VALUES (?, ?, ?, ?)`,
			sandboxID, holder, formatTime(now), formatTime(now.Add(ttl))); err != nil {
			return wrap(err, "lock for sandbox "+sandboxID)
		}
	case err != nil:
		return wrap(err, "lock for sandbox "+sandboxID)
	default:
		if curHolder != holder && parseTime(expires).After(now) {
			return wrapLockConflict(sandboxID, curHolder)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sandbox_locks SET holder = ?, acquired_at = ?, expires_at = ? WHERE sandbox_id = ?`,
			holder, formatTime(now), formatTime(now.Add(ttl)), sandboxID); err != nil {
			return wrap(err, "lock for sandbox "+sandboxID)
		}
	}
	return wrap(tx.Commit(), "lock for sandbox "+sandboxID)
}

func wrapLockConflict(sandboxID, holder string) error {
	return wrap(&lockHeldError{sandboxID: sandboxID, holder: holder}, "lock for sandbox "+sandboxID)
}

type lockHeldError struct{ sandboxID, holder string }

func (e *lockHeldError) Error() string {
	return "constraint failed: sandbox " + e.sandboxID + " is locked by " + e.holder
}

// ReleaseLock releases the lock if holder still owns it.
func (s *Store) ReleaseLock(ctx context.Context, sandboxID, holder string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sandbox_locks WHERE sandbox_id = ? AND holder = ?`, sandboxID, holder)
	return wrap(err, "lock for sandbox "+sandboxID)
}

// GetLock returns the current lock row, or not_found.
func (s *Store) GetLock(ctx context.Context, sandboxID string) (*Lock, error) {
	var l Lock
	var acquired, expires string
	err := s.db.QueryRowContext(ctx, `SELECT sandbox_id, holder, acquired_at, expires_at FROM sandbox_locks WHERE sandbox_id = ?`, sandboxID).
		Scan(&l.SandboxID, &l.Holder, &acquired, &expires)
	if err != nil {
		return nil, wrap(err, "lock for sandbox "+sandboxID)
	}
	l.AcquiredAt = parseTime(acquired)
	l.ExpiresAt = parseTime(expires)
	return &l, nil
}

// ClearLocks deletes every sandbox lock. Only the daemon start-up path calls
// it: a lock that exists before this instance serves anything belongs to a
// previous instance whose operations were just failed, and waiting for its
// TTL would block every sandbox for nothing.
func (s *Store) ClearLocks(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sandbox_locks`)
	if err != nil {
		return 0, wrap(err, "locks")
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, wrap(err, "locks")
	}
	return int(n), nil
}

// ExpireLocks deletes locks whose expiry has passed and returns how many.
func (s *Store) ExpireLocks(ctx context.Context, now time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sandbox_locks WHERE expires_at <= ?`, formatTime(now))
	if err != nil {
		return 0, wrap(err, "locks")
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, wrap(err, "locks")
	}
	return int(n), nil
}
