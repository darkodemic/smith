package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// fakeSystemd stands in for the runtime account's user manager. It records
// every invocation and answers from a scripted table, so the tests describe
// what systemd is asked rather than what it happens to do on this host.
type fakeSystemd struct {
	t    *testing.T
	runs []string

	state string // is-active answer
	// failStart makes the first systemd-run fail with the given output.
	failStart string
	starts    int
	// onStart runs after each accepted systemd-run, to simulate the relay.
	onStart  func()
	mainPID  string
	failStop bool
}

func (f *fakeSystemd) run(_ context.Context, name string, args, _ []string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	f.runs = append(f.runs, line)
	switch {
	case strings.HasSuffix(name, "systemd-run"):
		f.starts++
		if f.failStart != "" && f.starts == 1 {
			return []byte(f.failStart), errors.New("exit status 1")
		}
		f.state = "active"
		if f.onStart != nil {
			f.onStart()
		}
		return nil, nil
	case strings.Contains(line, "is-active"):
		return []byte(f.state + "\n"), nil
	case strings.Contains(line, "MainPID"):
		if f.mainPID == "" {
			return []byte("4242\n"), nil
		}
		return []byte(f.mainPID + "\n"), nil
	case strings.Contains(line, " stop "):
		if f.failStop {
			return []byte("Job for unit failed"), errors.New("exit status 1")
		}
		f.state = "inactive"
		return nil, nil
	case strings.Contains(line, " kill "):
		if strings.Contains(line, "signal=KILL") {
			f.state = "inactive"
		}
		return nil, nil
	case strings.Contains(line, "reset-failed"):
		return nil, nil
	}
	f.t.Fatalf("unexpected command: %s", line)
	return nil, nil
}

func (f *fakeSystemd) joined() string { return strings.Join(f.runs, "\n") }

func newSystemdLauncher(t *testing.T, f *fakeSystemd) (SystemdRunRelayLauncher, RelaySpec) {
	t.Helper()
	dir := t.TempDir()
	l := SystemdRunRelayLauncher{
		Binary: "/usr/local/libexec/smith-ingress", Endpoint: "unix:///run/user/956/docker.sock", ExpectedUID: 956,
		SystemdRun: "/usr/bin/systemd-run", Systemctl: "/usr/bin/systemctl",
		StartTimeout: 2 * time.Second, Run: f.run, Sleep: func(time.Duration) {},
	}
	spec := RelaySpec{SandboxID: sessA, RunID: "r1", ContainerID: "ctr", Port: 22997, User: "dev",
		LogPath: filepath.Join(dir, "relay.log"), ReadyFile: filepath.Join(dir, "relay.ready")}
	return l, spec
}

// TestSystemdRelayStartsATransientUnitWithItsOwnLimits pins the invocation:
// the relay gets its own unit named after the sandbox, its own memory and
// task limits instead of sharing the daemon's, a restart policy, and the
// same log file the process launcher writes.
func TestSystemdRelayStartsATransientUnitWithItsOwnLimits(t *testing.T) {
	f := &fakeSystemd{t: t}
	l, spec := newSystemdLauncher(t, f)
	f.onStart = func() { _ = os.WriteFile(spec.ReadyFile, []byte("ok\n"), 0o600) }

	pid, err := l.Start(context.Background(), spec)
	if err != nil || pid != 4242 {
		t.Fatalf("Start = %d %v", pid, err)
	}
	unit := RelayUnitName(sessA)
	if unit != "smith-ingress-"+sessA+".service" {
		t.Fatalf("unit name = %q", unit)
	}
	start := f.runs[len(f.runs)-2] // reset-failed, systemd-run, show MainPID
	for _, want := range []string{
		"--user", "--quiet", "--collect", "--unit " + unit,
		"--property MemoryMax=256M", "--property TasksMax=512",
		"--property Restart=on-failure",
		"--property StandardOutput=append:" + spec.LogPath,
		"--setenv PATH=/usr/local/bin:/usr/bin:/bin",
		"-- /usr/local/libexec/smith-ingress",
	} {
		if !strings.Contains(start, want) {
			t.Fatalf("systemd-run is missing %q:\n%s", want, start)
		}
	}
	// The relay itself is started exactly as the process launcher starts it,
	// so smith-ingress never has to know which one it was.
	args := relayArgs(spec, l.Endpoint, l.ExpectedUID, l.MaxConns)
	if !strings.HasSuffix(start, strings.Join(args, " ")) {
		t.Fatalf("relay arguments differ from the shared ones:\n%s\nwant suffix: %s", start, strings.Join(args, " "))
	}
	if !strings.Contains(start, "--expected-uid 956") || !strings.Contains(start, "--container ctr") {
		t.Fatalf("relay arguments = %s", start)
	}
	// A stale unit is cleared before the start, not after a failure.
	if !strings.Contains(f.runs[0], "reset-failed "+unit) {
		t.Fatalf("first command = %s", f.runs[0])
	}
}

