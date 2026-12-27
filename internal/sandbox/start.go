package sandbox

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// ---- Start / Resume ---------------------------------------------------------

// Start brings up the runtime and, unless NoAgent is set, starts or resumes
// the primary agent.
func (s *Service) Start(ctx context.Context, oc OpContext, name string, opts StartOptions) (*SandboxInfo, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	var info SandboxInfo
	if err := ValidateTask(opts.Task); err != nil {
		return nil, err
	}
	err = s.run(ctx, oc, "start", sess.ID, map[string]any{"name": name, "no_agent": opts.NoAgent, "auth_profile": opts.AuthProfile, "task": journalTask(opts.Task)}, &info, func(ctx context.Context, op *store.Operation) (any, error) {
		sess, err := s.store.GetSandbox(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		return s.startLocked(ctx, sess, opts)
	})
	if err != nil {
		return nil, err
	}
	return &info, nil
}

func (s *Service) startLocked(ctx context.Context, sess *store.Sandbox, opts StartOptions) (*SandboxInfo, error) {
	state := RuntimeState(sess.ObservedRuntimeState)
	switch state {
	case RuntimeRunning, RuntimeStarting:
		return nil, ops.Newf(ops.CategoryConflict, "sandbox %s is already %s", sess.Name, state).WithRemediation("use smith attach or smith resume")
	case RuntimePaused:
		return nil, ops.Newf(ops.CategoryConflict, "sandbox %s is paused", sess.Name).WithRemediation("use smith unpause or smith resume")
	case RuntimeArchived:
		return nil, ops.Newf(ops.CategoryConflict, "sandbox %s is archived", sess.Name).WithRemediation("unarchive the sandbox first")
	case RuntimeStopped, RuntimeFailed:
	default:
		return nil, ops.Newf(ops.CategoryConflict, "sandbox %s is %s", sess.Name, state).WithRemediation("wait for the transition to finish or run reconcile")
	}
	policy, err := s.loadPolicy(sess)
	if err != nil {
		return nil, err
	}
	caps, err := s.probe(ctx)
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
	if opts.Task != "" {
		// Recorded before anything else can fail, so a start that stops at
		// the runtime still leaves the task for the next attempt.
		now := s.now()
		if err := s.store.SetSandboxTask(ctx, sess.ID, opts.Task, now); err != nil {
			return nil, err
		}
		sess.Task, sess.TaskSetAt, sess.TaskHandedAt = opts.Task, &now, nil
	}

	// A stale stopped runtime from the previous run is replaced by a fresh
	// one over the same volumes; a runtime that turns out to be running means
	// the registry is behind and must be reconciled first.
	prev, err := s.latestRun(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	if ref, ok := runtimeRef(sess, prev); ok {
		status, err := s.backend.Inspect(ctx, ref)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "previous runtime cannot be inspected: "+err.Error())
		}
		switch status.State {
		case backend.RuntimeRunning, backend.RuntimePaused:
			return nil, ops.Newf(ops.CategoryConflict, "runtime %s of sandbox %s is %s while the registry says %s", ref.ID, sess.Name, status.State, state).
				WithRemediation("run smith reconcile before starting")
		case backend.RuntimeMissing:
		default:
			if err := s.backend.DestroyRuntime(ctx, ref); err != nil && ops.CategoryOf(err) != ops.CategoryNotFound {
				return nil, ops.Wrap(ops.CategoryBackend, err, "stale runtime cannot be removed: "+err.Error())
			}
		}
		prev.RuntimeID = ""
		if err := s.store.UpdateRun(ctx, prev); err != nil {
			return nil, err
		}
	}

	image := sess.ImageDigest
	if image == "" {
		image = sess.ImageRef
	}
	if err := s.requireTerminalImage(ctx, policy, image); err != nil {
		return nil, err
	}
	var am *AccessManager
	if interactive(policy) {
		if am, err = s.requireAccess(); err != nil {
			return nil, err
		}
		if err := am.PrepareStart(ctx, sess); err != nil {
			return nil, err
		}
	}
	if err := s.transitionRuntime(ctx, sess, EvStart, ptr(RuntimeRunning)); err != nil {
		return nil, err
	}
	// Writes that record a failure must land even when the request that
	// started this has been cancelled or has expired, or the row would
	// stay STARTING with an open run until the next reconcile.
	bg := context.WithoutCancel(ctx)
	proxyEnv, err := s.prepareEgress(sess, policy)
	if err != nil {
		_ = s.transitionRuntime(bg, sess, EvAbort, nil)
		return nil, err
	}
	// The agent setup (ADR-0025 D4) is a read-only mount of the daemon's tree
	// of the bound revision; a setup that cannot be prepared stops the start
	// before anything runs, like the egress token above.
	mount, err := s.setupMount(ctx, sess)
	if err != nil {
		s.discardEgress(sess.ID)
		_ = s.transitionRuntime(bg, sess, EvAbort, nil)
		return nil, err
	}
	// The run row is created only now, after the preflight: a start that
	// stops at the token or the setup mount has no run to leave open.
	policyJSON, _ := json.Marshal(policy)
	versions, _ := json.Marshal(map[string]string{"backend": caps.Backend, "backend_version": caps.ServerVersion, "api_version": caps.APIVersion, "adapter": binding.Adapter, "adapter_version": binding.Version, "image_digest": sess.ImageDigest})
	run := &store.Run{ID: s.newID(), SandboxID: sess.ID, StartedAt: s.now(), EffectivePolicy: policyJSON, Versions: versions}
	if err := s.store.CreateRun(ctx, run); err != nil {
		s.discardEgress(sess.ID)
		_ = s.transitionRuntime(bg, sess, EvAbort, nil)
		return nil, err
	}
	spec := s.spec(sess, run, policy, proxyEnv)
	if mount != nil {
		spec.Mounts = append(spec.Mounts, *mount)
	}
	fail := func(err error, what string) (*SandboxInfo, error) {
		run.UncleanStop = true
		stopped := s.now()
		run.StoppedAt = &stopped
		_ = s.store.UpdateRun(bg, run)
		_ = s.transitionRuntime(bg, sess, EvFail, nil)
		return nil, ops.Wrap(ops.CategoryBackend, err, what+": "+err.Error()).WithRemediation("inspect the sandbox and the daemon logs, then retry start")
	}
	if err := s.ensureVolumes(ctx, spec); err != nil {
		return fail(err, "volumes could not be prepared")
	}
	ref, err := s.backend.Provision(ctx, spec)
	if err != nil {
		if ops.CategoryOf(err) == ops.CategoryPolicy || ops.CategoryOf(err) == ops.CategoryNotFound {
			run.UncleanStop = true
			stopped := s.now()
			run.StoppedAt = &stopped
			_ = s.store.UpdateRun(bg, run)
			s.discardEgress(sess.ID)
			_ = s.transitionRuntime(bg, sess, EvAbort, nil)
			return nil, err
		}
		return fail(err, "runtime could not be provisioned")
	}
	run.RuntimeID = ref.ID
	if err := s.store.UpdateRun(ctx, run); err != nil {
		return nil, err
	}
	if err := s.backend.Start(ctx, ref); err != nil {
		return fail(err, "runtime could not be started")
	}
	if err := s.transitionRuntime(ctx, sess, EvStarted, nil); err != nil {
		return nil, err
	}
	if am != nil {
		// SSH access is part of the interactive contract: if the relay or the
		// pinned host key handshake fails, the runtime is stopped again so
		// that nothing runs behind an endpoint we could not verify.
		if _, err := am.Enable(ctx, sess, ref); err != nil {
			s.stopAfterFailedEnable(ctx, sess, run, ref)
			return nil, ops.Coerce(err).WithRemediation("the runtime was stopped; check the relay log under the state dir and the sandbox-init status, then start again")
		}
	}
	// The git credential of the project (ADR-0015) is staged once the
	// runtime is ready and before anything clones or the agent starts; it
	// serves the sandbox as a whole, so an editor-only start gets it too.
	// The gh shim on the sandbox user's PATH is rewritten alongside it and,
	// like the smith-agent helper, is a convenience whose failure must not
	// stop the start.
	runtimeExec := s.backend.Executor(ref)
	_ = writeGHShim(ctx, runtimeExec, policy.User, policy.Home)
	if _, err := s.stageGitCredential(ctx, runtimeExec, sess); err != nil {
		// The runtime stays running: the operator sees why git would fail
		// and can fix the grant or the profile without a restart.
		return nil, err
	}
	// The git identity (ADR-0021) goes in next, before anything clones or
	// commits. Without it the agent asks whom to commit as, as it did
	// before, so a failure is logged and does not stop the start.
	if err := s.applyGitIdentity(ctx, runtimeExec, sess, policy); err != nil {
		s.log.Warn("git identity not written", "sandbox", sess.Name, "error", err)
	}
	// The setup's home entries are linked next, before an agent reads its
	// home; a sandbox without them works as before, so a failure is logged.
	if err := s.applySetupHome(ctx, runtimeExec, sess, policy); err != nil {
		s.log.Warn("setup home links not written", "sandbox", sess.Name, "error", err)
	}
	// With the credential in place, bring the repositories into the
	// workspace before any agent sees it (ADR-0015 Decision 1); a private
	// clone finds its token through the staged file.
	s.initWorkspaceRepos(ctx, sess, ref, policy, proxyEnv)
	// The result says whether the signing keys arrived (ADR-0035 D6), so
	// that create, up and start can tell the operator.
	if opts.NoAgent {
		// The environment is editor-ready; the agent stays where it was.
		return s.infoWithSigning(ctx, sess)
	}
	if err := s.startAgentLocked(ctx, sess, binding, ad, ref, policy, launchRequest{Profile: opts.AuthProfile, ByRotation: opts.ByRotation}); err != nil {
		// The runtime stays running: an environment without its agent is a
		// normal editor-only state, and the caller sees why the agent did
		// not come up.
		return nil, err
	}
	return s.infoWithSigning(ctx, sess)
}

