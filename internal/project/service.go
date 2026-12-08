package project

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/repos"
	"github.com/darkodemic/smith/internal/store"
)

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

// ValidName reports whether s is an acceptable project name.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// Service manages trusted projects and their grants.
type Service struct {
	// mu is held by every change of a project, from the read it is decided
	// on to its write: a change then never writes a project read before
	// another change was written (which would take the policy revision
	// back), and a change that names the revision it expects is refused
	// when another landed since (ExpectRevision of the control API).
	mu sync.Mutex
	// afterCheck runs in AllowAt between the check of the expectation and
	// the grant, beforeDefaultsWrite in SetDefaults between its read and its
	// write; tests of what the lock holds set them.
	afterCheck          func()
	beforeDefaultsWrite func()
	store               *store.Store
	auth                *auth.Service
	now                 func() time.Time
	newID               func() string
	// StartModels are the models each agent starts with when neither the
	// sandbox nor the project names one (sandbox_defaults.agent_model);
	// Explain compares them with a selected gateway's model map (T-0024).
	StartModels map[string]string
}

// New wires the service.
func New(st *store.Store, a *auth.Service) *Service {
	return &Service{store: st, auth: a, now: time.Now, newID: uuid.NewString}
}

// GrantView is one grant with the profile's current state.
type GrantView struct {
	Agent           string `json:"agent"`
	ProfileAlias    string `json:"profile"`
	ProfileID       string `json:"profile_id"`
	ProfileRevision int    `json:"profile_revision"`
	CurrentRevision int    `json:"current_revision"`
	Stale           bool   `json:"stale"`
	Default         bool   `json:"default"`
	Enabled         bool   `json:"enabled"`
}

// View is the description of a project.
type View struct {
	store.Project
	Grants     []GrantView `json:"grants"`
	RepoConfig *RepoConfig `json:"repo_config,omitempty"`
	Sandboxes  int         `json:"sandboxes"`
	// Repos is the ordered repository list with its primary (ADR-0015
	// Decision 1); every sandbox created for the project clones it.
	Repos []store.ProjectRepo `json:"repos,omitempty"`
	// Rotation is the project's account rotation and RotationPool the
	// claude.ai logins it rotates across (ADR-0026 D8).
	Rotation     *store.ProjectRotation `json:"rotation,omitempty"`
	RotationPool []string               `json:"rotation_pool,omitempty"`
}

func notFound(name string) error {
	return ops.Newf(ops.CategoryNotFound, "project %s is not registered", name).WithCode(auth.CodeProjectNotAuth).
		WithRemediation("register it with `smith project add NAME` and grant profiles with `smith project auth allow`")
}

// ByName loads a project.
func (s *Service) ByName(ctx context.Context, name string) (*store.Project, error) {
	p, err := s.store.GetProjectByName(ctx, name)
	if ops.CategoryOf(err) == ops.CategoryNotFound {
		return nil, notFound(name)
	}
	return p, err
}

// Add registers a trusted project without repositories.
func (s *Service) Add(ctx context.Context, name, trustDomain string) (*View, error) {
	return s.AddWithRepos(ctx, name, trustDomain, nil, false)
}

// AddWithRepos registers a trusted project with its repository list
// (ADR-0015 Decision 1). The list is validated here whatever the client
// did: https only, safe layout names, no duplicates, exactly one primary,
// and at most repos.MaxRepos entries unless noRepoLimit is set.
func (s *Service) AddWithRepos(ctx context.Context, name, trustDomain string, list []repos.Spec, noRepoLimit bool) (*View, error) {
	return s.AddRequiring(ctx, name, trustDomain, list, noRepoLimit, false)
}

