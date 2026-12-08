package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/ops"
)

// fakeAnthropic stands in for smithd's client: tokens map to accounts,
// a refresh rotates both tokens, a spent refresh token is invalid_grant.
type fakeAnthropic struct {
	accounts  map[string][2]string // access token -> account, organization
	spent     map[string]bool
	refreshes int
	profiles  int
	// profileErr makes every profile call fail, like an unreachable proxy.
	profileErr error
	revoked    []string
	revokeErr  error
	refreshErr error
}

func newFakeAnthropic() *fakeAnthropic {
	return &fakeAnthropic{accounts: map[string][2]string{}, spent: map[string]bool{}}
}

func (f *fakeAnthropic) Profile(_ context.Context, access string) (*claudeoauth.Profile, error) {
	f.profiles++
	if f.profileErr != nil {
		return nil, f.profileErr
	}
	a, ok := f.accounts[access]
	if !ok {
		return nil, ops.New(ops.CategoryPrecondition, "Anthropic refused the login's access token (401); sign in again")
	}
	return &claudeoauth.Profile{AccountUUID: a[0], OrganizationUUID: a[1], Email: a[0] + "@example.com", OrganizationName: "Org " + a[1], OrganizationType: "claude_team"}, nil
}

func (f *fakeAnthropic) Revoke(_ context.Context, refresh string) error {
	f.revoked = append(f.revoked, refresh)
	f.spent[refresh] = true
	return f.revokeErr
}

func (f *fakeAnthropic) Refresh(_ context.Context, old claudeoauth.OAuth) (*claudeoauth.Refreshed, error) {
	f.refreshes++
	if err := f.refreshErr; err != nil {
		f.refreshErr = nil
		return nil, err
	}
	if f.spent[old.RefreshToken] {
		return nil, &claudeoauth.TokenError{Status: 400, Code: "invalid_grant"}
	}
	f.spent[old.RefreshToken] = true
	a := f.accounts[old.AccessToken]
	delete(f.accounts, old.AccessToken)
	next := old
	next.AccessToken, next.RefreshToken = old.AccessToken+"-r", old.RefreshToken+"-r"
	f.accounts[next.AccessToken] = a
	return &claudeoauth.Refreshed{OAuth: next, AccountUUID: a[0], Email: a[0] + "@example.com", OrganizationUUID: a[1], OrganizationName: "Org " + a[1]}, nil
}

// login builds a credential document like the CLI sends, and registers its
// access token with the fake.
func (f *fakeAnthropic) login(t *testing.T, access, account, org string) []byte {
	t.Helper()
	f.accounts[access] = [2]string{account, org}
	c := claudeoauth.Credential{
		OAuth: claudeoauth.OAuth{AccessToken: access, RefreshToken: "refresh-" + access, ExpiresAt: time.Date(2026, 9, 6, 20, 0, 0, 0, time.UTC).UnixMilli(),
			RefreshTokenExpiresAt: time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC).UnixMilli(), Scopes: []string{"user:inference", "user:profile"},
			SubscriptionType: "team", RateLimitTier: "default_claude_max_5x"},
		Account: json.RawMessage(`{"accountUuid":"` + account + `","organizationUuid":"` + org + `","emailAddress":"` + account + `@example.com","organizationName":"Org ` + org + `","seatTier":"team_tier_1"}`),
	}
	b, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestLoginProfileIsVerifiedAndKeepsTheWholeLogin(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	v, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-1", "acc-1", "org-1")})
	if err != nil {
		t.Fatal(err)
	}
	if v.Credential != CredentialLogin || v.IdentityStatus != IdentityVerified || v.IdentitySource != IdentitySourceAnthropic || !v.ExpiryKnown {
		t.Fatalf("view = %+v", v)
	}
	if v.Login == nil || v.Login.Email != "acc-1@example.com" || v.Login.OrganizationName != "Org org-1" || v.Login.SubscriptionType != "team" ||
		!v.Login.LoginExpiresAt.Equal(time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)) || !v.Login.AccessExpiresAt.Equal(time.Date(2026, 9, 6, 20, 0, 0, 0, time.UTC)) {
		t.Fatalf("login = %+v", v.Login)
	}
	if f.refreshes != 0 {
		t.Fatalf("a fresh login is not refreshed at add, got %d refreshes", f.refreshes)
	}
	// The secret store holds the full login, refresh token included; the
	// view never does.
	p, _ := s.ByAlias(ctx, "work")
	sec, err := s.secrets.Resolve(ctx, p.SecretRef, p.SecretGeneration)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := claudeoauth.Parse(sec.Bytes())
	if err != nil || stored.OAuth.RefreshToken != "refresh-access-1" || !strings.Contains(string(stored.Account), "team_tier_1") {
		t.Fatalf("stored = %+v %v", stored, err)
	}
	if b, _ := json.Marshal(v); strings.Contains(string(b), "access-1") || strings.Contains(string(b), "refresh-") {
		t.Fatalf("view leaks a token: %s", b)
	}
	checks, err := s.Check(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range checks {
		got[c.Check] = c.Status + " " + c.Detail
	}
	if !strings.HasPrefix(got["identity"], "PASS") || !strings.HasPrefix(got["login"], "PASS acc-1@example.com in Org org-1 (team plan)") ||
		!strings.HasPrefix(got["expiry"], "PASS the login ends on 2026-10-03") {
		t.Fatalf("checks = %v", got)
	}
}

