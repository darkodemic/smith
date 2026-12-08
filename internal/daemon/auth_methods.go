package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/repos"
	"github.com/darkodemic/smith/internal/store"
)

// registerAuthMethods wires the auth profile and project methods. The
// operator behind the SSH relay is the same owner, so both roles may manage
// profiles (specification 7.1 step 5); a sandbox SSH user never reaches the
// control socket at all. Secret-carrying methods are sensitive: their
// parameters are neither logged nor journalled.
func (d *Daemon) registerAuthMethods() {
	both := control.WithRoles(control.RoleOperator, control.RoleRemoteOperator)
	d.server.Handle(controlapi.MethodAuthAdd, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthAddParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		req := auth.AddRequest{Alias: p.Alias, Kind: p.Kind, Protocol: p.Protocol, AccountLabel: p.AccountLabel, Secret: []byte(p.Secret), SetDefault: p.SetDefault,
			Credential: p.Credential, FromHost: p.FromHost}
		if p.BaseURL != "" || len(p.Models) > 0 {
			req.Gateway = &auth.GatewaySpec{BaseURL: p.BaseURL, UpstreamDeclared: p.Upstream, TrustDomain: p.TrustDomain, Models: p.Models, DisableExperimentalBetas: p.DisableExperimentalBetas}
		}
		if g := p.GitForge; g != nil {
			req.GitForge = &auth.GitForgeSpec{Host: g.Host, Forge: g.Forge, Owner: g.Owner, Username: g.Username, Repos: g.Repos, Permissions: g.Permissions, ExpiresAt: g.ExpiresAt,
				GitName: g.GitName, GitEmail: g.GitEmail}
			req.NoSigning = g.NoSigning
		}
		return d.auth.Add(ctx, req)
	}, both, control.Sensitive())
	d.server.Handle(controlapi.MethodAuthImport, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthImportParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		v, active, err := d.auth.Import(ctx, p.Alias, []byte(p.Secret))
		if err != nil {
			return nil, err
		}
		if p.ExpiresAt != nil {
			if v, err = d.auth.SetGitForgeExpiry(ctx, p.Alias, *p.ExpiresAt); err != nil {
				return nil, err
			}
		}
		res := mutation(v, active)
		// A rotated git token reaches running sandboxes at once (ADR-0015).
		d.restageGitForge(ctx, call, v, &res)
		return res, nil
	}, both, control.Sensitive())
	d.server.Handle(controlapi.MethodAuthList, func(ctx context.Context, call *control.Call) (any, error) {
		return d.auth.List(ctx)
	}, both)
	d.server.Handle(controlapi.MethodAuthUsage, func(ctx context.Context, call *control.Call) (any, error) {
		return d.auth.Usage(ctx)
	}, both)
	d.server.Handle(controlapi.MethodAuthUsageHistory, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.UsageHistoryParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.auth.UsageHistory(ctx, p.Since, p.By)
	}, both)
	d.server.Handle(controlapi.MethodAuthInspect, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthAliasParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.auth.Inspect(ctx, p.Alias)
	}, both)
	d.server.Handle(controlapi.MethodAuthCheck, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthCheckParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		checks, err := d.auth.Check(ctx, p.Alias)
		if err != nil || !p.Probe {
			return checks, err
		}
		probe, err := d.auth.Probe(ctx, p.Alias)
		if err != nil {
			return nil, err
		}
		return append(checks, probe...), nil
	}, both)
	d.server.Handle(controlapi.MethodAuthGatewayModels, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthGatewayModelsParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		models, err := d.auth.GatewayModels(ctx, p.BaseURL, p.Secret)
		if err != nil {
			return nil, err
		}
		return controlapi.AuthGatewayModelsResult{Models: models}, nil
	}, both)
	d.server.Handle(controlapi.MethodAuthRename, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthRenameParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.auth.Rename(ctx, p.Alias, p.NewAlias)
	}, both)
	d.server.Handle(controlapi.MethodAuthSet, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthSetParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		id, err := gitident.New(p.GitName, p.GitEmail)
		identity := id != nil || p.ClearGitIdentity
		others := p.Rotation != nil || p.DisableExperimentalBetas != nil || p.Signing != nil || p.SigningKeyID != ""
		switch {
		case err != nil:
			return nil, err
		case !identity && !others:
			return nil, ops.New(ops.CategoryInvalidInput, "nothing to change").WithRemediation("pass --git-name and --git-email, --no-git-identity, --signing|--no-signing, --rotation on|off, or --disable-experimental-betas|--keep-experimental-betas")
		case (p.Signing != nil || p.SigningKeyID != "") && (identity || p.Rotation != nil || p.DisableExperimentalBetas != nil):
			return nil, ops.New(ops.CategoryInvalidInput, "a signing key change goes alone; pass one change at a time")
		case p.Signing != nil && p.SigningKeyID != "":
			return nil, ops.New(ops.CategoryInvalidInput, "a signing key cannot be made and registered in one call")
		case id != nil && p.ClearGitIdentity:
			return nil, ops.New(ops.CategoryInvalidInput, "an identity cannot be set and cleared at once")
		case p.Rotation != nil && (id != nil || p.ClearGitIdentity || p.DisableExperimentalBetas != nil):
			return nil, ops.New(ops.CategoryInvalidInput, "--rotation applies to a claude.ai login, a git identity to a git-forge profile and the experimental betas to a gateway; pass one of them")
		case p.DisableExperimentalBetas != nil && (id != nil || p.ClearGitIdentity):
			return nil, ops.New(ops.CategoryInvalidInput, "the experimental betas apply to a gateway and a git identity to a git-forge profile; pass one of them")
		}
		if p.DisableExperimentalBetas != nil {
			v, err := d.auth.SetExperimentalBetas(ctx, p.Alias, *p.DisableExperimentalBetas)
			if err != nil {
				return nil, err
			}
			return mutation(v, nil), nil
		}
		if p.Rotation != nil {
			v, err := d.auth.SetRotation(ctx, p.Alias, *p.Rotation)
			if err != nil {
				return nil, err
			}
			return mutation(v, nil), nil
		}
		if p.SigningKeyID != "" {
			// A registration changes nothing in a sandbox: no re-staging.
			v, err := d.auth.SetSigningRegistered(ctx, p.Alias, p.SigningKeyID)
			if err != nil {
				return nil, err
			}
			return mutation(v, nil), nil
		}
		if p.Signing != nil {
			v, err := d.auth.SetSigning(ctx, p.Alias, *p.Signing)
			if err != nil {
				return nil, err
			}
			res := mutation(v, nil)
			// Running sandboxes get the key, or lose it, at once (ADR-0035 D3).
			d.restageGitForge(ctx, call, v, &res)
			return res, nil
		}
		v, err := d.auth.SetGitIdentity(ctx, p.Alias, id)
		if err != nil {
			return nil, err
		}
		res := mutation(v, nil)
		// Running sandboxes of projects that grant the profile get the new
		// identity at once, through the same pass as a rotated token.
		d.restageGitForge(ctx, call, v, &res)
		return res, nil
	}, both)
	for _, m := range []struct {
		method  string
		enabled bool
	}{{controlapi.MethodAuthEnable, true}, {controlapi.MethodAuthDisable, false}} {
		m := m
		d.server.Handle(m.method, func(ctx context.Context, call *control.Call) (any, error) {
			var p controlapi.AuthAliasParams
			if err := call.Params(&p); err != nil {
				return nil, err
			}
			v, active, err := d.auth.SetEnabled(ctx, p.Alias, m.enabled)
			if err != nil {
				return nil, err
			}
			res := mutation(v, active)
			// Disabling a git-forge profile takes its token out of running
			// sandboxes; enabling puts it back.
			d.restageGitForge(ctx, call, v, &res)
			return res, nil
		}, both)
	}
	d.server.Handle(controlapi.MethodAuthRemove, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthAliasParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		before, err := d.auth.Inspect(ctx, p.Alias)
		if err != nil {
			return nil, err
		}
		removed, err := d.auth.Remove(ctx, p.Alias, p.Force)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"removed": p.Alias}
		if removed.Revoked {
			out["revoked"] = true
		}
		if removed.RevokeError != "" {
			out["revoke_error"] = removed.RevokeError
		}
		if before.Kind == auth.TypeGitForge {
			var res controlapi.AuthMutationResult
			d.restageGitForge(ctx, call, before, &res)
			if len(res.RestagedSandboxes) > 0 {
				out["restaged_sandboxes"] = res.RestagedSandboxes
			}
			if len(res.RestageErrors) > 0 {
				out["restage_errors"] = res.RestageErrors
			}
		}
		return out, nil
	}, both)
	d.server.Handle(controlapi.MethodAuthDefaultSet, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthDefaultParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		if err := d.auth.SetDefault(ctx, p.Agent, p.Alias); err != nil {
			return nil, err
		}
		return d.auth.Defaults(ctx)
	}, both)
	d.server.Handle(controlapi.MethodAuthDefaultClear, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.AuthDefaultParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		if err := d.auth.ClearDefault(ctx, p.Agent); err != nil {
			return nil, err
		}
		return d.auth.Defaults(ctx)
	}, both)
	d.server.Handle(controlapi.MethodAuthDefaultList, func(ctx context.Context, call *control.Call) (any, error) {
		return d.auth.Defaults(ctx)
	}, both)

	d.server.Handle(controlapi.MethodProjectAdd, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ProjectAddParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		list := make([]repos.Spec, 0, len(p.Repos))
		for _, r := range p.Repos {
			list = append(list, repos.Spec{Name: r.Name, URL: r.URL, Ref: r.Ref, Primary: r.Primary})
		}
		return d.projects.AddRequiring(ctx, p.Name, p.TrustDomain, list, p.NoRepoLimit, p.RequiresWorkflows)
	}, both)
	// ADR-0015 M10b: edit a project's repository list after registration.
	d.server.Handle(controlapi.MethodProjectRepoAdd, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ProjectRepoAddParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.projects.RepoAdd(ctx, p.Name, repos.Spec{Name: p.Repo.Name, URL: p.Repo.URL, Ref: p.Repo.Ref}, p.Repo.Primary)
	}, both)
	d.server.Handle(controlapi.MethodProjectRepoRemove, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ProjectRepoRemoveParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.projects.RepoRemove(ctx, p.Name, p.RepoName)
	}, both)
	// ADR-0018 D2: create defaults. The agent must be one this daemon runs;
	// the project service only knows the shape of a name.
	d.server.Handle(controlapi.MethodProjectSet, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ProjectSetParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		if p.Agent != nil && *p.Agent != "" {
			if err := d.service.ValidateAdapter(*p.Agent); err != nil {
				return nil, err
			}
		}
		expect := project.Expect{Revision: p.ExpectRevision}
		if e := p.ExpectSettings; e != nil {
			expect.Settings = &project.Settings{
				Defaults: store.ProjectDefaults{Agent: e.Agent, Model: e.Model, Egress: e.Egress, Profile: e.Profile, Setup: e.Setup, Terminal: e.Terminal, MemoryMax: e.MemoryMax},
				Rotation: e.Rotation, AutoContinue: e.AutoContinue, RotationStrategy: e.RotationStrategy,
			}
		}
		return d.projects.SetDefaultsAt(ctx, expect, p.Name, project.DefaultsUpdate{Agent: p.Agent, Model: p.Model, Setup: p.Setup, Profile: p.Profile, Terminal: p.Terminal,
			Egress: p.Egress, MemoryMax: p.MemoryMax, Rotation: p.Rotation, AutoContinue: p.AutoContinue, RotationStrategy: p.RotationStrategy,
			Unset: p.Unset})
	}, both)
	d.server.Handle(controlapi.MethodProjectList, func(ctx context.Context, call *control.Call) (any, error) {
		return d.projects.List(ctx)
	}, both)
	d.server.Handle(controlapi.MethodProjectShow, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ProjectNameParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.projects.Show(ctx, p.Name)
	}, both)
	d.server.Handle(controlapi.MethodProjectAuthAllow, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ProjectGrantParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		res, err := d.projects.AllowAt(ctx, project.Expect{Revision: p.ExpectRevision, ProfileID: p.ExpectProfileID, ProfileRevision: p.ExpectProfileRevision}, p.Name, p.Agent, p.Alias, p.Default)
		if err != nil {
			return nil, err
		}
		d.restageGrantChange(ctx, call, p.Alias, res, false)
		return res, nil
	}, both)
	d.server.Handle(controlapi.MethodProjectAuthRevoke, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ProjectGrantParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		res, err := d.projects.RevokeAt(ctx, project.Expect{Revision: p.ExpectRevision, ProfileID: p.ExpectProfileID, ProfileRevision: p.ExpectProfileRevision}, p.Name, p.Agent, p.Alias)
		if err != nil {
			return nil, err
		}
		d.restageGrantChange(ctx, call, p.Alias, res, true)
		return res, nil
	}, both)
	d.server.Handle(controlapi.MethodProjectAuthApply, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ProjectApplyParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.projects.ApplyAt(ctx, p.ExpectRevision, p.Name, []byte(p.Config))
	}, both)
	d.server.Handle(controlapi.MethodProjectAuthExplain, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.ProjectExplainParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return d.projects.Explain(ctx, p.Name, p.Agent, p.Explicit)
	}, both)
}

