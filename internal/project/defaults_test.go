package project

import (
	"context"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

func sp(s string) *string { return &s }

func TestSetDefaultsSetsUnsetsAndKeepsRevision(t *testing.T) {
	ctx := context.Background()
	s, _ := services(t)
	if _, err := s.Add(ctx, "my-project", ""); err != nil {
		t.Fatal(err)
	}
	mem := int64(8 << 30)
	v, err := s.SetDefaults(ctx, "my-project", DefaultsUpdate{Agent: sp("claude"), Model: sp("claude-opus-5"), Egress: sp("public"), MemoryMax: &mem})
	if err != nil {
		t.Fatal(err)
	}
	want := store.ProjectDefaults{Agent: "claude", Model: "claude-opus-5", Egress: "public", MemoryMax: mem}
	if v.Defaults != want || v.PolicyRevision != 1 {
		t.Fatalf("after set: %+v rev %d", v.Defaults, v.PolicyRevision)
	}
	// A partial update leaves the other fields alone.
	v, err = s.SetDefaults(ctx, "my-project", DefaultsUpdate{Setup: sp("personal"), Unset: []string{DefaultModel, DefaultMemoryMax}})
	if err != nil {
		t.Fatal(err)
	}
	want = store.ProjectDefaults{Agent: "claude", Setup: "personal", Egress: "public"}
	if v.Defaults != want {
		t.Fatalf("after partial update: %+v", v.Defaults)
	}
	shown, err := s.Show(ctx, "my-project")
	if err != nil || shown.Defaults != want {
		t.Fatalf("show = %+v %v", shown, err)
	}
	if _, err := s.SetDefaults(ctx, "missing", DefaultsUpdate{Agent: sp("claude")}); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("unknown project = %v", err)
	}
}