// TestSystemdRelayReplacesAUnitLeftByAnEarlierDaemon covers the restart
// case: the name belongs to this sandbox, so a leftover unit is stopped and
// the start retried instead of failing the sandbox.
func TestSystemdRelayReplacesAUnitLeftByAnEarlierDaemon(t *testing.T) {
	f := &fakeSystemd{t: t, failStart: "Failed to start transient service unit: Unit smith-ingress-x.service already exists."}
	l, spec := newSystemdLauncher(t, f)
	f.onStart = func() { _ = os.WriteFile(spec.ReadyFile, []byte("ok\n"), 0o600) }

	if _, err := l.Start(context.Background(), spec); err != nil {
		t.Fatalf("Start must recover from a leftover unit: %v", err)
	}
	if f.starts != 2 || !strings.Contains(f.joined(), "stop "+RelayUnitName(sessA)) {
		t.Fatalf("expected a stop and a retry:\n%s", f.joined())
	}
}

func TestSystemdRelayReportsAUnitThatNeverBecomesReady(t *testing.T) {
	f := &fakeSystemd{t: t}
	l, spec := newSystemdLauncher(t, f)
	l.StartTimeout = 100 * time.Millisecond
	_, err := l.Start(context.Background(), spec)
	if ops.CategoryOf(err) != ops.CategoryTimeout {
		t.Fatalf("err = %v (%s)", err, ops.CategoryOf(err))
	}
	// The message names the unit and points at the log, so an operator can
	// see what the relay printed before it gave up.
	if !strings.Contains(err.Error(), RelayUnitName(sessA)) || !strings.Contains(err.Error(), spec.LogPath) {
		t.Fatalf("the error must name the unit and the log: %v", err)
	}
	// Nothing is left running.
	if !strings.Contains(f.joined(), "stop "+RelayUnitName(sessA)) {
		t.Fatalf("a relay that never reported readiness must be stopped:\n%s", f.joined())
	}
}

// TestSystemdRelayIdentityIsTheUnitNotThePID is the reason this launcher
// exists in this shape: systemd may restart the relay, which changes the
// main PID, and the relay is still that sandbox's relay.
func TestSystemdRelayIdentityIsTheUnitNotThePID(t *testing.T) {
	f := &fakeSystemd{t: t, state: "active"}
	l, _ := newSystemdLauncher(t, f)
	if !l.Alive(4242, sessA) {
		t.Fatal("an active unit is alive")
	}
	if !l.Alive(999999, sessA) {
		t.Fatal("a stale PID must not make a live relay invisible")
	}
	if l.Alive(4242, "") {
		t.Fatal("without a sandbox there is no unit to ask about")
	}
	f.state = "activating"
	if !l.Alive(4242, sessA) {
		t.Fatal("a starting unit is alive")
	}
	for _, dead := range []string{"inactive", "failed", "unknown", ""} {
		f.state = dead
		if l.Alive(4242, sessA) {
			t.Fatalf("state %q must not be alive", dead)
		}
	}
}

func TestSystemdRelayDisconnectSignalsOnlyTheRelay(t *testing.T) {
	f := &fakeSystemd{t: t, state: "active"}
	l, _ := newSystemdLauncher(t, f)
	if err := l.Disconnect(4242, sessA); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.joined(), "kill --kill-whom=main --signal=HUP "+RelayUnitName(sessA)) {
		t.Fatalf("HUP must reach the main process only:\n%s", f.joined())
	}
	f.state = "inactive"
	if err := l.Disconnect(4242, sessA); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("disconnecting a dead relay = %v", err)
	}
}

