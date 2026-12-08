package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func seedSandbox(t *testing.T, s *Store, id, name string) {
	t.Helper()
	now := time.Now().UTC()
	sess := &Sandbox{ID: id, Name: name, Backend: "docker-rootless", Profile: "container-headless", Network: "no-egress",
		ImageRef: "img", WorkspaceVolume: "w-" + id, HomeVolume: "h-" + id, DesiredRuntimeState: "STOPPED", ObservedRuntimeState: "NEW",
		Policy: []byte(`{}`), CreatedAt: now, UpdatedAt: now}
	if err := s.CreateSandbox(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
}

func TestGrantsAreIdempotentAndRemovable(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	seedSandbox(t, s, "11111111-1111-4111-8111-111111111111", "a")
	seedSandbox(t, s, "22222222-2222-4222-8222-222222222222", "b")
	now := time.Now().UTC()
	all := &DeviceKey{ID: "k-all", Name: "desktop", PublicKey: "ssh-ed25519 AAAA1", Fingerprint: "SHA256:one", Scope: ScopeAllSandboxes, CreatedAt: now}
	one := &DeviceKey{ID: "k-one", Name: "macbook", PublicKey: "ssh-ed25519 AAAA2", Fingerprint: "SHA256:two", Scope: ScopeSandboxes, CreatedAt: now}
	for _, k := range []*DeviceKey{all, one} {
		if err := s.CreateDeviceKey(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddGrant(ctx, "k-one", "11111111-1111-4111-8111-111111111111", now); err != nil {
		t.Fatal(err)
	}
	if err := s.AddGrant(ctx, "k-one", "11111111-1111-4111-8111-111111111111", now); err != nil {
		t.Fatalf("re-adding a grant must be a no-op: %v", err)
	}
	grants, err := s.GrantsForKey(ctx, "k-one")
	if err != nil || len(grants) != 1 {
		t.Fatalf("grants = %v %v", grants, err)
	}
	// Which keys may reach a sandbox is resolved in AccessManager.Publish,
	// where the manifest is built; the store keeps the grants only.
	if err := s.RevokeDeviceKey(ctx, "k-all", now); err != nil {
		t.Fatal(err)
	}
	live, err := s.ListDeviceKeys(ctx, false)
	if err != nil || len(live) != 1 || live[0].ID != "k-one" {
		t.Fatalf("a revoked key must not be listed as live: %+v %v", live, err)
	}
	if err := s.RemoveGrantsForKey(ctx, "k-one"); err != nil {
		t.Fatal(err)
	}
	if g, _ := s.GrantsForKey(ctx, "k-one"); len(g) != 0 {
		t.Fatalf("grants after removal = %v", g)
	}
}

func TestPortLeasesAndGeneration(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	seedSandbox(t, s, "11111111-1111-4111-8111-111111111111", "a")
	seedSandbox(t, s, "22222222-2222-4222-8222-222222222222", "b")
	now := time.Now().UTC()
	if err := s.ReservePort(ctx, 22101, "11111111-1111-4111-8111-111111111111", now); err != nil {
		t.Fatal(err)
	}
	if err := s.ReservePort(ctx, 22101, "22222222-2222-4222-8222-222222222222", now); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("second sandbox must conflict, got %v", err)
	}
	// Moving a sandbox to a new port releases the old one.
	if err := s.ReservePort(ctx, 22102, "11111111-1111-4111-8111-111111111111", now); err != nil {
		t.Fatal(err)
	}
	leases, _ := s.PortLeases(ctx)
	if len(leases) != 1 || leases[22102] != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("leases = %v", leases)
	}
	if err := s.ReleasePort(ctx, 22102, "11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatal(err)
	}
	if leases, _ = s.PortLeases(ctx); len(leases) != 0 {
		t.Fatalf("leases after release = %v", leases)
	}
	g0, _ := s.AccessGeneration(ctx)
	g1, err := s.NextAccessGeneration(ctx)
	if err != nil || g0 != 0 || g1 != 1 {
		t.Fatalf("generation = %d %d %v", g0, g1, err)
	}
	g2, _ := s.NextAccessGeneration(ctx)
	if g2 != 2 {
		t.Fatalf("generation = %d", g2)
	}
}
