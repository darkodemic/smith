package sandbox

import (
	"context"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// ---- Pause / Unpause --------------------------------------------------------

// Pause freezes the runtime (A35). SSH, the agent and every pane stop
// responding until Unpause; the relay and grants stay in place, and pause is
// only offered when the backend really implements it.
func (s *Service) Pause(ctx context.Context, oc OpContext, name string) (*SandboxInfo, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	var info SandboxInfo
	err = s.run(ctx, oc, "pause", sess.ID, map[string]any{"name": name}, &info, func(ctx context.Context, op *store.Operation) (any, error) {
		sess, err := s.store.GetSandbox(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		pauser, err := s.pauser("pause runtimes")
		if err != nil {
			return nil, err
		}
		if RuntimeState(sess.ObservedRuntimeState) != RuntimeRunning {
			return nil, ops.Newf(ops.CategoryConflict, "sandbox %s is %s; only a running sandbox can be paused", sess.Name, sess.ObservedRuntimeState)
		}
		ref, err := s.recordedRuntime(ctx, sess, "running")
		if err != nil {
			return nil, err
		}
		if err := s.transitionRuntime(ctx, sess, EvPause, ptr(RuntimePaused)); err != nil {
			return nil, err
		}
		if err := pauser.Pause(ctx, ref); err != nil {
			_ = s.transitionRuntime(ctx, sess, EvAbort, ptr(RuntimeRunning))
			return nil, ops.Wrap(ops.CategoryBackend, err, "runtime could not be paused: "+err.Error())
		}
		if err := s.transitionRuntime(ctx, sess, EvPaused, nil); err != nil {
			return nil, err
		}
		return s.info(ctx, sess)
	})
	if err != nil {
		return nil, err
	}
	return &info, nil
}

// Unpause thaws a paused runtime; SSH clients reconnect on their own.
func (s *Service) Unpause(ctx context.Context, oc OpContext, name string) (*SandboxInfo, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	var info SandboxInfo
	err = s.run(ctx, oc, "unpause", sess.ID, map[string]any{"name": name}, &info, func(ctx context.Context, op *store.Operation) (any, error) {
		sess, err := s.store.GetSandbox(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		if RuntimeState(sess.ObservedRuntimeState) != RuntimePaused {
			return nil, ops.Newf(ops.CategoryConflict, "sandbox %s is %s, not paused", sess.Name, sess.ObservedRuntimeState)
		}
		pauser, err := s.pauser("unpause runtimes")
		if err != nil {
			return nil, err
		}
		ref, err := s.recordedRuntime(ctx, sess, "paused")
		if err != nil {
			return nil, err
		}
		if err := pauser.Unpause(ctx, ref); err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "runtime could not be unpaused: "+err.Error())
		}
		if err := s.transitionRuntime(ctx, sess, EvUnpause, ptr(RuntimeRunning)); err != nil {
			return nil, err
		}
		// A credential rotated, disabled or revoked while the sandbox was
		// frozen never reached it: every restage skips a paused runtime.
		// Now that it runs again it gets what the registry says it should
		// hold, and nothing else.
		s.restageAfterUnpause(ctx, sess, ref)
		return s.info(ctx, sess)
	})
	if err != nil {
		return nil, err
	}
	return &info, nil
}

// refuseSecretsWithoutStaging is the headless-profile rule for setup
// secrets and the gateway bearer: the supervisor launcher passes the agent's
// environment to `docker exec`, so a secret in it would be readable through
// the Docker API. prepareAuthLaunch applies the same rule to a managed
// credential; this one holds for every adapter, whatever interfaces it
// implements.
func refuseSecretsWithoutStaging(headless bool, spec *agent.Spec) error {
	if !headless || spec == nil || spec.Setup == nil || len(spec.Setup.Secrets) == 0 {
		return nil
	}
	names := make([]string, 0, len(spec.Setup.Secrets))
	for k := range spec.Setup.Secrets {
		names = append(names, k)
	}
	sort.Strings(names)
	return ops.Newf(ops.CategoryPrecondition, "setup %s carries secrets (%s) that the headless profile cannot deliver: without a staged launch document they would travel in the container exec's environment", spec.Setup.Setup, strings.Join(names, ", ")).
		WithCode(auth.CodeConfigConflict).
		WithRemediation("create the sandbox with the interactive profile, or bind a setup without secrets and OAuth MCP servers")
}

// restageAfterUnpause rewrites the staged git credential and the git
// identity of a sandbox that just left the paused state, and hands the
// agent's claude.ai login over again when it has one. Failures are logged,
// not raised: the unpause itself succeeded, and the next restage repairs
// what this one could not.
func (s *Service) restageAfterUnpause(ctx context.Context, sess *store.Sandbox, ref backend.RuntimeRef) {
	exec := s.backend.Executor(ref)
	if _, err := s.stageGitCredential(ctx, exec, sess); err != nil {
		s.log.Warn("git credential could not be re-staged after unpause", "sandbox", sess.Name, "error", err.Error())
	}
	if policy, err := s.loadPolicy(sess); err == nil {
		if err := s.applyGitIdentity(ctx, exec, sess, policy); err != nil {
			s.log.Warn("git identity could not be rewritten after unpause", "sandbox", sess.Name, "error", err.Error())
		}
	}
	s.RedeliverLogin(ctx, sess.ID)
}
