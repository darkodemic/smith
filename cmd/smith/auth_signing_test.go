package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/gitforge"
)

// TestAuthAddGitForgeSigning covers ADR-0035 at the CLI: a profile the
// operator owns gets its key registered with the token and recorded; an
// organisation-owned token gets the manual step with the key printed;
// --no-signing skips the key; auth set makes and removes it; signing-key
// prints it; import registers a key that is still unregistered.
func TestAuthAddGitForgeSigning(t *testing.T) {
	h := newCLIHarness(t)
	fv, _ := gitForgeSeams(t, nil)

	// Owned by the operator (no repositories, the form defaults to the
	// user): the URL asks for the account permission and the key is
	// registered right after the profile is stored.
	out := h.mustRunStdinAll("github_pat_FAKE\n", "auth", "add", "gh-me", "--type", "git-forge", "--git-name", "Alice", "--git-email", "d@example.com", "--secret-stdin")
	for _, want := range []string{"&statuses=read&git_signing_ssh_public_keys=write", "! SSH signing keys is set to write: the token registers the profile's commit signing key on your account",
		"✓ stored profile gh-me, expires ", "✓ signing key SHA256:", ` registered on github.com as "smith gh-me"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("add output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "settings/ssh/new") || strings.Contains(out, "ssh-ed25519 ") {
		t.Fatalf("a registered key needs no manual step:\n%s", out)
	}
	if len(fv.registerCalls) != 1 || fv.registerCalls[0].Token != "github_pat_FAKE" || fv.registerCalls[0].Title != "smith gh-me" || fv.registerCalls[0].Host != "github.com" || !strings.HasPrefix(fv.registerCalls[0].PublicKey, "ssh-ed25519 ") {
		t.Fatalf("register calls = %+v", fv.registerCalls)
	}
	v := h.inspectGitForge("gh-me")
	if v.GitForge.Signing == nil || v.GitForge.Signing.KeyID != "4242" || v.GitForge.Signing.RegisteredAt == nil || !strings.HasSuffix(v.GitForge.Signing.PublicKey, " smith gh-me") ||
		strings.Join(v.GitForge.Permissions, " ") != "contents=write pull_requests=write issues=read actions=read statuses=read git_signing_ssh_public_keys=write" {
		t.Fatalf("inspect = %+v perms %v", v.GitForge.Signing, v.GitForge.Permissions)
	}
	if text := h.mustRun("auth", "inspect", "gh-me"); !strings.Contains(text, "signing key:") || !strings.Contains(text, "(registered on github.com ") {
		t.Fatalf("inspect text = %s", text)
	}
	check := h.mustRun("auth", "check", "gh-me")
	for _, want := range []string{"signing ", "SSH ed25519 SHA256:", "signing-registered", "registered on github.com as key 4242", "signing-identity", "signatures verify for d@example.com"} {
		if !strings.Contains(check, want) {
			t.Fatalf("check lacks %q:\n%s", want, check)
		}
	}
	key := h.mustRun("auth", "signing-key", "gh-me")
	if strings.TrimSpace(key) != v.GitForge.Signing.PublicKey {
		t.Fatalf("signing-key = %q, want %q", key, v.GitForge.Signing.PublicKey)
	}
	var kj struct {
		Fingerprint string `json:"fingerprint"`
		KeyID       string `json:"key_id"`
	}
	h.runJSON(&kj, "auth", "signing-key", "gh-me")
	if kj.Fingerprint != v.GitForge.Signing.Fingerprint || kj.KeyID != "4242" {
		t.Fatalf("signing-key --json = %+v", kj)
	}

	// Owned by an organisation: no account permission on the form, no
	// registration call, the key printed with the page to add it on.
	fv.registerCalls = nil
	out = h.mustRunStdinAll("github_pat_FAKE\n", "auth", "add", "gh-work", "--type", "git-forge", "--repo", "https://github.com/acme/api", "--secret-stdin")
	for _, want := range []string{"&statuses=read\n", "! the profile's commit signing key cannot be registered by a token owned by acme; you add it once by hand after the profile is stored",
		"made; a token owned by an organisation cannot register it on your account", "→ add it once on this page as a Signing Key", "https://github.com/settings/ssh/new", "ssh-ed25519 ", " smith gh-work",
		"signed commits show as verified only with a git identity on the profile"} {
		if !strings.Contains(out, want) {
			t.Fatalf("org output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "git_signing_ssh_public_keys") || len(fv.registerCalls) != 0 {
		t.Fatalf("an organisation token must not ask for or try the registration:\n%s\n%v", out, fv.registerCalls)
	}
	if v := h.inspectGitForge("gh-work"); v.GitForge.Signing == nil || v.GitForge.Signing.KeyID != "" {
		t.Fatalf("org inspect = %+v", v.GitForge.Signing)
	}
	if text := h.mustRun("auth", "inspect", "gh-work"); !strings.Contains(text, "(registration not recorded: add it at https://github.com/settings/ssh/new)") {
		t.Fatalf("org inspect text = %s", text)
	}
	if check := h.mustRun("auth", "check", "gh-work"); !strings.Contains(check, "WARN") || !strings.Contains(check, "registration not recorded") || !strings.Contains(check, "smith auth signing-key gh-work") || !strings.Contains(check, "no git identity: signed commits show as unverified") {
		t.Fatalf("org check = %s", check)
	}

	// An owner the forge cannot classify counts as an organisation.
	fv.ownerErr = errors.New("HTTP 503")
	out = h.mustRunStdinAll("github_pat_FAKE\n", "auth", "add", "gh-unknown", "--type", "git-forge", "--repo", "https://github.com/alice/api", "--secret-stdin")
	if !strings.Contains(out, "! could not tell whether alice is a user or an organisation (HTTP 503); the signing key is added by hand") || strings.Contains(out, "git_signing_ssh_public_keys") {
		t.Fatalf("unclassified owner:\n%s", out)
	}
	fv.ownerErr = nil

	// A token the forge refuses the registration for: manual step, profile kept.
	fv.registerErr = gitforge.ErrSigningKeyForbidden
	out = h.mustRunStdinAll("github_pat_FAKE\n", "auth", "add", "gh-noperm", "--type", "git-forge", "--secret-stdin")
	if !strings.Contains(out, "! the token may not add signing keys to the account") || !strings.Contains(out, "https://github.com/settings/ssh/new") {
		t.Fatalf("forbidden registration:\n%s", out)
	}
	fv.registerErr = gitforge.ErrSigningKeyExists
	out = h.mustRunStdinAll("github_pat_FAKE\n", "auth", "add", "gh-dup", "--type", "git-forge", "--secret-stdin")
	if !strings.Contains(out, "! the signing key is already on an account at github.com") || strings.Contains(out, "settings/ssh/new") {
		t.Fatalf("duplicate registration:\n%s", out)
	}
	fv.registerErr = nil

	// --no-signing: no key, no permission, nothing to register.
	fv.registerCalls = nil
	out = h.mustRunStdinAll("github_pat_FAKE\n", "auth", "add", "gh-plain", "--type", "git-forge", "--no-signing", "--secret-stdin")
	if strings.Contains(out, "signing") || len(fv.registerCalls) != 0 {
		t.Fatalf("--no-signing output:\n%s", out)
	}
	if v := h.inspectGitForge("gh-plain"); v.GitForge.Signing != nil || strings.Contains(strings.Join(v.GitForge.Permissions, " "), "git_signing") {
		t.Fatalf("--no-signing inspect = %+v %v", v.GitForge.Signing, v.GitForge.Permissions)
	}
	if text := h.mustRun("auth", "inspect", "gh-plain"); !strings.Contains(text, "signing key:") || !strings.Contains(text, "(none: commits from sandboxes are not signed)") {
		t.Fatalf("inspect text = %s", text)
	}
	h.mustFail("has no signing key", "auth", "signing-key", "gh-plain")

	// auth set --signing makes a key the CLI cannot register (no token):
	// manual step now, or import later.
	out = h.mustRunAll("auth", "set", "gh-plain", "--signing")
	for _, want := range []string{"✓ gh-plain signs commits with SSH key SHA256:", "registered at the next `smith auth import gh-plain`", "https://github.com/settings/ssh/new", " smith gh-plain"} {
		if !strings.Contains(out, want) {
			t.Fatalf("set --signing lacks %q:\n%s", want, out)
		}
	}
	h.mustFail("already has a signing key", "auth", "set", "gh-plain", "--signing")
	// import registers it with the new token: the profile has no repositories, so the operator owns it.
	fv.registerCalls = nil
	out = h.mustRunStdinAll("github_pat_NEW\n", "auth", "import", "gh-plain", "--secret-stdin")
	if !strings.Contains(out, "&statuses=read&git_signing_ssh_public_keys=write") || !strings.Contains(out, "! SSH signing keys is set to write: the new token registers") ||
		!strings.Contains(out, "✓ replaced the token of gh-plain") || !strings.Contains(out, ` registered on github.com as "smith gh-plain"`) || len(fv.registerCalls) != 1 || fv.registerCalls[0].Token != "github_pat_NEW" {
		t.Fatalf("import registration:\n%s\n%v", out, fv.registerCalls)
	}
	if v := h.inspectGitForge("gh-plain"); v.GitForge.Signing == nil || v.GitForge.Signing.KeyID != "4242" || !strings.HasSuffix(strings.Join(v.GitForge.Permissions, " "), " git_signing_ssh_public_keys=write") {
		t.Fatalf("after import = %+v %v", v.GitForge.Signing, v.GitForge.Permissions)
	}
	// A registered key is left alone by the next import.
	fv.registerCalls = nil
	h.mustRunStdin("github_pat_NEW2\n", "auth", "import", "gh-plain", "--secret-stdin")
	if len(fv.registerCalls) != 0 {
		t.Fatalf("a registered key must not be registered again: %v", fv.registerCalls)
	}
	out = h.mustRunAll("auth", "set", "gh-plain", "--no-signing")
	if !strings.Contains(out, "✓ gh-plain no longer signs commits") || !strings.Contains(out, "remove the old key from the account at https://github.com/settings/ssh/new") {
		t.Fatalf("set --no-signing:\n%s", out)
	}
	if v := h.inspectGitForge("gh-plain"); v.GitForge.Signing != nil {
		t.Fatalf("after --no-signing = %+v", v.GitForge.Signing)
	}
	h.mustFail("has no signing key", "auth", "set", "gh-plain", "--no-signing")
	h.mustFail("--signing and --no-signing exclude each other", "auth", "set", "gh-plain", "--signing", "--no-signing")
	h.mustFail("goes alone", "auth", "set", "gh-plain", "--signing", "--git-name", "A", "--git-email", "a@b")

	// GitLab: the api scope registers; a generic forge gets no key.
	fv.registerCalls = nil
	out = h.mustRunStdinAll("glpat-FAKE\n", "auth", "add", "gl-me", "--type", "git-forge", "--host", "gitlab", "--secret-stdin")
	if !strings.Contains(out, ` registered on gitlab.com as "smith gl-me"`) || len(fv.registerCalls) != 1 || fv.registerCalls[0].Forge != gitforge.ForgeGitLab {
		t.Fatalf("gitlab registration:\n%s\n%v", out, fv.registerCalls)
	}
	out = h.mustRunStdinAll("t\n", "auth", "add", "gen", "--type", "git-forge", "--host", "git.example.com", "--username", "bot", "--secret-stdin")
	if strings.Contains(out, "signing") {
		t.Fatalf("generic forge must say nothing about signing:\n%s", out)
	}
	if text := h.mustRun("auth", "inspect", "gen"); strings.Contains(text, "signing key:") {
		t.Fatalf("generic inspect = %s", text)
	}
	h.mustFail("no documented signing key API", "auth", "set", "gen", "--signing")
	h.mustRunStdin("sk-ant-oat01-FAKE\n", "auth", "add", "claude-own", "--credential", "setup-token", "--secret-stdin")
	h.mustFail("belongs to git-forge profiles", "auth", "signing-key", "claude-own")
	h.mustFail("belongs to git-forge profiles", "auth", "set", "claude-own", "--signing")
}
