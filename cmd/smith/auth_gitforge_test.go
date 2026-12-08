package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/gitforge"
)

// fakeVerifier stands in for the forge API: it records every request,
// fails the repositories named in fail, and answers the authentication
// check with tokenInfo or tokenErr.
type fakeVerifier struct {
	fail       map[string]string
	calls      []gitforge.VerifyRequest
	tokenCalls []gitforge.TokenRequest
	tokenInfo  gitforge.TokenInfo
	tokenErr   error
	// orgs are the GitHub owners that are organisations; ownerErr makes
	// the classification fail. registerCalls records signing key
	// registrations, registerErr their outcome, registerID the key id.
	orgs          map[string]bool
	ownerErr      error
	registerCalls []gitforge.RegisterRequest
	registerErr   error
	registerID    string
}

func (f *fakeVerifier) OwnerIsOrg(_ context.Context, _, owner string) (bool, error) {
	if f.ownerErr != nil {
		return false, f.ownerErr
	}
	return f.orgs[owner], nil
}

func (f *fakeVerifier) RegisterSigningKey(_ context.Context, req gitforge.RegisterRequest) (gitforge.Registration, error) {
	f.registerCalls = append(f.registerCalls, req)
	if req.Forge == gitforge.ForgeGeneric {
		return gitforge.Registration{}, gitforge.ErrVerifyUnsupported
	}
	if f.registerErr != nil {
		return gitforge.Registration{}, f.registerErr
	}
	id := f.registerID
	if id == "" {
		id = "4242"
	}
	return gitforge.Registration{ID: id}, nil
}

func (f *fakeVerifier) VerifyPush(_ context.Context, req gitforge.VerifyRequest) error {
	f.calls = append(f.calls, req)
	if req.Forge == gitforge.ForgeGeneric {
		return gitforge.ErrVerifyUnsupported
	}
	if msg, ok := f.fail[req.Repo.String()]; ok {
		return errors.New(msg)
	}
	return nil
}

func (f *fakeVerifier) VerifyToken(_ context.Context, req gitforge.TokenRequest) (gitforge.TokenInfo, error) {
	f.tokenCalls = append(f.tokenCalls, req)
	if req.Forge == gitforge.ForgeGeneric {
		return gitforge.TokenInfo{}, gitforge.ErrVerifyUnsupported
	}
	if f.tokenErr != nil {
		return gitforge.TokenInfo{}, f.tokenErr
	}
	return f.tokenInfo, nil
}

// gitForgeSeams installs the test doubles for the verifier, the origin
// reader, the terminal test (non-interactive by default), the browser
// opener and the no-echo prompt, and restores them afterwards. The opener
// records every URL it is asked to open, so an unwanted open is visible.
func gitForgeSeams(t *testing.T, origins map[string]string) (*fakeVerifier, *[]string) {
	t.Helper()
	// acme is an organisation: its token cannot register a signing key,
	// so the template URL of the scoped tests carries no account permission.
	fv := &fakeVerifier{tokenInfo: gitforge.TokenInfo{Login: "alice"}, orgs: map[string]bool{"acme": true}}
	var opened []string
	oldV, oldO, oldT, oldB, oldP := newGitForgeVerifier, gitScanOrigin, stdinIsTerminal, browserOpener, promptSecret
	newGitForgeVerifier = func() gitforge.Verifier { return fv }
	gitScanOrigin = func(_ context.Context, dir string) (string, error) {
		if o, ok := origins[dir]; ok && o != "" {
			return o, nil
		}
		return "", errors.New("fatal: No such remote 'origin'")
	}
	stdinIsTerminal = func() bool { return false }
	browserOpener = func() func(string) error {
		return func(u string) error { opened = append(opened, u); return nil }
	}
	promptSecret = func(string) (string, error) { return "", errors.New("no terminal in tests") }
	t.Cleanup(func() {
		newGitForgeVerifier, gitScanOrigin, stdinIsTerminal, browserOpener, promptSecret = oldV, oldO, oldT, oldB, oldP
	})
	return fv, &opened
}

