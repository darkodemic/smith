package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/daemon"
	"github.com/darkodemic/smith/internal/sandbox"
)

// fakeRelay stands in for smith-ingress processes.
// fakeGateway stands in for a gateway behind the daemon's probes (T-0027):
// it allows the company models to any key.
type fakeGateway struct{}

func (fakeGateway) Models(context.Context, string, string) (*auth.GatewayModels, error) {
	return &auth.GatewayModels{Status: 200, Models: []string{"company-opus", "company-sonnet", "company-haiku"}, Elapsed: 5 * time.Millisecond}, nil
}

type fakeRelay struct {
	mu    sync.Mutex
	next  int
	alive map[int]bool
	hups  int
}

func (f *fakeRelay) Start(_ context.Context, spec sandbox.RelaySpec) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	if f.alive == nil {
		f.alive = map[int]bool{}
	}
	f.alive[f.next] = true
	_ = os.WriteFile(spec.ReadyFile, []byte("ok"), 0o600)
	return f.next, nil
}
func (f *fakeRelay) Alive(pid int, _ string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.alive[pid]
}
func (f *fakeRelay) Disconnect(int, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hups++
	return nil
}
func (f *fakeRelay) Stop(pid int, _ string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.alive, pid)
	return nil
}

// fakeLauncher runs no agent process: launch hands out a pid that stays
// running until it is killed.
type fakeLauncher struct {
	mu     sync.Mutex
	next   int
	killed map[int]bool
}

func (l *fakeLauncher) Launch(_ context.Context, _ backend.Executor, spec sandbox.LaunchSpec) (sandbox.AgentHandle, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next++
	return sandbox.AgentHandle{Name: spec.Name, PID: 5000 + l.next, Provider: "herdr-tui", ProviderVersion: "0.0.0-test", PaneID: "w1:p1"}, nil
}

func (l *fakeLauncher) Inspect(_ context.Context, _ backend.Executor, h sandbox.AgentHandle) (sandbox.AgentObservation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.killed[h.PID] {
		return sandbox.AgentObservation{State: sandbox.ProcessExited, PID: h.PID}, nil
	}
	return sandbox.AgentObservation{State: sandbox.ProcessRunning, PID: h.PID}, nil
}

func (l *fakeLauncher) stopAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.killed == nil {
		l.killed = map[int]bool{}
	}
	for pid := 5001; pid <= 5000+l.next; pid++ {
		l.killed[pid] = true
	}
}

func (l *fakeLauncher) Kill(_ context.Context, _ backend.Executor, h sandbox.AgentHandle, _ bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.killed == nil {
		l.killed = map[int]bool{}
	}
	l.killed[h.PID] = true
	return nil
}

// cliHarness runs smithd in-process over a fake backend and points the CLI
// at its socket through a generated configuration file.
type cliHarness struct {
	t          *testing.T
	configPath string
	home       string
	relay      *fakeRelay
	// be is the fake backend behind the in-process daemon; tests that need a
	// second image or an injected failure reach it through this field.
	be *fake.Backend
	// anthropic stands in for Anthropic behind the daemon's login profiles.
	anthropic *fakeAnthropic
	// codex records the Codex logins the daemon revoked.
	codex *fakeCodexRevoke
}

func newCLIHarness(t *testing.T) *cliHarness {
	t.Helper()
	return newCLIHarnessWith(t, nil)
}