func TestSystemdRelayStopClearsTheUnitName(t *testing.T) {
	f := &fakeSystemd{t: t, state: "active"}
	l, _ := newSystemdLauncher(t, f)
	if err := l.Stop(4242, sessA, time.Second); err != nil {
		t.Fatal(err)
	}
	unit := RelayUnitName(sessA)
	if !strings.Contains(f.joined(), "stop "+unit) || !strings.Contains(f.joined(), "reset-failed "+unit) {
		t.Fatalf("stop must also clear the name for the next start:\n%s", f.joined())
	}
	// Stopping an already dead relay is not an error, and still clears a
	// failed unit so the next start is not refused.
	f.runs, f.state = nil, "failed"
	if err := l.Stop(4242, sessA, time.Second); err != nil {
		t.Fatalf("stopping a dead relay: %v", err)
	}
	if !strings.Contains(f.joined(), "reset-failed "+unit) || strings.Contains(f.joined(), "stop "+unit) {
		t.Fatalf("a dead relay needs no stop:\n%s", f.joined())
	}
	// A stop systemd refuses escalates to SIGKILL.
	f.runs, f.state, f.failStop = nil, "active", true
	if err := l.Stop(4242, sessA, 100*time.Millisecond); err != nil {
		t.Fatalf("stop must escalate rather than fail: %v", err)
	}
	if !strings.Contains(f.joined(), "kill --signal=KILL "+unit) {
		t.Fatalf("expected an escalation:\n%s", f.joined())
	}
}

func TestSystemdRelayRefusesAnIncompleteSpecAndAUnitWithoutAProcess(t *testing.T) {
	f := &fakeSystemd{t: t}
	l, spec := newSystemdLauncher(t, f)
	if _, err := l.Start(context.Background(), RelaySpec{SandboxID: sessA}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("an incomplete spec = %v", err)
	}
	// The unit reported readiness but systemd has no main process for it.
	f.mainPID = "0"
	f.onStart = func() { _ = os.WriteFile(spec.ReadyFile, []byte("ok\n"), 0o600) }
	if _, err := l.Start(context.Background(), spec); ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("a unit without a main process = %v", err)
	}
}

// TestDetectRelayLauncherPrefersUnitsAndFallsBackHonestly covers the choice
// smithd makes at start: transient units in production, a detached process
// on a host without a user manager, which is what the integration tests and
// any non-systemd environment get.
func TestDetectRelayLauncherPrefersUnitsAndFallsBackHonestly(t *testing.T) {
	runtimeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(runtimeDir, "systemd", "private"), 0o700); err != nil {
		t.Fatal(err)
	}
	found := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	missing := func(string) (string, error) { return "", errors.New("not found") }

	l, why := DetectRelayLauncher(RelayLauncherOptions{Binary: "/b", Endpoint: "unix:///s", ExpectedUID: 956,
		RuntimeDir: runtimeDir, LookPath: found})
	sd, ok := l.(SystemdRunRelayLauncher)
	if !ok {
		t.Fatalf("launcher = %T (%s)", l, why)
	}
	if sd.Binary != "/b" || sd.Endpoint != "unix:///s" || sd.ExpectedUID != 956 {
		t.Fatalf("launcher = %+v", sd)
	}
	if !strings.Contains(why, "systemd-run") {
		t.Fatalf("reason = %q", why)
	}
	// The user bus is named explicitly, so the daemon does not depend on
	// inheriting DBUS_SANDBOX_BUS_ADDRESS from its unit.
	var bus, xdg bool
	for _, e := range sd.Env {
		bus = bus || e == "DBUS_SANDBOX_BUS_ADDRESS=unix:path="+filepath.Join(runtimeDir, "bus")
		xdg = xdg || e == "XDG_RUNTIME_DIR="+runtimeDir
	}
	if !bus || !xdg {
		t.Fatalf("env is missing the user manager address: bus=%v xdg=%v", bus, xdg)
	}

	// No user manager: a detached process, and the reason says why.
	l, why = DetectRelayLauncher(RelayLauncherOptions{Binary: "/b", RuntimeDir: t.TempDir(), LookPath: found})
	if _, ok := l.(ProcessRelayLauncher); !ok || !strings.Contains(why, "no systemd user manager") {
		t.Fatalf("launcher = %T (%s)", l, why)
	}
	// A user manager but no tools: still the process launcher.
	l, why = DetectRelayLauncher(RelayLauncherOptions{Binary: "/b", RuntimeDir: runtimeDir, LookPath: missing})
	if _, ok := l.(ProcessRelayLauncher); !ok || !strings.Contains(why, "systemd-run is not installed") {
		t.Fatalf("launcher = %T (%s)", l, why)
	}
}

var _ RelayLauncher = SystemdRunRelayLauncher{}