func mkClone(t *testing.T, root, rel string) string {
	t.Helper()
	dir := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

type gitForgeView struct {
	Alias    string `json:"alias"`
	Kind     string `json:"kind"`
	GitForge *struct {
		Host        string    `json:"host"`
		Forge       string    `json:"forge"`
		Owner       string    `json:"owner"`
		Username    string    `json:"username"`
		Repos       []string  `json:"repos"`
		Permissions []string  `json:"permissions"`
		ExpiresAt   time.Time `json:"expires_at"`
		GitName     string    `json:"git_name"`
		GitEmail    string    `json:"git_email"`
		Signing     *struct {
			PublicKey    string     `json:"public_key"`
			Fingerprint  string     `json:"fingerprint"`
			KeyID        string     `json:"key_id"`
			RegisteredAt *time.Time `json:"registered_at"`
		} `json:"signing"`
	} `json:"git_forge"`
	ExpiryKnown bool `json:"expiry_known"`
}

func (h *cliHarness) inspectGitForge(alias string) gitForgeView {
	h.t.Helper()
	var v gitForgeView
	h.runJSON(&v, "auth", "inspect", alias)
	return v
}

// TestAuthAddGitForgeWithRepositories covers the scoped flow: clones under
// --repos-from-path and --repo URLs name the repositories, the owner is
// derived from them and never from the path, several owners refuse with
// the groups listed, the host comes from the URLs, and every repository is
// verified for push access before the token is stored.
func TestAuthAddGitForgeWithRepositories(t *testing.T) {
	h := newCLIHarness(t)
	// The directory is named after a different owner on purpose: only the
	// origin URLs may decide the owner.
	root := filepath.Join(h.home, "Projects", "someone-else")
	api := mkClone(t, root, "api")
	web := mkClone(t, root, "nested/web")
	other := mkClone(t, root, "other")
	gl := mkClone(t, root, "gl")
	scratch := mkClone(t, root, "scratch")
	fv, opened := gitForgeSeams(t, map[string]string{
		api:   "git@github.com:acme/api.git",
		web:   "https://github.com/acme/web",
		other: "git@github.com:someone/else.git",
		gl:    "git@gitlab.com:acme/gl.git",
	})
	_ = scratch

	// Two GitHub owners under the directory: the command does not guess and
	// names no flag that would pick one; the fix is one profile per owner.
	_, errOut, code := h.runStdin("github_pat_FAKE\n", "auth", "add", "gh-work", "--type", "git-forge", "--host", "github", "--repos-from-path", root, "--secret-stdin")
	if code != 2 || !strings.Contains(errOut, "exactly one resource owner") || !strings.Contains(errOut, "acme: acme/api, acme/web") || !strings.Contains(errOut, "someone: someone/else") || !strings.Contains(errOut, "one profile per owner") || strings.Contains(errOut, "--owner") {
		t.Fatalf("two owners: %d %s", code, errOut)
	}
	if len(fv.calls)+len(fv.tokenCalls) != 0 {
		t.Fatal("nothing may be verified before the plan is settled")
	}

	// Without --host the clones decide it; two hosts under the directory
	// are named in the error.
	if _, errOut, code := h.runStdin("t\n", "auth", "add", "gh-work", "--type", "git-forge", "--repos-from-path", root, "--secret-stdin"); code != 2 || !strings.Contains(errOut, "github.com, gitlab.com") || !strings.Contains(errOut, "--host") {
		t.Fatalf("mixed hosts from the scan: %d %s", code, errOut)
	}

	// One owner, named by URLs only (https and ssh forms); the host is
	// derived from them, the scan is not used, the directory name is
	// irrelevant.
	out, errOut, code := h.runStdin("github_pat_FAKE\n", "auth", "add", "gh-work", "--type", "git-forge", "--repo", "git@github.com:acme/api.git", "--repo", "https://github.com/acme/web", "--expires-in", "90", "--secret-stdin")
	if code != 0 {
		t.Fatalf("add: %d %s %s", code, out, errOut)
	}
	wantURL := "https://github.com/settings/personal-access-tokens/new?name=smith-gh-work&description=Smith+git-forge+profile+gh-work.+Select%3A+acme%2Fapi%2C+acme%2Fweb&target_name=acme&expires_in=90&contents=write&pull_requests=write&issues=read&actions=read&statuses=read"
	for _, want := range []string{"smith auth add · git-forge profile gh-work on github.com\n", `· the token must reach 2 repositories on github.com, owner "acme"`, "      acme/api\n", "      acme/web\n",
		"→ open this URL and tick the 2 repositories under \"Only select repositories\"\n    " + wantURL + "\n", "✓ the token can push to the 2 repositories on github.com", "acme/api push OK", "acme/web push OK",
		"✓ stored profile gh-work, expires ", "Next\n  smith project auth allow PROJECT gh-work"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("add output lacks %q:\n%s", want, errOut)
		}
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("after add the step line is the result; stdout must stay empty (ADR-0030 D7):\n%s", out)
	}
	if all := out + errOut; strings.Contains(all, "workflows=write") || strings.Contains(all, "github_pat_FAKE") || strings.Contains(all, "someone-else") {
		t.Fatalf("add output must neither request Workflows, echo the token nor mention the directory:\n%s", all)
	}
	if len(*opened) != 0 {
		t.Fatalf("nothing may be opened when the token is piped in: %v", *opened)
	}
	if len(fv.calls) != 2 || fv.calls[0].Token != "github_pat_FAKE" || fv.calls[0].Forge != gitforge.ForgeGitHub || fv.calls[0].Host != "github.com" || fv.calls[0].Repo.String() != "acme/api" || len(fv.tokenCalls) != 0 {
		t.Fatalf("verifier calls = %+v %+v", fv.calls, fv.tokenCalls)
	}
	v := h.inspectGitForge("gh-work")
	if v.Kind != auth.TypeGitForge || !v.ExpiryKnown || v.GitForge == nil || v.GitForge.Host != "github.com" || v.GitForge.Forge != "github" || v.GitForge.Owner != "acme" || v.GitForge.Username != "x-access-token" ||
		strings.Join(v.GitForge.Repos, ",") != "acme/api,acme/web" || strings.Join(v.GitForge.Permissions, " ") != "contents=write pull_requests=write issues=read actions=read statuses=read" {
		t.Fatalf("inspect = %+v %+v", v, v.GitForge)
	}
	text := h.mustRun("auth", "inspect", "gh-work")
	for _, want := range []string{"forge:", "github on github.com", "owner:", "acme (derived from the repositories)", "repositories:", "acme/api, acme/web", "permissions:", "expires:", "days left"} {
		if !strings.Contains(text, want) {
			t.Fatalf("inspect text lacks %q:\n%s", want, text)
		}
	}
	check := h.mustRun("auth", "check", "gh-work")
	if !strings.Contains(check, "expiry") || !strings.Contains(check, "expires in 89 days") && !strings.Contains(check, "expires in 90 days") || !strings.Contains(check, "github.com:443 is on the egress allowlist") {
		t.Fatalf("check = %s", check)
	}
	if list := h.mustRun("auth", "list"); !strings.Contains(list, "git-forge") || !strings.Contains(list, "github.com (expires ") {
		t.Fatalf("list = %s", list)
	}
	db, err := os.ReadFile(filepath.Join(h.stateDir(), "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(db, []byte("github_pat")) {
		t.Fatal("token bytes reached the registry")
	}

	// The scan with --host keeps the clones on that host, reports the
	// others and the clone without an origin on stderr, and lists the
	// directory next to each repository. The path decides nothing else:
	// the owner is still the one from the URLs.
	fv.calls = nil
	out, errOut, code = h.runStdin("github_pat_FAKE\n", "auth", "add", "gl-work", "--type", "git-forge", "--host", "gitlab", "--repos-from-path", root, "--secret-stdin")
	if code != 0 {
		t.Fatalf("scan on gitlab: %d %s %s", code, out, errOut)
	}
	for _, want := range []string{`· the token must reach 1 repository on gitlab.com, owner "acme"`, "acme/gl  " + gl, "https://gitlab.com/-/user_settings/personal_access_tokens?name=smith-gl-work&description=", "&scopes=api,write_repository",
		"a fine-grained GitLab token has no prefilled form", "acme/gl push OK"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("gitlab output lacks %q:\n%s", want, errOut)
		}
	}
	for _, want := range []string{"! skipped " + scratch, "! skipped " + api + ": origin is on github.com", "! skipped " + other + ": origin is on github.com"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	if v := h.inspectGitForge("gl-work"); v.GitForge.Username != "oauth2" || v.GitForge.Owner != "acme" || strings.Join(v.GitForge.Permissions, " ") != "api=scope write_repository=scope" {
		t.Fatalf("gitlab inspect = %+v", v.GitForge)
	}

	// A repository the token cannot push to refuses the whole profile.
	fv.fail = map[string]string{"acme/web": "not visible to this token (HTTP 404)"}
	out, errOut, code = h.runStdin("github_pat_BAD\n", "auth", "add", "gh-bad", "--type", "git-forge", "--repo", "https://github.com/acme/api", "--repo", "https://github.com/acme/web", "--secret-stdin")
	if code == 0 || !strings.Contains(errOut, "refusing to store") || !strings.Contains(errOut, "✗ checking push access to 2 repositories on github.com") || !strings.Contains(errOut, "acme/web push FAILED: not visible") || strings.Contains(out+errOut, "stored profile") {
		t.Fatalf("failed verification: %d\nstdout %s\nstderr %s", code, out, errOut)
	}
	if list := h.mustRun("auth", "list"); strings.Contains(list, "gh-bad") {
		t.Fatal("a refused profile must not be stored")
	}
	fv.fail = nil

	// GitLab groups may differ: a GitLab token is account-wide, so no owner
	// is derived and the profile is accepted.
	out = h.mustRunStdinAll("glpat-FAKE\n", "auth", "add", "gl-groups", "--type", "git-forge", "--repo", "https://gitlab.com/grp/a", "--repo", "git@gitlab.com:other/b.git", "--allow-workflows", "--secret-stdin")
	if !strings.Contains(out, "! --allow-workflows has no effect on a gitlab forge") || !strings.Contains(out, "· the token must reach 2 repositories on gitlab.com\n") {
		t.Fatalf("gitlab groups output = %s", out)
	}
	if v := h.inspectGitForge("gl-groups"); v.GitForge.Owner != "" || len(v.GitForge.Repos) != 2 {
		t.Fatalf("gitlab groups inspect = %+v", v.GitForge)
	}

	// Refusals before anything is read or stored.
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"repo on another host than --host", []string{"auth", "add", "x", "--type", "git-forge", "--host", "github", "--repo", "https://gitlab.com/acme/gl", "--secret-stdin"}, "not on --host github.com"},
		{"repos on two hosts", []string{"auth", "add", "x", "--type", "git-forge", "--repo", "https://github.com/acme/api", "--repo", "https://gitlab.com/acme/gl", "--secret-stdin"}, "github.com, gitlab.com"},
		{"bare owner/name", []string{"auth", "add", "x", "--type", "git-forge", "--repo", "acme/api", "--secret-stdin"}, "https://HOST/acme/api"},
		{"credential in URL", []string{"auth", "add", "x", "--type", "git-forge", "--repo", "https://me:pw@github.com/acme/api", "--secret-stdin"}, "credentials"},
		{"scan finds nothing on host", []string{"auth", "add", "x", "--type", "git-forge", "--host", "codeberg.org", "--repos-from-path", root, "--secret-stdin"}, "no git checkout under"},
		{"scan path missing", []string{"auth", "add", "x", "--type", "git-forge", "--repos-from-path", filepath.Join(root, "missing"), "--secret-stdin"}, "cannot read"},
		{"expires none", []string{"auth", "add", "x", "--type", "git-forge", "--repo", "https://github.com/a/b", "--expires-in", "none", "--secret-stdin"}, "refused"},
		{"expires range", []string{"auth", "add", "x", "--type", "git-forge", "--repo", "https://github.com/a/b", "--expires-in", "400", "--secret-stdin"}, "out of range"},
		{"bad forge", []string{"auth", "add", "x", "--type", "git-forge", "--host", "github.com", "--forge", "bitbucket", "--secret-stdin"}, "not supported"},
		{"bad host", []string{"auth", "add", "x", "--type", "git-forge", "--host", "https://github.com", "--secret-stdin"}, "bare host name"},
		{"flags on other type", []string{"auth", "add", "x", "--type", "claude-subscription", "--host", "github.com", "--secret-stdin"}, "apply to --type git-forge only"},
		{"no-open on other type", []string{"auth", "add", "x", "--type", "claude-subscription", "--no-open", "--secret-stdin"}, "apply to --type git-forge only"},
		{"removed --owner", []string{"auth", "add", "x", "--type", "git-forge", "--owner", "acme", "--secret-stdin"}, "unknown flag: --owner"},
		{"removed --repos", []string{"auth", "add", "x", "--type", "git-forge", "--repos", "acme/api", "--secret-stdin"}, "unknown flag: --repos"},
		{"removed --repos-from", []string{"auth", "add", "x", "--type", "git-forge", "--repos-from", root, "--secret-stdin"}, "unknown flag: --repos-from"},
		{"removed --open", []string{"auth", "add", "x", "--type", "git-forge", "--open", "--secret-stdin"}, "unknown flag: --open"},
		{"removed --trust-domain", []string{"auth", "add", "x", "--trust-domain", "work", "--secret-stdin"}, "unknown flag: --trust-domain"},
		{"removed --trust-domain on project add", []string{"project", "add", "p", "--trust-domain", "work"}, "unknown flag: --trust-domain"},
		{"renamed --repos-from on project add", []string{"project", "add", "p", "--repos-from", root}, "unknown flag: --repos-from"},
		{"removed --profile on project auth allow", []string{"project", "auth", "allow", "p", "--profile", "x"}, "unknown flag: --profile"},
		{"removed --profile on project auth revoke", []string{"project", "auth", "revoke", "p", "--profile", "x"}, "unknown flag: --profile"},
	}
	for _, tc := range cases {
		_, errOut, code := h.runStdin("t\n", tc.args...)
		if code != 2 || !strings.Contains(errOut, tc.want) {
			t.Errorf("%s: exit %d (want 2), stderr %s", tc.name, code, errOut)
		}
	}
	if list := h.mustRun("auth", "list"); strings.Contains(list, " x ") {
		t.Fatal("a refused profile must not be stored")
	}
}

