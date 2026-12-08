//go:build integration

package integration

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
)

type deviceKey struct {
	signer ssh.Signer
	line   string
}

func newDeviceKey(t *testing.T, comment string) deviceKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, _ := ssh.NewPublicKey(pub)
	return deviceKey{signer: signer, line: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " " + comment}
}

func (h *harness) describe(name string) controlapi.AccessSandboxDescriptor {
	h.t.Helper()
	var desc controlapi.AccessDescribeResult
	h.mustCall(controlapi.MethodAccessDescribe, nil, &desc)
	for _, s := range desc.Sandboxes {
		if s.Name == name {
			return s
		}
	}
	h.t.Fatalf("no descriptor for %s in %+v", name, desc)
	return controlapi.AccessSandboxDescriptor{}
}

func hostKeyOf(t *testing.T, d controlapi.AccessSandboxDescriptor) ssh.PublicKey {
	t.Helper()
	fields := strings.Fields(d.HostKeyLine)
	if len(fields) != 3 {
		t.Fatalf("host key line = %q", d.HostKeyLine)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(fields[1] + " " + fields[2]))
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// sshDial connects through the relay with the given device key and pinned
// host key.
func sshDial(port int, key deviceKey, hostKey ssh.PublicKey) (*ssh.Client, error) {
	cfg := &ssh.ClientConfig{User: "dev", Auth: []ssh.AuthMethod{ssh.PublicKeys(key.signer)}, HostKeyCallback: ssh.FixedHostKey(hostKey), Timeout: 10 * time.Second}
	return ssh.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), cfg)
}

