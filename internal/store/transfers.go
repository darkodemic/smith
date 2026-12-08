package store

import (
	"context"
	"time"
)

// SandboxTransfer records one file that entered or left a sandbox through
// `smith put` or `smith get` (ADR-0016). It is metadata only: the registry
// never sees content. LocalName is the base name of the host-side file, so
// that host paths stay on the host.
type SandboxTransfer struct {
	ID         string    `json:"id"`
	SandboxID  string    `json:"sandbox_id"`
	Direction  string    `json:"direction"`
	RemotePath string    `json:"remote_path"`
	LocalName  string    `json:"local_name"`
	Bytes      int64     `json:"bytes"`
	SHA256     string    `json:"sha256"`
	Transport  string    `json:"transport"`
	CreatedAt  time.Time `json:"created_at"`
}

const transferColumns = `id, sandbox_id, direction, remote_path, local_name, bytes, sha256, transport, created_at`

// InsertSandboxTransfers records a batch of transfers in one transaction, so
// that a recursive transfer is either fully recorded or not at all.
func (s *Store) InsertSandboxTransfers(ctx context.Context, rows []*SandboxTransfer) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, "sandbox transfers")
	}
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sandbox_transfers (`+transferColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ID, r.SandboxID, r.Direction, r.RemotePath, r.LocalName, r.Bytes, r.SHA256, r.Transport, formatTime(r.CreatedAt)); err != nil {
			_ = tx.Rollback()
			return wrap(err, "sandbox transfer "+r.RemotePath)
		}
	}
	return wrap(tx.Commit(), "sandbox transfers")
}

// ListSandboxTransfers returns the newest transfers of a sandbox, at most
// limit of them (0 means all).
func (s *Store) ListSandboxTransfers(ctx context.Context, sandboxID string, limit int) ([]*SandboxTransfer, error) {
	q := `SELECT ` + transferColumns + ` FROM sandbox_transfers WHERE sandbox_id = ? ORDER BY created_at DESC, id DESC`
	args := []any{sandboxID}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, wrap(err, "sandbox transfers")
	}
	defer func() { _ = rows.Close() }()
	var out []*SandboxTransfer
	for rows.Next() {
		var t SandboxTransfer
		var created string
		if err := rows.Scan(&t.ID, &t.SandboxID, &t.Direction, &t.RemotePath, &t.LocalName, &t.Bytes, &t.SHA256, &t.Transport, &created); err != nil {
			return nil, wrap(err, "sandbox transfers")
		}
		t.CreatedAt = parseTime(created)
		out = append(out, &t)
	}
	return out, wrap(rows.Err(), "sandbox transfers")
}
