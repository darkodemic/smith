package auth

import (
	"context"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

type fixture struct {
	s       *Service
	st      *store.Store
	project *store.Project
	work    *View
	litellm *View
	pers    *View
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	s, st := newService(t)
	f := &fixture{s: s, st: st}
	var err error
	if f.work, err = s.Add(ctx, AddRequest{Alias: "claude-work", Kind: TypeClaudeSubscription, Secret: []byte("w")}); err != nil {
		t.Fatal(err)
	}
	if f.litellm, err = s.Add(ctx, AddRequest{Alias: "litellm-work", Kind: KindAnthropicGateway, Gateway: gateway("https://llm.company.example"), Secret: []byte("k")}); err != nil {
		t.Fatal(err)
	}
	if f.pers, err = s.Add(ctx, AddRequest{Alias: "claude-personal", Kind: TypeClaudeSubscription, Secret: []byte("p")}); err != nil {
		t.Fatal(err)
	}
	f.project = &store.Project{ID: "p1", Name: "company-product", TrustDomain: "work", PolicyRevision: 3, CreatedAt: s.now(), UpdatedAt: s.now()}
	if err := st.CreateProject(ctx, f.project); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) grant(t *testing.T, alias string, def bool) *store.ProjectGrant {
	t.Helper()
	p, err := f.s.ByAlias(context.Background(), alias)
	if err != nil {
		t.Fatal(err)
	}
	return &store.ProjectGrant{ProjectID: f.project.ID, Agent: "claude", ProfileID: p.ID, ProfileRevision: p.MetadataRevision, Default: def, CreatedAt: f.s.now()}
}

func TestResolutionOrderIsDeterministic(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	grants := []*store.ProjectGrant{f.grant(t, "claude-work", false), f.grant(t, "litellm-work", false)}
	// Repo default only.
	repo := &RepoAuth{Default: "litellm-work"}
	b, ex, err := f.s.Resolve(ctx, ResolveInput{Agent: "claude", Project: f.project, Grants: grants, Repo: repo, GlobalDefault: f.pers.ID})
	if err != nil || b.Profile.Alias != "litellm-work" || b.Source != SourceRepoDefault || b.Route == nil || b.PolicyRevision != 3 {
		t.Fatalf("repo default = %+v %v\n%s", b, err, FormatExplanation(ex))
	}
	// Project default beats the repo default.
	grants[0].Default = true
	b, _, _ = f.s.Resolve(ctx, ResolveInput{Agent: "claude", Project: f.project, Grants: grants, Repo: repo})
	if b.Profile.Alias != "claude-work" || b.Source != SourceProjectDefault {
		t.Fatalf("project default = %+v", b)
	}
	// Sandbox override beats the project default; --default resets it.
	sess := &store.SandboxAuthBinding{SandboxID: "s", Agent: "claude", ProfileID: f.litellm.ID, Source: SourceCLIOverride}
	b, _, _ = f.s.Resolve(ctx, ResolveInput{Agent: "claude", Sandbox: sess, Project: f.project, Grants: grants, Repo: repo})
	if b.Profile.Alias != "litellm-work" || b.Source != SourceSandboxOverride {
		t.Fatalf("sandbox override = %+v", b)
	}
	b, _, _ = f.s.Resolve(ctx, ResolveInput{Agent: "claude", Sandbox: sess, ResetDefault: true, Project: f.project, Grants: grants, Repo: repo})
	if b.Profile.Alias != "claude-work" || b.Source != SourceProjectDefault {
		t.Fatalf("--default = %+v", b)
	}
	// Explicit CLI beats everything.
	b, ex, err = f.s.Resolve(ctx, ResolveInput{Agent: "claude", Explicit: "litellm-work", Sandbox: sess, Project: f.project, Grants: grants, Repo: repo})
	if err != nil || b.Source != SourceCLIOverride || ex.Selected != "litellm-work" {
		t.Fatalf("explicit = %+v %v", b, err)
	}
	// Global default applies only when granted (C07 shape) and explains why.
	grants[0].Default = false
	_, ex, err = f.s.Resolve(ctx, ResolveInput{Agent: "claude", Project: f.project, Grants: grants, GlobalDefault: f.pers.ID})
	if ops.CodeOf(err) != CodeProfileRequired || ex.Code != CodeProfileRequired || !strings.Contains(FormatExplanation(ex), "claude-personal") {
		t.Fatalf("ungranted global default = %v\n%s", err, FormatExplanation(ex))
	}
	grants = append(grants, f.grant(t, "claude-personal", false))
	b, _, err = f.s.Resolve(ctx, ResolveInput{Agent: "claude", Project: f.project, Grants: grants, GlobalDefault: f.pers.ID})
	if err != nil || b.Source != SourceGlobalDefault {
		t.Fatalf("granted global default = %+v %v", b, err)
	}
}

func TestDeniedCandidatesFailClosed(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	grants := []*store.ProjectGrant{f.grant(t, "claude-work", true)}
	// C06: forbidden explicit profile, no silent fallback to the default.
	_, ex, err := f.s.Resolve(ctx, ResolveInput{Agent: "claude", Explicit: "claude-personal", Project: f.project, Grants: grants})
	if ops.CodeOf(err) != CodePolicyDenied || ex.Selected != "" {
		t.Fatalf("forbidden explicit = %v %+v", err, ex)
	}
	if _, _, err := f.s.Resolve(ctx, ResolveInput{Agent: "claude", Explicit: "ghost", Project: f.project, Grants: grants}); ops.CodeOf(err) != CodeProfileNotFound {
		t.Fatalf("unknown explicit = %v", err)
	}
	// C07: unknown project: nothing is authorized, even with a global default.
	_, ex, err = f.s.Resolve(ctx, ResolveInput{Agent: "claude", GlobalDefault: f.work.ID})
	if ops.CodeOf(err) != CodeProfileRequired || len(ex.Effective) != 0 {
		t.Fatalf("unknown project = %v %+v", err, ex)
	}
	if _, _, err := f.s.Resolve(ctx, ResolveInput{Agent: "claude", Explicit: "claude-work"}); ops.CodeOf(err) != CodeProjectNotAuth {
		t.Fatalf("explicit without project = %v", err)
	}
	// C10 shape: repo restriction is an intersection; empty allows nothing.
	repo := &RepoAuth{Default: "claude-work", Allowed: []string{"claude-personal"}, Restricted: true}
	_, ex, err = f.s.Resolve(ctx, ResolveInput{Agent: "claude", Project: f.project, Grants: grants, Repo: repo})
	if ops.CodeOf(err) != CodePolicyDenied || len(ex.Effective) != 0 {
		t.Fatalf("repo cannot widen = %v %+v", err, ex)
	}
	empty := &RepoAuth{Restricted: true}
	_, ex, err = f.s.Resolve(ctx, ResolveInput{Agent: "claude", Project: f.project, Grants: grants, Repo: empty})
	if ops.CodeOf(err) != CodePolicyDenied || len(ex.Effective) != 0 {
		t.Fatalf("empty allowlist must allow nothing = %v %+v", err, ex)
	}
	// Sandbox override to a profile the project no longer grants fails closed.
	sess := &store.SandboxAuthBinding{SandboxID: "s", Agent: "claude", ProfileID: f.litellm.ID}
	if _, _, err := f.s.Resolve(ctx, ResolveInput{Agent: "claude", Sandbox: sess, Project: f.project, Grants: grants}); ops.CodeOf(err) != CodePolicyDenied {
		t.Fatalf("revoked sandbox binding = %v", err)
	}
	// Disabled profile.
	if _, _, err := f.s.SetEnabled(ctx, "claude-work", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.Resolve(ctx, ResolveInput{Agent: "claude", Project: f.project, Grants: grants}); ops.CodeOf(err) != CodeProfileDisabled {
		t.Fatalf("disabled default = %v", err)
	}
	if _, _, err := f.s.SetEnabled(ctx, "claude-work", true); err != nil {
		t.Fatal(err)
	}
	// C13: a metadata revision change invalidates the approval.
	p, _ := f.s.ByAlias(ctx, "claude-work")
	p.MetadataRevision++
	if err := f.st.UpdateAuthProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.Resolve(ctx, ResolveInput{Agent: "claude", Project: f.project, Grants: grants}); ops.CodeOf(err) != CodePolicyDenied || !strings.Contains(err.Error(), "re-approval") {
		t.Fatalf("stale grant = %v", err)
	}
	// Removed profile referenced by a grant is not found.
	if _, err := f.s.Remove(ctx, "claude-work", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.Resolve(ctx, ResolveInput{Agent: "claude", Project: f.project, Grants: grants}); ops.CodeOf(err) != CodeProfileNotFound {
		t.Fatalf("removed default = %v", err)
	}
}
