// Package daemontest runs smithd in-process over the fake backend for the
// tests of a client: the client core (internal/client) and the desktop
// application's services. It is the harness the cmd/smith tests have in
// their own test files, reduced to what a client needs, as a package that
// other packages and the nested desktop module can import.
//
// It links the daemon and must only be imported from test files, and it
// runs on Linux only, like the daemon. A test closes its sessions before
// the harness stops (register the cleanup after Start): the control server
// does not wait for a handler that is still running when it stops.
package daemontest

import (
	"context"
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
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/daemon"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

// Image is the sandbox image the fake backend knows.
const Image = "smith-runtime:test"

// Harness is a running daemon and the files a client finds it through.
type Harness struct {
	// ConfigPath is the host configuration file that names the control
	// socket; a client passes it as its configuration path.
	ConfigPath string
	// Home is the home directory of the test: HOME, XDG_CONFIG_HOME,
	// XDG_STATE_HOME and SMITH_REMOTES point into it.
	Home string
	// Backend is the fake backend behind the daemon, for a test that needs
	// a second image or an injected failure.
	Backend *fake.Backend

	registry string
	relays   *relay
	stop     func()
}

// Disconnects is how many times the daemon dropped the live connections
// of a sandbox.
func (h *Harness) Disconnects() int {
	h.relays.mu.Lock()
	defer h.relays.mu.Unlock()
	return h.relays.disconnects
}

// PutGrant writes the OAuth grant of an MCP server of a setup into the
// daemon's registry, as a login in a browser would leave it: no control
// method makes one without an authorization server. It goes through a
// second handle on the registry file.
func (h *Harness) PutGrant(t *testing.T, setup, server, url string) {
	t.Helper()
	st, err := store.Open(h.registry)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	now := time.Now().UTC()
	const issuer = "https://login.example.com"
	g := &store.AgentSetupGrant{Setup: setup, Server: server, Resource: url, URL: url, Issuer: issuer, ClientID: "test", AuthMethod: "none",
		SecretRef: "grant-" + setup + "-" + server, Status: store.GrantActive, CreatedAt: now, UpdatedAt: now}
	g.TokenEndpoint = issuer + "/token"
	if err := st.PutAgentSetupGrant(context.Background(), g); err != nil {
		t.Fatal(err)
	}
}

// Start runs a daemon for the test and points the environment at a
// temporary home. The daemon stops when the test ends.
func Start(t *testing.T) *Harness {
	t.Helper()
	return StartAs(t, "99999999-9999-4999-8999-999999999999")
}

// StartAs is Start for a daemon with an identity of its own: the host
// UUID a client tells one workstation from another by. A test of what a
// client does when another daemon answers under the same name starts a
// second one with it. The environment of the test points at the daemon
// started last.
func StartAs(t *testing.T, hostUUID string) *Harness {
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
	cfg.SandboxDefaults.Image = Image
	cfg.Access.HostPortPool = []int{22400, 22420}
	// A private egress allowlist, so host checks do not depend on whether
	// the workstation running the tests has /etc/smith.
	cfg.Egress.Allowlist = filepath.Join(root, "egress-allowlist.yaml")
	allow := "schema_version: 1\nentries:\n  - {host: github.com, ports: [443]}\n  - {host: api.github.com, ports: [443]}\n  - {host: gitlab.com, ports: [443]}\n  - {host: git.example.com, ports: [443]}\n  - {host: llm.company.example, ports: [443]}\n"
	if err := os.WriteFile(cfg.Egress.Allowlist, []byte(allow), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	be := fake.New()
	be.AddImage(cfg.SandboxDefaults.Image, "sha256:test")
	ctx, cancel := context.WithCancel(context.Background())
	// The fake agent answers the adapter's probe and resume check; the
	// launcher stands in for the terminal provider, so a start with an
	// agent works over the fake backend.
	launcher := &launcher{}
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
	// Sandbox files (the task hand-over) go through the sh helper and
	// chmod. The file test of an explicit inspect finds nothing.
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
	relays := &relay{}
	opts := daemon.Options{Config: cfg, Backend: be, RelayLauncher: relays, HostUUID: hostUUID,
		Handshake: func(context.Context, int, ssh.PublicKey) error { return nil }, AgentLauncher: launcher, GatewayProbe: gateway{}, ClaudeLogin: anthropic{}}
	d, err := daemon.New(ctx, opts)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	ln, err := control.ListenUnix(filepath.Join(root, "control.sock"), 0o600)
	if err != nil {
		cancel()
		_ = d.Close()
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() { defer close(served); _ = d.ServeListener(ctx, ln) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			<-served
			_ = d.Close()
		})
	}
	t.Cleanup(stop)

	configPath := filepath.Join(root, "config.yaml")
	yaml := "schema_version: 1\nruntime:\n  account: " + cfg.Runtime.Account + "\n  state_dir: " + state + "\n  control_endpoint: " + cfg.Runtime.ControlEndpoint +
		"\n  image_lock: " + cfg.Runtime.ImageLock + "\nsandbox_defaults:\n  image: " + Image + "\naccess:\n  host_port_pool: [22400, 22420]\n"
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
	// What a client keeps for the length of a run, and what it caches, is
	// the test's own as well: nothing a test does reaches the runtime or
	// the cache directory of the person who runs it.
	run, tmp := filepath.Join(home, "run"), filepath.Join(home, "tmp")
	for _, d := range []string{run, tmp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The directories above them are the test's: made private whatever
	// the umask, so that a run directory can lie in them and nothing falls
	// through to a directory of the person who runs the test.
	for p := home; p != filepath.Dir(root); p = filepath.Dir(p) {
		if err := os.Chmod(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XDG_RUNTIME_DIR", run)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("TMPDIR", tmp)
	t.Setenv("SMITH_CONFIG", configPath)
	return &Harness{ConfigPath: configPath, Home: home, Backend: be, registry: filepath.Join(state, "registry.sqlite"), relays: relays, stop: stop}
}

// Stop ends the daemon before the test does, for a test of what a client
// shows when the daemon is gone. The socket file is removed with it.
func (h *Harness) Stop() { h.stop() }

// anthropic stands in for Anthropic behind a claude.ai login: every access
// token is the one account of the tests, except one that says it is
// refused, and a refresh hands back the same tokens with a mark.
type anthropic struct{}

func (anthropic) Profile(_ context.Context, access string) (*claudeoauth.Profile, error) {
	if strings.HasPrefix(access, "refused") {
		return nil, ops.New(ops.CategoryPrecondition, "Anthropic refused the login's access token (401); sign in again")
	}
	return &claudeoauth.Profile{AccountUUID: "acct-1", OrganizationUUID: "org-1", Email: "alice@example.com", OrganizationName: "Example", OrganizationType: "claude_team"}, nil
}

func (anthropic) Refresh(_ context.Context, old claudeoauth.OAuth) (*claudeoauth.Refreshed, error) {
	next := old
	next.AccessToken, next.RefreshToken = old.AccessToken+"-r", old.RefreshToken+"-r"
	return &claudeoauth.Refreshed{OAuth: next, AccountUUID: "acct-1", OrganizationUUID: "org-1"}, nil
}

func (anthropic) Revoke(context.Context, string) error { return nil }

// gateway stands in for a gateway behind the daemon's probes: it allows the
// company models to any key.
type gateway struct{}

func (gateway) Models(context.Context, string, string) (*auth.GatewayModels, error) {
	return &auth.GatewayModels{Status: 200, Models: []string{"company-opus", "company-sonnet", "company-haiku"}, Elapsed: 5 * time.Millisecond}, nil
}

// relay stands in for smith-ingress processes.
type relay struct {
	mu          sync.Mutex
	next        int
	alive       map[int]bool
	disconnects int
}

func (f *relay) Start(_ context.Context, spec sandbox.RelaySpec) (int, error) {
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

func (f *relay) Alive(pid int, _ string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.alive[pid]
}

// Disconnect counts the lockdowns the daemon asked for, so that a test can
// tell a disconnect that happened from one that was only reported.
func (f *relay) Disconnect(int, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.disconnects++
	return nil
}

func (f *relay) Stop(pid int, _ string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.alive, pid)
	return nil
}

// launcher runs no agent process: Launch hands out a pid that stays running
// until it is killed.
type launcher struct {
	mu     sync.Mutex
	next   int
	killed map[int]bool
}

func (l *launcher) Launch(_ context.Context, _ backend.Executor, spec sandbox.LaunchSpec) (sandbox.AgentHandle, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next++
	return sandbox.AgentHandle{Name: spec.Name, PID: 5000 + l.next, Provider: "herdr-tui", ProviderVersion: "0.0.0-test", PaneID: "w1:p1"}, nil
}

func (l *launcher) Inspect(_ context.Context, _ backend.Executor, h sandbox.AgentHandle) (sandbox.AgentObservation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.killed[h.PID] {
		return sandbox.AgentObservation{State: sandbox.ProcessExited, PID: h.PID}, nil
	}
	return sandbox.AgentObservation{State: sandbox.ProcessRunning, PID: h.PID}, nil
}

func (l *launcher) stopAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.killed == nil {
		l.killed = map[int]bool{}
	}
	for pid := 5001; pid <= 5000+l.next; pid++ {
		l.killed[pid] = true
	}
}

func (l *launcher) Kill(_ context.Context, _ backend.Executor, h sandbox.AgentHandle, _ bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.killed == nil {
		l.killed = map[int]bool{}
	}
	l.killed[h.PID] = true
	return nil
}
