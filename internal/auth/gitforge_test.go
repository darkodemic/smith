package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

func writeAllowlist(t *testing.T, hosts ...string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("schema_version: 1\nentries:\n")
	for _, h := range hosts {
		b.WriteString("  - {host: " + h + ", ports: [443]}\n")
	}
	p := filepath.Join(t.TempDir(), "egress-allowlist.yaml")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func forgeSpec(host string, expires time.Time) *GitForgeSpec {
	return &GitForgeSpec{Host: host, Repos: []string{"acme/api", "acme/web"}, Permissions: gitforge.DefaultPermissions(gitforge.DeriveForge(host), false), ExpiresAt: expires}
}

func TestGitForgeProfileAddDerivesForgeAndChecksAllowlist(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	s.EgressAllowlist = writeAllowlist(t, "github.com", "gitlab.com")
	s.EgressProxyEnabled = true
	now := s.now()
	v, err := s.Add(ctx, AddRequest{Alias: "gh-work", Kind: TypeGitForge, GitForge: forgeSpec("GitHub.com", now.Add(365*24*time.Hour)), Secret: []byte("github_pat_FAKE")})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if v.Kind != TypeGitForge || v.Type != TypeGitForge || v.GitForge == nil || !v.ExpiryKnown || len(v.Routes) != 0 {
		t.Fatalf("view = %+v", v)
	}
	g := v.GitForge
	if g.Host != "github.com" || g.Forge != gitforge.ForgeGitHub || g.Username != "x-access-token" || g.Owner != "acme" || len(g.Repos) != 2 || !g.ExpiresAt.Equal(now.Add(365*24*time.Hour)) {
		t.Fatalf("git forge = %+v", g)
	}
	if strings.Join(g.Permissions, " ") != "contents=write pull_requests=write issues=read actions=read statuses=read" {
		t.Fatalf("permissions = %v", g.Permissions)
	}
	// Stored metadata round-trips and carries no secret.
	row, err := st.GetGitForge(ctx, v.ID)
	if err != nil || row.Host != "github.com" || row.Username != "x-access-token" {
		t.Fatalf("row = %+v %v", row, err)
	}
	// A host the allowlist does not admit is refused with the fix.
	cb := forgeSpec("codeberg.org", now.Add(24*time.Hour))
	cb.Username = "bot"
	_, err = s.Add(ctx, AddRequest{Alias: "cb", Kind: TypeGitForge, GitForge: cb, Secret: []byte("t")})
	if ops.CodeOf(err) != CodeEndpointNotAppr || !strings.Contains(ops.Coerce(err).Remediation, "codeberg.org, ports: [443]") {
		t.Fatalf("host off the allowlist = %v", err)
	}
	// Generic forge: username is required, and it has no default permissions.
	_, err = s.Add(ctx, AddRequest{Alias: "gl-self", Kind: TypeGitForge, GitForge: &GitForgeSpec{Host: "gitlab.com", Forge: gitforge.ForgeGeneric, ExpiresAt: now.Add(24 * time.Hour)}, Secret: []byte("t")})
	if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "--username") {
		t.Fatalf("generic without username = %v", err)
	}
	gen, err := s.Add(ctx, AddRequest{Alias: "gl-self", Kind: TypeGitForge, GitForge: &GitForgeSpec{Host: "gitlab.com", Forge: gitforge.ForgeGeneric, Username: "bot", ExpiresAt: now.Add(24 * time.Hour)}, Secret: []byte("t")})
	if err != nil || gen.GitForge.Username != "bot" || gen.GitForge.Owner != "" || len(gen.GitForge.Permissions) != 0 {
		t.Fatalf("generic = %+v %v", gen.GitForge, err)
	}
	// Expiry is mandatory and must lie in the future; "none" never reaches
	// the daemon because the CLI refuses it, but a zero time is refused too.
	for name, exp := range map[string]time.Time{"zero": {}, "past": now.Add(-time.Hour), "far": now.Add(400 * 24 * time.Hour)} {
		if _, err := s.Add(ctx, AddRequest{Alias: "x-" + name, Kind: TypeGitForge, GitForge: forgeSpec("github.com", exp), Secret: []byte("t")}); err == nil {
			t.Errorf("%s expiry must be refused", name)
		}
	}
	// Repositories of two owners cannot share one GitHub token; the error
	// lists the groups and never asks for an --owner flag.
	_, err = s.Add(ctx, AddRequest{Alias: "two", Kind: TypeGitForge, GitForge: &GitForgeSpec{Host: "github.com", Repos: []string{"a/x", "b/y"}, ExpiresAt: now.Add(time.Hour)}, Secret: []byte("t")})
	if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "exactly one resource owner") || !strings.Contains(err.Error(), "a: a/x") || strings.Contains(err.Error(), "--owner") {
		t.Fatalf("two owners = %v", err)
	}
	// An owner that contradicts the repositories is refused (wire-only case).
	_, err = s.Add(ctx, AddRequest{Alias: "mismatch", Kind: TypeGitForge, GitForge: &GitForgeSpec{Host: "github.com", Owner: "someone", Repos: []string{"a/x"}, ExpiresAt: now.Add(time.Hour)}, Secret: []byte("t")})
	if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("owner mismatch = %v", err)
	}
	// A GitLab token is account-wide: groups may differ and no owner is recorded.
	gl, err := s.Add(ctx, AddRequest{Alias: "gl-groups", Kind: TypeGitForge, GitForge: &GitForgeSpec{Host: "gitlab.com", Repos: []string{"grp/x", "other/y"}, ExpiresAt: now.Add(time.Hour)}, Secret: []byte("t")})
	if err != nil || gl.GitForge.Owner != "" || len(gl.GitForge.Repos) != 2 {
		t.Fatalf("gitlab groups = %+v %v", gl.GitForge, err)
	}
	// Without repositories nothing is derived.
	none, err := s.Add(ctx, AddRequest{Alias: "gh-any", Kind: TypeGitForge, GitForge: &GitForgeSpec{Host: "github.com", ExpiresAt: now.Add(time.Hour)}, Secret: []byte("t")})
	if err != nil || none.GitForge.Owner != "" || len(none.GitForge.Repos) != 0 {
		t.Fatalf("no repos = %+v %v", none.GitForge, err)
	}
	// Forge metadata on another kind is refused.
	if _, err := s.Add(ctx, AddRequest{Alias: "mix", Kind: TypeClaudeSubscription, GitForge: forgeSpec("github.com", now.Add(time.Hour)), Secret: []byte("t")}); err == nil {
		t.Fatal("git-forge metadata on a subscription profile must be refused")
	}
	// The secret store holds the token, the registry does not.
	sec, err := s.Secrets().Resolve(ctx, "profile-"+strings.ReplaceAll(v.ID, "-", ""), 1)
	if err != nil || string(sec.Bytes()) != "github_pat_FAKE" {
		t.Fatalf("secret = %v %v", sec, err)
	}
}

