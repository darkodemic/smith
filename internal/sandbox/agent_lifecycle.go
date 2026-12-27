package sandbox

import (
	"context"
	"strconv"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// stopAgentLocked asks the agent to stop, waits for the process to exit and
// kills it after the grace period. It reports whether the stop was clean.
func (s *Service) stopAgentLocked(ctx context.Context, sess *store.Sandbox, binding *store.AgentBinding, ad agent.Adapter, ref backend.RuntimeRef, policy Policy) (bool, error) {
	return s.stopAgentWithPolicy(ctx, sess, binding, ad, ref, policy, true)
}

// stopAgentWithPolicy asks the agent to stop and waits for the grace period.
// With killOnTimeout the process is killed afterwards (unclean stop); without
// it a still-running agent is left alone, reported as busy and its state
// restored, so that a switch never tears through an active task without an
// explicit --force.
func (s *Service) stopAgentWithPolicy(ctx context.Context, sess *store.Sandbox, binding *store.AgentBinding, ad agent.Adapter, ref backend.RuntimeRef, policy Policy, killOnTimeout bool) (bool, error) {
	exec := s.backend.Executor(ref)
	spec := agent.Spec{SandboxID: sess.ID, Workspace: policy.Workspace, Home: policy.Home, Env: policy.Env, Options: map[string]string{}}
	handle, ok := s.handle(binding)
	if ok && handle.PID > 0 {
		// Adapters without a cooperative stop signal the exact process.
		spec.Options["pid"] = strconv.Itoa(handle.PID)
	}
	if err := s.transitionAgent(ctx, binding, EvStop, ptr(AgentStopped)); err != nil {
		return false, err
	}
	clean := true
	if err := ad.RequestStop(ctx, exec, spec); err != nil {
		clean = false
	}
	launcher := s.launcherFor(policy)
	if ok {
		deadline := s.now().Add(s.agentStopGrace)
		exited := false
		for {
			obs, err := launcher.Inspect(ctx, exec, handle)
			if err == nil && obs.State == ProcessExited {
				exited = true
				break
			}
			if s.now().After(deadline) || ctx.Err() != nil {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(s.pollInterval):
			}
		}
		if !exited {
			if !killOnTimeout {
				_ = s.transitionAgent(ctx, binding, EvAbort, ptr(AgentRunning))
				return false, ops.New(ops.CategoryConflict, "the agent is still busy after the stop request").WithCode(auth.CodeAgentBusy).
					WithRemediation("wait for the task to finish and retry, or pass --force to interrupt it (task subprocesses may be cut off)")
			}
			clean = false
			if err := launcher.Kill(ctx, exec, handle, true); err != nil {
				_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentStopped))
				return false, ops.Coerce(err).WithRemediation("the agent process could not be stopped; stop the whole sandbox")
			}
		}
	}
	if cleaner, ok := launcher.(LaunchCleaner); ok {
		cleaner.Cleanup(ctx, exec, handle)
	}
	// The agent is down and wrote what it had: a conversation it had not
	// recorded at its start is collected now, while the runtime still runs,
	// and a launch that left none is given up (T-0034). The transition
	// below writes the binding.
	s.settleConversation(ctx, exec, binding, ad, spec)
	s.settleReport(ctx, exec, binding, ad, spec)
	s.noteConversationSeen(ctx, exec, binding, ad, spec)
	return clean, s.transitionAgent(ctx, binding, EvStopped, ptr(AgentStopped))
}

// ---- Agent-only stop / resume -----------------------------------------------

