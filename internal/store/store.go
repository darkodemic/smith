// Package store is the host-only SQLite registry: sandboxes, runs, agent,
// terminal and access bindings, device keys, the operation journal and
// per-sandbox locks. It is the single source of truth for smithd; nothing
// under agent control is ever read as authoritative state.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	sqlite "modernc.org/sqlite"

	"github.com/darkodemic/smith/internal/ops"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Store wraps the SQLite database.
type Store struct {
	db   *sql.DB
	path string
}

type migration struct {
	version int
	name    string
	sql     string
}

// Open opens or creates the registry at path and applies pending migrations.
// An existing database is copied to <path>.bak-<from>-<to> before any
// migration runs.
func Open(path string) (*Store, error) {
	return openWithTarget(path, 0)
}

// openWithTarget applies migrations up to target (0 means latest). Tests use
// a lower target to build fixtures for upgrade tests.
func openWithTarget(path string, target int) (*Store, error) {
	if path == "" {
		return nil, ops.New(ops.CategoryInvalidInput, "registry path must not be empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "registry directory not writable: "+filepath.Dir(path))
	}
	existing := fileHasData(path)
	// Transactions begin IMMEDIATE: a deferred one that reads first and then
	// writes (AcquireLock) cannot upgrade while another connection commits in
	// WAL mode and fails with SQLITE_BUSY_SNAPSHOT instead of waiting out
	// busy_timeout, which made concurrent creates fail as internal errors.
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err == nil {
		// The parent directory is traversable so that other Smith accounts
		// reach their own subdirectories; the registry itself stays private
		// to the daemon account. SQLite gives the WAL and SHM files the
		// database's mode, so this covers them too.
		if perr := db.Ping(); perr == nil {
			_ = os.Chmod(path, 0o600)
		}
	}
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "registry cannot be opened: "+path)
	}
	s := &Store{db: db, path: path}
	if err := s.migrate(context.Background(), existing, target); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Path returns the database file path.
func (s *Store) Path() string { return s.path }

func fileHasData(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Size() > 0
}

func loadMigrations() ([]migration, error) {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}
		idx := strings.IndexByte(name, '_')
		if idx < 1 {
			return nil, fmt.Errorf("migration %q has no numeric prefix", name)
		}
		v, err := strconv.Atoi(name[:idx])
		if err != nil {
			return nil, fmt.Errorf("migration %q has a bad version: %w", name, err)
		}
		body, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: name, sql: string(body)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i := range out {
		if out[i].version != i+1 {
			return nil, fmt.Errorf("migrations must be numbered consecutively from 1, found %d at position %d", out[i].version, i+1)
		}
	}
	return out, nil
}

func (s *Store) migrate(ctx context.Context, existing bool, target int) error {
	migs, err := loadMigrations()
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "embedded migrations are invalid")
	}
	if target == 0 || target > len(migs) {
		target = len(migs)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL)`); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "registry schema table cannot be created")
	}
	current, err := s.SchemaVersion(ctx)
	if err != nil {
		return err
	}
	if current > len(migs) {
		return ops.Newf(ops.CategoryPrecondition, "registry schema version %d is newer than this build supports (%d)", current, len(migs)).
			WithRemediation("upgrade smith or restore the registry backup that matches this version")
	}
	if current >= target {
		return nil
	}
	if existing {
		if err := s.backup(ctx, current, target); err != nil {
			return err
		}
	}
	for _, m := range migs[current:target] {
		if err := s.applyMigration(ctx, m); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) applyMigration(ctx context.Context, m migration) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "migration transaction cannot start")
	}
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		_ = tx.Rollback()
		return ops.Wrap(ops.CategoryInternal, err, fmt.Sprintf("migration %s failed: %v", m.name, err))
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`, m.version, m.name, formatTime(time.Now())); err != nil {
		_ = tx.Rollback()
		return ops.Wrap(ops.CategoryInternal, err, "migration bookkeeping failed")
	}
	if err := tx.Commit(); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "migration commit failed")
	}
	return nil
}

// backup checkpoints the WAL and copies the main database file aside.
func (s *Store) backup(ctx context.Context, from, to int) error {
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "registry checkpoint before backup failed")
	}
	dst := fmt.Sprintf("%s.bak-%d-%d", s.path, from, to)
	in, err := os.Open(filepath.Clean(s.path))
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "registry backup source not readable")
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(filepath.Clean(dst), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "registry backup target already exists or is not writable: "+dst).
			WithRemediation("move the previous backup away before retrying the migration")
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return ops.Wrap(ops.CategoryInternal, err, "registry backup copy failed")
	}
	if err := out.Close(); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "registry backup close failed")
	}
	return nil
}

// SchemaVersion returns the highest applied migration version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var v sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&v); err != nil {
		return 0, ops.Wrap(ops.CategoryInternal, err, "registry schema version cannot be read")
	}
	return int(v.Int64), nil
}

// formatTime renders timestamps in UTC RFC3339Nano so that string ordering
// in SQLite matches chronological ordering.
func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func nullTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return formatTime(*t)
}

func scanNullTime(v sql.NullString) *time.Time {
	if !v.Valid || v.String == "" {
		return nil
	}
	t := parseTime(v.String)
	return &t
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// wrap maps database errors to structured errors. what names the entity.
func wrap(err error, what string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ops.New(ops.CategoryNotFound, what+" not found")
	}
	if isConstraint(err) {
		return ops.Wrap(ops.CategoryConflict, err, what+" conflicts with an existing record: "+constraintDetail(err))
	}
	return ops.Wrap(ops.CategoryInternal, err, "registry error while handling "+what+": "+err.Error())
}

func isConstraint(err error) bool {
	var se *sqlite.Error
	if errors.As(err, &se) {
		code := se.Code()
		return code == 19 || code&0xff == 19
	}
	return strings.Contains(err.Error(), "constraint failed")
}

func constraintDetail(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, "constraint failed"); i >= 0 {
		return strings.TrimSpace(msg[i:])
	}
	return msg
}

// requireRows converts a zero-row update into a not-found error.
func requireRows(res sql.Result, what string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "registry did not report affected rows")
	}
	if n == 0 {
		return ops.New(ops.CategoryNotFound, what+" not found")
	}
	return nil
}

// DB exposes the underlying handle for tests and maintenance tooling that
// must reach tables without a dedicated accessor.
func (s *Store) DB() *sql.DB { return s.db }
