package sessioninit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func baseConfig(t *testing.T) *Config {
	t.Helper()
	return &Config{
		Profile:   ProfileHeadless,
		User:      "dev",
		UID:       1000,
		GID:       1000,
		Home:      "/home/dev",
		Workspace: "/workspace",
		ReadyDir:  t.TempDir(),
	}
}

func TestParseAndValidate(t *testing.T) {
	cfg := baseConfig(t)
	cfg.Agent = &AgentConfig{Enabled: true, Argv: []string{"/usr/local/libexec/smith-fake-agent", "run"}}
	data, _ := json.Marshal(cfg)
	parsed, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if parsed.StopGrace() != 20*time.Second {
		t.Fatalf("default grace = %v", parsed.StopGrace())
	}
	bad := []Config{
		{Profile: "vm", User: "dev", UID: 1000, Home: "/h", Workspace: "/w", ReadyDir: "/r"},
		{Profile: ProfileHeadless, User: "dev", UID: 0, Home: "/h", Workspace: "/w", ReadyDir: "/r"},
		{Profile: ProfileHeadless, User: "dev", UID: 1000, Home: "relative", Workspace: "/w", ReadyDir: "/r"},
		{Profile: ProfileHeadless, User: "dev", UID: 1000, Home: "/h", Workspace: "/w", ReadyDir: "/r", SSHD: &SSHDConfig{Enabled: true, Binary: "/usr/sbin/sshd", Config: "/etc/c", Port: 2222}},
		{Profile: ProfileHeadless, User: "dev", UID: 1000, Home: "/h", Workspace: "/w", ReadyDir: "/r", Agent: &AgentConfig{Enabled: true, Argv: []string{"relative"}}},
		{Profile: ProfileHeadless, User: "dev", UID: 1000, Home: "/h", Workspace: "/w", ReadyDir: "/r", Env: map[string]string{"BAD-NAME": "x"}},
	}
	for i, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("case %d should be invalid", i)
		}
	}
}

