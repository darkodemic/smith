//go:build integration

// Package integration holds end-to-end tests that need the development
// rootless Docker daemon (SMITH_TEST_DOCKER_HOST). They build the helper
// binaries and the headless image, run smithd in-process and drive it over
// the control channel exactly like the CLI does.
package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker"
	"github.com/darkodemic/smith/internal/backend/qemu"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/daemon"
	"github.com/darkodemic/smith/internal/hostid"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/vmimage"
)

const (
	headlessTag    = "smith-runtime-headless:p1test"
	interactiveTag = "smith-runtime-interactive:m5test"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func requireDaemon(t *testing.T) string {
	t.Helper()
	ep := os.Getenv("SMITH_TEST_DOCKER_HOST")
	if ep == "" {
		t.Skip("SMITH_TEST_DOCKER_HOST not set; integration tests need the development rootless daemon")
	}
	return ep
}

func buildHelpers(t *testing.T, root string, names ...string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	out := map[string]string{}
	if len(names) == 0 {
		names = []string{"smith-session-init", "smith-connect", "smith-fake-agent", "smith-git-credential"}
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-trimpath", "-o", path, "./cmd/"+name)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
		if outp, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, outp)
		}
		out[name] = path
	}
	return out
}

type harness struct {
	t        *testing.T
	ctx      context.Context
	cancel   context.CancelFunc
	cfg      *config.Config
	be       *docker.Backend
	daemon   *daemon.Daemon
	client   *control.Client
	sockPath string
	// relay is set for interactive harnesses: the real smith-ingress
	// launcher pointed at a freshly built binary.
	relay sandbox.RelayLauncher
	// vm is the harness's own view of the QEMU backend over the daemon's
	// state directory (set with harnessOptions.vm), for exec and sweeps.
	vm    *qemu.Backend
	state string
	// serveCancel stops the current daemon's control server; it is owned
	// here rather than registered with t.Cleanup so that a daemon restart
	// during the test cannot reorder shutdown ahead of sandbox cleanup.
	serveCancel context.CancelFunc
	// claudeLogin stands in for Anthropic behind login profiles.
	claudeLogin auth.LoginVerifier
	// hostUUID is the daemon's host identity and the instance of the
	// harness's own backend, one per harness: the backend lists exactly the
	// containers this daemon made, so the sweep after a test removes what
	// the daemon left behind and nothing of a run in another checkout or of
	// another test package on the shared development daemon (T-0016).
	hostUUID string
}

// harnessOptions select the runtime profile under test.
type harnessOptions struct {
	interactive bool
	// sandboxProxy turns on the per-sandbox egress token and proxy
	// environment (ADR-0009); the dev daemon has no proxy, so only the
	// delivery of the environment is under test, never reachability.
	sandboxProxy bool
	// egressPort is the proxy port the daemon is configured with; zero
	// keeps the default, which a real smith-egress on the host may own.
	egressPort int
	// claudeLogin stands in for Anthropic behind login profiles
	// (ADR-0026); the development daemon has no smith-egress to reach it.
	claudeLogin auth.LoginVerifier
	// vm runs the daemon with the QEMU backend (ADR-0037) and the guest
	// image SMITH_TEST_VM_IMAGE names imported into its store; sandboxes
	// default to the vm-isolated profile. The container backend stays, as
	// in every daemon (D8), on the headless image.
	vm bool
}

func newHarness(t *testing.T) *harness { return newHarnessWith(t, harnessOptions{}) }