func sshOutput(t *testing.T, c *ssh.Client, cmd string) string {
	t.Helper()
	s, err := c.NewSession()
	if err != nil {
		t.Fatalf("sandbox: %v", err)
	}
	defer func() { _ = s.Close() }()
	out, err := s.CombinedOutput(cmd)
	if err != nil {
		t.Fatalf("%s: %v (%s)", cmd, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestIntegrationM5SSHAccessThroughRelay(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	keyA := newDeviceKey(t, "laptop")
	keyB := newDeviceKey(t, "phone")

	var added controlapi.AccessKey
	h.mustCall(controlapi.MethodAccessKeyAdd, controlapi.AccessKeyAddParams{Device: "laptop", PublicKey: keyA.line, AllSandboxes: true}, &added)

	var created sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m5-demo", Adapter: "fake"}, &created)
	if created.Access == nil || created.Access.HostKeyFingerprint == "" {
		t.Fatalf("create must record a host identity: %+v", created.Access)
	}
	var started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m5-demo", NoAgent: true}, &started)
	if started.Access == nil || started.Access.State != "READY" || started.Access.EndpointPort == 0 {
		t.Fatalf("access after start = %+v", started.Access)
	}
	port := started.Access.EndpointPort
	d := h.describe("m5-demo")
	if !d.Running || d.Port != port || d.Workspace != "/workspace" {
		t.Fatalf("descriptor = %+v", d)
	}
	hostKey := hostKeyOf(t, d)
	if ssh.FingerprintSHA256(hostKey) != created.Access.HostKeyFingerprint {
		t.Fatal("exported host key does not match the recorded fingerprint")
	}

	// A granted key logs in through the relay with the pinned host key; the
	// noninteractive PATH carries the mise shims (handover 17).
	c, err := sshDial(port, keyA, hostKey)
	if err != nil {
		t.Fatalf("ssh with granted key: %v", err)
	}
	if got := sshOutput(t, c, "id -u"); got != "1000" {
		t.Fatalf("id -u = %q", got)
	}
	if got := sshOutput(t, c, "echo $PATH"); !strings.Contains(got, "/home/dev/.local/share/mise/shims") {
		t.Fatalf("PATH = %q", got)
	}
	if got := sshOutput(t, c, "test -e /var/run/docker.sock && echo yes || echo no"); got != "no" {
		t.Fatal("docker socket visible through SSH")
	}
	if got := sshOutput(t, c, "grep -c ListenAddress /etc/smith/sshd_config"); got != "1" {
		t.Fatalf("sshd_config = %q", got)
	}
	_ = c.Close()

	// A wrong pinned key is refused by the client before authentication.
	other := newDeviceKey(t, "x")
	if _, err := sshDial(port, keyA, other.signer.PublicKey()); err == nil || !strings.Contains(err.Error(), "host key mismatch") {
		t.Fatalf("host key pinning must refuse a foreign key, got %v", err)
	}
	// An unregistered key is refused by the sandbox sshd.
	if _, err := sshDial(port, keyB, hostKey); err == nil || !strings.Contains(err.Error(), "unable to authenticate") {
		t.Fatalf("unregistered key must fail auth, got %v", err)
	}

	// A23: a key granted after start is accepted without restarting anything.
	genBefore := started.Access.GrantGeneration
	h.mustCall(controlapi.MethodAccessKeyAdd, controlapi.AccessKeyAddParams{Device: "phone", PublicKey: keyB.line, Sandboxes: []string{"m5-demo"}}, &added)
	after := h.inspect("m5-demo")
	if after.Access.GrantGeneration <= genBefore || after.Run.RuntimeID != started.Run.RuntimeID {
		t.Fatalf("grant generation must advance without a new runtime: %+v", after.Access)
	}
	c2, err := sshDial(port, keyB, hostKey)
	if err != nil {
		t.Fatalf("ssh with newly granted key: %v", err)
	}
	_ = c2.Close()

	// A39: lockdown drops a live connection.
	live, err := sshDial(port, keyA, hostKey)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := live.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Start("sleep 60"); err != nil {
		t.Fatal(err)
	}
	waitErr := make(chan error, 1)
	go func() { waitErr <- sess.Wait() }()
	var dres controlapi.AccessDisconnectResult
	h.mustCall(controlapi.MethodAccessDisconnect, controlapi.AccessDisconnectParams{Name: "m5-demo"}, &dres)
	select {
	case err := <-waitErr:
		if err == nil {
			t.Fatal("sleep finished normally; the connection was not dropped")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("live connection survived the lockdown")
	}
	_ = live.Close()
	// The relay keeps serving after a lockdown.
	c3, err := sshDial(port, keyA, hostKey)
	if err != nil {
		t.Fatalf("ssh after lockdown: %v", err)
	}
	_ = c3.Close()

	// Revocation takes effect for the next authentication.
	var rres controlapi.AccessKeyRevokeResult
	h.mustCall(controlapi.MethodAccessKeyRevoke, controlapi.AccessKeyRevokeParams{Device: "phone"}, &rres)
	if _, err := sshDial(port, keyB, hostKey); err == nil {
		t.Fatal("revoked key must not authenticate")
	}

	// Stop: relay gone, port closed, lease and identity kept.
	var stopped sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "m5-demo"}, &stopped)
	if stopped.Access.State != "DISABLED" {
		t.Fatalf("access after stop = %+v", stopped.Access)
	}
	if conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 2*time.Second); err == nil {
		_ = conn.Close()
		t.Fatal("relay port still open after stop")
	}
	if _, err := os.Stat(filepath.Join(h.state, "sandboxes", created.Sandbox.ID, "identity", "ssh_host_ed25519_key")); err != nil {
		t.Fatalf("identity must survive stop: %v", err)
	}
	dStopped := h.describe("m5-demo")
	if dStopped.Running || dStopped.Port != 0 || dStopped.HostKeyLine == "" {
		t.Fatalf("stopped descriptor = %+v", dStopped)
	}

	// A24: destroy runtime, start again: same port, same host key.
	h.mustCall(controlapi.MethodSandboxDestroy, controlapi.DestroyParams{Name: "m5-demo"}, &sandbox.DestroyResult{})
	var again sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m5-demo", NoAgent: true}, &again)
	if again.Access.EndpointPort != port || again.Access.HostKeyFingerprint != created.Access.HostKeyFingerprint || again.Run.RuntimeID == started.Run.RuntimeID {
		t.Fatalf("recreate must keep port and identity with a new runtime: %+v run=%+v", again.Access, again.Run)
	}
	c4, err := sshDial(port, keyA, hostKey)
	if err != nil {
		t.Fatalf("ssh after recreate: %v", err)
	}
	_ = c4.Close()

	// A daemon restart neither drops the relay nor changes access.
	h.restartDaemon()
	afterRestart := h.inspect("m5-demo")
	if afterRestart.Access.State != "READY" || afterRestart.Access.EndpointPort != port {
		t.Fatalf("access after daemon restart = %+v", afterRestart.Access)
	}
	c5, err := sshDial(port, keyA, hostKey)
	if err != nil {
		t.Fatalf("ssh after daemon restart: %v", err)
	}
	if got := sshOutput(t, c5, "id -u"); got != "1000" {
		t.Fatalf("id -u after restart = %q", got)
	}
	_ = c5.Close()

	// Purge removes identity and lease; the manifest forgets the sandbox.
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "m5-demo"}, &sandbox.SandboxInfo{})
	var plan sandbox.DestroyResult
	h.mustCall(controlapi.MethodSandboxPurgePlan, controlapi.NameParams{Name: "m5-demo"}, &plan)
	h.mustCall(controlapi.MethodSandboxDestroy, controlapi.DestroyParams{Name: "m5-demo", Purge: true, Confirm: plan.SandboxID}, &sandbox.DestroyResult{})
	if _, err := os.Stat(filepath.Join(h.state, "sandboxes", created.Sandbox.ID)); !os.IsNotExist(err) {
		t.Fatal("purge must remove the sandbox access directory")
	}
	var desc controlapi.AccessDescribeResult
	h.mustCall(controlapi.MethodAccessDescribe, nil, &desc)
	if len(desc.Sandboxes) != 0 {
		t.Fatalf("purged sandbox still described: %+v", desc.Sandboxes)
	}
	if err := h.call(controlapi.MethodAccessDisconnect, controlapi.AccessDisconnectParams{Name: "m5-demo"}, &dres); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("disconnect of purged sandbox must be not_found, got %v", err)
	}
}

