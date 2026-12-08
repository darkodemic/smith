// Package sandbox owns the sandbox lifecycle: state machines, policy
// resolution and the SandboxService that orchestrates the backend, the agent
// adapter and the optional terminal provider under per-sandbox locks with a
// journaled, idempotent operation model.
package sandbox

import (
	"fmt"

	"github.com/darkodemic/smith/internal/ops"
)

// RuntimeState is the lifecycle state of a sandbox's runtime (handover 8).
type RuntimeState string

// Runtime states. SUSPENDED is reserved for a future VM snapshot backend and
// is deliberately absent.
const (
	RuntimeNew          RuntimeState = "NEW"
	RuntimeProvisioning RuntimeState = "PROVISIONING"
	RuntimeStopped      RuntimeState = "STOPPED"
	RuntimeStarting     RuntimeState = "STARTING"
	RuntimeRunning      RuntimeState = "RUNNING"
	RuntimePausing      RuntimeState = "PAUSING"
	RuntimePaused       RuntimeState = "PAUSED"
	RuntimeStopping     RuntimeState = "STOPPING"
	RuntimeFailed       RuntimeState = "FAILED"
	RuntimeArchived     RuntimeState = "ARCHIVED"
	RuntimeDeleted      RuntimeState = "DELETED"
)

// AgentState is the lifecycle state of the primary agent.
type AgentState string

// Agent states.
const (
	AgentNone     AgentState = "NONE"
	AgentStarting AgentState = "STARTING"
	AgentRunning  AgentState = "RUNNING"
	AgentStopping AgentState = "STOPPING"
	AgentStopped  AgentState = "STOPPED"
	AgentFailed   AgentState = "FAILED"
)

// AccessState is the lifecycle state of SSH access to a sandbox.
type AccessState string

// Access states.
const (
	AccessNone         AccessState = "NONE"
	AccessProvisioning AccessState = "PROVISIONING"
	AccessReady        AccessState = "READY"
	AccessDisabled     AccessState = "DISABLED"
)

// Event drives a state machine transition.
type Event string

// Events shared by the machines. Not every event applies to every machine.
const (
	EvProvision   Event = "provision"
	EvProvisioned Event = "provisioned"
	EvStart       Event = "start"
	EvStarted     Event = "started"
	EvPause       Event = "pause"
	EvPaused      Event = "paused"
	EvUnpause     Event = "unpause"
	EvStop        Event = "stop"
	EvStopped     Event = "stopped"
	EvFail        Event = "fail"
	EvRecover     Event = "recover"
	EvArchive     Event = "archive"
	EvUnarchive   Event = "unarchive"
	EvDelete      Event = "delete"
	EvReset       Event = "reset"
	EvReady       Event = "ready"
	EvDisable     Event = "disable"
	EvEnable      Event = "enable"
	// EvAbort undoes the step a transition began before anything came up:
	// a start whose preflight or provisioning failed goes back to STOPPED,
	// a pause the backend refused goes back to RUNNING.
	EvAbort Event = "abort"
	// EvVanished records that the runtime a state implies is gone (the
	// backend has no container for the sandbox): whatever the state, the
	// sandbox is STOPPED, with its data.
	EvVanished Event = "vanished"
)

// Machine is a table-driven finite state machine over string-like states.
type Machine[S ~string] struct {
	name  string
	table map[S]map[Event]S
}

func newMachine[S ~string](name string, table map[S]map[Event]S) Machine[S] {
	return Machine[S]{name: name, table: table}
}

// Transition returns the state reached from `from` on `ev`, or a conflict
// error when the move is not allowed.
func (m Machine[S]) Transition(from S, ev Event) (S, error) {
	row, ok := m.table[from]
	if !ok {
		var zero S
		return zero, ops.Newf(ops.CategoryInternal, "%s state %q is unknown", m.name, string(from))
	}
	to, ok := row[ev]
	if !ok {
		var zero S
		return zero, ops.New(ops.CategoryConflict, fmt.Sprintf("%s cannot %s while %s", m.name, ev, string(from))).
			WithRemediation("inspect the sandbox and wait for the current transition to finish")
	}
	return to, nil
}

// Can reports whether ev is allowed from `from`.
func (m Machine[S]) Can(from S, ev Event) bool {
	_, err := m.Transition(from, ev)
	return err == nil
}

// Known reports whether s is a state of this machine.
func (m Machine[S]) Known(s S) bool {
	_, ok := m.table[s]
	return ok
}