func newHarnessWith(t *testing.T, ho harnessOptions) *harness {
	t.Helper()
	ep := requireDaemon(t)
	root := repoRoot(t)
	uid := os.Getuid()
	seed := make([]byte, 8)
	if _, err := rand.Read(seed); err != nil {
		t.Fatal(err)
	}
	hostUUID := hostid.Derive("integration-harness-" + hex.EncodeToString(seed))
	be, err := docker.New(docker.Options{Endpoint: ep, ExpectedDaemonUID: uid, StateDir: t.TempDir(), InstanceID: hostUUID})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	if _, err := be.Probe(ctx); err != nil {
		cancel()
		t.Fatalf("probe: %v", err)
	}
	lock, err := imagelock.Load(filepath.Join(root, "images", "versions.lock.yaml"))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	bins := buildHelpers(t, root)
	imageTag, profile := headlessTag, backend.ProfileHeadless
	var relay sandbox.RelayLauncher
	if ho.interactive {
		profile = backend.ProfileInteractive
		id, err := images.Build(ctx, be, lock, images.Spec{Recipe: images.RecipeInteractive, Dir: filepath.Join(root, "images", "interactive"), Tag: interactiveTag, Binaries: bins, AllowUnpinnedHelpers: true})
		if err != nil {
			cancel()
			t.Fatalf("build interactive image: %v", err)
		}
		// Sandboxes are created from the image this run built, by ID: the
		// tag is shared with every other test run against the development
		// daemon (another checkout's run re-tags it with its own build),
		// and a sandbox created from the tag could get that other image.
		imageTag = id
		hostBins := buildHelpers(t, root, "smith-ingress")
		relay = sandbox.ProcessRelayLauncher{Binary: hostBins["smith-ingress"], Endpoint: ep, ExpectedUID: uid, MaxConns: 8}
	} else if _, err := images.Build(ctx, be, lock, images.Spec{Recipe: images.RecipeHeadless, Dir: filepath.Join(root, "images", "headless"), Tag: headlessTag, Binaries: bins, AllowUnpinnedHelpers: true}); err != nil {
		cancel()
		t.Fatalf("build headless image: %v", err)
	}
	me, err := currentUserName()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	state := t.TempDir()
	var vmBackend *qemu.Backend
	if ho.vm {
		imageTag, vmBackend = importGuestImage(t, ctx, state)
		profile = backend.ProfileVMIsolated
		// As on a real host, sandbox_defaults.image names the container
		// image; the policy derives the guest image from it (T2 on the reference host,
		// 13 November 2026, found the harness naming the guest tag here).
		if container := strings.Replace(imageTag, "-vm:", ":", 1); container == imageTag {
			t.Fatalf("the guest image tag %q has no -vm suffix to derive from", imageTag)
		} else {
			imageTag = container
		}
		hostBins := buildHelpers(t, root, "smith-ingress")
		relay = sandbox.ProcessRelayLauncher{Binary: hostBins["smith-ingress"], Endpoint: ep, ExpectedUID: uid, MaxConns: 8}
	}
	cfg := config.Default()
	cfg.Runtime.Account = me
	cfg.Runtime.DockerEndpoint = ep
	cfg.Runtime.StateDir = state
	cfg.Runtime.ControlEndpoint = "unix://" + filepath.Join(state, "control.sock")
	cfg.Runtime.ImageLock = filepath.Join(root, "images", "versions.lock.yaml")
	cfg.SandboxDefaults.Image = imageTag
	cfg.SandboxDefaults.Profile = string(profile)
	cfg.SandboxDefaults.Network = string(backend.NetworkNoEgress)
	if ho.sandboxProxy {
		// Policy never relaxes egress per request, so the default itself
		// has to allow it for the proxy environment to be delivered.
		cfg.SandboxDefaults.Network = string(backend.NetworkRestrictedEgress)
	}
	cfg.Access.HostPortPool = []int{22500, 22540}
	cfg.Resources.SandboxDefaults.MemoryMax = 2 * config.GiB
	cfg.Resources.SandboxDefaults.PidsMax = 256
	cfg.Egress.SandboxProxy = ho.sandboxProxy
	if ho.egressPort != 0 {
		cfg.Egress.ProxyPort = ho.egressPort
	}
	if ho.vm {
		cfg.Backends.QEMU.Enabled = true
		if _, err := os.Stat(cfg.Backends.QEMU.Virtiofsd); err != nil {
			cfg.Backends.QEMU.Virtiofsd = "/usr/libexec/virtiofsd"
		}
	}
	if err := cfg.Validate(); err != nil {
		cancel()
		t.Fatal(err)
	}
	h := &harness{t: t, ctx: ctx, cancel: cancel, cfg: cfg, be: be, vm: vmBackend, sockPath: filepath.Join(state, "control.sock"), relay: relay, state: state, claudeLogin: ho.claudeLogin, hostUUID: hostUUID}
	h.startDaemon()
	t.Cleanup(func() {
		h.cleanupSandboxes()
		h.stopDaemon()
		h.killStrayRelays()
		cancel()
	})
	return h
}

// killStrayRelays terminates relay processes recorded under the state dir
// in case a failed test left them behind (they are detached on purpose).
func (h *harness) killStrayRelays() {
	pids, _ := filepath.Glob(filepath.Join(h.state, "sandboxes", "*", "relay.pid"))
	for _, p := range pids {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}
}