// TestAuthAddGitForgeSaysItInTheCommandsWords holds the words of the
// command where the client core, which decides, names an input neutrally:
// a refusal names the flag, a refused token says what the forge answered
// and what to run again, and a note about the expiry names --expires-in.
func TestAuthAddGitForgeSaysItInTheCommandsWords(t *testing.T) {
	h := newCLIHarness(t)
	fv, _ := gitForgeSeams(t, nil)
	add := func(alias string, more ...string) []string {
		return append([]string{"auth", "add", alias, "--type", "git-forge", "--secret-stdin"}, more...)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"forge kind", add("x", "--host", "git.example.com", "--forge", "bitbucket"), `--forge "bitbucket" is not supported; use github, gitlab or generic`},
		{"generic forge without a username", add("x", "--host", "git.example.com"), "a generic forge needs --username: git sends it next to the token and no convention exists for git.example.com"},
		{"username", add("x", "--host", "git.example.com", "--username", "two words"), `--username "two words" is not valid`},
	} {
		_, errOut, code := h.runStdin("t\n", tc.args...)
		if code != 2 || !strings.Contains(errOut, tc.want) {
			t.Errorf("%s: exit %d (want 2), stderr %s", tc.name, code, errOut)
		}
	}

	// A repository the token cannot push to: the forge's answer, without
	// the repository lines a second time, and the command to run again.
	fv.fail = map[string]string{"acme/web": "not visible to this token (HTTP 404)"}
	_, errOut, code := h.runStdin("t\n", add("gh-bad", "--repo", "https://github.com/acme/web")...)
	if code == 0 || !strings.Contains(errOut, "refusing to store the token: ") || strings.Contains(errOut, "the token was not stored") ||
		!strings.Contains(errOut, "every listed repository selected and Contents set to write, then rerun the command") || strings.Count(errOut, "acme/web push FAILED") != 1 {
		t.Fatalf("a refused push: exit %d, stderr %s", code, errOut)
	}
	fv.fail = nil

	// A rejected token has nothing to run again with the same token.
	fv.tokenErr = gitforge.ErrTokenRejected
	_, errOut, code = h.runStdin("t\n", add("gh-no")...)
	if code == 0 || !strings.Contains(errOut, "paste the token exactly as the forge showed it, or create a new one") || strings.Contains(errOut, "rerun the command") {
		t.Fatalf("a rejected token: exit %d, stderr %s", code, errOut)
	}
	fv.tokenErr = nil

	// An expiry the forge reports beyond the range: the flag stays.
	fv.tokenInfo = gitforge.TokenInfo{Login: "alice", ExpiresAt: time.Now().Add(3 * 365 * 24 * time.Hour)}
	if out := h.mustRunStdinAll("t\n", add("gh-far", "--expires-in", "30")...); !strings.Contains(out, "keeping --expires-in 30 (") {
		t.Fatalf("an expiry beyond the range: %s", out)
	}
	if list := h.mustRun("auth", "list"); strings.Contains(list, " x ") || strings.Contains(list, "gh-bad") || strings.Contains(list, "gh-no") {
		t.Fatalf("a refused profile was stored: %s", list)
	}
}

