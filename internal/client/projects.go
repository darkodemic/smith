package client

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// Project is a registered project with what its sandboxes inherit
// (project.View and project.GrantResult, which embed store.Project).
type Project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	TrustDomain string `json:"trust_domain,omitempty"`
	// PolicyRevision moves with every change of the project's grants,
	// repositories and approved configuration; a change that names it is
	// refused when another landed since (the *At functions).
	PolicyRevision    int             `json:"policy_revision"`
	RequiresWorkflows bool            `json:"requires_workflows,omitempty"`
	Defaults          ProjectDefaults `json:"defaults"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
	// Grants are the auth profiles the project's sandboxes may run under,
	// per agent.
	Grants    []ProjectGrant `json:"grants"`
	Sandboxes int            `json:"sandboxes"`
	Repos     []ProjectRepo  `json:"repos,omitempty"`
	// Rotation is the account rotation of the project (ADR-0026 D8), with
	// the daemon's defaults when it never set one (nil only from a daemon
	// that does not send it); RotationPool the logins it moves between.
	Rotation     *ProjectRotation `json:"rotation,omitempty"`
	RotationPool []string         `json:"rotation_pool,omitempty"`
	// RepoConfig is the repository configuration the operator approved
	// for the project, nil when none was.
	RepoConfig *ProjectRepoConfig `json:"repo_config,omitempty"`
	// Notes are what a change wants the person to read; only the result of
	// a change carries them.
	Notes []string `json:"notes,omitempty"`
}

// ProjectDefaults is what a sandbox of the project gets when its create
// does not say otherwise (store.ProjectDefaults).
type ProjectDefaults struct {
	Agent     string `json:"agent,omitempty"`
	Model     string `json:"model,omitempty"`
	Egress    string `json:"egress,omitempty"`
	Profile   string `json:"profile,omitempty"`
	Setup     string `json:"setup,omitempty"`
	Terminal  string `json:"terminal,omitempty"`
	MemoryMax int64  `json:"memory_max,omitempty"`
}

// ProjectGrant is one auth profile granted to a project for an agent
// (project.GrantView).
type ProjectGrant struct {
	Agent        string `json:"agent"`
	ProfileAlias string `json:"profile"`
	// ProfileID is the profile the grant is of, which an alias names only
	// as long as it is not given to another.
	ProfileID string `json:"profile_id"`
	// Stale is true when the profile changed after it was granted.
	Stale   bool `json:"stale"`
	Default bool `json:"default"`
	Enabled bool `json:"enabled"`
}

// ProjectRepo is one repository of a project (store.ProjectRepo).
type ProjectRepo struct {
	Position int    `json:"position"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Ref      string `json:"ref,omitempty"`
	Primary  bool   `json:"primary"`
}

// ProjectRotation is the account rotation setting of a project
// (store.ProjectRotation).
type ProjectRotation struct {
	Enabled      bool   `json:"enabled"`
	AutoContinue bool   `json:"auto_continue"`
	Strategy     string `json:"strategy"`
}