func currentUserName() (string, error) {
	out, err := exec.Command("id", "-un").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (h *harness) startDaemon() {
	h.t.Helper()
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	d, err := daemon.New(h.ctx, daemon.Options{Config: h.cfg, Logger: logger, RelayLauncher: h.relay, HostUUID: h.hostUUID, ClaudeLogin: h.claudeLogin})
	if err != nil {
		h.t.Fatalf("daemon: %v", err)
	}
	if _, err := d.Startup(h.ctx); err != nil {
		h.t.Fatalf("startup: %v", err)
	}
	ln, err := control.ListenUnix(h.sockPath, 0o600)
	if err != nil {
		h.t.Fatal(err)
	}
	serveCtx, serveCancel := context.WithCancel(h.ctx)
	go func() { _ = d.ServeListener(serveCtx, ln) }()
	c, err := control.Dial(h.ctx, h.sockPath)
	if err != nil {
		serveCancel()
		h.t.Fatal(err)
	}
	h.daemon = d
	h.client = c
	h.serveCancel = serveCancel
}

func (h *harness) stopDaemon() {
	if h.client != nil {
		_ = h.client.Close()
		h.client = nil
	}
	if h.serveCancel != nil {
		h.serveCancel()
		h.serveCancel = nil
	}
	if h.daemon != nil {
		_ = h.daemon.Close()
		h.daemon = nil
	}
}

// restartDaemon simulates a manager restart on the same registry.
func (h *harness) restartDaemon() {
	h.t.Helper()
	h.stopDaemon()
	_ = os.Remove(h.sockPath)
	h.startDaemon()
}

func (h *harness) call(method string, params, result any) error {
	return h.client.Call(h.ctx, method, params, result, &control.CallOptions{Timeout: 5 * time.Minute})
}

func (h *harness) mustCall(method string, params, result any) {
	h.t.Helper()
	if err := h.call(method, params, result); err != nil {
		h.t.Fatalf("%s: %v", method, err)
	}
}

func (h *harness) inspect(name string) sandbox.SandboxInfo {
	h.t.Helper()
	var info sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxInspect, controlapi.NameParams{Name: name}, &info)
	return info
}

func (h *harness) exec(info sandbox.SandboxInfo, argv ...string) (string, int) {
	h.t.Helper()
	if info.Run == nil || info.Run.RuntimeID == "" {
		h.t.Fatal("sandbox has no runtime")
	}
	ref := backend.RuntimeRef{ID: info.Run.RuntimeID, SandboxID: info.Sandbox.ID, RunID: info.Run.ID}
	var exec backend.Executor
	if h.vm != nil && info.Sandbox.Backend == backend.BackendQEMU {
		ref.Backend = backend.BackendQEMU
		exec = h.vm.Executor(ref)
	} else {
		exec = h.be.Executor(ref)
	}
	res, err := exec.Exec(h.ctx, backend.Command{Argv: argv, User: "dev", Timeout: 30 * time.Second})
	if err != nil {
		h.t.Fatalf("exec %v: %v", argv, err)
	}
	return strings.TrimSpace(string(res.Stdout)), res.ExitCode
}

// cleanupSandboxes removes every sandbox through the daemon and then sweeps
// the backend for anything a failed test left behind, so that no runtime or
// volume outlives its test on the shared development daemon.
func (h *harness) cleanupSandboxes() {
	defer h.sweepBackend()
	if h.client == nil {
		return
	}
	var rows []sandbox.Summary
	if err := h.call(controlapi.MethodSandboxList, nil, &rows); err != nil {
		h.t.Logf("cleanup: list sandboxes: %v", err)
		return
	}
	for _, r := range rows {
		var plan sandbox.DestroyResult
		if err := h.call(controlapi.MethodSandboxPurgePlan, controlapi.NameParams{Name: r.Name}, &plan); err != nil {
			h.t.Logf("cleanup: purge plan for %s: %v", r.Name, err)
			continue
		}
		if err := h.call(controlapi.MethodSandboxStop, controlapi.NameParams{Name: r.Name}, &sandbox.SandboxInfo{}); err != nil {
			h.t.Logf("cleanup: stop %s: %v", r.Name, err)
		}
		if err := h.call(controlapi.MethodSandboxDestroy, controlapi.DestroyParams{Name: r.Name, Purge: true, Confirm: plan.SandboxID}, &sandbox.DestroyResult{}); err != nil {
			h.t.Logf("cleanup: destroy %s: %v", r.Name, err)
		}
	}
}

