package sessioninit

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestUseTerminalSwapsHerdrForHerdrCore(t *testing.T) {
	cfg := DefaultConfig(ProfileInteractive, nil)
	if err := cfg.UseTerminal(""); err != nil || cfg.Herdr == nil || cfg.HerdrCore != nil {
		t.Fatalf("an empty name keeps the default: herdr=%v herdr_core=%v err=%v", cfg.Herdr, cfg.HerdrCore, err)
	}
	if err := cfg.UseTerminal(TerminalHerdrTUI); err != nil || cfg.Herdr == nil {
		t.Fatalf("herdr is the default: %v", err)
	}
	if err := cfg.UseTerminal(TerminalHerdrCore); err != nil {
		t.Fatal(err)
	}
	if cfg.Herdr != nil || cfg.HerdrCore == nil || !cfg.HerdrCore.Enabled {
		t.Fatalf("herdr-core must replace herdr: herdr=%v herdr_core=%v", cfg.Herdr, cfg.HerdrCore)
	}
	if cfg.HerdrCore.Binary != "/usr/local/bin/herdr-core" || cfg.HerdrCore.SocketPath != "/home/dev/.local/state/herdr-core/default/default.sock" {
		t.Fatalf("herdr-core config: %+v", cfg.HerdrCore)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("the swapped configuration must be valid: %v", err)
	}
	if err := DefaultConfig(ProfileInteractive, nil).UseTerminal("tmux"); err == nil {
		t.Fatal("an unknown terminal must be refused")
	}
	if err := DefaultConfig(ProfileHeadless, nil).UseTerminal(TerminalHerdrCore); err == nil {
		t.Fatal("a headless runtime runs no terminal server")
	}
}

func TestValidateRefusesTwoTerminalServers(t *testing.T) {
	cfg := baseConfig(t)
	cfg.Herdr = &HerdrConfig{Enabled: true, Binary: "/usr/local/bin/herdr", SocketPath: "/home/dev/.config/herdr/herdr.sock"}
	cfg.HerdrCore = &HerdrCoreConfig{Enabled: true, Binary: "/usr/local/bin/herdr-core", SocketPath: "/home/dev/.local/state/herdr-core/default/default.sock"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("herdr and herdr-core together must be refused")
	}
	cfg.Herdr = nil
	cfg.HerdrCore.Binary = "herdr-core"
	if err := cfg.Validate(); err == nil {
		t.Fatal("a relative herdr-core binary must be refused")
	}
}

func TestServicesShapeHerdrCore(t *testing.T) {
	cfg := baseConfig(t)
	cfg.HerdrCore = &HerdrCoreConfig{Enabled: true, Binary: "/usr/local/bin/herdr-core", SocketPath: "/home/dev/.local/state/herdr-core/default/default.sock"}
	svcs, err := New(cfg, nil).Services()
	if err != nil {
		t.Fatal(err)
	}
	if len(svcs) != 1 || svcs[0].Name != "herdr-core" {
		t.Fatalf("services = %+v", svcs)
	}
	svc := svcs[0]
	if strings.Join(svc.Argv, " ") != "/usr/local/bin/herdr-core serve" {
		t.Fatalf("argv = %v", svc.Argv)
	}
	if strings.Join(svc.StopArgv, " ") != "/usr/local/bin/herdr-core server stop --json" {
		t.Fatalf("stop argv = %v", svc.StopArgv)
	}
	if svc.Marker != "HERDR_CORE_READY" || svc.Credential == nil || svc.Credential.Uid != 1000 || svc.OOMScoreAdj != WorkloadOOMScoreAdj {
		t.Fatalf("service = %+v", svc)
	}
	// The core must find its socket by its own defaults, as an SSH client's
	// `herdr-core connect` does.
	for _, kv := range svc.Env {
		if strings.HasPrefix(kv, "HC_") || strings.HasPrefix(kv, "XDG_STATE_HOME=") {
			t.Fatalf("the core's environment must not move its socket: %s", kv)
		}
	}
}

// signalLog records the signals the supervisor sent and delivers them.
type signalLog struct {
	mu   sync.Mutex
	sent []syscall.Signal
}

func (l *signalLog) kill(pid int, sig syscall.Signal) error {
	l.mu.Lock()
	l.sent = append(l.sent, sig)
	l.mu.Unlock()
	return syscall.Kill(pid, sig)
}

func (l *signalLog) signals() []syscall.Signal {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]syscall.Signal(nil), l.sent...)
}

// runUntilReady starts the services and returns once the marker exists,
// with the function that shuts the supervisor down and returns Run's error.
func runUntilReady(t *testing.T, sup *Supervisor, cfg *Config, services []Service, marker string) func() error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sup.Run(ctx, services) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(cfg.ReadyDir, marker)); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("%s never appeared", marker)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			t.Fatal("shutdown did not complete")
			return nil
		}
	}
}

