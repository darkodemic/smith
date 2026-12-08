package qemu

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	internalimages "github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/vmimage"
	"github.com/darkodemic/smith/internal/vmseed"
)

// recorder stands in for systemd-run, systemctl and the host programs.
type recorder struct {
	calls     [][]string
	unit      map[string]unitState
	outputs   map[string]string
	listeners []net.Listener
}

func (r *recorder) run(ctx context.Context, name string, args []string, env []string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	if name == "systemd-run" {
		// The fake helper "starts": its socket appears, as virtiofsd's and
		// passt's would.
		for i, a := range args {
			if (a == "--socket-path" || a == "--socket") && i+1 < len(args) {
				if ln, err := net.Listen("unix", args[i+1]); err == nil {
					r.listeners = append(r.listeners, ln)
				}
			}
		}
	}
	if name == "systemctl" && len(args) >= 2 && args[1] == "show" {
		unit := args[len(args)-1]
		st := r.unit[unit]
		loaded := "not-found"
		if st.Loaded {
			loaded = "loaded"
		}
		active := st.Active
		if active == "" {
			active = "inactive"
		}
		return []byte("ActiveState=" + active + "\nSubState=" + st.Sub + "\nMainPID=0\nExecMainStatus=0\nResult=success\nLoadState=" + loaded + "\n"), nil
	}
	if name == "systemctl" && len(args) >= 2 && args[1] == "is-system-running" {
		return []byte("running\n"), nil
	}
	return []byte(r.outputs[name]), nil
}

func (r *recorder) exec(ctx context.Context, name string, args ...string) (string, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	// qemu-img create: materialize the file so that later stats succeed.
	if strings.HasSuffix(name, "qemu-img") && len(args) > 0 && args[0] == "create" {
		_ = os.WriteFile(args[len(args)-2], []byte("qcow2"), 0o600)
		if strings.HasSuffix(args[len(args)-1], ".qcow2") {
			_ = os.WriteFile(args[len(args)-1], []byte("qcow2"), 0o600)
		}
	}
	return r.outputs[name], nil
}

func (r *recorder) find(prefix ...string) [][]string {
	var out [][]string
	for _, c := range r.calls {
		if len(c) >= len(prefix) {
			match := true
			for i, p := range prefix {
				if c[i] != p {
					match = false
					break
				}
			}
			if match {
				out = append(out, c)
			}
		}
	}
	return out
}