// stopAfterFailedEnable tears the runtime down after access could not be
// enabled. The container is kept (not destroyed) so its logs stay available;
// the next start replaces it.
func (s *Service) stopAfterFailedEnable(ctx context.Context, sess *store.Sandbox, run *store.Run, ref backend.RuntimeRef) {
	if s.access != nil {
		// Enable already tears its own relay down; this also withdraws any
		// grants published for the sandbox before the failure.
		_ = s.access.Disable(ctx, sess.ID)
	}
	if err := s.backend.Stop(ctx, ref, backend.StopMode{GracePeriod: 5 * time.Second}); err != nil && ops.CategoryOf(err) != ops.CategoryNotFound {
		_ = s.backend.Stop(ctx, ref, backend.StopMode{Force: true})
	}
	stopped := s.now()
	run.StoppedAt = &stopped
	run.UncleanStop = true
	_ = s.store.UpdateRun(ctx, run)
	_ = s.transitionRuntime(context.WithoutCancel(ctx), sess, EvFail, nil)
}

// launchRequest is what a caller asks of one agent launch: the explicit
// auth profile, and the prompt a resumed conversation continues with.
type launchRequest struct {
	Profile string
	// ContinuePrompt is dropped when the launch resumes another
	// conversation than ContinueConversation, if that is set.
	ContinuePrompt       string
	ContinueConversation string
	// ByRotation marks a launch account rotation asked for; the binding it
	// records is auth.SourceRotation (soft), not the operator's override.
	ByRotation bool
}

