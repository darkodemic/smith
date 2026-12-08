package auth

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

func newService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := New(st, secrets.NewMemory())
	s.AllowInsecureGateway = true
	n := 0
	s.newID = func() string { n++; return "00000000-0000-4000-8000-" + strings.Repeat("0", 12-len(itoa(n))) + itoa(n) }
	s.now = func() time.Time { return time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC) }
	return s, st
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func gateway(url string) *GatewaySpec {
	return &GatewaySpec{BaseURL: url, UpstreamDeclared: "aws-bedrock", Models: map[string]string{"primary": "company-sonnet", "opus": "company-opus", "sonnet": "company-sonnet", "haiku": "company-haiku"}}
}

func TestTwoSubscriptionsAndGatewayHaveSeparateSecretsAndNoLeaks(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	work, err := s.Add(ctx, AddRequest{Alias: "claude-work", Kind: TypeClaudeSubscription, AccountLabel: "work-account", Secret: []byte("FAKE-TOKEN-WORK")})
	if err != nil {
		t.Fatal(err)
	}
	personal, err := s.Add(ctx, AddRequest{Alias: "claude-personal", Kind: TypeClaudeSubscription, Secret: []byte("FAKE-TOKEN-PERSONAL")})
	if err != nil {
		t.Fatal(err)
	}
	gw, err := s.Add(ctx, AddRequest{Alias: "litellm-work", Kind: KindAnthropicGateway, Gateway: gateway("http://127.0.0.1:4000/v1"), Secret: []byte("FAKE-VIRTUAL-KEY")})
	if err != nil {
		t.Fatal(err)
	}
	if work.ID == personal.ID || work.SecretGeneration != 1 || !work.SecretAvailable || !personal.SecretAvailable {
		t.Fatalf("profiles = %+v %+v", work, personal)
	}
	if work.IdentityStatus != IdentityUserDeclared || personal.IdentityStatus != IdentityUnknown {
		t.Fatalf("identity = %s %s", work.IdentityStatus, personal.IdentityStatus)
	}
	if gw.Kind != KindAnthropicGateway || gw.Type != TypeAPIKey || len(gw.Routes) == 0 || gw.Routes[0].BaseURL != "http://127.0.0.1:4000/v1" || gw.Routes[0].Models["haiku"] != "company-haiku" {
		t.Fatalf("gateway = %+v", gw)
	}
	// C02: no secret material in list/inspect JSON.
	list, err := s.List(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("list = %d %v", len(list), err)
	}
	out, _ := json.Marshal(list)
	for _, leak := range []string{"FAKE-TOKEN", "FAKE-VIRTUAL", "profile-", "secret_ref"} {
		if strings.Contains(string(out), leak) {
			t.Fatalf("list leaks %s: %s", leak, out)
		}
	}
	// C01: the second login did not overwrite the first.
	if v, _ := s.Inspect(ctx, "claude-work"); v.SecretGeneration != 1 || !v.SecretAvailable {
		t.Fatalf("work after second add = %+v", v)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "claude-work", Kind: TypeClaudeSubscription, Secret: []byte("x")}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate alias = %v", err)
	}
	for _, bad := range []AddRequest{
		{Alias: "Bad Alias", Kind: TypeClaudeSubscription, Secret: []byte("x")},
		{Alias: "no-secret", Kind: TypeClaudeSubscription},
		{Alias: "gw-nourl", Kind: KindAnthropicGateway, Secret: []byte("x")},
		{Alias: "gw-http-remote", Kind: KindAnthropicGateway, Gateway: gateway("http://llm.company.example"), Secret: []byte("x")},
		{Alias: "gw-userinfo", Kind: KindAnthropicGateway, Gateway: gateway("https://user:pw@llm.company.example"), Secret: []byte("x")},
		{Alias: "gw-query", Kind: KindAnthropicGateway, Gateway: gateway("https://llm.company.example/?key=1"), Secret: []byte("x")},
		{Alias: "gw-models", Kind: KindAnthropicGateway, Gateway: &GatewaySpec{BaseURL: "https://llm.company.example", Models: map[string]string{"primary": "x"}}, Secret: []byte("x")},
		{Alias: "unknown-kind", Kind: "openai", Secret: []byte("x")},
		{Alias: "sub-with-gw", Kind: TypeClaudeSubscription, Gateway: gateway("https://x.example"), Secret: []byte("x")},
	} {
		if _, err := s.Add(ctx, bad); err == nil {
			t.Fatalf("%s must be refused", bad.Alias)
		}
	}
}

