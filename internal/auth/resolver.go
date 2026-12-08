package auth

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Binding sources, in resolution order (specification 9.4).
const (
	SourceCLIOverride     = "cli-override"
	SourceSandboxOverride = "sandbox-override"
	SourceProjectDefault  = "project-default"
	SourceRepoDefault     = "repo-default"
	SourceGlobalDefault   = "global-default"
	// SourceRotation marks a sandbox binding that account rotation wrote
	// (ADR-0026 D8), not the operator. It resolves like a sandbox override
	// but softly: when the profile it names is gone or no longer granted,
	// resolution falls through to the project rules instead of failing,
	// since nobody chose that profile by hand.
	SourceRotation = "rotation"
)

// RepoAuth is the approved repo request for one agent (`.smith.yaml`).
type RepoAuth struct {
	// Default is the alias the repo asks for.
	Default string
	// Allowed narrows the host grants when Restricted is set; an empty
	// restricted list allows nothing.
	Allowed    []string
	Restricted bool
	// SwitchCandidates order suggestions in the UI; they grant nothing.
	SwitchCandidates []string
}

// ResolveInput is everything the resolver may consider. Secrets are not part
// of it; authorization happens before any secret is read.
type ResolveInput struct {
	Agent string
	// Explicit is the CLI --auth-profile alias.
	Explicit string
	// ResetDefault ignores the sandbox override (--default).
	ResetDefault bool
	// Sandbox is the existing binding, nil when none.
	Sandbox *store.SandboxAuthBinding
	// Project is the trusted project of the sandbox, nil when unknown.
	Project *store.Project
	Grants  []*store.ProjectGrant
	// Repo is the approved repo request, nil when absent or unapproved.
	Repo *RepoAuth
	// GlobalDefault is the profile id configured for the agent, "" for none.
	GlobalDefault string
}

// Step is one line of the explanation.
type Step struct {
	Rule      string `json:"rule"`
	Candidate string `json:"candidate,omitempty"`
	Outcome   string `json:"outcome"`
}

// Explanation shows how a decision was reached.
type Explanation struct {
	Agent      string   `json:"agent"`
	Project    string   `json:"project,omitempty"`
	HostGrants []string `json:"host_grants"`
	// GitForge lists the sandbox-wide git-forge grants of the project. They
	// never select an agent credential; they are shown so that `explain`
	// accounts for every grant the project holds.
	GitForge      []string `json:"git_forge,omitempty"`
	RepoAllowed   []string `json:"repo_allowed,omitempty"`
	Effective     []string `json:"effective_allowed"`
	Steps         []Step   `json:"steps"`
	Selected      string   `json:"selected,omitempty"`
	Source        string   `json:"source,omitempty"`
	Code          string   `json:"code,omitempty"`
	SwitchOptions []string `json:"switch_candidates,omitempty"`
	// Warnings are what would go wrong at a create or launch with the
	// selected profile although the resolution succeeded, such as a start
	// model the gateway route does not map (T-0024).
	Warnings []string `json:"warnings,omitempty"`
}

// Binding is an authorized selection.
type Binding struct {
	Profile        *store.AuthProfile
	Route          *store.Route
	Source         string
	PolicyRevision int
}

type candidate struct {
	source string
	alias  string // set when the candidate is an alias
	id     string // set when the candidate is a profile id
	// hard means a denial is an error rather than a skip.
	hard bool
}

