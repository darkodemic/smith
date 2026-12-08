package sandbox

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

// SessionInitPath is where the in-container supervisor lives in the image.
const SessionInitPath = "/usr/local/libexec/smith-session-init"

// LaunchSpec describes the primary agent process to start inside a runtime.
type LaunchSpec struct {
	Name      string
	SandboxID string
	Command   backend.Command
	// Files are staged next to the launch for the agent to read (settings
	// snapshot). Only the terminal launcher supports them.
	Files map[string]string
}

// AgentHandle identifies a launched agent process. It is persisted as JSON in
// the agent binding so that a restarted daemon can observe the process. Pane
// fields are set by the terminal launcher only.
type AgentHandle struct {
	Name    string `json:"name"`
	PID     int    `json:"pid"`
	PaneID  string `json:"pane_id,omitempty"`
	Command string `json:"command,omitempty"`
	// Provider and ProviderVersion record which terminal server hosts the
	// pane, for attach preflight.
	Provider        string `json:"provider,omitempty"`
	ProviderVersion string `json:"provider_version,omitempty"`
}

// ProcessState is the supervisor's view of the agent process.
type ProcessState string

// Process states.
const (
	ProcessRunning ProcessState = "running"
	ProcessExited  ProcessState = "exited"
	ProcessUnknown ProcessState = "unknown"
)

// AgentObservation is one observation of the agent process.
type AgentObservation struct {
	State    ProcessState `json:"state"`
	PID      int          `json:"pid"`
	ExitCode int          `json:"exit_code"`
}

// AgentLauncher starts and observes the primary agent process inside a
// runtime. The headless implementation talks to smith-session-init; the
// terminal implementation (M7) launches the agent in a Herdr pane. The
// service never keeps a live stream to the agent: the process is owned by a
// supervisor inside the runtime and survives daemon restarts.
type AgentLauncher interface {
	Launch(ctx context.Context, exec backend.Executor, spec LaunchSpec) (AgentHandle, error)
	Inspect(ctx context.Context, exec backend.Executor, handle AgentHandle) (AgentObservation, error)
	Kill(ctx context.Context, exec backend.Executor, handle AgentHandle, force bool) error
}

// LaunchCleaner is an optional capability of a launcher that keeps state
// between launches. Cleanup runs once the agent is meant to be gone, so the
// launch document that holds its environment, credential included, does not
// outlive it.
type LaunchCleaner interface {
	Cleanup(ctx context.Context, exec backend.Executor, handle AgentHandle)
}

// SupervisorLauncher drives smith-session-init through fixed argv commands.
type SupervisorLauncher struct {
	// Path overrides SessionInitPath, mainly for tests.
	Path string
}

func (l SupervisorLauncher) path() string {
	if l.Path != "" {
		return l.Path
	}
	return SessionInitPath
}

// Launch asks the supervisor to start the agent detached and returns its PID.
func (l SupervisorLauncher) Launch(ctx context.Context, exec backend.Executor, spec LaunchSpec) (AgentHandle, error) {
	if len(spec.Command.Argv) == 0 {
		return AgentHandle{}, ops.New(ops.CategoryInvalidInput, "agent command is empty")
	}
	argv := []string{l.path(), "agent", "start", "--name", spec.Name}
	if spec.Command.Cwd != "" {
		argv = append(argv, "--cwd", spec.Command.Cwd)
	}
	argv = append(argv, "--")
	argv = append(argv, spec.Command.Argv...)
	res, err := exec.Exec(ctx, backend.Command{Argv: argv, Env: spec.Command.Env, User: spec.Command.User, Timeout: spec.Command.Timeout})
	if err != nil {
		return AgentHandle{}, ops.Wrap(ops.CategoryBackend, err, "supervisor could not start the agent: "+err.Error())
	}
	if res.ExitCode != 0 {
		return AgentHandle{}, ops.Newf(ops.CategoryBackend, "supervisor refused to start the agent (exit %d): %s", res.ExitCode, string(res.Stderr))
	}
	var out struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(res.Stdout, &out); err != nil || out.PID <= 0 {
		return AgentHandle{}, ops.New(ops.CategoryBackend, "supervisor returned no process ID for the agent")
	}
	return AgentHandle{Name: spec.Name, PID: out.PID}, nil
}

// supervisorCallTimeout bounds one status or kill call into the runtime.
const supervisorCallTimeout = 15 * time.Second

// Inspect reports the agent process state.
func (l SupervisorLauncher) Inspect(ctx context.Context, exec backend.Executor, handle AgentHandle) (AgentObservation, error) {
	// Bounded: a status that hangs (a wedged dockerd, a stuck exec) must
	// not hold the grace loop of a stop for the exec default.
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{l.path(), "agent", "status", "--name", handle.Name}, Timeout: supervisorCallTimeout})
	if err != nil {
		return AgentObservation{State: ProcessUnknown}, ops.Wrap(ops.CategoryBackend, err, "supervisor status failed: "+err.Error())
	}
	if res.ExitCode != 0 {
		return AgentObservation{State: ProcessUnknown}, ops.Newf(ops.CategoryBackend, "supervisor status exited %d: %s", res.ExitCode, string(res.Stderr))
	}
	var obs AgentObservation
	if err := json.Unmarshal(res.Stdout, &obs); err != nil {
		return AgentObservation{State: ProcessUnknown}, ops.Wrap(ops.CategoryBackend, err, "supervisor status is not valid JSON")
	}
	if obs.State == "" {
		obs.State = ProcessUnknown
	}
	return obs, nil
}

// Kill signals the agent process; force sends SIGKILL.
func (l SupervisorLauncher) Kill(ctx context.Context, exec backend.Executor, handle AgentHandle, force bool) error {
	sig := "TERM"
	if force {
		sig = "KILL"
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{l.path(), "agent", "kill", "--name", handle.Name, "--signal", sig, "--pid", strconv.Itoa(handle.PID)}, Timeout: supervisorCallTimeout})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "supervisor kill failed: "+err.Error())
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "supervisor kill exited %d: %s", res.ExitCode, string(res.Stderr))
	}
	return nil
}
