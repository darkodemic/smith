package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
)

// RelaySpec describes one sandbox's ingress relay process (ADR-0001).
type RelaySpec struct {
	SandboxID   string
	RunID       string
	ContainerID string
	// VsockCID is set for a VM runtime (ADR-0037 D4): the relay dials the
	// guest's vsock bridge instead of running smith-connect in a container.
	VsockCID uint32
	Port     int
	// User is the sandbox account smith-connect runs as inside the runtime.
	User      string
	LogPath   string
	ReadyFile string
}

// RelayLauncher starts, observes and signals the per-sandbox relay process.
// Every observation takes the sandbox ID as well as the PID so that a
// recycled PID (after a reboot or a long daemon outage) is never mistaken
// for the relay of that sandbox. The process implementation execs
// smith-ingress detached so that the relay outlives daemon restarts; tests
// use a fake.
type RelayLauncher interface {
	Start(ctx context.Context, spec RelaySpec) (pid int, err error)
	// Alive reports whether pid is a live (not zombie) relay of the sandbox.
	Alive(pid int, sandboxID string) bool
	// Disconnect asks the relay to drop every live connection while keeping
	// the listener (SIGHUP).
	Disconnect(pid int, sandboxID string) error
	// Stop terminates the relay (SIGTERM, then SIGKILL after grace).
	Stop(pid int, sandboxID string, grace time.Duration) error
}

// ProcessRelayLauncher runs smith-ingress as a detached process. The daemon
// stays the parent while it lives and reaps the child; after a daemon
// restart the relay is re-parented to init and observed through /proc.
type ProcessRelayLauncher struct {
	Binary      string
	Endpoint    string
	ExpectedUID int
	MaxConns    int
}

// DefaultRelayBinary locates smith-ingress next to the running daemon binary
// (a build tree), falling back to the installed location of this build,
// paths.Libexecdir, which is where setup or the package put it.
func DefaultRelayBinary() string {
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), "smith-ingress")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return filepath.Join(paths.Libexecdir, "smith-ingress")
}

// relayArgs are the arguments smith-ingress is started with, without the
// binary itself. Both launchers (ADR-0008) build them here, so a relay is
// started the same way whether it runs as a detached process or as a
// transient unit, and smith-ingress never has to read the registry.
func relayArgs(spec RelaySpec, endpoint string, expectedUID, maxConns int) []string {
	if maxConns <= 0 {
		maxConns = 32
	}
	user := spec.User
	if user == "" {
		user = "dev"
	}
	args := []string{
		"--sandbox", spec.SandboxID,
		"--run-id", spec.RunID,
		"--listen", "127.0.0.1:" + strconv.Itoa(spec.Port),
	}
	if spec.VsockCID != 0 {
		args = append(args, "--vsock-cid", strconv.FormatUint(uint64(spec.VsockCID), 10))
	} else {
		args = append(args, "--docker-endpoint", endpoint, "--expected-uid", strconv.Itoa(expectedUID), "--container", spec.ContainerID)
	}
	return append(args,
		"--user", user,
		"--max-conns", strconv.Itoa(maxConns),
		// Without an idle timeout the relay keeps a client that stopped
		// talking until TCP gives up, and 32 such clients lock the operator
		// out of the sandbox; SSH keepalives make a live session never idle.
		"--idle-timeout", RelayIdleTimeout.String(),
		"--ready-file", spec.ReadyFile,
	)
}

// RelayIdleTimeout is how long a relayed connection may stay silent in both
// directions before the relay closes it.
const RelayIdleTimeout = 15 * time.Minute

// Start implements RelayLauncher.
func (l ProcessRelayLauncher) Start(ctx context.Context, spec RelaySpec) (int, error) {
	if spec.Port < 1 || (spec.ContainerID == "" && spec.VsockCID == 0) || spec.SandboxID == "" {
		return 0, ops.New(ops.CategoryInvalidInput, "relay spec needs a sandbox, a container and a port")
	}
	_ = os.Remove(spec.ReadyFile)
	logFile, err := os.OpenFile(filepath.Clean(spec.LogPath), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, ops.Wrap(ops.CategoryBackend, err, "cannot open relay log")
	}
	defer func() { _ = logFile.Close() }()
	argv := append([]string{l.Binary}, relayArgs(spec, l.Endpoint, l.ExpectedUID, l.MaxConns)...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, ops.Wrap(ops.CategoryBackend, err, "cannot start smith-ingress at "+l.Binary).
			WithRemediation("install smith-ingress next to smithd or in " + paths.Libexecdir)
	}
	pid := cmd.Process.Pid
	// Reap the child when it exits while this daemon is alive; otherwise a
	// dead relay would linger as a zombie that kill(pid, 0) still accepts.
	// The exit channel, not /proc, decides "exited before listening": right
	// after exec the kernel may not have published the new cmdline yet.
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	deadline := time.After(15 * time.Second)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(spec.ReadyFile); err == nil {
			return pid, nil
		}
		select {
		case <-exited:
			if _, err := os.Stat(spec.ReadyFile); err == nil {
				return pid, nil
			}
			return 0, ops.New(ops.CategoryBackend, "smith-ingress exited before listening; see "+spec.LogPath)
		case <-ctx.Done():
			_ = syscall.Kill(pid, syscall.SIGTERM)
			return 0, ctx.Err()
		case <-deadline:
			_ = syscall.Kill(pid, syscall.SIGTERM)
			return 0, ops.New(ops.CategoryTimeout, "smith-ingress did not report readiness within 15s; see "+spec.LogPath)
		case <-tick.C:
		}
	}
}

