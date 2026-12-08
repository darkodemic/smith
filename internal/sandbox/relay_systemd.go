package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// SystemdRunRelayLauncher starts each sandbox's relay as a transient unit in
// the runtime account's own systemd user manager (ADR-0008, option B).
//
// This is what ADR-0001 asks for: the relay is a unit of its own, so a
// restart of smithd cannot touch it, it carries its own memory and task
// limits instead of sharing the daemon's, systemd restarts it if it dies,
// and stopping it is a unit operation rather than a signal to a PID.
//
// Nothing extra is needed to reach the user manager: smithd already runs as
// the runtime account with XDG_RUNTIME_DIR set by its unit, and the account
// already has a user manager with lingering enabled because rootless
// dockerd runs in it. No polkit rule and no sudoers entry are involved.
//
// The unit name is derived from the sandbox ID, so the sandbox, not a PID,
// is the identity of a relay. That also survives a systemd-initiated
// restart, which changes the main PID.
type SystemdRunRelayLauncher struct {
	// Binary is the smith-ingress to run.
	Binary string
	// Endpoint and ExpectedUID are passed to the relay unchanged.
	Endpoint    string
	ExpectedUID int
	MaxConns    int
	// MemoryMax and TasksMax bound one relay. Empty and zero mean the
	// defaults below.
	MemoryMax string
	TasksMax  int
	// SystemdRun and Systemctl name the tools; empty means the ones on PATH.
	SystemdRun string
	Systemctl  string
	// Env is the environment for those tools. Nil means the daemon's own,
	// which carries XDG_RUNTIME_DIR from smithd.service.
	Env []string
	// StartTimeout bounds how long Start waits for the relay to report
	// readiness. Zero means the default.
	StartTimeout time.Duration
	// Run executes one command and returns its combined output. Tests
	// replace it; nil means exec.
	Run func(ctx context.Context, name string, args, env []string) ([]byte, error)
	// Sleep paces the readiness loop; nil means time.Sleep.
	Sleep func(time.Duration)
}

// Defaults for a relay unit. One relay proxies a bounded number of
// connections and does no work of its own, so these are generous.
const (
	defaultRelayMemoryMax    = "256M"
	defaultRelayTasksMax     = 512
	defaultRelayStartTimeout = 15 * time.Second
	// relayUnitPrefix names the transient units. `systemctl --user
	// list-units 'smith-ingress-*'` shows every live relay.
	relayUnitPrefix = "smith-ingress-"
)

// RelayUnitName is the transient unit of one sandbox's relay.
func RelayUnitName(sandboxID string) string {
	return relayUnitPrefix + sandboxID + ".service"
}

func (l SystemdRunRelayLauncher) systemdRun() string {
	if l.SystemdRun != "" {
		return l.SystemdRun
	}
	return "systemd-run"
}

func (l SystemdRunRelayLauncher) systemctl() string {
	if l.Systemctl != "" {
		return l.Systemctl
	}
	return "systemctl"
}

func (l SystemdRunRelayLauncher) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if l.Run != nil {
		return l.Run(ctx, name, args, l.Env)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	if l.Env != nil {
		cmd.Env = l.Env
	}
	return cmd.CombinedOutput()
}

func (l SystemdRunRelayLauncher) sleep(d time.Duration) {
	if l.Sleep != nil {
		l.Sleep(d)
		return
	}
	time.Sleep(d)
}

// ctl runs a systemctl --user subcommand against one unit.
func (l SystemdRunRelayLauncher) ctl(ctx context.Context, args ...string) ([]byte, error) {
	return l.run(ctx, l.systemctl(), append([]string{"--user"}, args...)...)
}

