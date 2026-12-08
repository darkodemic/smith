package sandbox

import (
	"context"
	"fmt"
	"path"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// ---- Inspect / List ---------------------------------------------------------

func (s *Service) info(ctx context.Context, sess *store.Sandbox) (*SandboxInfo, error) {
	info := &SandboxInfo{Sandbox: *sess, Volumes: s.volumes(sess)}
	if policy, err := s.loadPolicy(sess); err == nil {
		info.TerminalProvider = policy.TerminalProvider()
	}
	run, err := s.latestRun(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	info.Run = run
	if b, err := s.store.GetAgentBinding(ctx, sess.ID); err == nil {
		info.Agent = b
	} else if ops.CategoryOf(err) != ops.CategoryNotFound {
		return nil, err
	}
	if a, err := s.store.GetAccessBinding(ctx, sess.ID); err == nil {
		info.Access = a
	} else if ops.CategoryOf(err) != ops.CategoryNotFound {
		return nil, err
	}
	if t, err := s.store.GetTerminalBinding(ctx, sess.ID); err == nil {
		info.Terminal = t
	} else if ops.CategoryOf(err) != ops.CategoryNotFound {
		return nil, err
	}
	ai, err := s.authInfo(ctx, sess)
	if err != nil {
		return nil, err
	}
	info.Auth = ai
	si, err := s.setupInfo(ctx, sess)
	if err != nil {
		return nil, err
	}
	info.Setup = si
	info.Rotation = s.rotationInfo(ctx, sess, info.Agent)
	if rr, err := s.store.SandboxRepos(ctx, sess.ID); err == nil && len(rr) > 0 {
		info.Repos = rr
	}
	if policy, err := s.loadPolicy(sess); err == nil {
		info.Task = taskInfo(sess, policy)
		if plan, err := s.gitIdentityPlan(ctx, sess, policy); err == nil && (!plan.Empty() || len(plan.Signing) > 0) {
			info.GitIdentity = &plan
		}
	}
	tr, err := s.transfers(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	info.Transfers = tr
	if ref, ok := runtimeRef(sess, run); ok {
		if status, err := s.backend.Inspect(ctx, ref); err == nil {
			info.Runtime = &status
		}
	}
	// Whether a key is in the runtime is not asked here: this view is built
	// for every lifecycle result and every lookup, and the answer costs an
	// exec per host. infoWithSigning asks.
	if info.GitIdentity != nil {
		s.observeGitSigning(ctx, nil, "", info.GitIdentity.Signing)
	}
	return info, nil
}

// infoWithSigning is info plus the state of commit signing as the running
// runtime has it now (ADR-0035 D6): a key that did not reach the runtime
// must not read as "signed". A start and an explicit `smith inspect`
// return it; without a running runtime the state stays empty.
func (s *Service) infoWithSigning(ctx context.Context, sess *store.Sandbox) (*SandboxInfo, error) {
	info, err := s.info(ctx, sess)
	if err != nil {
		return nil, err
	}
	s.observeInfoSigning(ctx, sess, info)
	return info, nil
}

func (s *Service) observeInfoSigning(ctx context.Context, sess *store.Sandbox, info *SandboxInfo) {
	if info.GitIdentity == nil || len(info.GitIdentity.Signing) == 0 || info.Runtime == nil || info.Runtime.State != backend.RuntimeRunning {
		return
	}
	ref, ok := runtimeRef(sess, info.Run)
	if !ok {
		return
	}
	policy, err := s.loadPolicy(sess)
	if err != nil {
		return
	}
	s.observeGitSigning(ctx, s.backend.Executor(ref), policy.User, info.GitIdentity.Signing)
}

// Inspect returns the full view of a sandbox without taking its lock.
func (s *Service) Inspect(ctx context.Context, name string) (*SandboxInfo, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	return s.info(ctx, sess)
}

// InspectChecked is Inspect plus the checks inside a running sandbox that
// only an explicit `smith inspect` asks for; their findings are Warnings.
func (s *Service) InspectChecked(ctx context.Context, name string) (*SandboxInfo, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	info, err := s.infoWithSigning(ctx, sess)
	if err != nil {
		return nil, err
	}
	s.showPendingConversation(ctx, sess, info)
	info.Warnings = append(info.Warnings, s.shadowedTerminal(ctx, sess, info)...)
	info.Warnings = append(info.Warnings, s.deniedEgress(ctx, sess)...)
	return info, nil
}

// shadowedTerminal looks for a build of the sandbox's terminal server in
// the sandbox user's ~/.local/bin. Herdr's own installer puts a `herdr`
// there when the operator approves an interactive `herdr machine add` or
// `herdr --remote` for the sandbox (ADR-0028, T-0009), and `hc machine
// update` puts a `herdr-core` with its `hc` link there (ADR-0038 D7). Such
// a copy comes before the image's on the user's PATH, so shells and the
// client's remote connections run it instead of the pinned one, and it
// stays in the persistent home through `smith upgrade`. It returns one
// warning per file found, none when the runtime does not run.
//
// The files belong to the sandbox user, so they are only tested, never
// run: the image's /bin/sh and its `test` cannot hang on them.
func (s *Service) shadowedTerminal(ctx context.Context, sess *store.Sandbox, info *SandboxInfo) []string {
	if info.Runtime == nil || info.Runtime.State != backend.RuntimeRunning {
		return nil
	}
	policy, err := s.loadPolicy(sess)
	if err != nil || !policy.Profile.Interactive() {
		return nil
	}
	ref, ok := runtimeRef(sess, info.Run)
	if !ok {
		return nil
	}
	names, effect := []string{"herdr"}, "pane shells and Herdr's remote connections run it"
	if policy.TerminalProvider() == config.TerminalHerdrCore {
		names, effect = []string{"herdr-core", "hc"}, "shells and a client's machine connection run it, and a core started from it is one Smith refuses to launch an agent under"
	}
	var out []string
	for _, name := range names {
		bin := path.Join(policy.Home, ".local", "bin", name)
		res, err := s.backend.Executor(ref).Exec(ctx, backend.Command{Argv: []string{"/bin/sh", "-c", `test -f "$1" && test -x "$1"`, "sh", bin},
			User: policy.User, Timeout: 5 * time.Second})
		if err != nil || res.ExitCode != 0 {
			continue
		}
		out = append(out, bin+" comes before the image's /usr/local/bin/"+name+" on the sandbox user's PATH: "+effect+", "+
			"and it stays through `smith upgrade`; remove it unless you put it there on purpose")
	}
	return out
}

// List returns one summary row per sandbox.
func (s *Service) List(ctx context.Context) ([]Summary, error) {
	sandboxes, err := s.store.ListSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Summary, 0, len(sandboxes))
	// Each image reference is resolved once; the comparison is the one
	// `smith upgrade` makes, so the mark and the upgrade agree.
	resolved := map[string]string{}
	for _, sess := range sandboxes {
		if sess.DesiredRuntimeState == string(RuntimeDeleted) {
			continue
		}
		row := Summary{ID: sess.ID, Name: sess.Name, Project: sess.Project, Runtime: sess.ObservedRuntimeState, Agent: string(AgentNone), Access: string(AccessNone), Backend: sess.Backend, LastActivity: sess.UpdatedAt}
		if policy, err := s.loadPolicy(sess); err == nil {
			row.Terminal = policy.TerminalProvider()
		}
		if sess.ImageRef != "" && sess.ImageDigest != "" {
			now, ok := resolved[sess.ImageRef]
			if !ok {
				now, _ = s.backend.ResolveImage(ctx, sess.ImageRef)
				resolved[sess.ImageRef] = now
			}
			row.OlderImage = now != "" && now != sess.ImageDigest
		}
		if b, err := s.store.GetAgentBinding(ctx, sess.ID); err == nil {
			row.Agent = b.ObservedAgentState
			row.Adapter = b.Adapter
			if b.UpdatedAt.After(row.LastActivity) {
				row.LastActivity = b.UpdatedAt
			}
		}
		if a, err := s.store.GetAccessBinding(ctx, sess.ID); err == nil {
			row.Access = a.State
		}
		if ai, err := s.authInfo(ctx, sess); err == nil && ai != nil {
			switch ai.Status {
			case AuthStatusBound:
				row.Auth = ai.ProfileAlias
			case AuthStatusUnconfigured:
				row.Auth = "unconfigured"
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// Operation returns a journaled operation.
func (s *Service) Operation(ctx context.Context, id string) (*store.Operation, error) {
	return s.store.GetOperation(ctx, id)
}

// String renders a summary line, useful in logs.
func (i *SandboxInfo) String() string {
	agentState := string(AgentNone)
	if i.Agent != nil {
		agentState = i.Agent.ObservedAgentState
	}
	return fmt.Sprintf("%s runtime=%s agent=%s", i.Sandbox.Name, i.Sandbox.ObservedRuntimeState, agentState)
}
