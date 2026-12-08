package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// interactiveHarness extends the fake-backend harness with an access manager
// so the interactive profile can be exercised without Docker or sshd.
type interactiveHarness struct {
	*harness
	am       *AccessManager
	launcher *fakeLauncher
	stateDir string
}

func newInteractiveHarness(t *testing.T) *interactiveHarness {
	t.Helper()
	h := newHarness(t)
	h.cfg.SandboxDefaults.Profile = string(backend.ProfileInteractive)
	h.cfg.Access.HostPortPool = []int{22100, 22110}
	// The fake backend, like the real one, only accepts mounts from under the
	// daemon state directory.
	stateDir := filepath.Join(t.TempDir(), "smith")
	fl := newFakeLauncher()
	am, err := NewAccessManager(AccessOptions{Store: h.st, StateDir: stateDir, HostUUID: testHostUUID, Config: h.cfg, Launcher: fl,
		Handshake: func(context.Context, int, ssh.PublicKey) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	h.svc = h.newServiceWithAccess(h.st, am)
	return &interactiveHarness{harness: h, am: am, launcher: fl, stateDir: stateDir}
}

func (h *harness) newServiceWithAccess(st *store.Store, am *AccessManager) *Service {
	h.t.Helper()
	svc, err := New(Options{Store: st, Backend: h.be, Adapters: h.svc.adapters, Config: h.cfg, Access: am,
		Holder: "test-daemon", AgentStopGrace: h.svc.agentStopGrace, PollInterval: h.svc.pollInterval, StopGrace: h.svc.stopGrace})
	if err != nil {
		h.t.Fatal(err)
	}
	return svc
}

func TestInteractiveProfileIsRefusedWithoutAccessManager(t *testing.T) {
	h := newHarness(t)
	// Interactive is the operator default here; the service still has no
	// access manager, so it must refuse rather than start without SSH.
	h.cfg.SandboxDefaults.Profile = string(backend.ProfileInteractive)
	_, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake"})
	if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("interactive without access manager must be precondition_failed, got %v", err)
	}
}

// TestInteractiveRuntimeKeepsKillForTheSupervisor pins the service parent's
// capability set: sshd's four plus KILL, so that the supervisor can stop the
// Herdr server it started as dev (ADR-0029, T-0002). Anything else stays
// dropped.
func TestInteractiveRuntimeKeepsKillForTheSupervisor(t *testing.T) {
	h := newInteractiveHarness(t)
	h.create("demo")
	started := h.start("demo", true)
	rt := h.be.Runtime(started.Run.RuntimeID)
	if rt == nil {
		t.Fatal("no runtime after start")
	}
	got := append([]string(nil), rt.Spec.ServiceCapabilities...)
	sort.Strings(got)
	if strings.Join(got, ",") != "CHOWN,KILL,SETGID,SETUID,SYS_CHROOT" {
		t.Fatalf("interactive service capabilities = %v", rt.Spec.ServiceCapabilities)
	}
}

func TestInteractiveLifecycleWiresAccess(t *testing.T) {
	h := newInteractiveHarness(t)
	created := h.create("demo")
	if created.Access == nil || created.Access.HostKeyFingerprint == "" || created.Access.State != string(AccessNone) {
		t.Fatalf("create must record the host identity: %+v", created.Access)
	}
	if !h.am.HasIdentity(created.Sandbox.ID) {
		t.Fatal("identity must exist on disk after create")
	}
	if h.be.CallCount("Provision") != 0 {
		t.Fatal("create must not provision")
	}

	// A key registered before the first start is granted once the sandbox runs.
	key, err := h.svc.AccessKeyAdd(h.ctx, controlapi.AccessKeyAddParams{Device: "macbook", PublicKey: deviceKeyLine(t, "mac"), Sandboxes: []string{"demo"}})
	if err != nil || len(key.Sandboxes) != 1 || key.Sandboxes[0] != "demo" {
		t.Fatalf("AccessKeyAdd = %+v %v", key, err)
	}
	if _, err := h.svc.AccessKeyAdd(h.ctx, controlapi.AccessKeyAddParams{Device: "ghost", PublicKey: deviceKeyLine(t, "g"), Sandboxes: []string{"nope"}}); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("grant to unknown sandbox must be not_found, got %v", err)
	}

	started := h.start("demo", true)
	if started.Access == nil || started.Access.State != string(AccessReady) || started.Access.EndpointPort < 22100 {
		t.Fatalf("access after start = %+v", started.Access)
	}
	rt := h.be.Runtime(started.Run.RuntimeID)
	if rt == nil || len(rt.Spec.Mounts) != 2 || rt.Spec.Mounts[0].ContainerPath != IdentityMountPath || rt.Spec.Mounts[1].ContainerPath != AccessMountPath {
		t.Fatalf("interactive runtime must carry the identity and access mounts: %+v", rt)
	}
	if len(h.launcher.specs) != 1 || h.launcher.specs[0].ContainerID != started.Run.RuntimeID || h.launcher.specs[0].Port != started.Access.EndpointPort {
		t.Fatalf("relay spec = %+v", h.launcher.specs)
	}
	ak, err := os.ReadFile(filepath.Join(h.stateDir, "sandboxes", created.Sandbox.ID, "access", "authorized_keys"))
	if err != nil || !strings.Contains(string(ak), "macbook") {
		t.Fatalf("authorized_keys after start = %q %v", ak, err)
	}
	desc, err := h.svc.AccessDescribe(h.ctx)
	if err != nil || len(desc.Sandboxes) != 1 || !desc.Sandboxes[0].Running || desc.Sandboxes[0].Port != started.Access.EndpointPort || desc.Sandboxes[0].Workspace != "/workspace" {
		t.Fatalf("describe = %+v %v", desc, err)
	}
	rows, _ := h.svc.List(h.ctx)
	if len(rows) != 1 || rows[0].Access != string(AccessReady) {
		t.Fatalf("list access column = %+v", rows)
	}

	// Lockdown signals the relay; the daemon reports what it did, not more.
	dres, err := h.svc.AccessDisconnect(h.ctx, "demo")
	if err != nil || dres.Count != 1 || len(h.launcher.hups) != 1 {
		t.Fatalf("disconnect = %+v %v hups=%v", dres, err, h.launcher.hups)
	}

	// Stop withdraws grants and the relay but keeps the lease and identity.
	stopped := h.stop("demo")
	if stopped.Access.State != string(AccessDisabled) || h.am.RelayAlive(created.Sandbox.ID) {
		t.Fatalf("access after stop = %+v alive=%v", stopped.Access, h.am.RelayAlive(created.Sandbox.ID))
	}
	ak, _ = os.ReadFile(filepath.Join(h.stateDir, "sandboxes", created.Sandbox.ID, "access", "authorized_keys"))
	if strings.Contains(string(ak), "ssh-ed25519") {
		t.Fatalf("stopped sandbox must have no keys: %q", ak)
	}
	leases, _ := h.st.PortLeases(h.ctx)
	if leases[started.Access.EndpointPort] != created.Sandbox.ID {
		t.Fatalf("lease must survive stop: %v", leases)
	}
	if _, err := h.svc.AccessDisconnect(h.ctx, "demo"); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("disconnect without relay must be unsupported, got %v", err)
	}

	// Destroy without purge and recreate: same port and host key (A24).
	if _, err := h.svc.Destroy(h.ctx, h.oc(), "demo", DestroyOptions{}); err != nil {
		t.Fatal(err)
	}
	again := h.start("demo", true)
	if again.Access.EndpointPort != started.Access.EndpointPort || again.Access.HostKeyFingerprint != created.Access.HostKeyFingerprint {
		t.Fatalf("recreate changed access identity: %+v -> %+v", started.Access, again.Access)
	}
	if again.Run.RuntimeID == started.Run.RuntimeID {
		t.Fatal("recreate must produce a new runtime")
	}
	h.stop("demo")

	// Revoke keeps the row for audit; list reports it.
	rres, err := h.svc.AccessKeyRevoke(h.ctx, controlapi.AccessKeyRevokeParams{Device: "macbook"})
	if err != nil || rres.Generation == 0 {
		t.Fatalf("revoke = %+v %v", rres, err)
	}
	keys, _ := h.svc.AccessKeyList(h.ctx)
	if len(keys) != 1 || !keys[0].Revoked {
		t.Fatalf("keys = %+v", keys)
	}

	// Purge removes identity, access files and the lease.
	res, err := h.svc.Destroy(h.ctx, h.oc(), "demo", DestroyOptions{Purge: true})
	if err != nil || !res.SandboxDeleted || !res.IdentityRemoved {
		t.Fatalf("purge = %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(h.stateDir, "sandboxes", created.Sandbox.ID)); !os.IsNotExist(err) {
		t.Fatal("purge must remove the sandbox access state directory")
	}
	if leases, _ := h.st.PortLeases(h.ctx); len(leases) != 0 {
		t.Fatalf("purge must release the lease: %v", leases)
	}
	man, err := access.ReadManifest(h.am.ManifestPath(), access.DefaultMaxManifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range man.Entries {
		if len(e.Grants) != 0 {
			t.Fatalf("manifest still grants a purged sandbox: %+v", e)
		}
	}
}

func TestStartFailsClosedWhenAccessCannotBeEnabled(t *testing.T) {
	h := newInteractiveHarness(t)
	created := h.create("demo")
	h.am.handshake = func(context.Context, int, ssh.PublicKey) error {
		return ops.New(ops.CategoryPolicy, "sandbox sshd presented a host key that does not match the sandbox identity")
	}
	_, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true})
	if ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("host key mismatch must fail the start as policy_denied, got %v", err)
	}
	info, _ := h.svc.Inspect(h.ctx, "demo")
	if info.Sandbox.ObservedRuntimeState != string(RuntimeFailed) {
		t.Fatalf("runtime must be FAILED after a refused access enable, got %s", info.Sandbox.ObservedRuntimeState)
	}
	if info.Runtime == nil || info.Runtime.State == backend.RuntimeRunning {
		t.Fatalf("runtime must be stopped, got %+v", info.Runtime)
	}
	if info.Access.State != string(AccessDisabled) || h.am.RelayAlive(created.Sandbox.ID) {
		t.Fatalf("access must be disabled with no relay: %+v", info.Access)
	}
	if info.Run == nil || !info.Run.UncleanStop {
		t.Fatalf("run must be recorded as unclean: %+v", info.Run)
	}

	// After the cause is fixed, start works again from FAILED.
	h.am.handshake = func(context.Context, int, ssh.PublicKey) error { return nil }
	started := h.start("demo", true)
	if started.Access.State != string(AccessReady) {
		t.Fatalf("access after recovery = %+v", started.Access)
	}
}

