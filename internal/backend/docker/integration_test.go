//go:build integration

package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/docker/engine"
	"github.com/darkodemic/smith/internal/ops"
)

// Integration tests run against the rootless daemon named by
// SMITH_TEST_DOCKER_HOST. They skip cleanly when it is unset. The rootful
// daemon at /var/run/docker.sock is only used as a negative fixture and for
// the A18 before/after snapshot.

const (
	headlessTag    = "smith-runtime-headless:dev"
	rootfulSocket  = "unix:///var/run/docker.sock"
	testInstanceID = "integration-test"
)

var (
	testEndpoint string
	testUID      int
	testStateDir string
)

type rootfulSnapshot struct {
	containers, volumes, networks []string
}

func snapshotRootful(ctx context.Context) (*rootfulSnapshot, error) {
	c, err := engine.New(rootfulSocket)
	if err != nil {
		return nil, err
	}
	if _, err := c.Negotiate(ctx); err != nil {
		return nil, err
	}
	snap := &rootfulSnapshot{}
	cs, err := c.ContainerList(ctx, nil)
	if err != nil {
		return nil, err
	}
	for _, x := range cs {
		snap.containers = append(snap.containers, x.ID)
	}
	vs, err := c.VolumeList(ctx, nil)
	if err != nil {
		return nil, err
	}
	for _, x := range vs {
		snap.volumes = append(snap.volumes, x.Name)
	}
	ns, err := c.NetworkList(ctx, nil)
	if err != nil {
		return nil, err
	}
	for _, x := range ns {
		snap.networks = append(snap.networks, x.ID)
	}
	sort.Strings(snap.containers)
	sort.Strings(snap.volumes)
	sort.Strings(snap.networks)
	return snap, nil
}