func TestWorkloadEnvIsExplicit(t *testing.T) {
	t.Setenv("LEAK", "1")
	cfg := baseConfig(t)
	cfg.Env = map[string]string{"HTTPS_PROXY": "http://127.0.0.1:3128"}
	env := cfg.WorkloadEnv(map[string]string{"EXTRA": "y"})
	joined := strings.Join(env, "\n")
	for _, want := range []string{"HOME=/home/dev", "USER=dev", "HTTPS_PROXY=http://127.0.0.1:3128", "EXTRA=y", "PATH=/home/dev/.local/share/mise/shims:"} {
		if !strings.Contains(joined, want) {
			t.Errorf("env missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "LEAK=") {
		t.Fatal("supervisor environment leaked into workload env")
	}
}

func lookPath(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s not available", name)
	}
	return p
}

func TestSupervisorReadyExitAndShutdown(t *testing.T) {
	cfg := baseConfig(t)
	sup := New(cfg, nil)
	if err := sup.Prepare(); err != nil {
		t.Fatal(err)
	}
	sleep := lookPath(t, "sleep")
	trueBin := lookPath(t, "true")
	services := []Service{
		{Name: "long", Argv: []string{sleep, "30"}, Ready: aliveFor(50 * time.Millisecond), ReadyTimeout: 5 * time.Second, Marker: "LONG_READY"},
		{Name: "short", Argv: []string{trueBin}, Ready: aliveFor(2 * time.Second), ReadyTimeout: 5 * time.Second, Marker: "SHORT_READY"},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() { runErr = sup.Run(ctx, services); close(done) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(cfg.ReadyDir, "LONG_READY")); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(cfg.ReadyDir, "LONG_READY")); err != nil {
		t.Fatal("long service never became ready")
	}
	// The short service exits immediately and must be recorded as failed
	// without a restart and without a marker.
	for time.Now().Before(deadline) {
		sts, _ := ReadStatuses(cfg.ReadyDir)
		var short *Status
		for i := range sts {
			if sts[i].Name == "short" {
				short = &sts[i]
			}
		}
		if short != nil && short.State == StateFailed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	sts, err := ReadStatuses(cfg.ReadyDir)
	if err != nil {
		t.Fatal(err)
	}
	var shortState State
	for _, st := range sts {
		if st.Name == "short" {
			shortState = st.State
		}
	}
	if shortState != StateFailed {
		t.Fatalf("short service state = %q, want failed", shortState)
	}
	if _, err := os.Stat(filepath.Join(cfg.ReadyDir, "SHORT_READY")); err == nil {
		t.Fatal("failed service must not have a ready marker")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown did not complete")
	}
	// Every service stopped by its signal or had exited on its own: the
	// shutdown is clean and the runtime exits 0 (T-0029).
	if runErr != nil {
		t.Fatalf("a clean shutdown must return nil, got %v", runErr)
	}
	if _, err := os.Stat(filepath.Join(cfg.ReadyDir, "LONG_READY")); err == nil {
		t.Fatal("marker must be removed after shutdown")
	}
	for _, st := range sup.Statuses() {
		if st.Name == "long" && st.State != StateStopped {
			t.Fatalf("long service state after shutdown = %q", st.State)
		}
	}
}

// TestShutdownMovesOnWhenAServiceCannotBeSignalled reproduces T-0002: the
// supervisor ran as container root without CAP_KILL, the kernel refused the
// stop signal for the dev-owned Herdr server, the error was dropped, and the
// shutdown waited forever after a SIGKILL that was refused as well. sshd was
// never stopped and every interactive stop lasted until the backend killed
// the runtime. A refused signal must be logged and the next service stopped.
// Each of these shutdowns, and one in which the service ignores its stop
// signal and dies by SIGKILL, is not clean: Run says so with
// ErrUncleanShutdown, which the runtime turns into ExitServiceKilled
// (T-0029).
func TestShutdownMovesOnWhenAServiceCannotBeSignalled(t *testing.T) {
	sleep := lookPath(t, "sleep")
	cases := map[string]struct {
		// refuse is the signal the kernel refuses for the herdr service.
		refuse syscall.Signal
		// swallow is a signal the kernel accepts for the herdr service but
		// the service ignores.
		swallow syscall.Signal
		// deliver reports whether other accepted signals reach the herdr
		// service.
		deliver bool
		// want is the supervisor's log line for the case.
		want string
	}{
		"stop signal refused":                    {refuse: syscall.SIGTERM, deliver: true, want: "service cannot be signalled"},
		"SIGKILL refused":                        {refuse: syscall.SIGKILL, deliver: false, want: "service cannot be signalled"},
		"SIGKILL accepted, no exit":              {deliver: false, want: "service did not exit after SIGKILL"},
		"stop signal ignored, killed by SIGKILL": {swallow: syscall.SIGTERM, deliver: true, want: "service ignored stop signal; killing"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := baseConfig(t)
			// The configured grace far exceeds the test timeout below, so a
			// shutdown that waits it out fails the test.
			cfg.StopGraceSeconds = 60
			if tc.refuse != syscall.SIGTERM {
				cfg.StopGraceSeconds = 1
			}
			var buf bytes.Buffer
			sup := New(cfg, slog.New(slog.NewTextHandler(&buf, nil)))
			sup.killWait = 200 * time.Millisecond
			services := []Service{
				{Name: "sshd", Argv: []string{sleep, "30"}, Ready: aliveFor(50 * time.Millisecond), ReadyTimeout: 5 * time.Second, Marker: "SSH_READY"},
				{Name: "herdr", Argv: []string{sleep, "30"}, Ready: aliveFor(50 * time.Millisecond), ReadyTimeout: 5 * time.Second, Marker: "HERDR_READY"},
			}
			var herdrPID atomic.Int64
			sup.signal = func(pid int, sig syscall.Signal) error {
				if int64(-pid) != herdrPID.Load() {
					return syscall.Kill(pid, sig)
				}
				if sig == tc.refuse {
					return syscall.EPERM
				}
				if sig == tc.swallow {
					return nil
				}
				if tc.deliver {
					return syscall.Kill(pid, sig)
				}
				return nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			var runErr error
			go func() { runErr = sup.Run(ctx, services); close(done) }()
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(filepath.Join(cfg.ReadyDir, "HERDR_READY")); err == nil {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			for _, st := range sup.Statuses() {
				if st.Name == "herdr" {
					herdrPID.Store(int64(st.PID))
				}
			}
			if herdrPID.Load() == 0 {
				t.Fatal("herdr service never became ready")
			}
			// The leftover process is the runtime teardown's job in
			// production; here the test removes it and waits for its exit
			// record, which would otherwise race the TempDir cleanup.
			t.Cleanup(func() {
				_ = syscall.Kill(-int(herdrPID.Load()), syscall.SIGKILL)
				sup.mu.Lock()
				ex := sup.exited["herdr"]
				sup.mu.Unlock()
				<-ex
			})

			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("shutdown waited for a service it could not signal")
			}
			for _, st := range sup.Statuses() {
				if st.Name == "sshd" && (st.State != StateStopped || st.ExitCode != 128+int(syscall.SIGTERM)) {
					t.Fatalf("sshd must still be stopped by its signal: %+v", st)
				}
			}
			for _, m := range []string{"SSH_READY", "HERDR_READY"} {
				if _, err := os.Stat(filepath.Join(cfg.ReadyDir, m)); err == nil {
					t.Fatalf("marker %s must be removed after shutdown", m)
				}
			}
			if !strings.Contains(buf.String(), tc.want) {
				t.Fatalf("log must say %q:\n%s", tc.want, buf.String())
			}
			if !errors.Is(runErr, ErrUncleanShutdown) {
				t.Fatalf("Run after a service that did not stop by its signal = %v, want ErrUncleanShutdown", runErr)
			}
		})
	}
}

func TestServicesRequireRootForSSHD(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	cfg := baseConfig(t)
	cfg.Profile = ProfileInteractive
	cfg.SSHD = &SSHDConfig{Enabled: true, Binary: "/usr/sbin/sshd", Config: "/etc/smith/sshd_config", Port: 2222}
	if _, err := New(cfg, nil).Services(); err == nil {
		t.Fatal("sshd without root must be refused")
	}
}

func TestServicesShapeHeadless(t *testing.T) {
	cfg := baseConfig(t)
	cfg.Agent = &AgentConfig{Enabled: true, Argv: []string{"/usr/local/libexec/smith-fake-agent", "run"}, Env: map[string]string{"X": "1"}}
	cfg.Herdr = &HerdrConfig{Enabled: true, Binary: "/usr/local/bin/herdr", SocketPath: "/home/dev/.config/herdr/herdr.sock"}
	svcs, err := New(cfg, nil).Services()
	if err != nil {
		t.Fatal(err)
	}
	if len(svcs) != 2 || svcs[0].Name != "herdr" || svcs[1].Name != "agent" {
		t.Fatalf("services = %+v", svcs)
	}
	for _, s := range svcs {
		if s.Credential == nil || s.Credential.Uid != 1000 {
			t.Fatalf("%s must drop to uid 1000", s.Name)
		}
	}
	if !strings.Contains(strings.Join(svcs[0].Env, ";"), "HERDR_SOCKET_PATH=/home/dev/.config/herdr/herdr.sock") {
		t.Fatal("herdr env missing socket path")
	}
}
