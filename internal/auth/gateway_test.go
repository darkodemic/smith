package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// fakeGateway answers a probe from a script: a status and a list, or an
// error. It records the key it was handed, to prove the probe sends the
// stored secret and nothing else leaks.
type fakeGateway struct {
	status int
	models []string
	err    error
	keys   []string
}

func (g *fakeGateway) Models(_ context.Context, _ string, key string) (*GatewayModels, error) {
	g.keys = append(g.keys, key)
	if g.err != nil {
		return nil, g.err
	}
	return &GatewayModels{Status: g.status, Models: g.models, Elapsed: 12 * time.Millisecond}, nil
}

func checkRow(t *testing.T, rows []CheckResult, name string) CheckResult {
	t.Helper()
	for _, r := range rows {
		if r.Check == name {
			return r
		}
	}
	t.Fatalf("no %s row in %+v", name, rows)
	return CheckResult{}
}

// TestGatewayRouteKeepsTheBetasFlagAndSetChangesIt: the flag of a gateway
// route is stored at add, shown in the view, flipped by SetExperimentalBetas
// without touching the metadata revision, and refused for other kinds.
func TestGatewayRouteKeepsTheBetasFlagAndSetChangesIt(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	v, err := s.Add(ctx, AddRequest{Alias: "litellm-work", Kind: KindAnthropicGateway, Gateway: &GatewaySpec{BaseURL: "https://llm.company.example", UpstreamDeclared: UpstreamBedrock, Models: routeModels, DisableExperimentalBetas: true}, Secret: []byte("k")})
	if err != nil || len(v.Routes) == 0 || !v.Routes[0].DisableExperimentalBetas || v.Routes[0].UpstreamDeclared != UpstreamBedrock {
		t.Fatalf("add = %+v %v", v, err)
	}
	rt, err := st.GetRoute(ctx, v.Routes[0].ID)
	if err != nil || !rt.DisableExperimentalBetas {
		t.Fatalf("stored route = %+v %v", rt, err)
	}
	v2, err := s.SetExperimentalBetas(ctx, "litellm-work", false)
	if err != nil || v2.Routes[0].DisableExperimentalBetas || v2.MetadataRevision != v.MetadataRevision {
		t.Fatalf("set keep = %+v %v", v2, err)
	}
	if v3, err := s.SetExperimentalBetas(ctx, "litellm-work", true); err != nil || !v3.Routes[0].DisableExperimentalBetas {
		t.Fatalf("set disable = %+v %v", v3, err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "claude-work", Kind: TypeClaudeSubscription, Secret: []byte("t")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetExperimentalBetas(ctx, "claude-work", true); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("set on a subscription = %v", err)
	}
}

// TestProbeReportsWhatTheFirstPromptWouldMeet: the probe rows follow the
// gateway's answer: reachable and the key taken with every role and start
// model in the list; a role the key may not use; 401 and 403 as credential
// failures; an unreachable gateway; and no prober at all.
func TestProbeReportsWhatTheFirstPromptWouldMeet(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	gw := &fakeGateway{status: 200, models: []string{"company-sonnet", "company-opus", "company-haiku", "other"}}
	s.Gateway = gw
	s.StartModels = map[string]string{AgentClaude: "opus"}
	v, err := s.Add(ctx, AddRequest{Alias: "litellm-work", Kind: KindAnthropicGateway, Gateway: gatewaySpec("https://llm.company.example"), Secret: []byte("FAKE-KEY")})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateProject(ctx, &store.Project{ID: "p1", Name: "test-llm", PolicyRevision: 1, Defaults: store.ProjectDefaults{Model: "company-haiku"}, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProjectGrant(ctx, &store.ProjectGrant{ProjectID: "p1", Agent: AgentClaude, ProfileID: v.ID, ProfileRevision: 1, Default: true, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Probe(ctx, "litellm-work")
	if err != nil {
		t.Fatal(err)
	}
	if r := checkRow(t, rows, "reachable"); r.Status != "PASS" || !strings.Contains(r.Detail, "answered 200") {
		t.Fatalf("reachable = %+v", r)
	}
	if r := checkRow(t, rows, "credential"); r.Status != "PASS" {
		t.Fatalf("credential = %+v", r)
	}
	if r := checkRow(t, rows, "models"); r.Status != "PASS" || !strings.Contains(r.Detail, "list of 4 models") {
		t.Fatalf("models = %+v", r)
	}
	if r := checkRow(t, rows, "start-model"); r.Status != "PASS" || !strings.Contains(r.Detail, "2 start model(s)") {
		t.Fatalf("start-model = %+v", r)
	}
	if len(gw.keys) != 1 || gw.keys[0] != "FAKE-KEY" {
		t.Fatalf("the probe must send the stored key once: %q", gw.keys)
	}
	for _, r := range rows {
		if strings.Contains(r.Detail, "FAKE-KEY") {
			t.Fatalf("a row carries the key: %+v", r)
		}
	}
	// A role and a start model the key may not use.
	gw.models = []string{"company-sonnet", "company-haiku"}
	rows, _ = s.Probe(ctx, "litellm-work")
	if r := checkRow(t, rows, "models"); r.Status != "WARN" || !strings.Contains(r.Detail, "opus=company-opus") || !strings.Contains(r.Detail, "company-haiku, company-sonnet") {
		t.Fatalf("models with a missing role = %+v", r)
	}
	if r := checkRow(t, rows, "start-model"); r.Status != "WARN" || !strings.Contains(r.Detail, "sandbox_defaults.agent_model.claude starts with company-opus") {
		t.Fatalf("start-model with a missing model = %+v", r)
	}
	// A configured model the route does not know is what the launch drops
	// for the route's primary, so the primary is what the key must allow.
	s.StartModels = map[string]string{AgentClaude: "claude-opus-5-5"}
	gw.models = []string{"company-sonnet", "company-opus", "company-haiku"}
	rows, _ = s.Probe(ctx, "litellm-work")
	if r := checkRow(t, rows, "start-model"); r.Status != "PASS" {
		t.Fatalf("start-model resolving to the primary = %+v", r)
	}
	s.StartModels = map[string]string{AgentClaude: "opus"}
	// 401 and 403 stop at the credential.
	for code, want := range map[int]string{401: "rejected the key", 403: "allows it no model list"} {
		gw.status = code
		rows, _ = s.Probe(ctx, "litellm-work")
		if r := checkRow(t, rows, "credential"); r.Status != "FAIL" || !strings.Contains(r.Detail, want) || len(rows) != 2 {
			t.Fatalf("status %d = %+v", code, rows)
		}
	}
	// Unreachable: one FAIL row with the reason.
	gw.err = ops.New(ops.CategoryBackend, "the gateway at llm.company.example cannot be reached").WithCode(CodeGatewayUnreachable)
	rows, _ = s.Probe(ctx, "litellm-work")
	if r := checkRow(t, rows, "reachable"); r.Status != "FAIL" || !strings.Contains(r.Detail, "cannot be reached") || len(rows) != 1 {
		t.Fatalf("unreachable = %+v", rows)
	}
	// Without a prober (a daemon without smith-egress) the probe is refused,
	// and a subscription has nothing to probe.
	s.Gateway = nil
	if _, err := s.Probe(ctx, "litellm-work"); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "smith-egress") {
		t.Fatalf("probe without a prober = %v", err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "claude-work", Kind: TypeClaudeSubscription, Secret: []byte("t")}); err != nil {
		t.Fatal(err)
	}
	s.Gateway = gw
	if _, err := s.Probe(ctx, "claude-work"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("probe of a subscription = %v", err)
	}
}

// TestGatewayModelsForThePickSortsTheListAndNamesARefusal: the model list
// for `auth add` comes back sorted; 401 and 403 are policy errors that name
// the status, never the key; a missing prober or key is refused up front.
func TestGatewayModelsForThePickSortsTheListAndNamesARefusal(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	gw := &fakeGateway{status: 200, models: []string{"b", "a"}}
	s.Gateway = gw
	models, err := s.GatewayModels(ctx, "https://llm.company.example", "FAKE-KEY")
	if err != nil || strings.Join(models, ",") != "a,b" {
		t.Fatalf("models = %v %v", models, err)
	}
	gw.status = 401
	if _, err := s.GatewayModels(ctx, "https://llm.company.example", "FAKE-KEY"); ops.CodeOf(err) != CodePolicyDenied || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "FAKE-KEY") {
		t.Fatalf("401 = %v", err)
	}
	gw.status = 403
	if _, err := s.GatewayModels(ctx, "https://llm.company.example", "FAKE-KEY"); ops.CodeOf(err) != CodePolicyDenied || !strings.Contains(ops.Coerce(err).Remediation, "--model") {
		t.Fatalf("403 = %v", err)
	}
	gw.status = 200
	if _, err := s.GatewayModels(ctx, "https://llm.company.example", " "); ops.CodeOf(err) != CodeSecretUnavailable {
		t.Fatalf("empty key = %v", err)
	}
	if _, err := s.GatewayModels(ctx, "ftp://llm.company.example", "k"); ops.CodeOf(err) != CodeEndpointNotAppr {
		t.Fatalf("bad url = %v", err)
	}
	s.Gateway = nil
	if _, err := s.GatewayModels(ctx, "https://llm.company.example", "k"); !errors.Is(err, err) || ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("no prober = %v", err)
	}
}
