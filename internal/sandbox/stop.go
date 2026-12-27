package sandbox

import (
	"context"

	"github.com/darkodemic/smith/internal/sessioninit"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// ---- Stop -------------------------------------------------------------------

// Stop shuts down the agent, then the runtime. Data and identities remain.
func (s *Service) Stop(ctx context.Context, oc OpContext, name string) (*SandboxInfo, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	var info SandboxInfo
	err = s.run(ctx, oc, "stop", sess.ID, map[string]any{"name": name}, &info, func(ctx context.Context, op *store.Operation) (any, error) {
		sess, err := s.store.GetSandbox(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		return s.stopLocked(ctx, sess)
	})
	if err != nil {
		return nil, err
	}
	return &info, nil
}

func (s *Service) stopLocked(ctx context.Context, sess *store.Sandbox) (*SandboxInfo, error) {
	state := RuntimeState(sess.ObservedRuntimeState)
	if state == RuntimeStopped {
		return s.info(ctx, sess)
	}
	run, err := s.latestRun(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	ref, hasRuntime := runtimeRef(sess, run)
	if !hasRuntime {
		// Nothing runs for the sandbox, whatever the state says (NEW, or a
		// transition the runtime vanished under): it is stopped.
		if err := s.transitionRuntime(ctx, sess, EvVanished, ptr(RuntimeStopped)); err != nil {
			return nil, err
		}
		return s.info(ctx, sess)
	}
	if state == RuntimePaused {
		pauser, err := s.pauser("unpause runtimes before stopping")
		if err != nil {
			return nil, err
		}
		if err := pauser.Unpause(ctx, ref); err != nil {
			return nil, err
		}
		if err := s.transitionRuntime(ctx, sess, EvUnpause, nil); err != nil {
			return nil, err
		}
	}
	if err := s.transitionRuntime(ctx, sess, EvStop, ptr(RuntimeStopped)); err != nil {
		return nil, err
	}
	unclean := false
	binding, err := s.store.GetAgentBinding(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	agentState := AgentState(binding.ObservedAgentState)
	if agentState == AgentRunning || agentState == AgentStarting || agentState == AgentStopping {
		policy, err := s.loadPolicy(sess)
		if err != nil {
			return nil, err
		}
		ad, err := s.adapter(binding.Adapter)
		if err != nil {
			return nil, err
		}
		clean, err := s.stopAgentLocked(ctx, sess, binding, ad, ref, policy)
		if err != nil || !clean {
			unclean = true
		}
	} else {
		// An agent that ended by itself was never asked to stop, so a
		// conversation it had not recorded at its start is collected or
		// given up here, before the runtime goes (T-0034), and so is the
		// conversation it last reported.
		s.collectPendingConversation(ctx, sess, run, binding)
		s.settleEndedReport(ctx, sess, run, binding)
	}
	if s.access != nil {
		// Grants first, then the listener; the port lease stays for reuse
		// (handover 14.3). A failure here is recorded as an unclean stop and
		// repaired by the next publish.
		if err := s.access.Disable(ctx, sess.ID); err != nil {
			unclean = true
		}
	}
	if err := s.backend.Stop(ctx, ref, backend.StopMode{GracePeriod: s.stopGrace}); err != nil {
		unclean = true
		if ops.CategoryOf(err) != ops.CategoryNotFound {
			if ferr := s.backend.Stop(ctx, ref, backend.StopMode{GracePeriod: 0, Force: true}); ferr != nil && ops.CategoryOf(ferr) != ops.CategoryNotFound {
				// The runtime is still up, so its token stays valid: a
				// live container without a token would have no way out,
				// and reconcile could not give it one back.
				_ = s.transitionRuntime(context.WithoutCancel(ctx), sess, EvFail, nil)
				return nil, ops.Wrap(ops.CategoryBackend, ferr, "runtime could not be stopped: "+ferr.Error())
			}
		}
	}
	// The proxy token goes with the runtime, for every profile: a stopped
	// sandbox must not leave one the proxy still honours. It is withdrawn
	// only now, once the runtime is down for certain.
	s.discardEgress(sess.ID)
	status, err := s.backend.Inspect(ctx, ref)
	if err == nil {
		if status.State == backend.RuntimeExited || status.State == backend.RuntimeDead {
			code := status.ExitCode
			run.ExitCode = &code
			run.OOMKilled = status.OOMKilled
			if uncleanExit(code) || status.OOMKilled {
				unclean = true
			}
		}
	} else {
		unclean = true
	}
	stopped := s.now()
	run.StoppedAt = &stopped
	run.UncleanStop = unclean
	if err := s.store.UpdateRun(ctx, run); err != nil {
		return nil, err
	}
	if agentState != AgentNone && binding.ObservedAgentState != string(AgentStopped) {
		_ = s.transitionAgent(ctx, binding, EvStopped, ptr(AgentStopped))
	}
	if err := s.transitionRuntime(ctx, sess, EvStopped, ptr(RuntimeStopped)); err != nil {
		return nil, err
	}
	return s.info(ctx, sess)
}

// uncleanExit reports whether an exit code says the runtime did not stop
// cleanly. 128 and above is a kill by signal: the backend's SIGKILL at the
// end of the grace period gives 137, and no process of ours exits with a
// code that high on its own. A negative code is one the daemon could not
// read, so the stop is not known to be clean either. ExitServiceKilled is
// the supervisor saying that a service inside the runtime ignored its stop
// signal and had to be killed, or was left to the teardown (T-0012, T-0029).
func uncleanExit(code int) bool {
	return code < 0 || code >= 128 || code == sessioninit.ExitServiceKilled
}