// startAgentLocked starts a new conversation or resumes the recorded one. It
// never falls back from a failed resume to a fresh conversation.
func (s *Service) startAgentLocked(ctx context.Context, sess *store.Sandbox, binding *store.AgentBinding, ad agent.Adapter, ref backend.RuntimeRef, policy Policy, req launchRequest) error {
	exec := s.backend.Executor(ref)
	caps, err := ad.Probe(ctx, exec)
	if err != nil {
		_ = s.transitionAgent(context.WithoutCancel(ctx), binding, EvFail, nil)
		return err
	}
	binding.Version = caps.Version
	spec := agent.Spec{SandboxID: sess.ID, Workspace: policy.Workspace, Home: policy.Home, Env: policy.Env,
		TrustPaths: trustPaths(policy),
		Options: map[string]string{
			// Adapters derive the native conversation ID from the sandbox
			// UUID; the generation is what makes a fresh conversation differ
			// from the one it replaces (T2 finding #75).
			"conversation_generation": strconv.Itoa(generationOf(binding)),
		}}
	if policy.Model != "" {
		spec.Options["model"] = policy.Model
	}
	spec.GitNote = s.agentGitNote(ctx, exec, sess, policy)
	// An earlier launch may have ended with Smith not looking: a runtime
	// that died, a daemon that was down (T-0034). The home keeps what its
	// agent wrote, so the ID is collected now, before the task and the
	// choice between a resume and a start look at it.
	settled := s.settleConversation(ctx, exec, binding, ad, spec)
	if binding.NativeSessionID != "" {
		// An agent that ended by itself was never stopped, which is where
		// its last report is settled. A launch that gave the recorded
		// conversation up wants a new one whatever the agent reported.
		settled = s.settleReport(ctx, exec, binding, ad, spec) || settled
	}
	if settled {
		if err := s.store.UpsertAgentBinding(ctx, binding); err != nil {
			return err
		}
	}
	// A sandbox behind smith-egress reports its turns and statusline to
	// smithd's event endpoint (ADR-0026 D5, D7); without the proxy there is
	// no way to reach it.
	if s.egress != nil && policy.Network == backend.NetworkRestrictedEgress && policy.Home != "" {
		spec.EventsCommand = eventHelperPath(policy.Home)
		// The helper goes in before the snapshot names it; without it the
		// launch has no event hooks rather than hooks that fail each turn.
		if err := writeEventHelper(ctx, exec, policy.User, policy.Home); err != nil {
			s.log.Warn("cannot write the event helper; the agent runs without event hooks", "sandbox", sess.Name, "error", err)
			spec.EventsCommand = ""
		}
	}
	// The same proxy carries the agent's metrics to smithd (D6), unless the
	// operator set up an export of their own.
	if s.egress != nil && policy.Network == backend.NetworkRestrictedEgress {
		if ownTelemetry(spec.Env) {
			s.log.Warn("the sandbox's environment has its own telemetry settings; smithd records no usage history for it", "sandbox", sess.Name)
		} else {
			spec.Telemetry = telemetryEnv(sess.ID)
		}
	}
	// Adapters that consume Smith-managed credentials get their binding
	// resolved and authorized here, before any secret is read; the
	// credential rides in spec.Auth and the settings snapshot in files.
	files := map[string]string{}
	if err := writeEnvironmentRule(ctx, exec, ad, policy.User, spec); err != nil {
		_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentRunning))
		return err
	}
	// The agent setup goes first: its permission mode is part of the
	// settings snapshot the auth step builds, and its secrets ride in the
	// launch environment next to the credential.
	if err := s.prepareSetupLaunch(ctx, exec, sess, ad, policy, &spec); err != nil {
		_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentRunning))
		return err
	}
	prep, err := s.prepareAuthLaunch(ctx, exec, sess, ad, policy, &spec, files, req.Profile, "primary")
	if err == nil && prep != nil && req.ByRotation && prep.binding != nil {
		prep.binding.Source = auth.SourceRotation
	}
	if err != nil {
		_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentRunning))
		return err
	}
	// An adapter whose CLI would stop at its own first-run flow gets a
	// configuration directory that already looks set up (#78). This runs
	// before the command is built so a fresh sandbox starts the agent
	// instead of a chooser.
	if err := s.seedFirstRun(ctx, exec, ad, policy.User, spec); err != nil {
		_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentRunning))
		return err
	}
	// The operator's statusline, which the helper runs in turn. A failure
	// costs only that statusline, never the agent.
	if prep != nil && spec.EventsCommand != "" {
		if err := writeStatuslineInner(ctx, exec, policy.User, policy.Home, prep.statusline); err != nil {
			s.log.Warn("cannot write the operator's statusline for the event helper", "sandbox", sess.Name, "error", err)
		}
	}
	// A claude.ai login goes in as files after the first-run seed, which it
	// extends with the account block (ADR-0026 D4). Any other managed
	// credential takes a login left by an earlier launch out again.
	if prep != nil && prep.login {
		if err := s.prepareLaunchLogin(ctx, exec, ad, policy.User, spec, prep); err != nil {
			_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentRunning))
			s.failAuthLaunch(ctx, prep, err)
			return err
		}
	} else if lc, ok := ad.(agent.LoginConsumer); ok && prep != nil {
		credPath, configPath := lc.LoginFiles(spec)
		if err := clearLoginFiles(ctx, exec, policy.User, credPath, configPath); err != nil {
			s.log.Warn("cannot take an earlier login out of the sandbox", "sandbox", sess.Name, "error", err)
		}
	}
	// A Codex login goes in as the one file the adapter names, verbatim;
	// the agent refreshes it there (ADR-0032 D3, D4). Another managed
	// credential takes a login left by an earlier launch out again, so the
	// agent does not read a login the sandbox no longer uses.
	if fc, ok := ad.(agent.CredentialFileConsumer); ok && prep != nil {
		target := fc.CredentialFile(spec)
		if prep.credFile {
			if err := writePrivateSandboxFile(ctx, exec, policy.User, target, spec.Auth.Secret.Bytes()); err != nil {
				_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentRunning))
				s.failAuthLaunch(ctx, prep, err)
				return err
			}
		} else if err := removeSandboxFile(ctx, exec, policy.User, target); err != nil {
			s.log.Warn("cannot take an earlier login out of the sandbox", "sandbox", sess.Name, "error", err)
		}
	}
	// The helper that brings the agent back in a sandbox shell is a
	// convenience, so a failure to write it must not stop the launch.
	_ = writeAgentHelper(ctx, exec, policy.User, policy.Home)
	// A CLI that looks for a launcher of its own in the home gets one that
	// behaves (T-0028); like the helper, a failure must not stop the launch.
	if hl, ok := ad.(agent.HomeLauncher); ok && policy.Home != "" {
		if err := writeHomeLauncher(ctx, exec, policy.User, hl.HomeLauncher(spec)); err != nil {
			s.log.Warn("cannot write the agent's launcher into the sandbox home", "sandbox", sess.Name, "error", err)
		}
	}
	// The task is handed over exactly once per conversation: at its first
	// launch, as a file outside every repository plus the adapter's initial
	// prompt (ADR-0015 Decision 3). A resume continues the conversation the
	// task already went to.
	if binding.NativeSessionID == "" && sess.Task != "" {
		p := taskFilePath(policy.Home)
		if err := writeTaskFile(ctx, exec, policy.User, p, sess.Task); err != nil {
			_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentRunning))
			return ops.Coerce(err).WithRemediation("the task could not be written into the sandbox home; check the runtime and retry")
		}
		spec.Task, spec.TaskPath = sess.Task, p
	}
	// Every Smith write above is done; close the configuration root and
	// repair modes left by older launches (finding #91). A failure must not
	// stop the launch: the files are the sandbox user's own either way.
	configRoot := ""
	if cc, ok := ad.(agent.ConfigConsumer); ok {
		configRoot = cc.ConfigRoot(spec)
	}
	_ = tightenSandboxModes(ctx, exec, policy.User, policy.Home, configRoot)
	var cmd backend.Command
	resume := binding.NativeSessionID != ""
	if resume {
		nref := agent.NativeSessionRef{ID: binding.NativeSessionID, Source: binding.NativeSource}
		err := ad.ValidateState(ctx, exec, spec, nref)
		switch {
		case err == nil:
			binding.ConversationSeen = true
		case neverSaved(binding, err):
			// The agent never got a message, so its conversation has an ID
			// but no state: start it now under the same ID, there is
			// nothing to lose (finding #93, operator decision 2026-10-20).
			// A conversation that once had state is never replaced here.
			s.log.Info("conversation never saved; starting it fresh", "sandbox", sess.Name, "conversation", nref.ID)
			resume = false
		default:
			_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentRunning))
			return ops.Coerce(err)
		}
	}
	// The start model has to agree with the route of a gateway profile
	// (T-0024). A resumed conversation keeps its model and gets no --model,
	// so the record of its first launch stands; a start, fresh or of a
	// conversation that was never saved, is routed now that the profile is
	// resolved and the start is certain. So is the resume of a conversation
	// without an answered turn, which has no model to keep.
	start := RecordedStartModel(binding)
	spec.Unanswered = resume && spec.Options["model"] != "" && s.unanswered(ctx, exec, binding, ad, spec)
	if !resume || spec.Unanswered {
		if start, err = s.routeStartModel(sess, ad, &spec, policy); err != nil {
			_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentRunning))
			s.failAuthLaunch(ctx, prep, err)
			return err
		}
	}
	if resume {
		nref := agent.NativeSessionRef{ID: binding.NativeSessionID, Source: binding.NativeSource}
		if req.ContinueConversation == "" || req.ContinueConversation == nref.ID {
			spec.ContinuePrompt = req.ContinuePrompt
		}
		cmd, err = ad.ResumeCommand(spec, nref)
		if err != nil {
			_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentRunning))
			return err
		}
	} else {
		var nref agent.NativeSessionRef
		cmd, nref, err = ad.StartCommand(spec)
		if err != nil {
			_ = s.transitionAgent(ctx, binding, EvFail, ptr(AgentRunning))
			return err
		}
		if nref.ID != "" {
			binding.NativeSessionID = nref.ID
			binding.NativeSource = nref.Source
		}
	}
	// An adapter that cannot choose the conversation ID finds it after the
	// launch, among what the agent wrote since. The launch time it needs is
	// read from the sandbox right before the launch and stays on record
	// until the ID is known, because the agent may write nothing before its
	// first turn.
	pending := PendingConversation{}
	if binding.NativeSessionID == "" {
		pending.Since = s.launchClock(ctx, exec, policy.User, cmd.Env)
		spec.Options["started_at"] = pending.Since
	}
	if cmd.User == "" {
		cmd.User = policy.User
	}
	if cmd.Cwd == "" {
		cmd.Cwd = policy.Workspace
	}
	// The supervisor launcher of the headless profile has no staged launch
	// document: whatever is in the command environment goes into the
	// exec's Config.Env, which anyone who reaches the Docker API can read.
	// A managed credential is refused there by prepareAuthLaunch; a setup
	// secret or the gateway bearer (composed into the environment by the
	// adapter, Codex among them) must be refused for the same reason,
	// whatever the adapter.
	if err := refuseSecretsWithoutStaging(s.launcherFor(policy) == s.launcher, &spec); err != nil {
		return err
	}
	if err := s.transitionAgent(ctx, binding, EvStart, ptr(AgentRunning)); err != nil {
		return err
	}
	// The attempt is on record before the process exists: a daemon that
	// dies between the launch and the handle write otherwise leaves a
	// running agent nothing tracks, and the next resume starts a second
	// one on the same conversation. Reconcile uses this to find the pane.
	notes := LaunchNotes{}
	if prep != nil {
		notes.Managed = prep.managedNotes
	}
	attempt, _ := json.Marshal(pending.record(notes.record(start.record(map[string]any{"launch_attempt": s.now(), "argv": cmd.Argv, "cwd": cmd.Cwd}))))
	binding.LaunchConfig = attempt
	// What the previous process said about its conversation ends with it.
	s.forgetReports(sess.ID)
	if err := s.store.UpsertAgentBinding(ctx, binding); err != nil {
		return err
	}
	handle, err := s.launcherFor(policy).Launch(ctx, exec, LaunchSpec{Name: "primary", SandboxID: sess.ID, Command: cmd, Files: files})
	if err != nil {
		_ = s.transitionAgent(context.WithoutCancel(ctx), binding, EvFail, nil)
		s.failAuthLaunch(ctx, prep, err)
		return err
	}
	s.recordAuthLaunch(ctx, sess, prep, binding.NativeSessionID)
	if spec.Task != "" {
		handed := s.now()
		if err := s.store.MarkSandboxTaskHanded(ctx, sess.ID, handed); err == nil {
			sess.TaskHandedAt = &handed
		}
		s.log.Info("task handed to the agent", "sandbox", sess.Name, "bytes", len(spec.Task), "path", spec.TaskPath)
	}
	// The process exists now; record its handle before anything else can
	// fail, otherwise a failed ID collection would leave a running agent
	// nobody tracks and the next resume would start a second one.
	launch, _ := json.Marshal(pending.record(notes.record(start.record(map[string]any{"handle": handle, "argv": cmd.Argv, "cwd": cmd.Cwd}))))
	binding.LaunchConfig = launch
	if err := s.store.UpsertAgentBinding(ctx, binding); err != nil {
		return err
	}
	if handle.PaneID != "" {
		tb := &store.TerminalBinding{SandboxID: sess.ID, Provider: handle.Provider, ServerName: "default", PaneID: handle.PaneID, PaneTitle: handle.Name, Version: handle.ProviderVersion, UpdatedAt: s.now()}
		if err := s.store.UpsertTerminalBinding(ctx, tb); err != nil {
			return err
		}
	}
	if binding.NativeSessionID == "" {
		nref, err := ad.CollectSandboxRef(ctx, exec, spec)
		switch {
		case err == nil && nref.ID != "":
			binding.NativeSessionID = nref.ID
			binding.NativeSource = nref.Source
			clearPendingConversation(binding)
		case ops.CodeOf(err) == agent.CodeConversationPending:
			// The agent runs and has written no conversation yet. That is
			// a healthy start: the mark stays in the launch config and the
			// ID is collected once the agent has had its first turn.
			s.log.Info("the agent has not recorded its conversation yet; the id is collected later", "sandbox", sess.Name, "launched", pending.Since)
		default:
			_ = s.transitionAgent(context.WithoutCancel(ctx), binding, EvFail, nil)
			if err == nil {
				err = ops.New(ops.CategoryBackend, "adapter did not report a native conversation ID")
			}
			return ops.Coerce(err).WithRemediation("the agent process was started but its conversation cannot be tracked; stop the agent and retry")
		}
	}
	return s.transitionAgent(ctx, binding, EvStarted, ptr(AgentRunning))
}

