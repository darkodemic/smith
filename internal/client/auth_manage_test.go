package client_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/daemontest"
	"github.com/darkodemic/smith/internal/gitident"
)

func TestRouteProtocolsMatchTheDaemon(t *testing.T) {
	if !reflect.DeepEqual([]string{client.ProtocolAnthropicMessages, client.ProtocolOpenAIResponses}, auth.Protocols) {
		t.Fatalf("the client's protocols differ from the daemon's %v", auth.Protocols)
	}
	for _, p := range auth.Protocols {
		if !reflect.DeepEqual(client.RouteRoles(p), auth.RequiredRolesFor(p)) {
			t.Fatalf("roles of %s = %v, the daemon wants %v", p, client.RouteRoles(p), auth.RequiredRolesFor(p))
		}
	}
	if client.RouteRoles("grpc") != nil {
		t.Fatal("an unknown protocol has roles")
	}
}

// TestProfileUpkeep runs the changes of an existing profile against a
// daemon: the look at one, its checks, a new name, a new credential, the
// routes of a gateway, and nothing that comes back holds a credential.
func TestProfileUpkeep(t *testing.T) {
	h := daemontest.Start(t)
	s := open(t, h)
	ctx := context.Background()
	first, second := strings.Repeat("Kd7pW3xQ", 4), strings.Repeat("Tn4rB8mZ", 4)
	claude := map[string]string{"primary": "company-opus", "opus": "company-opus", "sonnet": "company-sonnet", "haiku": "company-haiku"}
	if _, err := client.AddProfile(ctx, s.Scoped("add"), client.NewProfile{Alias: "company", Kind: client.KindAnthropicGateway, BaseURL: "https://llm.company.example", Models: claude, Secret: first}); err != nil {
		t.Fatal(err)
	}
	p, err := client.InspectProfile(ctx, s, "company")
	if err != nil || p.Alias != "company" || len(p.Routes) != 1 || !p.SecretAvailable {
		t.Fatalf("inspect = %+v, %v", p, err)
	}
	if _, err := client.InspectProfile(ctx, s, "nobody"); err == nil {
		t.Fatal("a profile that does not exist was inspected")
	}
	checks, err := client.CheckProfile(ctx, s, "company", false)
	if err != nil || len(checks) == 0 {
		t.Fatalf("checks = %+v, %v", checks, err)
	}
	for _, c := range checks {
		if c.Check == "" || (c.Status != "PASS" && c.Status != "WARN" && c.Status != "FAIL") {
			t.Fatalf("a check without a name or a status: %+v", c)
		}
	}

	if p, err = client.RenameProfile(ctx, s.Scoped("rename"), "company", "bedrock"); err != nil || p.Alias != "bedrock" {
		t.Fatalf("rename = %+v, %v", p, err)
	}
	change, err := client.ImportProfileSecret(ctx, s.Scoped("import"), "bedrock", second, nil)
	if err != nil || change.Profile.Alias != "bedrock" || !change.Profile.SecretAvailable {
		t.Fatalf("import = %+v, %v", change, err)
	}

	// A second route makes the same key serve Codex; it changes and goes.
	url := "https://llm.company.example"
	p, err = client.AddProfileRoute(ctx, s.Scoped("route-add"), "bedrock", client.ProfileRoute{Protocol: client.ProtocolOpenAIResponses, BaseURL: &url, Models: map[string]string{"primary": "company-gpt"}})
	if err != nil || len(p.Routes) != 2 || !reflect.DeepEqual(p.Agents, []string{"claude", "codex"}) {
		t.Fatalf("route add = %+v, %v", p, err)
	}
	p, err = client.SetProfileRoute(ctx, s.Scoped("route-set"), "bedrock", client.ProfileRoute{Protocol: client.ProtocolOpenAIResponses, Models: map[string]string{"primary": "company-gpt-2"}})
	if err != nil || routeOf(p, client.ProtocolOpenAIResponses).Models["primary"] != "company-gpt-2" || routeOf(p, client.ProtocolOpenAIResponses).BaseURL != url {
		t.Fatalf("route set = %+v, %v", p, err)
	}
	if p, err = client.RemoveProfileRoute(ctx, s.Scoped("route-remove"), "bedrock", client.ProtocolOpenAIResponses); err != nil || len(p.Routes) != 1 {
		t.Fatalf("route remove = %+v, %v", p, err)
	}
	if change, err = client.SetProfileBetas(ctx, s.Scoped("betas"), "bedrock", true); err != nil || change.Profile.Alias != "bedrock" {
		t.Fatalf("betas = %+v, %v", change, err)
	}
	// Rotation belongs to a claude.ai login; a gateway has none to rotate.
	if _, err := client.SetProfileRotation(ctx, s.Scoped("rotation"), "bedrock", true); err == nil {
		t.Fatal("a gateway profile was taken into account rotation")
	}

	// A git-forge profile: its identity and its signing key.
	api := &fakeForge{}
	plan, err := client.PlanForge(ctx, api, client.ForgeRequest{Alias: "gh-work", Host: "github"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.AddForgeProfile(ctx, s.Scoped("forge"), plan, madeUpToken, time.Now().Add(90*24*time.Hour).UTC().Truncate(time.Second), nil); err != nil {
		t.Fatal(err)
	}
	id, _ := gitident.New("Alice Example", "alice@example.com")
	if change, err = client.SetProfileGitIdentity(ctx, s.Scoped("identity"), "gh-work", id); err != nil || change.Profile.GitForge == nil || change.Profile.GitForge.GitEmail != "alice@example.com" {
		t.Fatalf("identity = %+v, %v", change, err)
	}
	if change, err = client.SetProfileGitIdentity(ctx, s.Scoped("no-identity"), "gh-work", nil); err != nil || change.Profile.GitForge.GitName != "" {
		t.Fatalf("identity removed = %+v, %v", change, err)
	}
	before := change.Profile.GitForge.Signing
	if before == nil {
		t.Fatal("the profile has no signing key to begin with")
	}
	if change, err = client.SetProfileSigning(ctx, s.Scoped("unsign"), "gh-work", false); err != nil || change.Profile.GitForge.Signing != nil {
		t.Fatalf("signing off = %+v, %v", change, err)
	}
	if change, err = client.SetProfileSigning(ctx, s.Scoped("sign"), "gh-work", true); err != nil || change.Profile.GitForge.Signing == nil || change.Profile.GitForge.Signing.Fingerprint == before.Fingerprint {
		t.Fatalf("signing on = %+v, %v", change, err)
	}
	// A new token with its expiry.
	expires := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	if change, err = client.ImportProfileSecret(ctx, s.Scoped("forge-import"), "gh-work", second, &expires); err != nil || !change.Profile.GitForge.ExpiresAt.Equal(expires) {
		t.Fatalf("a new forge token = %+v, %v", change, err)
	}

	list, err := client.ListProfiles(ctx, s)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	for _, secret := range []string{first, second, madeUpToken} {
		if text := jsonOf(t, list) + jsonOf(t, change) + jsonOf(t, checks); strings.Contains(text, secret) {
			t.Fatalf("something that came back holds a credential")
		}
	}
}

func routeOf(p *client.AuthProfile, protocol string) *client.AuthRoute {
	for _, r := range p.Routes {
		if r != nil && r.Protocol == protocol {
			return r
		}
	}
	return &client.AuthRoute{}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