func TestLoginExpiryWarnsAWeekAhead(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	if _, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-1", "acc-1", "org-1")}); err != nil {
		t.Fatal(err)
	}
	for at, want := range map[time.Time]string{
		time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC): "WARN the login ends on 2026-10-03, in 5 days",
		time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC):  "FAIL the login ended on 2026-10-03",
	} {
		s.now = func() time.Time { return at }
		checks, _ := s.Check(ctx, "work")
		found := false
		for _, c := range checks {
			if c.Check == "expiry" {
				found = strings.HasPrefix(c.Status+" "+c.Detail, want)
			}
		}
		if !found {
			t.Fatalf("at %v: checks = %+v, want %q", at, checks, want)
		}
	}
}

func TestSubscriptionWithoutCredentialFormStaysASetupToken(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	v, err := s.Add(ctx, AddRequest{Alias: "ci", Kind: TypeClaudeSubscription, Secret: []byte("sk-ant-oat01-FAKE")})
	if err != nil || v.Credential != CredentialSetupToken || v.Login != nil {
		t.Fatalf("view = %+v %v", v, err)
	}
	gw, err := s.Add(ctx, AddRequest{Alias: "gw", Kind: KindAnthropicGateway, Gateway: gateway("http://127.0.0.1:4000"), Secret: []byte("KEY")})
	if err != nil || gw.Credential != "" {
		t.Fatalf("gateway = %+v %v", gw, err)
	}
	for _, req := range []AddRequest{
		{Alias: "x", Kind: KindAnthropicGateway, Credential: CredentialLogin, Gateway: gateway("http://127.0.0.1:4000"), Secret: []byte("K")},
		{Alias: "y", Kind: TypeClaudeSubscription, Credential: "magic", Secret: []byte("K")},
		{Alias: "z", Kind: TypeClaudeSubscription, Credential: CredentialSetupToken, FromHost: true, Secret: []byte("K")},
	} {
		if _, err := s.Add(ctx, req); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%+v: err = %v", req, err)
		}
	}
}

func TestLoginNeedsADaemonThatReachesAnthropic(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	f := newFakeAnthropic()
	_, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "a", "acc-1", "org-1")})
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "cannot reach Anthropic") {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.ByAlias(ctx, "work"); err == nil {
		t.Fatal("a refused login left a profile behind")
	}
}