func TestApplyDefaultsUpdateRefusesBadInput(t *testing.T) {
	zero := int64(0)
	cases := []struct {
		name string
		u    DefaultsUpdate
		want string
	}{
		{"nothing", DefaultsUpdate{}, "nothing to change"},
		{"empty agent", DefaultsUpdate{Agent: sp("")}, "--unset agent"},
		{"bad agent", DefaultsUpdate{Agent: sp("Claude!")}, "agent adapter name"},
		{"bad model", DefaultsUpdate{Model: sp("a b")}, "plain identifier"},
		{"bad setup", DefaultsUpdate{Setup: sp("../x")}, "valid setup name"},
		{"bad egress", DefaultsUpdate{Egress: sp("open")}, "allowlist or public"},
		{"zero memory", DefaultsUpdate{MemoryMax: &zero}, "positive"},
		{"unknown field", DefaultsUpdate{Unset: []string{"image"}}, "unknown field"},
		{"set and unset", DefaultsUpdate{Agent: sp("codex"), Unset: []string{DefaultAgent}}, "both set and unset"},
	}
	for _, c := range cases {
		_, err := ApplyDefaultsUpdate(store.ProjectDefaults{}, c.u)
		if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error()+ops.Coerce(err).Remediation, c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestProfileDefaultIsStoredCanonicallyAndUnset(t *testing.T) {
	vm := "vm"
	next, err := ApplyDefaultsUpdate(store.ProjectDefaults{}, DefaultsUpdate{Profile: &vm})
	if err != nil || next.Profile != "vm-isolated" {
		t.Fatalf("alias vm must be stored as vm-isolated: %+v, %v", next, err)
	}
	bad := "firecracker"
	if _, err := ApplyDefaultsUpdate(store.ProjectDefaults{}, DefaultsUpdate{Profile: &bad}); err == nil {
		t.Fatal("an unknown profile must be refused")
	}
	cleared, err := ApplyDefaultsUpdate(next, DefaultsUpdate{Unset: []string{DefaultProfile}})
	if err != nil || cleared.Profile != "" {
		t.Fatalf("unset profile: %+v, %v", cleared, err)
	}
	if _, err := ApplyDefaultsUpdate(next, DefaultsUpdate{Profile: &vm, Unset: []string{DefaultProfile}}); err == nil {
		t.Fatal("set and unset at once must be refused")
	}
}

// TestTerminalIsAProjectDefault (ADR-0038 D3).
func TestTerminalIsAProjectDefault(t *testing.T) {
	next, err := ApplyDefaultsUpdate(store.ProjectDefaults{Agent: "claude"}, DefaultsUpdate{Terminal: sp("herdr-core")})
	if err != nil || next.Terminal != "herdr-core" || next.Agent != "claude" {
		t.Fatalf("set: %+v, %v", next, err)
	}
	if _, err := ApplyDefaultsUpdate(next, DefaultsUpdate{Terminal: sp("tmux")}); ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "must be herdr-tui or herdr-core") {
		t.Fatalf("unknown terminal: %v", err)
	}
	cleared, err := ApplyDefaultsUpdate(next, DefaultsUpdate{Unset: []string{DefaultTerminal}})
	if err != nil || cleared.Terminal != "" || cleared.Agent != "claude" {
		t.Fatalf("unset: %+v, %v", cleared, err)
	}
}

// TestADefaultsChangeDecidedOnOtherSettingsIsRefused: a change of the
// defaults that names the settings and the policy revision it was decided
// on is refused, with nothing written, when the defaults, the rotation or
// the grants changed since; one decided on what the project has goes
// through, and no expectation expects nothing.
func TestADefaultsChangeDecidedOnOtherSettingsIsRefused(t *testing.T) {
	ctx := context.Background()
	s, as := services(t)
	if _, err := s.Add(ctx, "my-project", ""); err != nil {
		t.Fatal(err)
	}
	read := func() Expect {
		v, err := s.Show(ctx, "my-project")
		if err != nil {
			t.Fatal(err)
		}
		return Expect{Revision: v.PolicyRevision, Settings: &Settings{Defaults: v.Defaults, Rotation: v.Rotation.Enabled, AutoContinue: v.Rotation.AutoContinue, RotationStrategy: v.Rotation.Strategy}}
	}
	refused := func(err error) bool {
		var e *ops.Error
		return ops.CategoryOf(err) == ops.CategoryConflict && asOps(err, &e) && e.Code == CodeProjectChanged
	}
	unchanged := func(what string, want Expect) {
		t.Helper()
		if got := read(); got.Revision != want.Revision || *got.Settings != *want.Settings {
			t.Fatalf("%s wrote %+v over %+v", what, *got.Settings, *want.Settings)
		}
	}
	public := DefaultsUpdate{Egress: sp("public")}

	// The defaults changed since the read.
	before := read()
	if _, err := s.SetDefaults(ctx, "my-project", DefaultsUpdate{Model: sp("claude-opus-5")}); err != nil {
		t.Fatal(err)
	}
	now := read()
	if _, err := s.SetDefaultsAt(ctx, before, "my-project", public); !refused(err) {
		t.Fatalf("a change decided before another default changed = %v", err)
	}
	unchanged("a refused change", now)

	// The rotation changed since the read.
	before = now
	on := true
	if _, err := s.SetDefaults(ctx, "my-project", DefaultsUpdate{Rotation: &on}); err != nil {
		t.Fatal(err)
	}
	now = read()
	if _, err := s.SetDefaultsAt(ctx, before, "my-project", public); !refused(err) {
		t.Fatalf("a change decided before the rotation changed = %v", err)
	}
	unchanged("a change refused over the rotation", now)

	// The grants changed since the read: the settings alone match.
	if _, err := as.Add(ctx, auth.AddRequest{Alias: "litellm", Kind: auth.KindAnthropicGateway, Gateway: &auth.GatewaySpec{BaseURL: "https://llm.company.example", Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}, Secret: []byte("k")}); err != nil {
		t.Fatal(err)
	}
	before = now
	if _, err := s.Allow(ctx, "my-project", "claude", "litellm", false); err != nil {
		t.Fatal(err)
	}
	now = read()
	if _, err := s.SetDefaultsAt(ctx, before, "my-project", public); !refused(err) {
		t.Fatalf("a change decided before a grant = %v", err)
	}
	unchanged("a change refused over a grant", now)

	// Decided on what the project has, and without an expectation.
	v, err := s.SetDefaultsAt(ctx, now, "my-project", public)
	if err != nil || v.Defaults.Egress != "public" {
		t.Fatalf("a change decided on the project as it is = %+v, %v", v, err)
	}
	if v, err = s.SetDefaultsAt(ctx, Expect{}, "my-project", DefaultsUpdate{Unset: []string{DefaultEgress}}); err != nil || v.Defaults.Egress != "" {
		t.Fatalf("a change that expects nothing = %+v, %v", v, err)
	}
}