// sweepBackend force-removes runtimes and volumes labelled for this test's
// backend instance that the daemon path did not clean up, and reports them
// so that a cleanup bug is visible instead of leaking containers. The
// instance is the daemon's (h.hostUUID): with the backend's default
// instance the sweep saw none of the daemon's containers and removed the
// relay test's container of cmd/smith-ingress instead (T-0016).
func (h *harness) sweepBackend() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if h.vm != nil {
		if runtimes, err := h.vm.ListRuntimes(ctx); err == nil {
			for _, ref := range runtimes {
				h.t.Logf("sweep: VM runtime %s of sandbox %s survived the daemon cleanup; removing it", ref.ID, ref.SandboxID)
				_ = h.vm.Stop(ctx, ref, backend.StopMode{Force: true})
				_ = h.vm.DestroyRuntime(ctx, ref)
			}
		}
	}
	runtimes, err := h.be.ListRuntimes(ctx)
	if err != nil {
		h.t.Logf("sweep: list runtimes: %v", err)
		return
	}
	for _, ref := range runtimes {
		h.t.Logf("sweep: runtime %s of sandbox %s survived the daemon cleanup; removing it", ref.ID, ref.SandboxID)
		_ = h.be.Stop(ctx, ref, backend.StopMode{GracePeriod: 2 * time.Second, Force: true})
		if err := h.be.DestroyRuntime(ctx, ref); err != nil {
			h.t.Logf("sweep: destroy runtime %s: %v", ref.ID, err)
		}
		names := []string{"smith-" + ref.SandboxID + "-workspace", "smith-" + ref.SandboxID + "-home"}
		if err := h.be.DestroyVolumes(ctx, ref.SandboxID, names); err != nil {
			h.t.Logf("sweep: destroy volumes of %s: %v", ref.SandboxID, err)
		}
	}
}

