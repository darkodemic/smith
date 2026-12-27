package sandbox

import (
	"context"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// SwitchOptions select the target of an auth profile switch.
type SwitchOptions struct {
	// Profile is the explicit target alias; exclusive with Default.
	Profile string
	// Default drops the sandbox override and re-resolves project rules.
	Default bool
	// DryRun shows the plan without stopping anything or reading a secret.
	DryRun bool
	// Force interrupts a busy agent after the grace period.
	Force bool
	// Resume starts the agent after rebinding a sandbox whose agent is
	// stopped; without it the binding only applies to the next launch.
	Resume bool
	// ContinuePrompt is the first prompt of the resumed conversation:
	// rotation's automatic "continue" after a turn a usage limit
	// interrupted (ADR-0026 D8). The profile may be the current one, which
	// restarts the agent on it.
	ContinuePrompt string
	// ContinueConversation is the conversation ContinuePrompt is meant for;
	// the resume of another one gets no prompt. Empty means any.
	ContinueConversation string
	// ByRotation marks a switch account rotation makes: the binding it
	// leaves is recorded as auth.SourceRotation, a soft one, not as the
	// operator's own override.
	ByRotation bool
}

// Switch actions.
const (
	SwitchActionRunning = "switch-running-agent"
	SwitchActionRebind  = "rebind-only"
	SwitchActionStart   = "rebind-and-start"
)

// SwitchTarget is the redacted description of one side of a switch.
type SwitchTarget struct {
	Alias   string `json:"alias,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Gateway string `json:"gateway,omitempty"`
	Source  string `json:"source,omitempty"`
}

// SwitchPlan is what a switch will do; it is journalled and shown for
// --dry-run. It never carries a credential.
type SwitchPlan struct {
	Sandbox      string       `json:"sandbox"`
	Agent        string       `json:"agent"`
	RuntimeState string       `json:"runtime_state"`
	AgentState   string       `json:"agent_state"`
	From         SwitchTarget `json:"from"`
	To           SwitchTarget `json:"to"`
	Action       string       `json:"action"`
	Warnings     []string     `json:"warnings,omitempty"`
}

// SwitchResult is the outcome of AgentSwitch.
type SwitchResult struct {
	Plan        SwitchPlan   `json:"plan"`
	Applied     bool         `json:"applied"`
	UncleanStop bool         `json:"unclean_stop,omitempty"`
	Info        *SandboxInfo `json:"info,omitempty"`
}

// AgentSwitch changes the auth profile of the primary agent as a
// transaction (pre-v1 auth handover 13): preflight and authorization first,
// then a controlled stop of the managed agent only, then an exact-ID resume
// with the target credential. A failed preflight leaves the old agent
// untouched; a failed target launch leaves the runtime running and the
// conversation state intact for an explicit `agent resume`.
func (s *Service) AgentSwitch(ctx context.Context, oc OpContext, name string, opts SwitchOptions) (*SwitchResult, error) {
	if (opts.Profile == "") == !opts.Default {
		return nil, ops.New(ops.CategoryInvalidInput, "choose either --auth-profile ALIAS or --default")
	}
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	var result SwitchResult
	request := map[string]any{"name": name, "profile": opts.Profile, "default": opts.Default, "dry_run": opts.DryRun, "force": opts.Force, "resume": opts.Resume}
	err = s.run(ctx, oc, "agent-switch", sess.ID, request, &result, func(ctx context.Context, op *store.Operation) (any, error) {
		return s.switchLocked(ctx, sess.ID, opts)
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *Service) switchLocked(ctx context.Context, sandboxID string, opts SwitchOptions) (*SwitchResult, error) {
	sess, err := s.store.GetSandbox(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	binding, err := s.store.GetAgentBinding(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	ad, err := s.adapter(binding.Adapter)
	if err != nil {
		return nil, err
	}
	if _, ok := ad.(agent.AuthConsumer); !ok {
		return nil, ops.Newf(ops.CategoryUnsupported, "agent %s does not use Smith-managed credentials; there is nothing to switch", binding.Adapter).WithCode(auth.CodeProviderUnsupp)
	}
	plan := SwitchPlan{Sandbox: sess.Name, Agent: binding.Adapter, RuntimeState: sess.ObservedRuntimeState, AgentState: binding.ObservedAgentState}
	// State gate (handover chapter 14).
	switch RuntimeState(sess.ObservedRuntimeState) {
	case RuntimePaused:
		return nil, ops.New(ops.CategoryConflict, "the sandbox is paused; the agent cannot be switched while frozen").
			WithRemediation("run `smith unpause " + sess.Name + "` first; the switch never thaws a sandbox on its own")
	case RuntimeArchived, RuntimeDeleted:
		return nil, ops.Newf(ops.CategoryConflict, "sandbox %s is %s; use the lifecycle commands", sess.Name, sess.ObservedRuntimeState)
	case RuntimeFailed, RuntimeProvisioning, RuntimeStarting, RuntimeStopping:
		return nil, ops.Newf(ops.CategoryPrecondition, "runtime is %s; reconcile or recover the sandbox before switching", sess.ObservedRuntimeState).WithCode(auth.CodeRecoveryRequired)
	}
	switch AgentState(binding.ObservedAgentState) {
	case AgentStarting, AgentStopping:
		return nil, ops.Newf(ops.CategoryPrecondition, "agent is %s; wait or reconcile before switching", binding.ObservedAgentState).WithCode(auth.CodeRecoveryRequired)
	}
	if e, err := s.store.LatestAgentExecution(ctx, sess.ID); err == nil && e != nil && e.Phase == ExecRecoveryRequired {
		return nil, ops.New(ops.CategoryPrecondition, "the last launch needs recovery: a running agent could not be attributed to it after a daemon restart").WithCode(auth.CodeRecoveryRequired).
			WithRemediation("run `smith agent stop " + sess.Name + "` and then `smith agent resume`, which records a fresh execution")
	}
	// Current binding, for the plan and for the last-working-profile note.
	if current, err := s.authInfo(ctx, sess); err == nil && current != nil {
		plan.From = SwitchTarget{Alias: current.ProfileAlias, Kind: current.Kind, Gateway: current.Gateway, Source: current.Source}
	}
	// Preflight: resolve and authorize the target, confirm the secret exists
	// (without reading it) and, on a running runtime, check the settings
	// files. Nothing has changed yet if any of this fails (C28).
	target, err := s.resolveBinding(ctx, sess, binding.Adapter, opts.Profile, opts.Default)
	if err != nil {
		return nil, err
	}
	plan.To = SwitchTarget{Alias: target.Profile.Alias, Kind: target.Kind(), Source: target.Source}
	if target.Route != nil {
		plan.To.Gateway = target.Route.BaseURL
	}
	if cur, err := s.auth.Secrets().Current(ctx, target.Profile.SecretRef); err != nil || cur != target.Profile.SecretGeneration {
		return nil, ops.Newf(ops.CategoryPrecondition, "credential of profile %s is not available in the secret store", target.Profile.Alias).WithCode(auth.CodeSecretUnavailable).
			WithRemediation("import it again with `smith auth import " + target.Profile.Alias + "`")
	}
	if plan.From.Alias != "" && plan.From.Alias != plan.To.Alias {
		plan.Warnings = append(plan.Warnings, "the conversation so far will be sent to the target account or gateway on the next request (data boundary)")
		plan.Warnings = append(plan.Warnings, "provider caches do not carry over; the first request after the switch is a cold one")
	}
	running := RuntimeState(sess.ObservedRuntimeState) == RuntimeRunning
	agentRunning := AgentState(binding.ObservedAgentState) == AgentRunning
	var ref backend.RuntimeRef
	var policy Policy
	if running {
		_, _, _, r, p, err := s.runningAgentContext(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		ref, policy = r, p
		if guard, ok := ad.(agent.SettingsGuard); ok {
			spec := agent.Spec{SandboxID: sess.ID, Workspace: policy.Workspace, Home: policy.Home, Env: policy.Env}
			if _, err := s.settingsSnapshot(ctx, s.backend.Executor(r), policy, guard, spec); err != nil {
				return nil, err
			}
		}
	}
	switch {
	case running && agentRunning:
		plan.Action = SwitchActionRunning
	case running && opts.Resume:
		plan.Action = SwitchActionStart
	default:
		plan.Action = SwitchActionRebind
		if opts.Resume && !running {
			return nil, ops.New(ops.CategoryConflict, "the runtime is stopped; --resume applies only to a running sandbox").
				WithRemediation("run `smith start " + sess.Name + " --auth-profile " + target.Profile.Alias + "` instead")
		}
	}
	result := &SwitchResult{Plan: plan}
	if opts.DryRun {
		info, err := s.info(ctx, sess)
		if err != nil {
			return nil, err
		}
		result.Info = info
		return result, nil
	}
	// Apply. The binding for the next launch is written first for a rebind;
	// for a running agent it is written by the launch itself.
	if plan.Action == SwitchActionRebind {
		if err := s.writeBinding(ctx, sess, binding.Adapter, target, opts); err != nil {
			return nil, err
		}
		result.Applied = true
		result.Info, err = s.info(ctx, sess)
		return result, err
	}
	if plan.Action == SwitchActionRunning {
		if e, err := s.store.LatestAgentExecution(ctx, sess.ID); err == nil && e != nil && e.EndedAt == nil {
			e.Phase = ExecStoppingOld
			e.UpdatedAt = s.now()
			_ = s.store.UpdateAgentExecution(ctx, e)
		}
		clean, err := s.stopAgentWithPolicy(ctx, sess, binding, ad, ref, policy, opts.Force)
		if err != nil {
			if ops.CodeOf(err) == auth.CodeAgentBusy {
				if e, err2 := s.store.LatestAgentExecution(ctx, sess.ID); err2 == nil && e != nil && e.Phase == ExecStoppingOld {
					e.Phase = ExecActive
					e.UpdatedAt = s.now()
					_ = s.store.UpdateAgentExecution(ctx, e)
				}
			}
			return nil, err
		}
		result.UncleanStop = !clean
	}
	if opts.Default {
		if err := s.store.DeleteSandboxAuthBinding(ctx, sess.ID); err != nil {
			return nil, err
		}
	}
	if err := s.startAgentLocked(ctx, sess, binding, ad, ref, policy, launchRequest{Profile: opts.Profile, ContinuePrompt: opts.ContinuePrompt, ContinueConversation: opts.ContinueConversation, ByRotation: opts.ByRotation}); err != nil {
		return nil, ops.Newf(ops.CategoryBackend, "switch to %s failed after the previous agent stopped: %s", target.Profile.Alias, ops.Coerce(err).Message).WithCode(auth.CodeSwitchFailed).
			WithRemediation("the runtime and the conversation state are intact; resume with `smith agent resume " + sess.Name + "` using the previous profile" + lastWorking(plan) + " or another granted one")
	}
	result.Applied = true
	result.Info, err = s.info(ctx, sess)
	return result, err
}

func lastWorking(plan SwitchPlan) string {
	if plan.From.Alias == "" {
		return ""
	}
	return " (" + plan.From.Alias + ")"
}

// writeBinding records the target as the sandbox binding for the next
// launch, or drops the override when the default is requested.
func (s *Service) writeBinding(ctx context.Context, sess *store.Sandbox, agentName string, target *auth.Binding, opts SwitchOptions) error {
	if opts.Default {
		return s.store.DeleteSandboxAuthBinding(ctx, sess.ID)
	}
	source := auth.SourceCLIOverride
	if opts.ByRotation {
		source = auth.SourceRotation
	}
	return s.store.PutSandboxAuthBinding(ctx, &store.SandboxAuthBinding{SandboxID: sess.ID, Agent: agentName, ProfileID: target.Profile.ID, Source: source,
		PolicyRevision: target.PolicyRevision, UpdatedAt: s.now()})
}
