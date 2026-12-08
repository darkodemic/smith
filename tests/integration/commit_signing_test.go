//go:build integration

package integration

import (
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/gitsign/keydoc"
	"github.com/darkodemic/smith/internal/sandbox"
)

// TestIntegrationCommitSigningInSandbox proves ADR-0035 D3 in the real
// interactive image: the signing key of a granted git-forge profile is
// staged as a root:dev 0640 file on a tmpfs with the git configuration that
// signs with it, the image's ssh-keygen accepts that file for the sandbox
// user although it is group-readable (OpenSSH checks the mode only of a key
// the caller owns), git signs commits in a repository of the profile's host
// and verifies them through allowed_signers, a tag with a message is signed
// (an empty message too), a tag without one is refused at once whatever the
// agent's shell has for an editor and `git tag --no-sign` stays lightweight,
// a repository without such a remote stays
// unsigned, and `auth set --no-signing` and `--signing` reach the running
// sandbox: after the first the commit succeeds unsigned, after the second
// it carries the new key. After a key was removed while the sandbox was
// stopped, the next start stages nothing and commits unsigned. The forge
// is never contacted.
func TestIntegrationCommitSigningInSandbox(t *testing.T) {
	h := newHarnessWith(t, harnessOptions{interactive: true})
	expires := time.Now().Add(100 * 24 * time.Hour).UTC().Truncate(time.Second)
	var view auth.View
	h.mustCall(controlapi.MethodAuthAdd, controlapi.AuthAddParams{Alias: "sign-gh", Kind: auth.TypeGitForge, Secret: "github_pat_FAKE_signing",
		GitForge: &controlapi.GitForgeParams{Host: "github.com", Forge: gitforge.ForgeGitHub, Permissions: gitforge.DefaultPermissions(gitforge.ForgeGitHub, false),
			ExpiresAt: expires, GitName: "Alice Jones", GitEmail: "alice.jones@acme.example"}}, &view)
	if view.GitForge == nil || view.GitForge.Signing == nil {
		t.Fatalf("the profile must get a signing key: %+v", view.GitForge)
	}
	first := view.GitForge.Signing.Fingerprint
	var pv map[string]any
	h.mustCall(controlapi.MethodProjectAdd, controlapi.ProjectAddParams{Name: "sign-project"}, &pv)
	h.mustCall(controlapi.MethodProjectAuthAllow, controlapi.ProjectGrantParams{Name: "sign-project", Alias: "sign-gh"}, &pv)

	var created, started sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "sign-demo", Adapter: "fake", Project: "sign-project"}, &created)
	if sg := created.GitIdentity.Signing; len(sg) != 1 || sg[0].State != "" || sg[0].Fingerprint != first {
		t.Fatalf("signing of a created sandbox = %+v", sg)
	}
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "sign-demo"}, &started)
	if sg := started.GitIdentity.Signing; len(sg) != 1 || sg[0].Host != "github.com" || sg[0].State != gitident.SigningSigned || sg[0].Fingerprint != first {
		t.Fatalf("signing of a started sandbox = %+v", sg)
	}

	keyPath := keydoc.Path("github.com")
	sh := func(script string) (string, int) {
		t.Helper()
		out, code := h.exec(started, "/bin/sh", "-c", script+" 2>&1")
		return strings.TrimSpace(out), code
	}
	if out, code := sh("stat -c '%U:%G %a' " + keyPath + " " + keydoc.ConfigPath("github.com") + " " + keydoc.Dir + " | tr '\\n' ' '"); code != 0 || out != "root:dev 640 root:dev 640 root:dev 750" {
		t.Fatalf("staged key, configuration and directory = %q (%d)", out, code)
	}
	if out, code := sh("grep -c 'path = \"" + keydoc.ConfigPath("github.com") + "\"' ~/.config/git/smith/github.com.gitconfig; grep -c signingkey ~/.config/git/smith/github.com.gitconfig || true"); code != 0 || out != "1\n0" {
		t.Fatalf("the home must include the staged configuration and hold no signing block: %q (%d)", out, code)
	}
	if out, code := sh("findmnt -no FSTYPE --target " + keyPath); code != 0 || out != "tmpfs" {
		t.Fatalf("the key must live on a tmpfs, got %q (%d)", out, code)
	}
	if out, code := sh("ssh-keygen -l -f " + keyPath); code != 0 || !strings.Contains(out, first) {
		t.Fatalf("ssh-keygen must read the group-readable key as dev: %q (%d)", out, code)
	}
	t.Logf("image: %s", func() string { out, _ := sh("git --version; ssh -V"); return out }())

	// A repository of the profile's host: the commit and the tag are
	// signed and verify against allowed_signers.
	repo := "set -e; d=/tmp/sign-repo; rm -rf \"$d\"; git init -q \"$d\"; cd \"$d\"; git remote add origin https://github.com/acme/api.git; "
	out, code := sh(repo + "git commit -q --allow-empty -m 'feat: signed'; git verify-commit HEAD; git log -1 --show-signature; " +
		"git tag v1 -m release; git tag -a v2 -m release; git tag v3 -m ''; for t in v1 v2 v3; do test \"$(git cat-file -t $t)\" = tag; git verify-tag $t; done; " +
		"git tag --no-sign light; test \"$(git cat-file -t light)\" = commit")
	if code != 0 || !strings.Contains(out, `Good "git" signature for alice.jones@acme.example`) || !strings.Contains(out, first) {
		t.Fatalf("signed commit and tags in a repository on github.com = %q (%d)", out, code)
	}
	// A tag without a message is refused, not held for an editor: as the
	// exec has it, with the editor Claude Code sets, and with no editor
	// variable on a terminal that could run one. Nothing is made.
	t.Logf("editors in the image: %s", func() string {
		out, _ := sh("echo GIT_EDITOR=${GIT_EDITOR-unset} EDITOR=${EDITOR-unset} VISUAL=${VISUAL-unset} TERM=${TERM-unset}; command -v editor vi vim nano || true")
		return out
	}())
	for _, editor := range []string{"", "GIT_EDITOR=true", "env -u GIT_EDITOR -u EDITOR -u VISUAL TERM=xterm-256color"} {
		out, code := sh("cd /tmp/sign-repo && " + editor + " timeout 20 git tag bare </dev/null 2>&1; rc=$?; git rev-parse -q --verify refs/tags/bare >/dev/null && echo made; exit $rc")
		if code == 0 || code == 124 || strings.Contains(out, "made") {
			t.Fatalf("%q: a tag without a message must be refused at once and make nothing: %q (%d)", editor, out, code)
		}
		t.Logf("%q git tag bare: %s (%d)", editor, out, code)
	}
	signedHead := "cd /tmp/sign-repo && git commit -q --allow-empty -m next && git cat-file commit HEAD | grep -c 'BEGIN SSH SIGNATURE' || true"

	// No remote on the profile's host: unsigned, and still a commit.
	out, code = sh("set -e; d=/tmp/plain-repo; rm -rf \"$d\"; git init -q \"$d\"; cd \"$d\"; git commit -q --allow-empty -m plain; git cat-file commit HEAD | grep -c 'BEGIN SSH SIGNATURE' || true")
	if code != 0 || out != "0" {
		t.Fatalf("a repository without a remote must stay unsigned: %q (%d)", out, code)
	}

	// --no-signing reaches the running sandbox: the key file is gone, and
	// the next commit succeeds without a signature instead of failing on it.
	off, on := false, true
	var res controlapi.AuthMutationResult
	h.mustCall(controlapi.MethodAuthSet, controlapi.AuthSetParams{Alias: "sign-gh", Signing: &off}, &res)
	if len(res.RestagedSandboxes) != 1 || len(res.RestageErrors) != 0 {
		t.Fatalf("auth.set --no-signing restage = %+v", res)
	}
	if out, code := sh("test ! -e " + keyPath + " && test ! -e " + keydoc.Dir + " && echo gone"); code != 0 || out != "gone" {
		t.Fatalf("the key must be unstaged: %q (%d)", out, code)
	}
	if out, code := sh(signedHead); code != 0 || out != "0" {
		t.Fatalf("after --no-signing the commit must succeed unsigned: %q (%d)", out, code)
	}
	var info sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxInspect, controlapi.NameParams{Name: "sign-demo"}, &info)
	if sg := info.GitIdentity.Signing; len(sg) != 1 || sg[0].State != gitident.SigningNone {
		t.Fatalf("inspect after --no-signing = %+v", sg)
	}

	// --signing makes another key; commits carry it at once.
	res = controlapi.AuthMutationResult{}
	h.mustCall(controlapi.MethodAuthSet, controlapi.AuthSetParams{Alias: "sign-gh", Signing: &on}, &res)
	// The mutation result carries the profile as generic JSON; the view is
	// read back through auth.inspect.
	var after auth.View
	h.mustCall(controlapi.MethodAuthInspect, controlapi.AuthAliasParams{Alias: "sign-gh"}, &after)
	if after.GitForge == nil || after.GitForge.Signing == nil {
		t.Fatalf("the profile must have a key again: %+v", after.GitForge)
	}
	next := after.GitForge.Signing.Fingerprint
	if next == first {
		t.Fatalf("a new key must differ: %q, first %q", next, first)
	}
	out, code = sh(signedHead + "; cd /tmp/sign-repo && git log -1 --show-signature")
	if code != 0 || !strings.HasPrefix(out, "1") || !strings.Contains(out, next) || strings.Contains(out, first) {
		t.Fatalf("after --signing the commit must carry the new key: %q (%d)", out, code)
	}

	// The key is removed while the sandbox is stopped, when no restage can
	// reach it: the next start stages nothing, and git commits unsigned in
	// a fresh repository of the host.
	var stopped sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "sign-demo"}, &stopped)
	h.mustCall(controlapi.MethodAuthSet, controlapi.AuthSetParams{Alias: "sign-gh", Signing: &off}, &res)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "sign-demo"}, &started)
	if sg := started.GitIdentity.Signing; len(sg) != 1 || sg[0].State != gitident.SigningNone {
		t.Fatalf("signing after a start without a key = %+v", sg)
	}
	if out, code := sh("test ! -e " + keydoc.Dir + " && echo gone"); code != 0 || out != "gone" {
		t.Fatalf("nothing must be staged: %q (%d)", out, code)
	}
	if out, code := sh(repo + "git commit -q --allow-empty -m 'chore: no key'; git cat-file commit HEAD | grep -c 'BEGIN SSH SIGNATURE' || true"); code != 0 || out != "0" {
		t.Fatalf("a start without a key must commit unsigned: %q (%d)", out, code)
	}
}
