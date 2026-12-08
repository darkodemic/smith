package auth

import (
	"context"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// TestOneKeyServesBothAgentsThroughRoutesPerProtocol covers ADR-0032 D1: a
// gateway profile is one key with a route per protocol; the kind, the
// agents, the defaults, the checks and the resolver follow the routes.
func TestOneKeyServesBothAgentsThroughRoutesPerProtocol(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	v, err := s.Add(ctx, AddRequest{Alias: "litellm", Kind: KindAnthropicGateway, Gateway: gateway("https://llm.company.example"), Secret: []byte("k")})
	if err != nil || v.Kind != KindAnthropicGateway || strings.Join(v.Agents, ",") != AgentClaude || len(v.Routes) != 1 || v.Routes[0].ProfileID != v.ID {
		t.Fatalf("anthropic gateway = %+v %v", v, err)
	}
	openai := &GatewaySpec{BaseURL: "https://llm.company.example/v1", Models: map[string]string{"primary": "company-sonnet"}}
	if _, err := s.RouteAdd(ctx, "litellm", "openai-responses", &GatewaySpec{BaseURL: "https://llm.company.example/v1"}); ops.CodeOf(err) != CodeModelMappingMiss {
		t.Fatalf("an openai route needs primary: %v", err)
	}
	v, err = s.RouteAdd(ctx, "litellm", ProtocolOpenAIResponses, openai)
	if err != nil || v.Kind != KindGateway || strings.Join(v.Agents, ",") != "claude,codex" || len(v.Routes) != 2 || v.Routes[1].Protocol != ProtocolOpenAIResponses {
		t.Fatalf("route add = %+v %v", v, err)
	}
	if len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "made the global default for codex") {
		t.Fatalf("the new agent gets the default: %v", v.Notes)
	}
	if defaults, _ := s.Defaults(ctx); defaults[AgentCodex] != "litellm" || defaults[AgentClaude] != "litellm" {
		t.Fatalf("defaults = %v", defaults)
	}
	if _, err := s.RouteAdd(ctx, "litellm", ProtocolOpenAIResponses, openai); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("a second route for the protocol: %v", err)
	}
	if _, err := s.RouteAdd(ctx, "litellm", "smtp", openai); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("unknown protocol: %v", err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "sub", Kind: TypeClaudeSubscription, Secret: []byte("t")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RouteAdd(ctx, "sub", ProtocolOpenAIResponses, openai); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a subscription has no routes: %v", err)
	}
	// The betas are Claude Code's: `auth set` touches the anthropic route only.
	v, err = s.SetExperimentalBetas(ctx, "litellm", true)
	if err != nil || !v.Routes[0].DisableExperimentalBetas || v.Routes[1].DisableExperimentalBetas {
		t.Fatalf("betas = %+v %v", v.Routes, err)
	}
	if _, err := s.RouteSet(ctx, "litellm", ProtocolOpenAIResponses, RouteUpdate{DisableExperimentalBetas: ptrBool(true)}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("betas on an openai route: %v", err)
	}
	// Checks carry the protocol when there are several routes.
	rows, err := s.Check(ctx, "litellm")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range rows {
		names = append(names, r.Check)
	}
	joined := strings.Join(names, " ")
	if !strings.Contains(joined, "route (anthropic-messages)") || !strings.Contains(joined, "route (openai-responses)") || !strings.Contains(joined, "models (openai-responses)") {
		t.Fatalf("check rows = %v", names)
	}
	// The resolver picks the route of the agent's protocol; an agent the
	// profile has no route for fails closed.
	p, err := s.ByAlias(ctx, "litellm")
	if err != nil {
		t.Fatal(err)
	}
	project := &store.Project{ID: "p1", Name: "product", TrustDomain: "work", PolicyRevision: 1, CreatedAt: s.now(), UpdatedAt: s.now()}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	grants := []*store.ProjectGrant{
		{ProjectID: project.ID, Agent: AgentClaude, ProfileID: p.ID, ProfileRevision: p.MetadataRevision, Default: true, CreatedAt: s.now()},
		{ProjectID: project.ID, Agent: AgentCodex, ProfileID: p.ID, ProfileRevision: p.MetadataRevision, Default: true, CreatedAt: s.now()},
	}
	for _, agent := range []string{AgentClaude, AgentCodex} {
		b, ex, err := s.Resolve(ctx, ResolveInput{Agent: agent, Project: project, Grants: grants})
		if err != nil || b.Route == nil || b.Route.Protocol != ProtocolForAgent(agent) || b.Kind() != KindForProtocol(b.Route.Protocol) {
			t.Fatalf("%s resolves %+v %v\n%s", agent, b, err, FormatExplanation(ex))
		}
	}
	// A changed route moves the metadata revision, so the grants need
	// re-approval; the betas flag does not.
	v, err = s.RouteSet(ctx, "litellm", ProtocolOpenAIResponses, RouteUpdate{Models: map[string]string{"primary": "company-opus"}})
	if err != nil || v.MetadataRevision != p.MetadataRevision+1 || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "approve revision") || v.Routes[1].Models["primary"] != "company-opus" {
		t.Fatalf("route set = %+v %v", v, err)
	}
	if _, _, err := s.Resolve(ctx, ResolveInput{Agent: AgentCodex, Project: project, Grants: grants}); ops.CodeOf(err) != CodePolicyDenied {
		t.Fatalf("a changed route needs re-approval: %v", err)
	}
	if _, err := s.RouteSet(ctx, "litellm", ProtocolOpenAIResponses, RouteUpdate{}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("nothing to change: %v", err)
	}
	if _, err := s.RouteSet(ctx, "litellm", "smtp", RouteUpdate{Models: openai.Models}); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("set on a missing route: %v", err)
	}
	// Removing the codex route takes the default with it; the last route stays.
	v, err = s.RouteRemove(ctx, "litellm", ProtocolOpenAIResponses)
	if err != nil || v.Kind != KindAnthropicGateway || strings.Join(v.Agents, ",") != AgentClaude || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "no longer the global default for codex") {
		t.Fatalf("route remove = %+v %v", v, err)
	}
	if defaults, _ := s.Defaults(ctx); defaults[AgentCodex] != "" {
		t.Fatalf("codex default must be cleared: %v", defaults)
	}
	grants[1].ProfileRevision = v.MetadataRevision
	if _, _, err := s.Resolve(ctx, ResolveInput{Agent: AgentCodex, Project: project, Grants: grants}); ops.CodeOf(err) != CodeProviderUnsupp {
		t.Fatalf("no route for codex must fail closed: %v", err)
	}
	if _, err := s.RouteRemove(ctx, "litellm", ProtocolAnthropicMessages); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("the last route must stay: %v", err)
	}
	// An OpenAI key is a gateway with the openai-responses route; the typed
	// kind implies the protocol, --type gateway needs it, and a
	// contradiction is refused.
	oa, err := s.Add(ctx, AddRequest{Alias: "oa", Kind: KindOpenAIGateway, Gateway: &GatewaySpec{BaseURL: "https://api.openai.com/v1", Models: map[string]string{"primary": "gpt-5"}}, Secret: []byte("sk")})
	if err != nil || oa.Kind != KindOpenAIGateway || strings.Join(oa.Agents, ",") != AgentCodex || oa.Routes[0].Protocol != ProtocolOpenAIResponses {
		t.Fatalf("openai gateway = %+v %v", oa, err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "gw", Kind: KindGateway, Gateway: openai, Secret: []byte("x")}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("gateway without protocol: %v", err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "gw", Kind: KindAnthropicGateway, Protocol: ProtocolOpenAIResponses, Gateway: openai, Secret: []byte("x")}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("contradicting protocol: %v", err)
	}
	gw, err := s.Add(ctx, AddRequest{Alias: "gw", Kind: KindGateway, Protocol: ProtocolOpenAIResponses, Gateway: openai, Secret: []byte("x")})
	if err != nil || gw.Kind != KindOpenAIGateway {
		t.Fatalf("gateway with protocol = %+v %v", gw, err)
	}
	if _, err := s.SetExperimentalBetas(ctx, "oa", true); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("betas without an anthropic route: %v", err)
	}
}

func ptrBool(b bool) *bool { return &b }