func mutation(v *auth.View, active []*store.AgentExecution) controlapi.AuthMutationResult {
	res := controlapi.AuthMutationResult{Profile: v}
	for _, e := range active {
		res.ActiveExecutions = append(res.ActiveExecutions, e)
	}
	return res
}

// restageGrantChange follows a grant added to or taken from a project: for a
// git-forge profile the staged credential of every running sandbox of the
// project is rewritten at once, so a revoke takes the token out of the
// sandboxes now and an allow puts it in without waiting for a restart. The
// outcome lands in the result's notes, as the auth mutations report theirs.
// A revoke of any other credential names the agents of the project that
// still run with it: they keep it until they are resumed or switched, and
// the operator who takes a credential away must know that.
func (d *Daemon) restageGrantChange(ctx context.Context, call *control.Call, alias string, res *project.GrantResult, revoked bool) {
	if res == nil || alias == "" {
		return
	}
	v, err := d.auth.Inspect(ctx, alias)
	if err != nil || v == nil {
		return
	}
	if v.Kind != auth.TypeGitForge {
		if revoked {
			if holders := d.projectAgentsOn(ctx, v.ID, res.ID); len(holders) > 0 {
				res.Notes = append(res.Notes, fmt.Sprintf("%d running agent(s) of the project still hold the credential of %s: %s; they keep it until `smith agent resume` or `smith agent switch`",
					len(holders), alias, strings.Join(holders, ", ")))
			}
		}
		return
	}
	// The project is named explicitly: after a revoke it no longer grants
	// the profile, and its sandboxes are the ones to take the token from.
	r, err := d.service.RestageGitCredentials(ctx, opContext(call), v.ID, res.ID)
	if err != nil {
		res.Notes = append(res.Notes, "the staged git credential of the running sandboxes could not be rewritten: "+err.Error())
		return
	}
	if len(r.Sandboxes) > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("the git credential was re-staged in %d running sandbox(es): %s", len(r.Sandboxes), strings.Join(r.Sandboxes, ", ")))
	}
	res.Notes = append(res.Notes, r.Errors...)
}

// projectAgentsOn names the sandboxes of a project whose agents still run
// with the profile.
func (d *Daemon) projectAgentsOn(ctx context.Context, profileID, projectID string) []string {
	execs, err := d.store.ActiveExecutionsOfProfile(ctx, profileID)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range execs {
		sb, err := d.store.GetSandbox(ctx, e.SandboxID)
		if err != nil || (projectID != "" && sb.ProjectID != projectID) {
			continue
		}
		names = append(names, sb.Name)
	}
	return names
}

// restageGitForge rewrites the staged git credential of the running
// sandboxes that hold a grant of a git-forge profile after the profile
// changed (ADR-0015 M10a). Other profile kinds are untouched. Failures are
// reported in the result, not raised: the mutation itself succeeded.
func (d *Daemon) restageGitForge(ctx context.Context, call *control.Call, v *auth.View, res *controlapi.AuthMutationResult) {
	if v == nil || v.Kind != auth.TypeGitForge {
		return
	}
	r, err := d.service.RestageGitCredentials(ctx, opContext(call), v.ID)
	if err != nil {
		res.RestageErrors = append(res.RestageErrors, err.Error())
		return
	}
	res.RestagedSandboxes = r.Sandboxes
	res.RestageErrors = r.Errors
}
