package client_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/daemontest"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/ops"
)

// fakeForge stands in for the forge API. It records every token it was
// handed, so a test can say where a token went.
type fakeForge struct {
	orgs       map[string]bool
	orgErr     error
	pushDenied map[string]bool
	tokenErr   error
	info       gitforge.TokenInfo
	regErr     error
	tokens     []string
	registered []gitforge.RegisterRequest
}

func (f *fakeForge) OwnerIsOrg(_ context.Context, _, owner string) (bool, error) {
	return f.orgs[owner], f.orgErr
}

func (f *fakeForge) VerifyPush(_ context.Context, req gitforge.VerifyRequest) error {
	f.tokens = append(f.tokens, req.Token)
	if req.Forge == gitforge.ForgeGeneric {
		return gitforge.ErrVerifyUnsupported
	}
	if f.pushDenied[req.Repo.String()] {
		return errors.New("the token cannot push (permissions.push is false)")
	}
	return nil
}

func (f *fakeForge) VerifyToken(_ context.Context, req gitforge.TokenRequest) (gitforge.TokenInfo, error) {
	f.tokens = append(f.tokens, req.Token)
	if req.Forge == gitforge.ForgeGeneric {
		return gitforge.TokenInfo{}, gitforge.ErrVerifyUnsupported
	}
	return f.info, f.tokenErr
}

func (f *fakeForge) RegisterSigningKey(_ context.Context, req gitforge.RegisterRequest) (gitforge.Registration, error) {
	f.tokens = append(f.tokens, req.Token)
	f.registered = append(f.registered, req)
	if f.regErr != nil {
		return gitforge.Registration{}, f.regErr
	}
	return gitforge.Registration{ID: "4711"}, nil
}

// madeUpToken has no shape a forge issues: nothing recognises it as a
// credential, so a leak of it is found by the text alone. It is put
// together here so that no line of this file reads as a credential to a
// scanner of the repository either.
var madeUpToken = strings.Repeat("Hq3vT8nZ", 4)

func TestTheAliasRuleIsTheDaemons(t *testing.T) {
	for _, alias := range []string{"gh-work", "a", "0x", "", "-a", "A", "a_b", strings.Repeat("a", 48), strings.Repeat("a", 49), "a b"} {
		if client.ValidProfileAlias(alias) != auth.ValidAlias(alias) {
			t.Errorf("alias %q: the client says %v, the daemon %v", alias, client.ValidProfileAlias(alias), auth.ValidAlias(alias))
		}
	}
}