func counterOf(t *testing.T, h *harness, info sandbox.SandboxInfo) int {
	t.Helper()
	if info.Agent == nil || info.Agent.NativeSessionID == "" {
		t.Fatal("no agent binding")
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		out, code := h.exec(info, "/bin/cat", "/home/dev/.smith-fake-agent/"+info.Agent.NativeSessionID+"/counter")
		if code == 0 {
			n, err := strconv.Atoi(out)
			if err == nil {
				return n
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatal("fake agent counter never appeared")
	return 0
}

func TestIntegrationP1LifecycleAndNativeResume(t *testing.T) {
	h := newHarness(t)

	var created sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "p1-demo", Adapter: "fake"}, &created)
	if created.Sandbox.ObservedRuntimeState != string(sandbox.RuntimeNew) && created.Sandbox.ObservedRuntimeState != "NEW" {
		t.Logf("state after create: %s", created.Sandbox.ObservedRuntimeState)
	}
	if created.Agent == nil || created.Agent.Adapter != "fake" {
		t.Fatalf("agent binding = %+v", created.Agent)
	}

	// Policy escalation is refused before any resource exists (A16).
	err := h.call(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "p1-evil", Adapter: "fake", Privileged: true}, &sandbox.SandboxInfo{})
	if ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("privileged create must be policy_denied, got %v", err)
	}
	err = h.call(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "bad name; rm -rf /", Adapter: "fake"}, &sandbox.SandboxInfo{})
	if ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("shell payload name must be invalid_input, got %v", err)
	}

	var started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "p1-demo"}, &started)
	if started.Run == nil || started.Run.RuntimeID == "" {
		t.Fatalf("start produced no run: %+v", started)
	}
	nativeID := started.Agent.NativeSessionID
	if nativeID == "" {
		t.Fatal("no native conversation id after start")
	}
	firstRun := started.Run.ID

	// Hardening inside the runtime (A02, A27 headless shape).
	out, _ := h.exec(started, "/usr/bin/id", "-u")
	if out != "1000" {
		t.Fatalf("exec uid = %q", out)
	}
	out, _ = h.exec(started, "/bin/sh", "-c", "grep -E '^(NoNewPrivs|CapEff|CapPrm|CapAmb)' /proc/self/status")
	for _, want := range []string{"NoNewPrivs:\t1", "CapEff:\t0000000000000000", "CapPrm:\t0000000000000000", "CapAmb:\t0000000000000000"} {
		if !strings.Contains(out, want) {
			t.Fatalf("hardening missing %q in %q", want, out)
		}
	}
	if _, code := h.exec(started, "/usr/bin/test", "-e", "/var/run/docker.sock"); code == 0 {
		t.Fatal("docker socket visible inside the runtime")
	}

	// The fake agent runs and its counter advances.
	c1 := counterOf(t, h, started)
	time.Sleep(2500 * time.Millisecond)
	c2 := counterOf(t, h, started)
	if c2 <= c1 {
		t.Fatalf("counter did not advance: %d -> %d", c1, c2)
	}

	// Double start is a conflict.
	if err := h.call(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "p1-demo"}, &sandbox.SandboxInfo{}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("second start must conflict, got %v", err)
	}

	// Agent-only stop keeps the runtime; resume continues.
	var stoppedAgent sandbox.SandboxInfo
	if err := h.call(controlapi.MethodAgentStop, controlapi.NameParams{Name: "p1-demo"}, &stoppedAgent); err != nil && ops.CategoryOf(err) != ops.CategoryTimeout {
		t.Fatalf("agent stop: %v", err)
	}
	if stoppedAgent.Run == nil || stoppedAgent.Run.RuntimeID != started.Run.RuntimeID {
		t.Fatalf("agent stop must keep the runtime: %+v", stoppedAgent.Run)
	}
	var resumedAgent sandbox.SandboxInfo
	h.mustCall(controlapi.MethodAgentResume, controlapi.NameParams{Name: "p1-demo"}, &resumedAgent)
	if resumedAgent.Agent.NativeSessionID != nativeID {
		t.Fatalf("agent resume changed the conversation: %s -> %s", nativeID, resumedAgent.Agent.NativeSessionID)
	}
	c3 := counterOf(t, h, resumedAgent)
	if c3 < c2 {
		t.Fatalf("counter went backwards after agent resume: %d -> %d", c2, c3)
	}

	// Manager restart keeps the runtime alive (A07/A08 shape).
	h.restartDaemon()
	after := h.inspect("p1-demo")
	if after.Run == nil || after.Run.RuntimeID != started.Run.RuntimeID {
		t.Fatalf("runtime changed across daemon restart: %+v", after.Run)
	}
	if after.Runtime == nil || after.Runtime.State != backend.RuntimeRunning {
		t.Fatalf("runtime not running after restart: %+v", after.Runtime)
	}

	// Stop, destroy the runtime, resume: same conversation, same volumes, new run (A06).
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "p1-demo"}, &sandbox.SandboxInfo{})
	var destroyed sandbox.DestroyResult
	h.mustCall(controlapi.MethodSandboxDestroy, controlapi.DestroyParams{Name: "p1-demo"}, &destroyed)
	if !destroyed.RuntimeRemoved || destroyed.SandboxDeleted || len(destroyed.VolumesRemoved) != 0 {
		t.Fatalf("destroy without purge = %+v", destroyed)
	}
	var resumed sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxResume, controlapi.StartParams{Name: "p1-demo"}, &resumed)
	if resumed.Agent.NativeSessionID != nativeID {
		t.Fatalf("resume changed the conversation: %s -> %s", nativeID, resumed.Agent.NativeSessionID)
	}
	if resumed.Run == nil || resumed.Run.ID == firstRun || resumed.Run.RuntimeID == started.Run.RuntimeID {
		t.Fatalf("resume must create a new run and runtime: %+v", resumed.Run)
	}
	if strings.Join(resumed.Volumes, ",") != strings.Join(started.Volumes, ",") {
		t.Fatalf("volumes changed: %v -> %v", started.Volumes, resumed.Volumes)
	}
	c4 := counterOf(t, h, resumed)
	if c4 < c3 {
		t.Fatalf("counter did not persist across recreate: %d -> %d", c3, c4)
	}

	// Corrupt native state refuses resume instead of starting a new conversation (A12).
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "p1-demo"}, &sandbox.SandboxInfo{})
	var noAgent sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "p1-demo", NoAgent: true}, &noAgent)
	if _, code := h.exec(noAgent, "/bin/rm", "-rf", "/home/dev/.smith-fake-agent/"+nativeID); code != 0 {
		t.Fatal("could not remove fake state")
	}
	err = h.call(controlapi.MethodAgentResume, controlapi.NameParams{Name: "p1-demo"}, &sandbox.SandboxInfo{})
	if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("resume with missing state must be precondition_failed, got %v", err)
	}
	again := h.inspect("p1-demo")
	if again.Agent.NativeSessionID != nativeID {
		t.Fatal("a failed resume must not replace the conversation id")
	}
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "p1-demo"}, &sandbox.SandboxInfo{})

	// Purge requires the confirmation token and then removes the volumes (A15).
	err = h.call(controlapi.MethodSandboxDestroy, controlapi.DestroyParams{Name: "p1-demo", Purge: true}, &sandbox.DestroyResult{})
	if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("purge without confirmation must fail, got %v", err)
	}
	var plan sandbox.DestroyResult
	h.mustCall(controlapi.MethodSandboxPurgePlan, controlapi.NameParams{Name: "p1-demo"}, &plan)
	var purged sandbox.DestroyResult
	h.mustCall(controlapi.MethodSandboxDestroy, controlapi.DestroyParams{Name: "p1-demo", Purge: true, Confirm: plan.SandboxID}, &purged)
	if !purged.SandboxDeleted || len(purged.VolumesRemoved) == 0 {
		t.Fatalf("purge = %+v", purged)
	}
	if err := h.call(controlapi.MethodSandboxInspect, controlapi.NameParams{Name: "p1-demo"}, &sandbox.SandboxInfo{}); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("purged sandbox must be gone, got %v", err)
	}
}

