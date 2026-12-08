package sandbox

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

const (
	testHostUUID = "99999999-9999-4999-8999-999999999999"
	sessA        = "11111111-1111-4111-8111-111111111111"
	sessB        = "22222222-2222-4222-8222-222222222222"
)

type fakeLauncher struct {
	mu        sync.Mutex
	nextPID   int
	alive     map[int]bool
	specs     []RelaySpec
	hups      []int
	failStart bool
}

func newFakeLauncher() *fakeLauncher { return &fakeLauncher{nextPID: 4000, alive: map[int]bool{}} }

func (f *fakeLauncher) Start(_ context.Context, spec RelaySpec) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failStart {
		return 0, ops.New(ops.CategoryBackend, "relay refused")
	}
	f.nextPID++
	f.alive[f.nextPID] = true
	f.specs = append(f.specs, spec)
	_ = os.WriteFile(spec.ReadyFile, []byte("ok"), 0o600)
	return f.nextPID, nil
}

func (f *fakeLauncher) Alive(pid int, _ string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.alive[pid]
}

func (f *fakeLauncher) Disconnect(pid int, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hups = append(f.hups, pid)
	return nil
}

func (f *fakeLauncher) Stop(pid int, _ string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.alive, pid)
	return nil
}

func newTestManager(t *testing.T) (*AccessManager, *store.Store, *fakeLauncher) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Default()
	cfg.Access.HostPortPool = []int{22100, 22110}
	fl := newFakeLauncher()
	m, err := NewAccessManager(AccessOptions{
		Store: st, StateDir: dir, HostUUID: testHostUUID, Config: cfg, Launcher: fl,
		Handshake: func(context.Context, int, ssh.PublicKey) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return m, st, fl
}

func seedInteractive(t *testing.T, st *store.Store, id, name string) *store.Sandbox {
	t.Helper()
	now := time.Now().UTC()
	sess := &store.Sandbox{ID: id, Name: name, Backend: "docker-rootless", Profile: string(backend.ProfileInteractive), Network: "restricted-egress",
		ImageRef: "img", WorkspaceVolume: "w-" + id, HomeVolume: "h-" + id, DesiredRuntimeState: "STOPPED", ObservedRuntimeState: "NEW",
		Policy: []byte(`{}`), CreatedAt: now, UpdatedAt: now}
	if err := st.CreateSandbox(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	return sess
}

func deviceKeyLine(t *testing.T, comment string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, _ := ssh.NewPublicKey(pub)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " " + comment
}

func TestAccessLifecycle(t *testing.T) {
	m, st, fl := newTestManager(t)
	ctx := context.Background()
	sess := seedInteractive(t, st, sessA, "demo")
	seedInteractive(t, st, sessB, "other")

	id, err := m.EnsureIdentity(ctx, sessA)
	if err != nil {
		t.Fatal(err)
	}
	again, err := m.EnsureIdentity(ctx, sessA)
	if err != nil || again.Fingerprint != id.Fingerprint {
		t.Fatalf("identity must be stable: %v %v", err, again)
	}
	if _, err := m.EnsureIdentity(ctx, sessB); err != nil {
		t.Fatal(err)
	}
	mounts := m.Mounts(sessA)
	if len(mounts) != 2 || mounts[0].ContainerPath != IdentityMountPath || !strings.HasPrefix(mounts[0].HostPath, m.stateDir) {
		t.Fatalf("mounts = %+v", mounts)
	}

	// Keys: one for all sandboxes, one granted to demo only.
	if _, err := m.AddKey(ctx, "desktop", deviceKeyLine(t, "desktop"), nil, true); err != nil {
		t.Fatal(err)
	}
	mac, err := m.AddKey(ctx, "macbook", deviceKeyLine(t, "macbook"), []string{sessA}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.AddKey(ctx, "bad", "restrict ssh-ed25519 AAAA x", []string{sessA}, false); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("options in key must be refused: %v", err)
	}
	if _, err := m.AddKey(ctx, "both", deviceKeyLine(t, "x"), []string{sessA}, true); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("both scope flags must be refused: %v", err)
	}
	if _, err := m.AddKey(ctx, "macbook", deviceKeyLine(t, "dup"), []string{sessA}, false); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate device name must conflict: %v", err)
	}

	// Before Enable there are no grants in the manifest (sandbox not ready).
	man, err := access.ReadManifest(m.ManifestPath(), access.DefaultMaxManifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range man.Entries {
		if len(e.Grants) != 0 {
			t.Fatalf("no sandbox is ready yet, grants = %+v", e)
		}
	}

	binding, err := m.Enable(ctx, sess, backend.RuntimeRef{ID: "ctr-1", SandboxID: sessA, RunID: "run-1"})
	if err != nil {
		t.Fatal(err)
	}
	if binding.State != string(AccessReady) || binding.EndpointPort < 22100 || binding.EndpointPort > 22110 {
		t.Fatalf("binding = %+v", binding)
	}
	if len(fl.specs) != 1 || fl.specs[0].Port != binding.EndpointPort || fl.specs[0].ContainerID != "ctr-1" {
		t.Fatalf("relay spec = %+v", fl.specs)
	}
	if !m.RelayAlive(sessA) {
		t.Fatal("relay must be alive after Enable")
	}
	man, _ = access.ReadManifest(m.ManifestPath(), access.DefaultMaxManifestBytes)
	pol := access.Policy{GatewayAccount: "smith-gateway", AllowedHost: "127.0.0.1", PortPool: [2]int{22100, 22999}, MaxBytes: 1 << 20, ManifestPath: "/x/m.json"}
	if err := man.Validate(pol); err != nil {
		t.Fatalf("published manifest invalid: %v", err)
	}
	macType, macB64, _ := strings.Cut(mac.PublicKey, " ")
	lines, err := access.GatewayLines(man, pol, macType, macB64)
	if err != nil || len(lines) != 1 || !strings.Contains(lines[0], `permitopen="127.0.0.1:`+strconv.Itoa(binding.EndpointPort)+`"`) {
		t.Fatalf("gateway lines = %q %v", lines, err)
	}
	ak, err := os.ReadFile(filepath.Join(m.accessDir(sessA), "authorized_keys"))
	if err != nil || !strings.Contains(string(ak), "macbook") || !strings.Contains(string(ak), "desktop") {
		t.Fatalf("authorized_keys = %q %v", ak, err)
	}
	akB, _ := os.ReadFile(filepath.Join(m.accessDir(sessB), "authorized_keys"))
	if strings.Contains(string(akB), "ssh-ed25519") {
		t.Fatalf("disabled sandbox must have no keys: %q", akB)
	}

	// Describe exposes both sandboxes; only demo is running.
	desc, err := m.Describe(ctx)
	if err != nil || len(desc.Sandboxes) != 2 {
		t.Fatalf("describe = %+v %v", desc, err)
	}
	for _, d := range desc.Sandboxes {
		if d.HostKeyAlias != access.HostKeyAlias(testHostUUID, d.SandboxID) || !strings.HasPrefix(d.HostKeyLine, d.HostKeyAlias+" ssh-ed25519 ") {
			t.Fatalf("descriptor = %+v", d)
		}
		if d.SandboxID == sessA && (!d.Running || d.Port != binding.EndpointPort) {
			t.Fatalf("demo descriptor = %+v", d)
		}
		if d.SandboxID == sessB && d.Running {
			t.Fatalf("other must not be running: %+v", d)
		}
	}

	// Revoke without disconnect keeps the relay; with disconnect signals it.
	res, err := m.RevokeKey(ctx, "desktop", false)
	if err != nil || res.DisconnectedCount != 0 || !strings.Contains(res.Note, "stay open") {
		t.Fatalf("revoke = %+v %v", res, err)
	}
	if _, err := m.RevokeKey(ctx, "desktop", false); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("double revoke: %v", err)
	}
	man, _ = access.ReadManifest(m.ManifestPath(), access.DefaultMaxManifestBytes)
	if len(man.Entries) != 1 || man.Entries[0].Device != "macbook" {
		t.Fatalf("manifest after revoke = %+v", man.Entries)
	}
	res, err = m.RevokeKey(ctx, "macbook", true)
	if err != nil || res.DisconnectedCount != 1 || len(fl.hups) != 1 {
		t.Fatalf("revoke with disconnect = %+v %v hups=%v", res, err, fl.hups)
	}
	keys, _ := m.ListKeys(ctx)
	if len(keys) != 2 || !keys[0].Revoked || !keys[1].Revoked {
		t.Fatalf("keys = %+v", keys)
	}

	// Disable stops the relay and clears grants; the lease stays for reuse.
	if err := m.Disable(ctx, sessA); err != nil {
		t.Fatal(err)
	}
	if m.RelayAlive(sessA) {
		t.Fatal("relay must be stopped after Disable")
	}
	leases, _ := st.PortLeases(ctx)
	if leases[binding.EndpointPort] != sessA {
		t.Fatalf("lease must survive Disable: %v", leases)
	}
	if _, err := m.Disconnect(ctx, sessA); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("disconnect without relay must be unsupported: %v", err)
	}

	// Re-enable reuses the same port and the same host key (A24 shape).
	binding2, err := m.Enable(ctx, sess, backend.RuntimeRef{ID: "ctr-2", SandboxID: sessA, RunID: "run-2"})
	if err != nil || binding2.EndpointPort != binding.EndpointPort || binding2.HostKeyFingerprint != id.Fingerprint {
		t.Fatalf("re-enable = %+v %v", binding2, err)
	}

	// Purge removes identity, access files and the lease.
	if err := m.Purge(ctx, sessA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.identityDir(sessA)); !os.IsNotExist(err) {
		t.Fatal("identity dir must be removed by purge")
	}
	if leases, _ := st.PortLeases(ctx); len(leases) != 0 {
		t.Fatalf("lease must be released by purge: %v", leases)
	}
}

