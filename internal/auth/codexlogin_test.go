package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/codexauth"
	"github.com/darkodemic/smith/internal/ops"
)

// codexDoc builds a Codex auth.json in the shape of 16 November 2026 with
// unsigned tokens for the given account, e-mail and refresh token.
func codexDoc(t *testing.T, account, email, refresh string, exp time.Time) []byte {
	t.Helper()
	enc := base64.RawURLEncoding.EncodeToString
	jwt := func(payload map[string]any) string {
		b, _ := json.Marshal(payload)
		return enc([]byte(`{"alg":"RS256"}`)) + "." + enc(b) + "." + enc([]byte("sig"))
	}
	access := jwt(map[string]any{"exp": exp.Unix(), "https://api.openai.com/auth": map[string]any{"chatgpt_account_id": account, "chatgpt_user_id": "user-" + account, "chatgpt_plan_type": "team"},
		"https://api.openai.com/profile": map[string]any{"email": email, "name": "Alice"}})
	id := jwt(map[string]any{"exp": exp.Unix(), "email": email})
	doc := map[string]any{"auth_mode": "chatgpt", "OPENAI_API_KEY": nil, "tokens": map[string]any{"id_token": id, "access_token": access, "refresh_token": refresh, "account_id": account,
		"oauth_provenance": map[string]any{"issuer": "https://auth.openai.com", "client_id": "app_test"}}, "last_refresh": "2026-11-16T15:02:18.095712643Z"}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type fakeCodexRevoker struct {
	revoked []string
	fail    bool
}

func (f *fakeCodexRevoker) Revoke(_ context.Context, l *codexauth.Login) error {
	if f.fail {
		return errors.New("issuer down")
	}
	f.revoked = append(f.revoked, l.RefreshToken())
	return nil
}

func TestCodexLoginIsStoredAsItIsAndNamesItsAccount(t *testing.T) {
	s, _ := newService(t)
	rev := &fakeCodexRevoker{}
	s.Codex = rev
	ctx := context.Background()
	exp := s.now().Add(10 * 24 * time.Hour)
	doc := codexDoc(t, "acct-1", "alice@example.com", "rt.1.FIRST", exp)
	v, err := s.Add(ctx, AddRequest{Alias: "chatgpt", Kind: TypeCodexSubscription, Secret: doc})
	if err != nil {
		t.Fatal(err)
	}
	if v.Kind != TypeCodexSubscription || v.Credential != CredentialCodexLogin || v.AccountLabel != "alice@example.com (team plan)" ||
		v.IdentityStatus != IdentityUserDeclared || v.IdentitySource != IdentitySourceCodexToken || strings.Join(v.Agents, ",") != AgentCodex {
		t.Fatalf("view = %+v", v)
	}
	// The sandbox gets the file byte for byte.
	p, _ := s.ByAlias(ctx, "chatgpt")
	sec, err := s.secrets.Resolve(ctx, p.SecretRef, p.SecretGeneration)
	if err != nil || string(sec.Bytes()) != string(doc) {
		t.Fatalf("stored = %q %v", sec, err)
	}
	// The checks read the login, its expiry and the egress hosts.
	checks, err := s.Check(ctx, "chatgpt")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range checks {
		got[c.Check] = c.Status + " " + c.Detail
	}
	if !strings.HasPrefix(got["login"], "PASS alice@example.com (team plan), account acct-1") || !strings.HasPrefix(got["expiry"], "PASS") || !strings.Contains(got["expiry"], "refreshes it in the sandbox") || !strings.HasPrefix(got["egress"], "WARN") {
		t.Fatalf("checks = %v", got)
	}
	// An API key in the file is not a login.
	if _, err := s.Add(ctx, AddRequest{Alias: "key", Kind: TypeCodexSubscription, Secret: []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-x","last_refresh":"2026-11-16T15:02:18Z"}`)}); ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "openai-gateway") {
		t.Fatalf("api key: %v", err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "x", Kind: TypeCodexSubscription, Credential: CredentialLogin, Secret: doc}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a claude.ai form on a codex profile: %v", err)
	}
	// Import keeps the account and revokes the previous login.
	if _, _, err := s.Import(ctx, "chatgpt", codexDoc(t, "acct-2", "bob@example.com", "rt.1.OTHER", exp)); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("another account: %v", err)
	}
	v2, _, err := s.Import(ctx, "chatgpt", codexDoc(t, "acct-1", "alice@example.com", "rt.1.SECOND", exp))
	if err != nil || v2.SecretGeneration != 2 || strings.Join(rev.revoked, ",") != "rt.1.FIRST" || !strings.Contains(strings.Join(v2.Notes, "\n"), "revoked the previous login") {
		t.Fatalf("import = %+v %v (revoked %v)", v2, err, rev.revoked)
	}
	// Removal revokes the current login; a failed revoke is reported, not fatal.
	res, err := s.Remove(ctx, "chatgpt", true)
	if err != nil || !res.Revoked || strings.Join(rev.revoked, ",") != "rt.1.FIRST,rt.1.SECOND" {
		t.Fatalf("remove = %+v %v (revoked %v)", res, err, rev.revoked)
	}
	rev.fail = true
	if _, err := s.Add(ctx, AddRequest{Alias: "again", Kind: TypeCodexSubscription, Secret: doc}); err != nil {
		t.Fatal(err)
	}
	if res, err := s.Remove(ctx, "again", true); err != nil || res.Revoked || !strings.Contains(res.RevokeError, "issuer down") {
		t.Fatalf("remove with the issuer down = %+v %v", res, err)
	}
}

func TestCodexLoginExpiryWarnsADayAhead(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	if _, err := s.Add(ctx, AddRequest{Alias: "soon", Kind: TypeCodexSubscription, Secret: codexDoc(t, "acct-1", "a@example.com", "rt", s.now().Add(2*time.Hour))}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, AddRequest{Alias: "gone", Kind: TypeCodexSubscription, Secret: codexDoc(t, "acct-2", "b@example.com", "rt2", s.now().Add(-time.Hour))}); err != nil {
		t.Fatal(err)
	}
	for alias, want := range map[string]string{"soon": "WARN the stored access token ends", "gone": "WARN the stored access token ended"} {
		checks, err := s.Check(ctx, alias)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, c := range checks {
			if c.Check == "expiry" && strings.HasPrefix(c.Status+" "+c.Detail, want) {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: checks = %+v", alias, checks)
		}
	}
}
