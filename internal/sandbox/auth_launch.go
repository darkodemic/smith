package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sessioninit"
	"github.com/darkodemic/smith/internal/store"
)

// Execution phases (pre-v1 auth handover 13.3).
const (
	ExecPrepared    = "PREPARED"
	ExecStoppingOld = "STOPPING_OLD"
	ExecOldStopped  = "OLD_STOPPED"
	ExecStartingNew = "STARTING_NEW"
	ExecActive      = "ACTIVE"
	ExecFailed      = "FAILED"
	ExecEnded       = "ENDED"
	// ExecRecoveryRequired marks a launch a daemon restart interrupted while
	// an agent process is running that cannot be attributed to it.
	ExecRecoveryRequired = "RECOVERY_REQUIRED"
)

// AuthInfo is the auth part of a sandbox view: the configured binding and
// the latest execution, never the credential.
type AuthInfo struct {
	Status         string                `json:"status"`
	ProfileAlias   string                `json:"profile_alias,omitempty"`
	ProfileID      string                `json:"profile_id,omitempty"`
	Kind           string                `json:"kind,omitempty"`
	Source         string                `json:"source,omitempty"`
	PolicyRevision int                   `json:"policy_revision,omitempty"`
	Gateway        string                `json:"gateway,omitempty"`
	Execution      *store.AgentExecution `json:"execution,omitempty"`
	// Limit is set while the agent is stopped at a usage limit
	// (ADR-0026 D7).
	Limit *store.SandboxLimit `json:"limit,omitempty"`
}

// Auth statuses for AuthInfo.Status.
const (
	AuthStatusUnmanaged    = "unmanaged"
	AuthStatusUnconfigured = "auth-unconfigured"
	AuthStatusBound        = "bound"
)

// authPrep is what prepareAuthLaunch hands to the launch and to the record
// step afterwards.
type authPrep struct {
	binding   *auth.Binding
	execution *store.AgentExecution
	digest    string
	// managedNotes are the managed files of the image whose presence the
	// adapter wants noted (agent.ManagedGuard), path to note.
	managedNotes map[string]string
	// login is set when the profile holds a claude.ai login, which the
	// launch writes as files instead of an environment credential.
	login bool
	// credFile is set when the profile's credential is a document the
	// launch writes as one file in the sandbox home (a Codex login,
	// agent.CredentialFileConsumer).
	credFile bool
	// statusline is the statusline command the event helper runs in turn
	// (agent.EventReporter); empty without one.
	statusline string
}