func (s *Service) handle(binding *store.AgentBinding) (AgentHandle, bool) {
	var launch struct {
		Handle AgentHandle `json:"handle"`
	}
	if err := json.Unmarshal(binding.LaunchConfig, &launch); err != nil || launch.Handle.Name == "" {
		return AgentHandle{}, false
	}
	return launch.Handle, true
}

// noteConversationSeen records, while the runtime still runs, that the
// agent's conversation has saved state, so that a later resume never takes
// a lost conversation for one that never got a message (finding #93). The
// caller persists the binding.
func (s *Service) noteConversationSeen(ctx context.Context, exec backend.Executor, binding *store.AgentBinding, ad agent.Adapter, spec agent.Spec) {
	if binding.ConversationSeen || binding.NativeSessionID == "" {
		return
	}
	spec.Options = map[string]string{"conversation_generation": strconv.Itoa(generationOf(binding))}
	if ad.ValidateState(ctx, exec, spec, agent.NativeSessionRef{ID: binding.NativeSessionID, Source: binding.NativeSource}) == nil {
		binding.ConversationSeen = true
	}
}

// unanswered reports whether the recorded conversation has no answer whose
// model its resume would continue on. A check that fails leaves the resume
// as it is for any other conversation.
func (s *Service) unanswered(ctx context.Context, exec backend.Executor, binding *store.AgentBinding, ad agent.Adapter, spec agent.Spec) bool {
	checker, ok := ad.(agent.AnswerChecker)
	if !ok {
		return false
	}
	answered, err := checker.HasAnswer(ctx, exec, spec, agent.NativeSessionRef{ID: binding.NativeSessionID, Source: binding.NativeSource})
	if err != nil {
		s.log.Warn("cannot tell whether the conversation has an answer; it resumes without the start model", "sandbox", binding.SandboxID, "error", err)
		return false
	}
	return !answered
}

