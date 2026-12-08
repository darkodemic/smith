package project

import (
	"context"
	"fmt"
	"strings"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// grantAgent settles the agent of a grant (ADR-0015 Decision 2). A
// git-forge profile is granted to the sandbox as a whole (auth.AgentAny),
// so --agent must be omitted. Every other profile is an agent credential
// whose agent is inferred from the agents the profile serves (served, from
// auth.Service.AgentsOf) when there is exactly one. An explicit --agent is an override
// and is taken as given: it is how a type that could serve several agents
// chooses, and how a test adapter is handed a real-typed credential.
func grantAgent(agent string, prof *store.AuthProfile, served []string) (string, error) {
	if auth.IsGitForge(prof) {
		switch agent {
		case "", auth.AgentAny:
			return auth.AgentAny, nil
		}
		return "", ops.Newf(ops.CategoryInvalidInput, "git-forge profile %s is granted to the sandbox as a whole, not to agent %s", prof.Alias, agent).
			WithRemediation("drop --agent: git and gh read the token from the staged credential, no agent process receives it")
	}
	kind := auth.KindOf(prof)
	switch agent {
	case "":
		switch len(served) {
		case 1:
			return served[0], nil
		case 0:
			return "", ops.Newf(ops.CategoryInvalidInput, "cannot infer the agent of profile %s: a %s profile serves no known agent", prof.Alias, kind).
				WithRemediation("name the agent with --agent NAME")
		}
		return "", ops.Newf(ops.CategoryInvalidInput, "profile %s (%s) can serve several agents: %s", prof.Alias, kind, strings.Join(served, ", ")).
			WithRemediation("choose one with --agent NAME")
	case auth.AgentAny:
		return "", ops.Newf(ops.CategoryInvalidInput, "profile %s is an agent credential and cannot be granted sandbox-wide", prof.Alias).
			WithRemediation("drop --agent: the agent is inferred from the profile type")
	}
	if !auth.ValidAlias(agent) {
		return "", ops.New(ops.CategoryInvalidInput, "agent name is not valid")
	}
	return agent, nil
}

// checkWorkflows refuses a git-forge grant when the project requires the
// Workflows permission and the token was created without it. The
// permission is baked into the token at creation, so the fix is a new
// profile, not a flag on the grant.
func (s *Service) checkWorkflows(ctx context.Context, p *store.Project, prof *store.AuthProfile) error {
	if !p.RequiresWorkflows || !auth.IsGitForge(prof) {
		return nil
	}
	spec, err := s.auth.GitForgeOf(ctx, prof)
	if err != nil {
		return err
	}
	if spec.Forge != gitforge.ForgeGitHub {
		// GitLab has no scope that narrows CI configuration; the token can
		// always push .gitlab-ci.yml, so the requirement is met by nature.
		return nil
	}
	if gitforge.HasPermission(spec.Permissions, gitforge.WorkflowsWrite) {
		return nil
	}
	return ops.Newf(ops.CategoryPolicy, "project %s requires the Workflows permission, and profile %s was created without it (no %s)", p.Name, prof.Alias, gitforge.WorkflowsWrite).
		WithCode(auth.CodePolicyDenied).
		WithRemediation(fmt.Sprintf("the permission is fixed when the token is created: register a new profile with `smith auth add ALIAS --type git-forge --host %s --allow-workflows ...`, then grant that one", spec.Host))
}

// SetRequiresWorkflows records whether the project's git token must carry
// the Workflows permission. Existing grants are not re-checked: the flag
// gates future `project auth allow` calls.
func (s *Service) SetRequiresWorkflows(ctx context.Context, name string, required bool) (*View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.ByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if p.RequiresWorkflows != required {
		p.RequiresWorkflows = required
		p.UpdatedAt = s.now()
		if err := s.store.UpdateProject(ctx, p); err != nil {
			return nil, err
		}
	}
	return s.view(ctx, p)
}

// GitForgeGrants returns the live, enabled git-forge profiles granted
// sandbox-wide to a project, in alias order. Disabled or removed profiles
// are left out, so disabling a profile takes its token out of the next
// staging.
func (s *Service) GitForgeGrants(ctx context.Context, projectID string) ([]*store.AuthProfile, error) {
	grants, err := s.store.ProjectGrants(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var out []*store.AuthProfile
	for _, g := range grants {
		if g.Agent != auth.AgentAny {
			continue
		}
		prof, err := s.store.GetAuthProfile(ctx, g.ProfileID)
		if err != nil {
			if ops.CategoryOf(err) == ops.CategoryNotFound {
				continue
			}
			return nil, err
		}
		if prof.RemovedAt != nil || !prof.Enabled || !auth.IsGitForge(prof) {
			continue
		}
		out = append(out, prof)
	}
	sortProfiles(out)
	return out, nil
}

func sortProfiles(list []*store.AuthProfile) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j-1].Alias > list[j].Alias; j-- {
			list[j-1], list[j] = list[j], list[j-1]
		}
	}
}