func TestMain(m *testing.M) {
	testEndpoint = os.Getenv("SMITH_TEST_DOCKER_HOST")
	if testEndpoint == "" {
		fmt.Println("SMITH_TEST_DOCKER_HOST not set; skipping docker integration tests")
		os.Exit(0)
	}
	path, err := engine.SocketPath(testEndpoint)
	if err != nil {
		fmt.Println("invalid SMITH_TEST_DOCKER_HOST:", err)
		os.Exit(2)
	}
	st, err := os.Stat(path)
	if err != nil {
		fmt.Println("test daemon socket missing:", err)
		os.Exit(2)
	}
	testUID = int(st.Sys().(*syscall.Stat_t).Uid)
	dir, err := os.MkdirTemp("", "smith-state-")
	if err != nil {
		fmt.Println(err)
		os.Exit(2)
	}
	testStateDir = dir
	ctx := context.Background()
	var before *rootfulSnapshot
	if _, err := os.Stat("/var/run/docker.sock"); err == nil {
		before, err = snapshotRootful(ctx)
		if err != nil {
			fmt.Println("rootful snapshot unavailable (continuing without A18):", err)
			before = nil
		}
	}
	code := m.Run()
	cleanupAll(ctx)
	if before != nil {
		after, err := snapshotRootful(ctx)
		if err != nil {
			fmt.Println("A18: rootful snapshot after suite failed:", err)
			code = 1
		} else if strings.Join(before.containers, ",") != strings.Join(after.containers, ",") ||
			strings.Join(before.volumes, ",") != strings.Join(after.volumes, ",") ||
			strings.Join(before.networks, ",") != strings.Join(after.networks, ",") {
			fmt.Println("A18 FAILED: rootful docker resources changed during the suite")
			code = 1
		} else {
			fmt.Println("A18 PASS: rootful docker resources unchanged")
		}
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// cleanupAll removes every resource labelled with the test instance ID.
func cleanupAll(ctx context.Context) {
	c, err := engine.New(testEndpoint)
	if err != nil {
		return
	}
	if _, err := c.Negotiate(ctx); err != nil {
		return
	}
	labels := map[string]string{LabelInstance: testInstanceID}
	if cs, err := c.ContainerList(ctx, labels); err == nil {
		for _, x := range cs {
			_ = c.ContainerRemove(ctx, x.ID, true)
		}
	}
	if vs, err := c.VolumeList(ctx, labels); err == nil {
		for _, v := range vs {
			_ = c.VolumeRemove(ctx, v.Name)
		}
	}
	if ns, err := c.NetworkList(ctx, labels); err == nil {
		for _, n := range ns {
			_ = c.NetworkRemove(ctx, n.ID)
		}
	}
}

func newTestBackend(t *testing.T) *Backend {
	t.Helper()
	b, err := New(Options{Endpoint: testEndpoint, ExpectedDaemonUID: testUID, StateDir: testStateDir, InstanceID: testInstanceID})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ensureHeadlessImage(t *testing.T, b *Backend) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if _, err := b.ResolveImage(ctx, headlessTag); err == nil {
		return
	}
	contextDir, err := filepath.Abs(filepath.Join("..", "..", "..", "images", "headless"))
	if err != nil {
		t.Fatal(err)
	}
	tarCtx, err := engine.TarDirectory(contextDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("building %s from %s", headlessTag, contextDir)
	id, err := b.BuildImage(ctx, bytes.NewReader(tarCtx), headlessTag, nil, nil)
	if err != nil {
		t.Fatalf("build headless image: %v", err)
	}
	t.Logf("built %s", id)
}

func headlessSpec(sandboxID, runID string) backend.SandboxSpec {
	return backend.SandboxSpec{
		SandboxID: sandboxID,
		RunID:     runID,
		Name:      "it-" + sandboxID,
		Image:     headlessTag,
		Profile:   backend.ProfileHeadless,
		Network:   backend.NetworkNoEgress,
		User:      "dev",
		Workspace: "/workspace",
		Home:      "/home/dev",
		Volumes: []backend.VolumeSpec{
			{Name: "smith-it-ws-" + sandboxID, MountPath: "/workspace"},
			{Name: "smith-it-home-" + sandboxID, MountPath: "/home/dev"},
		},
		Limits: backend.ResourceLimits{MemoryMax: 256 << 20, PidsMax: 128},
		Args:   []string{"sleep", "infinity"},
	}
}

func startSandbox(t *testing.T, b *Backend, spec backend.SandboxSpec) backend.RuntimeRef {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	created, err := b.EnsureVolumesDetailed(ctx, spec)
	if err != nil {
		t.Fatalf("EnsureVolumes: %v", err)
	}
	if err := b.InitVolumes(ctx, spec, created); err != nil {
		t.Fatalf("InitVolumes: %v", err)
	}
	ref, err := b.Provision(ctx, spec)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if err := b.Start(ctx, ref); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		_ = b.Stop(cctx, ref, backend.StopMode{Force: true})
		_ = b.DestroyRuntime(cctx, ref)
		var names []string
		for _, v := range spec.Volumes {
			names = append(names, v.Name)
		}
		_ = b.DestroyVolumes(cctx, spec.SandboxID, names)
	})
	return ref
}

func execOut(t *testing.T, b *Backend, ref backend.RuntimeRef, argv ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := b.Executor(ref).Exec(ctx, backend.Command{Argv: argv})
	if err != nil {
		t.Fatalf("exec %v: %v", argv, err)
	}
	return string(res.Stdout) + string(res.Stderr), res.ExitCode
}

func TestIntegrationProbeRootless(t *testing.T) {
	b := newTestBackend(t)
	caps, err := b.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !caps.Rootless || caps.DaemonUID != testUID || caps.CgroupVersion != 2 || caps.APIVersion == "" {
		t.Fatalf("caps = %+v", caps)
	}
	t.Logf("daemon %s api %s storage %s cgroup v%d/%s security %v", caps.ServerVersion, caps.APIVersion, caps.StorageDriver, caps.CgroupVersion, caps.CgroupDriver, caps.SecurityOptions)
}

func TestIntegrationA01RefusesRootfulAndAmbientEndpoints(t *testing.T) {
	if _, err := os.Stat("/var/run/docker.sock"); err != nil {
		t.Skip("no rootful docker socket on this host")
	}
	ctx := context.Background()
	// Rootful daemon: refused on ownership before any API call.
	b, err := New(Options{Endpoint: rootfulSocket, ExpectedDaemonUID: testUID, StateDir: testStateDir, InstanceID: testInstanceID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Probe(ctx); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("rootful probe: %v, want policy_denied", err)
	}
	// Rootful daemon with the "right" UID 0 is still refused because it is
	// not rootless.
	b0, _ := New(Options{Endpoint: rootfulSocket, ExpectedDaemonUID: 0, StateDir: testStateDir, InstanceID: testInstanceID})
	if _, err := b0.Probe(ctx); ops.CategoryOf(err) != ops.CategoryPolicy || !strings.Contains(err.Error(), "not rootless") {
		t.Fatalf("rootful probe as uid 0: %v", err)
	}
	// Wrong expected UID on the rootless socket is refused.
	bw, _ := New(Options{Endpoint: testEndpoint, ExpectedDaemonUID: testUID + 1, StateDir: testStateDir, InstanceID: testInstanceID})
	if _, err := bw.Probe(ctx); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("wrong uid probe: %v", err)
	}
	// Ambient environment is ignored: DOCKER_HOST pointing at the rootful
	// socket does not change which daemon the backend talks to.
	t.Setenv("DOCKER_HOST", rootfulSocket)
	t.Setenv("DOCKER_CONTEXT", "default")
	good := newTestBackend(t)
	caps, err := good.Probe(ctx)
	if err != nil || !caps.Rootless {
		t.Fatalf("probe with ambient DOCKER_HOST: %v %+v", err, caps)
	}
	// No resources were created by the refused probes.
	list, err := good.ListRuntimes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("unexpected runtimes: %+v", list)
	}
}