// newCLIHarnessWith is newCLIHarness with a last word on the daemon's
// configuration and options, for the few tests that need a daemon unlike
// the default one (an egress proxy, for example).
func newCLIHarnessWith(t *testing.T, tweak func(*config.Config, *daemon.Options)) *cliHarness {
	t.Helper()
	me, err := exec.Command("id", "-un").Output()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	state := filepath.Join(root, "smith")
	cfg := config.Default()
	cfg.Runtime.Account = strings.TrimSpace(string(me))
	cfg.Runtime.StateDir = state
	cfg.Runtime.ControlEndpoint = "unix://" + filepath.Join(root, "control.sock")
	cfg.Runtime.ImageLock = filepath.Join(root, "lock.yaml")
	cfg.SandboxDefaults.Image = "smith-runtime:test"
	cfg.Access.HostPortPool = []int{22400, 22420}
	// A private egress allowlist, so git-forge and gateway host checks do
	// not depend on whether the workstation running the tests has
	// /etc/smith.
	cfg.Egress.Allowlist = filepath.Join(root, "egress-allowlist.yaml")
	if err := os.WriteFile(cfg.Egress.Allowlist, []byte("schema_version: 1\nentries:\n  - {host: github.com, ports: [443]}\n  - {host: api.github.com, ports: [443]}\n  - {host: gitlab.com, ports: [443]}\n  - {host: git.example.com, ports: [443]}\n  - {host: llm.company.example, ports: [443]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	be := fake.New()
	be.AddImage(cfg.SandboxDefaults.Image, "sha256:test")
	relay := &fakeRelay{}
	ctx, cancel := context.WithCancel(context.Background())
	// The fake agent answers the adapter's probe and resume check; the
	// launcher stands in for the terminal provider, so `start` with an agent
	// (which `smith up` does) works over the fake backend.
	launcher := &fakeLauncher{}
	be.Handle(fakeagent.BinaryPath, func(_ context.Context, _ *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		switch {
		case len(cmd.Argv) > 1 && cmd.Argv[1] == "version":
			return backend.ExecResult{Stdout: []byte("smith-fake-agent 1.0.0-test\n")}, nil
		case len(cmd.Argv) > 1 && cmd.Argv[1] == "stop":
			// A cooperative stop ends the agent at once, so stops do not
			// wait out the grace period.
			launcher.stopAll()
		}
		return backend.ExecResult{Stdout: []byte("valid")}, nil
	})
	// Sandbox files (the task hand-over) go through the sh helper and chmod.
	// The file test of an explicit inspect finds nothing.
	be.Handle("/bin/sh", func(_ context.Context, rt *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) == 5 && cmd.Stdin == nil && strings.HasPrefix(cmd.Argv[2], "test -f") {
			return backend.ExecResult{ExitCode: 1}, nil
		}
		if len(cmd.Argv) >= 5 && cmd.Stdin != nil {
			data, _ := io.ReadAll(cmd.Stdin)
			rt.State.Set("fs:"+cmd.Argv[4], string(data))
		}
		return backend.ExecResult{}, nil
	})
	be.Handle("/bin/chmod", func(context.Context, *fake.Runtime, backend.Command) (backend.ExecResult, error) {
		return backend.ExecResult{}, nil
	})
	anthropic := newFakeAnthropic()
	codex := &fakeCodexRevoke{}
	opts := daemon.Options{Config: cfg, Backend: be, RelayLauncher: relay, HostUUID: "99999999-9999-4999-8999-999999999999",
		Handshake: func(context.Context, int, ssh.PublicKey) error { return nil }, AgentLauncher: launcher, ClaudeLogin: anthropic, CodexRevoke: codex, GatewayProbe: fakeGateway{}}
	if tweak != nil {
		tweak(cfg, &opts)
	}
	d, err := daemon.New(ctx, opts)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	ln, err := control.ListenUnix(filepath.Join(root, "control.sock"), 0o600)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	go func() { _ = d.ServeListener(ctx, ln) }()
	t.Cleanup(func() { cancel(); _ = d.Close() })

	configPath := filepath.Join(root, "config.yaml")
	yaml := "schema_version: 1\nruntime:\n  account: " + cfg.Runtime.Account + "\n  state_dir: " + state + "\n  control_endpoint: " + cfg.Runtime.ControlEndpoint +
		"\n  image_lock: " + cfg.Runtime.ImageLock + "\nsandbox_defaults:\n  image: smith-runtime:test\naccess:\n  host_port_pool: [22400, 22420]\n"
	if err := os.WriteFile(configPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("SMITH_REMOTES", filepath.Join(home, ".config", "smith", "remotes.yaml"))
	return &cliHarness{t: t, configPath: configPath, home: home, relay: relay, be: be, anthropic: anthropic, codex: codex}
}

func (h *cliHarness) run(args ...string) (string, string, int) {
	h.t.Helper()
	var out, errOut bytes.Buffer
	code := run(append([]string{"--config", h.configPath}, args...), &out, &errOut)
	return out.String(), errOut.String(), code
}

func (h *cliHarness) mustRun(args ...string) string {
	h.t.Helper()
	out, errOut, code := h.run(args...)
	if code != 0 {
		h.t.Fatalf("smith %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, out, errOut)
	}
	return out
}

// mustRunAll returns what the operator sees: the result on stdout followed
// by the steps, notes and next commands on stderr (ADR-0020).
func (h *cliHarness) mustRunAll(args ...string) string {
	h.t.Helper()
	out, errOut, code := h.run(args...)
	if code != 0 {
		h.t.Fatalf("smith %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, out, errOut)
	}
	return out + errOut
}

func (h *cliHarness) runJSON(v any, args ...string) {
	h.t.Helper()
	out := h.mustRun(append([]string{"--json"}, args...)...)
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		h.t.Fatalf("json %q: %v", out, err)
	}
	if err := json.Unmarshal(env.Data, v); err != nil {
		h.t.Fatalf("data %s: %v", env.Data, err)
	}
}

func writeDeviceKey(t *testing.T, dir, name string) (pubPath string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, _ := ssh.NewPublicKey(pub)
	pubPath = filepath.Join(dir, name+".pub")
	if err := os.WriteFile(pubPath, []byte(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))+" "+name+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n"+string(block.Bytes)+"\n-----END OPENSSH PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return pubPath
}

func TestAccessCommandsEndToEnd(t *testing.T) {
	h := newCLIHarness(t)
	sshDir := filepath.Join(h.home, ".ssh")
	pub := writeDeviceKey(t, sshDir, "id_ed25519_smith")

	h.mustRun("create", "demo", "--agent", "fake")
	// Private key files and multi-line files are refused client-side.
	if _, errOut, code := h.run("access", "key", "add", "laptop", filepath.Join(sshDir, "id_ed25519_smith")); code == 0 || !strings.Contains(errOut, "private key") {
		t.Fatalf("private key must be refused: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("access", "key", "add", "laptop", pub); code == 0 || !strings.Contains(errOut, "--all-sandboxes") {
		t.Fatalf("missing scope must be refused: %d %s", code, errOut)
	}
	var key struct {
		Device      string   `json:"device"`
		Fingerprint string   `json:"fingerprint"`
		Sandboxes   []string `json:"sandboxes"`
	}
	h.runJSON(&key, "access", "key", "add", "laptop", pub, "--sandbox", "demo")
	if key.Device != "laptop" || !strings.HasPrefix(key.Fingerprint, "SHA256:") || len(key.Sandboxes) != 1 || key.Sandboxes[0] != "demo" {
		t.Fatalf("key = %+v", key)
	}
	// Operator keys are a separate scope: no grants, never combined (A37).
	adminPub := writeDeviceKey(t, sshDir, "id_ed25519_smith_admin")
	if _, errOut, code := h.run("access", "key", "add", "op-laptop", adminPub, "--remote-control", "--sandbox", "demo"); code == 0 || !strings.Contains(errOut, "cannot be combined") {
		t.Fatalf("remote-control with grants must be refused: %d %s", code, errOut)
	}
	var opKey struct {
		Device    string   `json:"device"`
		Scope     string   `json:"scope"`
		Sandboxes []string `json:"sandboxes"`
	}
	h.runJSON(&opKey, "access", "key", "add", "op-laptop", adminPub, "--remote-control")
	if opKey.Device != "op-laptop" || opKey.Scope != "remote-control" || len(opKey.Sandboxes) != 0 {
		t.Fatalf("operator key = %+v", opKey)
	}
	if list := h.mustRun("access", "key", "list"); !strings.Contains(list, "remote-control") || !strings.Contains(list, "SCOPE") {
		t.Fatalf("key list = %s", list)
	}

	// Not running yet: ssh refuses with a precondition and a remediation.
	if _, errOut, code := h.run("ssh", "demo"); code == 0 || !strings.Contains(errOut, "not running") {
		t.Fatalf("ssh to stopped sandbox must fail: %d %s", code, errOut)
	}

	var info sandbox.SandboxInfo
	h.runJSON(&info, "start", "demo", "--no-agent")
	if info.Access == nil || info.Access.State != "READY" || info.Access.EndpointPort < 22400 {
		t.Fatalf("access after start = %+v", info.Access)
	}
	list := h.mustRun("list")
	if !strings.Contains(list, "READY") {
		t.Fatalf("list = %s", list)
	}
	inspect := h.mustRun("inspect", "demo")
	if !strings.Contains(inspect, "READY (127.0.0.1:") || !strings.Contains(inspect, "SHA256:") {
		t.Fatalf("inspect = %s", inspect)
	}

	// ssh-config renders local loopback blocks with pinned host keys.
	rendered := h.mustRun("ssh-config", "--stdout")
	if !strings.Contains(rendered, "Host smith-demo") || !strings.Contains(rendered, "HostName 127.0.0.1") || !strings.Contains(rendered, "HostKeyAlias smith/99999999-9999-4999-8999-999999999999/") ||
		!strings.Contains(rendered, "StrictHostKeyChecking yes") || strings.Contains(rendered, "ProxyJump") {
		t.Fatalf("rendered = %s", rendered)
	}
	var sync syncResult
	h.runJSON(&sync, "ssh-config")
	if sync.ConfigFile != filepath.Join(sshDir, "smith.conf") || sync.KnownHosts != filepath.Join(sshDir, "smith_known_hosts") || len(sync.Aliases) != 1 || sync.Aliases[0] != "smith-demo" || !sync.Local {
		t.Fatalf("sync = %+v", sync)
	}
	kh, err := os.ReadFile(sync.KnownHosts)
	if err != nil || !strings.Contains(string(kh), "smith/99999999-9999-4999-8999-999999999999/"+info.Sandbox.ID+" ssh-ed25519 ") {
		t.Fatalf("known_hosts = %q %v", kh, err)
	}
	conf, _ := os.ReadFile(sync.ConfigFile)
	if !strings.Contains(string(conf), "IdentityFile ~/.ssh/id_ed25519_smith") || !strings.Contains(string(conf), "UserKnownHostsFile ~/.ssh/smith_known_hosts") {
		t.Fatalf("config = %s", conf)
	}

	// ssh, forward and code build their argv from the managed config and the
	// alias; they never pass raw server data to the shell.
	var got [][]string
	capture := func(argv []string) error { got = append(got, argv); return nil }
	var out, errOut bytes.Buffer
	app := newApp(&out, &errOut)
	app.execFn = capture
	root := app.rootCommand()
	root.SetArgs([]string{"--config", h.configPath, "ssh", "demo", "--", "id", "-u"})
	if err := root.Execute(); err != nil {
		t.Fatalf("ssh: %v (%s)", err, errOut.String())
	}
	root = app.rootCommand()
	root.SetArgs([]string{"--config", h.configPath, "forward", "demo", "5173:3000"})
	if err := root.Execute(); err != nil {
		t.Fatalf("forward: %v (%s)", err, errOut.String())
	}
	if len(got) != 2 {
		t.Fatalf("argv captured = %v", got)
	}
	sshArgs := strings.Join(got[0][1:], " ")
	if sshArgs != "-F "+sync.ConfigFile+" -- smith-demo id -u" {
		t.Fatalf("ssh argv = %q", sshArgs)
	}
	fwd := strings.Join(got[1][1:], " ")
	if fwd != "-F "+sync.ConfigFile+" -N -o ExitOnForwardFailure=yes -L 127.0.0.1:5173:127.0.0.1:3000 -- smith-demo" {
		t.Fatalf("forward argv = %q", fwd)
	}
	if _, errOut2, code := h.run("forward", "demo", "0"); code == 0 || !strings.Contains(errOut2, "port") {
		t.Fatalf("bad port must be refused: %d %s", code, errOut2)
	}

	// Lockdown and revocation report honestly what happened.
	var dres struct {
		Count int `json:"relays_signaled"`
	}
	h.runJSON(&dres, "access", "disconnect", "demo")
	if dres.Count != 1 || h.relay.hups != 1 {
		t.Fatalf("disconnect = %+v hups=%d", dres, h.relay.hups)
	}
	revoke := h.mustRunAll("access", "key", "revoke", "laptop", "--disconnect")
	if !strings.Contains(revoke, "✓ revoked the key of laptop") || !strings.Contains(revoke, "! future authentications are refused") || h.relay.hups != 2 {
		t.Fatalf("revoke = %s hups=%d", revoke, h.relay.hups)
	}
	keys := h.mustRun("access", "key", "list")
	if !strings.Contains(keys, "laptop") || !strings.Contains(keys, "revoked") {
		t.Fatalf("list = %s", keys)
	}
	if _, errOut3, code := h.run("access", "key", "revoke", "laptop"); code == 0 || !strings.Contains(errOut3, "already revoked") {
		t.Fatalf("double revoke: %d %s", code, errOut3)
	}
	h.mustRun("stop", "demo")
	after := h.mustRun("ssh-config", "--stdout")
	if strings.Contains(after, "Host smith-demo") {
		t.Fatalf("stopped sandbox must not render an alias: %s", after)
	}
	if !strings.Contains(after, "# smith/") {
		t.Fatalf("stopped sandbox keeps its pinned host key line: %s", after)
	}
}

func TestSSHRequiresDeviceKeyAndHeadlessSandboxesHaveNoAccess(t *testing.T) {
	h := newCLIHarness(t)
	h.mustRun("create", "hl", "--agent", "fake", "--profile", string(backend.ProfileHeadless))
	h.mustRun("start", "hl", "--no-agent")
	if _, errOut, code := h.run("ssh", "hl"); code == 0 || !strings.Contains(errOut, "device key") {
		t.Fatalf("ssh without a device key must explain how to create one: %d %s", code, errOut)
	}
	writeDeviceKey(t, filepath.Join(h.home, ".ssh"), "id_ed25519_smith")
	if _, errOut, code := h.run("ssh", "hl"); code == 0 || !strings.Contains(errOut, "no SSH access descriptor") || !strings.Contains(errOut, "headless") {
		t.Fatalf("headless sandbox must have no access descriptor and say why: %d %s", code, errOut)
	}
	// A name that was never created is a different mistake and must not be
	// answered with the profile explanation (T2 finding #70).
	if _, errOut, code := h.run("ssh", "web-test"); code != 3 || !strings.Contains(errOut, "no sandbox named web-test") || strings.Contains(errOut, "descriptor") {
		t.Fatalf("unknown sandbox must be not_found by name: %d %s", code, errOut)
	}
}

func TestRemoteRegistryCommands(t *testing.T) {
	h := newCLIHarness(t)
	out := h.mustRunAll("remote", "add", "home", "--gateway", "workstation.example", "--port", "2202")
	for _, want := range []string{"gateway:            workstation.example:2202", "smith-operator", "✓ registered remote home (workstation.example:2202)",
		"! before the first sync, verify the workstation host key fingerprint out of band", "Next\n  smith remote sync home"} {
		if !strings.Contains(out, want) {
			t.Fatalf("remote add lacks %q:\n%s", want, out)
		}
	}
	if _, errOut, code := h.run("remote", "add", "home", "--gateway", "other.example"); code == 0 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("duplicate remote: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("remote", "add", "evil", "--gateway", "host\nProxyCommand x"); code == 0 || !strings.Contains(errOut, "gateway_host") {
		t.Fatalf("injection must be refused: %d %s", code, errOut)
	}
	list := h.mustRun("remote", "list")
	if !strings.Contains(list, "home") || !strings.Contains(list, "~/.ssh/id_ed25519_smith_admin") {
		t.Fatalf("remote list = %s", list)
	}
	// --remote against an unregistered name fails before any ssh runs.
	if _, errOut, code := h.run("--remote", "nope", "list"); code == 0 || !strings.Contains(errOut, "not registered") {
		t.Fatalf("unknown remote: %d %s", code, errOut)
	}
	// Gateway variant rendering uses the registry's gateway host.
	h.mustRun("create", "demo", "--agent", "fake")
	h.mustRun("start", "demo", "--no-agent")
	var out2, errOut2 bytes.Buffer
	app := newApp(&out2, &errOut2)
	// Simulate --remote rendering without an ssh transport: use the local
	// socket for the descriptor but the remote registry for the export.
	app.configPath = h.configPath
	root := app.rootCommand()
	root.SetArgs([]string{"--config", h.configPath, "ssh-config", "--stdout", "--gateway-host", "workstation.example", "--gateway-user", "smith-gateway"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	// Local mode ignores gateway flags: still loopback blocks.
	if !strings.Contains(out2.String(), "HostName 127.0.0.1") || strings.Contains(out2.String(), "ProxyJump") {
		t.Fatalf("local rendering = %s", out2.String())
	}
}

func TestIncludeDetectionAndPortParsing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	managed := filepath.Join(home, ".ssh", "smith.conf")
	if includesManagedConfig(managed) {
		t.Fatal("no config file yet")
	}
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte("Host x\n  User y\ninclude ~/.ssh/smith.conf\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !includesManagedConfig(managed) {
		t.Fatal("include with ~ must be detected")
	}
	for _, bad := range []string{"0", "70000", "abc", "5173:0", "5173:x", ":80"} {
		if _, _, err := parsePorts(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	l, r, err := parsePorts("5173")
	if err != nil || l != 5173 || r != 5173 {
		t.Fatalf("parsePorts = %d %d %v", l, r, err)
	}
	if argv := codeArgv("/usr/bin/code", "smith-demo", "/workspace"); strings.Join(argv, " ") != "/usr/bin/code --remote ssh-remote+smith-demo /workspace" {
		t.Fatalf("code argv = %v", argv)
	}
}

func TestSSHHonoursIdentityAndAliasPrefixFlags(t *testing.T) {
	h := newCLIHarness(t)
	sshDir := filepath.Join(h.home, ".ssh")
	pub := writeDeviceKey(t, sshDir, "work_ed25519")
	h.mustRun("create", "demo", "--agent", "fake")
	h.mustRun("access", "key", "add", "work", pub, "--sandbox", "demo")
	h.mustRun("start", "demo", "--no-agent")

	var got [][]string
	var out, errOut bytes.Buffer
	app := newApp(&out, &errOut)
	app.execFn = func(argv []string) error { got = append(got, argv); return nil }
	root := app.rootCommand()
	root.SetArgs([]string{"--config", h.configPath, "ssh", "demo", "--identity", "~/.ssh/work_ed25519", "--alias-prefix", "work-", "--config-file", "~/.ssh/work.conf"})
	if err := root.Execute(); err != nil {
		t.Fatalf("ssh with flags: %v (%s)", err, errOut.String())
	}
	if len(got) != 1 || strings.Join(got[0][1:], " ") != "-F "+filepath.Join(sshDir, "work.conf")+" -- work-demo" {
		t.Fatalf("argv = %v", got)
	}
	conf, err := os.ReadFile(filepath.Join(sshDir, "work.conf"))
	if err != nil || !strings.Contains(string(conf), "Host work-demo") || !strings.Contains(string(conf), "IdentityFile ~/.ssh/work_ed25519") {
		t.Fatalf("work.conf = %q %v", conf, err)
	}
	if _, err := os.Stat(filepath.Join(sshDir, "smith.conf")); !os.IsNotExist(err) {
		t.Fatal("the default managed file must not be written when another config file is chosen")
	}
	// The default identity does not exist; without the flag ssh must say so.
	if _, errOut2, code := h.run("ssh", "demo"); code == 0 || !strings.Contains(errOut2, "id_ed25519_smith") {
		t.Fatalf("missing default identity: %d %s", code, errOut2)
	}
}