// prepareAuthLaunch resolves and authorizes the credential for adapters that
// consume one, checks the environment and settings files for conflicts,
// stages the settings snapshot and only then reads the secret. Adapters
// without agent.AuthConsumer return nil and are launched unchanged (C48).
func (s *Service) prepareAuthLaunch(ctx context.Context, exec backend.Executor, sess *store.Sandbox, ad agent.Adapter, policy Policy, spec *agent.Spec, files map[string]string, explicit, launchName string) (*authPrep, error) {
	consumer, ok := ad.(agent.AuthConsumer)
	if !ok {
		return nil, nil
	}
	if s.auth == nil || s.projects == nil {
		return nil, ops.New(ops.CategoryPrecondition, "auth profiles are not configured in this daemon").WithCode(auth.CodeProfileRequired).
			WithRemediation("start smithd with an auth secret store (auth.secret_store) and register profiles with `smith auth add`")
	}
	// A managed credential only ever reaches the agent through a staged
	// launch document: root-owned, readable by the sandbox user's group but
	// never replaceable by it (0640 root:dev), kept while the agent is meant
	// to run so that a relaunch from any shell reads the same environment,
	// and removed when the agent is stopped (T2 #82). The headless launcher
	// has no staging: it would hand the
	// environment to `docker exec`, putting the plaintext secret into the
	// exec's Config.Env, where anyone who can reach the Docker API reads it.
	// The refusal belongs to consuming a credential at all, not to any one
	// adapter capability, so an adapter that consumes credentials without a
	// settings snapshot is refused here too.
	if s.launcherFor(policy) == s.launcher {
		return nil, ops.New(ops.CategoryPrecondition, "managed "+ad.Name()+" launches need the interactive profile; a credential is staged as a file and never passed through the container environment").
			WithCode(auth.CodeConfigConflict).
			WithRemediation("create the sandbox with the interactive profile, or launch " + ad.Name() + " without a managed auth profile")
	}
	if conflicts := consumer.EnvConflicts(spec.Env); len(conflicts) > 0 {
		return nil, ops.Newf(ops.CategoryPolicy, "sandbox environment sets %s, which the managed launch controls", strings.Join(conflicts, ", ")).
			WithCode(auth.CodeConfigConflict).WithRemediation("remove the variable from the sandbox; credentials and routing come from the auth profile")
	}
	binding, err := s.resolveBinding(ctx, sess, ad.Name(), explicit, false)
	if err != nil {
		return nil, err
	}
	// A claude.ai login travels as files the adapter names (ADR-0026 D4).
	login := binding.Profile.Credential == auth.CredentialLogin
	if _, ok := ad.(agent.LoginConsumer); login && !ok {
		return nil, ops.Newf(ops.CategoryUnsupported, "profile %s holds a claude.ai login, which %s cannot take", binding.Profile.Alias, ad.Name()).
			WithCode(auth.CodeProviderUnsupp).WithRemediation("bind a profile of a type the agent supports")
	}
	// A Codex login travels as one file the adapter names (ADR-0032 D3).
	credFile := binding.Profile.Credential == auth.CredentialCodexLogin
	if _, ok := ad.(agent.CredentialFileConsumer); credFile && !ok {
		return nil, ops.Newf(ops.CategoryUnsupported, "profile %s holds a Codex login, which %s cannot take", binding.Profile.Alias, ad.Name()).
			WithCode(auth.CodeProviderUnsupp).WithRemediation("bind a profile of a type the agent supports")
	}
	// The snapshot pins the approved routing, so the adapter needs the kind
	// and base URL of the selected profile before it is built. The secret
	// itself is read afterwards, only once authorization has succeeded.
	la := &agent.LaunchAuth{ProfileAlias: binding.Profile.Alias, Kind: binding.Kind(), Credential: binding.Profile.Credential}
	if binding.Route != nil {
		la.BaseURL = binding.Route.BaseURL
		la.Models = binding.Route.Models
		la.DisableExperimentalBetas = binding.Route.DisableExperimentalBetas
	}
	spec.Auth = la
	// Settings-aware protection: read the candidate files as the sandbox
	// user, refuse auth or routing keys, stage a snapshot the agent cannot
	// modify. Only the terminal launcher can stage files.
	digest, statusline := "", ""
	if guard, ok := ad.(agent.SettingsGuard); ok {
		snap, err := s.settingsSnapshot(ctx, exec, policy, guard, *spec)
		if err != nil {
			return nil, err
		}
		snapshot, dg := snap.doc, snap.digest
		statusline = snap.statusline
		if spec.Telemetry != nil && (snap.ownTelemetry || (spec.Setup != nil && ownTelemetry(spec.Setup.Secrets))) {
			s.log.Warn("the agent's settings or setup secrets export telemetry of their own; smithd records no usage history for this sandbox", "sandbox", sess.Name)
			spec.Telemetry = nil
		}
		files["settings.json"] = snapshot
		spec.SettingsSnapshot = sessioninit.StagedFilePath(launchName, "settings.json")
		digest = dg
	}
	// The image's managed layer stands above the snapshot, so a key in it
	// that fights the pins would win silently; the launch fails closed
	// instead, with the file and the key (T-0026).
	var managedNotes map[string]string
	if mg, ok := ad.(agent.ManagedGuard); ok {
		notes, err := s.checkManagedSettings(ctx, exec, sess, policy, mg, *spec)
		if err != nil {
			return nil, err
		}
		managedNotes = notes
	}
	// Authorization is done; only now the secret is read, for exactly the
	// generation the profile records. A login is written later, under its
	// lock, by prepareLaunchLogin.
	profile := binding.Profile
	if !login {
		secret, err := s.auth.Secrets().Resolve(ctx, profile.SecretRef, profile.SecretGeneration)
		if err != nil {
			spec.Auth = nil
			return nil, ops.Wrap(ops.CategoryPrecondition, err, "credential of profile "+profile.Alias+" is not available").WithCode(auth.CodeSecretUnavailable).
				WithRemediation("import the credential again with `smith auth import " + profile.Alias + "`")
		}
		la.Secret = secret
	}
	now := s.now()
	exe := &store.AgentExecution{ID: s.newID(), SandboxID: sess.ID, ProfileID: profile.ID, ProfileRevision: profile.MetadataRevision,
		SecretGeneration: profile.SecretGeneration, Phase: ExecPrepared, CreatedAt: now, UpdatedAt: now}
	if err := s.store.CreateAgentExecution(ctx, exe); err != nil {
		return nil, err
	}
	return &authPrep{binding: binding, execution: exe, digest: digest, login: login, credFile: credFile, statusline: statusline, managedNotes: managedNotes}, nil
}