func TestIntegrationHeadlessRuntimeHardening(t *testing.T) {
	b := newTestBackend(t)
	ensureHeadlessImage(t, b)
	ref := startSandbox(t, b, headlessSpec("s-hard-01", "r-hard-01"))
	ctx := context.Background()

	st, err := b.Inspect(ctx, ref)
	if err != nil || st.State != backend.RuntimeRunning {
		t.Fatalf("Inspect = %+v, %v", st, err)
	}
	if st.Labels[LabelRole] != RoleSandbox || st.Labels[LabelSandbox] != "s-hard-01" {
		t.Fatalf("labels = %v", st.Labels)
	}

	// A27 (headless shape): dev UID, NoNewPrivs and zero capability masks.
	out, code := execOut(t, b, ref, "sh", "-c", "id -u; grep -E '^(NoNewPrivs|CapInh|CapPrm|CapEff|CapAmb):' /proc/self/status")
	if code != 0 {
		t.Fatalf("status exec exit %d: %s", code, out)
	}
	if !strings.HasPrefix(out, "1000\n") || !strings.Contains(out, "NoNewPrivs:\t1") {
		t.Fatalf("unexpected identity: %s", out)
	}
	for _, mask := range []string{"CapInh", "CapPrm", "CapEff", "CapAmb"} {
		if !strings.Contains(out, mask+":\t0000000000000000") {
			t.Fatalf("%s not zero:\n%s", mask, out)
		}
	}

	// A02: no docker or manager sockets, no runtime API.
	out, _ = execOut(t, b, ref, "sh", "-c", "ls -la /var/run/docker.sock /run/docker.sock /run/smith 2>&1; echo END")
	if !strings.Contains(out, "No such file") || strings.Contains(out, "srw") {
		t.Fatalf("sockets visible inside runtime:\n%s", out)
	}

	// Read-only root and bounded tmpfs.
	out, code = execOut(t, b, ref, "sh", "-c", "touch /usr/x 2>&1; echo rc=$?; findmnt -no FSTYPE,OPTIONS /tmp; findmnt -no OPTIONS /")
	if !strings.Contains(out, "Read-only file system") || !strings.Contains(out, "tmpfs") || !strings.Contains(out, "size=") {
		t.Fatalf("filesystem hardening:\n%s (exit %d)", out, code)
	}
	if !strings.Contains(out, "\nro,") && !strings.Contains(out, "ro,") {
		t.Fatalf("root not read-only:\n%s", out)
	}

	// No network interface besides loopback for no-egress.
	out, _ = execOut(t, b, ref, "sh", "-c", "ls /sys/class/net")
	if strings.TrimSpace(out) != "lo" {
		t.Fatalf("network interfaces = %q, want only lo", out)
	}

	// Volumes are writable by dev and seeded marker exists.
	out, code = execOut(t, b, ref, "sh", "-c", "stat -c '%u:%g' /workspace /home/dev; ls -a /workspace; echo hi > /workspace/f && echo written")
	if code != 0 || !strings.Contains(out, "1000:1000") || !strings.Contains(out, ".smith-initialized") || !strings.Contains(out, "written") {
		t.Fatalf("volume ownership/seed:\n%s", out)
	}

	// Exec as root is only allowed for allowlisted helpers.
	_, err = b.Executor(ref).Exec(ctx, backend.Command{Argv: []string{"id"}, User: "root"})
	if ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("root exec: %v, want policy_denied", err)
	}

	// Stream primitive: stdin round-trip through a shell.
	stream, err := b.Executor(ref).Stream(ctx, backend.Command{Argv: []string{"sh", "-c", "read x; echo got:$x"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write([]byte("ping\n")); err != nil {
		t.Fatal(err)
	}
	_ = stream.CloseWrite()
	buf := make([]byte, 64)
	n, _ := stream.Read(buf)
	if !strings.HasPrefix(string(buf[:n]), "got:ping") {
		t.Fatalf("stream read = %q", buf[:n])
	}
	wctx, wcancel := context.WithTimeout(ctx, 30*time.Second)
	defer wcancel()
	if code, err := stream.Wait(wctx); err != nil || code != 0 {
		t.Fatalf("stream wait = %d, %v", code, err)
	}
	_ = stream.Close()

	// Pause and unpause when the daemon supports it.
	caps, _ := b.Probe(ctx)
	if caps.SupportsPause {
		if err := b.Pause(ctx, ref); err != nil {
			t.Fatalf("Pause: %v", err)
		}
		st, _ := b.Inspect(ctx, ref)
		if st.State != backend.RuntimePaused {
			t.Fatalf("state after pause = %s", st.State)
		}
		if err := b.Unpause(ctx, ref); err != nil {
			t.Fatalf("Unpause: %v", err)
		}
		st, _ = b.Inspect(ctx, ref)
		if st.State != backend.RuntimeRunning {
			t.Fatalf("state after unpause = %s", st.State)
		}
	}
}

func TestIntegrationA04SandboxesDoNotShareWritableState(t *testing.T) {
	b := newTestBackend(t)
	ensureHeadlessImage(t, b)
	a := startSandbox(t, b, headlessSpec("s-iso-a", "r-iso-a"))
	c := startSandbox(t, b, headlessSpec("s-iso-b", "r-iso-b"))
	if out, code := execOut(t, b, a, "sh", "-c", "echo secret > /workspace/only-a && echo ok"); code != 0 || !strings.Contains(out, "ok") {
		t.Fatalf("write in A: %s", out)
	}
	out, _ := execOut(t, b, c, "sh", "-c", "ls /workspace /home/dev")
	if strings.Contains(out, "only-a") {
		t.Fatalf("sandbox B sees sandbox A's file:\n%s", out)
	}
	// A cannot touch B's volume through the API either: destroying with the
	// wrong sandbox ID is refused.
	ctx := context.Background()
	if err := b.DestroyVolumes(ctx, "s-iso-a", []string{"smith-it-ws-s-iso-b"}); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("cross-sandbox volume destroy: %v", err)
	}
	// Volume label mismatch is a conflict on EnsureVolumes.
	spec := headlessSpec("s-iso-c", "r-iso-c")
	spec.Volumes[0].Name = "smith-it-ws-s-iso-a"
	if _, err := b.EnsureVolumesDetailed(ctx, spec); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("stealing a volume: %v", err)
	}
}

