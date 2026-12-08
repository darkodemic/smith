//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/qemu"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ingress"
	"github.com/darkodemic/smith/internal/vmimage"
	"github.com/darkodemic/smith/internal/vmseed"
)

// TestVMBackendRunsAGuest is the T1 branch of the VM backend (ADR-0007
// amendment, ADR-0037): with SMITH_TEST_VM_IMAGE naming a guest image
// directory smith-imagebuild vm wrote, and /dev/kvm open to this user, it
// provisions, starts, drives and stops a real guest through the backend
// under the operator's own systemd user manager: the control channel over
// vsock, dockerd on the Docker disk, the workspace share, the relay's
// vsock path with an SSH login as dev, pause and resume, QMP power-off.
func TestVMBackendRunsAGuest(t *testing.T) {
	imageDir := os.Getenv("SMITH_TEST_VM_IMAGE")
	if imageDir == "" {
		t.Skip("SMITH_TEST_VM_IMAGE not set: vm backend prerequisites missing")
	}
	if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err != nil {
		t.Skip("/dev/kvm not usable: vm backend prerequisites missing")
	} else {
		_ = f.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	state := t.TempDir()
	// SMITH_TEST_VM_STATE keeps the state directory and a failed guest
	// alive for inspection: run.json, the serial console, the helper logs.
	keep := os.Getenv("SMITH_TEST_VM_STATE")
	if keep != "" {
		if err := os.MkdirAll(keep, 0o700); err != nil {
			t.Fatal(err)
		}
		state = keep
	}
	// The guest image into the store, as `smith image import --vm` would.
	var bundle bytes.Buffer
	if err := vmimage.Bundle(imageDir, &bundle); err != nil {
		t.Fatal(err)
	}
	store := vmimage.Store{Dir: filepath.Join(state, "images", "vm")}
	im, _, err := store.Import(ctx, &bundle, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default().Backends.QEMU
	cfg.Enabled = true
	if _, err := os.Stat(cfg.Virtiofsd); err != nil {
		cfg.Virtiofsd = "/usr/libexec/virtiofsd"
	}
	be, err := qemu.New(qemu.Options{StateDir: state, Config: cfg, Images: store, User: "dev", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.Probe(ctx); err != nil {
		t.Skipf("vm backend prerequisites missing: %v", err)
	}
	const sandboxID = "7a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	identityDir := filepath.Join(state, "sandboxes", sandboxID, "identity")
	accessDir := filepath.Join(state, "sandboxes", sandboxID, "access")
	if err := os.MkdirAll(accessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	id, err := access.GenerateHostIdentity(identityDir, sandboxID)
	if err != nil {
		t.Fatal(err)
	}
	// The operator's device key, as the access manager publishes it.
	devPub, devPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	devSSH, _ := ssh.NewPublicKey(devPub)
	if err := os.WriteFile(filepath.Join(accessDir, "authorized_keys"), ssh.MarshalAuthorizedKey(devSSH), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := backend.SandboxSpec{SandboxID: sandboxID, RunID: "run-t1", Name: "t1", Image: im.Manifest.Tag, Profile: backend.ProfileVMIsolated,
		Network: backend.NetworkRestrictedEgress, User: "dev", Workspace: "/workspace", Home: "/home/dev",
		Volumes: []backend.VolumeSpec{{Name: "ws", MountPath: "/workspace"}, {Name: "home", MountPath: "/home/dev"}},
		Mounts:  []backend.MountSpec{{HostPath: identityDir, ContainerPath: "/run/smith-identity"}, {HostPath: accessDir, ContainerPath: "/run/smith-access"}},
		Env:     map[string]string{"SMITH_SANDBOX_ID": sandboxID}, Limits: backend.ResourceLimits{MemoryMax: 2 << 30}}
	created, err := be.EnsureVolumesDetailed(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := be.InitVolumes(ctx, spec, created); err != nil {
		t.Fatal(err)
	}
	hostFile := filepath.Join(state, "sandboxes", sandboxID, "vm", "workspace", "from-host.txt")
	if err := os.WriteFile(hostFile, []byte("hello from the host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ref, err := be.Provision(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if keep != "" && t.Failed() {
			t.Logf("state kept at %s; stop the guest with: systemctl --user stop %s", state, "smith-vm-*")
			return
		}
		bg := context.Background()
		_ = be.Stop(bg, ref, backend.StopMode{Force: true})
		_ = be.DestroyRuntime(bg, ref)
	})
	start := time.Now()
	if err := be.Start(ctx, ref); err != nil {
		t.Fatal(err)
	}
	exec := be.Executor(ref)
	var res backend.ExecResult
	deadline := time.Now().Add(3 * time.Minute)
	for {
		res, err = exec.Exec(ctx, backend.Command{Argv: []string{"id"}, Timeout: 20 * time.Second})
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			stdout, stderr, _ := be.RuntimeLogs(ctx, ref, 4000)
			t.Fatalf("the guest did not answer on the control channel: %v\nconsole:\n%s\nqemu:\n%s", err, stdout, stderr)
		}
		time.Sleep(2 * time.Second)
	}
	t.Logf("control channel up %s after start: %s", time.Since(start).Round(time.Second), strings.TrimSpace(string(res.Stdout)))
	// A guest answers within seconds; a boot that takes minutes waits for
	// something that never comes (wait-online with --dns held the session
	// service for 120 s once the guest had no resolver, 13 November 2026).
	if up := time.Since(start); up > 60*time.Second {
		t.Fatalf("the control channel took %s; the boot waits on something", up.Round(time.Second))
	}
	if !strings.Contains(string(res.Stdout), "uid=1000(dev)") {
		t.Fatalf("commands run as the sandbox user: %q", res.Stdout)
	}
	// The workspace share, both directions.
	res, err = exec.Exec(ctx, backend.Command{Argv: []string{"sh", "-c", "cat /workspace/from-host.txt && echo back > /workspace/from-guest.txt && ls -ln /workspace"}, Timeout: 20 * time.Second})
	if err != nil || res.ExitCode != 0 || !strings.Contains(string(res.Stdout), "hello from the host") {
		t.Fatalf("workspace share: %+v, %v", res, err)
	}
	if data, err := os.ReadFile(filepath.Join(state, "sandboxes", sandboxID, "vm", "workspace", "from-guest.txt")); err != nil || string(data) != "back\n" {
		t.Fatalf("guest write not visible on the host: %q, %v", data, err)
	}
	// dockerd on the Docker disk.
	res, err = exec.Exec(ctx, backend.Command{Argv: []string{"sh", "-c", "docker info --format '{{.DockerRootDir}} {{.ServerVersion}}' && findmnt -no SOURCE /var/lib/docker"}, Timeout: 60 * time.Second})
	if err != nil || res.ExitCode != 0 || !strings.Contains(string(res.Stdout), "/var/lib/docker") || !strings.Contains(string(res.Stdout), "/dev/vd") {
		t.Fatalf("dockerd: %+v, %v", res, err)
	}
	// Root is allowed for the helpers only.
	if _, err := exec.Exec(ctx, backend.Command{Argv: []string{"id"}, User: "root"}); err == nil {
		t.Fatal("an arbitrary command as root must be refused")
	}
	// The relay's path: a vsock stream to the bridge carries an SSH login
	// as dev with the published key, pinned to the sandbox's host key.
	vs := ingress.VsockExecutor{CID: mustCID(t, ctx, be, ref), Port: vmseed.VsockPort}
	stream, err := vs.Stream(ctx, backend.Command{})
	if err != nil {
		t.Fatal(err)
	}
	signer, _ := ssh.NewSignerFromKey(devPriv)
	sconn, chans, reqs, err := ssh.NewClientConn(streamConn{stream}, "sandbox", &ssh.ClientConfig{User: "dev", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.FixedHostKey(id.PublicKey), Timeout: 20 * time.Second})
	if err != nil {
		t.Fatalf("ssh over the vsock relay path: %v", err)
	}
	client := ssh.NewClient(sconn, chans, reqs)
	sess, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	out, err := sess.Output("id -un && cat /run/smith-identity/ssh_host_ed25519_key 2>&1 | head -c 200; true")
	_ = sess.Close()
	_ = client.Close()
	if err != nil || !strings.HasPrefix(string(out), "dev\n") {
		t.Fatalf("dev login: %q, %v", out, err)
	}
	if !strings.Contains(string(out), "Permission denied") {
		t.Fatalf("the sandbox user must not read the host private key: %q", out)
	}
	// Pause and resume through QMP, stats from the slice.
	if st, err := be.Inspect(ctx, ref); err != nil || st.State != backend.RuntimeRunning {
		t.Fatalf("inspect = %+v, %v", st, err)
	}
	if err := be.Pause(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if st, _ := be.Inspect(ctx, ref); st.State != backend.RuntimePaused {
		t.Fatalf("after pause: %+v", st)
	}
	if err := be.Unpause(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if st, _ := be.Inspect(ctx, ref); st.State != backend.RuntimeRunning {
		t.Fatalf("after unpause: %+v", st)
	}
	stats, err := be.RuntimeStats(ctx, ref)
	if err != nil || stats.MemoryBytes <= 0 || stats.Pids <= 0 {
		t.Fatalf("stats = %+v, %v", stats, err)
	}
	t.Logf("slice memory.current %d MiB, pids %d, limit %d MiB", stats.MemoryBytes>>20, stats.Pids, stats.MemoryLimit>>20)
	// A clean stop: ACPI power-off, the unit ends by itself.
	stopAt := time.Now()
	if err := be.Stop(ctx, ref, backend.StopMode{GracePeriod: 60 * time.Second}); err != nil {
		t.Fatal(err)
	}
	t.Logf("stop took %s", time.Since(stopAt).Round(time.Second))
	if st, _ := be.Inspect(ctx, ref); st.State == backend.RuntimeRunning {
		t.Fatalf("after stop: %+v", st)
	}
	if err := be.DestroyRuntime(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if st, _ := be.Inspect(ctx, ref); st.State != backend.RuntimeMissing {
		t.Fatalf("after destroy: %+v", st)
	}
	if err := be.DestroyVolumes(ctx, sandboxID, nil); err != nil {
		t.Fatal(err)
	}
}

func mustCID(t *testing.T, ctx context.Context, be *qemu.Backend, ref backend.RuntimeRef) uint32 {
	t.Helper()
	cid, err := be.VsockCID(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	return cid
}

// streamConn adapts a backend.Stream to net.Conn for the SSH client.
type streamConn struct{ backend.Stream }

func (c streamConn) LocalAddr() net.Addr                { return vsockAddr{} }
func (c streamConn) RemoteAddr() net.Addr               { return vsockAddr{} }
func (c streamConn) SetDeadline(t time.Time) error      { return nil }
func (c streamConn) SetReadDeadline(t time.Time) error  { return nil }
func (c streamConn) SetWriteDeadline(t time.Time) error { return nil }

type vsockAddr struct{}

func (vsockAddr) Network() string { return "vsock" }
func (vsockAddr) String() string  { return "vsock" }