// Resolve applies the specification order and authorizes the selection:
// explicit CLI override, existing sandbox override (unless reset), trusted
// project default, approved repo default, global default when the project
// allows it. Denied high-priority candidates fail closed instead of falling
// back; only the global default is skipped when not granted.
func (s *Service) Resolve(ctx context.Context, in ResolveInput) (*Binding, *Explanation, error) {
	ex := &Explanation{Agent: in.Agent, HostGrants: []string{}, Effective: []string{}}
	if in.Project != nil {
		ex.Project = in.Project.Name
	}
	if in.Repo != nil {
		ex.SwitchOptions = in.Repo.SwitchCandidates
	}
	// Host grants for the agent. Sandbox-wide grants (AgentAny) are listed
	// separately and never become an agent credential.
	grantByID := map[string]*store.ProjectGrant{}
	for _, g := range in.Grants {
		if g.Agent == in.Agent {
			grantByID[g.ProfileID] = g
			continue
		}
		if g.Agent == AgentAny {
			if p, err := s.store.GetAuthProfile(ctx, g.ProfileID); err == nil && p.RemovedAt == nil {
				ex.GitForge = append(ex.GitForge, p.Alias)
			}
		}
	}
	sort.Strings(ex.GitForge)
	aliasOf := map[string]string{}
	idOf := map[string]string{}
	for id := range grantByID {
		p, err := s.store.GetAuthProfile(ctx, id)
		if err != nil {
			return nil, ex, err
		}
		aliasOf[id] = p.Alias
		idOf[p.Alias] = id
		ex.HostGrants = append(ex.HostGrants, p.Alias)
	}
	sort.Strings(ex.HostGrants)
	// Effective = host INTERSECT repo restriction.
	effective := map[string]bool{}
	for id := range grantByID {
		effective[id] = true
	}
	if in.Repo != nil && in.Repo.Restricted {
		ex.RepoAllowed = append([]string{}, in.Repo.Allowed...)
		restricted := map[string]bool{}
		for _, alias := range in.Repo.Allowed {
			restricted[alias] = true
		}
		for id := range effective {
			if !restricted[aliasOf[id]] {
				delete(effective, id)
			}
		}
	}
	for id := range effective {
		ex.Effective = append(ex.Effective, aliasOf[id])
	}
	sort.Strings(ex.Effective)

	var cands []candidate
	if in.Explicit != "" {
		cands = append(cands, candidate{source: SourceCLIOverride, alias: in.Explicit, hard: true})
	}
	if in.Sandbox != nil && !in.ResetDefault {
		source, hard := SourceSandboxOverride, true
		if in.Sandbox.Source == SourceRotation {
			source, hard = SourceRotation, false
		}
		cands = append(cands, candidate{source: source, id: in.Sandbox.ProfileID, hard: hard})
	}
	for _, g := range in.Grants {
		if g.Agent == in.Agent && g.Default {
			cands = append(cands, candidate{source: SourceProjectDefault, id: g.ProfileID, hard: true})
			break
		}
	}
	if in.Repo != nil && in.Repo.Default != "" {
		cands = append(cands, candidate{source: SourceRepoDefault, alias: in.Repo.Default, hard: true})
	}
	if in.GlobalDefault != "" {
		cands = append(cands, candidate{source: SourceGlobalDefault, id: in.GlobalDefault, hard: false})
	}
	for _, c := range cands {
		var p *store.AuthProfile
		var err error
		if c.alias != "" {
			p, err = s.store.GetAuthProfileByAlias(ctx, c.alias)
		} else {
			p, err = s.store.GetAuthProfile(ctx, c.id)
			if err == nil && p.RemovedAt != nil {
				err = ops.New(ops.CategoryNotFound, "removed")
			}
		}
		if err != nil {
			name := c.alias
			if name == "" {
				name = c.id
			}
			ex.Steps = append(ex.Steps, Step{Rule: c.source, Candidate: name, Outcome: "profile does not exist"})
			if c.hard {
				ex.Code = CodeProfileNotFound
				return nil, ex, ops.Newf(ops.CategoryNotFound, "auth profile %s from %s does not exist", name, c.source).WithCode(CodeProfileNotFound).
					WithRemediation("register the profile with `smith auth add` or choose another with --auth-profile")
			}
			continue
		}
		outcome, code, remediation := s.authorize(in, p, grantByID, effective)
		ex.Steps = append(ex.Steps, Step{Rule: c.source, Candidate: p.Alias, Outcome: outcome})
		if code == "" {
			bind := &Binding{Profile: p, Source: c.source}
			if in.Project != nil {
				bind.PolicyRevision = in.Project.PolicyRevision
			}
			if p.Type == TypeAPIKey {
				// A gateway serves an agent through the route of the
				// agent's protocol (ADR-0032 D1); without one the profile
				// cannot serve it, and the launch fails closed.
				rt, err := s.routeForAgent(ctx, p, in.Agent)
				if err != nil {
					ex.Steps = append(ex.Steps, Step{Rule: c.source, Candidate: p.Alias, Outcome: ops.Coerce(err).Message})
					ex.Code = CodeProviderUnsupp
					return nil, ex, err
				}
				bind.Route = rt
			}
			ex.Selected = p.Alias
			ex.Source = c.source
			return bind, ex, nil
		}
		if c.hard {
			ex.Code = code
			cat := ops.CategoryPolicy
			if code == CodeProfileDisabled {
				cat = ops.CategoryPrecondition
			}
			return nil, ex, ops.Newf(cat, "auth profile %s (%s): %s", p.Alias, c.source, outcome).WithCode(code).WithRemediation(remediation)
		}
	}
	ex.Code = CodeProfileRequired
	remediation := "pass --auth-profile ALIAS or grant a profile with `smith project auth allow PROJECT PROFILE`; the first grant for an agent is its project default"
	if in.Project == nil {
		remediation = "register the project with `smith project add` and grant a profile; a global default never applies to an unknown project"
	}
	return nil, ex, ops.Newf(ops.CategoryPrecondition, "no auth profile is selected for agent %s", in.Agent).WithCode(CodeProfileRequired).WithRemediation(remediation)
}