func TestLoginWhoseFilesNameAnotherAccountIsRefused(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	doc := f.login(t, "access-1", "acc-1", "org-1")
	f.accounts["access-1"] = [2]string{"acc-2", "org-1"}
	if _, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: doc}); err == nil || !strings.Contains(err.Error(), "names another account") {
		t.Fatalf("err = %v", err)
	}
}

func TestOneLiveProfilePerAccountAndOrganization(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	if _, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-1", "acc-1", "org-1")}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Add(ctx, AddRequest{Alias: "work-again", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-2", "acc-1", "org-1")})
	if ops.CategoryOf(err) != ops.CategoryConflict || !strings.Contains(err.Error(), "smith auth import work") {
		t.Fatalf("duplicate: %v", err)
	}
	// The same account in another organization, and another account in the
	// same organization, are profiles of their own.
	if _, err := s.Add(ctx, AddRequest{Alias: "other-org", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-3", "acc-1", "org-2")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "colleague", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-4", "acc-2", "org-1")}); err != nil {
		t.Fatal(err)
	}
	// A removed profile frees its account.
	if _, err := s.Remove(ctx, "work", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "work-again", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-5", "acc-1", "org-1")}); err != nil {
		t.Fatalf("after remove: %v", err)
	}
}

func TestFromHostRefreshesSoTheChainMovesToSmith(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	doc := f.login(t, "host-access", "acc-1", "org-1")
	v, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, FromHost: true, Secret: doc})
	if err != nil {
		t.Fatal(err)
	}
	if f.refreshes != 1 || v.Login.AccountUUID != "acc-1" {
		t.Fatalf("refreshes = %d, view = %+v", f.refreshes, v)
	}
	p, _ := s.ByAlias(ctx, "work")
	sec, _ := s.secrets.Resolve(ctx, p.SecretRef, p.SecretGeneration)
	stored, _ := claudeoauth.Parse(sec.Bytes())
	if stored.OAuth.AccessToken != "host-access-r" || stored.OAuth.RefreshToken != "refresh-host-access-r" {
		t.Fatalf("stored = %+v", stored.OAuth)
	}
	// The host refreshed first: its refresh token is spent, and the
	// operator is told what happened.
	doc2 := f.login(t, "host2", "acc-9", "org-9")
	f.spent["refresh-host2"] = true
	_, err = s.Add(ctx, AddRequest{Alias: "late", Kind: TypeClaudeSubscription, Credential: CredentialLogin, FromHost: true, Secret: doc2})
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "refreshed it in the meantime") {
		t.Fatalf("spent host token: %v", err)
	}
	// A duplicate is refused before the takeover, so the host keeps its
	// login.
	before := f.refreshes
	doc3 := f.login(t, "host3", "acc-1", "org-1")
	if _, err := s.Add(ctx, AddRequest{Alias: "dup", Kind: TypeClaudeSubscription, Credential: CredentialLogin, FromHost: true, Secret: doc3}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate takeover: %v", err)
	}
	// So is a request that fails any cheaper check.
	if _, err := s.Add(ctx, AddRequest{Alias: "BAD ALIAS", Kind: TypeClaudeSubscription, Credential: CredentialLogin, FromHost: true, Secret: doc3}); err == nil {
		t.Fatal("bad alias accepted")
	}
	if f.refreshes != before {
		t.Fatalf("a refused takeover refreshed the host login (%d -> %d)", before, f.refreshes)
	}
}

func TestImportLoginKeepsTheAccount(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	if _, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-1", "acc-1", "org-1")}); err != nil {
		t.Fatal(err)
	}
	v, _, err := s.Import(ctx, "work", f.login(t, "access-2", "acc-1", "org-1"))
	if err != nil {
		t.Fatal(err)
	}
	if v.SecretGeneration != 2 || v.Login.AccountUUID != "acc-1" {
		t.Fatalf("view = %+v", v)
	}
	if _, _, err := s.Import(ctx, "work", f.login(t, "access-3", "acc-2", "org-1")); ops.CategoryOf(err) != ops.CategoryConflict || !strings.Contains(err.Error(), "profile work holds") {
		t.Fatalf("other account: %v", err)
	}
	if _, _, err := s.Import(ctx, "work", []byte("sk-ant-oat01-PASTED")); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("pasted token into a login profile: %v", err)
	}
	if p, _ := s.ByAlias(ctx, "work"); p.SecretGeneration != 2 {
		t.Fatalf("a refused import changed the secret: %+v", p)
	}
}