// AddRequiring is AddWithRepos that also sets whether git-forge profiles
// granted to the project need the Workflows permission, in the same
// change: no grant can land between the two.
func (s *Service) AddRequiring(ctx context.Context, name, trustDomain string, list []repos.Spec, noRepoLimit, requiresWorkflows bool) (*View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ValidName(name) {
		return nil, ops.New(ops.CategoryInvalidInput, "project name must be lowercase letters, digits and '-', up to 48 characters")
	}
	if trustDomain != "" && !nameRE.MatchString(trustDomain) {
		return nil, ops.New(ops.CategoryInvalidInput, "trust domain must be a short lowercase identifier, for example work or personal")
	}
	if err := repos.CheckCount(len(list), noRepoLimit); err != nil {
		return nil, err
	}
	final, err := repos.Finalize(list, "")
	if err != nil {
		return nil, err
	}
	if _, err := s.store.GetProjectByName(ctx, name); err == nil {
		return nil, ops.Newf(ops.CategoryConflict, "project %s already exists", name)
	}
	now := s.now()
	p := &store.Project{ID: s.newID(), Name: name, TrustDomain: trustDomain, PolicyRevision: 1, RequiresWorkflows: requiresWorkflows, CreatedAt: now, UpdatedAt: now}
	if err := s.store.CreateProject(ctx, p); err != nil {
		return nil, err
	}
	if len(final) > 0 {
		if err := s.store.SetProjectRepos(ctx, p.ID, toRows(final)); err != nil {
			return nil, err
		}
	}
	return s.view(ctx, p)
}

// Repos returns the validated repository list of a project.
func (s *Service) Repos(ctx context.Context, projectID string) ([]repos.Spec, error) {
	rows, err := s.store.ProjectRepos(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]repos.Spec, 0, len(rows))
	for _, r := range rows {
		out = append(out, repos.Spec{Name: r.Name, URL: r.URL, Ref: r.Ref, Primary: r.Primary})
	}
	return out, nil
}