func TestReconcileRestartsDeadRelayAndDisablesStoppedAccess(t *testing.T) {
	h := newInteractiveHarness(t)
	created := h.create("demo")
	started := h.start("demo", true)
	pid := h.launcher.specs[0]
	_ = pid
	// Simulate the relay dying while the runtime keeps running.
	h.launcher.mu.Lock()
	for p := range h.launcher.alive {
		delete(h.launcher.alive, p)
	}
	h.launcher.mu.Unlock()
	if h.am.RelayAlive(created.Sandbox.ID) {
		t.Fatal("test setup: relay should be dead")
	}
	report, err := h.svc.Reconcile(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Sandboxes) != 1 || report.Sandboxes[0].AccessObserved != AccessReady || report.Sandboxes[0].AccessError != "" {
		t.Fatalf("reconcile = %+v", report.Sandboxes)
	}
	if !h.am.RelayAlive(created.Sandbox.ID) || len(h.launcher.specs) != 2 || h.launcher.specs[1].Port != started.Access.EndpointPort {
		t.Fatalf("relay must be restarted on the same port: alive=%v specs=%+v", h.am.RelayAlive(created.Sandbox.ID), h.launcher.specs)
	}

	// Runtime disappears externally: reconcile disables access.
	h.be.RemoveRuntimeExternally(started.Run.RuntimeID)
	report, err = h.svc.Reconcile(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.Sandboxes[0].Observed != RuntimeStopped || report.Sandboxes[0].AccessObserved != AccessDisabled || h.am.RelayAlive(created.Sandbox.ID) {
		t.Fatalf("reconcile after runtime loss = %+v alive=%v", report.Sandboxes[0], h.am.RelayAlive(created.Sandbox.ID))
	}
}

func TestReconcileKeepsAccessOfPausedRuntimeAndStepsAsideUnderLock(t *testing.T) {
	h := newInteractiveHarness(t)
	created := h.create("demo")
	started := h.start("demo", true)
	ref := backend.RuntimeRef{ID: started.Run.RuntimeID, SandboxID: created.Sandbox.ID, RunID: started.Run.ID}
	if err := h.be.Pause(h.ctx, ref); err != nil {
		t.Fatal(err)
	}
	sess, _ := h.st.GetSandbox(h.ctx, created.Sandbox.ID)
	sess.ObservedRuntimeState = string(RuntimePaused)
	if err := h.st.UpdateSandbox(h.ctx, sess); err != nil {
		t.Fatal(err)
	}
	report, err := h.svc.Reconcile(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.Sandboxes[0].Observed != RuntimePaused || report.Sandboxes[0].AccessObserved != AccessReady || !h.am.RelayAlive(created.Sandbox.ID) {
		t.Fatalf("paused runtime must keep its relay: %+v alive=%v", report.Sandboxes[0], h.am.RelayAlive(created.Sandbox.ID))
	}

	// While an operation holds the sandbox lock, reconcile does not touch access.
	v, _ := h.svc.locks.LoadOrStore(created.Sandbox.ID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	report, err = h.svc.Reconcile(h.ctx)
	mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report.Sandboxes[0].Skipped, "in progress") || report.Sandboxes[0].AccessObserved != AccessReady || report.Sandboxes[0].Observed != RuntimePaused {
		t.Fatalf("locked sandbox must be skipped honestly: %+v", report.Sandboxes[0])
	}
}

func TestPrepareStartMintsIdentityOnlyForSandboxesWithoutOne(t *testing.T) {
	h := newInteractiveHarness(t)
	created := h.create("demo")
	// A recorded fingerprint with a missing key directory fails closed.
	if err := os.RemoveAll(filepath.Join(h.stateDir, "sandboxes", created.Sandbox.ID, "identity")); err != nil {
		t.Fatal(err)
	}
	_, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true})
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), created.Access.HostKeyFingerprint) {
		t.Fatalf("missing key dir with recorded fingerprint must fail closed, got %v", err)
	}
	// A legacy sandbox without any access binding gets a fresh identity.
	sess, _ := h.st.GetSandbox(h.ctx, created.Sandbox.ID)
	if _, err := h.st.DB().ExecContext(h.ctx, `DELETE FROM access_bindings WHERE sandbox_id = ?`, sess.ID); err != nil {
		t.Fatal(err)
	}
	started := h.start("demo", true)
	if started.Access == nil || started.Access.State != string(AccessReady) || started.Access.HostKeyFingerprint == "" || started.Access.HostKeyFingerprint == created.Access.HostKeyFingerprint {
		t.Fatalf("legacy sandbox must get a new identity: %+v", started.Access)
	}
}