// neverSaved reports whether a failed state check means a conversation
// that never had state: it is missing, not damaged, and was never seen.
func neverSaved(binding *store.AgentBinding, err error) bool {
	return !binding.ConversationSeen && ops.CodeOf(err) == agent.CodeStateMissing
}

// Resume attaches to a running sandbox, unpauses a paused one or starts a
// stopped one with native resume.
func (s *Service) Resume(ctx context.Context, oc OpContext, name string) (*SandboxInfo, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	var info SandboxInfo
	err = s.run(ctx, oc, "resume", sess.ID, map[string]any{"name": name}, &info, func(ctx context.Context, op *store.Operation) (any, error) {
		sess, err := s.store.GetSandbox(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		switch RuntimeState(sess.ObservedRuntimeState) {
		case RuntimeRunning:
			return s.info(ctx, sess)
		case RuntimePaused:
			pauser, err := s.pauser("unpause runtimes")
			if err != nil {
				return nil, err
			}
			ref, err := s.recordedRuntime(ctx, sess, "paused")
			if err != nil {
				return nil, err
			}
			if err := pauser.Unpause(ctx, ref); err != nil {
				return nil, err
			}
			if err := s.transitionRuntime(ctx, sess, EvUnpause, ptr(RuntimeRunning)); err != nil {
				return nil, err
			}
			return s.info(ctx, sess)
		default:
			return s.startLocked(ctx, sess, StartOptions{})
		}
	})
	if err != nil {
		return nil, err
	}
	return &info, nil
}
