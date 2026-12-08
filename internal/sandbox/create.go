package sandbox

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/repos"
	"github.com/darkodemic/smith/internal/store"
)

// ---- Create -----------------------------------------------------------------

// Create resolves policy, records identity and prepares persistent data. It
// never starts a runtime or an agent.
func (s *Service) Create(ctx context.Context, oc OpContext, req CreateRequest) (*SandboxInfo, error) {
	// Without a name the daemon picks `<project>-<n>` (ADR-0018 D3), so a
	// nameless request needs a project that can prefix one.
	switch {
	case req.Name != "":
		if err := ValidateName(req.Name); err != nil {
			return nil, err
		}
	case req.Project == "":
		return nil, ops.New(ops.CategoryInvalidInput, "a sandbox needs a name or a project to name it after").
			WithRemediation("pass a NAME, or --project NAME, or bind this folder to a project with `smith project use NAME`")
	case !project.ValidName(req.Project):
		return nil, ops.Newf(ops.CategoryInvalidInput, "project %q cannot prefix a sandbox name", req.Project).
			WithRemediation("use lowercase letters, digits and dashes, or pass an explicit sandbox NAME")
	}
	// A registered project's create defaults fill what the request left
	// empty (ADR-0018 D2); an explicit request field always wins.
	var registered *store.Project
	if req.Project != "" {
		if p, err := s.store.GetProjectByName(ctx, req.Project); err == nil {
			registered = p
			req = ApplyProjectDefaults(req, p.Defaults)
		}
	}
	if req.Adapter == "" {
		remedy := "pass --agent claude, --agent codex, or --agent fake for a deterministic agent that needs no credential and no network"
		if registered != nil {
			remedy += "; or give the project a default agent: smith project set " + registered.Name + " --agent claude"
		}
		return nil, ops.New(ops.CategoryInvalidInput, "no agent chosen: --agent is required when the project has no default agent").
			WithRemediation(remedy)
	}
	if _, err := s.adapter(req.Adapter); err != nil {
		return nil, err
	}
	if err := validRotationSetting(req.Rotation, false); err != nil {
		return nil, err
	}
	if req.Rotation != "" && registered == nil {
		return nil, ops.New(ops.CategoryPrecondition, "--rotation needs a registered project: rotation moves an agent among the claude.ai logins its project is granted").
			WithRemediation("create the sandbox with --project NAME of a project registered with `smith project add`")
	}
	sandboxID := s.newID()
	var info SandboxInfo
	journalled := req
	journalled.Task = journalTask(req.Task)
	err := s.run(ctx, oc, "create", sandboxID, journalled, &info, func(ctx context.Context, op *store.Operation) (any, error) {
		// A cheap early answer for an explicit name that is taken; the
		// authoritative check runs again under nameMu right before insert.
		if req.Name != "" {
			if existing, err := s.store.GetSandboxByName(ctx, req.Name); err == nil && existing != nil {
				return nil, ops.Newf(ops.CategoryConflict, "sandbox %s already exists", req.Name)
			}
		}
		caps, err := s.probe(ctx)
		if err != nil {
			return nil, err
		}
		// A registered project name binds the sandbox to the trusted Project
		// record (ADR-0012); any other name is a label without auth grants.
		// A project's repository list applies when the request has none of
		// its own (ADR-0015 Decision 1); an explicit --repo list overrides it.
		projectID := ""
		if registered != nil {
			projectID = registered.ID
			if len(req.Repos) == 0 {
				rows, err := s.store.ProjectRepos(ctx, registered.ID)
				if err != nil {
					return nil, err
				}
				for _, r := range rows {
					req.Repos = append(req.Repos, repos.Spec{Name: r.Name, URL: r.URL, Ref: r.Ref, Primary: r.Primary})
				}
				req.NoRepoLimit = true
			}
		}
		policy, err := ResolvePolicy(req, s.cfg, caps)
		if err != nil {
			return nil, err
		}
		if err := s.refuseStartModelOutsideRoute(ctx, sandboxID, projectID, req, policy); err != nil {
			return nil, err
		}
		var am *AccessManager
		if interactive(policy) {
			if am, err = s.requireAccess(); err != nil {
				return nil, err
			}
		}
		images, err := s.backendFor(policy.Profile)
		if err != nil {
			return nil, err
		}
		digest, err := images.ResolveImage(ctx, policy.Image)
		if err != nil {
			return nil, ops.Coerce(err).WithRemediation("build or import the pinned image before creating sandboxes")
		}
		if err := s.requireTerminalImage(ctx, policy, digest); err != nil {
			return nil, err
		}
		policyJSON, err := json.Marshal(policy)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryInternal, err, "policy is not serializable")
		}
		workspace, home := volumeNames(sandboxID)
		now := s.now()
		sess := &store.Sandbox{
			ID: sandboxID, Name: req.Name, Project: req.Project, ProjectID: projectID, Backend: policy.Profile.Backend(), Profile: string(policy.Profile),
			Network: string(policy.Network), ImageRef: policy.Image, ImageDigest: digest, WorkspaceVolume: workspace, HomeVolume: home,
			DesiredRuntimeState: string(RuntimeStopped), ObservedRuntimeState: string(RuntimeNew), Policy: policyJSON, CreatedAt: now, UpdatedAt: now,
		}
		if err := s.preflightSetup(ctx, req); err != nil {
			return nil, err
		}
		if err := s.insertNamed(ctx, sess); err != nil {
			return nil, err
		}
		req.Name = sess.Name
		if len(policy.Repos) > 0 {
			if err := s.store.SetSandboxRepos(ctx, sandboxID, repoRows(policy.Repos), now); err != nil {
				return nil, err
			}
		}
		if req.Task != "" {
			if err := s.store.SetSandboxTask(ctx, sandboxID, req.Task, now); err != nil {
				return nil, err
			}
			sess.Task, sess.TaskSetAt = req.Task, &now
		}
		binding := &store.AgentBinding{SandboxID: sandboxID, Adapter: req.Adapter, LaunchConfig: json.RawMessage(`{}`),
			DesiredAgentState: string(AgentNone), ObservedAgentState: string(AgentNone), UpdatedAt: now}
		if err := s.store.UpsertAgentBinding(ctx, binding); err != nil {
			return nil, err
		}
		if err := s.bindSetup(ctx, sess, req); err != nil {
			return nil, err
		}
		if interactive(policy) {
			// The sandbox host key is born here and survives every stop,
			// runtime destroy and recreate until an explicit purge (15.2).
			if _, err := am.EnsureIdentity(ctx, sandboxID); err != nil {
				return nil, ops.Coerce(err).WithRemediation("the sandbox was recorded without a host identity; destroy --purge it and create again")
			}
		}
		if err := s.transitionRuntime(ctx, sess, EvProvision, nil); err != nil {
			return nil, err
		}
		// The image, user and paths are needed so that the volume init helper
		// can run from the pinned image and seed the home for the right user.
		provisionSpec := backend.SandboxSpec{
			SandboxID: sandboxID, Name: req.Name, Image: policy.Image, Profile: policy.Profile, Network: policy.Network,
			User: policy.User, Workspace: policy.Workspace, Home: policy.Home,
			Volumes: []backend.VolumeSpec{{Name: workspace, MountPath: policy.Workspace}, {Name: home, MountPath: policy.Home}},
		}
		if err := s.ensureVolumes(ctx, provisionSpec); err != nil {
			_ = s.transitionRuntime(ctx, sess, EvFail, nil)
			return nil, ops.Coerce(err).WithRemediation("the sandbox identity was recorded; fix the backend and retry create with the same name after destroy --purge, or inspect the failed sandbox")
		}
		if err := s.transitionRuntime(ctx, sess, EvProvisioned, ptr(RuntimeStopped)); err != nil {
			return nil, err
		}
		if req.Rotation != "" {
			if err := s.store.PutSandboxRotation(ctx, &store.SandboxRotation{SandboxID: sess.ID, Setting: req.Rotation, UpdatedAt: s.now()}); err != nil {
				return nil, err
			}
		}
		return s.info(ctx, sess)
	})
	if err != nil {
		return nil, err
	}
	return &info, nil
}