// Alive implements RelayLauncher: the process must exist, must not be a
// zombie, must have been started from this launcher's binary path and must
// carry the sandbox ID in its arguments.
func (l ProcessRelayLauncher) Alive(pid int, sandboxID string) bool {
	if pid <= 0 {
		return false
	}
	return relayProcessMatches(pid, l.Binary, sandboxID)
}

// relayProcessMatches inspects /proc for the identity checks above. The
// process must be a live smith-ingress carrying this sandbox ID: the exact
// configured path is checked first (argv[0], or argv[1] when an interpreter
// runs it, as test fixtures are shell scripts), then /proc/<pid>/exe, and
// finally the program name alone.
//
// The name-only fallback matters because the recorded path can differ
// between daemon generations: DefaultRelayBinary prefers a smith-ingress
// next to the running smithd and falls back to the build's libexec
// directory (/usr/local/libexec for a tarball, /usr/lib/smith for a
// package), so a state directory carried over from a build tree, or a
// libexec that moved between install modes, would
// otherwise make an existing relay invisible. The daemon would then start a
// second relay on another port and leave the first one bound to the sandbox
// port forever, outside the manifest and never stopped. A recycled PID
// cannot reach this code without also being a smith-ingress started with
// this sandbox's UUID, and every relay runs as the runtime account.
func relayProcessMatches(pid int, binary, sandboxID string) bool {
	// Every relay runs as the daemon's own account; a process of another
	// account that merely calls itself smith-ingress (a local user who
	// landed on a recycled PID) must not pass as one.
	if !processOwnedByUs(pid) {
		return false
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// The state field follows the parenthesised command name.
	if i := bytes.LastIndexByte(stat, ')'); i >= 0 && i+2 < len(stat) && stat[i+2] == 'Z' {
		return false
	}
	cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return false
	}
	argv := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	if len(argv) == 0 || !relayBinaryMatches(pid, argv, filepath.Clean(binary)) {
		return false
	}
	for i := 1; i+1 < len(argv); i++ {
		// "--session" is the pre-rename spelling (ADR-0015). A relay that was
		// already serving a live attach when the binaries were replaced still
		// carries it in its argv, and failing to recognise it would make the
		// new daemon restart the relay and drop the connection that ADR-0001
		// exists to keep.
		if (argv[i] == "--sandbox" || argv[i] == "--session") && argv[i+1] == sandboxID {
			return true
		}
	}
	return false
}

// processOwnedByUs reports whether the process's real uid is ours, from the
// Uid line of /proc/<pid>/status.
func processOwnedByUs(pid int) bool {
	status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(status), "\n") {
		if !strings.HasPrefix(line, "Uid:") {
			continue
		}
		fields := strings.Fields(line[len("Uid:"):])
		if len(fields) == 0 {
			return false
		}
		uid, err := strconv.Atoi(fields[0])
		return err == nil && uid == os.Getuid()
	}
	return false
}

// relayBinaryMatches reports whether the process was started from the
// configured relay binary, or at least from a program of the same name.
func relayBinaryMatches(pid int, argv []string, want string) bool {
	for _, a := range argv[:min(2, len(argv))] {
		if filepath.Clean(a) == want {
			return true
		}
	}
	// A relay of an earlier generation: /proc/<pid>/exe still names the file
	// it was executed from, with " (deleted)" appended once it is replaced.
	if exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe"); err == nil {
		if filepath.Clean(strings.TrimSuffix(exe, " (deleted)")) == want {
			return true
		}
	}
	base := filepath.Base(want)
	for _, a := range argv[:min(2, len(argv))] {
		if filepath.Base(filepath.Clean(a)) == base {
			return true
		}
	}
	return false
}

// Disconnect implements RelayLauncher.
func (l ProcessRelayLauncher) Disconnect(pid int, sandboxID string) error {
	if !l.Alive(pid, sandboxID) {
		return ops.New(ops.CategoryNotFound, "relay process is not running")
	}
	return syscall.Kill(pid, syscall.SIGHUP)
}

// Stop implements RelayLauncher.
func (l ProcessRelayLauncher) Stop(pid int, sandboxID string, grace time.Duration) error {
	if !l.Alive(pid, sandboxID) {
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal relay %d: %w", pid, err)
	}
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if !l.Alive(pid, sandboxID) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	return nil
}
