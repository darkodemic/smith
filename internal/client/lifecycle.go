package client

import (
	"context"
	"fmt"
	"time"

	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
)

// LifecycleTimeout bounds a call that changes a sandbox: create, start,
// stop, resume, pause, unpause, destroy, upgrade, the agent's switch.
const LifecycleTimeout = 10 * time.Minute

// LifecycleWords are the words of one lifecycle method for the step a front
// end shows: "stopping app", "stopped app", "could not stop app".
type LifecycleWords struct {
	Running, Done, Verb string
}

// LifecycleWordsOf returns the words of a lifecycle method of the control
// API. A method this build does not know gets words that name it.
func LifecycleWordsOf(method string) LifecycleWords {
	switch method {
	case controlapi.MethodSandboxStart:
		return LifecycleWords{"starting", "started", "start"}
	case controlapi.MethodSandboxStop:
		return LifecycleWords{"stopping", "stopped", "stop"}
	case controlapi.MethodSandboxResume:
		return LifecycleWords{"resuming", "resumed", "resume"}
	case controlapi.MethodSandboxPause:
		return LifecycleWords{"pausing", "paused", "pause"}
	case controlapi.MethodSandboxUnpause:
		return LifecycleWords{"unpausing", "unpaused", "unpause"}
	case controlapi.MethodAgentStop:
		return LifecycleWords{"stopping the agent of", "stopped the agent of", "stop the agent of"}
	case controlapi.MethodAgentResume:
		return LifecycleWords{"starting the agent of", "started the agent of", "start the agent of"}
	}
	return LifecycleWords{"running " + method + " on", "ran " + method + " on", "run " + method + " on"}
}

// LifecycleHooks are the side flows of a lifecycle call that a front end
// brings along, because they work on this device and not on the daemon.
// Each is optional and none may fail the call: a hook reports through the
// Reporter it was built with.
type LifecycleHooks struct {
	// BeforeStop runs before a sandbox is stopped. The CLI compares a
	// sandbox that `smith up` created from a local folder with that folder
	// and records what never came back, which the purge guard reads.
	BeforeStop func(ctx context.Context, s *Session, name string)
	// BeforeStart runs before a sandbox is started or resumed, not before
	// the agent alone is. The CLI publishes the agent setups it keeps in
	// step.
	BeforeStart func(ctx context.Context, s *Session)
}

// exitServiceKilled is the exit code of the runtime's supervisor after it
// had to kill a service that ignored the stop signal
// (sessioninit.ExitServiceKilled; the client does not link that package,
// and a test holds the two equal).
const exitServiceKilled = 3

// UncleanStopReason says why a stop was not clean, from the run an inspect
// or a lifecycle result carries; it is empty for a clean stop. The backend
// reports success after it escalated to SIGKILL, so a killed runtime shows
// only in the run's exit code, as does a kill the supervisor had to do
// inside the runtime (T-0029); a forced stop is explicit and never passes
// as a clean checkpoint (handover 8, T-0012).
func UncleanStopReason(uncleanStop, oomKilled bool, exitCode *int) string {
	if !uncleanStop {
		return ""
	}
	switch {
	case oomKilled:
		return "the kernel killed the runtime for memory (OOM)"
	case exitCode != nil && *exitCode == exitServiceKilled:
		return fmt.Sprintf("a service inside the runtime ignored the stop signal and the supervisor had to kill it (exit code %d)", *exitCode)
	case exitCode != nil && (*exitCode < 0 || *exitCode >= 128):
		return fmt.Sprintf("the runtime did not stop within the grace period and was killed (exit code %d)", *exitCode)
	}
	return "the stop was not clean: the agent, the access or the runtime had to be forced"
}

