// Package terminal defines the interactive terminal provider contract. The
// provider (Herdr) owns panes and attach; Smith owns lifecycle, policy and
// the cold-resume decision. The provider is never a trusted policy input.
package terminal

import (
	"context"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/backend"
)

// Capabilities reports the probed provider version and protocol.
type Capabilities struct {
	Provider string
	Version  string
	Protocol int
	// Headless is true when the server can start without an attached client.
	Headless bool
	// Observers is true when read-only attach is supported.
	Observers bool
}

// Ref identifies a provider server inside one runtime.
type Ref struct {
	SandboxID  string
	ServerName string
	SocketPath string
}

// AgentRef identifies the pane that runs the primary agent. PID and Command
// are recorded at launch so that later observations can tell "the agent is
// still running" from "the pane's shell is back at its prompt" without
// guessing from screen contents.
type AgentRef struct {
	PaneID  string
	Title   string
	PID     int
	Command string
}

// AgentState is the provider's UI-level view of an agent. It is a display
// signal only and never drives security or deletion decisions.
type AgentState string

// Known agent states. Unknown is not a success.
const (
	AgentWorking AgentState = "working"
	AgentBlocked AgentState = "blocked"
	AgentIdle    AgentState = "idle"
	AgentExited  AgentState = "exited"
	AgentUnknown AgentState = "unknown"
)

// AgentStatus is an observation of the primary agent pane.
type AgentStatus struct {
	State AgentState
	PID   int
	// ExitCode is set when the agent has exited and the pane recorded it;
	// -1 means unknown.
	ExitCode int
	// NativeSession is set when the provider's integration has recorded a
	// native conversation reference for the pane.
	NativeSession *agent.NativeSessionRef
}

// Provider is implemented by the Herdr integration and by a no-op provider
// for headless runtimes where the agent runs directly under the supervisor.
type Provider interface {
	Name() string
	// Probe verifies the provider binary in the runtime and its protocol.
	Probe(ctx context.Context, exec backend.Executor) (Capabilities, error)
	// EnsureServer starts the server headlessly if it is not running and
	// verifies that the managed configuration keeps native auto-restore off.
	EnsureServer(ctx context.Context, exec backend.Executor, ref Ref) (Ref, error)
	// Launch runs the agent command in a dedicated pane and returns its ref.
	Launch(ctx context.Context, exec backend.Executor, ref Ref, cmd backend.Command, title string) (AgentRef, error)
	// InspectAgent observes the agent pane.
	InspectAgent(ctx context.Context, exec backend.Executor, ref Ref, pane AgentRef) (AgentStatus, error)
	// FindAgent looks for a running agent in the pane with the given title
	// when the daemon has no handle for it: a restart between the launch
	// and its record. ok is false when no such pane or process exists.
	FindAgent(ctx context.Context, exec backend.Executor, ref Ref, title, agentPath string) (AgentRef, bool, error)
	// StopServer stops the provider server after the agent has been stopped.
	StopServer(ctx context.Context, exec backend.Executor, ref Ref) error
}