// authorize checks one candidate against the host policy. It returns the
// human outcome, a stable code ("" when allowed) and a remediation.
func (s *Service) authorize(in ResolveInput, p *store.AuthProfile, grants map[string]*store.ProjectGrant, effective map[string]bool) (string, string, string) {
	if in.Project == nil {
		return "no trusted project: nothing is authorized", CodeProjectNotAuth, "register and approve the project with `smith project add` and `smith project auth allow`"
	}
	if p.Type == TypeGitForge {
		return "git-forge profiles supply git and gh inside the sandbox, not an agent credential", CodePolicyDenied,
			"pick an agent credential profile (claude-subscription or anthropic-gateway) for --auth-profile; the git token is staged from the project's git-forge grant on its own"
	}
	g, granted := grants[p.ID]
	if !granted {
		return "not granted to project " + in.Project.Name, CodePolicyDenied, "grant it with `smith project auth allow " + in.Project.Name + " " + p.Alias + "`"
	}
	if !effective[p.ID] {
		return "granted by the host but excluded by the repo allowlist", CodePolicyDenied, "widen allowed_auth_profiles in .smith.yaml and approve it again with `smith project auth apply`"
	}
	// MetadataRevision moves only when a mutation changes what a grant
	// approved: the profile's kind or its route. No mutation does today
	// (expiry and git identity keep the revision on purpose), so this
	// branch waits for the first one; it must not be removed with the
	// field, or `auth set --base-url` would one day skip re-approval.
	if g.ProfileRevision != p.MetadataRevision {
		return fmt.Sprintf("profile metadata changed (revision %d, approved %d); re-approval required", p.MetadataRevision, g.ProfileRevision), CodePolicyDenied,
			"review the profile and run `smith project auth allow` again to approve the new revision"
	}
	if !p.Enabled {
		return "profile is disabled", CodeProfileDisabled, "enable it with `smith auth enable " + p.Alias + "` or pick another profile"
	}
	return "allowed", "", ""
}

// FormatExplanation renders the explanation for humans.
func FormatExplanation(ex *Explanation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "agent %s", ex.Agent)
	if ex.Project != "" {
		fmt.Fprintf(&b, ", project %s", ex.Project)
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "host grants: %s\n", orNone(ex.HostGrants))
	if len(ex.GitForge) > 0 {
		fmt.Fprintf(&b, "git credentials (sandbox-wide): %s\n", strings.Join(ex.GitForge, ", "))
	}
	if ex.RepoAllowed != nil {
		fmt.Fprintf(&b, "repo allowlist: %s\n", orNone(ex.RepoAllowed))
	}
	fmt.Fprintf(&b, "effective: %s\n", orNone(ex.Effective))
	for _, st := range ex.Steps {
		fmt.Fprintf(&b, "  %-17s %-24s %s\n", st.Rule, st.Candidate, st.Outcome)
	}
	if ex.Selected != "" {
		fmt.Fprintf(&b, "selected: %s (%s)\n", ex.Selected, ex.Source)
	} else {
		fmt.Fprintf(&b, "selected: none (%s)\n", ex.Code)
	}
	for _, w := range ex.Warnings {
		fmt.Fprintf(&b, "warning: %s\n", w)
	}
	return b.String()
}

func orNone(list []string) string {
	if len(list) == 0 {
		return "(none)"
	}
	return strings.Join(list, ", ")
}