// resolveBinding runs the resolver for a sandbox's agent with the trusted
// project, its grants, the approved repo request, the existing sandbox
// binding (ignored with resetDefault) and the global default.
func (s *Service) resolveBinding(ctx context.Context, sess *store.Sandbox, agentName, explicit string, resetDefault bool) (*auth.Binding, error) {
	if s.auth == nil || s.projects == nil {
		return nil, ops.New(ops.CategoryPrecondition, "auth profiles are not configured in this daemon").WithCode(auth.CodeProfileRequired)
	}
	var proj *store.Project
	if sess.ProjectID != "" {
		p, err := s.store.GetProject(ctx, sess.ProjectID)
		if err != nil && ops.CategoryOf(err) != ops.CategoryNotFound {
			return nil, err
		}
		proj = p
	}
	grants, repo, def, err := s.projects.ResolveInputs(ctx, proj, agentName)
	if err != nil {
		return nil, err
	}
	var existing *store.SandboxAuthBinding
	if b, err := s.store.GetSandboxAuthBinding(ctx, sess.ID); err == nil {
		existing = b
	} else if ops.CategoryOf(err) != ops.CategoryNotFound {
		return nil, err
	}
	binding, _, err := s.auth.Resolve(ctx, auth.ResolveInput{Agent: agentName, Explicit: explicit, ResetDefault: resetDefault, Sandbox: existing, Project: proj, Grants: grants, Repo: repo, GlobalDefault: def})
	return binding, err
}

// reconcileExecutions settles executions a restart left between phases. A
// running agent cannot be proven to be the new launch, so the record is
// marked recovery-required and nothing is started or stopped; without a
// running agent the launch failed.
func (s *Service) reconcileExecutions(ctx context.Context, sandboxID string, observed AgentState) {
	open, err := s.store.OpenExecutions(ctx)
	if err != nil {
		return
	}
	now := s.now()
	for _, e := range open {
		if e.SandboxID != sandboxID {
			continue
		}
		e.UpdatedAt = now
		if observed == AgentRunning {
			e.Phase = ExecRecoveryRequired
			e.AuthEvidence = "daemon restarted during phase " + e.Phase + "; a running agent was found but cannot be attributed to this launch"
		} else {
			e.Phase = ExecFailed
			e.AuthEvidence = "daemon restarted during the launch; the agent is not running"
			e.EndedAt = &now
		}
		_ = s.store.UpdateAgentExecution(ctx, e)
	}
}

// settingsSnapshot reads the settings files, refuses conflicts and merges
// the rest into the snapshot document. The digest identifies the snapshot.
// snapshotResult is a built settings snapshot: the document, its digest,
// the statusline it replaced for the event helper, and whether the
// settings files carry a telemetry export of their own.
type snapshotResult struct {
	doc, digest, statusline string
	ownTelemetry            bool
}

