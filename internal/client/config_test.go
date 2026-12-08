package client_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/daemontest"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
)

// TestKindsMatchTheDaemon holds the profile kinds and gateway roles the
// client names to the daemon's; the client does not link internal/auth.
func TestKindsMatchTheDaemon(t *testing.T) {
	if client.KindClaudeSubscription != auth.TypeClaudeSubscription || client.KindAnthropicGateway != auth.KindAnthropicGateway || client.KindOpenAIGateway != auth.KindOpenAIGateway {
		t.Fatal("a profile kind differs from the daemon's")
	}
	if client.CredentialLogin != auth.CredentialLogin || client.CredentialCodexLogin != auth.CredentialCodexLogin {
		t.Fatal("a login credential differs from the daemon's")
	}
	if client.TypeGitForge != auth.TypeGitForge || client.TypeAPIKey != auth.TypeAPIKey || client.GrantAny != auth.AgentAny || client.UpstreamBedrock != auth.UpstreamBedrock {
		t.Fatal("a git-forge or upstream constant differs from the daemon's")
	}
	for _, kind := range []string{client.KindAnthropicGateway, client.KindOpenAIGateway} {
		if want := auth.RequiredRolesFor(auth.ProtocolForKind(kind)); !reflect.DeepEqual(client.GatewayRoles(kind), want) {
			t.Fatalf("roles of %s = %v, the daemon wants %v", kind, client.GatewayRoles(kind), want)
		}
	}
	if client.GatewayRoles(client.KindClaudeSubscription) != nil {
		t.Fatal("a subscription has no gateway roles")
	}
}

func TestProjectFlows(t *testing.T) {
	h := daemontest.Start(t)
	s := open(t, h)
	ctx := context.Background()
	if list, err := client.ListProjects(ctx, s); err != nil || len(list) != 0 {
		t.Fatalf("no project yet: %v %v", list, err)
	}
	p, err := client.AddProject(ctx, s.Scoped("add"), controlapi.ProjectAddParams{Name: "storefront",
		Repos: []controlapi.ProjectRepo{{Name: "storefront", URL: "https://github.com/acme/storefront.git", Primary: true}}})
	if err != nil || p.Name != "storefront" || len(p.Repos) != 1 || !p.Repos[0].Primary {
		t.Fatalf("add = %+v, %v", p, err)
	}
	agent, egress := "fake", "allowlist"
	if p, err = client.SetProject(ctx, s.Scoped("set"), controlapi.ProjectSetParams{Name: "storefront", Agent: &agent, Egress: &egress}); err != nil || p.Defaults.Agent != "fake" || p.Defaults.Egress != "allowlist" {
		t.Fatalf("set = %+v, %v", p, err)
	}
	if p, err = client.SetProject(ctx, s.Scoped("unset"), controlapi.ProjectSetParams{Name: "storefront", Unset: []string{"egress"}}); err != nil || p.Defaults.Egress != "" || p.Defaults.Agent != "fake" {
		t.Fatalf("unset = %+v, %v", p, err)
	}
	if p, err = client.AddProjectRepo(ctx, s.Scoped("repo"), "storefront", controlapi.ProjectRepo{Name: "design", URL: "https://github.com/acme/design.git"}); err != nil || len(p.Repos) != 2 {
		t.Fatalf("repo add = %+v, %v", p, err)
	}
	if p, err = client.RemoveProjectRepo(ctx, s.Scoped("repo-rm"), "storefront", "design"); err != nil || len(p.Repos) != 1 {
		t.Fatalf("repo remove = %+v, %v", p, err)
	}
	if _, err := client.ShowProject(ctx, s, "nope"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("show of a missing project = %v", err)
	}

	// A gateway profile, granted to the project and taken away again.
	models, err := client.GatewayModels(ctx, s, "https://llm.company.example", "sk-test-key")
	if err != nil || len(models) == 0 {
		t.Fatalf("gateway models = %v, %v", models, err)
	}
	prof, err := client.AddProfile(ctx, s.Scoped("profile"), client.NewProfile{Alias: "company", Kind: client.KindAnthropicGateway,
		BaseURL: "https://llm.company.example", Secret: "sk-test-key",
		Models: map[string]string{"primary": models[0], "opus": models[0], "sonnet": models[1], "haiku": models[2]}})
	if err != nil || prof.Alias != "company" || !prof.Enabled || !prof.SecretAvailable || len(prof.Routes) != 1 {
		t.Fatalf("add profile = %+v, %v", prof, err)
	}
	if p, err = client.AllowProjectAuth(ctx, s.Scoped("allow"), "storefront", "claude", "company", true); err != nil || len(p.Grants) != 1 || !p.Grants[0].Default || p.Grants[0].ProfileAlias != "company" {
		t.Fatalf("allow = %+v, %v", p, err)
	}
	if p, err = client.RevokeProjectAuth(ctx, s.Scoped("revoke"), "storefront", "claude", "company"); err != nil || len(p.Grants) != 0 {
		t.Fatalf("revoke = %+v, %v", p, err)
	}
}

