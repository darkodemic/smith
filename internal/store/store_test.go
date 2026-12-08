package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func sampleSandbox(id, name string) *Sandbox {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	return &Sandbox{
		ID: id, Name: name, Project: "demo", Backend: "docker-rootless", Profile: "container-headless",
		Network: "restricted-egress", ImageRef: "smith-runtime:ubuntu-26.04-v1", ImageDigest: "sha256:abc",
		WorkspaceVolume: "smith-" + id + "-workspace", HomeVolume: "smith-" + id + "-home",
		DesiredRuntimeState: "STOPPED", ObservedRuntimeState: "STOPPED", Policy: json.RawMessage(`{"x":1}`),
		CreatedAt: now, UpdatedAt: now,
	}
}

func TestOpenCreatesSchemaAtLatestVersion(t *testing.T) {
	s := openTemp(t)
	v, err := s.SchemaVersion(context.Background())
	if err != nil || v != latestSchemaVersion {
		t.Fatalf("SchemaVersion = %d, %v", v, err)
	}
}

func TestMigrationFromOlderSchemaCreatesBackup(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "registry.db")
	old, err := openWithTarget(path, 1)
	if err != nil {
		t.Fatalf("openWithTarget(1): %v", err)
	}
	// Insert with the v1 column set and the v1 table name: later schemas
	// added columns that the current CreateSandbox writes, and 0008 renamed
	// the table from sessions to sandboxes (ADR-0015).
	v1 := sampleSandbox("s1", "demo")
	if _, err := old.db.ExecContext(ctx, `INSERT INTO sessions (id, name, project, backend, profile, network, image_ref, image_digest,
		workspace_volume, home_volume, cache_volume, desired_runtime_state, observed_runtime_state, policy, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v1.ID, v1.Name, v1.Project, v1.Backend, v1.Profile, v1.Network, v1.ImageRef, v1.ImageDigest, v1.WorkspaceVolume, v1.HomeVolume,
		v1.CacheVolume, v1.DesiredRuntimeState, v1.ObservedRuntimeState, policyJSON(v1.Policy), formatTime(v1.CreatedAt), formatTime(v1.UpdatedAt)); err != nil {
		t.Fatalf("insert v1 session row: %v", err)
	}
	if v, _ := old.SchemaVersion(ctx); v != 1 {
		t.Fatalf("fixture version = %d", v)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open(upgrade): %v", err)
	}
	defer func() { _ = s.Close() }()
	if v, _ := s.SchemaVersion(ctx); v != latestSchemaVersion {
		t.Fatalf("upgraded version = %d", v)
	}
	if _, err := os.Stat(fmt.Sprintf("%s.bak-1-%d", path, latestSchemaVersion)); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	sess, err := s.GetSandboxByName(ctx, "demo")
	if err != nil || sess.ID != "s1" {
		t.Fatalf("data lost across migration: %v %v", sess, err)
	}
	if _, err := s.GetAccessBinding(ctx, "s1"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("new table must exist and be empty, got %v", err)
	}
}

func TestSandboxCRUD(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	sess := sampleSandbox("s1", "demo")
	if err := s.CreateSandbox(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSandbox(ctx, sampleSandbox("s2", "demo")); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate name must be a conflict, got %v", err)
	}
	if err := s.CreateSandbox(ctx, sampleSandbox("s1", "other")); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate id must be a conflict, got %v", err)
	}
	got, err := s.GetSandbox(ctx, "s1")
	if err != nil || got.Name != "demo" || string(got.Policy) != `{"x":1}` || !got.CreatedAt.Equal(sess.CreatedAt) {
		t.Fatalf("GetSandbox = %+v, %v", got, err)
	}
	if _, err := s.GetSandbox(ctx, "nope"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing sandbox must be not_found, got %v", err)
	}
	got.ObservedRuntimeState = "RUNNING"
	got.Name = "renamed"
	got.UpdatedAt = got.UpdatedAt.Add(time.Minute)
	if err := s.UpdateSandbox(ctx, got); err != nil {
		t.Fatal(err)
	}
	again, err := s.GetSandboxByName(ctx, "renamed")
	if err != nil || again.ObservedRuntimeState != "RUNNING" || again.ID != "s1" {
		t.Fatalf("rename lost identity: %+v %v", again, err)
	}
	if err := s.CreateSandbox(ctx, sampleSandbox("s2", "second")); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListSandboxes(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "renamed" || list[1].Name != "second" {
		t.Fatalf("ListSandboxes = %v, %v", list, err)
	}
	if err := s.UpdateSandbox(ctx, sampleSandbox("ghost", "ghost")); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("update of missing sandbox must be not_found, got %v", err)
	}
}

func TestDeleteSandboxCascadesBindingsAndRuns(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.CreateSandbox(ctx, sampleSandbox("s1", "demo")); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.UpsertAgentBinding(ctx, &AgentBinding{SandboxID: "s1", Adapter: "fake", NativeSessionID: "n1", DesiredAgentState: "NONE", ObservedAgentState: "NONE", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, &Run{ID: "r1", SandboxID: "s1", RuntimeID: "c1", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertAccessBinding(ctx, &AccessBinding{SandboxID: "s1", State: "READY", EndpointPort: 22101, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTerminalBinding(ctx, &TerminalBinding{SandboxID: "s1", Provider: "herdr-tui", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSandbox(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAgentBinding(ctx, "s1"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("agent binding should cascade, got %v", err)
	}
	if _, err := s.LatestRun(ctx, "s1"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("runs should cascade, got %v", err)
	}
	if _, err := s.GetAccessBinding(ctx, "s1"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("access binding should cascade, got %v", err)
	}
	if _, err := s.GetTerminalBinding(ctx, "s1"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("terminal binding should cascade, got %v", err)
	}
	if err := s.DeleteSandbox(ctx, "s1"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("second delete must be not_found, got %v", err)
	}
}

func TestRunsAndBindings(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.CreateSandbox(ctx, sampleSandbox("s1", "demo")); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 9, 5, 10, 0, 0, 0, time.UTC)
	if err := s.CreateRun(ctx, &Run{ID: "r1", SandboxID: "s1", RuntimeID: "c1", StartedAt: t0, EffectivePolicy: json.RawMessage(`{"p":1}`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, &Run{ID: "r2", SandboxID: "s1", RuntimeID: "c2", StartedAt: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	latest, err := s.LatestRun(ctx, "s1")
	if err != nil || latest.ID != "r2" {
		t.Fatalf("LatestRun = %+v, %v", latest, err)
	}
	stopped := t0.Add(2 * time.Hour)
	code := 137
	latest.StoppedAt = &stopped
	latest.ExitCode = &code
	latest.OOMKilled = true
	latest.UncleanStop = true
	if err := s.UpdateRun(ctx, latest); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun(ctx, "r2")
	if err != nil || got.ExitCode == nil || *got.ExitCode != 137 || !got.OOMKilled || !got.UncleanStop || got.StoppedAt == nil || !got.StoppedAt.Equal(stopped) {
		t.Fatalf("GetRun = %+v, %v", got, err)
	}
	runs, err := s.ListRuns(ctx, "s1")
	if err != nil || len(runs) != 2 || runs[0].ID != "r2" || string(runs[1].EffectivePolicy) != `{"p":1}` {
		t.Fatalf("ListRuns = %v, %v", runs, err)
	}

	b := &AgentBinding{SandboxID: "s1", Adapter: "fake", Version: "1", NativeSessionID: "n1", NativeSource: "adapter", LaunchConfig: json.RawMessage(`{"pid":3}`), DesiredAgentState: "RUNNING", ObservedAgentState: "STARTING", UpdatedAt: t0}
	if err := s.UpsertAgentBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	b.ObservedAgentState = "RUNNING"
	if err := s.UpsertAgentBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	gb, err := s.GetAgentBinding(ctx, "s1")
	if err != nil || gb.ObservedAgentState != "RUNNING" || gb.NativeSessionID != "n1" || string(gb.LaunchConfig) != `{"pid":3}` {
		t.Fatalf("GetAgentBinding = %+v, %v", gb, err)
	}
}

func TestDeviceKeys(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Now()
	k := &DeviceKey{ID: "k1", Name: "macbook", PublicKey: "ssh-ed25519 AAAA", Fingerprint: "SHA256:abc", Scope: "sandbox:demo", CreatedAt: now}
	if err := s.CreateDeviceKey(ctx, k); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateDeviceKey(ctx, &DeviceKey{ID: "k2", Name: "other", PublicKey: "x", Fingerprint: "SHA256:abc", Scope: "all", CreatedAt: now}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate fingerprint must be a conflict, got %v", err)
	}
	if err := s.CreateDeviceKey(ctx, &DeviceKey{ID: "k3", Name: "macbook", PublicKey: "x", Fingerprint: "SHA256:def", Scope: "all", CreatedAt: now}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate name must be a conflict, got %v", err)
	}
	if err := s.CreateDeviceKey(ctx, &DeviceKey{ID: "k4", Name: "desktop", PublicKey: "y", Fingerprint: "SHA256:ghi", Scope: "all", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeDeviceKey(ctx, "k1", now); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeDeviceKey(ctx, "k1", now.Add(time.Hour)); err != nil {
		t.Fatalf("second revoke must succeed: %v", err)
	}
	got, err := s.GetDeviceKeyByName(ctx, "macbook")
	if err != nil || got.RevokedAt == nil || !got.RevokedAt.Equal(now.UTC().Truncate(time.Nanosecond)) {
		t.Fatalf("revoked key = %+v, %v", got, err)
	}
	active, err := s.ListDeviceKeys(ctx, false)
	if err != nil || len(active) != 1 || active[0].Name != "desktop" {
		t.Fatalf("active keys = %v, %v", active, err)
	}
	all, err := s.ListDeviceKeys(ctx, true)
	if err != nil || len(all) != 2 {
		t.Fatalf("all keys = %v, %v", all, err)
	}
	if err := s.RevokeDeviceKey(ctx, "missing", now); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("revoke of missing key must be not_found, got %v", err)
	}
}

func TestOperationsJournalAndIdempotency(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Now()
	op := &Operation{ID: "op1", Kind: "start", SandboxID: "s1", Principal: "uid:1000", IdempotencyKey: "k-1", State: OpQueued, Request: json.RawMessage(`{"name":"demo"}`), CreatedAt: now, UpdatedAt: now}
	if err := s.CreateOperation(ctx, op); err != nil {
		t.Fatal(err)
	}
	dup := *op
	dup.ID = "op2"
	if err := s.CreateOperation(ctx, &dup); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate idempotency key must be a conflict, got %v", err)
	}
	noKey1 := &Operation{ID: "op3", Kind: "list", State: OpSucceeded, CreatedAt: now, UpdatedAt: now}
	noKey2 := &Operation{ID: "op4", Kind: "list", State: OpSucceeded, CreatedAt: now, UpdatedAt: now}
	if err := s.CreateOperation(ctx, noKey1); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateOperation(ctx, noKey2); err != nil {
		t.Fatalf("operations without a key must not collide: %v", err)
	}
	if err := s.UpdateOperation(ctx, "op1", OpSucceeded, json.RawMessage(`{"ok":true}`), nil, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetOperationByKey(ctx, "k-1")
	if err != nil || got.State != OpSucceeded || string(got.Result) != `{"ok":true}` || got.ID != "op1" {
		t.Fatalf("GetOperationByKey = %+v, %v", got, err)
	}
	if _, err := s.GetOperationByKey(ctx, "nope"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing key must be not_found, got %v", err)
	}
	running := &Operation{ID: "op5", Kind: "stop", SandboxID: "s1", State: OpRunning, CreatedAt: now, UpdatedAt: now}
	if err := s.CreateOperation(ctx, running); err != nil {
		t.Fatal(err)
	}
	n, err := s.FailInFlightOperations(ctx, json.RawMessage(`{"category":"internal","message":"restart"}`), now)
	if err != nil || n != 1 {
		t.Fatalf("FailInFlightOperations = %d, %v", n, err)
	}
	failed, err := s.GetOperation(ctx, "op5")
	if err != nil || failed.State != OpFailed || len(failed.Error) == 0 {
		t.Fatalf("op5 = %+v, %v", failed, err)
	}
	list, err := s.ListOperations(ctx, "s1", 10)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListOperations = %v, %v", list, err)
	}
}

func TestLocksExpireAndConflict(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	if err := s.AcquireLock(ctx, "s1", "daemon-a/op1", now, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.AcquireLock(ctx, "s1", "daemon-b/op2", now.Add(10*time.Second), time.Minute); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("live lock by another holder must conflict, got %v", err)
	}
	if err := s.AcquireLock(ctx, "s1", "daemon-a/op1", now.Add(10*time.Second), time.Minute); err != nil {
		t.Fatalf("same holder must re-acquire: %v", err)
	}
	if err := s.AcquireLock(ctx, "s1", "daemon-b/op2", now.Add(2*time.Minute), time.Minute); err != nil {
		t.Fatalf("expired lock must be taken over: %v", err)
	}
	l, err := s.GetLock(ctx, "s1")
	if err != nil || l.Holder != "daemon-b/op2" {
		t.Fatalf("GetLock = %+v, %v", l, err)
	}
	if err := s.ReleaseLock(ctx, "s1", "daemon-a/op1"); err != nil {
		t.Fatal(err)
	}
	if l, err := s.GetLock(ctx, "s1"); err != nil || l.Holder != "daemon-b/op2" {
		t.Fatalf("release by non-holder must not remove lock: %+v %v", l, err)
	}
	if err := s.ReleaseLock(ctx, "s1", "daemon-b/op2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetLock(ctx, "s1"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("released lock must be gone, got %v", err)
	}
	if err := s.AcquireLock(ctx, "s2", "x", now, time.Minute); err != nil {
		t.Fatal(err)
	}
	n, err := s.ExpireLocks(ctx, now.Add(time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("ExpireLocks = %d, %v", n, err)
	}
}

func TestOpenRejectsEmptyPathAndNewerSchema(t *testing.T) {
	if _, err := Open(""); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("empty path: %v", err)
	}
	path := filepath.Join(t.TempDir(), "registry.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (99, 'future', 'x')`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, err := Open(path); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("newer schema must be precondition_failed, got %v", err)
	}
}

// latestSchemaVersion tracks the highest numbered migration in migrations/.
const latestSchemaVersion = 27

func TestClearLocksReleasesEverything(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	now := time.Now()
	for _, id := range []string{"a", "b"} {
		if err := s.CreateSandbox(ctx, sampleSandbox(id, "s-"+id)); err != nil {
			t.Fatal(err)
		}
		if err := s.AcquireLock(ctx, id, "old-daemon/op", now, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.ClearLocks(ctx)
	if err != nil || n != 2 {
		t.Fatalf("ClearLocks = %d %v", n, err)
	}
	if _, err := s.GetLock(ctx, "a"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("lock must be gone, got %v", err)
	}
}

func TestOpenKeepsTheRegistryPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.sqlite")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("registry mode = %o, want 600: the parent directory is traversable by other accounts", info.Mode().Perm())
	}
}
