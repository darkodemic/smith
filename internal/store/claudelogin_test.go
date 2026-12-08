package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestMigration0020MarksExistingSubscriptionsAsSetupTokens upgrades a
// schema-19 registry: every subscription profile then was a setup-token,
// and other types get no credential form (ADR-0026 D1).
func TestMigration0020MarksExistingSubscriptionsAsSetupTokens(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "registry.db")
	old, err := openWithTarget(path, 19)
	if err != nil {
		t.Fatalf("openWithTarget(19): %v", err)
	}
	now := formatTime(time.Now())
	for _, row := range [][2]string{{"p1", "claude-subscription"}, {"p2", "api-key"}, {"p3", "git-forge"}} {
		if _, err := old.db.ExecContext(ctx, `INSERT INTO auth_profiles (id, alias, type, account_label, identity_status, identity_source, route_id, secret_ref, secret_generation, metadata_revision, enabled, created_at, updated_at)
			VALUES (?, ?, ?, '', 'unknown', '', NULL, 'profile-x', 1, 1, 1, ?, ?)`, row[0], "alias-"+row[0], row[1], now, now); err != nil {
			t.Fatalf("insert v19 profile: %v", err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open(upgrade): %v", err)
	}
	defer func() { _ = s.Close() }()
	for id, want := range map[string]string{"p1": "setup-token", "p2": "", "p3": ""} {
		p, err := s.GetAuthProfile(ctx, id)
		if err != nil || p.Credential != want {
			t.Fatalf("%s credential = %+v %v, want %q", id, p, err, want)
		}
	}
}

func TestClaudeLoginRoundTripAndLookupByIdentity(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	now := time.Now().UTC().Truncate(time.Second)
	for _, id := range []string{"p1", "p2", "p3"} {
		p := &AuthProfile{ID: id, Alias: "alias-" + id, Type: "claude-subscription", Credential: "login", IdentityStatus: "verified",
			SecretRef: "profile-" + id, SecretGeneration: 1, MetadataRevision: 1, Enabled: true, CreatedAt: now, UpdatedAt: now}
		if err := s.CreateAuthProfile(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	end := now.Add(27 * 24 * time.Hour)
	put := func(id, account, org string) {
		l := &ClaudeLogin{ProfileID: id, AccountUUID: account, OrganizationUUID: org, Email: "a@example.com", OrganizationName: "Example",
			OrganizationType: "claude_team", SubscriptionType: "team", RateLimitTier: "default_claude_max_5x",
			AccessExpiresAt: now.Add(8 * time.Hour), LoginExpiresAt: &end, VerifiedAt: now}
		if err := s.PutClaudeLogin(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	put("p1", "acc-1", "org-1")
	put("p2", "acc-1", "org-2")
	put("p3", "acc-1", "org-1")
	got, err := s.GetClaudeLogin(ctx, "p1")
	if err != nil || got.Email != "a@example.com" || got.SubscriptionType != "team" || got.LoginExpiresAt == nil || !got.LoginExpiresAt.Equal(end) ||
		!got.AccessExpiresAt.Equal(now.Add(8*time.Hour)) {
		t.Fatalf("login = %+v %v", got, err)
	}
	if p, _ := s.GetAuthProfile(ctx, "p1"); p.Credential != "login" {
		t.Fatalf("credential = %q", p.Credential)
	}
	// Same account, same organization: p1 and p3, not p2.
	live, err := s.LiveClaudeLoginsFor(ctx, "acc-1", "org-1")
	if err != nil || len(live) != 2 || live[0].ID != "p1" || live[1].ID != "p3" {
		t.Fatalf("live = %+v %v", live, err)
	}
	// A removed profile no longer counts.
	p3, _ := s.GetAuthProfile(ctx, "p3")
	p3.RemovedAt = &now
	if err := s.UpdateAuthProfile(ctx, p3); err != nil {
		t.Fatal(err)
	}
	if live, _ = s.LiveClaudeLoginsFor(ctx, "acc-1", "org-1"); len(live) != 1 || live[0].ID != "p1" {
		t.Fatalf("live after remove = %+v", live)
	}
	if _, err := s.GetClaudeLogin(ctx, "nope"); !ErrNotFound(err) {
		t.Fatalf("missing login: %v", err)
	}
}

func TestClaudeLoginRefreshStateAndTheLiveList(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	now := time.Now().UTC().Truncate(time.Second)
	add := func(id, credential string) {
		p := &AuthProfile{ID: id, Alias: "alias-" + id, Type: "claude-subscription", Credential: credential, IdentityStatus: "verified",
			SecretRef: "profile-" + id, SecretGeneration: 1, MetadataRevision: 1, Enabled: true, CreatedAt: now, UpdatedAt: now}
		l := &ClaudeLogin{ProfileID: id, AccountUUID: "acc-" + id, OrganizationUUID: "org", AccessExpiresAt: now, VerifiedAt: now}
		if credential != "login" {
			if err := s.CreateAuthProfile(ctx, p); err != nil {
				t.Fatal(err)
			}
			return
		}
		if err := s.CreateLoginProfile(ctx, p, l); err != nil {
			t.Fatal(err)
		}
	}
	add("p1", "login")
	add("p2", "setup-token")
	add("p3", "login")
	l, _ := s.GetClaudeLogin(ctx, "p1")
	l.RefreshedAt, l.RefreshErrorCode, l.RefreshError, l.RefreshErrorAt = &now, "invalid_grant", "Refresh token not found or invalid", &now
	if err := s.PutClaudeLogin(ctx, l); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetClaudeLogin(ctx, "p1")
	if got.RefreshedAt == nil || !got.RefreshedAt.Equal(now) || got.RefreshErrorCode != "invalid_grant" || got.RefreshErrorAt == nil {
		t.Fatalf("refresh state = %+v", got)
	}
	profiles, logins, err := s.LiveClaudeLogins(ctx)
	if err != nil || len(profiles) != 2 || profiles[0].ID != "p1" || profiles[1].ID != "p3" || logins[0].ProfileID != "p1" || logins[1].ProfileID != "p3" {
		t.Fatalf("live = %+v %+v %v", profiles, logins, err)
	}
}

func TestUsageAndSandboxLimitsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	now := time.Now().UTC().Truncate(time.Second)
	p := &AuthProfile{ID: "p1", Alias: "work", Type: "claude-subscription", Credential: "login", IdentityStatus: "verified",
		SecretRef: "profile-p1", SecretGeneration: 1, MetadataRevision: 1, Enabled: true, CreatedAt: now, UpdatedAt: now}
	if err := s.CreateAuthProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetClaudeUsage(ctx, "p1"); !ErrNotFound(err) {
		t.Fatalf("usage before the first report: %v", err)
	}
	reset := now.Add(3 * time.Hour)
	u := &ClaudeUsage{ProfileID: "p1", Windows: []UsageWindow{{Kind: "session", Percent: 42.5, ResetsAt: &reset, Source: UsageFromPoll, At: now},
		{Kind: "weekly_scoped", Label: "Fable", Percent: 20, Source: UsageFromPoll, At: now}}, PolledAt: &now, NextPollAt: &reset, BackoffSeconds: 450}
	if err := s.PutClaudeUsage(ctx, u); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetClaudeUsage(ctx, "p1")
	if err != nil || len(got.Windows) != 2 || got.Windows[0].Percent != 42.5 || !got.Windows[0].ResetsAt.Equal(reset) || got.Windows[1].Label != "Fable" ||
		got.BackoffSeconds != 450 || got.NextPollAt == nil {
		t.Fatalf("usage = %+v %v", got, err)
	}
	if err := s.CreateSandbox(ctx, &Sandbox{ID: "s1", Name: "demo", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSandboxLimit(ctx, &SandboxLimit{SandboxID: "s1", ProfileID: "p1", LimitedAt: now, ResetsAt: &reset, Reason: "rate_limit"}); err != nil {
		t.Fatal(err)
	}
	limits, err := s.SandboxLimits(ctx)
	if err != nil || len(limits) != 1 || limits[0].Reason != "rate_limit" || !limits[0].ResetsAt.Equal(reset) {
		t.Fatalf("limits = %+v %v", limits, err)
	}
	if err := s.DeleteSandboxLimit(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if limits, _ = s.SandboxLimits(ctx); len(limits) != 0 {
		t.Fatalf("limits after delete = %+v", limits)
	}
}