func TestIntegrationStopDestroyKeepsVolumesUntilPurge(t *testing.T) {
	b := newTestBackend(t)
	ensureHeadlessImage(t, b)
	spec := headlessSpec("s-life-01", "r-life-01")
	ref := startSandbox(t, b, spec)
	ctx := context.Background()
	if out, _ := execOut(t, b, ref, "sh", "-c", "echo persist > /home/dev/note && echo ok"); !strings.Contains(out, "ok") {
		t.Fatal(out)
	}
	if err := b.Stop(ctx, ref, backend.StopMode{GracePeriod: 5 * time.Second}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	st, err := b.Inspect(ctx, ref)
	if err != nil || st.State != backend.RuntimeExited {
		t.Fatalf("after stop: %+v %v", st, err)
	}
	if err := b.DestroyRuntime(ctx, ref); err != nil {
		t.Fatalf("DestroyRuntime: %v", err)
	}
	st, err = b.Inspect(ctx, ref)
	if err != nil || st.State != backend.RuntimeMissing {
		t.Fatalf("after destroy: %+v %v", st, err)
	}
	vols, err := b.Engine().VolumeList(ctx, map[string]string{LabelSandbox: spec.SandboxID})
	if err != nil || len(vols) != 2 {
		t.Fatalf("volumes after destroy = %d, %v", len(vols), err)
	}
	// Recreate a new run on the same volumes: data is still there and the
	// seed marker is not rewritten.
	spec2 := spec
	spec2.RunID = "r-life-02"
	ref2 := startSandbox(t, b, spec2)
	out, _ := execOut(t, b, ref2, "cat", "/home/dev/note")
	if strings.TrimSpace(out) != "persist" {
		t.Fatalf("home did not persist: %q", out)
	}
	if err := b.Stop(ctx, ref2, backend.StopMode{Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.DestroyRuntime(ctx, ref2); err != nil {
		t.Fatal(err)
	}
	if err := b.DestroyVolumes(ctx, spec.SandboxID, []string{spec.Volumes[0].Name, spec.Volumes[1].Name}); err != nil {
		t.Fatalf("DestroyVolumes: %v", err)
	}
	vols, _ = b.Engine().VolumeList(ctx, map[string]string{LabelSandbox: spec.SandboxID})
	if len(vols) != 0 {
		t.Fatalf("volumes remain after purge: %+v", vols)
	}
	refs, err := b.ListRuntimes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		if r.SandboxID == spec.SandboxID {
			t.Fatalf("runtime still listed: %+v", r)
		}
	}
}

func TestIntegrationRestrictedEgressNetworkLifecycle(t *testing.T) {
	b := newTestBackend(t)
	ensureHeadlessImage(t, b)
	spec := headlessSpec("s-net-01", "r-net-01")
	spec.Network = backend.NetworkRestrictedEgress
	ref := startSandbox(t, b, spec)
	ctx := context.Background()
	out, _ := execOut(t, b, ref, "sh", "-c", "ls /sys/class/net")
	if !strings.Contains(out, "eth0") {
		t.Fatalf("restricted egress runtime has no interface: %q", out)
	}
	n, err := b.Engine().NetworkInspect(ctx, networkName(spec.SandboxID))
	if err != nil || n.Labels[LabelSandbox] != spec.SandboxID || n.Internal {
		t.Fatalf("sandbox network = %+v, %v", n, err)
	}
	if err := b.Stop(ctx, ref, backend.StopMode{Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.DestroyRuntime(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Engine().NetworkInspect(ctx, networkName(spec.SandboxID)); !engine.IsNotFound(err) {
		t.Fatalf("sandbox network should be gone: %v", err)
	}
}

func TestIntegrationOwnershipChecksRejectForeignRefs(t *testing.T) {
	b := newTestBackend(t)
	ensureHeadlessImage(t, b)
	ref := startSandbox(t, b, headlessSpec("s-own-01", "r-own-01"))
	ctx := context.Background()
	forged := backend.RuntimeRef{ID: ref.ID, SandboxID: "someone-else", RunID: ref.RunID}
	if err := b.Stop(ctx, forged, backend.StopMode{Force: true}); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("forged stop: %v", err)
	}
	if _, err := b.Executor(forged).Exec(ctx, backend.Command{Argv: []string{"id"}}); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("forged exec: %v", err)
	}
	var notFound *ops.Error
	_, err := b.Executor(backend.RuntimeRef{ID: "does-not-exist"}).Exec(ctx, backend.Command{Argv: []string{"id"}})
	if !errors.As(err, &notFound) || notFound.Category != ops.CategoryNotFound {
		t.Fatalf("missing container exec: %v", err)
	}
}

// TestIntegrationVolumeFileRoundTripThroughStagedContent exercises the
// configuration helper against the real daemon: content is staged into the
// helper as files and copied into the sandbox's home volume, read back
// byte-for-byte, and removals take effect. Before this the payload rode in
// the helper's argv, so nothing proved the staged path works at all.
func TestIntegrationVolumeFileRoundTripThroughStagedContent(t *testing.T) {
	b := newTestBackend(t)
	spec := headlessSpec("volfiles", "r1")
	ref := startSandbox(t, b, spec)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// Content that would be mangled by a shell or an argv round trip: a
	// newline, a quote, a colon, a NUL byte and a non-ASCII character.
	tricky := []byte("line1\nline\"2\ncolon:value\x00\xc3\xa9 end\n")
	big := bytes.Repeat([]byte("abc123\n"), 40000) // ~280 KiB
	files := map[string][]byte{
		".claude/CLAUDE.md":     tricky,
		".claude/settings.json": []byte(`{"permissions":{"allow":["Bash(ls:*)"]}}`),
		"nested/deep/file.txt":  big,
	}
	if err := b.WriteVolumeFiles(ctx, spec, backend.VolumeWriteRequest{Root: spec.Home, Files: files}); err != nil {
		t.Fatalf("WriteVolumeFiles: %v", err)
	}
	paths := []string{".claude/CLAUDE.md", ".claude/settings.json", "nested/deep/file.txt"}
	got, err := b.ReadVolumeFiles(ctx, spec, backend.VolumeFileRequest{Root: spec.Home, Paths: paths})
	if err != nil {
		t.Fatalf("ReadVolumeFiles: %v", err)
	}
	for _, p := range paths {
		if !bytes.Equal(got[p], files[p]) {
			t.Fatalf("%s round trip differs: %d bytes back, %d written", p, len(got[p]), len(files[p]))
		}
	}
	// The sandbox user owns what was written, so the agent can read it.
	out, code := execOut(t, b, ref, "stat", "-c", "%U:%G %a", spec.Home+"/.claude/CLAUDE.md")
	if code != 0 || !strings.HasPrefix(out, "dev:dev") {
		t.Fatalf("ownership = %q (exit %d)", out, code)
	}
	// A second write replaces one file and removes another.
	if err := b.WriteVolumeFiles(ctx, spec, backend.VolumeWriteRequest{Root: spec.Home,
		Files:  map[string][]byte{".claude/CLAUDE.md": []byte("replaced\n")},
		Remove: []string{".claude/settings.json"}}); err != nil {
		t.Fatalf("second WriteVolumeFiles: %v", err)
	}
	got, err = b.ReadVolumeFiles(ctx, spec, backend.VolumeFileRequest{Root: spec.Home, Paths: paths})
	if err != nil {
		t.Fatal(err)
	}
	if string(got[".claude/CLAUDE.md"]) != "replaced\n" {
		t.Fatalf("replacement = %q", got[".claude/CLAUDE.md"])
	}
	if _, ok := got[".claude/settings.json"]; ok {
		t.Fatal("the removed file must be gone")
	}
	if !bytes.Equal(got["nested/deep/file.txt"], big) {
		t.Fatal("an untouched file must survive the batch")
	}
	// No helper container is left behind.
	list, err := b.client.ContainerList(ctx, map[string]string{LabelSandbox: spec.SandboxID})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.Labels[LabelRole] == RoleHelper {
			t.Fatalf("helper container left behind: %+v", c.Names)
		}
	}
}

// TestIntegrationPinnedImageSurvivesItsTagMovingOn reproduces the failure
// the first `smith upgrade` on the production host hit. A sandbox pins the
// reference the daemon reported at start, "<name>@sha256:<id>". Importing a
// newer build under the same tag moves the name, and the daemon then no
// longer answers to that pairing although the old image is still present by
// ID. Every existing sandbox on that tag became unstartable, and the upgrade
// that would have moved them failed on its own backup.
func TestIntegrationPinnedImageSurvivesItsTagMovingOn(t *testing.T) {
	b := newTestBackend(t)
	ensureHeadlessImage(t, b)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	tag := "smith-it-moving:pin"
	derived := func(label string) string {
		tarCtx, err := engine.TarFiles(map[string][]byte{
			"Dockerfile": []byte("FROM " + headlessTag + "\nLABEL smith.test.marker=" + label + "\n"),
		})
		if err != nil {
			t.Fatal(err)
		}
		id, err := b.BuildImage(ctx, bytes.NewReader(tarCtx), tag, nil, nil)
		if err != nil {
			t.Fatalf("build %s: %v", label, err)
		}
		return id
	}
	firstID := derived("first")
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		_ = b.client.ImageRemove(cctx, tag, true)
		_ = b.client.ImageRemove(cctx, firstID, true)
	})

	// What a sandbox created now would pin.
	pinned, err := b.ResolveImage(ctx, tag)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pinned, "@sha256:") {
		t.Fatalf("pinned form = %q", pinned)
	}

	// A newer build takes the tag; the first image loses the pairing.
	secondID := derived("second")
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		_ = b.client.ImageRemove(cctx, secondID, true)
	})
	if secondID == firstID {
		t.Fatal("the second build must differ")
	}
	moved, err := b.ResolveImage(ctx, tag)
	if err != nil {
		t.Fatal(err)
	}
	if moved == pinned {
		t.Fatalf("the tag must now resolve to the new image: %q", moved)
	}

	// The pinned reference still resolves, because the image it names is
	// still there by ID, and it resolves to something the daemon answers to:
	// the ID itself. Returning the stale pairing would look right and then
	// fail the container create with "No such image", which is exactly what
	// the second upgrade attempt on the production host did.
	still, err := b.ResolveImage(ctx, pinned)
	if err != nil {
		t.Fatalf("pinned image must survive its tag moving on: %v", err)
	}
	if still != firstID {
		t.Fatalf("resolved %q, want the image id %q", still, firstID)
	}
	created, err := b.client.ContainerCreate(ctx, "smith-it-moving-probe", engine.ContainerCreateRequest{
		Image: still, Entrypoint: []string{"/bin/sh", "-c", "exit 0"},
		HostConfig: engine.HostConfig{NetworkMode: "none", RestartPolicy: engine.RestartPolicy{Name: "no"}},
	})
	if err != nil {
		t.Fatalf("a container must be creatable from the resolved image: %v", err)
	}
	_ = b.client.ContainerRemove(ctx, created.ID, true)
	// A digest of an image that was never there stays not found.
	if _, err := b.ResolveImage(ctx, "smith-it-moving@sha256:"+strings.Repeat("00", 32)); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("an unknown digest must stay not found: %v", err)
	}
}