// The takeover's refresh ends the host's copy, so a profile check that can
// still fail runs before it, while the host's access token works.
func TestFromHostChecksTheProfileBeforeTheRefresh(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	doc := f.login(t, "host-access", "acc-1", "org-1")
	f.profileErr = ops.New(ops.CategoryBackend, "cannot reach the Anthropic profile endpoint")
	if _, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, FromHost: true, Secret: doc}); err == nil {
		t.Fatal("a failed profile check stored a profile")
	}
	if f.refreshes != 0 {
		t.Fatalf("the host login was refreshed (%d) although the request failed before", f.refreshes)
	}
	// Files that name another account than the token are refused before
	// the refresh too.
	f.profileErr = nil
	f.accounts["host-access"] = [2]string{"acc-2", "org-1"}
	if _, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, FromHost: true, Secret: doc}); err == nil || !strings.Contains(err.Error(), "names another account") {
		t.Fatalf("mixed files: %v", err)
	}
	if f.refreshes != 0 {
		t.Fatalf("mixed files were refreshed (%d)", f.refreshes)
	}
}

// An expired host token cannot be checked before the refresh; the token
// endpoint's answer confirms the account, and no call follows the refresh.
func TestFromHostWithAnExpiredTokenIsConfirmedByTheTokenEndpoint(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	doc := f.login(t, "host-access", "acc-1", "org-1")
	s.now = func() time.Time { return time.Date(2026, 9, 7, 9, 0, 0, 0, time.UTC) } // the token expired at 20:00 the day before
	f.profileErr = ops.New(ops.CategoryBackend, "must not be called")
	v, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, FromHost: true, Secret: doc})
	if err != nil {
		t.Fatal(err)
	}
	if f.profiles != 0 || f.refreshes != 1 {
		t.Fatalf("profiles = %d, refreshes = %d", f.profiles, f.refreshes)
	}
	if v.IdentityStatus != IdentityVerified || v.IdentitySource != "anthropic-token" || v.Login.Email != "acc-1@example.com" || v.Login.OrganizationName != "Org org-1" {
		t.Fatalf("view = %+v login = %+v", v, v.Login)
	}
}

// failingImport is a secret store that refuses new references.
type failingImport struct{ secrets.Store }

func (failingImport) Import(context.Context, string, []byte) (int, error) {
	return 0, errors.New("disk full")
}

func TestFailureAfterTheTakeoverSaysTheHostLoginIsGone(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	s.secrets = failingImport{s.secrets}
	doc := f.login(t, "host-access", "acc-1", "org-1")
	_, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, FromHost: true, Secret: doc})
	if err == nil || !strings.Contains(err.Error(), "that login is gone") {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.ByAlias(ctx, "work"); err == nil {
		t.Fatal("a profile was left without its secret")
	}
	// Without a takeover there is nothing to lose, and the message says
	// only what failed.
	_, err = s.Add(ctx, AddRequest{Alias: "fresh", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "a2", "acc-2", "org-1")})
	if err == nil || strings.Contains(err.Error(), "login is gone") {
		t.Fatalf("err = %v", err)
	}
}

// refreshErr makes the next refresh fail with err.
func (f *fakeAnthropic) failNextRefresh(err error) { f.refreshErr = err }