func TestIntegrationP1SandboxesDoNotShareWritableState(t *testing.T) {
	h := newHarness(t)
	var a, b sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "p1-a", Adapter: "fake"}, &a)
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "p1-b", Adapter: "fake"}, &b)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "p1-a", NoAgent: true}, &a)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "p1-b", NoAgent: true}, &b)
	if _, code := h.exec(a, "/bin/sh", "-c", "echo secret > /workspace/only-a && echo home > /home/dev/only-a"); code != 0 {
		t.Fatal("write in a failed")
	}
	if _, code := h.exec(b, "/usr/bin/test", "-e", "/workspace/only-a"); code == 0 {
		t.Fatal("workspace of a is visible in b")
	}
	if _, code := h.exec(b, "/usr/bin/test", "-e", "/home/dev/only-a"); code == 0 {
		t.Fatal("home of a is visible in b")
	}
	var rows []sandbox.Summary
	h.mustCall(controlapi.MethodSandboxList, nil, &rows)
	if len(rows) != 2 {
		t.Fatalf("list = %+v", rows)
	}
	// NoAgent start really starts no agent (A41 shape).
	if a.Agent != nil && a.Agent.ObservedAgentState == "RUNNING" {
		t.Fatalf("agent must not run after --no-agent: %+v", a.Agent)
	}
}

// importGuestImage puts the guest image SMITH_TEST_VM_IMAGE names into the
// daemon's guest image store under state, as `smith image import --vm`
// would, and returns its tag and a backend over the same directories for
// the harness's own exec and sweep. It skips the test without the image
// or without a usable /dev/kvm (ADR-0007 T1 VM branch).
func importGuestImage(t *testing.T, ctx context.Context, state string) (string, *qemu.Backend) {
	t.Helper()
	dir := os.Getenv("SMITH_TEST_VM_IMAGE")
	if dir == "" {
		t.Skip("SMITH_TEST_VM_IMAGE not set: vm backend prerequisites missing")
	}
	if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err != nil {
		t.Skip("/dev/kvm not usable: vm backend prerequisites missing")
	} else {
		_ = f.Close()
	}
	var bundle bytes.Buffer
	if err := vmimage.Bundle(dir, &bundle); err != nil {
		t.Fatal(err)
	}
	store := vmimage.Store{Dir: filepath.Join(state, "images", "vm")}
	im, _, err := store.Import(ctx, &bundle, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default().Backends.QEMU
	if _, err := os.Stat(cfg.Virtiofsd); err != nil {
		cfg.Virtiofsd = "/usr/libexec/virtiofsd"
	}
	be, err := qemu.New(qemu.Options{StateDir: state, Config: cfg, Images: store, User: config.Default().SandboxDefaults.User})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.Probe(ctx); err != nil {
		t.Skipf("vm backend prerequisites missing: %v", err)
	}
	return im.Manifest.Tag, be
}
