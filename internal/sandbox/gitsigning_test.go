package sandbox

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/sessioninit"
)

const (
	hostConfigFile     = "file:/home/dev/.config/git/smith/github.com.gitconfig"
	allowedSignersFile = "file:/home/dev/.config/git/smith/allowed_signers"
	// stagedInclude is how the host's file in the home brings in the
	// signing configuration the supervisor stages next to the key.
	stagedInclude = "[include]\n\tpath = \"/run/smith-git/signing/github.com.gitconfig\"\n"
)

// signingSandbox makes the project acme with the git-forge profile gh-acme,
// which gets a signing key, and a created sandbox demo.
func signingSandbox(t *testing.T, h *gitCredHarness) *auth.View {
	t.Helper()
	ctx := context.Background()
	spec := gitForgeSpec(time.Now().Add(30*24*time.Hour).UTC().Truncate(time.Second), "contents=write")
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
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fakeauth", Project: "acme"}); err != nil {
		t.Fatal(err)
	}
	return gh
}

// signingKeyOf reads the profile's key as the daemon holds it.
func signingKeyOf(t *testing.T, h *gitCredHarness, alias string) (*auth.SigningKey, string) {
	t.Helper()
	ctx := context.Background()
	p, err := h.auth.ByAlias(ctx, alias)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := h.auth.GitForgeOf(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	private, err := h.auth.SigningPrivateKey(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	return spec.Signing, string(private)
}

// TestStartStagesTheSigningKeyAndRestageFollowsTheProfile covers ADR-0035
// D3 and D6 in the service: the key of the granted profile is staged as
// root next to the credential, the host's git configuration includes the
// staged signing configuration and allowed_signers names the key, the view
// reports "signed", and a key that is removed or made anew reaches the
// running sandbox through the restage pass.
func TestStartStagesTheSigningKeyAndRestageFollowsTheProfile(t *testing.T) {
	h := newGitCredHarness(t)
	gh := signingSandbox(t, h)
	key, private := signingKeyOf(t, h, "gh-acme")
	if key == nil || private == "" {
		t.Fatal("the profile must have a signing key")
	}
	started, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.signingCalls) != 1 {
		t.Fatalf("signing calls = %+v", h.signingCalls)
	}
	call := h.signingCalls[0]
	if call.User != "root" || strings.Join(call.Argv, " ") != SessionInitPath+" git-signing stage --gid "+strconv.Itoa(sessioninit.DefaultGID) {
		t.Fatalf("stage call = %s as %s", call.Argv, call.User)
	}
	for _, arg := range call.Argv {
		if strings.Contains(arg, "PRIVATE KEY") {
			t.Fatal("the key must travel on stdin, never in argv")
		}
	}
	staged, _ := h.runtimeState(started, "git-signing")
	if got := staged.(map[string]string); len(got) != 1 || got["github.com"] != private {
		t.Fatalf("staged keys = %v", got)
	}
	host, _ := h.runtimeState(started, hostConfigFile)
	// The home holds the include only: the signing block lives on the
	// tmpfs with the key, so it cannot outlive the key.
	if !strings.Contains(host.(string), stagedInclude) || strings.Contains(host.(string), "signingkey") || strings.Contains(host.(string), "gpgsign") ||
		!strings.Contains(host.(string), `email = "alice.jones@acme.example"`) {
		t.Fatalf("host file =\n%v", host)
	}
	signers, _ := h.runtimeState(started, allowedSignersFile)
	if !strings.Contains(signers.(string), "alice.jones@acme.example namespaces=\"git\" "+key.PublicKey) {
		t.Fatalf("allowed_signers =\n%v", signers)
	}
	wantSigning := func(info *SandboxInfo, state, fingerprint string) {
		t.Helper()
		if info.GitIdentity == nil || len(info.GitIdentity.Signing) != 1 {
			t.Fatalf("signing in the view = %+v", info.GitIdentity)
		}
		got := info.GitIdentity.Signing[0]
		if got.Host != "github.com" || got.Profile != "gh-acme" || got.State != state || got.Fingerprint != fingerprint {
			t.Fatalf("signing = %+v, want state %q fingerprint %q", got, state, fingerprint)
		}
	}
	wantSigning(started, gitident.SigningSigned, key.Fingerprint)
	// What a launch tells the agent follows the runtime: a note about
	// signing and tags while the key is there.
	agentNote := func() string {
		t.Helper()
		sess, err := h.svc.sandboxByName(h.ctx, "demo")
		if err != nil {
			t.Fatal(err)
		}
		policy, err := h.svc.loadPolicy(sess)
		if err != nil {
			t.Fatal(err)
		}
		ref, ok := runtimeRef(sess, started.Run)
		if !ok {
			t.Fatal("no runtime")
		}
		return h.svc.agentGitNote(h.ctx, h.svc.backend.Executor(ref), sess, policy)
	}
	if note := agentNote(); note != gitident.SigningNote([]string{"github.com"}) || !strings.Contains(note, "git tag NAME -m") {
		t.Fatalf("agent note of a signing sandbox = %q", note)
	}

	// --no-signing: the key leaves the runtime and the home stops
	// including its configuration.
	if _, err := h.auth.SetSigning(context.Background(), "gh-acme", false); err != nil {
		t.Fatal(err)
	}
	if res, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID); err != nil || len(res.Errors) != 0 {
		t.Fatalf("restage = %+v %v", res, err)
	}
	if note := agentNote(); note != "" {
		t.Fatalf("agent note without a key = %q", note)
	}
	if _, ok := h.runtimeState(started, "git-signing"); ok {
		t.Fatal("the key must be unstaged")
	}
	host, _ = h.runtimeState(started, hostConfigFile)
	signers, _ = h.runtimeState(started, allowedSignersFile)
	if strings.Contains(host.(string), "include") || strings.Contains(signers.(string), "ssh-ed25519") {
		t.Fatalf("after --no-signing: host file =\n%v\nallowed_signers =\n%v", host, signers)
	}
	info, err := h.svc.Inspect(h.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	wantSigning(info, gitident.SigningNone, "")

	// --signing makes another key; the restage brings it in.
	if _, err := h.auth.SetSigning(context.Background(), "gh-acme", true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID); err != nil {
		t.Fatal(err)
	}
	next, nextPrivate := signingKeyOf(t, h, "gh-acme")
	if next.Fingerprint == key.Fingerprint {
		t.Fatal("a new key must differ from the removed one")
	}
	staged, _ = h.runtimeState(started, "git-signing")
	if staged.(map[string]string)["github.com"] != nextPrivate {
		t.Fatal("the new key was not staged")
	}
	signers, _ = h.runtimeState(started, allowedSignersFile)
	if !strings.Contains(signers.(string), next.PublicKey) || strings.Contains(signers.(string), key.PublicKey) {
		t.Fatalf("allowed_signers after the new key =\n%v", signers)
	}
	// Only an explicit inspect asks the runtime; a plain lookup leaves the
	// state of a profile with a key open instead of paying for an exec.
	info, _ = h.svc.InspectChecked(h.ctx, "demo")
	wantSigning(info, gitident.SigningSigned, next.Fingerprint)
	info, _ = h.svc.Inspect(h.ctx, "demo")
	wantSigning(info, "", next.Fingerprint)

	// A staging that fails over a key already in place removes that key:
	// left behind it would keep signing, and the view would call the
	// sandbox signed.
	h.signingStageFails = true
	if res, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID); err != nil || len(res.Errors) != 0 {
		t.Fatalf("a restage must not fail on signing: %+v %v", res, err)
	}
	if _, ok := h.runtimeState(started, "git-signing"); ok {
		t.Fatal("a failed staging must leave no earlier key behind")
	}
	if _, ok := h.runtimeState(started, "git-credential"); !ok {
		t.Fatal("the credential must stay staged")
	}
	info, _ = h.svc.InspectChecked(h.ctx, "demo")
	wantSigning(info, gitident.SigningNotStaged, next.Fingerprint)
	h.signingStageFails = false
	if _, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID); err != nil {
		t.Fatal(err)
	}
	info, _ = h.svc.InspectChecked(h.ctx, "demo")
	wantSigning(info, gitident.SigningSigned, next.Fingerprint)

	// A revoked grant: the project no longer grants the profile, so the
	// restage is told the project. The token and the key leave the running
	// sandbox, and the host leaves the view.
	if _, err := h.projects.Revoke(context.Background(), "acme", "", "gh-acme"); err != nil {
		t.Fatal(err)
	}
	if res, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID); err != nil || len(res.Sandboxes) != 0 {
		t.Fatalf("without the project a revoked grant reaches no sandbox: %+v %v", res, err)
	}
	res, err := h.svc.RestageGitCredentials(h.ctx, h.oc(), gh.ID, started.Sandbox.ProjectID)
	if err != nil || len(res.Errors) != 0 || len(res.Sandboxes) != 1 {
		t.Fatalf("restage after the revoke = %+v %v", res, err)
	}
	if _, ok := h.runtimeState(started, "git-signing"); ok {
		t.Fatal("a revoked grant must take the key out of the running sandbox")
	}
	if _, ok := h.runtimeState(started, "git-credential"); ok {
		t.Fatal("a revoked grant must take the token out of the running sandbox")
	}
	info, _ = h.svc.InspectChecked(h.ctx, "demo")
	if info.GitIdentity != nil && len(info.GitIdentity.Signing) != 0 {
		t.Fatalf("signing after the revoke = %+v", info.GitIdentity.Signing)
	}

	// A stopped sandbox holds no key and reports no state: the key is
	// staged again at the next start.
	if _, err := h.projects.Allow(context.Background(), "acme", "", "gh-acme", false); err != nil {
		t.Fatal(err)
	}
	stopped, err := h.svc.Stop(h.ctx, h.oc(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	wantSigning(stopped, "", next.Fingerprint)
}

// TestStartWithoutSigningSupportStillStartsAndKeepsTheSigningBlockOut: an
// image whose supervisor is older than `git-signing` cannot take the key.
// The start goes on, the credential and the identity are in place, and the
// home holds no signing block, only the include of a staged file that is
// not there, which git skips: a block that names a missing key file would
// make every commit fail. The view says "not staged".
func TestStartWithoutSigningSupportStillStartsAndKeepsTheSigningBlockOut(t *testing.T) {
	h := newGitCredHarness(t)
	h.signingUnsupported = true
	signingSandbox(t, h)
	key, _ := signingKeyOf(t, h, "gh-acme")
	started, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatalf("a start must not fail on signing: %v", err)
	}
	if _, ok := h.runtimeState(started, "git-credential"); !ok {
		t.Fatal("the credential must be staged all the same")
	}
	if _, ok := h.runtimeState(started, "git-signing"); ok {
		t.Fatal("nothing can be staged on this image")
	}
	host, _ := h.runtimeState(started, hostConfigFile)
	if !strings.Contains(host.(string), `email = "alice.jones@acme.example"`) || strings.Contains(host.(string), "signingkey") || strings.Contains(host.(string), "gpgsign") {
		t.Fatalf("host file =\n%v", host)
	}
	sg := started.GitIdentity.Signing
	if len(sg) != 1 || sg[0].State != gitident.SigningNotStaged || sg[0].Fingerprint != key.Fingerprint {
		t.Fatalf("signing = %+v", sg)
	}
}