func (s *Service) settingsSnapshot(ctx context.Context, exec backend.Executor, policy Policy, guard agent.SettingsGuard, spec agent.Spec) (snapshotResult, error) {
	var docs []map[string]any
	var problems []string
	own := false
	for _, path := range guard.SettingsFiles(spec) {
		res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/cat", path}, User: policy.User, Timeout: 15 * time.Second})
		if err != nil {
			return snapshotResult{}, ops.Wrap(ops.CategoryBackend, err, "cannot read "+path)
		}
		if res.ExitCode != 0 {
			continue // absent file
		}
		var doc map[string]any
		if err := json.Unmarshal(res.Stdout, &doc); err != nil {
			problems = append(problems, path+": not a JSON object")
			continue
		}
		for _, k := range guard.SettingsConflicts(doc) {
			problems = append(problems, path+": "+k)
		}
		// An export of the operator's own (D6) counts only from the files
		// outside the workspace: Claude Code ignores the exporter variables
		// in a repository's settings.
		if env, _ := doc["env"].(map[string]any); env != nil && !strings.HasPrefix(path, strings.TrimSuffix(spec.Workspace, "/")+"/") {
			own = own || ownTelemetry(env)
		}
		docs = append(docs, doc)
	}
	if len(problems) > 0 {
		return snapshotResult{}, ops.New(ops.CategoryPolicy, "settings would override the managed credential or routing: "+strings.Join(problems, "; ")).
			WithCode(auth.CodeConfigConflict).WithRemediation("remove auth, routing, helper and proxy keys from the listed settings files; the auth profile provides them")
	}
	merged := guard.MergeSettings(docs)
	if merged == nil {
		merged = map[string]any{}
	}
	// Pins win over every native source (spike 10): helpers disabled, the
	// approved base URL and the sandbox's launch overrides.
	for k, v := range guard.SnapshotPins(spec) {
		if k == "env" {
			envPins, _ := v.(map[string]any)
			existing, _ := merged["env"].(map[string]any)
			if existing == nil {
				existing = map[string]any{}
			}
			for ek, ev := range envPins {
				existing[ek] = ev
			}
			merged["env"] = existing
			continue
		}
		merged[k] = v
	}
	// The hooks and the statusline that report to smithd (ADR-0026 D5, D7).
	inner := ""
	if er, ok := guard.(agent.EventReporter); ok && spec.EventsCommand != "" {
		inner = er.EventSettings(spec, merged)
	}
	out, err := json.Marshal(merged)
	if err != nil {
		return snapshotResult{}, ops.Wrap(ops.CategoryInternal, err, "settings snapshot is not serializable")
	}
	sum := sha256.Sum256(out)
	return snapshotResult{doc: string(out), digest: "sha256:" + hex.EncodeToString(sum[:]), statusline: inner, ownTelemetry: own}, nil
}

// listJSONScript prints the *.json files of the directory $1 one per line,
// in the alphabetical order the CLI merges them; nothing when the directory
// is absent.
const listJSONScript = `d="$1"; [ -d "$d" ] || exit 0; for f in "$d"/*.json; do [ -e "$f" ] && printf '%s\n' "$f"; done; exit 0`

// checkManagedSettings reads the managed configuration the CLI applies
// above every other source (agent.ManagedGuard, T-0026): the main file and
// the drop-ins, as the sandbox user, the way settingsSnapshot reads the
// settings files. A document with a conflicting key refuses the launch; the
// documents are never merged into the snapshot. Files whose presence the
// adapter wants noted are returned with their notes.
func (s *Service) checkManagedSettings(ctx context.Context, exec backend.Executor, sess *store.Sandbox, policy Policy, mg agent.ManagedGuard, spec agent.Spec) (map[string]string, error) {
	ms := mg.ManagedSettings(spec)
	var paths []string
	if ms.File != "" {
		paths = append(paths, ms.File)
	}
	if ms.DropInDir != "" {
		res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", listJSONScript, "sh", ms.DropInDir}, User: policy.User, Timeout: 15 * time.Second})
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot list "+ms.DropInDir)
		}
		if res.ExitCode == 0 {
			for _, line := range strings.Split(string(res.Stdout), "\n") {
				if line = strings.TrimSpace(line); line != "" {
					paths = append(paths, line)
				}
			}
		}
	}
	var problems []string
	for _, p := range paths {
		res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/cat", p}, User: policy.User, Timeout: 15 * time.Second})
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read "+p)
		}
		if res.ExitCode != 0 {
			continue // absent file
		}
		var doc map[string]any
		if err := json.Unmarshal(res.Stdout, &doc); err != nil {
			problems = append(problems, p+": not a JSON object")
			continue
		}
		for _, k := range mg.ManagedConflicts(spec, doc) {
			problems = append(problems, p+": "+k)
		}
	}
	if len(problems) > 0 {
		return nil, ops.New(ops.CategoryPolicy, "the image's managed settings would override the managed launch: "+strings.Join(problems, "; ")).
			WithCode(auth.CodeConfigConflict).
			WithRemediation("the image's managed settings are Smith's own; rebuild the image from the repository, or remove the drop-in")
	}
	var notes map[string]string
	for p, note := range ms.Noted {
		res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", `[ -e "$1" ]`, "sh", p}, User: policy.User, Timeout: 15 * time.Second})
		if err != nil || res.ExitCode != 0 {
			continue
		}
		if notes == nil {
			notes = map[string]string{}
		}
		notes[p] = note
		s.log.Warn("the image carries a managed file worth knowing about", "sandbox", sess.Name, "file", p, "note", note)
	}
	return notes, nil
}

