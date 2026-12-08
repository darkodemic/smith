package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sessioninit"
	"github.com/darkodemic/smith/internal/terminal"
)

// TerminalLauncher runs the primary agent in a pane of the sandbox's
// terminal server (Herdr) instead of under the headless supervisor, so a
// human can attach to the same conversation. Smith still owns start, stop
// and resume; the provider owns panes and attach (handover 12, 13.1).
type TerminalLauncher struct {
	Provider terminal.Provider
	// User is the sandbox account that signals the agent process.
	User string
	// GID is the sandbox account's group, which may read staged launches.
	// Zero means the image default.
	GID int
	// SessionInit is the in-image supervisor that stages launches as root;
	// empty means the image default path.
	SessionInit string
}

func (l TerminalLauncher) sandboxInit() string {
	if l.SessionInit != "" {
		return l.SessionInit
	}
	return SessionInitPath
}

func (l TerminalLauncher) gid() int {
	if l.GID > 0 {
		return l.GID
	}
	return sessioninit.DefaultGID
}

// Launch implements AgentLauncher. The agent's argv and environment are
// staged by the supervisor as container root under a launch id the pane can
// name (ADR-0010); the terminal provider runs only the wrapper. The stage is
// removed when the launch fails or when the agent is stopped, and kept while
// the agent is meant to run so the wrapper can be re-run from any shell.
func (l TerminalLauncher) Launch(ctx context.Context, exec backend.Executor, spec LaunchSpec) (AgentHandle, error) {
	if len(spec.Command.Argv) == 0 {
		return AgentHandle{}, ops.New(ops.CategoryInvalidInput, "agent command is empty")
	}
	if !sessioninit.ValidLaunchID(spec.Name) {
		return AgentHandle{}, ops.New(ops.CategoryInvalidInput, "agent launch name must be a short lowercase identifier")
	}
	caps, err := l.Provider.Probe(ctx, exec)
	if err != nil {
		return AgentHandle{}, err
	}
	ref, err := l.Provider.EnsureServer(ctx, exec, terminal.Ref{SandboxID: spec.SandboxID})
	if err != nil {
		return AgentHandle{}, err
	}
	if err := l.stage(ctx, exec, spec); err != nil {
		return AgentHandle{}, err
	}
	pane, err := l.Provider.Launch(ctx, exec, ref, spec.Command, spec.Name)
	if err != nil {
		l.unstage(ctx, exec, spec.Name)
		return AgentHandle{}, err
	}
	// The launch document stays for as long as the agent is meant to run, so
	// the operator can bring the agent back from any shell in the sandbox
	// with the same environment it was launched with. Kill removes it: a
	// deliberate stop takes the credential out of the sandbox with it.

	return AgentHandle{Name: spec.Name, PID: pane.PID, PaneID: pane.PaneID, Command: pane.Command, Provider: l.Provider.Name(), ProviderVersion: caps.Version}, nil
}

// stage writes the launch document through the supervisor running as root.
func (l TerminalLauncher) stage(ctx context.Context, exec backend.Executor, spec LaunchSpec) error {
	req := sessioninit.LaunchRequest{Argv: spec.Command.Argv, Cwd: spec.Command.Cwd, OOMScoreAdj: sessioninit.WorkloadOOMScoreAdj, Files: spec.Files}
	if len(spec.Command.Env) > 0 {
		req.Env = make(map[string]string, len(spec.Command.Env))
		for _, kv := range spec.Command.Env {
			k, v, _ := strings.Cut(kv, "=")
			req.Env[k] = v
		}
	}
	doc, err := json.Marshal(req)
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "launch request is not serializable")
	}
	if len(doc) > sessioninit.MaxLaunchBytes {
		// The supervisor would refuse it too; saying here what is in it
		// tells the operator what to shorten.
		files := 0
		for _, f := range spec.Files {
			files += len(f)
		}
		return ops.Newf(ops.CategoryPrecondition, "the agent launch document is %d bytes, above the limit of %d: %d bytes of staged files, %d of command line and environment",
			len(doc), sessioninit.MaxLaunchBytes, files, len(doc)-files).
			WithRemediation("shorten the task or the agent's settings snapshot; a task above the inline size travels as a file, so the rest of the document must be what grew")
	}
	res, err := exec.Exec(ctx, backend.Command{
		Argv:    []string{l.sandboxInit(), "agent", "stage", "--id", spec.Name, "--gid", strconv.Itoa(l.gid())},
		User:    "root",
		Stdin:   bytes.NewReader(doc),
		Timeout: 30 * time.Second,
	})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot stage the agent launch in the runtime")
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "staging the agent launch failed (exit %d): %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// unstage removes the staged launch; it runs even when the caller's context
// is gone because a stale stage would otherwise outlive the launch.
func (l TerminalLauncher) unstage(ctx context.Context, exec backend.Executor, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_, _ = exec.Exec(ctx, backend.Command{Argv: []string{l.sandboxInit(), "agent", "unstage", "--id", id}, User: "root", Timeout: 15 * time.Second})
}

func (l TerminalLauncher) paneRef(handle AgentHandle) terminal.AgentRef {
	return terminal.AgentRef{PaneID: handle.PaneID, Title: handle.Name, PID: handle.PID, Command: handle.Command}
}

// Inspect implements AgentLauncher.
func (l TerminalLauncher) Inspect(ctx context.Context, exec backend.Executor, handle AgentHandle) (AgentObservation, error) {
	st, err := l.Provider.InspectAgent(ctx, exec, terminal.Ref{}, l.paneRef(handle))
	if err != nil {
		return AgentObservation{State: ProcessUnknown, PID: handle.PID}, err
	}
	obs := AgentObservation{PID: st.PID, ExitCode: st.ExitCode}
	switch st.State {
	case terminal.AgentExited:
		obs.State = ProcessExited
	case terminal.AgentUnknown:
		obs.State = ProcessUnknown
	default:
		obs.State = ProcessRunning
	}
	return obs, nil
}

// Kill implements AgentLauncher by signalling the recorded PID as the sandbox
// user. The PID is verified to still be the agent through the provider first
// so that a recycled PID inside the runtime is never signalled.
func (l TerminalLauncher) Kill(ctx context.Context, exec backend.Executor, handle AgentHandle, force bool) error {
	if handle.PID <= 0 {
		return ops.New(ops.CategoryInvalidInput, "agent handle has no pid")
	}
	obs, err := l.Inspect(ctx, exec, handle)
	if err != nil {
		return err
	}
	if obs.State == ProcessExited {
		return nil
	}
	sig := "-TERM"
	if force {
		sig = "-KILL"
	}
	user := l.User
	if user == "" {
		user = "dev"
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/kill", sig, strconv.Itoa(handle.PID)}, User: user})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot signal the agent process")
	}
	if res.ExitCode != 0 && res.ExitCode != 1 {
		return ops.Newf(ops.CategoryBackend, "kill exited %d: %s", res.ExitCode, string(res.Stderr))
	}
	return nil
}

// Cleanup implements LaunchCleaner: stopping the agent takes its credential
// out of the sandbox, because the launch document is what a relaunch reads.
func (l TerminalLauncher) Cleanup(ctx context.Context, exec backend.Executor, handle AgentHandle) {
	if handle.Name == "" {
		return
	}
	l.unstage(ctx, exec, handle.Name)
}

var (
	_ AgentLauncher = TerminalLauncher{}
	_ LaunchCleaner = TerminalLauncher{}
)