// TestProfileWithoutAKeyStagesNothing: --no-signing at `auth add`, and a
// forge without signing support, leave the runtime without keys.
func TestProfileWithoutAKeyStagesNothing(t *testing.T) {
	h := newGitCredHarness(t)
	ctx := context.Background()
	expires := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "gh-plain", Kind: auth.TypeGitForge, GitForge: gitForgeSpec(expires), Secret: []byte("github_pat_FAKE"), NoSigning: true}); err != nil {
		t.Fatal(err)
	}
	gitea := &auth.GitForgeSpec{Host: "git.acme.example", Forge: "generic", Username: "alice", Permissions: []string{}, ExpiresAt: expires}
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "gitea", Kind: auth.TypeGitForge, GitForge: gitea, Secret: []byte("token-FAKE")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "acme", "work"); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"gh-plain", "gitea"} {
		if _, err := h.projects.Allow(ctx, "acme", "", alias, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fakeauth", Project: "acme"}); err != nil {
		t.Fatal(err)
	}
	started, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{NoAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range h.signingCalls {
		if c.Argv[2] == "stage" {
			t.Fatalf("nothing to stage, but: %v", c.Argv)
		}
	}
	if _, ok := h.runtimeState(started, "git-signing"); ok {
		t.Fatal("no key must be staged")
	}
	// Only the forge that could sign is listed, as "none".
	sg := started.GitIdentity.Signing
	if len(sg) != 1 || sg[0].Host != "github.com" || sg[0].State != gitident.SigningNone || sg[0].HasKey() {
		t.Fatalf("signing = %+v", sg)
	}
}