// TestEnableTearsDownRelayWhenALateStepFails makes the final Publish fail by
// turning the manifest directory read-only while the handshake stub runs;
// the relay that was already started must not survive the failed Enable.
func TestEnableTearsDownRelayWhenALateStepFails(t *testing.T) {
	h := newInteractiveHarness(t)
	created := h.create("demo")
	manifestDir := filepath.Dir(h.am.ManifestPath())
	h.am.handshake = func(context.Context, int, ssh.PublicKey) error {
		return os.Chmod(manifestDir, 0o500)
	}
	t.Cleanup(func() { _ = os.Chmod(manifestDir, 0o755) })
	_, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true})
	if err == nil {
		t.Fatal("start must fail when the manifest cannot be republished")
	}
	if h.am.RelayAlive(created.Sandbox.ID) {
		t.Fatal("relay must be stopped after a failed late step of Enable")
	}
	h.launcher.mu.Lock()
	alive := len(h.launcher.alive)
	h.launcher.mu.Unlock()
	if alive != 0 {
		t.Fatalf("launcher still tracks %d live relays", alive)
	}
	if _, err := os.Stat(filepath.Join(h.stateDir, "sandboxes", created.Sandbox.ID, "relay.pid")); !os.IsNotExist(err) {
		t.Fatal("relay.pid must be removed when Enable aborts")
	}
	b, _ := h.st.GetAccessBinding(h.ctx, created.Sandbox.ID)
	if b.State != string(AccessDisabled) {
		t.Fatalf("binding state = %s", b.State)
	}
}