func TestUseLoginRefreshesWhenDueAndHandsTheTokenOn(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	v, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-1", "acc-1", "org-1")})
	if err != nil {
		t.Fatal(err)
	}
	var delivered []string
	s.LoginRefreshed = func(_ context.Context, id string, cred *claudeoauth.Credential, gen int) {
		delivered = append(delivered, fmt.Sprintf("%s %s g%d", id, cred.OAuth.AccessToken, gen))
	}
	// The token lasts until 20:00 and it is 12:00: not due.
	var used string
	if err := s.UseLogin(ctx, v.ID, LoginRefreshAhead, func(c *claudeoauth.Credential, gen int) error { used = c.OAuth.AccessToken; return nil }); err != nil {
		t.Fatal(err)
	}
	if used != "access-1" || f.refreshes != 0 || len(delivered) != 0 {
		t.Fatalf("used %s, refreshes %d, delivered %v", used, f.refreshes, delivered)
	}
	// At 19:50 it is due: refreshed, stored, handed on, then used.
	s.now = func() time.Time { return time.Date(2026, 9, 6, 19, 50, 0, 0, time.UTC) }
	if err := s.UseLogin(ctx, v.ID, LoginRefreshAhead, func(c *claudeoauth.Credential, gen int) error {
		used = fmt.Sprintf("%s g%d", c.OAuth.AccessToken, gen)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if used != "access-1-r g2" || f.refreshes != 1 || len(delivered) != 1 || delivered[0] != v.ID+" access-1-r g2" {
		t.Fatalf("used %s, refreshes %d, delivered %v", used, f.refreshes, delivered)
	}
	l, _ := st.GetClaudeLogin(ctx, v.ID)
	if l.RefreshedAt == nil || l.RefreshError != "" {
		t.Fatalf("login = %+v", l)
	}
	// A transient failure is recorded, keeps the login and is not a
	// quarantine.
	f.failNextRefresh(ops.New(ops.CategoryBackend, "cannot reach the Anthropic token endpoint"))
	s.now = func() time.Time { return time.Date(2026, 9, 7, 9, 0, 0, 0, time.UTC) }
	if err := s.UseLogin(ctx, v.ID, LoginRefreshAhead, nil); err == nil {
		t.Fatal("a failed refresh passed")
	}
	view, _ := s.Inspect(ctx, "work")
	if view.LoginState != LoginRefreshFailing {
		t.Fatalf("state = %s", view.LoginState)
	}
	// invalid_grant quarantines: no further call goes to Anthropic.
	f.failNextRefresh(&claudeoauth.TokenError{Status: 400, Code: "invalid_grant", Description: "Refresh token not found or invalid"})
	if err := s.UseLogin(ctx, v.ID, LoginRefreshAhead, nil); err == nil || !strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("invalid_grant: %v", err)
	}
	calls := f.refreshes
	if err := s.UseLogin(ctx, v.ID, LoginRefreshAhead, nil); err == nil || f.refreshes != calls {
		t.Fatalf("a quarantined login was refreshed again: %v (%d -> %d)", err, calls, f.refreshes)
	}
	view, _ = s.Inspect(ctx, "work")
	checks, _ := s.Check(ctx, "work")
	failed := false
	for _, c := range checks {
		failed = failed || (c.Check == "refresh" && c.Status == "FAIL" && strings.Contains(c.Detail, "smith auth import work"))
	}
	if view.LoginState != LoginQuarantined || !failed {
		t.Fatalf("state = %s, checks = %+v", view.LoginState, checks)
	}
	// A new login lifts the quarantine, reaches the sandboxes and revokes
	// the old chain.
	delivered = nil
	nv, _, err := s.Import(ctx, "work", f.login(t, "access-2", "acc-1", "org-1"))
	if err != nil {
		t.Fatal(err)
	}
	if nv.LoginState != LoginActive || len(delivered) != 1 || !strings.Contains(delivered[0], "access-2") {
		t.Fatalf("after import: state %s, delivered %v", nv.LoginState, delivered)
	}
	if len(f.revoked) != 1 || f.revoked[0] != "refresh-access-1-r" || len(nv.Notes) != 1 || nv.Notes[0] != "revoked the previous login at Anthropic" {
		t.Fatalf("revoked %v, notes %v", f.revoked, nv.Notes)
	}
}

// A refresh writes the secret before the profile row. When smithd stops in
// between, the next read adopts the newest generation, the only one that
// still works.
func TestARowThatLagsTheSecretIsBroughtUp(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	v, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-1", "acc-1", "org-1")})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := st.GetAuthProfile(ctx, v.ID)
	newer := f.login(t, "access-9", "acc-1", "org-1")
	if _, err := s.secrets.Replace(ctx, p.SecretRef, newer); err != nil {
		t.Fatal(err)
	}
	var used string
	var delivered []int
	s.LoginRefreshed = func(_ context.Context, _ string, _ *claudeoauth.Credential, gen int) {
		delivered = append(delivered, gen)
	}
	adoptedAt := time.Date(2026, 9, 6, 13, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return adoptedAt }
	if err := s.UseLogin(ctx, v.ID, 0, func(c *claudeoauth.Credential, gen int) error {
		used = fmt.Sprintf("%s g%d", c.OAuth.AccessToken, gen)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if p, _ = st.GetAuthProfile(ctx, v.ID); used != "access-9 g2" || p.SecretGeneration != 2 {
		t.Fatalf("used %s, row generation %d", used, p.SecretGeneration)
	}
	// The sandboxes may never have got that token, and the login metadata
	// follows the adopted credential.
	l, _ := st.GetClaudeLogin(ctx, v.ID)
	if len(delivered) != 1 || delivered[0] != 2 || l.RefreshedAt == nil || !l.RefreshedAt.Equal(adoptedAt) {
		t.Fatalf("delivered %v, login %+v", delivered, l)
	}
	if err := s.UseLogin(ctx, v.ID, 0, nil); err != nil || len(delivered) != 1 {
		t.Fatalf("a second read delivered again: %v %v", delivered, err)
	}
}

// smithd stops only when no refresh is between Anthropic's answer and the
// secret store, and none starts after that.
func TestWaitForRefreshesHoldsNewOnesBack(t *testing.T) {
	s, _ := newService(t)
	if !s.WaitForRefreshes(time.Second) {
		t.Fatal("nothing in flight, yet the wait timed out")
	}
	// After the wait no refresh starts any more.
	started := make(chan struct{})
	go func() {
		s.refreshing.RLock()
		close(started)
	}()
	select {
	case <-started:
		t.Fatal("a refresh started after the shutdown wait")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestRemoveRevokesALoginAndReportsAFailure(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	for _, a := range []string{"one", "two"} {
		if _, err := s.Add(ctx, AddRequest{Alias: a, Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-"+a, "acc-"+a, "org-1")}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.Remove(ctx, "one", true)
	if err != nil || !res.Revoked || len(f.revoked) != 1 || f.revoked[0] != "refresh-access-one" {
		t.Fatalf("remove one: %+v %v revoked %v", res, err, f.revoked)
	}
	f.revokeErr = errors.New("cannot reach the Anthropic revoke endpoint")
	res, err = s.Remove(ctx, "two", true)
	if err != nil || res.Revoked || !strings.Contains(res.RevokeError, "could not be revoked") {
		t.Fatalf("remove two: %+v %v", res, err)
	}
	if _, err := s.ByAlias(ctx, "two"); err == nil {
		t.Fatal("a failed revocation kept the profile")
	}
	// Other profiles revoke nothing.
	if _, err := s.Add(ctx, AddRequest{Alias: "ci", Kind: TypeClaudeSubscription, Secret: []byte("sk-ant-oat01-X")}); err != nil {
		t.Fatal(err)
	}
	if res, err := s.Remove(ctx, "ci", true); err != nil || res.Revoked || res.RevokeError != "" {
		t.Fatalf("remove ci: %+v %v", res, err)
	}
}
