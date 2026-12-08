package project

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

func services(t *testing.T) (*Service, *auth.Service) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	a := auth.New(st, secrets.NewMemory())
	return New(st, a), a
}

const goodRepo = `schema_version: 1
agents:
  claude:
    auth_profile: claude-work
    allowed_auth_profiles:
      - claude-work
      - litellm-work
    switch_candidates:
      - litellm-work
`

func TestParseRepoConfigStrict(t *testing.T) {
	cfg, err := ParseRepoConfig([]byte(goodRepo))
	if err != nil {
		t.Fatal(err)
	}
	ra := cfg.RepoAuthFor("claude")
	if ra == nil || ra.Default != "claude-work" || !ra.Restricted || len(ra.Allowed) != 2 || ra.SwitchCandidates[0] != "litellm-work" {
		t.Fatalf("repo auth = %+v", ra)
	}
	if cfg.RepoAuthFor("codex") != nil {
		t.Fatal("agents without a section have no request")
	}
	bad := map[string]string{
		"unknown field":    "schema_version: 1\nagents:\n  claude:\n    auth_profile: a\n    auto_fallback: true\n",
		"unknown top":      "schema_version: 1\nsecrets: x\n",
		"duplicate key":    "schema_version: 1\nagents:\n  claude:\n    auth_profile: a\n    auth_profile: b\n",
		"wrong version":    "schema_version: 2\nagents: {}\n",
		"missing version":  "agents: {}\n",
		"anchor":           "schema_version: 1\nagents: &a\n  claude:\n    auth_profile: a\nother: *a\n",
		"custom tag":       "schema_version: 1\nagents: !!python/object x\n",
		"bad alias":        "schema_version: 1\nagents:\n  claude:\n    auth_profile: 'Bad Alias'\n",
		"bad agent name":   "schema_version: 1\nagents:\n  Claude!:\n    auth_profile: a\n",
		"not a mapping":    "- a\n- b\n",
		"nul byte":         "schema_version: 1\x00\n",
		"oversized":        "schema_version: 1\n# " + strings.Repeat("x", MaxRepoConfigBytes) + "\n",
		"allowed not list": "schema_version: 1\nagents:\n  claude:\n    allowed_auth_profiles: claude-work\n",
	}
	for name, doc := range bad {
		if _, err := ParseRepoConfig([]byte(doc)); err == nil {
			t.Errorf("%s must be rejected", name)
		}
	}
	// Empty allowlist is a restriction that allows nothing, not allow-all.
	cfg, err = ParseRepoConfig([]byte("schema_version: 1\nagents:\n  claude:\n    allowed_auth_profiles: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	if ra := cfg.RepoAuthFor("claude"); !ra.Restricted || len(ra.Allowed) != 0 {
		t.Fatalf("empty allowlist = %+v", ra)
	}
	// Absent allowlist means the host set applies unchanged.
	cfg, _ = ParseRepoConfig([]byte("schema_version: 1\nagents:\n  claude:\n    auth_profile: claude-work\n"))
	if ra := cfg.RepoAuthFor("claude"); ra.Restricted {
		t.Fatalf("absent allowlist must not restrict: %+v", ra)
	}
	if Digest([]byte(goodRepo)) == Digest([]byte(goodRepo+"\n")) || !strings.HasPrefix(Digest([]byte("x")), "sha256:") {
		t.Fatal("digest must reflect exact bytes")
	}
}

func TestProjectGrantsAndExplain(t *testing.T) {
	ctx := context.Background()
	ps, as := services(t)
	if _, err := as.Add(ctx, auth.AddRequest{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: []byte("w")}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.Add(ctx, auth.AddRequest{Alias: "litellm-work", Kind: auth.KindAnthropicGateway, Gateway: &auth.GatewaySpec{BaseURL: "https://llm.company.example", Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}, Secret: []byte("k")}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.Add(ctx, auth.AddRequest{Alias: "claude-personal", Kind: auth.TypeClaudeSubscription, Secret: []byte("p")}); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.Add(ctx, "Bad Name", "work"); err == nil {
		t.Fatal("bad project name must fail")
	}
	v, err := ps.Add(ctx, "company-product", "work")
	if err != nil || v.PolicyRevision != 1 {
		t.Fatalf("add = %+v %v", v, err)
	}
	if _, err := ps.Add(ctx, "company-product", "work"); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate project = %v", err)
	}
	// Nothing granted yet: explain says profile required, even with a global default.
	if err := as.SetDefault(ctx, "claude", "claude-personal"); err != nil {
		t.Fatal(err)
	}
	ex, err := ps.Explain(ctx, "company-product", "claude", "")
	if err != nil || ex.Code != auth.CodeProfileRequired || len(ex.HostGrants) != 0 {
		t.Fatalf("explain empty = %+v %v", ex, err)
	}
	gv, err := ps.Allow(ctx, "company-product", "claude", "claude-work", true)
	if err != nil || len(gv.Grants) != 1 || !gv.Grants[0].Default || gv.PolicyRevision != 2 {
		t.Fatalf("allow = %+v %v", gv, err)
	}
	// A second grant for the agent does not touch the default.
	if v, err := ps.Allow(ctx, "company-product", "claude", "litellm-work", false); err != nil || len(v.Notes) != 0 {
		t.Fatalf("second grant = %+v %v", v, err)
	}
	if _, err := ps.Allow(ctx, "company-product", "claude", "ghost", false); ops.CodeOf(err) != auth.CodeProfileNotFound {
		t.Fatalf("unknown profile grant = %v", err)
	}
	if _, err := ps.Allow(ctx, "nope", "claude", "claude-work", false); ops.CodeOf(err) != auth.CodeProjectNotAuth {
		t.Fatalf("unknown project = %v", err)
	}
	// Approve the repo snapshot: repo asks for claude-work and narrows to two.
	v, err = ps.Apply(ctx, "company-product", []byte(goodRepo))
	if err != nil || v.ApprovedConfigDigest != Digest([]byte(goodRepo)) || v.RepoConfig == nil {
		t.Fatalf("apply = %+v %v", v, err)
	}
	if _, err := ps.Apply(ctx, "company-product", []byte("schema_version: 1\nagents:\n  claude:\n    auto_fallback: true\n")); err == nil {
		t.Fatal("bad repo config must not be approved")
	}
	ex, err = ps.Explain(ctx, "company-product", "claude", "")
	if err != nil || ex.Selected != "claude-work" || ex.Source != auth.SourceProjectDefault || len(ex.Effective) != 2 {
		t.Fatalf("explain = %s %v", auth.FormatExplanation(ex), err)
	}
	// The global default is not in the effective set: explicit request denied (C08 shape: repo cannot widen).
	ex, _ = ps.Explain(ctx, "company-product", "claude", "claude-personal")
	if ex.Code != auth.CodePolicyDenied {
		t.Fatalf("personal on work project = %s", auth.FormatExplanation(ex))
	}
	// Revoke drops the grant and bumps the policy revision.
	gv, err = ps.Revoke(ctx, "company-product", "claude", "litellm-work")
	if err != nil || len(gv.Grants) != 1 || gv.PolicyRevision != 5 {
		t.Fatalf("revoke = %+v %v", gv, err)
	}
	// Stale grant visible after a metadata revision change.
	list, _ := ps.List(ctx)
	if len(list) != 1 || list[0].Grants[0].Stale {
		t.Fatalf("list = %+v", list)
	}
}

func TestRepoConfigSuggestsASetupAndIgnoresTheRetiredAgentConfig(t *testing.T) {
	// An approved file from the ACP-1.0 days still parses; its agent_config
	// namespace is ignored.
	doc := "schema_version: 1\nagents:\n  claude:\n    auth_profile: claude-work\nagent_config:\n  claude:\n    profile: personal\n    omit: [rules, settings]\nsetup: personal\n"
	cfg, err := ParseRepoConfig([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Setup != "personal" {
		t.Fatalf("setup = %q", cfg.Setup)
	}
	if _, err := ParseRepoConfig([]byte("schema_version: 1\nsetup: 'Bad Name'\n")); err == nil {
		t.Fatal("a bad setup name must be rejected")
	}
}

// TestGrantDefaultFollowsTheOnlyGrant: the first agent profile granted to a
// project is its default without --default, the second is not, --default
// moves it, re-approving the default keeps it, and revoking the default
// promotes the single remaining grant.
func TestGrantDefaultFollowsTheOnlyGrant(t *testing.T) {
	ctx := context.Background()
	ps, as := services(t)
	for _, alias := range []string{"claude-work", "claude-personal"} {
		if _, err := as.Add(ctx, auth.AddRequest{Alias: alias, Kind: auth.TypeClaudeSubscription, Secret: []byte(alias)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ps.Add(ctx, "product", ""); err != nil {
		t.Fatal(err)
	}
	defaults := func(v *GrantResult) string {
		var out []string
		for _, g := range v.Grants {
			if g.Default {
				out = append(out, g.Agent+":"+g.ProfileAlias)
			}
		}
		return strings.Join(out, ",")
	}
	v, err := ps.Allow(ctx, "product", "", "claude-work", false)
	if err != nil || defaults(v) != "claude:claude-work" || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "claude-work: made the project default for claude (first grant for the agent)") {
		t.Fatalf("first grant = %s %v %v", defaults(v), v.Notes, err)
	}
	v, err = ps.Allow(ctx, "product", "", "claude-personal", false)
	if err != nil || defaults(v) != "claude:claude-work" || len(v.Notes) != 0 {
		t.Fatalf("second grant = %s %v %v", defaults(v), v.Notes, err)
	}
	// --default moves it and says so; asking again for the same default is quiet.
	v, err = ps.Allow(ctx, "product", "", "claude-personal", true)
	if err != nil || defaults(v) != "claude:claude-personal" || len(v.Notes) != 1 || v.Notes[0] != "claude-personal: made the project default for claude" {
		t.Fatalf("moved default = %s %v %v", defaults(v), v.Notes, err)
	}
	if v, err = ps.Allow(ctx, "product", "", "claude-personal", true); err != nil || defaults(v) != "claude:claude-personal" || len(v.Notes) != 0 {
		t.Fatalf("same default again = %s %v %v", defaults(v), v.Notes, err)
	}
	// Re-approving the default without --default keeps it (the metadata
	// revision approval path must not drop the default).
	if v, err = ps.Allow(ctx, "product", "", "claude-personal", false); err != nil || defaults(v) != "claude:claude-personal" || len(v.Notes) != 0 {
		t.Fatalf("re-approve default = %s %v %v", defaults(v), v.Notes, err)
	}
	// Revoking a non-default grant changes nothing else.
	v, err = ps.Revoke(ctx, "product", "", "claude-work")
	if err != nil || defaults(v) != "claude:claude-personal" || len(v.Notes) != 0 || len(v.Grants) != 1 {
		t.Fatalf("revoke non-default = %s %v %v", defaults(v), v.Notes, err)
	}
	// Revoking the default with exactly one other grant promotes that grant.
	if _, err := ps.Allow(ctx, "product", "", "claude-work", false); err != nil {
		t.Fatal(err)
	}
	v, err = ps.Revoke(ctx, "product", "", "claude-personal")
	if err != nil || defaults(v) != "claude:claude-work" || len(v.Notes) != 1 || v.Notes[0] != "claude-work: made the project default for claude (only remaining grant after revoking claude-personal)" {
		t.Fatalf("promotion = %s %v %v", defaults(v), v.Notes, err)
	}
	// Revoking the last grant leaves no default and no note; revoking again
	// is not found.
	v, err = ps.Revoke(ctx, "product", "", "claude-work")
	if err != nil || len(v.Grants) != 0 || len(v.Notes) != 0 {
		t.Fatalf("last revoke = %+v %v", v, err)
	}
	if _, err := ps.Revoke(ctx, "product", "", "claude-work"); ops.CategoryOf(err) != ops.CategoryNotFound || !strings.Contains(err.Error(), "does not grant claude-work to agent claude") {
		t.Fatalf("revoke missing = %v", err)
	}
	// The resolver sees the automatic default.
	if _, err := ps.Allow(ctx, "product", "", "claude-work", false); err != nil {
		t.Fatal(err)
	}
	ex, err := ps.Explain(ctx, "product", "claude", "")
	if err != nil || ex.Selected != "claude-work" || ex.Source != auth.SourceProjectDefault {
		t.Fatalf("explain = %s %v", auth.FormatExplanation(ex), err)
	}
}

// TestExplainWarnsWhenTheStartModelIsNotInTheGatewayRoute: explain tells
// the operator before a create that the project's default model, or the
// configuration's, is one the selected gateway route does not map
// (T-0024); a role name or a model of the map passes without a word.
func TestExplainWarnsWhenTheStartModelIsNotInTheGatewayRoute(t *testing.T) {
	ctx := context.Background()
	ps, as := services(t)
	as.AllowInsecureGateway = true
	if _, err := as.Add(ctx, auth.AddRequest{Alias: "litellm-work", Kind: auth.KindAnthropicGateway, Gateway: &auth.GatewaySpec{BaseURL: "https://llm.company.example", Models: map[string]string{"primary": "company-sonnet", "opus": "company-opus", "sonnet": "company-sonnet", "haiku": "company-haiku"}}, Secret: []byte("k")}); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.Add(ctx, "test-llm", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.Allow(ctx, "test-llm", "claude", "litellm-work", true); err != nil {
		t.Fatal(err)
	}
	ps.StartModels = map[string]string{"claude": "claude-opus-5-5"}
	ex, err := ps.Explain(ctx, "test-llm", "claude", "")
	if err != nil || ex.Selected != "litellm-work" || len(ex.Warnings) != 1 || !strings.Contains(ex.Warnings[0], "sandbox_defaults.agent_model.claude is claude-opus-5-5") || !strings.Contains(ex.Warnings[0], "primary company-sonnet") {
		t.Fatalf("explain with a configured model outside the map = %+v %v", ex, err)
	}
	if out := auth.FormatExplanation(ex); !strings.Contains(out, "warning: sandbox_defaults.agent_model.claude") {
		t.Fatalf("formatted explanation lacks the warning:\n%s", out)
	}
	// The project's own default takes over from the configuration's: a
	// role name passes, a full identifier outside the map is the project's
	// problem to fix.
	model := "sonnet"
	if _, err := ps.SetDefaults(ctx, "test-llm", DefaultsUpdate{Model: &model}); err != nil {
		t.Fatal(err)
	}
	if ex, err = ps.Explain(ctx, "test-llm", "claude", ""); err != nil || len(ex.Warnings) != 0 {
		t.Fatalf("explain with a role name = %+v %v", ex, err)
	}
	model = "claude-opus-5-5"
	if _, err := ps.SetDefaults(ctx, "test-llm", DefaultsUpdate{Model: &model}); err != nil {
		t.Fatal(err)
	}
	ex, err = ps.Explain(ctx, "test-llm", "claude", "")
	if err != nil || len(ex.Warnings) != 1 || !strings.Contains(ex.Warnings[0], auth.CodeModelNotInRoute) || !strings.Contains(ex.Warnings[0], "smith project set test-llm --model opus") {
		t.Fatalf("explain with a project model outside the map = %+v %v", ex, err)
	}
	// A subscription profile has no route, so nothing is compared.
	if _, err := as.Add(ctx, auth.AddRequest{Alias: "claude-work", Kind: auth.TypeClaudeSubscription, Secret: []byte("w")}); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.Allow(ctx, "test-llm", "claude", "claude-work", true); err != nil {
		t.Fatal(err)
	}
	if ex, err = ps.Explain(ctx, "test-llm", "claude", ""); err != nil || ex.Selected != "claude-work" || len(ex.Warnings) != 0 {
		t.Fatalf("explain with a subscription = %+v %v", ex, err)
	}
}

// TestGrantOfATwoRouteGatewayReachesBothAgents: a gateway with routes for
// both protocols is granted to claude and codex at once without --agent,
// --agent narrows it, and revoke without --agent takes both grants away
// (ADR-0032 D1).
func TestGrantOfATwoRouteGatewayReachesBothAgents(t *testing.T) {
	ctx := context.Background()
	ps, as := services(t)
	if _, err := as.Add(ctx, auth.AddRequest{Alias: "litellm", Kind: auth.KindAnthropicGateway, Gateway: &auth.GatewaySpec{BaseURL: "https://llm.company.example", Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}, Secret: []byte("k")}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.RouteAdd(ctx, "litellm", auth.ProtocolOpenAIResponses, &auth.GatewaySpec{BaseURL: "https://llm.company.example/v1", Models: map[string]string{"primary": "a"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.Add(ctx, "product", ""); err != nil {
		t.Fatal(err)
	}
	agents := func(v *GrantResult) string {
		var out []string
		for _, g := range v.Grants {
			out = append(out, g.Agent)
		}
		return strings.Join(out, ",")
	}
	v, err := ps.Allow(ctx, "product", "", "litellm", false)
	if err != nil || agents(v) != "claude,codex" || len(v.Notes) != 2 {
		t.Fatalf("grant without --agent = %s %v %v", agents(v), v.Notes, err)
	}
	if v, err = ps.Revoke(ctx, "product", "", "litellm"); err != nil || agents(v) != "" {
		t.Fatalf("revoke without --agent = %s %v", agents(v), err)
	}
	if v, err = ps.Allow(ctx, "product", "codex", "litellm", false); err != nil || agents(v) != "codex" {
		t.Fatalf("grant narrowed to codex = %s %v", agents(v), err)
	}
	if _, err := ps.Revoke(ctx, "product", "", "litellm"); err != nil {
		t.Fatalf("revoke with one of two agents granted: %v", err)
	}
	if _, err := ps.Revoke(ctx, "product", "", "litellm"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("revoke with nothing granted: %v", err)
	}
}

// TestAChangeDecidedOnAnotherRevisionIsRefused: a grant, a revoke and an
// approval that name the policy revision they were decided on are refused,
// with nothing changed, when another change landed since; one change of
// several agents counts once; 0 expects nothing.
func TestAChangeDecidedOnAnotherRevisionIsRefused(t *testing.T) {
	ctx := context.Background()
	ps, as := services(t)
	if _, err := as.Add(ctx, auth.AddRequest{Alias: "litellm", Kind: auth.KindAnthropicGateway, Gateway: &auth.GatewaySpec{BaseURL: "https://llm.company.example", Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}, Secret: []byte("k")}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.RouteAdd(ctx, "litellm", auth.ProtocolOpenAIResponses, &auth.GatewaySpec{BaseURL: "https://llm.company.example/v1", Models: map[string]string{"primary": "a"}}); err != nil {
		t.Fatal(err)
	}
	v, err := ps.Add(ctx, "product", "")
	if err != nil {
		t.Fatal(err)
	}
	read := v.PolicyRevision
	refused := func(err error) bool {
		var e *ops.Error
		return ops.CategoryOf(err) == ops.CategoryConflict && asOps(err, &e) && e.Code == CodeProjectChanged
	}
	revision := func() int {
		v, err := ps.Show(ctx, "product")
		if err != nil {
			t.Fatal(err)
		}
		return v.PolicyRevision
	}

	// A grant of both agents at the revision read is one change.
	g, err := ps.AllowAt(ctx, Expect{Revision: read}, "product", "", "litellm", false)
	if err != nil || len(g.Grants) != 2 {
		t.Fatalf("a grant at the revision read = %+v, %v", g, err)
	}
	after := revision()
	if after == read {
		t.Fatal("the grant did not move the revision")
	}
	// Decided on the earlier read: refused, nothing changed.
	if _, err := ps.RevokeAt(ctx, Expect{Revision: read}, "product", "", "litellm"); !refused(err) || revision() != after {
		t.Fatalf("a revoke decided before the grant = %v", err)
	}
	if _, err := ps.AllowAt(ctx, Expect{Revision: read}, "product", "codex", "litellm", true); !refused(err) || revision() != after {
		t.Fatalf("a grant decided before the grant = %v", err)
	}
	if _, err := ps.ApplyAt(ctx, read, "product", []byte("schema_version: 1\n")); !refused(err) || revision() != after {
		t.Fatalf("an approval decided before the grant = %v", err)
	}
	if v, _ := ps.Show(ctx, "product"); len(v.Grants) != 2 || v.ApprovedConfig != "" {
		t.Fatalf("a refused change changed the project: %+v", v)
	}
	// A revoke of both agents at the revision read now is one change too.
	if r, err := ps.RevokeAt(ctx, Expect{Revision: after}, "product", "", "litellm"); err != nil || len(r.Grants) != 0 {
		t.Fatalf("a revoke at the revision read = %+v, %v", r, err)
	}
	if _, err := ps.ApplyAt(ctx, revision(), "product", []byte("schema_version: 1\n")); err != nil {
		t.Fatal(err)
	}
	// 0 expects nothing: the earlier read does not matter.
	if _, err := ps.AllowAt(ctx, Expect{Revision: 0}, "product", "codex", "litellm", false); err != nil {
		t.Fatal(err)
	}
	// A change of the defaults does not move the revision.
	before, codex := revision(), "codex"
	if _, err := ps.SetDefaults(ctx, "product", DefaultsUpdate{Agent: &codex}); err != nil {
		t.Fatal(err)
	}
	if revision() != before {
		t.Fatalf("the defaults moved the revision from %d to %d", before, revision())
	}
}

func asOps(err error, target **ops.Error) bool {
	return errors.As(err, target)
}

// TestChangesOfAProjectDoNotLoseARevision: a grant that comes while a
// change of the defaults is between its read and its write waits for it,
// so the defaults do not write back a project read before the grant (which
// would take the revision back); and of two grants decided on the same
// revision, the second is refused.
func TestChangesOfAProjectDoNotLoseARevision(t *testing.T) {
	ctx := context.Background()
	ps, as := services(t)
	for _, alias := range []string{"gw", "gw2"} {
		if _, err := as.Add(ctx, auth.AddRequest{Alias: alias, Kind: auth.KindAnthropicGateway, Gateway: &auth.GatewaySpec{BaseURL: "https://llm.company.example", Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}, Secret: []byte("k")}); err != nil {
			t.Fatal(err)
		}
	}
	v, err := ps.Add(ctx, "product", "")
	if err != nil {
		t.Fatal(err)
	}
	start := v.PolicyRevision
	// waits runs call while the hook holds its change between read and
	// write, and reports whether call finished before the hook let go.
	waits := func(call func() error) (done chan error, early bool) {
		done = make(chan error, 1)
		go func() { done <- call() }()
		select {
		case err := <-done:
			done <- err
			return done, true
		case <-time.After(150 * time.Millisecond):
			return done, false
		}
	}

	var grant chan error
	ps.beforeDefaultsWrite = func() {
		ps.beforeDefaultsWrite = nil
		var early bool
		grant, early = waits(func() error {
			_, err := ps.Allow(ctx, "product", "claude", "gw", false)
			return err
		})
		if early {
			t.Error("a grant ran between the read and the write of a change of the defaults")
		}
	}
	model := "m"
	if _, err := ps.SetDefaults(ctx, "product", DefaultsUpdate{Model: &model}); err != nil {
		t.Fatal(err)
	}
	if err := <-grant; err != nil {
		t.Fatal(err)
	}
	if v, _ := ps.Show(ctx, "product"); v.PolicyRevision != start+1 || len(v.Grants) != 1 {
		t.Fatalf("after a grant and a change of the defaults: revision %d (want %d), grants %d", v.PolicyRevision, start+1, len(v.Grants))
	}

	// Two grants decided on the same revision: the second waits for the
	// first and is refused.
	read := start + 1
	var second chan error
	ps.afterCheck = func() {
		ps.afterCheck = nil
		var early bool
		second, early = waits(func() error {
			_, err := ps.AllowAt(ctx, Expect{Revision: read}, "product", "claude", "gw2", true)
			return err
		})
		if early {
			t.Error("a grant ran between the check and the write of another")
		}
	}
	if _, err := ps.AllowAt(ctx, Expect{Revision: read}, "product", "claude", "gw2", false); err != nil {
		t.Fatal(err)
	}
	var e *ops.Error
	if err := <-second; !errors.As(err, &e) || e.Code != CodeProjectChanged {
		t.Fatalf("the second grant decided on the same revision = %v", err)
	}
}

// TestAGrantOfAnAliasGivenToAnotherProfileIsRefused: the expectation names
// the profile's id; a grant or revoke of an alias that names another
// profile now, or whose metadata changed, is refused and changes nothing.
func TestAGrantOfAnAliasGivenToAnotherProfileIsRefused(t *testing.T) {
	ctx := context.Background()
	ps, as := services(t)
	add := func(alias string) *store.AuthProfile {
		if _, err := as.Add(ctx, auth.AddRequest{Alias: alias, Kind: auth.KindAnthropicGateway, Gateway: &auth.GatewaySpec{BaseURL: "https://llm.company.example", Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}, Secret: []byte("k")}); err != nil {
			t.Fatal(err)
		}
		p, err := as.ByAlias(ctx, alias)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := add("gw")
	if _, err := ps.Add(ctx, "product", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := as.Rename(ctx, "gw", "gw-old"); err != nil {
		t.Fatal(err)
	}
	add("gw")
	changed := func(err error) bool {
		var e *ops.Error
		return errors.As(err, &e) && e.Code == CodeProfileChanged
	}
	if _, err := ps.AllowAt(ctx, Expect{ProfileID: first.ID}, "product", "claude", "gw", false); !changed(err) {
		t.Fatalf("a grant of an alias given to another profile = %v", err)
	}
	if v, _ := ps.Show(ctx, "product"); len(v.Grants) != 0 {
		t.Fatalf("the refused grant was made: %+v", v.Grants)
	}
	if _, err := ps.AllowAt(ctx, Expect{ProfileID: first.ID, ProfileRevision: first.MetadataRevision}, "product", "claude", "gw-old", false); err != nil {
		t.Fatal(err)
	}
	moved := "https://llm.company.example/moved"
	if _, err := as.RouteSet(ctx, "gw-old", auth.ProtocolAnthropicMessages, auth.RouteUpdate{BaseURL: &moved}); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.RevokeAt(ctx, Expect{ProfileID: first.ID, ProfileRevision: first.MetadataRevision}, "product", "claude", "gw-old"); !changed(err) {
		t.Fatalf("a revoke of a profile whose route changed = %v", err)
	}
	if _, err := ps.AllowAt(ctx, Expect{Revision: -1}, "product", "claude", "gw", false); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a negative revision = %v", err)
	}
}

// TestAProjectIsAddedWithItsWorkflowsFlag: the flag is part of the project
// when it is created, so no grant lands on a project that does not have it
// yet.
func TestAProjectIsAddedWithItsWorkflowsFlag(t *testing.T) {
	ps, _ := services(t)
	v, err := ps.AddRequiring(context.Background(), "product", "", nil, false, true)
	if err != nil || !v.RequiresWorkflows {
		t.Fatalf("a project added with the flag = %+v, %v", v, err)
	}
	if v, err = ps.Add(context.Background(), "other", ""); err != nil || v.RequiresWorkflows {
		t.Fatalf("a project added without it = %+v, %v", v, err)
	}
}