func TestProfileFlows(t *testing.T) {
	h := daemontest.Start(t)
	s := open(t, h)
	ctx := context.Background()
	const secret = "sk-test-key-that-must-not-come-back"
	if _, err := client.AddProfile(ctx, s.Scoped("add"), client.NewProfile{Alias: "codex-team", Kind: client.KindOpenAIGateway,
		BaseURL: "https://llm.company.example", Secret: secret, Models: map[string]string{"primary": "company-opus"}}); err != nil {
		t.Fatal(err)
	}
	var raw []map[string]any
	if err := client.ListProfilesInto(ctx, s, &raw); err != nil || len(raw) != 1 {
		t.Fatalf("list = %v, %v", raw, err)
	}
	// The daemon returns metadata only; nothing in the list is the key.
	if strings.Contains(strings.ToLower(strings.Join(flatten(raw[0]), " ")), secret) {
		t.Fatal("the list of profiles carries the credential")
	}
	if err := client.SetProfileEnabled(ctx, s.Scoped("off"), "codex-team", false); err != nil {
		t.Fatal(err)
	}
	list, err := client.ListProfiles(ctx, s)
	if err != nil || len(list) != 1 || list[0].Enabled {
		t.Fatalf("after disable: %+v, %v", list, err)
	}
	if err := client.SetProfileEnabled(ctx, s.Scoped("on"), "codex-team", true); err != nil {
		t.Fatal(err)
	}
	defaults, err := client.DefaultProfiles(ctx, s)
	if err != nil || defaults["codex"] != "codex-team" {
		t.Fatalf("the first profile of an agent is its default: %v, %v", defaults, err)
	}
	if err := client.SetDefaultProfile(ctx, s.Scoped("clear"), "codex", ""); err != nil {
		t.Fatal(err)
	}
	if defaults, _ = client.DefaultProfiles(ctx, s); defaults["codex"] != "" {
		t.Fatalf("defaults after clear: %v", defaults)
	}
	if err := client.SetDefaultProfile(ctx, s.Scoped("set"), "codex", "codex-team"); err != nil {
		t.Fatal(err)
	}
	// A profile that is still an agent's default is not removed by accident.
	if err := client.RemoveProfile(ctx, s.Scoped("rm"), "codex-team", false); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("remove of a profile in use = %v", err)
	}
	if err := client.RemoveProfile(ctx, s.Scoped("rm-force"), "codex-team", true); err != nil {
		t.Fatal(err)
	}
	if list, _ = client.ListProfiles(ctx, s); len(list) != 0 {
		t.Fatalf("after remove: %+v", list)
	}
}

func flatten(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case map[string]any:
		var out []string
		for _, e := range x {
			out = append(out, flatten(e)...)
		}
		return out
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, flatten(e)...)
		}
		return out
	}
	return nil
}