// ListProjects returns the registered projects.
func ListProjects(ctx context.Context, s *Session) ([]Project, error) {
	var out []Project
	if err := ListProjectsInto(ctx, s, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListProjectsInto decodes the projects into out, a pointer to a slice of
// the caller's type.
func ListProjectsInto(ctx context.Context, s *Session, out any) error {
	return s.Call(ctx, controlapi.MethodProjectList, nil, out, nil, readTimeout)
}

// ShowProject returns one project.
func ShowProject(ctx context.Context, s *Session, name string) (*Project, error) {
	var out Project
	if err := ShowProjectInto(ctx, s, name, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ShowProjectInto decodes one project into out.
func ShowProjectInto(ctx context.Context, s *Session, name string, out any) error {
	return s.Call(ctx, controlapi.MethodProjectShow, controlapi.ProjectNameParams{Name: name}, out, nil, readTimeout)
}

// ChangeProjectInto carries one change of a project out and decodes the
// project as it is afterwards, with the notes of the change, into out.
// method is one of the project methods of the control API that return the
// project (add, set, repo add and remove, auth allow, revoke and apply);
// params its parameters. The typed functions below are this call with the
// method and the parameters chosen.
func ChangeProjectInto(ctx context.Context, s *Session, method string, params, out any) error {
	return s.Call(ctx, method, params, out, nil, readTimeout)
}

func changeProject(ctx context.Context, s *Session, method string, params any) (*Project, error) {
	var out Project
	if err := ChangeProjectInto(ctx, s, method, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AddProject registers a project.
func AddProject(ctx context.Context, s *Session, params controlapi.ProjectAddParams) (*Project, error) {
	return changeProject(ctx, s, controlapi.MethodProjectAdd, params)
}

// SetProject changes the defaults of a project. Only the fields that are
// set change; Unset names the ones to clear.
func SetProject(ctx context.Context, s *Session, params controlapi.ProjectSetParams) (*Project, error) {
	return changeProject(ctx, s, controlapi.MethodProjectSet, params)
}

// SettingsOf is the create defaults and account rotation of a project as
// it was read, for SetProjectAt.
func SettingsOf(p *Project) controlapi.ProjectSettings {
	d := p.Defaults
	// A project that never set its rotation has the daemon's defaults:
	// off, a turn continued, the best login first.
	out := controlapi.ProjectSettings{Agent: d.Agent, Model: d.Model, Egress: d.Egress, Profile: d.Profile, Setup: d.Setup, Terminal: d.Terminal, MemoryMax: d.MemoryMax,
		AutoContinue: true, RotationStrategy: RotationBest}
	if r := p.Rotation; r != nil {
		out.Rotation, out.AutoContinue, out.RotationStrategy = r.Enabled, r.AutoContinue, r.Strategy
	}
	return out
}

// SetProjectAt is SetProject for a caller that decided on the project as
// read: the daemon refuses the change, and changes nothing, when the
// project has another policy revision or other defaults or another
// rotation than read had (CodeProjectChanged). A daemon older than the
// check takes the change without it, with NoteUncheckedRevision.
func SetProjectAt(ctx context.Context, s *Session, read *Project, params controlapi.ProjectSetParams) (*Project, error) {
	plain := params
	plain.ExpectRevision, plain.ExpectSettings = 0, nil
	settings := SettingsOf(read)
	params.ExpectRevision, params.ExpectSettings = read.PolicyRevision, &settings
	return changeExpecting(ctx, s, controlapi.MethodProjectSet, params, plain)
}

// AddProjectRepo adds a repository to a project.
func AddProjectRepo(ctx context.Context, s *Session, project string, repo controlapi.ProjectRepo) (*Project, error) {
	return changeProject(ctx, s, controlapi.MethodProjectRepoAdd, controlapi.ProjectRepoAddParams{Name: project, Repo: repo})
}

// RemoveProjectRepo removes a repository from a project.
func RemoveProjectRepo(ctx context.Context, s *Session, project, repo string) (*Project, error) {
	return changeProject(ctx, s, controlapi.MethodProjectRepoRemove, controlapi.ProjectRepoRemoveParams{Name: project, RepoName: repo})
}

// AllowProjectAuth grants an auth profile to a project for an agent; with
// makeDefault it becomes the profile the project's new sandboxes of that
// agent run under.
func AllowProjectAuth(ctx context.Context, s *Session, project, agent, alias string, makeDefault bool) (*Project, error) {
	return changeProject(ctx, s, controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: project, Agent: agent, Alias: alias, Default: makeDefault})
}

// RevokeProjectAuth takes a granted auth profile away from a project.
func RevokeProjectAuth(ctx context.Context, s *Session, project, agent, alias string) (*Project, error) {
	return changeProject(ctx, s, controlapi.MethodProjectAuthRevoke, controlapi.ProjectGrantParams{Name: project, Agent: agent, Alias: alias})
}

// GrantExpect is what a grant change was decided on: the project's policy
// revision, and the id and metadata revision of the profile its alias
// named. A zero field expects nothing.
type GrantExpect struct {
	Revision        int
	ProfileID       string
	ProfileRevision int
}

// GrantExpectOf is what a caller that read project and prof decided on.
func GrantExpectOf(project *Project, prof *AuthProfile) GrantExpect {
	return GrantExpect{Revision: project.PolicyRevision, ProfileID: prof.ID, ProfileRevision: prof.MetadataRevision}
}

func (e GrantExpect) params(p controlapi.ProjectGrantParams) controlapi.ProjectGrantParams {
	p.ExpectRevision, p.ExpectProfileID, p.ExpectProfileRevision = e.Revision, e.ProfileID, e.ProfileRevision
	return p
}

// AllowProjectAuthAt is AllowProjectAuth for a caller that decided on what
// expect says: the daemon refuses the grant when the project has another
// policy revision (CodeProjectChanged), or the alias names another profile
// or its metadata changed (CodeProfileChanged).
func AllowProjectAuthAt(ctx context.Context, s *Session, expect GrantExpect, project, agent, alias string, makeDefault bool) (*Project, error) {
	plain := controlapi.ProjectGrantParams{Name: project, Agent: agent, Alias: alias, Default: makeDefault}
	return changeExpecting(ctx, s, controlapi.MethodProjectAuthAllow, expect.params(plain), plain)
}

// RevokeProjectAuthAt is RevokeProjectAuth with an expectation, as
// AllowProjectAuthAt.
func RevokeProjectAuthAt(ctx context.Context, s *Session, expect GrantExpect, project, agent, alias string) (*Project, error) {
	plain := controlapi.ProjectGrantParams{Name: project, Agent: agent, Alias: alias}
	return changeExpecting(ctx, s, controlapi.MethodProjectAuthRevoke, expect.params(plain), plain)
}

// ApplyProjectConfigAt is ApplyProjectConfig with an expected policy
// revision, as AllowProjectAuthAt.
func ApplyProjectConfigAt(ctx context.Context, s *Session, expect int, project, config string) (*Project, error) {
	return changeExpecting(ctx, s, controlapi.MethodProjectAuthApply, controlapi.ProjectApplyParams{Name: project, Config: config, ExpectRevision: expect},
		controlapi.ProjectApplyParams{Name: project, Config: config})
}

// CodeProjectChanged is the code of the daemon's refusal of a change whose
// expected policy revision the project no longer has, CodeProfileChanged
// of one whose expected profile the alias no longer names as it was
// (project.CodeProjectChanged and project.CodeProfileChanged; a test holds
// them equal).
const (
	CodeProjectChanged = "PROJECT_CHANGED"
	CodeProfileChanged = "PROFILE_CHANGED"
)

// NoteUncheckedRevision is the note of a change a daemon took without
// checking the expected revision, because it is older than the check.
const NoteUncheckedRevision = "the daemon is older than the check that the project is unchanged since it was read; the change was made without it"

// changeExpecting sends a change with an expected policy revision. A
// daemon older than the field refuses it as unknown before doing anything,
// and is sent the change without it (the plain parameters), under an
// idempotency key of its own; the result then carries
// NoteUncheckedRevision. Any other refusal is returned as it is.
func changeExpecting(ctx context.Context, s *Session, method string, params, plain any) (*Project, error) {
	out, err := changeProject(ctx, s, method, params)
	if err == nil || !unknownExpectField(method, err) {
		return out, err
	}
	out, err = changeProject(ctx, s.Scoped("unchecked"), method, plain)
	if err != nil {
		return nil, err
	}
	out.Notes = append(out.Notes, NoteUncheckedRevision)
	return out, nil
}

// unknownExpectField reports whether err is a daemon's refusal of one of
// the expect_ fields of method as unknown, as Session.Call reports it
// (SkewError): what a daemon from before them answers.
func unknownExpectField(method string, err error) bool {
	e := ops.Coerce(err)
	if e.Code != CodeDaemonOlder {
		return false
	}
	field, ok := strings.CutPrefix(e.Message, "the running smithd does not know the parameter ")
	if !ok {
		return false
	}
	field, ok = strings.CutSuffix(field, " of "+method)
	return ok && slices.Contains([]string{"expect_revision", "expect_settings", "expect_profile_id", "expect_profile_revision"}, field)
}

// ProjectRepoConfig is the approved `.smith.yaml` of a project
// (project.RepoConfig, which has no JSON names of its own: the fields
// travel under their Go names). A repository can ask for a profile and
// narrow the choice; it grants nothing.
type ProjectRepoConfig struct {
	Agents map[string]ProjectRepoAgent `json:"Agents"`
	// Setup suggests the agent setup of the project's sandboxes when the
	// operator named none.
	Setup string `json:"Setup"`
}

// ProjectRepoAgent is what a repository asks for one agent
// (project.AgentAuth). AllowedAuthProfiles is nil when the file does not
// narrow the choice, and empty when it allows nothing.
type ProjectRepoAgent struct {
	AuthProfile         string   `json:"AuthProfile"`
	AllowedAuthProfiles []string `json:"AllowedAuthProfiles"`
	SwitchCandidates    []string `json:"SwitchCandidates"`
}

// MaxRepoConfigBytes bounds a `.smith.yaml` (project.MaxRepoConfigBytes; a
// test holds them equal).
const MaxRepoConfigBytes = 64 << 10

// ApplyProjectConfig approves the text of a repository's `.smith.yaml` for
// the project. The daemon parses it strictly; it applies to sandboxes
// bound from then on.
func ApplyProjectConfig(ctx context.Context, s *Session, project, config string) (*Project, error) {
	return changeProject(ctx, s, controlapi.MethodProjectAuthApply, controlapi.ProjectApplyParams{Name: project, Config: config})
}

// AuthStep is one rule the resolver went through (auth.Step).
type AuthStep struct {
	Rule      string `json:"rule"`
	Candidate string `json:"candidate,omitempty"`
	Outcome   string `json:"outcome"`
}

// AuthExplanation says how the auth profile of an agent of a project
// would be chosen and authorized (auth.Explanation).
type AuthExplanation struct {
	Agent         string     `json:"agent"`
	Project       string     `json:"project,omitempty"`
	HostGrants    []string   `json:"host_grants"`
	GitForge      []string   `json:"git_forge,omitempty"`
	RepoAllowed   []string   `json:"repo_allowed,omitempty"`
	Effective     []string   `json:"effective_allowed"`
	Steps         []AuthStep `json:"steps"`
	Selected      string     `json:"selected,omitempty"`
	Source        string     `json:"source,omitempty"`
	Code          string     `json:"code,omitempty"`
	SwitchOptions []string   `json:"switch_candidates,omitempty"`
	Warnings      []string   `json:"warnings,omitempty"`
}

// ExplainProjectAuth runs the resolver for an agent of a project and
// returns its steps. It changes nothing and reads no credential.
func ExplainProjectAuth(ctx context.Context, s *Session, project, agent string) (*AuthExplanation, error) {
	var out AuthExplanation
	err := s.Call(ctx, controlapi.MethodProjectAuthExplain, controlapi.ProjectExplainParams{Name: project, Agent: agent}, &out, nil, readTimeout)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Rotation strategies of a project (store.RotationBest and its sibling; a
// test holds them equal).
const (
	RotationBest         = "best"
	RotationConsumeFirst = "consume-first"
)