// recordAuthLaunch stores the binding and marks the execution active.
func (s *Service) recordAuthLaunch(ctx context.Context, sess *store.Sandbox, prep *authPrep, nativeID string) {
	if prep == nil {
		return
	}
	now := s.now()
	b := &store.SandboxAuthBinding{SandboxID: sess.ID, ProfileID: prep.binding.Profile.ID, Source: prep.binding.Source,
		PolicyRevision: prep.binding.PolicyRevision, ConfigDigest: prep.digest, UpdatedAt: now}
	if existing, err := s.store.GetAgentBinding(ctx, sess.ID); err == nil {
		b.Agent = existing.Adapter
	}
	_ = s.store.PutSandboxAuthBinding(ctx, b)
	// A login refresh that landed between the prepared execution and this
	// point moved the row's generation; the in-memory copy must not write
	// the old number back over it.
	if cur, err := s.store.GetAgentExecution(ctx, prep.execution.ID); err == nil && cur != nil {
		prep.execution.SecretGeneration = cur.SecretGeneration
	}
	prep.execution.Phase = ExecActive
	prep.execution.NativeID = nativeID
	prep.execution.StartedAt = &now
	prep.execution.UpdatedAt = now
	_ = s.store.UpdateAgentExecution(ctx, prep.execution)
	// A usage limit was the previous agent's: the new one has not hit one
	// (ADR-0026 D7, D8).
	_ = s.store.DeleteSandboxLimit(ctx, sess.ID)
}

// failAuthLaunch marks the execution failed after a launch error.
func (s *Service) failAuthLaunch(ctx context.Context, prep *authPrep, cause error) {
	if prep == nil {
		return
	}
	now := s.now()
	prep.execution.Phase = ExecFailed
	prep.execution.AuthEvidence = "launch failed: " + ops.Coerce(cause).Message
	prep.execution.EndedAt = &now
	prep.execution.UpdatedAt = now
	_ = s.store.UpdateAgentExecution(ctx, prep.execution)
}

// endActiveExecution closes the latest execution when the agent is observed
// stopped or failed.
func (s *Service) endActiveExecution(ctx context.Context, sandboxID, observed string) {
	e, err := s.store.LatestAgentExecution(ctx, sandboxID)
	if err != nil || e == nil || e.EndedAt != nil {
		return
	}
	now := s.now()
	e.EndedAt = &now
	e.UpdatedAt = now
	if observed == string(AgentFailed) {
		e.Phase = ExecFailed
	} else {
		e.Phase = ExecEnded
	}
	_ = s.store.UpdateAgentExecution(ctx, e)
}

// authInfo builds the auth view of a sandbox.
func (s *Service) authInfo(ctx context.Context, sess *store.Sandbox) (*AuthInfo, error) {
	ab, err := s.store.GetAgentBinding(ctx, sess.ID)
	if err != nil {
		if ops.CategoryOf(err) == ops.CategoryNotFound {
			return nil, nil
		}
		return nil, err
	}
	ad, ok := s.adapters[ab.Adapter]
	if !ok {
		return nil, nil
	}
	if _, consumes := ad.(agent.AuthConsumer); !consumes {
		return &AuthInfo{Status: AuthStatusUnmanaged}, nil
	}
	info := &AuthInfo{Status: AuthStatusUnconfigured}
	if b, err := s.store.GetSandboxAuthBinding(ctx, sess.ID); err == nil {
		info.ProfileID = b.ProfileID
		info.Source = b.Source
		info.PolicyRevision = b.PolicyRevision
		info.Status = AuthStatusBound
		if p, err := s.store.GetAuthProfile(ctx, b.ProfileID); err == nil {
			info.ProfileAlias = p.Alias
			info.Kind = auth.KindOf(p)
			if p.Type == auth.TypeAPIKey {
				// The route this agent launches through (ADR-0032 D1).
				if rt, err := s.store.RouteOf(ctx, p.ID, auth.ProtocolForAgent(ad.Name())); err == nil {
					info.Gateway = rt.BaseURL
					info.Kind = auth.KindForProtocol(rt.Protocol)
				}
			}
		}
	} else if ops.CategoryOf(err) != ops.CategoryNotFound {
		return nil, err
	}
	if e, err := s.store.LatestAgentExecution(ctx, sess.ID); err == nil && e != nil {
		info.Execution = e
	}
	if l, err := s.store.GetSandboxLimit(ctx, sess.ID); err == nil {
		info.Limit = l
	}
	return info, nil
}