// Start implements RelayLauncher.
func (l SystemdRunRelayLauncher) Start(ctx context.Context, spec RelaySpec) (int, error) {
	if spec.Port < 1 || (spec.ContainerID == "" && spec.VsockCID == 0) || spec.SandboxID == "" {
		return 0, ops.New(ops.CategoryInvalidInput, "relay spec needs a sandbox, a container and a port")
	}
	unit := RelayUnitName(spec.SandboxID)
	_ = os.Remove(spec.ReadyFile)
	// A unit left in the failed state from an earlier run would refuse a new
	// start with "unit already exists"; clearing it is harmless otherwise.
	_, _ = l.ctl(ctx, "reset-failed", unit)

	out, err := l.run(ctx, l.systemdRun(), l.startArgs(spec, unit)...)
	if err != nil && unitExists(out) {
		// A relay of an earlier daemon generation still holds the name. It
		// belongs to this sandbox, so replacing it is the intent.
		if _, serr := l.ctl(ctx, "stop", unit); serr == nil {
			_, _ = l.ctl(ctx, "reset-failed", unit)
			out, err = l.run(ctx, l.systemdRun(), l.startArgs(spec, unit)...)
		}
	}
	if err != nil {
		return 0, ops.Wrap(ops.CategoryBackend, err, "cannot start the relay unit "+unit+": "+lastLine(out)).
			WithRemediation("check that the runtime account has a systemd user manager (`loginctl enable-linger`) and that smith-ingress is installed at " + l.Binary)
	}

	timeout := l.StartTimeout
	if timeout <= 0 {
		timeout = defaultRelayStartTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(spec.ReadyFile); err == nil {
			pid, err := l.mainPID(ctx, unit)
			if err != nil {
				return 0, err
			}
			return pid, nil
		}
		if ctx.Err() != nil {
			_, _ = l.ctl(ctx, "stop", unit)
			return 0, ctx.Err()
		}
		if !time.Now().Before(deadline) {
			// Leave nothing behind: the unit is stopped and, with
			// --collect, forgotten.
			_, _ = l.ctl(context.WithoutCancel(ctx), "stop", unit)
			return 0, ops.Newf(ops.CategoryTimeout, "relay unit %s did not report readiness within %s", unit, timeout).
				WithRemediation("inspect " + spec.LogPath)
		}
		l.sleep(50 * time.Millisecond)
	}
}

// startArgs is the systemd-run invocation for one relay. The argv of
// smith-ingress is identical to the process launcher's, so the relay does
// not know or care which one started it.
func (l SystemdRunRelayLauncher) startArgs(spec RelaySpec, unit string) []string {
	memoryMax := l.MemoryMax
	if memoryMax == "" {
		memoryMax = defaultRelayMemoryMax
	}
	tasksMax := l.TasksMax
	if tasksMax <= 0 {
		tasksMax = defaultRelayTasksMax
	}
	args := []string{
		"--user", "--quiet", "--collect",
		"--unit", unit,
		"--description", "Smith ingress relay for sandbox " + spec.SandboxID,
		"--property", "MemoryMax=" + memoryMax,
		"--property", "TasksMax=" + strconv.Itoa(tasksMax),
		"--property", "Restart=on-failure",
		"--property", "RestartSec=1s",
		"--property", "NoNewPrivileges=yes",
		// The log stays a file in the sandbox directory, where the runbooks
		// and the error messages point, instead of only the account's
		// journal, which an operator cannot read without becoming that
		// account.
		"--property", "StandardOutput=append:" + spec.LogPath,
		"--property", "StandardError=append:" + spec.LogPath,
		"--setenv", "PATH=/usr/local/bin:/usr/bin:/bin",
		"--",
		l.Binary,
	}
	return append(args, relayArgs(spec, l.Endpoint, l.ExpectedUID, l.MaxConns)...)
}

// mainPID reads the relay's main process. It is recorded for reporting; the
// unit, not the PID, is what the other operations act on, because systemd
// may restart the relay and change it.
func (l SystemdRunRelayLauncher) mainPID(ctx context.Context, unit string) (int, error) {
	out, err := l.ctl(ctx, "show", "--property", "MainPID", "--value", unit)
	if err != nil {
		return 0, ops.Wrap(ops.CategoryBackend, err, "cannot read the main PID of "+unit+": "+lastLine(out))
	}
	pid, cerr := strconv.Atoi(strings.TrimSpace(string(out)))
	if cerr != nil || pid <= 0 {
		return 0, ops.Newf(ops.CategoryBackend, "relay unit %s reports no main process", unit).
			WithRemediation("the unit reported readiness but is not running; inspect it with `systemctl --user status " + unit + "`")
	}
	return pid, nil
}

// Alive implements RelayLauncher. The PID is ignored on purpose: the unit
// name carries the sandbox, and a relay systemd restarted has a new PID
// while remaining the same relay.
func (l SystemdRunRelayLauncher) Alive(pid int, sandboxID string) bool {
	if sandboxID == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, _ := l.ctl(ctx, "is-active", RelayUnitName(sandboxID))
	switch strings.TrimSpace(string(out)) {
	case "active", "activating", "reloading":
		return true
	default:
		return false
	}
}

