//go:build integration

package integration

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/remote"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/version"
)

// keyPair is an Ed25519 key written in OpenSSH formats.
type keyPair struct {
	private string // path to the private key file
	line    string // authorized_keys line
	pub     ssh.PublicKey
}

func writeKeyPair(t *testing.T, dir, name, comment string) keyPair {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return keyPair{private: p, line: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " " + comment, pub: sshPub}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// operatorSSHD starts a test sshd as the current user on a loopback port,
// configured like the smith-operator Match block of the production drop-in:
// keys only through smith-authorized-keys, the forced command is
// smith-control-stdio, no TTY, no forwarding. It returns the port.
func operatorSSHD(t *testing.T, dir string, bins map[string]string, policyPath, relayCfgPath string, me string) (int, ssh.PublicKey) {
	t.Helper()
	if _, err := os.Stat("/usr/sbin/sshd"); err != nil {
		t.Skip("/usr/sbin/sshd not installed")
	}
	host := writeKeyPair(t, dir, "host_ed25519", "test-host")
	port := freePort(t)
	cfg := strings.Join([]string{
		"Port " + strconv.Itoa(port),
		"ListenAddress 127.0.0.1",
		"HostKey " + host.private,
		"PidFile none",
		"UsePAM no",
		"StrictModes no",
		"LogLevel VERBOSE",
		"PerSourcePenalties no",
		"PermitRootLogin no",
		"PasswordAuthentication no",
		"KbdInteractiveAuthentication no",
		"AuthenticationMethods publickey",
		"PubkeyAuthentication yes",
		"AuthorizedKeysFile none",
		// sshd requires AuthorizedKeysCommand itself to be root-owned; a
		// non-root test sshd therefore goes through root-owned /usr/bin/env,
		// which execs the freshly built helper with sshd's %u %t %k tokens.
		"AuthorizedKeysCommand /usr/bin/env " + bins["smith-authorized-keys"] + " --policy " + policyPath + " %u %t %k",
		"AuthorizedKeysCommandUser " + me,
		"ForceCommand " + bins["smith-control-stdio"],
		"SetEnv SMITH_CONTROL_RELAY_CONFIG=" + relayCfgPath,
		"MaxSessions 1",
		"PermitTTY no",
		"AllowTcpForwarding no",
		"AllowStreamLocalForwarding no",
		"AllowAgentForwarding no",
		"X11Forwarding no",
		"PermitTunnel no",
		"GatewayPorts no",
		"PermitUserRC no",
		"",
	}, "\n")
	cfgPath := filepath.Join(dir, "sshd_config")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/usr/sbin/sshd", "-t", "-f", cfgPath).CombinedOutput(); err != nil {
		t.Fatalf("sshd -t: %v\n%s", err, out)
	}
	logFile, err := os.Create(filepath.Join(dir, "sshd.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("test sshd log: %s", logFile.Name())
	cmd := exec.Command("/usr/sbin/sshd", "-D", "-e", "-f", cfgPath)
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = logFile.Close()
		if t.Failed() {
			data, _ := os.ReadFile(logFile.Name())
			t.Logf("sshd log:\n%s", data)
		}
	})
	logs := struct{ String func() string }{func() string { data, _ := os.ReadFile(logFile.Name()); return string(data) }}
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second)
		if err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("test sshd did not listen: %s", logs.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	return port, host.pub
}