// TestIntegrationSandboxDNSFailsFast proves the sealed resolv.conf on the
// real daemon: a lookup from a sandbox returns within a second instead of
// hanging on an embedded resolver whose upstream never answers, and the
// sandbox's own hostname and localhost still resolve through /etc/hosts.
func TestIntegrationSandboxDNSFailsFast(t *testing.T) {
	b := newTestBackend(t)
	spec := headlessSpec("dnsfast", "r1")
	ref := startSandbox(t, b, spec)
	out, code := execOut(t, b, ref, "cat", "/etc/resolv.conf")
	if code != 0 || !strings.Contains(out, "nameserver 127.0.0.1") {
		t.Fatalf("resolv.conf in the sandbox = %q (exit %d)", out, code)
	}
	// Measured inside the sandbox so the relay and exec setup do not count.
	out, _ = execOut(t, b, ref, "/bin/sh", "-c", "s=$(date +%s%N); getent hosts example.com >/dev/null 2>&1; echo rc=$? ms=$(( ($(date +%s%N)-s)/1000000 ))")
	var rc, ms int
	if _, err := fmt.Sscanf(strings.TrimSpace(out), "rc=%d ms=%d", &rc, &ms); err != nil {
		t.Fatalf("unexpected output %q: %v", out, err)
	}
	if rc == 0 {
		t.Fatalf("a sandbox must not resolve public names itself: %q", out)
	}
	if ms > 1500 {
		t.Fatalf("lookup failure took %d ms; the sealed resolv.conf must fail fast", ms)
	}
	if out, code := execOut(t, b, ref, "getent", "hosts", "localhost"); code != 0 || !strings.Contains(out, "localhost") {
		t.Fatalf("localhost must still resolve through /etc/hosts: %q (exit %d)", out, code)
	}
}