func TestEnableFailsClosedOnHostKeyMismatchAndRelayFailure(t *testing.T) {
	m, st, fl := newTestManager(t)
	ctx := context.Background()
	sess := seedInteractive(t, st, sessA, "demo")
	if _, err := m.EnsureIdentity(ctx, sessA); err != nil {
		t.Fatal(err)
	}
	m.handshake = func(context.Context, int, ssh.PublicKey) error {
		return ops.New(ops.CategoryPolicy, "sandbox sshd presented a host key that does not match the sandbox identity")
	}
	if _, err := m.Enable(ctx, sess, backend.RuntimeRef{ID: "c", SandboxID: sessA, RunID: "r"}); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("mismatch must fail closed, got %v", err)
	}
	if m.RelayAlive(sessA) {
		t.Fatal("relay must be stopped after a failed handshake")
	}
	b, _ := st.GetAccessBinding(ctx, sessA)
	if b.State != string(AccessDisabled) {
		t.Fatalf("binding state = %s", b.State)
	}
	fl.failStart = true
	m.handshake = func(context.Context, int, ssh.PublicKey) error { return nil }
	if _, err := m.Enable(ctx, sess, backend.RuntimeRef{ID: "c", SandboxID: sessA, RunID: "r"}); ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("relay failure must surface, got %v", err)
	}
}

