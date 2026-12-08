//go:build integration

package integration

import (
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/sandbox"
)

// TestIntegrationM13fGitIdentity proves ADR-0021 in the real interactive
// image, as the sandbox user over SSH: the git-forge profile's identity is
// what a repository with a remote on the profile's host commits under, the
// identity the profiles share is the default for a repository without a
// remote, the operator's own identity from the create request takes over
// once the profile has none, `auth set` reaches the running sandbox, and
// `git config --global` in the sandbox lands in ~/.gitconfig, which smith
// never overwrites. The image's git must know includeIf hasconfig (2.36+).
func TestIntegrationM13fGitIdentity(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	key := newDeviceKey(t, "laptop")
	var added controlapi.AccessKey
	h.mustCall(controlapi.MethodAccessKeyAdd, controlapi.AccessKeyAddParams{Device: "laptop", PublicKey: key.line, AllSandboxes: true}, &added)

	expires := time.Now().Add(100 * 24 * time.Hour).UTC().Truncate(time.Second)
	var view auth.View
	h.mustCall(controlapi.MethodAuthAdd, controlapi.AuthAddParams{Alias: "ident-gh", Kind: auth.TypeGitForge, Secret: "github_pat_FAKE_identity",
		GitForge: &controlapi.GitForgeParams{Host: "github.com", Forge: gitforge.ForgeGitHub, Permissions: gitforge.DefaultPermissions(gitforge.ForgeGitHub, false),
			ExpiresAt: expires, GitName: "Alice Jones", GitEmail: "alice.jones@acme.example"}}, &view)
	var pv map[string]any
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "ident-project"}, &pv)
	h.mustCall(controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: "ident-project", Alias: "ident-gh"}, &pv)

	own := &gitident.Identity{Name: "Alice Jones", Email: "alice@personal.example"}
	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "ident-demo", Adapter: "fake", Project: "ident-project", GitIdentity: own}, &created)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "ident-demo"}, &started)
	if started.GitIdentity == nil || started.GitIdentity.DefaultSource != gitident.SourceProject {
		t.Fatalf("start git identity = %+v", started.GitIdentity)
	}
	c, err := sshDial(started.Access.EndpointPort, key, hostKeyOf(t, h.describe("ident-demo")))
	if err != nil {
		t.Fatalf("ssh: %v", err)
	}
	defer func() { _ = c.Close() }()
	t.Logf("sandbox %s", sshOutput(t, c, "git --version"))

	// committer reports who a commit in a fresh repository with the given
	// remote names, author and committer, by making one.
	committer := func(remote string) string {
		t.Helper()
		script := "set -e; d=$(mktemp -d); cd \"$d\"; git init -q; "
		if remote != "" {
			script += "git remote add origin " + remote + "; "
		}
		script += "git commit -q --allow-empty -m probe; git log -1 --format='%an <%ae>|%cn <%ce>'"
		return sshOutput(t, c, script+" 2>&1")
	}
	work := "Alice Jones <alice.jones@acme.example>"
	if got := committer("https://github.com/acme/api.git"); got != work+"|"+work {
		t.Fatalf("repository on github.com commits as %q", got)
	}
	if got := committer(""); got != work+"|"+work {
		t.Fatalf("the one profile's identity is the default; got %q", got)
	}
	if got := sshOutput(t, c, "stat -c '%U:%G' ~/.config/git/config ~/.gitconfig | tr '\\n' ' '"); got != "dev:dev dev:dev" {
		t.Fatalf("owners = %q", got)
	}

	// The agent's own global setting lands in ~/.gitconfig and wins.
	sshOutput(t, c, "git config --global core.editor true")
	if got := sshOutput(t, c, "grep -c 'editor = true' ~/.gitconfig; grep -c editor ~/.config/git/config || true"); got != "1\n0" {
		t.Fatalf("git config --global must write ~/.gitconfig: %q", got)
	}

	// Clearing the profile's identity reaches the running sandbox: the
	// operator's identity from the create request becomes the default.
	var res controlapi.AuthMutationResult
	h.mustCall(controlapi.MethodAuthSet, controlapi.AuthSetParams{Alias: "ident-gh", ClearGitIdentity: true}, &res)
	if len(res.RestagedSandboxes) != 1 || len(res.RestageErrors) != 0 {
		t.Fatalf("auth.set restage = %+v", res)
	}
	mine := own.String()
	if got := committer("https://github.com/acme/api.git"); got != mine+"|"+mine {
		t.Fatalf("after the profile lost its identity, github.com commits as %q", got)
	}
	if got := sshOutput(t, c, "grep -c 'editor = true' ~/.gitconfig"); got != "1" {
		t.Fatalf("~/.gitconfig must survive a restage: %q", got)
	}
}