func TestPlanForge(t *testing.T) {
	ctx := context.Background()
	api := &fakeForge{orgs: map[string]bool{"acme": true}}
	category := func(err error) ops.Category {
		if e, ok := ops.As(err); ok {
			return e.Category
		}
		return ""
	}

	// GitHub, repositories of the person's own account: the form is
	// prefilled, the token registers the signing key.
	p, err := client.PlanForge(ctx, api, client.ForgeRequest{Alias: "gh-work", Host: "github", Repos: []string{"https://github.com/alice/storefront.git", "git@github.com:alice/design.git", " "}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Host != "github.com" || p.Forge != gitforge.ForgeGitHub || p.Owner != "alice" || len(p.Repos) != 2 || p.Days != gitforge.DefaultExpiryDays || p.Username != "x-access-token" {
		t.Fatalf("plan = %+v", p)
	}
	if !p.Signing || p.OwnerIsOrg || !gitforge.HasPermission(p.Permissions, gitforge.SigningKeysWrite) || gitforge.HasPermission(p.Permissions, gitforge.WorkflowsWrite) {
		t.Fatalf("signing and permissions = %+v", p)
	}
	if !strings.HasPrefix(p.URL, "https://github.com/") || !strings.Contains(p.Instruction, "2 repositories") {
		t.Fatalf("url %q, instruction %q", p.URL, p.Instruction)
	}

	// An organisation owns the repositories: no account permission, and
	// the plan says the key is added by hand.
	p, err = client.PlanForge(ctx, api, client.ForgeRequest{Alias: "gh-acme", Repos: []string{"https://github.com/acme/billing.git"}, AllowWorkflows: true, Days: 30})
	if err != nil {
		t.Fatal(err)
	}
	if p.Host != "github.com" || !p.OwnerIsOrg || gitforge.HasPermission(p.Permissions, gitforge.SigningKeysWrite) || !gitforge.HasPermission(p.Permissions, gitforge.WorkflowsWrite) || p.Days != 30 {
		t.Fatalf("plan for an organisation = %+v", p)
	}
	if notes := strings.Join(p.Notes, " | "); !strings.Contains(notes, "by hand") || !strings.Contains(notes, "Workflows is set to write") {
		t.Fatalf("notes = %q", notes)
	}

	// No repositories: the plan says what is and is not checked.
	p, err = client.PlanForge(ctx, api, client.ForgeRequest{Alias: "gh-all", NoSigning: true})
	if err != nil || p.Host != "github.com" || p.Signing || !strings.Contains(strings.Join(p.Notes, " "), "checks only that the token authenticates") {
		t.Fatalf("plan without repositories = %+v, %v", p, err)
	}

	// GitLab has no workflows scope; a generic forge has no page.
	p, err = client.PlanForge(ctx, api, client.ForgeRequest{Alias: "gl", Host: "gitlab", AllowWorkflows: true})
	if err != nil || p.Forge != gitforge.ForgeGitLab || !strings.HasPrefix(p.URL, "https://gitlab.com/") || !strings.Contains(strings.Join(p.Notes, " "), "no effect on a gitlab forge") {
		t.Fatalf("gitlab plan = %+v, %v", p, err)
	}
	p, err = client.PlanForge(ctx, api, client.ForgeRequest{Alias: "own", Host: "git.example.com", Username: "alice"})
	if err != nil || p.Forge != gitforge.ForgeGeneric || p.URL != "" || p.Signing {
		t.Fatalf("generic plan = %+v, %v", p, err)
	}

	for name, req := range map[string]client.ForgeRequest{
		"an alias with a capital":            {Alias: "Work"},
		"a repository on another host":       {Alias: "a", Host: "github", Repos: []string{"https://gitlab.com/alice/x.git"}},
		"repositories on two hosts":          {Alias: "a", Repos: []string{"https://gitlab.com/alice/x.git", "https://github.com/alice/x.git"}},
		"a repository that is not a URL":     {Alias: "a", Repos: []string{"alice/x"}},
		"two owners on GitHub":               {Alias: "a", Repos: []string{"https://github.com/alice/x.git", "https://github.com/bob/y.git"}},
		"a generic forge without a username": {Alias: "a", Host: "git.example.com"},
		"a host with a scheme":               {Alias: "a", Host: "https://git.example.com"},
		"a lifetime beyond the range":        {Alias: "a", Days: 400},
		"a negative lifetime":                {Alias: "a", Days: -1},
		"an unknown forge kind":              {Alias: "a", Host: "git.example.com", Forge: "gitea"},
	} {
		if _, err := client.PlanForge(ctx, api, req); category(err) != ops.CategoryInvalidInput {
			t.Errorf("%s: err = %v, want invalid input", name, err)
		}
	}

	// An owner the forge does not classify counts as an organisation.
	p, err = client.PlanForge(ctx, &fakeForge{orgErr: errors.New("HTTP 503")}, client.ForgeRequest{Alias: "a", Repos: []string{"https://github.com/alice/x.git"}})
	if err != nil || !p.OwnerIsOrg || gitforge.HasPermission(p.Permissions, gitforge.SigningKeysWrite) {
		t.Fatalf("an unclassified owner = %+v, %v", p, err)
	}
}

func TestCheckForgeToken(t *testing.T) {
	ctx := context.Background()
	plan := func(api client.ForgeAPI, req client.ForgeRequest) *client.ForgePlan {
		t.Helper()
		p, err := client.PlanForge(ctx, api, req)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	repos := []string{"https://github.com/alice/storefront.git", "https://github.com/alice/design.git"}

	api := &fakeForge{}
	check, err := client.CheckForgeToken(ctx, api, plan(api, client.ForgeRequest{Alias: "a", Repos: repos}), madeUpToken)
	if err != nil || !strings.Contains(check.Summary, "can push to the 2 repositories") || len(check.Lines) != 2 {
		t.Fatalf("check = %+v, %v", check, err)
	}

	// One repository refuses the push: the token is not stored, and the
	// refusal names the repository and never the token.
	api = &fakeForge{pushDenied: map[string]bool{"alice/design": true}}
	_, err = client.CheckForgeToken(ctx, api, plan(api, client.ForgeRequest{Alias: "a", Repos: repos}), madeUpToken)
	if e, ok := ops.As(err); !ok || e.Category != ops.CategoryPrecondition || !strings.Contains(e.Message, "alice/design") || strings.Contains(e.Message+e.Remediation, madeUpToken) {
		t.Fatalf("a refused push = %v", err)
	}

	// Without repositories: a rejected token is refused, an answer that is
	// neither yes nor no warns, the forge's expiry is passed on.
	api = &fakeForge{tokenErr: gitforge.ErrTokenRejected}
	if _, err = client.CheckForgeToken(ctx, api, plan(api, client.ForgeRequest{Alias: "a"}), madeUpToken); err == nil {
		t.Fatal("a rejected token was accepted")
	}
	api = &fakeForge{info: gitforge.TokenInfo{Unverified: "HTTP 500"}}
	if check, err = client.CheckForgeToken(ctx, api, plan(api, client.ForgeRequest{Alias: "a"}), madeUpToken); err != nil || len(check.Warnings) != 1 || check.Summary != "" {
		t.Fatalf("an unverified token = %+v, %v", check, err)
	}
	expires := time.Now().Add(90 * 24 * time.Hour).UTC().Truncate(time.Second)
	api = &fakeForge{info: gitforge.TokenInfo{Login: "alice", ExpiresAt: expires}}
	if check, err = client.CheckForgeToken(ctx, api, plan(api, client.ForgeRequest{Alias: "a"}), madeUpToken); err != nil || !strings.Contains(check.Summary, "authenticates as alice") || !check.ExpiresAt.Equal(expires) {
		t.Fatalf("a verified token = %+v, %v", check, err)
	}

	// A generic forge cannot be asked; the token is stored with a warning.
	api = &fakeForge{}
	if check, err = client.CheckForgeToken(ctx, api, plan(api, client.ForgeRequest{Alias: "a", Host: "git.example.com", Username: "alice"}), madeUpToken); err != nil || len(check.Warnings) != 1 {
		t.Fatalf("a generic forge = %+v, %v", check, err)
	}
	if _, err = client.CheckForgeToken(ctx, api, plan(api, client.ForgeRequest{Alias: "a"}), "  "); err == nil {
		t.Fatal("an empty token was checked")
	}
}

func TestForgeExpiry(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	planned := gitforge.ExpiresAt(now, 365)
	if got, note := client.ForgeExpiry(now, 365, time.Time{}); !got.Equal(planned) || note != "" {
		t.Fatalf("no reported expiry = %v %q", got, note)
	}
	reported := now.Add(90 * 24 * time.Hour)
	if got, note := client.ForgeExpiry(now, 365, reported); !got.Equal(reported) || !strings.Contains(note, "the forge reported") {
		t.Fatalf("a reported expiry = %v %q", got, note)
	}
	for name, reported := range map[string]time.Time{"in the past": now.Add(-time.Hour), "beyond the range": now.Add(800 * 24 * time.Hour)} {
		if got, note := client.ForgeExpiry(now, 365, reported); !got.Equal(planned) || !strings.Contains(note, "outside") {
			t.Fatalf("an expiry %s = %v %q", name, got, note)
		}
	}
}

// TestAForgeProfileFromPlanToSigningKey runs the flow against a daemon: the
// profile is stored with what the plan said, the daemon makes the signing
// key, the registration is recorded, and nothing that comes back holds the
// token.
func TestAForgeProfileFromPlanToSigningKey(t *testing.T) {
	h := daemontest.Start(t)
	s := open(t, h)
	ctx := context.Background()
	api := &fakeForge{}
	plan, err := client.PlanForge(ctx, api, client.ForgeRequest{Alias: "gh-work", Host: "github", Repos: []string{"https://github.com/alice/storefront.git"}})
	if err != nil {
		t.Fatal(err)
	}
	check, err := client.CheckForgeToken(ctx, api, plan, madeUpToken)
	if err != nil {
		t.Fatal(err)
	}
	expires, _ := client.ForgeExpiry(time.Now(), plan.Days, check.ExpiresAt)
	id, err := gitident.New("Alice Example", "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	prof, err := client.AddForgeProfile(ctx, s.Scoped("add"), plan, madeUpToken, expires, id)
	if err != nil {
		t.Fatal(err)
	}
	g := prof.GitForge
	if prof.Type != client.TypeGitForge || g == nil || g.Host != "github.com" || len(g.Repos) != 1 || g.Repos[0] != "alice/storefront" || g.GitEmail != "alice@example.com" || !g.ExpiresAt.Equal(expires) {
		t.Fatalf("stored profile = %+v, forge %+v", prof, g)
	}
	if g.Signing == nil || !strings.HasPrefix(g.Signing.PublicKey, "ssh-ed25519 ") || g.Signing.KeyID != "" {
		t.Fatalf("signing key = %+v", g.Signing)
	}

	out := client.RegisterForgeKey(ctx, s.Scoped("register"), api, plan, madeUpToken, g.Signing)
	if !out.Registered || out.ManualStep != "" || len(api.registered) != 1 || api.registered[0].PublicKey != g.Signing.PublicKey || api.registered[0].Title != "smith gh-work" {
		t.Fatalf("registration = %+v, requests %+v", out, api.registered)
	}
	list, err := client.ListProfiles(ctx, s)
	if err != nil || len(list) != 1 || list[0].GitForge == nil || list[0].GitForge.Signing == nil || list[0].GitForge.Signing.KeyID != "4711" || list[0].GitForge.Signing.RegisteredAt == nil {
		t.Fatalf("the registration is not recorded: %+v, %v", list, err)
	}

	// A token that may not add keys leaves the manual step, with the key
	// to paste; an organisation's token is not even tried.
	api = &fakeForge{regErr: gitforge.ErrSigningKeyForbidden}
	out = client.RegisterForgeKey(ctx, s.Scoped("again"), api, plan, madeUpToken, g.Signing)
	if out.Registered || out.PublicKey != g.Signing.PublicKey || !strings.HasPrefix(out.ManualURL, "https://github.com/") || out.ManualStep == "" {
		t.Fatalf("a forbidden registration = %+v", out)
	}
	org := *plan
	org.OwnerIsOrg = true
	api = &fakeForge{}
	if out = client.RegisterForgeKey(ctx, s.Scoped("org"), api, &org, madeUpToken, g.Signing); out.Registered || len(api.registered) != 0 || !strings.Contains(out.Text, "organisation") {
		t.Fatalf("an organisation's token = %+v", out)
	}
}

// TestRenewForgePlan: the plan of a new token comes from what the profile
// stores, and a signing key nobody registered asks for its permission.
func TestRenewForgePlan(t *testing.T) {
	ctx := context.Background()
	prof := &client.AuthProfile{Alias: "gh-work", Type: client.TypeGitForge, GitForge: &client.ForgeProfile{Host: "github.com", Forge: gitforge.ForgeGitHub, Owner: "alice",
		Username: "x-access-token", Repos: []string{"alice/storefront"}, Permissions: gitforge.DefaultPermissions(gitforge.ForgeGitHub, false),
		Signing: &client.ForgeSigningKey{PublicKey: "ssh-ed25519 AAAA", Fingerprint: "SHA256:x"}}}
	p, err := client.RenewForgePlan(ctx, &fakeForge{}, prof, 0)
	if err != nil || p.Host != "github.com" || len(p.Repos) != 1 || p.Days != gitforge.DefaultExpiryDays || !p.Signing || !gitforge.HasPermission(p.Permissions, gitforge.SigningKeysWrite) || !strings.HasPrefix(p.URL, "https://github.com/") {
		t.Fatalf("plan = %+v, %v", p, err)
	}
	if gitforge.HasPermission(prof.GitForge.Permissions, gitforge.SigningKeysWrite) {
		t.Fatal("the plan changed the permissions the profile stores")
	}
	// An organisation's token cannot register: no permission is asked for.
	if p, err = client.RenewForgePlan(ctx, &fakeForge{orgs: map[string]bool{"alice": true}}, prof, 30); err != nil || !p.OwnerIsOrg || gitforge.HasPermission(p.Permissions, gitforge.SigningKeysWrite) || p.Days != 30 {
		t.Fatalf("plan for an organisation = %+v, %v", p, err)
	}
	// A key that is registered already asks for nothing.
	prof.GitForge.Signing.KeyID = "4711"
	if p, err = client.RenewForgePlan(ctx, &fakeForge{}, prof, 0); err != nil || p.Signing || gitforge.HasPermission(p.Permissions, gitforge.SigningKeysWrite) {
		t.Fatalf("plan with a registered key = %+v, %v", p, err)
	}
	if _, err := client.RenewForgePlan(ctx, &fakeForge{}, prof, 500); err == nil {
		t.Fatal("a lifetime beyond the range was planned")
	}
	if _, err := client.RenewForgePlan(ctx, &fakeForge{}, &client.AuthProfile{Alias: "company", Type: "api-key"}, 0); err == nil {
		t.Fatal("a gateway profile was planned a forge token")
	}
}

// TestAForgePlanForAFrontEndWithItsOwnWords holds what the CLI builds its
// output from: a plan over a host and repositories it resolved itself is
// the plan of the request, a refusal about one input carries a code, and
// the two findings the CLI words itself are facts of the plan.
func TestAForgePlanForAFrontEndWithItsOwnWords(t *testing.T) {
	ctx := context.Background()
	api := &fakeForge{orgs: map[string]bool{"acme": true}}
	urls := []string{"https://github.com/alice/storefront.git", "git@github.com:alice/design.git"}
	want, err := client.PlanForge(ctx, api, client.ForgeRequest{Alias: "gh-work", Repos: urls, Days: 30})
	if err != nil {
		t.Fatal(err)
	}
	remotes := make([]gitforge.Remote, 0, len(urls))
	for _, u := range urls {
		r, err := gitforge.ParseRemote(u)
		if err != nil {
			t.Fatal(err)
		}
		remotes = append(remotes, r)
	}
	// Host and Repos of the request are not read: the arguments decide.
	got, err := client.PlanForgeOn(ctx, api, client.ForgeRequest{Alias: "gh-work", Host: "gitlab", Repos: []string{"not a url"}, Days: 30}, "github.com", remotes)
	if err != nil {
		t.Fatal(err)
	}
	if got.URL != want.URL || got.Owner != want.Owner || got.Forge != want.Forge || strings.Join(got.Permissions, " ") != strings.Join(want.Permissions, " ") || got.Signing != want.Signing {
		t.Fatalf("plan over resolved remotes = %+v, want %+v", got, want)
	}
	if got.WorkflowsIgnored || got.OwnerNote != "" {
		t.Fatalf("facts of a plain plan = %+v", got)
	}

	for name, tc := range map[string]struct {
		req  client.ForgeRequest
		code string
	}{
		"an unknown forge kind":              {client.ForgeRequest{Alias: "a", Forge: "gitea"}, client.CodeForgeKind},
		"a generic forge without a username": {client.ForgeRequest{Alias: "a"}, client.CodeForgeUsernameNeeded},
		"a username that cannot be one":      {client.ForgeRequest{Alias: "a", Username: "two words"}, client.CodeForgeUsername},
	} {
		_, err := client.PlanForgeOn(ctx, api, tc.req, "git.example.com", nil)
		if ops.CategoryOf(err) != ops.CategoryInvalidInput || ops.CodeOf(err) != tc.code {
			t.Errorf("%s: err = %v (code %q), want invalid input with %s", name, err, ops.CodeOf(err), tc.code)
		}
	}
	if _, err := client.PlanForgeOn(ctx, api, client.ForgeRequest{Alias: "Not An Alias"}, "github.com", nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("an alias that is none = %v", err)
	}

	// The workflows permission on a forge that has none, and an owner the
	// forge does not classify: both a note and a fact.
	p, err := client.PlanForge(ctx, api, client.ForgeRequest{Alias: "gl", Host: "gitlab", AllowWorkflows: true})
	if err != nil || !p.WorkflowsIgnored || gitforge.HasPermission(p.Permissions, gitforge.WorkflowsWrite) {
		t.Fatalf("workflows on GitLab = %+v, %v", p, err)
	}
	p, err = client.PlanForge(ctx, &fakeForge{orgErr: errors.New("HTTP 503")}, client.ForgeRequest{Alias: "a", Repos: urls[:1]})
	if err != nil || !strings.Contains(p.OwnerNote, "alice") || !strings.Contains(p.OwnerNote, "HTTP 503") || !slices.Contains(p.Notes, p.OwnerNote) {
		t.Fatalf("an unclassified owner = %+v, %v", p, err)
	}
}

// TestARefusedTokenSaysWhatTheForgeSaid holds the refusal of a token as a
// front end can word it again: the code, the forge's answer as the cause,
// and the reason of an unverified token as a fact.
func TestARefusedTokenSaysWhatTheForgeSaid(t *testing.T) {
	ctx := context.Background()
	api := &fakeForge{tokenErr: gitforge.ErrTokenRejected}
	plan, err := client.PlanForge(ctx, api, client.ForgeRequest{Alias: "a"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.CheckForgeToken(ctx, api, plan, madeUpToken)
	if ops.CodeOf(err) != client.CodeForgeRefused || !errors.Is(err, gitforge.ErrTokenRejected) || errors.Unwrap(err) == nil {
		t.Fatalf("a rejected token = %v (code %q)", err, ops.CodeOf(err))
	}
	if e, _ := ops.As(err); !strings.HasPrefix(e.Message, "the token was not stored: ") || strings.Contains(e.Message, "token: ") {
		t.Fatalf("the refusal reads as a secret to a scrubber: %q", e.Message)
	}

	// A refused push: the cause is the forge's answer alone, the message
	// also names the repositories that failed.
	api = &fakeForge{pushDenied: map[string]bool{"alice/design": true}}
	plan, err = client.PlanForge(ctx, api, client.ForgeRequest{Alias: "a", Repos: []string{"https://github.com/alice/design.git"}})
	if err != nil {
		t.Fatal(err)
	}
	check, err := client.CheckForgeToken(ctx, api, plan, madeUpToken)
	cause := errors.Unwrap(err)
	if ops.CodeOf(err) != client.CodeForgeRefused || cause == nil || strings.Contains(cause.Error(), "FAILED") || len(check.Lines) != 1 {
		t.Fatalf("a refused push = %v, cause %v, check %+v", err, cause, check)
	}
	if e, _ := ops.As(err); !strings.Contains(e.Message, cause.Error()) || !strings.Contains(e.Message, "alice/design push FAILED") {
		t.Fatalf("the refusal = %q", e.Message)
	}

	// Without repositories, an answer of the forge that is an error and no
	// rejection refuses the token as well: it is not stored unchecked.
	api = &fakeForge{tokenErr: errors.New("the forge answered HTTP 500")}
	bare, err := client.PlanForge(ctx, api, client.ForgeRequest{Alias: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.CheckForgeToken(ctx, api, bare, madeUpToken); ops.CodeOf(err) != client.CodeForgeRefused || ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("a forge that answers with an error = %v", err)
	}

	// An empty token is no answer of the forge.
	if _, err = client.CheckForgeToken(ctx, api, plan, ""); ops.CodeOf(err) == client.CodeForgeRefused {
		t.Fatalf("an empty token = %v", err)
	}

	api = &fakeForge{info: gitforge.TokenInfo{Unverified: "HTTP 500"}}
	plan, _ = client.PlanForge(ctx, api, client.ForgeRequest{Alias: "a"})
	if check, err = client.CheckForgeToken(ctx, api, plan, madeUpToken); err != nil || check.Unverified != "HTTP 500" || !strings.Contains(check.Warnings[0], "HTTP 500") {
		t.Fatalf("an unverified token = %+v, %v", check, err)
	}
}

func TestForgeExpiryNamesThePlannedLifetime(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	planned := gitforge.ExpiresAt(now, 365)
	reported := now.Add(90 * 24 * time.Hour)
	got, note := client.ForgeExpiryNamed(now, 365, reported, "--expires-in 365")
	if !got.Equal(reported) || !strings.Contains(note, "instead of --expires-in 365 ("+planned.Format("2006-01-02")+")") {
		t.Fatalf("a reported expiry = %v %q", got, note)
	}
	got, note = client.ForgeExpiryNamed(now, 365, now.Add(800*24*time.Hour), "--expires-in 365")
	if !got.Equal(planned) || !strings.Contains(note, "keeping --expires-in 365 (") {
		t.Fatalf("an expiry beyond the range = %v %q", got, note)
	}
	// The plain form names the days.
	if _, plain := client.ForgeExpiry(now, 365, reported); !strings.Contains(plain, "instead of 365 days (") {
		t.Fatalf("the plain note = %q", plain)
	}
	if got, note = client.ForgeExpiryNamed(now, 365, time.Time{}, "x"); !got.Equal(planned) || note != "" {
		t.Fatalf("no reported expiry = %v %q", got, note)
	}
}