// RunLifecycle runs one lifecycle method on one sandbox as a step of r:
// the hook for its kind, the call with the daemon's progress on the step,
// and after a stop a note when it was not clean. It returns the state of
// the sandbox after the call.
//
// It is the form a front end without its own step rendering uses; the CLI
// runs the same call inside its bulk and single-sandbox step handling and
// shares the words, the timeout and the reason of an unclean stop.
func RunLifecycle(ctx context.Context, s *Session, r Reporter, method, name string, params any, hooks LifecycleHooks) (*SandboxDetails, error) {
	switch method {
	case controlapi.MethodSandboxStop:
		if hooks.BeforeStop != nil {
			hooks.BeforeStop(ctx, s, name)
		}
	case controlapi.MethodSandboxStart, controlapi.MethodSandboxResume:
		if hooks.BeforeStart != nil {
			hooks.BeforeStart(ctx, s)
		}
	}
	words := LifecycleWordsOf(method)
	var d SandboxDetails
	t := r.Begin(words.Running + " " + name)
	err := s.Call(ctx, method, params, &d, ProgressTo(t), LifecycleTimeout)
	done := words.Done + " " + name
	if method == controlapi.MethodSandboxStart && d.Agent != nil && d.Agent.Adapter != "" {
		done += " (" + d.Agent.Adapter + ")"
	}
	if err := EndTask(t, err, done); err != nil {
		return nil, err
	}
	if method == controlapi.MethodSandboxStop && d.Run != nil {
		if reason := UncleanStopReason(d.Run.UncleanStop, d.Run.OOMKilled, d.Run.ExitCode); reason != "" {
			r.Note(reason)
		}
	}
	return &d, nil
}

// DestroyResult reports what a destroy removed, or what a purge would
// remove (sandbox.DestroyResult).
type DestroyResult struct {
	SandboxID       string   `json:"sandbox_id"`
	Name            string   `json:"name"`
	RuntimeRemoved  bool     `json:"runtime_removed"`
	VolumesRemoved  []string `json:"volumes_removed,omitempty"`
	SandboxDeleted  bool     `json:"sandbox_deleted"`
	IdentityRemoved bool     `json:"identity_removed"`
}

// PurgePlan asks the daemon what a purge of the sandbox would delete. It
// changes nothing. The plan's SandboxID is the confirmation a purge has to
// carry: the daemon refuses a purge that does not name the sandbox it
// planned for, so a sandbox created again under the same name between the
// question and the answer is not deleted by mistake.
func PurgePlan(ctx context.Context, s *Session, name string) (*DestroyResult, error) {
	var plan DestroyResult
	if err := s.Call(ctx, controlapi.MethodSandboxPurgePlan, controlapi.NameParams{Name: name}, &plan, nil, readTimeout); err != nil {
		return nil, err
	}
	return &plan, nil
}

// Destroy removes the runtime of a sandbox; its data, grants and identity
// stay, and a start brings it back. With purge the persistent data, the
// grants and the SSH identity are deleted for good, and confirm has to be
// the SandboxID of a PurgePlan the person agreed to. The two travel as they
// are given: a purge without a confirmation is sent as one, so that the
// daemon refuses it, and never turned into a plain destroy.
//
// The question itself is the front end's: the CLI has the name typed, the
// desktop application asks in a native dialog (ADR-0041 D6).
func Destroy(ctx context.Context, s *Session, name string, purge bool, confirm string, progress func(control.Progress)) (*DestroyResult, error) {
	params := controlapi.DestroyParams{Name: name, Purge: purge, Confirm: confirm}
	var result DestroyResult
	if err := s.Call(ctx, controlapi.MethodSandboxDestroy, params, &result, progress, LifecycleTimeout); err != nil {
		return nil, err
	}
	return &result, nil
}

// UpgradeInto moves a sandbox to a new image, or with params.Apply unset
// only checks what that would do, and decodes the daemon's report into
// out. The report says whether the sandbox came back and whether the agent
// continued its conversation; a front end shows it and decides what a
// failed or rolled-back upgrade means for its own exit.
func UpgradeInto(ctx context.Context, s *Session, params controlapi.UpgradeParams, out any, progress func(control.Progress)) error {
	return s.Call(ctx, controlapi.MethodSandboxUpgrade, params, out, progress, LifecycleTimeout)
}

// AgentSwitchInto moves the agent of a sandbox to another auth profile, or
// with params.DryRun only says what that would do, and decodes the result
// into out.
func AgentSwitchInto(ctx context.Context, s *Session, params controlapi.AgentSwitchParams, out any, progress func(control.Progress)) error {
	return s.Call(ctx, controlapi.MethodAgentSwitch, params, out, progress, LifecycleTimeout)
}