func TestAccessKeyFlows(t *testing.T) {
	h := daemontest.Start(t)
	s := open(t, h)
	ctx := context.Background()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " laptop"
	for bad, text := range map[string]string{
		"a private key": "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----\n",
		"two lines":     line + "\n" + line,
		"nothing":       "  \n",
	} {
		if _, err := client.CheckPublicKey(text); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%s passed the check: %v", bad, err)
		}
	}
	key, err := client.CheckPublicKey(line + "\n")
	if err != nil || key != line {
		t.Fatalf("check = %q, %v", key, err)
	}
	added, err := client.AddAccessKey(ctx, s.Scoped("add"), controlapi.AccessKeyAddParams{Device: "laptop", PublicKey: key, AllSandboxes: true})
	if err != nil || added.Device != "laptop" || added.Fingerprint == "" {
		t.Fatalf("add = %+v, %v", added, err)
	}
	keys, err := client.ListAccessKeys(ctx, s)
	if err != nil || len(keys) != 1 || keys[0].Revoked {
		t.Fatalf("list = %+v, %v", keys, err)
	}
	if _, err := client.RevokeAccessKey(ctx, s.Scoped("revoke"), "laptop", false); err != nil {
		t.Fatal(err)
	}
	keys, _ = client.ListAccessKeys(ctx, s)
	for _, k := range keys {
		if k.Device == "laptop" && !k.Revoked {
			t.Fatalf("the key is still valid after the revoke: %+v", k)
		}
	}
	if desc, err := client.DescribeAccess(ctx, s); err != nil || desc.HostUUID == "" {
		t.Fatalf("describe = %+v, %v", desc, err)
	}
}

func TestRemoteRegistry(t *testing.T) {
	daemontest.Start(t) // for the temporary home the registry lives in
	if list, err := client.ListRemotes(); err != nil || len(list) != 0 {
		t.Fatalf("empty registry: %v, %v", list, err)
	}
	if _, err := client.AddRemote("devbox", remote.Remote{}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a remote without a gateway = %v", err)
	}
	saved, err := client.AddRemote("devbox", remote.Remote{GatewayHost: "devbox.example"})
	if err != nil || saved.OperatorUser != remote.DefaultOperatorUser || saved.OperatorIdentity != client.DefaultOperatorIdentity || saved.KnownHostsFile != remote.DefaultKnownHostsFile {
		t.Fatalf("add = %+v, %v", saved, err)
	}
	if name, _, err := client.ResolveRemote(""); err != nil || name != "" {
		t.Fatalf("a registered remote is not in use by itself: %q, %v", name, err)
	}
	if prev, err := client.UseRemote("devbox"); err != nil || prev != "" {
		t.Fatalf("use = %q, %v", prev, err)
	}
	if name, source, err := client.ResolveRemote(""); err != nil || name != "devbox" || source != remote.SourceFile {
		t.Fatalf("resolve after use = %q %q, %v", name, source, err)
	}
	list, err := client.ListRemotes()
	if err != nil || len(list) != 1 || !list[0].Current || list[0].GatewayHost != "devbox.example" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	// A daemon that names no workstation pins nothing, and one that names
	// something that is no identity is refused before the registry is
	// written: saved, the file would not load again.
	if pinned, err := client.PinHostUUID(client.RemotesPath(), "devbox", ""); err != nil || pinned {
		t.Fatalf("no identity, no pin = %v, %v", pinned, err)
	}
	if _, err := client.PinHostUUID(client.RemotesPath(), "devbox", "not-an-identity"); ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("a made-up identity = %v", err)
	}
	if list, err := client.ListRemotes(); err != nil || len(list) != 1 || list[0].HostUUID != "" {
		t.Fatalf("the registry after a refused pin = %+v, %v", list, err)
	}
	// The first sync pins the workstation; another one under the name is refused.
	if pinned, err := client.PinHostUUID(client.RemotesPath(), "devbox", "11111111-1111-4111-8111-111111111111"); err != nil || !pinned {
		t.Fatalf("pin = %v, %v", pinned, err)
	}
	if pinned, err := client.PinHostUUID(client.RemotesPath(), "devbox", "11111111-1111-4111-8111-111111111111"); err != nil || pinned {
		t.Fatalf("pin again = %v, %v", pinned, err)
	}
	if _, err := client.PinHostUUID(client.RemotesPath(), "devbox", "22222222-2222-4222-8222-222222222222"); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("another workstation under the name = %v", err)
	}
	// A pinned remote that stops saying who it is, is refused as well.
	if _, err := client.PinHostUUID(client.RemotesPath(), "devbox", ""); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("a pinned remote without an identity = %v", err)
	}
	if prev, err := client.UseRemote(remote.LocalName); err != nil || prev != "devbox" {
		t.Fatalf("leave = %q, %v", prev, err)
	}
	if was, err := client.RemoveRemote("devbox"); err != nil || was {
		t.Fatalf("remove = %v, %v", was, err)
	}
}