func TestGitForgeAllowlistMissingIsAWarningOnlyWithoutTheProxy(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	s.EgressAllowlist = filepath.Join(t.TempDir(), "missing.yaml")
	now := s.now()
	// Development daemon: no proxy, no file, the add goes through with WARN.
	if _, err := s.Add(ctx, AddRequest{Alias: "dev", Kind: TypeGitForge, GitForge: forgeSpec("github.com", now.Add(time.Hour)), Secret: []byte("t")}); err != nil {
		t.Fatalf("dev add = %v", err)
	}
	checks, _ := s.Check(ctx, "dev")
	if c := find(checks, "egress"); c.Status != "WARN" || !strings.Contains(c.Detail, "does not exist") {
		t.Fatalf("egress check = %+v", c)
	}
	// Production daemon with the proxy wired: the missing file is an error.
	s.EgressProxyEnabled = true
	if _, err := s.Add(ctx, AddRequest{Alias: "prod", Kind: TypeGitForge, GitForge: forgeSpec("github.com", now.Add(time.Hour)), Secret: []byte("t")}); err == nil {
		t.Fatal("missing allowlist with the proxy on must refuse")
	}
	// No path at all: skipped with a warning.
	s.EgressAllowlist = ""
	if _, err := s.Add(ctx, AddRequest{Alias: "nopath", Kind: TypeGitForge, GitForge: forgeSpec("github.com", now.Add(time.Hour)), Secret: []byte("t")}); err != nil {
		t.Fatalf("no allowlist path = %v", err)
	}
}