// AgentStop stops only the primary agent; SSH, terminals and other processes
// keep running and the native conversation ID is kept.
func (s *Service) AgentStop(ctx context.Context, oc OpContext, name string) (*SandboxInfo, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	var info SandboxInfo
	err = s.run(ctx, oc, "agent-stop", sess.ID, map[string]any{"name": name}, &info, func(ctx context.Context, op *store.Operation) (any, error) {
		sess, binding, ad, ref, policy, err := s.runningAgentContext(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		switch AgentState(binding.ObservedAgentState) {
		case AgentRunning, AgentStarting, AgentStopping:
		case AgentStopped, AgentNone, AgentFailed:
			return s.info(ctx, sess)
		}
		clean, err := s.stopAgentLocked(ctx, sess, binding, ad, ref, policy)
		if err != nil {
			return nil, err
		}
		if !clean {
			return nil, ops.New(ops.CategoryTimeout, "agent did not stop within the grace period and was killed; task subprocesses may have been interrupted").
				WithRemediation("check the workspace for half-finished changes before resuming")
		}
		return s.info(ctx, sess)
	})
	if err != nil {
		if ops.CategoryOf(err) != ops.CategoryTimeout {
			return nil, err
		}
		// The agent is stopped, just not cleanly: report the state together
		// with the timeout so the caller can warn and still show the sandbox.
		current, ierr := s.Inspect(ctx, name)
		if ierr != nil {
			return nil, err
		}
		return current, err
	}
	return &info, nil
}

// AgentResume continues the recorded conversation inside the running runtime.
func (s *Service) AgentResume(ctx context.Context, oc OpContext, name string, opts StartOptions) (*SandboxInfo, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	var info SandboxInfo
	err = s.run(ctx, oc, "agent-resume", sess.ID, map[string]any{"name": name, "auth_profile": opts.AuthProfile, "new_conversation": opts.NewConversation}, &info, func(ctx context.Context, op *store.Operation) (any, error) {
		sess, binding, ad, ref, policy, err := s.runningAgentContext(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		switch AgentState(binding.ObservedAgentState) {
		case AgentRunning, AgentStarting:
			return nil, ops.Newf(ops.CategoryConflict, "agent of sandbox %s is already %s", sess.Name, binding.ObservedAgentState)
		case AgentStopping:
			return nil, ops.Newf(ops.CategoryConflict, "agent of sandbox %s is still stopping", sess.Name)
		}
		if opts.NewConversation {
			// The old conversation is abandoned, not deleted: whatever the
			// agent wrote stays in the persistent home for the operator to
			// look at, and the next launch starts a fresh one.
			binding.NativeSessionID = ""
			binding.NativeSource = ""
			// The state seen was the old conversation's (finding #93).
			binding.ConversationSeen = false
			// A conversation the last launch never named is given up too,
			// or the launch below would collect and continue it.
			clearPendingConversation(binding)
			s.forgetReports(sess.ID)
			binding.ConversationGeneration = generationOf(binding) + 1
			binding.UpdatedAt = s.now()
			if err := s.store.UpsertAgentBinding(ctx, binding); err != nil {
				return nil, err
			}
		}
		if err := s.startAgentLocked(ctx, sess, binding, ad, ref, policy, launchRequest{Profile: opts.AuthProfile, ByRotation: opts.ByRotation}); err != nil {
			return nil, err
		}
		return s.info(ctx, sess)
	})
	if err != nil {
		return nil, err
	}
	return &info, nil
}

func (s *Service) runningAgentContext(ctx context.Context, sandboxID string) (*store.Sandbox, *store.AgentBinding, agent.Adapter, backend.RuntimeRef, Policy, error) {
	sess, err := s.store.GetSandbox(ctx, sandboxID)
	if err != nil {
		return nil, nil, nil, backend.RuntimeRef{}, Policy{}, err
	}
	if RuntimeState(sess.ObservedRuntimeState) != RuntimeRunning {
		return nil, nil, nil, backend.RuntimeRef{}, Policy{}, ops.Newf(ops.CategoryConflict, "sandbox %s runtime is %s; agent commands need a running runtime", sess.Name, sess.ObservedRuntimeState).
			WithRemediation("start the sandbox first")
	}
	ref, err := s.recordedRuntime(ctx, sess, "running")
	if err != nil {
		return nil, nil, nil, backend.RuntimeRef{}, Policy{}, err
	}
	binding, err := s.store.GetAgentBinding(ctx, sess.ID)
	if err != nil {
		return nil, nil, nil, backend.RuntimeRef{}, Policy{}, err
	}
	ad, err := s.adapter(binding.Adapter)
	if err != nil {
		return nil, nil, nil, backend.RuntimeRef{}, Policy{}, err
	}
	policy, err := s.loadPolicy(sess)
	if err != nil {
		return nil, nil, nil, backend.RuntimeRef{}, Policy{}, err
	}
	return sess, binding, ad, ref, policy, nil
}