// TestIntegrationRemoveImageSurvivesACycleOfParents replays what hung the
// image refresh on the reference host (2026-10-22, T-0003). Docker 29 with the
// containerd image store records a parent when it loads an image, and
// loading an image it already holds can close a cycle of parents; a
// pruning delete then walks that cycle without end. Removing a refreshed
// layer must not prune, so it finishes whatever the parents say.
func TestIntegrationRemoveImageSurvivesACycleOfParents(t *testing.T) {
	b := newTestBackend(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	tag := "smith-it-cycle:v1"
	var created []string
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		// Tags first, then the images, the layers before the full builds
		// under them: a parent with children is refused.
		refs := []string{tag, tag + "-candidate", tag + "-base"}
		for i := len(created) - 1; i >= 0; i-- {
			refs = append(refs, created[i])
		}
		for _, ref := range refs {
			_ = b.client.ImageRemove(cctx, ref, false)
		}
	})
	// Two tiny full builds, saved and removed again, as the operator's
	// daemon would hand them over.
	archives := map[string]string{}
	ids := map[string]string{}
	for _, name := range []string{"a", "b"} {
		tarCtx, err := engine.TarFiles(map[string][]byte{
			"Dockerfile": []byte("FROM scratch\nCOPY f /f\nCMD [\"/f\"]\nLABEL smith.test.cycle=" + name + " smith.image.recipe=cycle\n"),
			"f":          []byte(name),
		})
		if err != nil {
			t.Fatal(err)
		}
		id, err := b.BuildImage(ctx, bytes.NewReader(tarCtx), tag, nil, nil)
		if err != nil {
			t.Fatalf("build %s: %v", name, err)
		}
		rc, err := b.client.ImageSave(ctx, []string{tag})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), name+".tar")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(f, rc)
		_ = rc.Close()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatal(err)
		}
		// Nothing is loaded yet, so no cycle exists and the pruning delete
		// also takes the build's intermediate images.
		if err := b.client.ImageRemove(ctx, tag, true); err != nil {
			t.Fatal(err)
		}
		archives[name], ids[name] = path, id
		created = append(created, id)
	}
	load := func(name string) {
		f, err := os.Open(archives[name])
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if _, err := b.LoadImage(ctx, f, nil); err != nil {
			t.Fatalf("load %s: %v", name, err)
		}
	}
	// refresh tags the full build as the base, commits a layer on it and
	// moves the tag to the layer, as imagerefresh.Apply does.
	refresh := func(base string) string {
		if err := b.TagImage(ctx, base, tag+"-base"); err != nil {
			t.Fatal(err)
		}
		files, err := engine.TarFiles(map[string][]byte{"g": []byte("refresh")})
		if err != nil {
			t.Fatal(err)
		}
		id, err := b.CommitLayer(ctx, base, "/", bytes.NewReader(files), map[string]string{"smith.image.refresh-of": base}, tag+"-candidate")
		if err != nil {
			t.Fatalf("commit on %s: %v", base, err)
		}
		created = append(created, id)
		if err := b.TagImage(ctx, id, tag); err != nil {
			t.Fatal(err)
		}
		if err := b.UntagImage(ctx, tag+"-candidate"); err != nil {
			t.Fatal(err)
		}
		return id
	}
	load("a")
	first := refresh(ids["a"])
	load("b")
	refresh(ids["b"])
	// The full build a lost its tag to b and carries a refreshed layer: an
	// image a plain listing hides as an intermediate, and the one gc has to
	// find (the reference host 2026-10-24, T-0018).
	builds, err := b.UntaggedFullBuilds(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, img := range builds {
		seen[strings.TrimPrefix(img.ID, "sha256:")] = true
	}
	if !seen[strings.TrimPrefix(ids["a"], "sha256:")] || seen[strings.TrimPrefix(ids["b"], "sha256:")] {
		t.Fatalf("untagged full builds must hold a (%s) and not the tagged b (%s): %+v", ids["a"], ids["b"], builds)
	}
	// The full build a again, loaded although the daemon still holds it.
	load("a")
	refresh(ids["a"])

	rmCtx, rmCancel := context.WithTimeout(ctx, time.Minute)
	defer rmCancel()
	if err := b.RemoveImage(rmCtx, first); err != nil {
		t.Fatalf("removing the first refreshed layer: %v", err)
	}
	if _, err := b.ResolveImage(ctx, first); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("the first refreshed layer must be gone: %v", err)
	}
}