// TestDisableStopsRelayEvenWhenPublishFails covers handover 14.3 ordering
// under failure: grants are withdrawn first, but the listener must go down
// regardless, and the publish failure is still reported.
func TestDisableStopsRelayEvenWhenPublishFails(t *testing.T) {
	h := newInteractiveHarness(t)
	created := h.create("demo")
	h.start("demo", true)
	manifestDir := filepath.Dir(h.am.ManifestPath())
	if err := os.Chmod(manifestDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(manifestDir, 0o755) })
	err := h.am.Disable(h.ctx, created.Sandbox.ID)
	if err == nil {
		t.Fatal("Disable must report the failed publish")
	}
	if h.am.RelayAlive(created.Sandbox.ID) {
		t.Fatal("relay must be stopped even though the publish failed")
	}
}

func TestRemoteControlKeyIsPublishedWithoutGrants(t *testing.T) {
	h := newInteractiveHarness(t)
	h.create("demo")
	h.start("demo", false)
	if _, err := h.svc.AccessKeyAdd(h.ctx, controlapi.AccessKeyAddParams{Device: "op-laptop", PublicKey: deviceKeyLine(t, "op"), RemoteControl: true, Sandboxes: []string{"demo"}}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("operator key with grants must be invalid input: %v", err)
	}
	opKey, err := h.svc.AccessKeyAdd(h.ctx, controlapi.AccessKeyAddParams{Device: "op-laptop", PublicKey: deviceKeyLine(t, "op"), RemoteControl: true})
	if err != nil || opKey.Scope != controlapi.KeyScopeRemoteControl || len(opKey.Sandboxes) != 0 {
		t.Fatalf("operator key = %+v %v", opKey, err)
	}
	m, err := access.ReadManifest(h.am.ManifestPath(), access.DefaultMaxManifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range m.Entries {
		if e.Device == "op-laptop" {
			found = true
			if e.Scope != access.EntryScopeRemoteControl || len(e.Grants) != 0 {
				t.Fatalf("manifest entry = %+v", e)
			}
		}
	}
	if !found {
		t.Fatalf("operator key missing from the manifest: %+v", m.Entries)
	}
	demo, err := h.st.GetSandboxByName(h.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if ak := access.SandboxAuthorizedKeys(m, demo.ID); strings.Contains(ak, "op-laptop") {
		t.Fatalf("sandbox authorized_keys must not carry the operator key: %s", ak)
	}
}