// Disconnect implements RelayLauncher: SIGHUP to the relay itself, which
// drops live connections and keeps the listener.
func (l SystemdRunRelayLauncher) Disconnect(pid int, sandboxID string) error {
	unit := RelayUnitName(sandboxID)
	if !l.Alive(pid, sandboxID) {
		return ops.New(ops.CategoryNotFound, "relay unit "+unit+" is not running")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := l.ctl(ctx, "kill", "--kill-whom=main", "--signal=HUP", unit); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot signal the relay unit "+unit+": "+lastLine(out))
	}
	return nil
}

// Stop implements RelayLauncher. systemd sends SIGTERM and escalates to
// SIGKILL itself; the grace period bounds how long that is waited for
// before the kill is asked for explicitly.
func (l SystemdRunRelayLauncher) Stop(pid int, sandboxID string, grace time.Duration) error {
	unit := RelayUnitName(sandboxID)
	base, cancel := context.WithTimeout(context.Background(), grace+30*time.Second)
	defer cancel()
	if !l.Alive(pid, sandboxID) {
		// A failed unit is not running but still named; clear it so the
		// next start is not refused.
		_, _ = l.ctl(base, "reset-failed", unit)
		return nil
	}
	stopCtx, stopCancel := context.WithTimeout(base, grace)
	out, err := l.ctl(stopCtx, "stop", unit)
	stopCancel()
	if err == nil {
		_, _ = l.ctl(base, "reset-failed", unit)
		return nil
	}
	if _, kerr := l.ctl(base, "kill", "--signal=KILL", unit); kerr != nil && l.Alive(pid, sandboxID) {
		return ops.Wrap(ops.CategoryBackend, err, "cannot stop the relay unit "+unit+": "+lastLine(out))
	}
	_, _ = l.ctl(base, "reset-failed", unit)
	return nil
}

// unitExists reports whether systemd refused a start because the unit name
// is taken.
func unitExists(out []byte) bool {
	return strings.Contains(strings.ToLower(string(out)), "already exists")
}

// lastLine is the most specific line of a tool's output, for an error
// message that says what systemd actually complained about.
func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(lines[i]); s != "" {
			return s
		}
	}
	return ""
}

// RelayLauncherOptions describe the relay for DetectRelayLauncher.
type RelayLauncherOptions struct {
	Binary      string
	Endpoint    string
	ExpectedUID int
	// RuntimeDir is the daemon's own XDG_RUNTIME_DIR; empty means the
	// environment, then /run/user/<uid>.
	RuntimeDir string
	// LookPath resolves a tool; nil means exec.LookPath. Tests replace it.
	LookPath func(string) (string, error)
	// Stat checks a path; nil means os.Stat.
	Stat func(string) (os.FileInfo, error)
}

// DetectRelayLauncher picks the launcher for this host (ADR-0008): a
// transient user unit when the daemon account has a reachable systemd user
// manager, and a detached process otherwise. The fallback is what makes the
// integration tests and any host without a user manager work; it is not a
// lesser configuration for them, only for production.
//
// The second result says which one was chosen, for the daemon's log.
func DetectRelayLauncher(o RelayLauncherOptions) (RelayLauncher, string) {
	lookPath := o.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	stat := o.Stat
	if stat == nil {
		stat = os.Stat
	}
	runtimeDir := o.RuntimeDir
	if runtimeDir == "" {
		runtimeDir = os.Getenv("XDG_RUNTIME_DIR")
	}
	if runtimeDir == "" {
		runtimeDir = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	fallback := ProcessRelayLauncher{Binary: o.Binary, Endpoint: o.Endpoint, ExpectedUID: o.ExpectedUID}
	// The private socket of the user manager is what systemd-run --user
	// needs; its absence means there is no user manager for this account.
	if _, err := stat(filepath.Join(runtimeDir, "systemd", "private")); err != nil {
		return fallback, "process: the account has no systemd user manager at " + runtimeDir
	}
	run, err := lookPath("systemd-run")
	if err != nil {
		return fallback, "process: systemd-run is not installed"
	}
	ctl, err := lookPath("systemctl")
	if err != nil {
		return fallback, "process: systemctl is not installed"
	}
	env := append(os.Environ(), "XDG_RUNTIME_DIR="+runtimeDir,
		"DBUS_SANDBOX_BUS_ADDRESS=unix:path="+filepath.Join(runtimeDir, "bus"))
	return SystemdRunRelayLauncher{Binary: o.Binary, Endpoint: o.Endpoint, ExpectedUID: o.ExpectedUID,
		SystemdRun: run, Systemctl: ctl, Env: env}, "systemd-run: transient user units under " + runtimeDir
}
