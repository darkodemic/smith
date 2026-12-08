package auth

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

var routeModels = map[string]string{"primary": "company-sonnet", "opus": "company-opus", "sonnet": "company-sonnet", "haiku": "company-haiku"}

// TestRouteStartModelFollowsTheMap: a role name passes (the primary is
// dropped, ANTHROPIC_MODEL carries it), a model of the map passes, and any
// other identifier is refused with the names that would work (T-0024).
func TestRouteStartModelFollowsTheMap(t *testing.T) {
	for _, tc := range []struct{ in, want string }{{"", ""}, {"primary", ""}, {"opus", "opus"}, {"sonnet", "sonnet"}, {"haiku", "haiku"}, {"company-haiku", "company-haiku"}} {
		got, err := RouteStartModel(routeModels, tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("RouteStartModel(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	_, err := RouteStartModel(routeModels, "claude-opus-5-5")
	if ops.CodeOf(err) != CodeModelNotInRoute || ops.CategoryOf(err) != ops.CategoryPolicy || !strings.Contains(err.Error(), `"claude-opus-5-5"`) {
		t.Fatalf("model outside the map = %v", err)
	}
	if r := ops.Coerce(err).Remediation; !strings.Contains(r, "opus, sonnet or haiku") || !strings.Contains(r, "company-haiku, company-opus, company-sonnet") {
		t.Fatalf("remediation = %q", r)
	}
	if v := RouteModelValues(map[string]string{"a": "x", "b": "x", "c": ""}); strings.Join(v, ",") != "x" {
		t.Fatalf("values = %v", v)
	}
}

func gatewaySpec(base string) *GatewaySpec {
	return &GatewaySpec{BaseURL: base, Models: routeModels}
}

// TestGatewayCheckComparesStartModelsAndEgress: `auth check` of a gateway
// profile has the egress row a git-forge profile has, and a start-model
// row that compares the configuration's model and the default model of
// every project granting the profile with the map (T-0024).
func TestGatewayCheckComparesStartModelsAndEgress(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	s.EgressAllowlist = writeAllowlist(t, "llm.company.example")
	s.EgressProxyEnabled = true
	v, err := s.Add(ctx, AddRequest{Alias: "litellm-work", Kind: KindAnthropicGateway, Gateway: gatewaySpec("https://llm.company.example"), Secret: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	row := func(checks []CheckResult, name string) CheckResult {
		t.Helper()
		for _, c := range checks {
			if c.Check == name {
				return c
			}
		}
		t.Fatalf("no %s row in %+v", name, checks)
		return CheckResult{}
	}
	checks, err := s.Check(ctx, "litellm-work")
	if err != nil {
		t.Fatal(err)
	}
	if r := row(checks, "egress"); r.Status != "PASS" || !strings.Contains(r.Detail, "llm.company.example:443") {
		t.Fatalf("egress row = %+v", r)
	}
	if r := row(checks, "start-model"); r.Status != "PASS" || !strings.Contains(r.Detail, "no configured or project start model") || !strings.Contains(r.Detail, "company-sonnet") {
		t.Fatalf("start-model row without anything to compare = %+v", r)
	}
	// The configuration's model for the official API and a project default
	// outside the map are both named, with what happens to each.
	s.StartModels = map[string]string{"claude": "claude-opus-5-5"}
	now := time.Now().UTC()
	proj := &store.Project{ID: "p1", Name: "test-llm", PolicyRevision: 1, Defaults: store.ProjectDefaults{Model: "claude-opus-5-5"}, CreatedAt: now, UpdatedAt: now}
	if err := st.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProjectGrant(ctx, &store.ProjectGrant{ProjectID: "p1", Agent: AgentClaude, ProfileID: v.ID, ProfileRevision: 1, Default: true, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	checks, _ = s.Check(ctx, "litellm-work")
	r := row(checks, "start-model")
	if r.Status != "WARN" || !strings.Contains(r.Detail, "sandbox_defaults.agent_model.claude is claude-opus-5-5") || !strings.Contains(r.Detail, "primary company-sonnet") ||
		!strings.Contains(r.Detail, "project test-llm starts with claude-opus-5-5") || !strings.Contains(r.Detail, CodeModelNotInRoute) || !strings.Contains(r.Detail, "smith project set test-llm --model opus") {
		t.Fatalf("start-model row = %+v", r)
	}
	// Role names and models of the map pass; a project default for another
	// agent is not this profile's business.
	s.StartModels = map[string]string{"claude": "opus"}
	proj.Defaults = store.ProjectDefaults{Model: "company-haiku"}
	if err := st.UpdateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	other := &store.Project{ID: "p2", Name: "codex-only", PolicyRevision: 1, Defaults: store.ProjectDefaults{Agent: "codex", Model: "gpt-x"}, CreatedAt: now, UpdatedAt: now}
	if err := st.CreateProject(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProjectGrant(ctx, &store.ProjectGrant{ProjectID: "p2", Agent: AgentClaude, ProfileID: v.ID, ProfileRevision: 1, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	checks, _ = s.Check(ctx, "litellm-work")
	if r := row(checks, "start-model"); r.Status != "PASS" || !strings.Contains(r.Detail, "2 start model(s)") {
		t.Fatalf("start-model row with fitting models = %+v", r)
	}
}

// TestGatewayAddChecksTheEgressAllowlist: a gateway host the proxy does not
// admit is refused at `auth add` like a git-forge host, unless the egress
// mode is public, where only sandboxes created with `--egress public` reach
// it and the row is a warning; a URL's own port is the one checked.
func TestGatewayAddChecksTheEgressAllowlist(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	s.EgressAllowlist = writeAllowlist(t, "llm.company.example")
	s.EgressProxyEnabled = true
	if _, err := s.Add(ctx, AddRequest{Alias: "litellm-work", Kind: KindAnthropicGateway, Gateway: gatewaySpec("https://llm.company.example"), Secret: []byte("k")}); err != nil {
		t.Fatalf("add on the allowlist: %v", err)
	}
	_, err := s.Add(ctx, AddRequest{Alias: "litellm-other", Kind: KindAnthropicGateway, Gateway: gatewaySpec("https://other.example"), Secret: []byte("k")})
	if ops.CodeOf(err) != CodeEndpointNotAppr || !strings.Contains(ops.Coerce(err).Remediation, "{host: other.example, ports: [443]}") {
		t.Fatalf("add off the allowlist = %v", err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "litellm-port", Kind: KindAnthropicGateway, Gateway: gatewaySpec("https://llm.company.example:8443"), Secret: []byte("k")}); !strings.Contains(ops.Coerce(err).Remediation, "ports: [8443]") {
		t.Fatalf("add with another port = %v", err)
	}
	s.EgressMode = EgressModePublic
	if _, err := s.Add(ctx, AddRequest{Alias: "litellm-other", Kind: KindAnthropicGateway, Gateway: gatewaySpec("https://other.example"), Secret: []byte("k")}); err != nil {
		t.Fatalf("add off the allowlist in the public mode: %v", err)
	}
	checks, err := s.Check(ctx, "litellm-other")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range checks {
		if c.Check == "egress" {
			if c.Status != "WARN" || !strings.Contains(c.Detail, "--egress public") {
				t.Fatalf("egress row in the public mode = %+v", c)
			}
			return
		}
	}
	t.Fatalf("no egress row in %+v", checks)
}
