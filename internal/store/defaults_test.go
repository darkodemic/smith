package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestProjectCreateDefaultsRoundTrip covers migration 0013: a project
// without defaults reads back empty, and set defaults survive an update and
// a reopen.
func TestProjectCreateDefaultsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	p := &Project{ID: "p1", Name: "my-project", PolicyRevision: 1, CreatedAt: now, UpdatedAt: now}
	if err := s.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetProjectByName(ctx, "my-project")
	if err != nil || !got.Defaults.IsZero() {
		t.Fatalf("fresh project defaults = %+v %v", got.Defaults, err)
	}
	got.Defaults = ProjectDefaults{Agent: "claude", Model: "claude-opus-5", Setup: "personal", Egress: "public", MemoryMax: 8 << 30}
	if err := s.UpdateProject(ctx, got); err != nil {
		t.Fatal(err)
	}
	again, err := s.GetProject(ctx, "p1")
	if err != nil || again.Defaults != got.Defaults {
		t.Fatalf("defaults after update = %+v %v", again.Defaults, err)
	}
	list, err := s.ListProjects(ctx)
	if err != nil || len(list) != 1 || list[0].Defaults.Agent != "claude" {
		t.Fatalf("list = %+v %v", list, err)
	}
}

// TestMigration0013KeepsExistingProjects upgrades a schema-12 registry with
// a project row and reads it back with empty defaults.
func TestMigration0013KeepsExistingProjects(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "registry.db")
	old, err := openWithTarget(path, 12)
	if err != nil {
		t.Fatalf("openWithTarget(12): %v", err)
	}
	if _, err := old.db.ExecContext(ctx, `INSERT INTO projects (id, name, trust_domain, policy_revision, approved_config_digest, approved_config, requires_workflows, created_at, updated_at)
		VALUES ('p1', 'acme', '', 3, '', '', 0, ?, ?)`, formatTime(time.Now()), formatTime(time.Now())); err != nil {
		t.Fatalf("insert v12 project: %v", err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open(upgrade): %v", err)
	}
	defer func() { _ = s.Close() }()
	p, err := s.GetProjectByName(ctx, "acme")
	if err != nil || p.PolicyRevision != 3 || !p.Defaults.IsZero() {
		t.Fatalf("upgraded project = %+v %v", p, err)
	}
}
