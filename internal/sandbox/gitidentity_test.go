package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/gitident"
)

// TestStartWritesTheGitIdentity covers ADR-0021 D3, D4 and D7: the profile
// identity covers its host, the host identity from the create request is
// the default while the profiles do not cover everything alike, the files
// are written as the sandbox user, ~/.gitconfig is created once and then
// left alone, inspect shows the plan, and a changed profile identity
// reaches the running sandbox through the restage pass.
func TestStartWritesTheGitIdentity(t *testing.T) {
	h := newGitCredHarness(t)
	ctx := context.Background()
	expires := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	spec := gitForgeSpec(expires, "contents=write")
	spec.GitName, spec.GitEmail = "Alice Jones", "alice.jones@acme.example"
	gh, err := h.auth.Add(ctx, auth.AddRequest{Alias: "gh-acme", Kind: auth.TypeGitForge, GitForge: spec, Secret: []byte("github_pat_FAKE")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "acme", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "acme", "", "gh-acme", false); err != nil {
		t.Fatal(err)
	}
	own := &gitident.Identity{Name: "Alice Jones", Email: "alice@personal.example"}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fakeauth", Project: "acme", GitIdentity: own}); err != nil {
		t.Fatal(err)
	}
	started, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	// One profile with an identity: it covers its host and, being the only
	// one, is the project's default too.
	config, _ := h.runtimeState(started, "file:/home/dev/.config/git/config")
	host, _ := h.runtimeState(started, "file:/home/dev/.config/git/smith/github.com.gitconfig")
	if !strings.Contains(config.(string), `email = "alice.jones@acme.example"`) ||
		!strings.Contains(config.(string), `[includeIf "hasconfig:remote.*.url:https://github.com/**"]`) ||
		!strings.Contains(host.(string), `email = "alice.jones@acme.example"`) {
		t.Fatalf("config =\n%v\nhost file =\n%v", config, host)
	}
	if u, _ := h.runtimeState(started, "file-user:/home/dev/.config/git/config"); u != "dev" {
		t.Fatalf("config written as %v", u)
	}
	if uf, ok := h.runtimeState(started, "file:/home/dev/.gitconfig"); !ok || uf != gitident.UserFileComment {
		t.Fatalf("~/.gitconfig = %v", uf)
	}
	info, err := h.svc.Inspect(h.ctx, "demo")
	if err != nil || info.GitIdentity == nil || info.GitIdentity.DefaultSource != gitident.SourceProject || len(info.GitIdentity.Hosts) != 1 {
		t.Fatalf("inspect git identity = %+v %v", info.GitIdentity, err)
	}

	// The profile now commits under another address than the operator's
	// default: the restage pass rewrites the file of the running sandbox,
	// the default stays the profile's, and ~/.gitconfig, which the agent
	// may have written meanwhile, is not touched.
	rt := h.be.Runtime(started.Run.RuntimeID)
	rt.State.Set("file:/home/dev/.gitconfig", "[user]\n\temail = agent@sandbox\n")
	if _, err := h.auth.SetGitIdentity(ctx, "gh-acme", &gitident.Identity{Name: "Alice", Email: "alice@acme.example"}); err != nil {
		t.Fatal(err)
	}
	if res, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID); err != nil || len(res.Errors) != 0 {
		t.Fatalf("restage = %+v %v", res, err)
	}
	config, _ = h.runtimeState(started, "file:/home/dev/.config/git/config")
	if !strings.Contains(config.(string), `email = "alice@acme.example"`) || strings.Contains(config.(string), "alice.jones@acme.example") {
		t.Fatalf("config after the profile changed =\n%v", config)
	}
	if uf, _ := h.runtimeState(started, "file:/home/dev/.gitconfig"); uf != "[user]\n\temail = agent@sandbox\n" {
		t.Fatalf("~/.gitconfig was overwritten: %v", uf)
	}

	// Without an identity on the profile the host identity is the default.
	// The profile's host file stays included for its signing key alone: it
	// includes the staged signing configuration (ADR-0035 D3) and names
	// nobody.
	if _, err := h.auth.SetGitIdentity(ctx, "gh-acme", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID); err != nil {
		t.Fatal(err)
	}
	config, _ = h.runtimeState(started, "file:/home/dev/.config/git/config")
	host, _ = h.runtimeState(started, "file:/home/dev/.config/git/smith/github.com.gitconfig")
	if !strings.Contains(config.(string), `email = "alice@personal.example"`) || !strings.Contains(config.(string), "includeIf") ||
		strings.Contains(host.(string), "email =") || !strings.Contains(host.(string), "[include]") {
		t.Fatalf("config with the host identity only =\n%v\nhost file =\n%v", config, host)
	}
	// Without the key as well, nothing includes the host file any more.
	if _, err := h.auth.SetSigning(ctx, "gh-acme", false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID); err != nil {
		t.Fatal(err)
	}
	config, _ = h.runtimeState(started, "file:/home/dev/.config/git/config")
	if !strings.Contains(config.(string), `email = "alice@personal.example"`) || strings.Contains(config.(string), "includeIf") {
		t.Fatalf("config without identity and key =\n%v", config)
	}
	info, _ = h.svc.Inspect(h.ctx, "demo")
	if info.GitIdentity == nil || info.GitIdentity.DefaultSource != gitident.SourceHost || len(info.GitIdentity.Hosts) != 0 {
		t.Fatalf("inspect after clear = %+v", info.GitIdentity)
	}
}

// TestCreateRefusesAMalformedGitIdentity: the daemon validates what a
// client sends, since it lands in a configuration file and every commit.
func TestCreateRefusesAMalformedGitIdentity(t *testing.T) {
	h := newGitCredHarness(t)
	_, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "bad", Adapter: "fakeauth", GitIdentity: &gitident.Identity{Name: "Evil\n[core]", Email: "a@b"}})
	if err == nil || !strings.Contains(err.Error(), "git name") {
		t.Fatalf("malformed identity = %v", err)
	}
}
