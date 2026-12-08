package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestRotationPoolIsTheGrantedLoginsInRotation(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	now := time.Now().UTC().Truncate(time.Second)
	if err := s.CreateProject(ctx, &Project{ID: "pr", Name: "demo", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	add := func(id, credential string, grant bool) *AuthProfile {
		t.Helper()
		p := &AuthProfile{ID: id, Alias: "alias-" + id, Type: "claude-subscription", Credential: credential, IdentityStatus: "verified",
			SecretRef: "profile-" + id, SecretGeneration: 1, MetadataRevision: 1, Enabled: true, CreatedAt: now, UpdatedAt: now}
		if credential == "login" {
			if err := s.CreateLoginProfile(ctx, p, &ClaudeLogin{ProfileID: id, AccountUUID: "acc-" + id, OrganizationUUID: "org", AccessExpiresAt: now, VerifiedAt: now}); err != nil {
				t.Fatal(err)
			}
		} else if err := s.CreateAuthProfile(ctx, p); err != nil {
			t.Fatal(err)
		}
		if grant {
			if err := s.PutProjectGrant(ctx, &ProjectGrant{ProjectID: "pr", Agent: "claude", ProfileID: id, ProfileRevision: 1, CreatedAt: now}); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	add("a", "login", true)
	add("b", "login", true)
	add("c", "login", false)       // not granted
	add("d", "setup-token", true)  // no login
	off := add("e", "login", true) // turned out of rotation
	stale := add("f", "login", true)
	disabled := add("g", "login", true)
	if err := s.SetLoginRotation(ctx, off.ID, false); err != nil {
		t.Fatal(err)
	}
	stale.MetadataRevision = 2
	if err := s.UpdateAuthProfile(ctx, stale); err != nil {
		t.Fatal(err)
	}
	disabled.Enabled = false
	if err := s.UpdateAuthProfile(ctx, disabled); err != nil {
		t.Fatal(err)
	}
	pool, err := s.RotationPool(ctx, "pr", "claude")
	if err != nil || len(pool) != 2 || pool[0].ID != "a" || pool[1].ID != "b" {
		t.Fatalf("pool = %+v %v", pool, err)
	}
	if on, _ := s.LoginRotation(ctx, "e"); on {
		t.Fatal("profile e is still in rotation")
	}
	// The setting survives a refreshed login being stored again.
	l, _ := s.GetClaudeLogin(ctx, "e")
	if err := s.PutClaudeLogin(ctx, l); err != nil {
		t.Fatal(err)
	}
	if on, _ := s.LoginRotation(ctx, "e"); on {
		t.Fatal("storing the login turned rotation back on")
	}
	if err := s.SetLoginRotation(ctx, "d", false); err == nil {
		t.Fatal("a setup-token profile has no login to turn out of rotation")
	}

	// A project that never set rotation does not rotate (ADR-0026 D8,
	// amendment of 13 November 2026); the continue and the strategy keep
	// their defaults for the moment it is turned on.
	r, err := s.GetProjectRotation(ctx, "pr")
	if err != nil || r.Enabled || !r.AutoContinue || r.Strategy != DefaultRotationStrategy {
		t.Fatalf("default = %+v %v", r, err)
	}
	if all, _ := s.ProjectRotations(ctx); len(all) != 1 || all[0].ProjectID != "pr" || all[0].Enabled || !all[0].AutoContinue || all[0].Strategy != DefaultRotationStrategy {
		t.Fatalf("off by default = %+v", all)
	}
	r.Enabled, r.AutoContinue, r.Strategy, r.UpdatedAt = true, false, "consume-first", now
	if err := s.PutProjectRotation(ctx, r); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ProjectRotations(ctx); len(all) != 1 || !all[0].Enabled || all[0].AutoContinue || all[0].Strategy != "consume-first" {
		t.Fatalf("rotating = %+v", all)
	}
	r.Enabled = false
	if err := s.PutProjectRotation(ctx, r); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ProjectRotations(ctx); len(all) != 1 || all[0].Enabled {
		t.Fatalf("a project that turned rotation off = %+v", all)
	}
}

func TestSandboxRotationKeepsTheLastMoveAndTheContinues(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	now := time.Now().UTC().Truncate(time.Second)
	if err := s.CreateSandbox(ctx, &Sandbox{ID: "s1", Name: "demo", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if r, err := s.GetSandboxRotation(ctx, "s1"); r != nil || err != nil {
		t.Fatalf("before any move = %+v %v", r, err)
	}
	h, rec, until := 4.5, now.Add(3*time.Hour), now.Add(time.Hour)
	in := &SandboxRotation{SandboxID: "s1", Setting: RotationOff, FromProfile: "a", ToProfile: "b", MovedAt: &now, Trigger: "at-limit", LeftHeadroom: &h, LeftRecovery: &rec,
		Continues: 2, WaitingUntil: &until, WaitingFor: "a", UpdatedAt: now}
	if err := s.PutSandboxRotation(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSandboxRotation(ctx, "s1")
	if err != nil || got.Setting != RotationOff || got.ToProfile != "b" || got.LeftHeadroom == nil || *got.LeftHeadroom != 4.5 || !got.LeftRecovery.Equal(rec) || got.Continues != 2 ||
		got.HaltedAt != nil || !got.WaitingUntil.Equal(until) || got.WaitingFor != "a" || !got.MovedAt.Equal(now) {
		t.Fatalf("state = %+v %v", got, err)
	}
	got.LeftHeadroom, got.WaitingUntil, got.HaltedAt = nil, nil, &now
	if err := s.PutSandboxRotation(ctx, got); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.GetSandboxRotation(ctx, "s1"); got.LeftHeadroom != nil || got.WaitingUntil != nil || got.HaltedAt == nil {
		t.Fatalf("cleared = %+v", got)
	}
}