// TestShutdownRunsTheStopCommandBeforeAnySignal is herdr-core's stop: its
// terminals belong to holder processes that a signal to the core leaves
// running, so the supervisor has to ask the core to stop them. The command
// ends the service, and no signal follows a service that exited by it.
func TestShutdownRunsTheStopCommandBeforeAnySignal(t *testing.T) {
	sh := lookPath(t, "sh")
	cfg := baseConfig(t)
	dir := t.TempDir()
	pidFile, stopLog := filepath.Join(dir, "pid"), filepath.Join(dir, "stop.log")
	var buf bytes.Buffer
	sup := New(cfg, slog.New(slog.NewTextHandler(&buf, nil)))
	sig := &signalLog{}
	sup.signal = sig.kill
	services := []Service{{
		Name:         "herdr-core",
		Argv:         []string{sh, "-c", `echo $$ > "$1"; exec sleep 30`, "sh", pidFile},
		Env:          []string{"PATH=/usr/bin:/bin", "WHO=service"},
		Ready:        aliveFor(100 * time.Millisecond),
		ReadyTimeout: 5 * time.Second,
		Marker:       "HERDR_CORE_READY",
		StopArgv:     []string{sh, "-c", `echo "stop as $WHO" >> "$2"; kill "$(cat "$1")"`, "sh", pidFile, stopLog},
	}}
	stop := runUntilReady(t, sup, cfg, services, "HERDR_CORE_READY")
	if err := stop(); err != nil {
		t.Fatalf("a service ended by its stop command is a clean stop, got %v", err)
	}
	got, err := os.ReadFile(stopLog)
	if err != nil || strings.TrimSpace(string(got)) != "stop as service" {
		t.Fatalf("the stop command must run once with the service's environment: %q, %v", got, err)
	}
	if s := sig.signals(); len(s) != 0 {
		t.Fatalf("no signal may follow a service that exited by its stop command, sent %v", s)
	}
	if _, err := os.Stat(filepath.Join(cfg.ReadyDir, "HERDR_CORE_READY")); err == nil {
		t.Fatal("marker must be removed after shutdown")
	}
	for _, st := range sup.Statuses() {
		if st.State != StateStopped {
			t.Fatalf("state after shutdown = %q, want stopped\n%s", st.State, buf.String())
		}
	}
}

// TestShutdownRunsTheStopCommandForAServiceThatIsGone covers a core that
// ended while the sandbox ran: an hc call or an SSH client may have started
// another one since, which only the stop command reaches.
func TestShutdownRunsTheStopCommandForAServiceThatIsGone(t *testing.T) {
	sh := lookPath(t, "sh")
	cfg := baseConfig(t)
	stopLog := filepath.Join(t.TempDir(), "stop.log")
	sup := New(cfg, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	sig := &signalLog{}
	sup.signal = sig.kill
	services := []Service{
		{Name: "sshd", Argv: []string{lookPath(t, "sleep"), "30"}, Ready: aliveFor(50 * time.Millisecond), ReadyTimeout: 5 * time.Second, Marker: "SSH_READY"},
		{
			Name: "herdr-core", Argv: []string{sh, "-c", "sleep 0.3"}, Ready: aliveFor(50 * time.Millisecond), ReadyTimeout: 5 * time.Second,
			StopArgv: []string{sh, "-c", `echo stop >> "$1"`, "sh", stopLog},
		},
	}
	stop := runUntilReady(t, sup, cfg, services, "SSH_READY")
	deadline := time.Now().Add(5 * time.Second)
	for {
		exited := false
		for _, st := range sup.Statuses() {
			exited = exited || (st.Name == "herdr-core" && st.State == StateExited)
		}
		if exited {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the service never exited")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := stop(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if got, err := os.ReadFile(stopLog); err != nil || strings.TrimSpace(string(got)) != "stop" {
		t.Fatalf("the stop command must run although the supervised process is gone: %q, %v", got, err)
	}
	// Only sshd is signalled; the gone service gets no signal.
	if s := sig.signals(); len(s) != 1 || s[0] != syscall.SIGTERM {
		t.Fatalf("signals = %v, want one SIGTERM for sshd", s)
	}
}

func TestShutdownFallsBackToTheSignalWhenTheStopCommandFails(t *testing.T) {
	cfg := baseConfig(t)
	var buf bytes.Buffer
	sup := New(cfg, slog.New(slog.NewTextHandler(&buf, nil)))
	sig := &signalLog{}
	sup.signal = sig.kill
	services := []Service{{
		Name: "herdr-core", Argv: []string{lookPath(t, "sleep"), "30"}, Ready: aliveFor(50 * time.Millisecond), ReadyTimeout: 5 * time.Second, Marker: "HERDR_CORE_READY",
		StopArgv: []string{lookPath(t, "false")},
	}}
	stop := runUntilReady(t, sup, cfg, services, "HERDR_CORE_READY")
	if err := stop(); err != nil {
		t.Fatalf("a service that stops by its signal is a clean stop, got %v", err)
	}
	if s := sig.signals(); len(s) != 1 || s[0] != syscall.SIGTERM {
		t.Fatalf("signals = %v, want the stop signal after the failed command", s)
	}
	if !strings.Contains(buf.String(), "service stop command failed") {
		t.Fatalf("the failed stop command must be logged:\n%s", buf.String())
	}
}

// TestShutdownSignalsAServiceThatSurvivesItsStopCommand: a stop command that
// succeeds without ending the service is followed by the signal once the
// settle time is over.
func TestShutdownSignalsAServiceThatSurvivesItsStopCommand(t *testing.T) {
	cfg := baseConfig(t)
	sup := New(cfg, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	sup.stopSettle = 100 * time.Millisecond
	sig := &signalLog{}
	sup.signal = sig.kill
	services := []Service{{
		Name: "herdr-core", Argv: []string{lookPath(t, "sleep"), "30"}, Ready: aliveFor(50 * time.Millisecond), ReadyTimeout: 5 * time.Second, Marker: "HERDR_CORE_READY",
		StopArgv: []string{lookPath(t, "true")},
	}}
	stop := runUntilReady(t, sup, cfg, services, "HERDR_CORE_READY")
	if err := stop(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if s := sig.signals(); len(s) != 1 || s[0] != syscall.SIGTERM {
		t.Fatalf("signals = %v, want the stop signal after the settle time", s)
	}
}
