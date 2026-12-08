package project

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/ops"
)

func addForge(t *testing.T, as *auth.Service, alias string, perms []string) {
	t.Helper()
	spec := &auth.GitForgeSpec{Host: "github.com", Repos: []string{"acme/api"}, Permissions: perms, ExpiresAt: time.Now().Add(30 * 24 * time.Hour)}
	if _, err := as.Add(context.Background(), auth.AddRequest{Alias: alias, Kind: auth.TypeGitForge, GitForge: spec, Secret: []byte("tok-" + alias)}); err != nil {
		t.Fatal(err)
	}
}

func TestGitForgeGrantsAreSandboxWideAndHonourRequiresWorkflows(t *testing.T) {
	ctx := context.Background()
	ps, as := services(t)
	addForge(t, as, "gh-plain", gitforge.DefaultPermissions(gitforge.ForgeGitHub, false))
	addForge(t, as, "gh-wf", gitforge.DefaultPermissions(gitforge.ForgeGitHub, true))
	if _, err := as.Add(ctx, auth.AddRequest{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: []byte("w")}); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.Add(ctx, "product", "work"); err != nil {
		t.Fatal(err)
	}
	// No agent: the git-forge grant lands on '*' without a note, the agent
	// credential is inferred to claude and, as the first claude grant,
	// becomes the project default on its own.
	v, err := ps.Allow(ctx, "product", "", "gh-plain", false)
	if err != nil || len(v.Grants) != 1 || v.Grants[0].Agent != auth.AgentAny || v.Grants[0].ProfileAlias != "gh-plain" || len(v.Notes) != 0 {
		t.Fatalf("git-forge grant = %+v %v", v, err)
	}
	v, err = ps.Allow(ctx, "product", "", "claude-work", false)
	if err != nil || len(v.Grants) != 2 || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "made the project default for claude") {
		t.Fatalf("inferred agent grant = %+v %v", v, err)
	}
	for _, g := range v.Grants {
		if g.ProfileAlias == "claude-work" && (g.Agent != auth.AgentClaude || !g.Default) {
			t.Fatalf("agent credential grant = %+v", g)
		}
	}
	// An explicit --agent is an override and lands where it says: the same
	// profile can be granted to another agent, which then has its own
	// default, without the claude grant changing.
	if _, err := ps.Allow(ctx, "product", "claude", "claude-work", false); err != nil {
		t.Fatalf("explicit matching agent = %v", err)
	}
	v, err = ps.Allow(ctx, "product", "codex", "claude-work", false)
	if err != nil || len(v.Grants) != 3 || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "made the project default for codex") {
		t.Fatalf("explicit other agent = %+v %v", v, err)
	}
	if v, err = ps.Revoke(ctx, "product", "codex", "claude-work"); err != nil || len(v.Grants) != 2 {
		t.Fatalf("revoke other agent = %+v %v", v, err)
	}
	// Naming an agent for a git token, or making it a default, is refused.
	if _, err := ps.Allow(ctx, "product", "claude", "gh-plain", false); ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(ops.Coerce(err).Remediation, "drop --agent") {
		t.Fatalf("git-forge with agent = %v", err)
	}
	if _, err := ps.Allow(ctx, "product", "", "gh-plain", true); ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "no default") {
		t.Fatalf("git-forge default = %v", err)
	}
	// A sandbox-wide grant of an agent credential makes no sense either.
	if _, err := ps.Allow(ctx, "product", auth.AgentAny, "claude-work", false); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("agent credential sandbox-wide = %v", err)
	}
	// Explain lists the git grant separately and still selects the agent's.
	ex, err := ps.Explain(ctx, "product", "claude", "")
	if err != nil || ex.Selected != "claude-work" || strings.Join(ex.GitForge, ",") != "gh-plain" || strings.Join(ex.HostGrants, ",") != "claude-work" {
		t.Fatalf("explain = %s %v", auth.FormatExplanation(ex), err)
	}
	// GitForgeGrants returns only enabled git-forge profiles.
	pv, _ := ps.ByName(ctx, "product")
	list, err := ps.GitForgeGrants(ctx, pv.ID)
	if err != nil || len(list) != 1 || list[0].Alias != "gh-plain" {
		t.Fatalf("GitForgeGrants = %v %v", list, err)
	}
	if _, _, err := as.SetEnabled(ctx, "gh-plain", false); err != nil {
		t.Fatal(err)
	}
	if list, _ = ps.GitForgeGrants(ctx, pv.ID); len(list) != 0 {
		t.Fatalf("disabled profile must not be staged: %v", list)
	}
	if _, _, err := as.SetEnabled(ctx, "gh-plain", true); err != nil {
		t.Fatal(err)
	}
	// Revoke without an agent removes the sandbox-wide grant; revoking it
	// again, or with an agent, is refused.
	v, err = ps.Revoke(ctx, "product", "", "gh-plain")
	if err != nil || len(v.Grants) != 1 || len(v.Notes) != 0 {
		t.Fatalf("revoke = %+v %v", v, err)
	}
	if _, err := ps.Revoke(ctx, "product", "", "gh-plain"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("revoke twice = %v", err)
	}
	if _, err := ps.Revoke(ctx, "product", "claude", "gh-wf"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("revoke git-forge with agent = %v", err)
	}

	// A project that requires Workflows refuses the plain profile and names
	// the fix; the profile created with --allow-workflows passes.
	if _, err := ps.Add(ctx, "ci-product", "work"); err != nil {
		t.Fatal(err)
	}
	cv, err := ps.SetRequiresWorkflows(ctx, "ci-product", true)
	if err != nil || !cv.RequiresWorkflows {
		t.Fatalf("requires workflows = %+v %v", cv, err)
	}
	_, err = ps.Allow(ctx, "ci-product", "", "gh-plain", false)
	if ops.CodeOf(err) != auth.CodePolicyDenied || !strings.Contains(err.Error(), "gh-plain") || !strings.Contains(err.Error(), "workflows=write") || !strings.Contains(ops.Coerce(err).Remediation, "--allow-workflows") {
		t.Fatalf("plain profile on ci project = %v", err)
	}
	if _, err := ps.Allow(ctx, "ci-product", "", "gh-wf", false); err != nil {
		t.Fatalf("workflows profile on ci project = %v", err)
	}
	// The flag survives a reload and is off by default.
	shown, _ := ps.Show(ctx, "ci-product")
	plain, _ := ps.Show(ctx, "product")
	if !shown.RequiresWorkflows || plain.RequiresWorkflows {
		t.Fatalf("persisted flags = %v %v", shown.RequiresWorkflows, plain.RequiresWorkflows)
	}
}