// RuntimeMachine encodes handover chapter 8.
// Every write of the runtime state goes through this table
// (Service.transitionRuntime); the one exception is the reconcile, which
// records what the backend shows (Service.setRuntimeState). `stop` is
// accepted from PROVISIONING, PAUSING and STOPPING, where a transition was
// interrupted: the runtime is observed again and stopped. ARCHIVED stays in
// the table but no command produces it today (T-0017).
var RuntimeMachine = newMachine("runtime", map[RuntimeState]map[Event]RuntimeState{
	RuntimeNew:          {EvProvision: RuntimeProvisioning, EvDelete: RuntimeDeleted, EvVanished: RuntimeStopped},
	RuntimeProvisioning: {EvProvisioned: RuntimeStopped, EvStop: RuntimeStopping, EvFail: RuntimeFailed, EvDelete: RuntimeDeleted, EvVanished: RuntimeStopped},
	RuntimeStopped:      {EvStart: RuntimeStarting, EvArchive: RuntimeArchived, EvDelete: RuntimeDeleted},
	RuntimeStarting:     {EvStarted: RuntimeRunning, EvStop: RuntimeStopping, EvAbort: RuntimeStopped, EvFail: RuntimeFailed, EvVanished: RuntimeStopped},
	RuntimeRunning:      {EvStop: RuntimeStopping, EvPause: RuntimePausing, EvFail: RuntimeFailed, EvVanished: RuntimeStopped},
	RuntimePausing:      {EvPaused: RuntimePaused, EvStop: RuntimeStopping, EvAbort: RuntimeRunning, EvFail: RuntimeFailed, EvVanished: RuntimeStopped},
	RuntimePaused:       {EvUnpause: RuntimeRunning, EvStop: RuntimeStopping, EvFail: RuntimeFailed, EvVanished: RuntimeStopped},
	RuntimeStopping:     {EvStop: RuntimeStopping, EvStopped: RuntimeStopped, EvFail: RuntimeFailed, EvVanished: RuntimeStopped},
	RuntimeFailed:       {EvStop: RuntimeStopping, EvRecover: RuntimeStopped, EvStart: RuntimeStarting, EvDelete: RuntimeDeleted, EvVanished: RuntimeStopped},
	RuntimeArchived:     {EvUnarchive: RuntimeStopped, EvDelete: RuntimeDeleted, EvVanished: RuntimeStopped},
	RuntimeDeleted:      {},
})

// AgentMachine governs the primary agent inside a running runtime. Every
// lifecycle write of the agent state goes through it
// (Service.transitionAgent); the reconcile records what it observes
// (Service.setAgentState). A launch that fails before the process exists
// records FAILED from whatever state the agent had (`fail`); a stop the
// agent refused because it is busy goes back to RUNNING (`abort`).
var AgentMachine = newMachine("agent", map[AgentState]map[Event]AgentState{
	AgentNone:     {EvStart: AgentStarting, EvFail: AgentFailed},
	AgentStarting: {EvStarted: AgentRunning, EvStop: AgentStopping, EvStopped: AgentStopped, EvFail: AgentFailed},
	AgentRunning:  {EvStop: AgentStopping, EvStopped: AgentStopped, EvFail: AgentFailed},
	AgentStopping: {EvStopped: AgentStopped, EvAbort: AgentRunning, EvFail: AgentFailed},
	AgentStopped:  {EvStart: AgentStarting, EvStopped: AgentStopped, EvFail: AgentFailed, EvReset: AgentNone},
	AgentFailed:   {EvStart: AgentStarting, EvStop: AgentStopping, EvStopped: AgentStopped, EvFail: AgentFailed, EvReset: AgentNone},
})

// AccessMachine governs SSH access provisioning. Every start provisions
// again (`provision` from READY and DISABLED too); a relay that could not
// start or answer leaves the access DISABLED, and so does a stop or a
// lockdown of a binding that never got provisioned.
var AccessMachine = newMachine("access", map[AccessState]map[Event]AccessState{
	AccessNone:         {EvProvision: AccessProvisioning, EvDisable: AccessDisabled},
	AccessProvisioning: {EvReady: AccessReady, EvDisable: AccessDisabled},
	AccessReady:        {EvDisable: AccessDisabled, EvProvision: AccessProvisioning, EvReset: AccessNone},
	AccessDisabled:     {EvEnable: AccessReady, EvProvision: AccessProvisioning, EvDisable: AccessDisabled, EvReset: AccessNone},
})