func TestRotateDisableRemoveAndRecreateKeepIdentitiesApart(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	v, err := s.Add(ctx, AddRequest{Alias: "claude-work", Kind: TypeClaudeSubscription, Secret: []byte("gen1")})
	if err != nil {
		t.Fatal(err)
	}
	firstID := v.ID
	// Rotation bumps the generation; a running execution of the old
	// generation is reported, not restarted.
	if err := st.CreateAgentExecution(ctx, &store.AgentExecution{ID: "e1", SandboxID: sandboxFixture(t, st), ProfileID: firstID, SecretGeneration: 1, Phase: "ACTIVE", CreatedAt: s.now(), UpdatedAt: s.now()}); err != nil {
		t.Fatal(err)
	}
	v2, active, err := s.Import(ctx, "claude-work", []byte("gen2"))
	if err != nil || v2.SecretGeneration != 2 || len(active) != 1 || active[0].ID != "e1" {
		t.Fatalf("rotate = %+v active=%d %v", v2, len(active), err)
	}
	if sec, err := s.secrets.Resolve(ctx, mustProfile(t, st, firstID).SecretRef, 2); err != nil || string(sec.Bytes()) != "gen2" {
		t.Fatalf("new generation = %v %v", sec, err)
	}
	// Disable blocks new launches but keeps the record.
	if v, _, err := s.SetEnabled(ctx, "claude-work", false); err != nil || v.Enabled {
		t.Fatalf("disable = %+v %v", v, err)
	}
	checks, _ := s.Check(ctx, "claude-work")
	if !hasCheck(checks, "enabled", "WARN") || !hasCheck(checks, "secret", "PASS") {
		t.Fatalf("checks = %+v", checks)
	}
	// Rename keeps the id.
	if v, err := s.Rename(ctx, "claude-work", "claude-office"); err != nil || v.ID != firstID {
		t.Fatalf("rename = %+v %v", v, err)
	}
	// Remove is refused while a default references it, then tombstones.
	if err := s.SetDefault(ctx, "claude", "claude-office"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Remove(ctx, "claude-office", false); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("remove of a referenced profile = %v", err)
	}
	if _, err := s.Remove(ctx, "claude-office", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ByAlias(ctx, "claude-office"); ops.CodeOf(err) != CodeProfileNotFound {
		t.Fatalf("removed profile lookup = %v", err)
	}
	if defs, _ := s.Defaults(ctx); len(defs) != 0 {
		t.Fatalf("default must be cleared: %v", defs)
	}
	tomb, err := st.GetAuthProfile(ctx, firstID)
	if err != nil || tomb.RemovedAt == nil {
		t.Fatalf("tombstone = %+v %v", tomb, err)
	}
	if _, err := s.secrets.Current(ctx, tomb.SecretRef); err == nil {
		t.Fatal("secret must be gone after remove")
	}
	// Recreating the alias yields a new id (C12).
	again, err := s.Add(ctx, AddRequest{Alias: "claude-office", Kind: TypeClaudeSubscription, Secret: []byte("gen1-again")})
	if err != nil || again.ID == firstID {
		t.Fatalf("recreated = %+v %v", again, err)
	}
}

func hasCheck(checks []CheckResult, name, status string) bool {
	for _, c := range checks {
		if c.Check == name && c.Status == status {
			return true
		}
	}
	return false
}

func mustProfile(t *testing.T, st *store.Store, id string) *store.AuthProfile {
	t.Helper()
	p, err := st.GetAuthProfile(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func sandboxFixture(t *testing.T, st *store.Store) string {
	t.Helper()
	now := time.Now()
	sess := &store.Sandbox{ID: "11111111-1111-4111-8111-111111111111", Name: "demo", Backend: "docker", Profile: "container-interactive", Network: "no-egress",
		ImageRef: "img", WorkspaceVolume: "w", HomeVolume: "h", DesiredRuntimeState: "STOPPED", ObservedRuntimeState: "NEW", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateSandbox(context.Background(), sess); err != nil && ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatal(err)
	}
	return sess.ID
}

// TestAgentsFor: a subscription serves claude, a gateway serves the agent
// of each of its routes (ADR-0032 D1), a git-forge profile serves no agent,
// and an unknown type yields nothing.
func TestAgentsFor(t *testing.T) {
	for typ, want := range map[string]string{TypeClaudeSubscription: AgentClaude, TypeAPIKey: "", TypeGitForge: "", "future-type": ""} {
		got := AgentsFor(&store.AuthProfile{Type: typ}, nil)
		if strings.Join(got, ",") != want {
			t.Errorf("AgentsFor(%s) = %v, want %q", typ, got, want)
		}
	}
	if AgentsFor(nil, nil) != nil {
		t.Error("AgentsFor(nil) must be empty")
	}
	gw := &store.AuthProfile{Type: TypeAPIKey}
	openai := &store.Route{Protocol: ProtocolOpenAIResponses}
	anthropic := &store.Route{Protocol: ProtocolAnthropicMessages}
	if got := AgentsFor(gw, []*store.Route{openai}); strings.Join(got, ",") != AgentCodex {
		t.Errorf("openai route serves %v", got)
	}
	if got := AgentsFor(gw, []*store.Route{openai, anthropic}); strings.Join(got, ",") != AgentClaude+","+AgentCodex {
		t.Errorf("both routes serve %v in protocol order", got)
	}
	if KindOfRoutes(gw, []*store.Route{openai}) != KindOpenAIGateway || KindOfRoutes(gw, []*store.Route{openai, anthropic}) != KindGateway || KindOfRoutes(gw, nil) != KindGateway {
		t.Error("KindOfRoutes")
	}
}

// TestAddMakesFirstProfileOfAnAgentTheDefault covers ADR-0018 D10: the first
// profile of an agent becomes its global default with a note, a later one
// does not unless --set-default asks for it, a removed default does not
// count, and git-forge profiles never take part.
func TestAddMakesFirstProfileOfAnAgentTheDefault(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	defaultOf := func(agent string) string {
		t.Helper()
		d, err := s.Defaults(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return d[agent]
	}
	first, err := s.Add(ctx, AddRequest{Alias: "claude-work", Kind: TypeClaudeSubscription, Secret: []byte("t1")})
	if err != nil {
		t.Fatal(err)
	}
	if defaultOf(AgentClaude) != "claude-work" || strings.Join(first.Default, ",") != AgentClaude ||
		len(first.Notes) != 1 || first.Notes[0] != "claude-work: made the global default for claude (first profile for the agent)" {
		t.Fatalf("first profile: default %q, view default %v, notes %q", defaultOf(AgentClaude), first.Default, first.Notes)
	}
	second, err := s.Add(ctx, AddRequest{Alias: "claude-personal", Kind: TypeClaudeSubscription, Secret: []byte("t2")})
	if err != nil {
		t.Fatal(err)
	}
	if defaultOf(AgentClaude) != "claude-work" || len(second.Default) != 0 || len(second.Notes) != 0 {
		t.Fatalf("second profile must not move the default: %q, %v, %q", defaultOf(AgentClaude), second.Default, second.Notes)
	}
	moved, err := s.Add(ctx, AddRequest{Alias: "litellm-work", Kind: KindAnthropicGateway, Gateway: gateway("http://127.0.0.1:4000/v1"), Secret: []byte("k"), SetDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	if defaultOf(AgentClaude) != "litellm-work" || len(moved.Notes) != 1 || moved.Notes[0] != "litellm-work: made the global default for claude" {
		t.Fatalf("--set-default: default %q, notes %q", defaultOf(AgentClaude), moved.Notes)
	}
	// A removed default is no default: the next profile takes its place.
	if _, err := s.Remove(ctx, "litellm-work", true); err != nil {
		t.Fatal(err)
	}
	next, err := s.Add(ctx, AddRequest{Alias: "claude-new", Kind: TypeClaudeSubscription, Secret: []byte("t3")})
	if err != nil {
		t.Fatal(err)
	}
	if defaultOf(AgentClaude) != "claude-new" || len(next.Notes) != 1 {
		t.Fatalf("after removing the default: %q, notes %q", defaultOf(AgentClaude), next.Notes)
	}
	// git-forge: no default, and --set-default is refused before anything is stored.
	forge := &GitForgeSpec{Host: "github.com", ExpiresAt: time.Date(2027, 9, 6, 0, 0, 0, 0, time.UTC)}
	if _, err := s.Add(ctx, AddRequest{Alias: "gh-refused", Kind: TypeGitForge, GitForge: forge, Secret: []byte("g"), SetDefault: true}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("git-forge --set-default = %v, want invalid_input", err)
	}
	if _, err := s.Inspect(ctx, "gh-refused"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("a refused git-forge profile must not be stored: %v", err)
	}
	gh, err := s.Add(ctx, AddRequest{Alias: "gh-plain", Kind: TypeGitForge, GitForge: forge, Secret: []byte("g")})
	if err != nil {
		t.Fatal(err)
	}
	if len(gh.Default) != 0 || len(gh.Notes) != 0 {
		t.Fatalf("git-forge profile must not become a default: %v %q", gh.Default, gh.Notes)
	}
	d, _ := s.Defaults(ctx)
	if len(d) != 1 {
		t.Fatalf("defaults = %v, want only claude", d)
	}
}

// Review finding B7: a rotation whose registry write fails must not leave
// the store a generation ahead of the row with the old value gone. The row
// goes first; a refused row leaves the store untouched.
func TestImportLeavesTheStoreAloneWhenTheRowCannotBeWritten(t *testing.T) {
	s, st := newService(t)
	ctx := context.Background()
	v, err := s.Add(ctx, AddRequest{Alias: "cs", Kind: TypeClaudeSubscription, Secret: []byte("vk-first-0123456789")})
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.GetAuthProfile(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.secrets.Current(ctx, p.SecretRef)
	if err != nil {
		t.Fatal(err)
	}
	// The registry goes away under the rotation.
	_ = st.Close()
	if _, _, err := s.Import(ctx, "gw", []byte("vk-second-0123456789")); err == nil {
		t.Fatal("import must fail when the row cannot be written")
	}
	after, err := s.secrets.Current(ctx, p.SecretRef)
	if err != nil || after != before {
		t.Fatalf("the store must keep the previous generation %d, got %d (%v)", before, after, err)
	}
	if sec, err := s.secrets.Resolve(ctx, p.SecretRef, before); err != nil || string(sec.Bytes()) != "vk-first-0123456789" {
		t.Fatalf("the previous credential must still resolve: %v", err)
	}
}