// TestAllSandboxesKeyCoversASandboxCreatedLater is the property an operator
// relies on to register a device once: a key with the all-sandboxes scope
// reaches sandboxes that did not exist when it was registered, without any
// per-sandbox command. The scope is resolved against the live sandboxes every
// time the manifest is rebuilt, so nothing has to remember the key.
func TestAllSandboxesKeyCoversASandboxCreatedLater(t *testing.T) {
	m, st, _ := newTestManager(t)
	ctx := context.Background()

	// An existing sandbox, so the second key below has something to be
	// granted to; the point of the test is the sandbox created after both.
	seedInteractive(t, st, sessA, "first")
	if _, err := m.AddKey(ctx, "laptop", deviceKeyLine(t, "laptop"), nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AddKey(ctx, "phone", deviceKeyLine(t, "phone"), []string{sessA}, false); err != nil {
		t.Fatal(err)
	}

	// A sandbox created afterwards.
	later := seedInteractive(t, st, sessB, "later")
	if _, err := m.EnsureIdentity(ctx, sessB); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Enable(ctx, later, backend.RuntimeRef{ID: "ctr-later", SandboxID: sessB, RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}

	ak, err := os.ReadFile(filepath.Join(m.accessDir(sessB), "authorized_keys"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ak), "laptop") {
		t.Fatalf("an all-sandboxes key must reach a later sandbox: %q", ak)
	}
	// A key granted to another sandbox explicitly must not follow along.
	if strings.Contains(string(ak), "phone") {
		t.Fatalf("an explicit grant must stay on its sandbox: %q", ak)
	}

	// Revoking it takes it out of the later sandbox too, without touching
	// that sandbox otherwise.
	if _, err := m.RevokeKey(ctx, "laptop", false); err != nil {
		t.Fatal(err)
	}
	ak, err = os.ReadFile(filepath.Join(m.accessDir(sessB), "authorized_keys"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ak), "laptop") {
		t.Fatalf("a revoked key must be gone from the sandbox: %q", ak)
	}
}
