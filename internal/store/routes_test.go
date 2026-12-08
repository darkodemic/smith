package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestRoutesBelongToProfilesAndMigrateFromTheOldLink: migration 0027 moves
// the old auth_profiles.route_id link onto routes.profile_id (ADR-0032 D1);
// a profile then has one route per protocol, listed in protocol order, and
// loses them with a hard delete.
func TestRoutesBelongToProfilesAndMigrateFromTheOldLink(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "registry.db")
	old, err := openWithTarget(path, 25)
	if err != nil {
		t.Fatalf("openWithTarget(25): %v", err)
	}
	now := formatTime(time.Now())
	if _, err := old.db.Exec(`INSERT INTO routes (id, protocol, base_url, transport, created_at, updated_at) VALUES ('r1', 'anthropic-messages', 'https://llm.example', 'https', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := old.db.Exec(`INSERT INTO route_models (route_id, role, model) VALUES ('r1', 'primary', 'm1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := old.db.Exec(`INSERT INTO auth_profiles (id, alias, type, route_id, secret_ref, created_at, updated_at) VALUES ('p1', 'gw', 'api-key', 'r1', 'profile-p1', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	_ = old.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	routes, err := s.RoutesOf(ctx, "p1")
	if err != nil || len(routes) != 1 || routes[0].ID != "r1" || routes[0].ProfileID != "p1" || routes[0].Models["primary"] != "m1" {
		t.Fatalf("migrated routes = %+v %v", routes, err)
	}
	second := &Route{ID: "r2", ProfileID: "p1", Protocol: "openai-responses", BaseURL: "https://llm.example/v1", Transport: "https", Models: map[string]string{"primary": "m2"}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := s.CreateRoute(ctx, second); err != nil {
		t.Fatal(err)
	}
	dup := *second
	dup.ID = "r3"
	if err := s.CreateRoute(ctx, &dup); err == nil {
		t.Fatal("a second route for the same protocol must be refused")
	}
	if routes, err = s.RoutesOf(ctx, "p1"); err != nil || len(routes) != 2 || routes[0].Protocol != "anthropic-messages" || routes[1].Protocol != "openai-responses" {
		t.Fatalf("routes = %+v %v", routes, err)
	}
	if rt, err := s.RouteOf(ctx, "p1", "openai-responses"); err != nil || rt.ID != "r2" || rt.Models["primary"] != "m2" {
		t.Fatalf("RouteOf = %+v %v", rt, err)
	}
	if _, err := s.RouteOf(ctx, "p1", "nope"); !ErrNotFound(err) {
		t.Fatalf("missing protocol must be not found, got %v", err)
	}
	if err := s.DeleteRoute(ctx, "r2"); err != nil {
		t.Fatal(err)
	}
	if routes, _ = s.RoutesOf(ctx, "p1"); len(routes) != 1 {
		t.Fatalf("after delete = %+v", routes)
	}
	if err := s.DeleteAuthProfile(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if routes, _ = s.RoutesOf(ctx, "p1"); len(routes) != 0 {
		t.Fatalf("a deleted profile keeps routes: %+v", routes)
	}
}