// insertNamed records a new sandbox under nameMu. An empty name becomes the
// lowest free `<project>-<n>` (ADR-0018 D3); an explicit one is checked
// again here, so an automatic name and an explicit create of the same name
// cannot both win. The mutex is held only from the choice to the insert.
func (s *Service) insertNamed(ctx context.Context, sess *store.Sandbox) error {
	s.nameMu.Lock()
	defer s.nameMu.Unlock()
	if sess.Name == "" {
		all, err := s.store.ListSandboxes(ctx)
		if err != nil {
			return err
		}
		taken := make(map[string]bool, len(all))
		for _, other := range all {
			taken[other.Name] = true
		}
		sess.Name = NextProjectName(sess.Project, taken)
		if err := ValidateName(sess.Name); err != nil {
			return err
		}
	} else if existing, err := s.store.GetSandboxByName(ctx, sess.Name); err == nil && existing != nil {
		return ops.Newf(ops.CategoryConflict, "sandbox %s already exists", sess.Name)
	}
	return s.store.CreateSandbox(ctx, sess)
}

// NextProjectName is the lowest free `<project>-<n>` with n >= 1.
func NextProjectName(projectName string, taken map[string]bool) string {
	for n := 1; ; n++ {
		name := projectName + "-" + strconv.Itoa(n)
		if !taken[name] {
			return name
		}
	}
}

// ApplyProjectDefaults fills the fields a request left empty from a
// project's create defaults (ADR-0018 D2). The model belongs to the
// project's default agent: it applies only when the request runs that agent
// (or the project names none), so `--agent codex` on a claude project does
// not inherit a Claude model.
func ApplyProjectDefaults(req CreateRequest, d store.ProjectDefaults) CreateRequest {
	if req.Adapter == "" {
		req.Adapter = d.Agent
	}
	sameAgent := d.Agent == "" || d.Agent == req.Adapter
	if req.Model == "" && sameAgent && d.Model != "" {
		req.Model, req.modelSource = d.Model, ModelFromProject
	}
	// A setup belongs to the operator, not to an agent, so the project's
	// applies whatever agent the request runs.
	if req.Setup == "" && !req.NoSetup && d.Setup != "" {
		req.Setup, req.setupSource = d.Setup, SetupFromProject
	}
	if req.Egress == "" {
		req.Egress = d.Egress
	}
	if req.Profile == "" {
		req.Profile = d.Profile
	}
	if req.Terminal == "" && d.Terminal != "" {
		req.Terminal, req.terminalFromProject = d.Terminal, true
	}
	if req.MemoryMax == 0 {
		req.MemoryMax = config.ByteSize(d.MemoryMax)
	}
	return req
}
