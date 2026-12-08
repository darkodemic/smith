package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestGitForgeIdentityRoundTrip covers migration 0014: the identity of a
// git-forge profile is stored, replaced and cleared with the rest of the
// forge metadata.
func TestGitForgeIdentityRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	if err := s.CreateAuthProfile(ctx, &AuthProfile{ID: "p1", Alias: "gh-acme", Type: "git-forge", IdentityStatus: "unknown",
		SecretRef: "profile-p1", SecretGeneration: 1, MetadataRevision: 1, Enabled: true, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	g := &GitForge{ProfileID: "p1", Host: "github.com", Forge: "github", Username: "x-access-token", ExpiresAt: now.Add(24 * time.Hour)}
	if err := s.PutGitForge(ctx, g); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetGitForge(ctx, "p1")
	if err != nil || got.GitName != "" || got.GitEmail != "" {
		t.Fatalf("profile without identity = %+v %v", got, err)
	}
	g.GitName, g.GitEmail = "Alice Jones", "alice.jones@acme.example"
	if err := s.PutGitForge(ctx, g); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetGitForge(ctx, "p1"); err != nil || got.GitName != g.GitName || got.GitEmail != g.GitEmail || got.Host != "github.com" {
		t.Fatalf("profile with identity = %+v %v", got, err)
	}
	g.GitName, g.GitEmail = "", ""
	if err := s.PutGitForge(ctx, g); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetGitForge(ctx, "p1"); err != nil || got.GitName != "" || got.GitEmail != "" {
		t.Fatalf("cleared identity = %+v %v", got, err)
	}
}

// TestMigration0014KeepsExistingGitForgeProfiles upgrades a schema-13
// registry with a git-forge profile and reads it back without an identity.
func TestMigration0014KeepsExistingGitForgeProfiles(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "registry.db")
	old, err := openWithTarget(path, 13)
	if err != nil {
		t.Fatalf("openWithTarget(13): %v", err)
	}
	now := formatTime(time.Now())
	if _, err := old.db.ExecContext(ctx, `INSERT INTO auth_profiles (id, alias, type, account_label, identity_status, identity_source, route_id, secret_ref, secret_generation, metadata_revision, enabled, created_at, updated_at)
		VALUES ('p1', 'gh-old', 'git-forge', '', 'unknown', '', NULL, 'profile-p1', 1, 1, 1, ?, ?)`, now, now); err != nil {
		t.Fatalf("insert v13 profile: %v", err)
	}
	if _, err := old.db.ExecContext(ctx, `INSERT INTO auth_git_forge (profile_id, host, forge, owner, username, repos, permissions, expires_at)
		VALUES ('p1', 'github.com', 'github', 'acme', 'x-access-token', '[]', '[]', ?)`, now); err != nil {
		t.Fatalf("insert v13 forge metadata: %v", err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open(upgrade): %v", err)
	}
	defer func() { _ = s.Close() }()
	g, err := s.GetGitForge(ctx, "p1")
	if err != nil || g.Owner != "acme" || g.GitName != "" || g.GitEmail != "" {
		t.Fatalf("upgraded profile = %+v %v", g, err)
	}
}

// TestGitForgeSigningRoundTrip covers migration 0026: the signing key
// fields of a git-forge profile are stored, registered and cleared with
// the rest of the forge metadata, and a schema-25 profile upgrades to none.
func TestGitForgeSigningRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	if err := s.CreateAuthProfile(ctx, &AuthProfile{ID: "p1", Alias: "gh-acme", Type: "git-forge", IdentityStatus: "unknown",
		SecretRef: "profile-p1", SecretGeneration: 1, MetadataRevision: 1, Enabled: true, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	g := &GitForge{ProfileID: "p1", Host: "github.com", Forge: "github", Username: "x-access-token", ExpiresAt: now.Add(24 * time.Hour)}
	if err := s.PutGitForge(ctx, g); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetGitForge(ctx, "p1")
	if err != nil || got.SigningPublicKey != "" || got.SigningGeneration != 0 || got.SigningKeyID != "" || !got.SigningRegisteredAt.IsZero() {
		t.Fatalf("profile without key = %+v %v", got, err)
	}
	g.SigningPublicKey, g.SigningGeneration = "ssh-ed25519 AAAA smith gh-acme", 1
	if err := s.PutGitForge(ctx, g); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetGitForge(ctx, "p1"); err != nil || got.SigningPublicKey != g.SigningPublicKey || got.SigningGeneration != 1 || got.SigningKeyID != "" || !got.SigningRegisteredAt.IsZero() {
		t.Fatalf("profile with unregistered key = %+v %v", got, err)
	}
	g.SigningKeyID, g.SigningRegisteredAt = "12345", now
	if err := s.PutGitForge(ctx, g); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetGitForge(ctx, "p1"); err != nil || got.SigningKeyID != "12345" || !got.SigningRegisteredAt.Equal(now) {
		t.Fatalf("registered key = %+v %v", got, err)
	}
	g.SigningPublicKey, g.SigningGeneration, g.SigningKeyID, g.SigningRegisteredAt = "", 0, "", time.Time{}
	if err := s.PutGitForge(ctx, g); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetGitForge(ctx, "p1"); err != nil || got.SigningPublicKey != "" || got.SigningKeyID != "" || !got.SigningRegisteredAt.IsZero() {
		t.Fatalf("cleared key = %+v %v", got, err)
	}
}

func TestMigration0026KeepsExistingGitForgeProfiles(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "registry.db")
	old, err := openWithTarget(path, 25)
	if err != nil {
		t.Fatalf("openWithTarget(25): %v", err)
	}
	now := formatTime(time.Now())
	if _, err := old.db.ExecContext(ctx, `INSERT INTO auth_profiles (id, alias, type, account_label, identity_status, identity_source, route_id, secret_ref, secret_generation, metadata_revision, enabled, created_at, updated_at)
		VALUES ('p1', 'gh-old', 'git-forge', '', 'unknown', '', NULL, 'profile-p1', 1, 1, 1, ?, ?)`, now, now); err != nil {
		t.Fatalf("insert v25 profile: %v", err)
	}
	if _, err := old.db.ExecContext(ctx, `INSERT INTO auth_git_forge (profile_id, host, forge, owner, username, repos, permissions, expires_at, git_name, git_email)
		VALUES ('p1', 'github.com', 'github', 'acme', 'x-access-token', '[]', '[]', ?, 'Alice', 'd@example.com')`, now); err != nil {
		t.Fatalf("insert v25 forge metadata: %v", err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open(upgrade): %v", err)
	}
	defer func() { _ = s.Close() }()
	g, err := s.GetGitForge(ctx, "p1")
	if err != nil || g.Owner != "acme" || g.GitName != "Alice" || g.SigningPublicKey != "" || g.SigningGeneration != 0 || !g.SigningRegisteredAt.IsZero() {
		t.Fatalf("upgraded profile = %+v %v", g, err)
	}
}