func testBackend(t *testing.T) (*Backend, *recorder, string) {
	t.Helper()
	state := t.TempDir()
	rec := &recorder{unit: map[string]unitState{}, outputs: map[string]string{}}
	store := vmimage.Store{Dir: filepath.Join(state, "images", "vm")}
	// A stored guest image with a seed.
	dir := filepath.Join(store.Dir, "build")
	if err := os.MkdirAll(filepath.Join(dir, vmimage.SeedDir, "home-dev", ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	rootfs := []byte("rootfs")
	_ = os.WriteFile(filepath.Join(dir, vmimage.RootfsName), rootfs, 0o644)
	_ = os.WriteFile(filepath.Join(dir, vmimage.SeedDir, "home-dev", ".zshrc"), []byte("# seed\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, vmimage.SeedDir, "home-dev", ".config", "x"), []byte("x\n"), 0o644)
	sum := sha256.Sum256(rootfs)
	m := vmimage.Manifest{SchemaVersion: vmimage.SchemaVersion, Recipe: internalimages.RecipeVM, Tag: "smith-runtime-vm:test", Digest: "sha256:" + hex.EncodeToString(sum[:]),
		Size: int64(len(rootfs)), BuiltAt: time.Now(), BaseSerial: "20261016", Components: map[string]string{}, Inputs: internalimages.Inputs{Digest: "sha256:" + strings.Repeat("a", 64), Parts: map[string]string{}}}
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, filepath.Join(store.Dir, m.DigestHex())); err != nil {
		t.Fatal(err)
	}
	cfg := config.QEMUBackend{Enabled: true, Binary: "/usr/bin/qemu-system-x86_64", Virtiofsd: "/usr/lib/virtiofsd", Passt: "/usr/bin/passt", DefaultCPUs: 2, DockerDiskMax: 8 << 30, MemoryMargin: 256 << 20}
	sockRoot, err := os.MkdirTemp("/tmp", "sv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, ln := range rec.listeners {
			_ = ln.Close()
		}
		_ = os.RemoveAll(sockRoot)
	})
	// The ids differ from the test process's own on purpose: the shares
	// must translate to the runtime account's ids, never to the daemon's.
	b, err := New(Options{StateDir: state, Config: cfg, Images: store, Exec: rec.exec, Systemd: &systemd{Run: rec.run}, DefaultMemoryMiB: 1024, SocketRoot: sockRoot, HostUID: 4242, HostGID: 4343})
	if err != nil {
		t.Fatal(err)
	}
	return b, rec, state
}

const sandboxID = "0f1e2d3c-4b5a-6978-8a9b-0c1d2e3f4a5b"

func testSpec(state string) backend.SandboxSpec {
	identity := filepath.Join(state, "sandboxes", sandboxID, "identity")
	access := filepath.Join(state, "sandboxes", sandboxID, "access")
	_ = os.MkdirAll(identity, 0o700)
	_ = os.MkdirAll(access, 0o755)
	return backend.SandboxSpec{SandboxID: sandboxID, RunID: "run-0001", Name: "demo", Image: "smith-runtime-vm:test", Profile: backend.ProfileVMIsolated,
		Network: backend.NetworkRestrictedEgress, User: "dev", Workspace: "/workspace", Home: "/home/dev",
		Volumes: []backend.VolumeSpec{{Name: "smith-x-workspace", MountPath: "/workspace"}, {Name: "smith-x-home", MountPath: "/home/dev"}},
		Mounts:  []backend.MountSpec{{HostPath: identity, ContainerPath: "/run/smith-identity"}, {HostPath: access, ContainerPath: "/run/smith-access"}},
		Env:     map[string]string{"SMITH_SANDBOX_ID": sandboxID, "HTTPS_PROXY": "http://session:t@10.0.2.2:3128"},
		Limits:  backend.ResourceLimits{MemoryMax: 2 << 30}}
}

func TestProvisionWritesTheRunTheSeedAndTheControlKey(t *testing.T) {
	ctx := context.Background()
	b, rec, state := testBackend(t)
	spec := testSpec(state)
	created, err := b.EnsureVolumesDetailed(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 2 {
		t.Fatalf("created = %v", created)
	}
	if err := b.InitVolumes(ctx, spec, created); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(state, "sandboxes", sandboxID, "vm", "home")
	if data, err := os.ReadFile(filepath.Join(home, ".config", "x")); err != nil || string(data) != "x\n" {
		t.Fatalf("the home must be seeded from the image: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(state, "sandboxes", sandboxID, "vm", dockerDiskFile)); err != nil {
		t.Fatalf("the Docker disk must exist: %v", err)
	}
	ref, err := b.Provision(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if ref.Backend != backend.BackendQEMU || ref.SandboxID != sandboxID || ref.RunID != "run-0001" {
		t.Fatalf("ref = %+v", ref)
	}
	run := b.runDir(sandboxID, "run-0001")
	for _, f := range []string{overlayFile, controlKeyFile, runRecord} {
		if _, err := os.Stat(filepath.Join(run, f)); err != nil {
			t.Fatalf("run dir lacks %s: %v", f, err)
		}
	}
	if st, _ := os.Stat(filepath.Join(run, controlKeyFile)); st.Mode().Perm() != 0o600 {
		t.Fatalf("control key mode = %o", st.Mode().Perm())
	}
	seed, err := vmseed.Load(b.seedDir(sandboxID))
	if err != nil {
		t.Fatal(err)
	}
	if seed.SandboxID != sandboxID || seed.UID != 1000 || seed.Env["HTTPS_PROXY"] == "" || seed.DockerDisk != dockerDiskSerial {
		t.Fatalf("seed = %+v", seed)
	}
	paths := map[string]string{}
	for _, m := range seed.Mounts {
		paths[m.Tag] = m.Path
	}
	if paths["smith-identity"] != "/run/smith-identity-src" || paths["smith-access"] != "/run/smith-access" {
		t.Fatalf("seed mounts = %v", paths)
	}
	if data, err := os.ReadFile(filepath.Join(b.seedDir(sandboxID), vmseed.ControlAuthorizedKeys)); err != nil || !strings.HasPrefix(string(data), "ssh-ed25519 ") {
		t.Fatalf("control authorized key = %q, %v", data, err)
	}
	info, err := b.readRun(sandboxID, "run-0001")
	if err != nil || info.CID < 100 || info.MemoryMiB != 2048 || info.CPUs != 2 || len(info.Shares) != 6 {
		t.Fatalf("run = %+v, %v", info, err)
	}
	if overlay := rec.find(b.qemuImg(), "create"); len(overlay) != 2 { // the Docker disk and the overlay
		t.Fatalf("qemu-img create calls = %v", overlay)
	}
	if _, err := b.Provision(ctx, spec); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("a second provision of the same run must conflict: %v", err)
	}
	// The container profile is refused: this backend never runs it.
	bad := spec
	bad.Profile = backend.ProfileInteractive
	if _, err := b.Provision(ctx, bad); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("container profile: %v", err)
	}
	if st, err := b.Inspect(ctx, ref); err != nil || st.State != backend.RuntimeCreated {
		t.Fatalf("a provisioned, unstarted runtime is created: %+v, %v", st, err)
	}
	if st, err := b.Inspect(ctx, backend.RuntimeRef{SandboxID: sandboxID, RunID: "nope"}); err != nil || st.State != backend.RuntimeMissing {
		t.Fatalf("an unknown run is missing: %+v, %v", st, err)
	}
}

func TestStartBuildsTheUnitsAndTheQEMUCommandLine(t *testing.T) {
	ctx := context.Background()
	b, rec, state := testBackend(t)
	spec := testSpec(state)
	if _, err := b.EnsureVolumesDetailed(ctx, spec); err != nil {
		t.Fatal(err)
	}
	ref, err := b.Provision(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	// The helper sockets appear as the fakes "start".
	run := b.runDir(sandboxID, "run-0001")
	sockets := b.sockDir(sandboxID, "run-0001")
	if err := b.Start(ctx, ref); err != nil {
		t.Fatal(err)
	}
	slice := sliceName(sandboxID)
	if props := rec.find("systemctl", "--user", "set-property", "--runtime", slice); len(props) != 1 || !strings.Contains(strings.Join(props[0], " "), "MemoryMax="+itoa(int64(2048<<20+256<<20))) {
		t.Fatalf("slice limits = %v", props)
	}
	starts := rec.find("systemd-run")
	if len(starts) != 8 { // 6 shares, passt, qemu
		t.Fatalf("systemd-run calls = %d", len(starts))
	}
	joined := strings.Join(starts[len(starts)-1], " ")
	for _, want := range []string{
		"--unit " + unitName(sandboxID, "run-0001", ""), "Slice=" + slice, "/usr/bin/qemu-system-x86_64",
		"-m 2048M", "-smp 2", "guest-cid=", "serial=" + dockerDiskSerial, "tag=workspace", "tag=smith-identity",
		"stream,id=net0,addr.type=unix,addr.path=" + filepath.Join(sockets, passtSocket), "cache=none",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("qemu unit lacks %q:\n%s", want, joined)
		}
	}
	virtiofs := strings.Join(starts[0], " ")
	for _, want := range []string{"/usr/lib/virtiofsd", "--sandbox namespace", "--shared-dir " + filepath.Join(state, "sandboxes", sandboxID, "vm", "workspace"),
		"--translate-uid map:1000:4242:1", "--translate-uid squash-guest:0:4242:1000", "--translate-uid squash-guest:1001:4242:64535",
		"--translate-gid map:1000:4343:1", "--translate-gid squash-guest:0:4343:1000", "--translate-gid squash-guest:1001:4343:64535"} {
		if !strings.Contains(virtiofs, want) {
			t.Fatalf("virtiofsd unit lacks %q:\n%s", want, virtiofs)
		}
	}
	passt := strings.Join(starts[6], " ")
	// --dns none: the guest gets no resolver (the host drops the runtime
	// account's DNS, handover A11); passt advertises the host's resolv.conf
	// otherwise, and every lookup in the guest then waits for a timeout
	// (T2 on the reference host, 13 November 2026).
	if strings.Contains(passt, "--dns-forward") {
		t.Fatalf("passt must not forward DNS: %s", passt)
	}
	for _, want := range []string{"/usr/bin/passt", "--address " + GuestAddress, "--gateway " + GuestGateway, "--map-host-loopback " + GuestGateway, "--dns none"} {
		if !strings.Contains(passt, want) {
			t.Fatalf("passt unit lacks %q:\n%s", want, passt)
		}
	}
	// A no-egress sandbox gets no network at all.
	noNet := spec
	noNet.RunID, noNet.Network = "run-0002", backend.NetworkNoEgress
	ref2, err := b.Provision(ctx, noNet)
	if err != nil {
		t.Fatal(err)
	}
	before := len(rec.calls)
	if err := b.Start(ctx, ref2); err != nil {
		t.Fatal(err)
	}
	for _, c := range rec.calls[before:] {
		if strings.Contains(strings.Join(c, " "), "passt") || strings.Contains(strings.Join(c, " "), "-netdev") {
			t.Fatalf("a no-egress VM must have no network: %v", c)
		}
	}
	// Stop without a reachable QMP socket still stops the slice.
	if err := b.Stop(ctx, ref, backend.StopMode{GracePeriod: time.Second}); err != nil {
		t.Fatal(err)
	}
	if stops := rec.find("systemctl", "--user", "stop", slice); len(stops) == 0 {
		t.Fatal("stop must stop the sandbox slice")
	}
	if err := b.DestroyRuntime(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(run); !os.IsNotExist(err) {
		t.Fatal("the run directory must be gone")
	}
	refs, err := b.ListRuntimes(ctx)
	if err != nil || len(refs) != 1 || refs[0].RunID != "run-0002" || refs[0].Backend != backend.BackendQEMU {
		t.Fatalf("ListRuntimes = %+v, %v", refs, err)
	}
	cid, err := b.VsockCID(ctx, ref2)
	if err != nil || cid < 100 {
		t.Fatalf("VsockCID = %d, %v", cid, err)
	}
}

func TestVolumeFilesAndArchivesWorkOnTheHostDirectories(t *testing.T) {
	ctx := context.Background()
	b, _, state := testBackend(t)
	spec := testSpec(state)
	if _, err := b.EnsureVolumesDetailed(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.WriteVolumeFiles(ctx, spec, backend.VolumeWriteRequest{Root: "/home/dev/.config/smith", Files: map[string][]byte{"a.json": []byte("{}"), "sub/b.txt": []byte("b")}}); err != nil {
		t.Fatal(err)
	}
	got, err := b.ReadVolumeFiles(ctx, spec, backend.VolumeFileRequest{Root: "/home/dev/.config/smith", Paths: []string{"a.json", "sub/b.txt", "missing"}})
	if err != nil || string(got["a.json"]) != "{}" || string(got["sub/b.txt"]) != "b" || len(got) != 2 {
		t.Fatalf("read = %v, %v", got, err)
	}
	if _, err := b.ReadVolumeFiles(ctx, spec, backend.VolumeFileRequest{Root: "/etc", Paths: []string{"passwd"}}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a root outside the volumes must be refused: %v", err)
	}
	if _, err := b.ReadVolumeFiles(ctx, spec, backend.VolumeFileRequest{Root: "/home/dev", Paths: []string{"../x"}}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a parent path must be refused: %v", err)
	}
	// A symlink on the path is refused for writes and reads.
	home := filepath.Join(state, "sandboxes", sandboxID, "vm", "home")
	if err := os.Symlink("/tmp", filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	if err := b.WriteVolumeFiles(ctx, spec, backend.VolumeWriteRequest{Root: "/home/dev", Files: map[string][]byte{"link/x": []byte("x")}}); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("symlink write: %v", err)
	}
	if err := b.WriteVolumeFiles(ctx, spec, backend.VolumeWriteRequest{Root: "/home/dev/.config/smith", Remove: []string{"a.json"}}); err != nil {
		t.Fatal(err)
	}
	// Archive and restore round trip of the workspace.
	ws := filepath.Join(state, "sandboxes", sandboxID, "vm", "workspace")
	_ = os.MkdirAll(filepath.Join(ws, "repo"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, "repo", "main.go"), []byte("package main\n"), 0o644)
	rc, err := b.ArchiveVolume(ctx, spec, "/workspace")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	tr := tar.NewReader(bytes.NewReader(archive))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names[hdr.Name] = true
	}
	// The names sit under the base name of the mount, as the container
	// backend's archive has them and the export expects them.
	if !names["workspace/repo/"] || !names["workspace/repo/main.go"] || len(names) != 2 {
		t.Fatalf("archive names = %v", names)
	}
	other := spec
	other.SandboxID = "1f1e2d3c-4b5a-6978-8a9b-0c1d2e3f4a5b"
	if _, err := b.EnsureVolumesDetailed(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := b.RestoreVolume(ctx, other, "/workspace", bytes.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(state, "sandboxes", other.SandboxID, "vm", "workspace", "repo", "main.go")
	if data, err := os.ReadFile(restored); err != nil || string(data) != "package main\n" {
		t.Fatalf("restored = %q, %v", data, err)
	}
	// Archives that escape the volume are refused: a parent reference, a
	// name outside the mount's base name, and a chain of links each of
	// which stays inside on its own, which the host extract must not
	// follow.
	evil := func(entries ...tar.Header) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, h := range entries {
			h := h
			if h.Typeflag == tar.TypeReg {
				h.Size = 1
			}
			_ = tw.WriteHeader(&h)
			if h.Typeflag == tar.TypeReg {
				_, _ = tw.Write([]byte("x"))
			}
		}
		_ = tw.Close()
		return buf.Bytes()
	}
	for what, archive := range map[string][]byte{
		"a parent reference": evil(tar.Header{Name: "workspace/../escape", Mode: 0o644, Typeflag: tar.TypeReg}),
		"another base name":  evil(tar.Header{Name: "escape", Mode: 0o644, Typeflag: tar.TypeReg}),
		"a chain of links": evil(
			tar.Header{Name: "workspace/d/", Mode: 0o755, Typeflag: tar.TypeDir},
			tar.Header{Name: "workspace/d/up", Typeflag: tar.TypeSymlink, Linkname: ".."},
			tar.Header{Name: "workspace/d/up/esc", Typeflag: tar.TypeSymlink, Linkname: ".."},
			tar.Header{Name: "workspace/d/up/esc/pwned", Mode: 0o644, Typeflag: tar.TypeReg}),
		"a file over a link": evil(
			tar.Header{Name: "workspace/l", Typeflag: tar.TypeSymlink, Linkname: "repo/main.go"},
			tar.Header{Name: "workspace/l", Mode: 0o644, Typeflag: tar.TypeReg}),
		"the volume's own mark": evil(
			tar.Header{Name: "workspace/a/up", Typeflag: tar.TypeSymlink, Linkname: ".."},
			tar.Header{Name: "workspace/" + initializedMark, Typeflag: tar.TypeSymlink, Linkname: "a/up/victim"}),
	} {
		if err := b.RestoreVolume(ctx, other, "/workspace", bytes.NewReader(archive)); ops.CategoryOf(err) != ops.CategoryPolicy {
			t.Fatalf("%s: %v", what, err)
		}
	}
	for _, p := range []string{filepath.Join(state, "sandboxes", other.SandboxID, "vm", "pwned"), filepath.Join(state, "sandboxes", other.SandboxID, "pwned")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("an entry escaped to %s", p)
		}
	}
	if data, err := os.ReadFile(restored); err != nil || string(data) != "package main\n" {
		t.Fatalf("the restored file after the refused archives = %q, %v", data, err)
	}
	// The mark is written without following a link at its place.
	victim := filepath.Join(state, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	markPath := filepath.Join(state, "sandboxes", other.SandboxID, "vm", "workspace", initializedMark)
	_ = os.Remove(markPath)
	if err := os.Symlink(victim, markPath); err != nil {
		t.Fatal(err)
	}
	if err := b.RestoreVolume(ctx, other, "/workspace", bytes.NewReader(archive)); err == nil {
		t.Fatal("a restore wrote its mark through a link")
	}
	if data, err := os.ReadFile(victim); err != nil || string(data) != "keep" {
		t.Fatalf("the file behind the mark = %q, %v", data, err)
	}
	vols, err := b.ListVolumes(ctx)
	if err != nil || len(vols) != 4 {
		t.Fatalf("ListVolumes = %+v, %v", vols, err)
	}
	if err := b.DestroyVolumes(ctx, other.SandboxID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(state, "sandboxes", other.SandboxID, "vm")); !os.IsNotExist(err) {
		t.Fatal("the vm directory must be gone after the purge")
	}
}

func TestNewTakesTheRuntimeAccountsIdsNotTheProcessOnes(t *testing.T) {
	// smithd runs with Group=smith-control, but the share daemons run as
	// units of the runtime account's user manager, with the account's
	// primary gid; on the reference host the mismatch (951 against 956) made every
	// create on a share fail with EINVAL (T2, 13 November 2026).
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	b, err := New(Options{StateDir: t.TempDir(), Config: config.QEMUBackend{}, Images: vmimage.Store{Dir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	if b.uid != me.Uid || b.gid != me.Gid {
		t.Fatalf("ids = %s:%s, want the account entry %s:%s", b.uid, b.gid, me.Uid, me.Gid)
	}
}

// withHostPrograms points the backend's three host programs at files that
// exist, so that Probe gets past its existence check on a machine without
// the QEMU packages (a CI runner). Nothing executes them: the tests replace
// the exec and systemd calls.
func withHostPrograms(t *testing.T, b *Backend) {
	t.Helper()
	dir := t.TempDir()
	for name, field := range map[string]*string{"qemu-system-x86_64": &b.cfg.Binary, "virtiofsd": &b.cfg.Virtiofsd, "passt": &b.cfg.Passt} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		*field = path
	}
}

func TestProbeOpensTheDevicesInTheUserManager(t *testing.T) {
	// smithd runs with PrivateDevices=yes, so /dev/kvm is not in its own
	// /dev; the check must run where QEMU runs, as a unit of the runtime
	// account's user manager (T2 on the reference host, 13 November 2026).
	b, rec, _ := testBackend(t)
	withHostPrograms(t, b)
	if _, err := b.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	probes := rec.find("systemd-run", "--user", "--wait")
	if len(probes) != 1 {
		t.Fatalf("expected one device probe unit, got %v", rec.calls)
	}
	argv := strings.Join(probes[0], " ")
	for _, want := range []string{"--pipe", "--collect", "-- /bin/sh -c " + deviceProbe} {
		if !strings.Contains(argv, want) {
			t.Fatalf("probe unit lacks %q: %s", want, argv)
		}
	}
	if strings.Contains(argv, "--unit") {
		t.Fatalf("the probe unit must be anonymous, so that two probes never collide: %s", argv)
	}
}

func TestProbeReportsAMissingHostProgram(t *testing.T) {
	b, rec, _ := testBackend(t)
	withHostPrograms(t, b)
	b.cfg.Passt = filepath.Join(t.TempDir(), "passt")
	_, err := b.Probe(context.Background())
	if err == nil {
		t.Fatal("a missing host program must fail the probe")
	}
	if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("category = %s", ops.CategoryOf(err))
	}
	if !strings.Contains(err.Error(), "VM backend program missing: "+b.cfg.Passt) {
		t.Fatalf("error does not name the missing program: %s", err)
	}
	if probes := rec.find("systemd-run", "--user", "--wait"); len(probes) != 0 {
		t.Fatalf("the device probe must not run without the host programs: %v", probes)
	}
}

func TestProbeReportsADeviceTheAccountCannotOpen(t *testing.T) {
	b, rec, _ := testBackend(t)
	withHostPrograms(t, b)
	inner := rec.run
	b.sd.Run = func(ctx context.Context, name string, args []string, env []string) ([]byte, error) {
		if name == "systemd-run" && slices.Contains(args, "--wait") {
			return []byte("/bin/sh: line 1: /dev/vhost-vsock: Permission denied\n"), errors.New("exit status 1")
		}
		return inner(ctx, name, args, env)
	}
	_, err := b.Probe(context.Background())
	if err == nil {
		t.Fatal("a device the account cannot open must fail the probe")
	}
	if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("category = %s", ops.CategoryOf(err))
	}
	msg := err.Error()
	for _, want := range []string{"from its user manager", "/dev/vhost-vsock: Permission denied", "kvm group", "vhost_vsock"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error lacks %q: %s", want, msg)
		}
	}
}

func TestCommandLineAndTags(t *testing.T) {
	line := commandLine(backend.Command{Argv: []string{"/usr/bin/env", "a b", "it's"}, Env: []string{"K=v w"}, Cwd: "/workspace"}, false)
	if line != `/usr/local/libexec/smith-session-init vm exec --cwd /workspace --env 'K=v w' -- /usr/bin/env 'a b' 'it'\''s'` {
		t.Fatalf("line = %s", line)
	}
	if got := commandLine(backend.Command{Argv: []string{"/usr/local/libexec/smith-session-init", "agent", "stage"}, Cwd: "/", Env: []string{"A=1"}}, true); got != "cd / && env A=1 /usr/local/libexec/smith-session-init agent stage" {
		t.Fatalf("root line = %s", got)
	}
	if !rootAllowed([]string{"/usr/local/libexec/smith-session-init", "agent", "stage", "--id", "x"}) || rootAllowed([]string{"/usr/local/libexec/smith-session-init", "agent", "start"}) || rootAllowed([]string{"/bin/sh"}) {
		t.Fatal("root allowlist")
	}
	// The commit signing keys are staged as guest root too (ADR-0035 D3).
	if !rootAllowed([]string{"/usr/local/libexec/smith-session-init", "git-signing", "stage", "--gid", "1000"}) ||
		!rootAllowed([]string{"/usr/local/libexec/smith-session-init", "git-signing", "unstage"}) ||
		rootAllowed([]string{"/usr/local/libexec/smith-session-init", "git-signing", "run"}) {
		t.Fatal("root allowlist for git-signing")
	}
	for in, want := range map[string]string{"/run/smith-identity": "smith-identity", "/run/smith-access": "smith-access", "/run/smith-setup/current": "smith-setup-current", "/": "share"} {
		if got := shareTag(in); got != want {
			t.Fatalf("shareTag(%s) = %s, want %s", in, got, want)
		}
	}
	if unitName("sb", "run-123456789", "net") != "smith-vm-sb-run-1234-net.service" || sliceName("sb") != "smith-vm-sb.slice" || sliceName("7a1b-2c3d") != "smith-vm-7a1b2c3d.slice" {
		t.Fatal("unit names")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// TestProvisionNamesAHerdrCoreTerminalOnlyWhereTheGuestCanRunIt (ADR-0038
// D9): the session document names herdr-core for a guest image that knows
// it and a tools generation that carries it; either one missing is refused
// before anything of the run exists, and a Herdr TUI document never has the
// field.
func TestProvisionNamesAHerdrCoreTerminalOnlyWhereTheGuestCanRunIt(t *testing.T) {
	ctx := context.Background()
	b, _, state := testBackend(t)
	spec := testSpec(state)
	created, err := b.EnsureVolumesDetailed(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.InitVolumes(ctx, spec, created); err != nil {
		t.Fatal(err)
	}
	spec.Terminal = config.TerminalHerdrCore

	// The stored image predates the field.
	err = b.SupportsTerminal(ctx, spec.Image, config.TerminalHerdrCore)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "cannot run herdr-core") || !strings.Contains(ops.Coerce(err).Remediation, "smith install") {
		t.Fatalf("an older guest image: %v", err)
	}
	if _, err := b.Provision(ctx, spec); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("provision on an older guest image: %v", err)
	}
	if _, err := os.Stat(b.runDir(sandboxID, spec.RunID)); !os.IsNotExist(err) {
		t.Fatalf("a refused provision left its run directory: %v", err)
	}
	if err := b.SupportsTerminal(ctx, spec.Image, config.TerminalHerdrTUI); err != nil {
		t.Fatalf("every guest image runs Herdr TUI: %v", err)
	}

	// The image knows it, the tools generation does not carry it yet.
	im, err := b.images.Resolve(ctx, spec.Image)
	if err != nil {
		t.Fatal(err)
	}
	im.Manifest.Terminals = config.TerminalProviders()
	if err := im.Manifest.Write(im.Dir); err != nil {
		t.Fatal(err)
	}
	err = b.SupportsTerminal(ctx, spec.Image, config.TerminalHerdrCore)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "tools generation") || !strings.Contains(ops.Coerce(err).Remediation, "smith image refresh") {
		t.Fatalf("a tools generation without herdr-core: %v", err)
	}

	// Both at hand.
	gen := filepath.Join(state, "tools", "20261122T120000Z")
	if err := os.MkdirAll(gen, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gen, "herdr-core"), []byte("core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gen, filepath.Join(state, "tools", "current")); err != nil {
		t.Fatal(err)
	}
	if err := b.SupportsTerminal(ctx, spec.Image, config.TerminalHerdrCore); err != nil {
		t.Fatalf("image and tools at hand: %v", err)
	}
	if _, err := b.Provision(ctx, spec); err != nil {
		t.Fatal(err)
	}
	seed, err := vmseed.Load(b.seedDir(sandboxID))
	if err != nil || seed.Terminal != config.TerminalHerdrCore {
		t.Fatalf("seed terminal = %q, %v", seed.Terminal, err)
	}

	// Herdr TUI, named or not, leaves the document as an older guest reads it.
	for i, name := range []string{"", config.TerminalHerdrTUI} {
		spec.RunID, spec.Terminal = "run-000"+strconv.Itoa(i+2), name
		if _, err := b.Provision(ctx, spec); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(b.seedDir(sandboxID), vmseed.SessionFile))
		if err != nil || strings.Contains(string(data), `"terminal"`) {
			t.Fatalf("a Herdr TUI document must not name a terminal: %s %v", data, err)
		}
	}
}