// TestIntegrationM5ProxyEnvironmentReachesSSHSandboxes is the end-to-end form
// of the gap the first egress test on the production host hit: the proxy
// variables reached the agent pane but not `smith ssh`, because sshd hands
// each sandbox a clean environment. The fix is a SetEnv drop-in that
// sandbox-init writes before sshd starts; it has to carry the config's PATH
// too, since sshd applies only the first SetEnv directive it reads. Only the
// real sshd in the real image can prove either half.
func TestIntegrationM5ProxyEnvironmentReachesSSHSandboxes(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true, sandboxProxy: true})
	key := newDeviceKey(t, "laptop")
	var added controlapi.AccessKey
	h.mustCall(controlapi.MethodAccessKeyAdd, controlapi.AccessKeyAddParams{Device: "laptop", PublicKey: key.line, AllSandboxes: true}, &added)

	var created sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m5-proxy", Adapter: "fake"}, &created)
	if created.Sandbox.Network != string(backend.NetworkRestrictedEgress) {
		t.Fatalf("network = %q", created.Sandbox.Network)
	}
	var started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m5-proxy", NoAgent: true}, &started)
	if started.Access == nil || started.Access.State != "READY" {
		t.Fatalf("access after start = %+v", started.Access)
	}
	id := created.Sandbox.ID

	// The token the proxy would read exists for exactly this sandbox.
	tokenPath := filepath.Join(h.state, "egress-tokens", id)
	token, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("token file: %v", err)
	}

	d := h.describe("m5-proxy")
	c, err := sshDial(started.Access.EndpointPort, key, hostKeyOf(t, d))
	if err != nil {
		t.Fatalf("ssh: %v", err)
	}
	defer func() { _ = c.Close() }()

	// Both spellings reach an ssh sandbox, and they name this sandbox and
	// its token, at the gateway address rather than the sandbox's own
	// loopback.
	for _, name := range []string{"HTTPS_PROXY", "http_proxy", "NO_PROXY"} {
		got := sshOutput(t, c, "printenv "+name)
		switch name {
		case "NO_PROXY":
			if got != "localhost,127.0.0.1,::1" {
				t.Fatalf("%s = %q", name, got)
			}
		default:
			want := "http://sandbox:" + strings.TrimSpace(string(token)) + "@10.0.2.2:3128"
			if got != want {
				t.Fatalf("%s = %q, want %q", name, got, want)
			}
		}
	}
	// The drop-in must not have cost the sandbox its PATH: sshd applies one
	// SetEnv directive, so the drop-in carries the config's PATH as well.
	if got := sshOutput(t, c, "echo $PATH"); !strings.Contains(got, "/home/dev/.local/share/mise/shims") {
		t.Fatalf("PATH lost with the proxy drop-in: %q", got)
	}
	// curl honours it without being told: with the proxy set it does not
	// resolve the host itself, so the failure is a connection to the proxy
	// (nothing listens at 10.0.2.2:3128 on the dev daemon), never DNS.
	out := sshOutput(t, c, "curl -sS --max-time 3 https://api.anthropic.com/ 2>&1 || true")
	if strings.Contains(out, "Could not resolve host") {
		t.Fatalf("curl ignored the proxy: %q", out)
	}

	// A stop withdraws the token.
	var stopped sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "m5-proxy"}, &stopped)
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Fatal("a stopped sandbox must not keep a usable token")
	}
}