// TestIntegrationM8RemoteControlThroughOperatorSSHD proves the remote control
// channel end to end with a real OpenSSH server standing in for the
// smith-operator account: only remote-control keys authenticate (A37), the
// forced command accepts only the request literal, sandbox lifecycle runs
// over the channel including resume of a stopped sandbox (A38), and the
// remote doctor tells the states apart. The daemon-side role is the local
// operator role because the relay runs under the test account; the
// remote_operator role needs the real smith-operator account (T2).
func TestIntegrationM8RemoteControlThroughOperatorSSHD(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	root := repoRoot(t)
	me, err := currentUserName()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bins := buildHelpers(t, root, "smith-authorized-keys", "smith-control-stdio")

	// Keys: an operator key with remote-control scope and a plain device
	// key granted a sandbox. Only the former may open the channel.
	opKey := writeKeyPair(t, dir, "op_ed25519", "op-laptop")
	devKey := writeKeyPair(t, dir, "dev_ed25519", "laptop")
	var created sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "m8-demo", Adapter: "fake"}, &created)
	var reg controlapi.AccessKey
	h.mustCall(controlapi.MethodAccessKeyAdd, controlapi.AccessKeyAddParams{Device: "op-laptop", PublicKey: opKey.line, RemoteControl: true}, &reg)
	if reg.Scope != controlapi.KeyScopeRemoteControl || len(reg.Sandboxes) != 0 {
		t.Fatalf("operator key = %+v", reg)
	}
	h.mustCall(controlapi.MethodAccessKeyAdd, controlapi.AccessKeyAddParams{Device: "laptop", PublicKey: devKey.line, Sandboxes: []string{"m8-demo"}}, &reg)

	// Root-owned constraint sets, here written by the test: the helper policy
	// with the operator account and the relay configuration.
	policy := access.Policy{GatewayAccount: h.cfg.Access.GatewayAccount, OperatorAccount: me, AllowedHost: h.cfg.Access.HostBind,
		PortPool: [2]int{h.cfg.Access.HostPortPool[0], h.cfg.Access.HostPortPool[1]}, MaxBytes: access.DefaultMaxManifestBytes,
		ManifestPath: filepath.Join(h.state, "access", "manifest.json")}
	policyJSON, _ := json.Marshal(policy)
	policyPath := filepath.Join(dir, "access-policy.json")
	if err := os.WriteFile(policyPath, policyJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	relayJSON, _ := json.Marshal(map[string]any{"request_literal": "smith-rpc", "control_socket": h.sockPath, "max_line_bytes": 1 << 20, "idle_timeout_seconds": 300})
	relayCfgPath := filepath.Join(dir, "control-relay.json")
	if err := os.WriteFile(relayCfgPath, relayJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	port, hostKey := operatorSSHD(t, dir, bins, policyPath, relayCfgPath, me)

	// The device side: known_hosts pins the gateway host key, the registry
	// entry points at the test sshd with the operator identity.
	khPath := filepath.Join(dir, "known_hosts")
	khLine := fmt.Sprintf("[127.0.0.1]:%d %s", port, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey))))
	if err := os.WriteFile(khPath, []byte(khLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := remote.Remote{GatewayHost: "127.0.0.1", GatewayPort: port, OperatorUser: me, OperatorIdentity: opKey.private, KnownHostsFile: khPath, HostUUID: h.hostUUID}
	tr := remote.Transport{Remote: r, ConnectTimeout: 10 * time.Second}

	// Ping through sshd, the forced command and the control socket.
	conn, err := tr.Dial(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ping controlapi.PingResult
	if err := conn.Client.Call(h.ctx, controlapi.MethodPing, nil, &ping, &control.CallOptions{Timeout: 30 * time.Second}); err != nil {
		t.Fatalf("ping over the channel: %v (ssh stderr %q)", err, conn.Stderr())
	}
	if ping.Version != version.Version || ping.Protocol != control.ProtocolVersion || ping.Role != string(control.RoleOperator) {
		t.Fatalf("ping = %+v", ping)
	}

	// A38: a stopped sandbox is resumed over the channel, without any host
	// shell; the same channel then stops it again.
	var started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "m8-demo", NoAgent: true}, &started)
	var stopped sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "m8-demo"}, &stopped)
	if stopped.Sandbox.ObservedRuntimeState != string(sandbox.RuntimeStopped) {
		t.Fatalf("stopped = %+v", stopped.Sandbox)
	}
	var resumed sandbox.SandboxInfo
	if err := conn.Client.Call(h.ctx, controlapi.MethodSandboxResume, controlapi.StartParams{Name: "m8-demo", NoAgent: true}, &resumed, &control.CallOptions{IdempotencyKey: "m8-resume-1", Timeout: 5 * time.Minute}); err != nil {
		t.Fatalf("remote resume: %v", err)
	}
	if resumed.Sandbox.ObservedRuntimeState != string(sandbox.RuntimeRunning) || resumed.Run == nil || resumed.Run.RuntimeID == started.Run.RuntimeID {
		t.Fatalf("remote resume = %+v run %+v", resumed.Sandbox, resumed.Run)
	}
	var list []sandbox.Summary
	if err := conn.Client.Call(h.ctx, controlapi.MethodSandboxList, nil, &list, &control.CallOptions{Timeout: 30 * time.Second}); err != nil || len(list) != 1 || list[0].Name != "m8-demo" {
		t.Fatalf("remote list = %+v %v", list, err)
	}
	var stoppedAgain sandbox.SandboxInfo
	if err := conn.Client.Call(h.ctx, controlapi.MethodSandboxStop, controlapi.NameParams{Name: "m8-demo"}, &stoppedAgain, &control.CallOptions{IdempotencyKey: "m8-stop-1", Timeout: 2 * time.Minute}); err != nil {
		t.Fatalf("remote stop: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("channel close: %v", err)
	}

	// The remote doctor over the same channel.
	report := remote.Doctor(h.ctx, remote.DoctorInputs{Name: "test", Remote: r, Transport: tr, ClientVersion: version.Version})
	if report.Failed() {
		t.Fatalf("remote doctor failed: %+v", report.Checks)
	}
	for _, c := range report.Checks {
		switch c.ID {
		case "role":
			if c.Status != remote.StatusWarn {
				t.Fatalf("role under the test account must warn: %+v", c)
			}
		case "transport", "known-hosts", "protocol", "version", "endpoints", "host-uuid", "identity", "registry":
			if c.Status != remote.StatusPass {
				t.Fatalf("check %s = %+v", c.ID, c)
			}
		}
	}

	// Anything but the literal is refused by the forced command (no shell).
	argv, err := tr.Argv()
	if err != nil {
		t.Fatal(err)
	}
	argv[len(argv)-1] = "id"
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "accepts only the \"smith-rpc\" request") || strings.Contains(string(out), "uid=") {
		t.Fatalf("arbitrary command must be refused: %v\n%s", err, out)
	}

	// A37: a sandbox device key is not an operator key; sshd denies it
	// because the helper prints no line for it on the operator account.
	tr.Remote.OperatorIdentity = devKey.private
	argv, _ = tr.Argv()
	out, err = exec.Command(argv[0], argv[1:]...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Permission denied") {
		t.Fatalf("sandbox key must not open the control channel: %v\n%s", err, out)
	}
	conn, err = tr.Dial(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Client.Call(h.ctx, controlapi.MethodPing, nil, &ping, &control.CallOptions{Timeout: 30 * time.Second})
	if err := conn.Close(); err == nil || !strings.Contains(err.Error(), "refused the remote control request") {
		t.Fatalf("classified error for the sandbox key = %v", err)
	}

	// A wrong pinned host key is a distinct, client-side failure.
	tr.Remote.OperatorIdentity = opKey.private
	otherHost := writeKeyPair(t, dir, "other_host", "other")
	badKH := filepath.Join(dir, "known_hosts_bad")
	if err := os.WriteFile(badKH, []byte(fmt.Sprintf("[127.0.0.1]:%d %s\n", port, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(otherHost.pub))))), 0o600); err != nil {
		t.Fatal(err)
	}
	tr.Remote.KnownHostsFile = badKH
	conn, err = tr.Dial(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Client.Call(h.ctx, controlapi.MethodPing, nil, &ping, &control.CallOptions{Timeout: 30 * time.Second})
	if err := conn.Close(); err == nil || !strings.Contains(err.Error(), "host key") {
		t.Fatalf("host key mismatch must be classified: %v", err)
	}
}