// RepoAdd appends a repository to a project. With makePrimary it becomes
// the primary instead of the current one. Existing sandboxes keep the list
// they were created with; only new sandboxes see the change.
func (s *Service) RepoAdd(ctx context.Context, name string, spec repos.Spec, makePrimary bool) (*View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.ByName(ctx, name)
	if err != nil {
		return nil, err
	}
	current, err := s.Repos(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	spec.Primary = false
	primary := ""
	if makePrimary {
		primary = spec.Name
		for i := range current {
			current[i].Primary = false
		}
	}
	final, err := repos.Finalize(append(current, spec), primary)
	if err != nil {
		return nil, err
	}
	return s.saveRepos(ctx, p, final)
}

// RepoRemove drops a repository by layout name. Removing the primary makes
// the first remaining repository primary.
func (s *Service) RepoRemove(ctx context.Context, name, repoName string) (*View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.ByName(ctx, name)
	if err != nil {
		return nil, err
	}
	current, err := s.Repos(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	var rest []repos.Spec
	found := false
	for _, r := range current {
		if r.Name == repoName {
			found = true
			continue
		}
		rest = append(rest, r)
	}
	if !found {
		return nil, ops.Newf(ops.CategoryNotFound, "project %s has no repository named %s", name, repoName)
	}
	final, err := repos.Finalize(rest, "")
	if err != nil {
		return nil, err
	}
	return s.saveRepos(ctx, p, final)
}

func (s *Service) saveRepos(ctx context.Context, p *store.Project, final []repos.Spec) (*View, error) {
	// The revision moves first: a change that fails half way leaves a
	// revision nobody decided on, never a changed project at an old one.
	if err := s.bump(ctx, p); err != nil {
		return nil, err
	}
	if err := s.store.SetProjectRepos(ctx, p.ID, toRows(final)); err != nil {
		return nil, err
	}
	return s.view(ctx, p)
}

// bump moves the policy revision of p and stores it, before the change it
// stands for is written.
func (s *Service) bump(ctx context.Context, p *store.Project) error {
	p.PolicyRevision++
	p.UpdatedAt = s.now()
	return s.store.UpdateProject(ctx, p)
}

func toRows(list []repos.Spec) []store.ProjectRepo {
	out := make([]store.ProjectRepo, 0, len(list))
	for _, r := range list {
		out = append(out, store.ProjectRepo{Name: r.Name, URL: r.URL, Ref: r.Ref, Primary: r.Primary})
	}
	return out
}

// List returns every project.
func (s *Service) List(ctx context.Context) ([]*View, error) {
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*View, 0, len(projects))
	for _, p := range projects {
		v, err := s.view(ctx, p)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// Show describes one project.
func (s *Service) Show(ctx context.Context, name string) (*View, error) {
	p, err := s.ByName(ctx, name)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, p)
}

func (s *Service) view(ctx context.Context, p *store.Project) (*View, error) {
	v := &View{Project: *p}
	grants, err := s.store.ProjectGrants(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	for _, g := range grants {
		gv := GrantView{Agent: g.Agent, ProfileID: g.ProfileID, ProfileRevision: g.ProfileRevision, Default: g.Default}
		if prof, err := s.store.GetAuthProfile(ctx, g.ProfileID); err == nil {
			gv.ProfileAlias = prof.Alias
			gv.CurrentRevision = prof.MetadataRevision
			gv.Stale = prof.MetadataRevision != g.ProfileRevision || prof.RemovedAt != nil
			gv.Enabled = prof.Enabled && prof.RemovedAt == nil
		} else {
			gv.ProfileAlias = "(missing)"
			gv.Stale = true
		}
		v.Grants = append(v.Grants, gv)
	}
	sort.Slice(v.Grants, func(i, j int) bool {
		if v.Grants[i].Agent != v.Grants[j].Agent {
			return v.Grants[i].Agent < v.Grants[j].Agent
		}
		return v.Grants[i].ProfileAlias < v.Grants[j].ProfileAlias
	})
	if p.ApprovedConfig != "" {
		if cfg, err := ParseRepoConfig([]byte(p.ApprovedConfig)); err == nil {
			v.RepoConfig = cfg
		}
	}
	rows, err := s.store.ProjectRepos(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	v.Repos = rows
	if v.Rotation, err = s.store.GetProjectRotation(ctx, p.ID); err != nil {
		return nil, err
	}
	pool, err := s.store.RotationPool(ctx, p.ID, "claude")
	if err != nil {
		return nil, err
	}
	for _, prof := range pool {
		// Rotation never moves an agent onto a login that cannot refresh
		// now; the pool shows what it would use.
		if l, err := s.store.GetClaudeLogin(ctx, prof.ID); err != nil || auth.LoginStateOf(l, s.now()) != auth.LoginActive {
			continue
		}
		v.RotationPool = append(v.RotationPool, prof.Alias)
	}
	return v, nil
}

// GrantResult is the project after a grant change, with notes on what the
// change did beyond the request: a default that was set or moved on its
// own. The CLI prints the notes under the grants table.
type GrantResult struct {
	View
	Notes []string `json:"notes,omitempty"`
}

// Allow grants a profile to the project at the profile's current metadata
// revision. The agent is inferred from the profile type (grantAgent): a
// git-forge profile is granted sandbox-wide, an agent credential to the
// agent it serves. The only grant an agent has is always its project
// default, so the first grant becomes the default on its own and
// re-approving the default keeps it; makeDefault moves the default to
// this profile when the agent already has other grants.
func (s *Service) Allow(ctx context.Context, name, agent, alias string, makeDefault bool) (*GrantResult, error) {
	return s.AllowAt(ctx, Expect{}, name, agent, alias, makeDefault)
}

// CodeProjectChanged marks the refusal of a change that named the policy
// revision it was decided on, when the project has another.
const CodeProjectChanged = "PROJECT_CHANGED"

// CodeProfileChanged marks the refusal of a grant change that named the
// profile it was decided on, when the alias now names another profile or
// the profile's metadata changed.
const CodeProfileChanged = "PROFILE_CHANGED"

// Expect is what a caller decided a change on. A zero field expects
// nothing.
type Expect struct {
	// Revision is the project's policy revision.
	Revision int
	// ProfileID and ProfileRevision are the id and the metadata revision
	// of the profile the alias of a grant change named.
	ProfileID       string
	ProfileRevision int
	// Settings is the project's create defaults and account rotation; it
	// is checked by SetDefaultsAt only.
	Settings *Settings
}

// Settings is a project's create defaults and account rotation as a
// caller read them.
type Settings struct {
	Defaults         store.ProjectDefaults
	Rotation         bool
	AutoContinue     bool
	RotationStrategy string
}

// check refuses a change of p decided on something p, or the profile
// prof, no longer is; prof is nil for a change that names no profile.
func (e Expect) check(p *store.Project, prof *store.AuthProfile) error {
	if e.Revision < 0 || e.ProfileRevision < 0 {
		return ops.New(ops.CategoryInvalidInput, "an expected revision is not negative")
	}
	if e.Revision > 0 && p.PolicyRevision != e.Revision {
		return ops.Newf(ops.CategoryConflict, "project %s changed since it was read (policy revision %d, read at %d); nothing was changed", p.Name, p.PolicyRevision, e.Revision).
			WithCode(CodeProjectChanged).WithRemediation("look at the project again and repeat the change")
	}
	if prof == nil {
		return nil
	}
	if (e.ProfileID != "" && prof.ID != e.ProfileID) || (e.ProfileRevision > 0 && prof.MetadataRevision != e.ProfileRevision) {
		return ops.Newf(ops.CategoryConflict, "auth profile %s changed since it was read; nothing was changed", prof.Alias).
			WithCode(CodeProfileChanged).WithRemediation("look at the profile again and repeat the change")
	}
	return nil
}

// AllowAt is Allow for a caller that decided on the project at the policy
// revision expect: the grant is refused when the project has another.
// A grant to every agent the profile serves is one change.
func (s *Service) AllowAt(ctx context.Context, expect Expect, name, agent, alias string, makeDefault bool) (*GrantResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkExpect(ctx, expect, name, alias); err != nil {
		return nil, err
	}
	if s.afterCheck != nil {
		s.afterCheck()
	}
	return s.allow(ctx, name, agent, alias, makeDefault)
}

// checkExpect reads the project and the profile of a grant change and
// checks them against what the caller expects.
func (s *Service) checkExpect(ctx context.Context, expect Expect, name, alias string) error {
	p, err := s.ByName(ctx, name)
	if err != nil {
		return err
	}
	var prof *store.AuthProfile
	if expect.ProfileID != "" || expect.ProfileRevision != 0 {
		if prof, err = s.auth.ByAlias(ctx, alias); err != nil {
			return err
		}
	}
	return expect.check(p, prof)
}

// allow is Allow under the hold of s.mu.
func (s *Service) allow(ctx context.Context, name, agent, alias string, makeDefault bool) (*GrantResult, error) {
	if agent != "" && agent != auth.AgentAny && !auth.ValidAlias(agent) {
		return nil, ops.New(ops.CategoryInvalidInput, "agent name is not valid")
	}
	p, err := s.ByName(ctx, name)
	if err != nil {
		return nil, err
	}
	prof, err := s.auth.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	served, err := s.auth.AgentsOf(ctx, prof)
	if err != nil {
		return nil, err
	}
	if agent == "" && len(served) > 1 {
		// A gateway with a route per protocol serves several agents; a
		// grant without --agent grants each of them (ADR-0032 D1).
		res := &GrantResult{}
		for _, ag := range served {
			r, err := s.allow(ctx, name, ag, alias, makeDefault)
			if err != nil {
				return nil, err
			}
			res.View = r.View
			res.Notes = append(res.Notes, r.Notes...)
		}
		return res, nil
	}
	if agent, err = grantAgent(agent, prof, served); err != nil {
		return nil, err
	}
	if agent == auth.AgentAny && makeDefault {
		return nil, ops.Newf(ops.CategoryInvalidInput, "git-forge profile %s has no default: every git-forge grant of the project is staged into its sandboxes", alias).
			WithRemediation("drop --default")
	}
	if err := s.checkWorkflows(ctx, p, prof); err != nil {
		return nil, err
	}
	grants, err := s.store.ProjectGrants(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	var current *store.ProjectGrant
	others := 0
	for _, g := range grants {
		if g.Agent != agent {
			continue
		}
		if g.ProfileID == prof.ID {
			current = g
			continue
		}
		others++
	}
	res := &GrantResult{}
	def := false
	if agent != auth.AgentAny {
		wasDefault := current != nil && current.Default
		switch {
		case wasDefault:
			def = true
		case makeDefault:
			def = true
			res.Notes = append(res.Notes, fmt.Sprintf("%s: made the project default for %s", alias, agent))
		case others == 0:
			def = true
			res.Notes = append(res.Notes, fmt.Sprintf("%s: made the project default for %s (first grant for the agent)", alias, agent))
		}
	}
	now := s.now()
	if err := s.bump(ctx, p); err != nil {
		return nil, err
	}
	if def {
		if err := s.store.ClearProjectDefault(ctx, p.ID, agent); err != nil {
			return nil, err
		}
	}
	if err := s.store.PutProjectGrant(ctx, &store.ProjectGrant{ProjectID: p.ID, Agent: agent, ProfileID: prof.ID, ProfileRevision: prof.MetadataRevision, Default: def, CreatedAt: now}); err != nil {
		return nil, err
	}
	v, err := s.view(ctx, p)
	if err != nil {
		return nil, err
	}
	res.View = *v
	return res, nil
}

// Revoke removes a grant. Existing sandboxes bound to the profile keep their
// binding until the next launch, which then fails closed. Revoking the
// default clears it; when exactly one other grant of the agent remains, that
// grant becomes the default and the result says so.
func (s *Service) Revoke(ctx context.Context, name, agent, alias string) (*GrantResult, error) {
	return s.RevokeAt(ctx, Expect{}, name, agent, alias)
}

// RevokeAt is Revoke for a caller that decided on the project at the
// policy revision expect: the revoke is refused when the project has
// another. A revoke of every agent the profile serves is one change.
func (s *Service) RevokeAt(ctx context.Context, expect Expect, name, agent, alias string) (*GrantResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkExpect(ctx, expect, name, alias); err != nil {
		return nil, err
	}
	return s.revoke(ctx, name, agent, alias)
}

// revoke is Revoke under the hold of s.mu.
func (s *Service) revoke(ctx context.Context, name, agent, alias string) (*GrantResult, error) {
	p, err := s.ByName(ctx, name)
	if err != nil {
		return nil, err
	}
	prof, err := s.auth.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	served, err := s.auth.AgentsOf(ctx, prof)
	if err != nil {
		return nil, err
	}
	if agent == "" && len(served) > 1 {
		// Revoke the grant of every agent the profile serves; an agent
		// never granted is skipped, and only when none was is it an error.
		res := &GrantResult{}
		var last error
		revoked := 0
		for _, ag := range served {
			r, err := s.revoke(ctx, name, ag, alias)
			if err != nil {
				if ops.CategoryOf(err) == ops.CategoryNotFound {
					last = err
					continue
				}
				return nil, err
			}
			revoked++
			res.View = r.View
			res.Notes = append(res.Notes, r.Notes...)
		}
		if revoked == 0 {
			return nil, last
		}
		return res, nil
	}
	if agent, err = grantAgent(agent, prof, served); err != nil {
		return nil, err
	}
	grants, err := s.store.ProjectGrants(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	var removed *store.ProjectGrant
	var rest []*store.ProjectGrant
	for _, g := range grants {
		if g.Agent != agent {
			continue
		}
		if g.ProfileID == prof.ID {
			removed = g
			continue
		}
		rest = append(rest, g)
	}
	if removed == nil {
		if agent == auth.AgentAny {
			return nil, ops.Newf(ops.CategoryNotFound, "project %s does not grant %s", name, alias)
		}
		return nil, ops.Newf(ops.CategoryNotFound, "project %s does not grant %s to agent %s", name, alias, agent)
	}
	if err := s.bump(ctx, p); err != nil {
		return nil, err
	}
	if err := s.store.DeleteProjectGrant(ctx, p.ID, agent, prof.ID); err != nil {
		return nil, err
	}
	res := &GrantResult{}
	if removed.Default && len(rest) == 1 {
		promoted := rest[0]
		promoted.Default = true
		if err := s.store.PutProjectGrant(ctx, promoted); err != nil {
			return nil, err
		}
		promotedAlias := promoted.ProfileID
		if pp, err := s.store.GetAuthProfile(ctx, promoted.ProfileID); err == nil {
			promotedAlias = pp.Alias
		}
		res.Notes = append(res.Notes, fmt.Sprintf("%s: made the project default for %s (only remaining grant after revoking %s)", promotedAlias, agent, alias))
	}
	v, err := s.view(ctx, p)
	if err != nil {
		return nil, err
	}
	res.View = *v
	return res, nil
}

// Apply approves a repo config snapshot for future bindings. Existing
// sandboxes are not rebound.
func (s *Service) Apply(ctx context.Context, name string, data []byte) (*View, error) {
	return s.ApplyAt(ctx, 0, name, data)
}

// ApplyAt is Apply for a caller that decided on the project at the policy
// revision expect: the approval is refused when the project has another.
func (s *Service) ApplyAt(ctx context.Context, expect int, name string, data []byte) (*View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.ByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := (Expect{Revision: expect}).check(p, nil); err != nil {
		return nil, err
	}
	if _, err := ParseRepoConfig(data); err != nil {
		return nil, err
	}
	p.ApprovedConfig = string(data)
	p.ApprovedConfigDigest = Digest(data)
	p.PolicyRevision++
	p.UpdatedAt = s.now()
	if err := s.store.UpdateProject(ctx, p); err != nil {
		return nil, err
	}
	return s.view(ctx, p)
}

// ResolveInputs assembles the resolver input for a project: its grants, the
// approved repo request for the agent and the global default.
func (s *Service) ResolveInputs(ctx context.Context, p *store.Project, agent string) (grants []*store.ProjectGrant, repo *auth.RepoAuth, globalDefault string, err error) {
	if p != nil {
		if grants, err = s.store.ProjectGrants(ctx, p.ID); err != nil {
			return nil, nil, "", err
		}
		if p.ApprovedConfig != "" {
			cfg, perr := ParseRepoConfig([]byte(p.ApprovedConfig))
			if perr == nil {
				repo = cfg.RepoAuthFor(agent)
			}
		}
	}
	defaults, err := s.store.AuthDefaults(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	return grants, repo, defaults[agent], nil
}

// Explain runs the resolver for a project and agent without a sandbox.
func (s *Service) Explain(ctx context.Context, name, agent, explicit string) (*auth.Explanation, error) {
	p, err := s.ByName(ctx, name)
	if err != nil {
		return nil, err
	}
	grants, repo, def, err := s.ResolveInputs(ctx, p, agent)
	if err != nil {
		return nil, err
	}
	binding, ex, rerr := s.auth.Resolve(ctx, auth.ResolveInput{Agent: agent, Explicit: explicit, Project: p, Grants: grants, Repo: repo, GlobalDefault: def})
	if rerr != nil && ex == nil {
		return nil, rerr
	}
	if binding != nil && binding.Route != nil {
		ex.Warnings = append(ex.Warnings, startModelWarnings(p, agent, binding, s.StartModels)...)
	}
	return ex, nil
}

// startModelWarnings says when the model a new sandbox of the project would
// start with, the project's default or else the configuration's, is one
// the selected gateway route does not map (T-0024): the project's is
// refused at create, the configuration's is dropped at the launch for the
// route's primary.
func startModelWarnings(p *store.Project, agent string, b *auth.Binding, startModels map[string]string) []string {
	alias, primary := b.Profile.Alias, b.Route.Models[auth.RolePrimary]
	if m := p.Defaults.Model; m != "" && (p.Defaults.Agent == "" || p.Defaults.Agent == agent) {
		if _, err := auth.RouteStartModel(b.Route.Models, m); err != nil {
			return []string{fmt.Sprintf("the project's default model %s is not in the model map of %s: `smith create --project %s` is refused (%s); `smith project set %s --model opus` names a role the profile maps", m, alias, p.Name, auth.CodeModelNotInRoute, p.Name)}
		}
		return nil
	}
	if m := startModels[agent]; m != "" {
		if _, err := auth.RouteStartModel(b.Route.Models, m); err != nil {
			return []string{fmt.Sprintf("sandbox_defaults.agent_model.%s is %s, which the model map of %s does not know: a new sandbox starts with the route's primary %s instead", agent, m, alias, primary)}
		}
	}
	return nil
}