// TestAuthAddGitForgeWithoutRepositories covers the whole-account case:
// no repository, host by shorthand or default, no target_name on the form,
// and the best-effort authentication check (200 stores and prints the
// login, 401 refuses, anything else warns and stores).
func TestAuthAddGitForgeWithoutRepositories(t *testing.T) {
	h := newCLIHarness(t)
	fv, opened := gitForgeSeams(t, nil)

	// Default host github.com, verified through /user, expiry from --expires-in.
	fv.tokenInfo = gitforge.TokenInfo{Login: "alice"}
	out, errOut, code := h.runStdin("github_pat_FAKE\n", "auth", "add", "gh-test", "--type", "git-forge", "--secret-stdin")
	if code != 0 {
		t.Fatalf("add without repos: %d %s %s", code, out, errOut)
	}
	wantURL := "https://github.com/settings/personal-access-tokens/new?name=smith-gh-test&description=Smith+git-forge+profile+gh-test.+Select+the+repositories+its+sandboxes+may+reach.&expires_in=365&contents=write&pull_requests=write&issues=read&actions=read&statuses=read"
	for _, want := range []string{"! no repositories given: Smith verifies only that the token authenticates", `"All repositories", covers every repository of the account`,
		`→ open this URL and choose the repositories the token may reach; the form defaults to "All repositories", and the resource owner defaults to your account`, wantURL,
		"✓ token verified: it authenticates as alice\n      no repository was checked", "✓ stored profile gh-test, expires "} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("output lacks %q:\n%s", want, errOut)
		}
	}
	if strings.Contains(out+errOut, "target_name") || strings.Contains(out+errOut, "push access") {
		t.Fatalf("no owner and no push check without repositories:\n%s", out+errOut)
	}
	if len(fv.calls) != 0 || len(fv.tokenCalls) != 1 || fv.tokenCalls[0].Forge != gitforge.ForgeGitHub || fv.tokenCalls[0].Host != "github.com" || fv.tokenCalls[0].Token != "github_pat_FAKE" {
		t.Fatalf("verifier calls = %+v %+v", fv.calls, fv.tokenCalls)
	}
	if len(*opened) != 0 {
		t.Fatalf("piped token: nothing may be opened, got %v", *opened)
	}
	v := h.inspectGitForge("gh-test")
	if v.GitForge == nil || v.GitForge.Owner != "" || len(v.GitForge.Repos) != 0 || v.GitForge.Host != "github.com" {
		t.Fatalf("inspect = %+v", v.GitForge)
	}
	if left := time.Until(v.GitForge.ExpiresAt).Hours() / 24; left < 363 || left > 365 {
		t.Fatalf("expiry from --expires-in = %s", v.GitForge.ExpiresAt)
	}
	text := h.mustRun("auth", "inspect", "gh-test")
	if strings.Contains(text, "owner:") || !strings.Contains(text, "repositories:") || !strings.Contains(text, "(none listed: scope as chosen on the form, by default all repositories of the account)") {
		t.Fatalf("inspect text = %s", text)
	}
	if check := h.mustRun("auth", "check", "gh-test"); !strings.Contains(check, "no repositories listed (scope as chosen on the form, by default all repositories of the account)") || !strings.Contains(check, "PASS") {
		t.Fatalf("check = %s", check)
	}

	// The expiry GitHub reports replaces --expires-in, and the command says so.
	fv.tokenInfo = gitforge.TokenInfo{Login: "alice", ExpiresAt: time.Now().Add(40 * 24 * time.Hour).UTC()}
	out = h.mustRunStdinAll("github_pat_FAKE\n", "auth", "add", "gh-short", "--type", "git-forge", "--host", "github", "--expires-in", "365", "--secret-stdin")
	if !strings.Contains(out, "GitHub reports the token expires on") || !strings.Contains(out, "! using the expiry the forge reported") || !strings.Contains(out, "instead of --expires-in 365") {
		t.Fatalf("reported expiry output = %s", out)
	}
	if v := h.inspectGitForge("gh-short"); v.GitForge.Host != "github.com" || !v.GitForge.ExpiresAt.Equal(fv.tokenInfo.ExpiresAt.Truncate(time.Second)) {
		t.Fatalf("expiry must be the reported one: %+v", v.GitForge)
	}
	// An unparsable expiry is printed and --expires-in stays.
	fv.tokenInfo = gitforge.TokenInfo{Login: "alice", ExpiresRaw: "someday"}
	if out := h.mustRunStdinAll("t\n", "auth", "add", "gh-raw", "--type", "git-forge", "--expires-in", "10", "--secret-stdin"); !strings.Contains(out, `GitHub reports the token expiry as "someday"`) {
		t.Fatalf("raw expiry output = %s", out)
	}
	if v := h.inspectGitForge("gh-raw"); time.Until(v.GitForge.ExpiresAt).Hours() > 10*24 {
		t.Fatalf("expiry must stay at --expires-in: %s", v.GitForge.ExpiresAt)
	}
	// A reported expiry outside the daemon's range is ignored with a note.
	fv.tokenInfo = gitforge.TokenInfo{Login: "alice", ExpiresAt: time.Now().Add(3 * 365 * 24 * time.Hour)}
	if out := h.mustRunStdinAll("t\n", "auth", "add", "gh-far", "--type", "git-forge", "--secret-stdin"); !strings.Contains(out, "! the expiry the forge reported") || !strings.Contains(out, "outside the 1-366 day range") {
		t.Fatalf("far expiry output = %s", out)
	}

	// 401: refused, nothing stored.
	fv.tokenInfo = gitforge.TokenInfo{}
	fv.tokenErr = gitforge.ErrTokenRejected
	_, errOut, code = h.runStdin("github_pat_BAD\n", "auth", "add", "gh-rejected", "--type", "git-forge", "--secret-stdin")
	if code == 0 || !strings.Contains(errOut, "✗ checking the token with github.com") || !strings.Contains(errOut, "refusing to store the token: the token was rejected (HTTP 401)") {
		t.Fatalf("rejected token: %d %s", code, errOut)
	}
	if list := h.mustRun("auth", "list"); strings.Contains(list, "gh-rejected") {
		t.Fatal("a rejected token must not be stored")
	}
	// Any other answer: a warning, and the token is stored.
	fv.tokenErr = nil
	fv.tokenInfo = gitforge.TokenInfo{Unverified: "unexpected HTTP 403 from the GitHub API"}
	out = h.mustRunStdinAll("github_pat_ODD\n", "auth", "add", "gh-odd", "--type", "git-forge", "--secret-stdin")
	if !strings.Contains(out, "! the token could not be verified beyond authentication (unexpected HTTP 403 from the GitHub API); storing it anyway") || !strings.Contains(out, "✓ stored profile gh-odd") {
		t.Fatalf("unverified output = %s", out)
	}

	// GitLab: personal_access_tokens/self; expires_at becomes the profile
	// expiry, missing scopes are warned about, the profile is stored.
	expires := time.Date(time.Now().Year()+1, 1, 15, 0, 0, 0, 0, time.UTC)
	active := true
	fv.tokenInfo = gitforge.TokenInfo{Active: &active, Scopes: []string{"read_api", "write_repository"}, ExpiresAt: expires, Warnings: []string{"the token lacks the api scope; API calls (merge requests, pipelines) will fail"}}
	out = h.mustRunStdinAll("glpat-FAKE\n", "auth", "add", "gl-account", "--type", "git-forge", "--host", "gitlab", "--secret-stdin")
	for _, want := range []string{"https://gitlab.com/-/user_settings/personal_access_tokens?name=smith-gl-account&description=Smith+git-forge+profile+gl-account.+Select+the+repositories+its+sandboxes+may+reach.&scopes=api,write_repository",
		"✓ token verified: active=true, scopes read_api,write_repository, expires_at " + expires.Format("2006-01-02"), "no project was checked", "! the token lacks the api scope",
		"! using the expiry the forge reported (" + expires.Format("2006-01-02") + ")", "✓ stored profile gl-account, expires " + expires.Format("2006-01-02")} {
		if !strings.Contains(out, want) {
			t.Fatalf("gitlab output lacks %q:\n%s", want, out)
		}
	}
	if v := h.inspectGitForge("gl-account"); v.GitForge.Host != "gitlab.com" || v.GitForge.Username != "oauth2" || !v.GitForge.ExpiresAt.Equal(expires) || v.GitForge.Owner != "" {
		t.Fatalf("gitlab inspect = %+v", v.GitForge)
	}
	if fv.tokenCalls[len(fv.tokenCalls)-1].Forge != gitforge.ForgeGitLab || fv.tokenCalls[len(fv.tokenCalls)-1].Host != "gitlab.com" {
		t.Fatalf("gitlab token call = %+v", fv.tokenCalls[len(fv.tokenCalls)-1])
	}

	// --json keeps stdout to the envelope: the token page still shows on
	// stderr, because the operator needs it, while the steps stay quiet.
	fv.tokenInfo = gitforge.TokenInfo{Login: "alice"}
	out, errOut, code = h.runStdin("github_pat_JSON\n", "--json", "auth", "add", "gh-json", "--type", "git-forge", "--secret-stdin")
	var env struct {
		Kind string `json:"kind"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &env) != nil || env.Kind != "auth_profile" {
		t.Fatalf("json add: %d\nstdout %s\nstderr %s", code, out, errOut)
	}
	if !strings.Contains(errOut, "→ open this URL and choose the repositories") || !strings.Contains(errOut, "name=smith-gh-json") || strings.Contains(errOut, "✓") {
		t.Fatalf("json add stderr = %s", errOut)
	}

	// Generic forge: username required; nothing can be verified.
	if _, errOut, code := h.runStdin("t\n", "auth", "add", "cb", "--type", "git-forge", "--host", "gitlab.com", "--forge", "generic", "--secret-stdin"); code == 0 || !strings.Contains(errOut, "--username") {
		t.Fatalf("generic without username: %d %s", code, errOut)
	}
	out = h.mustRunStdinAll("t\n", "auth", "add", "cb", "--type", "git-forge", "--host", "gitlab.com", "--forge", "generic", "--username", "bot", "--secret-stdin")
	if !strings.Contains(out, "! nothing was verified") || !strings.Contains(out, `→ create a token on gitlab.com for user "bot"`) || !strings.Contains(out, "Smith cannot verify a token on a generic forge") {
		t.Fatalf("generic output = %s", out)
	}
	// A host off the allowlist is still refused by the daemon.
	if _, errOut, code := h.runStdin("t\n", "auth", "add", "cb2", "--type", "git-forge", "--host", "codeberg.org", "--forge", "generic", "--username", "bot", "--secret-stdin"); code == 0 || !strings.Contains(errOut, "egress allowlist") {
		t.Fatalf("host off allowlist: %d %s", code, errOut)
	}
}

// TestAuthAddGitForgeOpensTheFormOnlyInteractively: the token page opens
// through xdg-open when stdin is a terminal and the token is typed, for
// GitHub and GitLab; --no-open, a piped token, a non-terminal, a generic
// forge and a missing xdg-open all suppress it. The URL is printed always.
func TestAuthAddGitForgeOpensTheFormOnlyInteractively(t *testing.T) {
	h := newCLIHarness(t)
	fv, opened := gitForgeSeams(t, nil)
	fv.tokenInfo = gitforge.TokenInfo{Login: "alice"}
	stdinIsTerminal = func() bool { return true }
	var prompts []string
	promptSecret = func(prompt string) (string, error) { prompts = append(prompts, prompt); return "github_pat_TTY", nil }

	out := h.mustRunAll("auth", "add", "gh-tty", "--type", "git-forge")
	wantURL := "https://github.com/settings/personal-access-tokens/new?name=smith-gh-tty&"
	if len(*opened) != 1 || !strings.HasPrefix((*opened)[0], wantURL) || !strings.Contains(out, wantURL) || !strings.Contains(out, "opened in your browser") {
		t.Fatalf("interactive add must open and print the URL once: opened %v\n%s", *opened, out)
	}
	// The no-echo prompt is marked as a question like every other one.
	if len(prompts) != 1 || !strings.HasPrefix(prompts[0], "? paste the token the forge just created for profile gh-tty") || !strings.HasSuffix(prompts[0], ": ") {
		t.Fatalf("prompts = %q", prompts)
	}
	if fv.tokenCalls[0].Token != "github_pat_TTY" {
		t.Fatalf("token from the prompt must be verified: %+v", fv.tokenCalls)
	}
	*opened = nil
	if out := h.mustRunAll("auth", "add", "gl-tty", "--type", "git-forge", "--host", "gitlab"); len(*opened) != 1 || !strings.Contains((*opened)[0], "gitlab.com/-/user_settings") || !strings.Contains(out, "gitlab.com/-/user_settings") {
		t.Fatalf("gitlab interactive add must open: %v", *opened)
	}
	*opened = nil
	if out := h.mustRunAll("auth", "add", "gh-noopen", "--type", "git-forge", "--no-open"); len(*opened) != 0 || !strings.Contains(out, wantURL[:40]) || strings.Contains(out, "opened in your browser") {
		t.Fatalf("--no-open must not open but still print: %v\n%s", *opened, out)
	}
	if h.mustRunStdin("t\n", "auth", "add", "gh-piped", "--type", "git-forge", "--secret-stdin"); len(*opened) != 0 {
		t.Fatalf("--secret-stdin is non-interactive: %v", *opened)
	}
	if h.mustRun("auth", "add", "generic-tty", "--type", "git-forge", "--host", "gitlab.com", "--forge", "generic", "--username", "bot"); len(*opened) != 0 {
		t.Fatalf("a generic forge has no form to open: %v", *opened)
	}
	// Not a terminal: printed, not opened, even without --secret-stdin.
	stdinIsTerminal = func() bool { return false }
	if h.mustRun("auth", "add", "gh-notty", "--type", "git-forge"); len(*opened) != 0 {
		t.Fatalf("no terminal must not open: %v", *opened)
	}
	// xdg-open missing: printed, not opened, no complaint.
	stdinIsTerminal = func() bool { return true }
	browserOpener = func() func(string) error { return nil }
	if out, errOut, code := h.run("auth", "add", "gh-noxdg", "--type", "git-forge"); code != 0 || !strings.Contains(errOut, "smith-gh-noxdg") || strings.Contains(out+errOut, "could not open") || strings.Contains(out+errOut, "opened in") {
		t.Fatalf("missing xdg-open: %d %s %s", code, out, errOut)
	}
	// A failing opener is reported and the flow goes on.
	browserOpener = func() func(string) error { return func(string) error { return errors.New("no display") } }
	if out := h.mustRunAll("auth", "add", "gh-nodisplay", "--type", "git-forge"); !strings.Contains(out, "! could not open a browser: no display; open the URL by hand") || !strings.Contains(out, "✓ stored profile gh-nodisplay") {
		t.Fatalf("failing opener = %s", out)
	}
}

func TestAuthAddGitForgeAllowWorkflowsFromConfigAndProjectRequirement(t *testing.T) {
	h := newCLIHarness(t)
	fv, _ := gitForgeSeams(t, nil)
	// Default off: no workflows in URL or permissions.
	out := h.mustRunStdinAll("t1\n", "auth", "add", "gh-plain", "--type", "git-forge", "--repo", "https://github.com/acme/api", "--secret-stdin")
	if !strings.Contains(out, "&statuses=read\n") || strings.Contains(out, "workflows=write") {
		t.Fatalf("workflows must be off by default:\n%s", out)
	}
	// The flag turns it on, and the URL carries it last.
	out = h.mustRunStdinAll("t2\n", "auth", "add", "gh-wf", "--type", "git-forge", "--repo", "https://github.com/acme/api", "--allow-workflows", "--secret-stdin")
	if !strings.Contains(out, "&statuses=read&workflows=write") || !strings.Contains(out, "! Workflows is set to write: a push may change .github/workflows") {
		t.Fatalf("workflows flag:\n%s", out)
	}
	if v := h.inspectGitForge("gh-wf"); !strings.Contains(strings.Join(v.GitForge.Permissions, " "), "workflows=write") {
		t.Fatalf("permissions = %v", v.GitForge.Permissions)
	}
	// auth.git_forge.allow_workflows in config.yaml changes the default.
	cfgText, err := os.ReadFile(h.configPath)
	if err != nil {
		t.Fatal(err)
	}
	wfConfig := filepath.Join(filepath.Dir(h.configPath), "config-wf.yaml")
	if err := os.WriteFile(wfConfig, append(cfgText, []byte("auth:\n  git_forge:\n    allow_workflows: true\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := runWithStdin([]string{"--config", wfConfig, "-v", "auth", "add", "gh-cfg", "--type", "git-forge", "--secret-stdin"}, strings.NewReader("t3\n"), &stdout, &stderr); code != 0 {
		t.Fatalf("add with config default: %d %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "&statuses=read&workflows=write") || !strings.Contains(stdout.String(), "workflows=write") {
		t.Fatalf("config default must request Workflows:\n%s\n%s", stdout.String(), stderr.String())
	}
	// An explicit --allow-workflows=false still wins over the config.
	stdout.Reset()
	stderr.Reset()
	if code := runWithStdin([]string{"--config", wfConfig, "auth", "add", "gh-cfg-off", "--type", "git-forge", "--allow-workflows=false", "--secret-stdin"}, strings.NewReader("t4\n"), &stdout, &stderr); code != 0 {
		t.Fatalf("add with explicit off: %d %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "&statuses=read&git_signing_ssh_public_keys=write\n") || strings.Contains(stdout.String()+stderr.String(), "workflows=write") {
		t.Fatalf("explicit --allow-workflows=false must win:\n%s\n%s", stdout.String(), stderr.String())
	}

	// Projects: a git-forge grant has no --agent; requires-workflows gates it.
	h.mustRun("project", "add", "product")
	if show := h.mustRun("-v", "project", "add", "ci-product", "--requires-workflows"); !strings.Contains(show, "requires workflows") || strings.Contains(show, "trust domain") {
		t.Fatalf("project add --requires-workflows = %s", show)
	}
	if list := h.mustRun("project", "list"); strings.Contains(list, "TRUST") || !strings.Contains(list, "ci-product") {
		t.Fatalf("project list = %s", list)
	}
	show := h.mustRunAll("-v", "project", "auth", "allow", "product", "gh-plain")
	if !strings.Contains(show, "* (sandbox-wide git)") || !strings.Contains(show, "✓ granted gh-plain to project product") || strings.Contains(show, "made the project default") {
		t.Fatalf("sandbox-wide grant = %s", show)
	}
	if _, errOut, code := h.run("project", "auth", "allow", "product", "gh-plain", "--agent", "claude"); code == 0 || !strings.Contains(errOut, "sandbox as a whole") || !strings.Contains(errOut, "drop --agent") {
		t.Fatalf("git-forge grant with --agent: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("project", "auth", "allow", "product", "gh-plain", "--default"); code == 0 || !strings.Contains(errOut, "drop --default") {
		t.Fatalf("git-forge grant with --default: %d %s", code, errOut)
	}
	if _, errOut, code := h.run("project", "auth", "allow", "ci-product", "gh-plain"); code == 0 || !strings.Contains(errOut, "requires the Workflows permission") || !strings.Contains(errOut, "gh-plain") || !strings.Contains(errOut, "--allow-workflows") {
		t.Fatalf("plain profile on ci project: %d %s", code, errOut)
	}
	h.mustRun("project", "auth", "allow", "ci-product", "gh-wf")
	// An agent credential is inferred to claude and, as the first claude
	// grant, becomes the default; explain shows both kinds of grant.
	h.mustRunStdin("FAKE-TOKEN\n", "auth", "add", "claude-work", "--type", "claude-subscription", "--credential", "setup-token", "--secret-stdin")
	if show := h.mustRunAll("project", "auth", "allow", "product", "claude-work"); !strings.Contains(show, "✓ claude-work: made the project default for claude (first grant for the agent)") {
		t.Fatalf("agent grant = %s", show)
	}
	explain := h.mustRun("project", "auth", "explain", "product")
	if !strings.Contains(explain, "git credentials (sandbox-wide): gh-plain") || !strings.Contains(explain, "selected: claude-work (project-default)") {
		t.Fatalf("explain = %s", explain)
	}
	var ex struct {
		Code string `json:"code"`
	}
	h.runJSON(&ex, "project", "auth", "explain", "product", "--auth-profile", "gh-plain")
	if ex.Code != auth.CodePolicyDenied {
		t.Fatalf("git token as agent credential = %+v", ex)
	}
	// Revoke without --agent removes the sandbox-wide grant.
	if show, errOut, code := h.run("project", "auth", "revoke", "product", "gh-plain"); code != 0 || strings.Contains(show, "gh-plain") || !strings.Contains(errOut, "✓ revoked gh-plain from project product") {
		t.Fatalf("revoke = %d\n%s\n%s", code, show, errOut)
	}
	// Revoking the default promotes the only remaining claude grant.
	h.mustRunStdin("FAKE-TOKEN-2\n", "auth", "add", "claude-personal", "--type", "claude-subscription", "--credential", "setup-token", "--secret-stdin")
	h.mustRun("project", "auth", "allow", "product", "claude-personal")
	if show := h.mustRunAll("project", "auth", "revoke", "product", "claude-work"); !strings.Contains(show, "✓ claude-personal: made the project default for claude (only remaining grant after revoking claude-work)") {
		t.Fatalf("promotion on revoke = %s", show)
	}
	var promoted struct {
		Grants []struct {
			Agent   string `json:"agent"`
			Profile string `json:"profile"`
			Default bool   `json:"default"`
		} `json:"grants"`
	}
	h.runJSON(&promoted, "project", "show", "product")
	if len(promoted.Grants) != 1 || promoted.Grants[0].Profile != "claude-personal" || !promoted.Grants[0].Default {
		t.Fatalf("grants after promotion = %+v", promoted.Grants)
	}
	if _, errOut, code := h.runStdin("t\n", "auth", "import", "claude-work", "--expires-in", "5", "--secret-stdin"); code == 0 || !strings.Contains(errOut, "git-forge profiles only") {
		t.Fatalf("import expiry on other type: %d %s", code, errOut)
	}

	// Rotation reprints the URL from the stored metadata, verifies, stores
	// the new expiry; the short lifetime makes `check` warn.
	fv.calls = nil
	out = h.mustRunStdinAll("github_pat_NEW\n", "auth", "import", "gh-wf", "--expires-in", "20", "--secret-stdin")
	for _, want := range []string{"smith auth import · git-forge profile gh-wf on github.com\n", "→ create the replacement token on this URL and tick acme/api\n", "target_name=acme&expires_in=20&contents=write", "workflows=write",
		"acme/api push OK", "✓ replaced the token of gh-wf, expires "} {
		if !strings.Contains(out, want) {
			t.Fatalf("import output lacks %q:\n%s", want, out)
		}
	}
	if len(fv.calls) != 1 || fv.calls[0].Token != "github_pat_NEW" {
		t.Fatalf("import must verify the new token: %+v", fv.calls)
	}
	check, _, _ := h.run("auth", "check", "gh-wf")
	if !strings.Contains(check, "WARN") || !strings.Contains(check, "token expires in 19 days") && !strings.Contains(check, "token expires in 20 days") {
		t.Fatalf("check after short rotation = %s", check)
	}
	if v := h.inspectGitForge("gh-wf"); v.GitForge == nil || v.GitForge.Repos[0] != "acme/api" {
		t.Fatalf("metadata must survive rotation: %+v", v)
	}
	// A rejected replacement changes nothing.
	fv.fail = map[string]string{"acme/api": "the token was rejected (HTTP 401)"}
	if _, errOut, code := h.runStdin("github_pat_BAD\n", "auth", "import", "gh-wf", "--secret-stdin"); code == 0 || !strings.Contains(errOut, "refusing to store") {
		t.Fatalf("bad import: %d %s", code, errOut)
	}
	var full struct {
		SecretGeneration int `json:"secret_generation"`
	}
	h.runJSON(&full, "auth", "inspect", "gh-wf")
	if full.SecretGeneration != 2 {
		t.Fatalf("secret generation after a refused import = %d", full.SecretGeneration)
	}
	fv.fail = nil

	// Rotation of a profile without repositories: the URL has no
	// target_name, the authentication check runs, a rejected token refuses.
	fv.tokenCalls = nil
	out = h.mustRunStdinAll("github_pat_NEW2\n", "auth", "import", "gh-cfg", "--secret-stdin")
	if !strings.Contains(out, "the profile has no repository list") || strings.Contains(out, "target_name") || !strings.Contains(out, "✓ token verified: it authenticates as alice") || len(fv.tokenCalls) != 1 || fv.tokenCalls[0].Token != "github_pat_NEW2" {
		t.Fatalf("import without repos = %s (%+v)", out, fv.tokenCalls)
	}
	fv.tokenErr = gitforge.ErrTokenRejected
	if _, errOut, code := h.runStdin("bad\n", "auth", "import", "gh-cfg", "--secret-stdin"); code == 0 || !strings.Contains(errOut, "rejected") {
		t.Fatalf("rejected import without repos: %d %s", code, errOut)
	}
}

func TestGitForgeCredentialPrompt(t *testing.T) {
	if p := credentialPrompt(auth.TypeGitForge, "gh-work"); !strings.Contains(p, "forge just created") || !strings.Contains(p, "gh-work") {
		t.Fatalf("prompt = %q", p)
	}
	var v gitForgeView
	if err := json.Unmarshal([]byte(`{"alias":"x","kind":"git-forge","expiry_known":true}`), &v); err != nil || !v.ExpiryKnown {
		t.Fatal(err)
	}
}