func find(checks []CheckResult, name string) CheckResult {
	for _, c := range checks {
		if c.Check == name {
			return c
		}
	}
	return CheckResult{}
}

func TestGitForgeCheckReportsExpiryWithoutNetwork(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	s.EgressAllowlist = writeAllowlist(t, "github.com")
	base := s.now()
	if _, err := s.Add(ctx, AddRequest{Alias: "gh", Kind: TypeGitForge, GitForge: forgeSpec("github.com", base.Add(100*24*time.Hour)), Secret: []byte("t")}); err != nil {
		t.Fatal(err)
	}
	checks, err := s.Check(ctx, "gh")
	if err != nil {
		t.Fatal(err)
	}
	if c := find(checks, "expiry"); c.Status != "PASS" || !strings.Contains(c.Detail, "expires in 100 days") {
		t.Fatalf("expiry = %+v", c)
	}
	if c := find(checks, "egress"); c.Status != "PASS" {
		t.Fatalf("egress = %+v", c)
	}
	if c := find(checks, "forge"); c.Status != "PASS" || !strings.Contains(c.Detail, "github on github.com as x-access-token") {
		t.Fatalf("forge = %+v", c)
	}
	if c := find(checks, "workflows"); c.Status != "PASS" || !strings.Contains(c.Detail, "without Workflows") {
		t.Fatalf("workflows = %+v", c)
	}
	// 29 days before the end: WARN. After the end: FAIL.
	s.now = func() time.Time { return base.Add(71 * 24 * time.Hour) }
	checks, _ = s.Check(ctx, "gh")
	if c := find(checks, "expiry"); c.Status != "WARN" || !strings.Contains(c.Detail, "29 days") {
		t.Fatalf("warn expiry = %+v", c)
	}
	s.now = func() time.Time { return base.Add(101 * 24 * time.Hour) }
	checks, _ = s.Check(ctx, "gh")
	if c := find(checks, "expiry"); c.Status != "FAIL" || !strings.Contains(c.Detail, CodeExpired) {
		t.Fatalf("fail expiry = %+v", c)
	}
	// Rotation records the new expiry.
	s.now = func() time.Time { return base }
	if _, _, err := s.Import(ctx, "gh", []byte("t2")); err != nil {
		t.Fatal(err)
	}
	v, err := s.SetGitForgeExpiry(ctx, "gh", base.Add(300*24*time.Hour))
	if err != nil || !v.GitForge.ExpiresAt.Equal(base.Add(300*24*time.Hour)) || v.SecretGeneration != 2 {
		t.Fatalf("after rotation = %+v %v", v, err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "sub", Kind: TypeClaudeSubscription, Secret: []byte("t")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetGitForgeExpiry(ctx, "sub", base.Add(time.Hour)); err == nil {
		t.Fatal("expiry on a subscription profile must be refused")
	}
}

func TestResolverIgnoresSandboxWideGrantsAndRefusesGitForgeAsAgentCredential(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	now := s.now()
	gh, err := s.Add(ctx, AddRequest{Alias: "gh", Kind: TypeGitForge, GitForge: forgeSpec("github.com", now.Add(time.Hour)), Secret: []byte("t")})
	if err != nil {
		t.Fatal(err)
	}
	sub, err := s.Add(ctx, AddRequest{Alias: "claude-work", Kind: TypeClaudeSubscription, Secret: []byte("t")})
	if err != nil {
		t.Fatal(err)
	}
	proj := &store.Project{ID: "p1", Name: "prod", PolicyRevision: 1, CreatedAt: now, UpdatedAt: now}
	if err := st.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	grants := []*store.ProjectGrant{
		{ProjectID: "p1", Agent: AgentAny, ProfileID: gh.ID, ProfileRevision: 1, CreatedAt: now},
		{ProjectID: "p1", Agent: "claude", ProfileID: sub.ID, ProfileRevision: 1, Default: true, CreatedAt: now},
	}
	b, ex, err := s.Resolve(ctx, ResolveInput{Agent: "claude", Project: proj, Grants: grants})
	if err != nil || b.Profile.Alias != "claude-work" {
		t.Fatalf("resolve = %+v %v", b, err)
	}
	if strings.Join(ex.HostGrants, ",") != "claude-work" || strings.Join(ex.GitForge, ",") != "gh" {
		t.Fatalf("explanation = %+v", ex)
	}
	if !strings.Contains(FormatExplanation(ex), "git credentials (sandbox-wide): gh") {
		t.Fatalf("format = %s", FormatExplanation(ex))
	}
	// An explicit request for the git token as an agent credential is denied
	// with an explanation, not silently granted.
	_, ex, err = s.Resolve(ctx, ResolveInput{Agent: "claude", Explicit: "gh", Project: proj, Grants: grants})
	if ops.CodeOf(err) != CodePolicyDenied || !strings.Contains(err.Error(), "not an agent credential") || ex.Code != CodePolicyDenied {
		t.Fatalf("explicit git-forge = %v", err)
	}
}

// TestGitForgeIdentity covers ADR-0021 D1 and D2: the identity is stored
// with the profile, changed and cleared by SetGitIdentity without making
// grants stale, kept by an expiry update, and refused when malformed or on
// a profile that is not git-forge.
func TestGitForgeIdentity(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	s.EgressAllowlist = writeAllowlist(t, "github.com")
	s.EgressProxyEnabled = true
	now := s.now()
	spec := forgeSpec("github.com", now.Add(30*24*time.Hour))
	spec.GitName, spec.GitEmail = " Alice Jones ", "alice.jones@acme.example"
	v, err := s.Add(ctx, AddRequest{Alias: "gh-acme", Kind: TypeGitForge, GitForge: spec, Secret: []byte("github_pat_FAKE")})
	if err != nil {
		t.Fatal(err)
	}
	if id := v.GitForge.GitIdentity(); id == nil || id.String() != "Alice Jones <alice.jones@acme.example>" {
		t.Fatalf("identity after add = %+v", v.GitForge)
	}
	half := forgeSpec("github.com", now.Add(time.Hour))
	half.GitEmail = "only@mail"
	if _, err := s.Add(ctx, AddRequest{Alias: "gh-half", Kind: TypeGitForge, GitForge: half, Secret: []byte("x")}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("an email without a name = %v", err)
	}

	rev := v.MetadataRevision
	v, err = s.SetGitIdentity(ctx, "gh-acme", &gitident.Identity{Name: "Alice Jones", Email: "alice@personal.example"})
	if err != nil || v.GitForge.GitEmail != "alice@personal.example" || v.MetadataRevision != rev {
		t.Fatalf("set identity = %+v %v", v, err)
	}
	if v, err = s.SetGitForgeExpiry(ctx, "gh-acme", now.Add(60*24*time.Hour)); err != nil || v.GitForge.GitEmail != "alice@personal.example" {
		t.Fatalf("an expiry update must keep the identity: %+v %v", v, err)
	}
	if _, err := s.SetGitIdentity(ctx, "gh-acme", &gitident.Identity{Name: "Ana", Email: "not-an-email"}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("invalid email = %v", err)
	}
	if v, err = s.SetGitIdentity(ctx, "gh-acme", nil); err != nil || v.GitForge.GitIdentity() != nil {
		t.Fatalf("cleared identity = %+v %v", v, err)
	}
	if row, err := st.GetGitForge(ctx, v.ID); err != nil || row.GitName != "" || row.GitEmail != "" {
		t.Fatalf("stored after clear = %+v %v", row, err)
	}

	if _, err := s.Add(ctx, AddRequest{Alias: "claude-own", Kind: TypeClaudeSubscription, Secret: []byte("sk-ant-oat01-FAKE")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetGitIdentity(ctx, "claude-own", &gitident.Identity{Name: "Ana", Email: "a@b"}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("identity on a claude profile = %v", err)
	}
}

// TestGitForgeSigning covers ADR-0035 D1: a github or gitlab profile gets
// a signing key at add unless NoSigning, the private key is a secret of
// its own, a registration is recorded, the key can be removed and remade,
// a generic profile never gets one, and remove takes the key with it.
func TestGitForgeSigning(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	s.EgressAllowlist = writeAllowlist(t, "github.com", "gitlab.com", "git.example.com")
	s.EgressProxyEnabled = true
	now := s.now()
	v, err := s.Add(ctx, AddRequest{Alias: "gh-acme", Kind: TypeGitForge, GitForge: forgeSpec("github.com", now.Add(30*24*time.Hour)), Secret: []byte("github_pat_FAKE")})
	if err != nil {
		t.Fatal(err)
	}
	k := v.GitForge.Signing
	if k == nil || !strings.HasPrefix(k.PublicKey, "ssh-ed25519 ") || !strings.HasSuffix(k.PublicKey, " smith gh-acme") || !strings.HasPrefix(k.Fingerprint, "SHA256:") || k.Generation != 1 || k.Registered() {
		t.Fatalf("key after add = %+v", k)
	}
	p, _ := st.GetAuthProfileByAlias(ctx, "gh-acme")
	priv, err := s.SigningPrivateKey(ctx, p)
	if err != nil || !strings.HasPrefix(string(priv), "-----BEGIN OPENSSH PRIVATE KEY-----") {
		t.Fatalf("private key = %q %v", priv, err)
	}
	if _, err := s.secrets.Resolve(ctx, p.SecretRef, p.SecretGeneration); err != nil {
		t.Fatalf("the token must stay under its own reference: %v", err)
	}
	// A request never sets the key itself.
	withKey := forgeSpec("github.com", now.Add(time.Hour))
	withKey.Signing = &SigningKey{PublicKey: "ssh-ed25519 AAAA x", KeyID: "1"}
	v2, err := s.Add(ctx, AddRequest{Alias: "gh-two", Kind: TypeGitForge, GitForge: withKey, Secret: []byte("x")})
	if err != nil || v2.GitForge.Signing == nil || v2.GitForge.Signing.PublicKey == "ssh-ed25519 AAAA x" || v2.GitForge.Signing.Registered() {
		t.Fatalf("key from a request = %+v %v", v2.GitForge.Signing, err)
	}
	// NoSigning and a generic forge: no key.
	v3, err := s.Add(ctx, AddRequest{Alias: "gh-plain", Kind: TypeGitForge, GitForge: forgeSpec("github.com", now.Add(time.Hour)), Secret: []byte("x"), NoSigning: true})
	if err != nil || v3.GitForge.Signing != nil {
		t.Fatalf("NoSigning = %+v %v", v3.GitForge.Signing, err)
	}
	generic := forgeSpec("git.example.com", now.Add(time.Hour))
	generic.Forge, generic.Username = "generic", "bot"
	v4, err := s.Add(ctx, AddRequest{Alias: "gen", Kind: TypeGitForge, GitForge: generic, Secret: []byte("x")})
	if err != nil || v4.GitForge.Signing != nil {
		t.Fatalf("generic = %+v %v", v4.GitForge.Signing, err)
	}
	if _, err := s.SetSigning(ctx, "gen", true); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("signing on generic = %v", err)
	}
	if _, err := s.SetSigning(ctx, "gh-plain", false); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("--no-signing without a key = %v", err)
	}
	if _, err := s.SetSigning(ctx, "gh-acme", true); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("--signing with a key = %v", err)
	}

	// Registration recorded, revision untouched, expiry and identity keep it.
	rev := v.MetadataRevision
	if _, err := s.SetSigningRegistered(ctx, "gh-plain", "1"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("registration without a key = %v", err)
	}
	if _, err := s.SetSigningRegistered(ctx, "gh-acme", ""); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("registration without an id = %v", err)
	}
	v, err = s.SetSigningRegistered(ctx, "gh-acme", "4242")
	if err != nil || !v.GitForge.Signing.Registered() || v.GitForge.Signing.KeyID != "4242" || v.GitForge.Signing.RegisteredAt == nil || !v.GitForge.Signing.RegisteredAt.Equal(now) || v.MetadataRevision != rev {
		t.Fatalf("registered = %+v rev %d %v", v.GitForge.Signing, v.MetadataRevision, err)
	}
	if v, err = s.SetGitForgeExpiry(ctx, "gh-acme", now.Add(60*24*time.Hour)); err != nil || !v.GitForge.Signing.Registered() {
		t.Fatalf("expiry update must keep the key: %+v %v", v.GitForge.Signing, err)
	}
	if v, err = s.SetGitIdentity(ctx, "gh-acme", &gitident.Identity{Name: "Alice", Email: "d@example.com"}); err != nil || v.GitForge.Signing == nil || v.GitForge.Signing.Fingerprint != k.Fingerprint {
		t.Fatalf("identity update must keep the key: %+v %v", v.GitForge.Signing, err)
	}
	checks, err := s.Check(ctx, "gh-acme")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range checks {
		got[c.Check] = c.Status + " " + c.Detail
	}
	if !strings.HasPrefix(got["signing"], "PASS SSH ed25519 SHA256:") || !strings.HasPrefix(got["signing-registered"], "PASS registered on github.com as key 4242") || got["signing-identity"] != "PASS signatures verify for d@example.com" {
		t.Fatalf("checks = %v", got)
	}

	// Off, then on again: a new key, unregistered.
	v, err = s.SetSigning(ctx, "gh-acme", false)
	if err != nil || v.GitForge.Signing != nil {
		t.Fatalf("off = %+v %v", v.GitForge.Signing, err)
	}
	if _, err := s.secrets.Current(ctx, signingRef(p)); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("private key must be gone: %v", err)
	}
	if priv, err := s.SigningPrivateKey(ctx, p); err != nil || priv != nil {
		t.Fatalf("private key without a key = %q %v", priv, err)
	}
	checks, _ = s.Check(ctx, "gh-acme")
	got = map[string]string{}
	for _, c := range checks {
		got[c.Check] = c.Status
	}
	if got["signing"] != "WARN" || got["signing-registered"] != "" {
		t.Fatalf("checks without a key = %v", got)
	}
	v, err = s.SetSigning(ctx, "gh-acme", true)
	if err != nil || v.GitForge.Signing == nil || v.GitForge.Signing.Fingerprint == k.Fingerprint || v.GitForge.Signing.Registered() || v.GitForge.Signing.Generation != 1 {
		t.Fatalf("on again = %+v %v", v.GitForge.Signing, err)
	}
	checks, _ = s.Check(ctx, "gh-plain")
	for _, c := range checks {
		if c.Check == "signing" && (c.Status != "WARN" || !strings.Contains(c.Detail, "--signing")) {
			t.Fatalf("profile without key: %+v", c)
		}
	}

	// A gitlab profile gets a key too; a claude profile cannot.
	gl := forgeSpec("gitlab.com", now.Add(time.Hour))
	gl.Forge, gl.Username = "", ""
	v5, err := s.Add(ctx, AddRequest{Alias: "gl", Kind: TypeGitForge, GitForge: gl, Secret: []byte("glpat")})
	if err != nil || v5.GitForge.Signing == nil {
		t.Fatalf("gitlab = %+v %v", v5.GitForge, err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "claude-own", Kind: TypeClaudeSubscription, Secret: []byte("sk-ant-oat01-FAKE")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetSigning(ctx, "claude-own", true); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("signing on a claude profile = %v", err)
	}

	// Remove takes the signing key with the token.
	if _, err := s.Remove(ctx, "gh-acme", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.secrets.Current(ctx, signingRef(p)); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("private key must be removed with the profile: %v", err)
	}
}
