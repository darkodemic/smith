//go:build integration

package integration

import (
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/sandbox"
)

// TestIntegrationVMSandboxThroughTheDaemon is the T1 VM branch of the
// access path (ADR-0037 plan slice 5): a sandbox of the vm profile goes
// through the daemon from create to destroy, with the relay over vsock
// (`smith-ingress --vsock-cid`), an SSH login as dev through it with the
// pinned host key, the session proxy in that login and in the guest's
// Docker, the sftp subsystem `smith put` and `smith get` use, and a stop
// and restart that keeps the workspace and the Docker disk.
func TestIntegrationVMSandboxThroughTheDaemon(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{vm: true, sandboxProxy: true})
	key := newDeviceKey(t, "laptop")
	var added controlapi.AccessKey
	h.mustCall(controlapi.MethodAccessKeyAdd, controlapi.AccessKeyAddParams{Device: "laptop", PublicKey: key.line, AllSandboxes: true}, &added)

	// The alias "vm" names the canonical profile; the sandbox records the
	// backend its profile runs on.
	var created sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "vm-demo", Adapter: "fake", Profile: "vm"}, &created)
	if created.Sandbox.Profile != string(backend.ProfileVMIsolated) || created.Sandbox.Backend != backend.BackendQEMU {
		t.Fatalf("created = profile %q backend %q", created.Sandbox.Profile, created.Sandbox.Backend)
	}
	if !strings.Contains(created.Sandbox.ImageRef, "-vm:") {
		t.Fatalf("a VM sandbox must start from the guest image, got %q", created.Sandbox.ImageRef)
	}
	if created.Sandbox.Network != string(backend.NetworkRestrictedEgress) || created.Access == nil || created.Access.HostKeyFingerprint == "" {
		t.Fatalf("created = network %q access %+v", created.Sandbox.Network, created.Access)
	}
	var started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "vm-demo", NoAgent: true}, &started)
	if started.Run == nil || started.Access == nil || started.Access.State != "READY" || started.Access.EndpointPort == 0 {
		t.Fatalf("after start: run %+v access %+v", started.Run, started.Access)
	}
	// The control channel of the daemon's own backend: commands run as the
	// sandbox user with the docker group, in the guest.
	if out, code := h.exec(started, "sh", "-c", "id -u && id -nG && docker info --format '{{.ServerVersion}}' && echo marker > /workspace/from-exec.txt"); code != 0 || !strings.HasPrefix(out, "1000\n") || !strings.Contains(out, "docker") {
		t.Fatalf("exec in the guest = %d %q", code, out)
	}

	// The relay path: the operator's key through the published port, the
	// host key pinned from the descriptor.
	d := h.describe("vm-demo")
	if !d.Running || d.Port != started.Access.EndpointPort || d.Workspace != "/workspace" || d.Profile != string(backend.ProfileVMIsolated) {
		t.Fatalf("descriptor = %+v", d)
	}
	c, err := sshDial(d.Port, key, hostKeyOf(t, d))
	if err != nil {
		t.Fatalf("ssh through the vsock relay: %v", err)
	}
	defer func() { _ = c.Close() }()
	if got := sshOutput(t, c, "id -un && cat /workspace/from-exec.txt"); got != "dev\nmarker" {
		t.Fatalf("login = %q", got)
	}
	if got := sshOutput(t, c, "echo $PATH"); !strings.Contains(got, "/home/dev/.local/share/mise/shims") {
		t.Fatalf("PATH = %q", got)
	}
	// The session proxy reaches the login (sshd SetEnv drop-in), dockerd
	// (runtime drop-in from the seed) and the docker client (config).
	proxy := sshOutput(t, c, "printenv HTTPS_PROXY")
	if !strings.HasPrefix(proxy, "http://sandbox:") || !strings.HasSuffix(proxy, "@10.0.2.2:3128") {
		t.Fatalf("HTTPS_PROXY in the login = %q", proxy)
	}
	// The running daemon, not the loaded unit: on the reference host the unit carried
	// the drop-in while the dockerd systemd had started earlier ran
	// without it (T2, 13 November 2026). docker info masks the credentials.
	if got := sshOutput(t, c, "docker info --format '{{.HTTPSProxy}}'"); !strings.HasSuffix(got, "@10.0.2.2:3128") {
		t.Fatalf("the running dockerd has no session proxy: %q", got)
	}
	// The guest is named after the sandbox and resolves its own name
	// without a resolver.
	if got := sshOutput(t, c, "hostname && getent hosts vm-demo | wc -l"); got != "vm-demo\n1" {
		t.Fatalf("guest hostname = %q", got)
	}
	// No resolver in the guest: a lookup fails at once instead of waiting
	// for resolvers the host would drop anyway (handover A11).
	if got := sshOutput(t, c, "timeout 10 getent hosts example.com >/dev/null 2>&1; echo $?"); got == "0" || got == "124" {
		t.Fatalf("a guest lookup must fail fast, got exit %q", got)
	}
	if got := sshOutput(t, c, "systemctl show docker.service -p Environment"); !strings.Contains(got, "HTTPS_PROXY="+proxy) {
		t.Fatalf("dockerd environment = %q", got)
	}
	if got := sshOutput(t, c, "cat ~/.docker/config.json"); !strings.Contains(got, `"httpsProxy": "`+proxy+`"`) || !strings.Contains(got, `"noProxy"`) {
		t.Fatalf("docker client config = %q", got)
	}
	// The sftp subsystem is what `smith put` and `smith get` ride on
	// (ADR-0016); the guest sshd serves it through the same relay.
	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.RequestSubsystem("sftp"); err != nil {
		t.Fatalf("sftp subsystem through the relay: %v", err)
	}
	_ = sess.Close()
	// The sandbox user cannot read the host's private key or the seed's
	// control key through the shares.
	if got := sshOutput(t, c, "cat /run/smith-identity/ssh_host_ed25519_key 2>&1; true"); !strings.Contains(got, "Permission denied") {
		t.Fatalf("host private key readable by dev: %q", got)
	}
	_ = c.Close()

	// An image made offline (docker import needs no registry): its content
	// lives in containerd's root, which must be on the Docker disk, or the
	// image is gone after the restart below (T2 on the reference host, 13 November 2026).
	if out, code := h.exec(started, "sh", "-c", "tar -c -C /etc hostname | docker import - smith-probe:1 >/dev/null && findmnt -no SOURCE /var/lib/containerd"); code != 0 || !strings.HasPrefix(out, "/dev/vd") || !strings.Contains(out, "[/smith-containerd]") {
		t.Fatalf("containerd's root is not on the Docker disk: %d %q", code, out)
	}
	// Stop and start again: the workspace and the Docker disk are the same
	// host files, a new run gets a new control key and relay.
	var stopped sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "vm-demo"}, &stopped)
	if stopped.Runtime != nil && stopped.Runtime.State == backend.RuntimeRunning {
		t.Fatalf("after stop = %+v", stopped.Runtime)
	}
	var again sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "vm-demo", NoAgent: true}, &again)
	if again.Access == nil || again.Access.State != "READY" {
		t.Fatalf("access after restart = %+v", again.Access)
	}
	if out, code := h.exec(again, "sh", "-c", "cat /workspace/from-exec.txt && findmnt -no SOURCE /var/lib/docker"); code != 0 || !strings.HasPrefix(out, "marker\n/dev/vd") {
		t.Fatalf("after restart = %d %q", code, out)
	}
	// The docker client configuration on the persistent home carries this
	// run's proxy, not the one of the run that first wrote it.
	if out, code := h.exec(again, "sh", "-c", `grep -cF "\"httpsProxy\": \"$HTTPS_PROXY\"" ~/.docker/config.json`); code != 0 || strings.TrimSpace(out) != "1" {
		t.Fatalf("the docker client config does not carry this run's proxy: %d %q", code, out)
	}
	// The image and its content survived: save reads every layer back from
	// the content store.
	if out, code := h.exec(again, "sh", "-c", "docker save smith-probe:1 | tar -t >/dev/null && docker image inspect smith-probe:1 --format ok"); code != 0 || !strings.Contains(out, "ok") {
		t.Fatalf("the image did not survive the restart: %d %q", code, out)
	}
}
