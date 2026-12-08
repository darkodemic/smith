package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/store"
)

// countingAnthropic refreshes by numbering the tokens and counts the
// refreshes per refresh token.
type countingAnthropic struct{ refreshed []string }

func (*countingAnthropic) Profile(context.Context, string) (*claudeoauth.Profile, error) {
	return &claudeoauth.Profile{AccountUUID: "acc", OrganizationUUID: "org", Email: "a@example.com", OrganizationName: "Example"}, nil
}

func (*countingAnthropic) Revoke(context.Context, string) error { return nil }

func (c *countingAnthropic) Refresh(_ context.Context, old claudeoauth.OAuth) (*claudeoauth.Refreshed, error) {
	c.refreshed = append(c.refreshed, old.RefreshToken)
	next := old
	next.AccessToken, next.RefreshToken = old.AccessToken+"-r", old.RefreshToken+"-r"
	next.ExpiresAt = time.Now().Add(8 * time.Hour).UnixMilli()
	return &claudeoauth.Refreshed{OAuth: next}, nil
}

func TestRefreshDueLoginsRefreshesOnlyWhatIsDueAndWarnsOnceADay(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	svc := auth.New(st, secrets.NewMemory())
	fake := &countingAnthropic{}
	svc.Login = fake
	now := time.Now()
	add := func(alias, account string, accessLeft, loginLeft time.Duration) {
		c := claudeoauth.Credential{
			OAuth: claudeoauth.OAuth{AccessToken: alias, RefreshToken: "refresh-" + alias, ExpiresAt: now.Add(accessLeft).UnixMilli(),
				RefreshTokenExpiresAt: now.Add(loginLeft).UnixMilli(), Scopes: []string{"user:inference"}},
			Account: json.RawMessage(`{"accountUuid":"` + account + `","organizationUuid":"org"}`),
		}
		doc, _ := c.Marshal()
		// The fake profile answers one account for every token, so each
		// profile gets its own fake account through the login check.
		svc.Login = &oneProfile{countingAnthropic: fake, account: account}
		if _, err := svc.Add(ctx, auth.AddRequest{Alias: alias, Kind: auth.TypeClaudeSubscription, Credential: auth.CredentialLogin, Secret: doc}); err != nil {
			t.Fatal(err)
		}
	}
	add("due", "acc-due", 10*time.Minute, 20*24*time.Hour)
	add("fresh", "acc-fresh", 6*time.Hour, 20*24*time.Hour)
	add("ending", "acc-ending", 6*time.Hour, 3*24*time.Hour)
	add("dead", "acc-dead", -time.Hour, 20*24*time.Hour)
	svc.Login = fake
	// The dead one was refused by Anthropic: quarantined, never retried.
	p, _ := st.GetAuthProfileByAlias(ctx, "dead")
	l, _ := st.GetClaudeLogin(ctx, p.ID)
	l.RefreshErrorCode, l.RefreshError, l.RefreshErrorAt = "invalid_grant", "Refresh token not found or invalid", &now
	if err := st.PutClaudeLogin(ctx, l); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	d := &Daemon{store: st, auth: svc, logger: slog.New(slog.NewTextHandler(&logs, nil))}
	warned := map[string]string{}
	d.refreshDueLogins(ctx, now, warned)
	if len(fake.refreshed) != 1 || fake.refreshed[0] != "refresh-due" {
		t.Fatalf("refreshed = %v", fake.refreshed)
	}
	if strings.Count(logs.String(), "login ends soon") != 1 || !strings.Contains(logs.String(), "profile=ending") {
		t.Fatalf("logs:\n%s", logs.String())
	}
	// The refreshed token is now fresh; the same day brings no second
	// warning.
	d.refreshDueLogins(ctx, now.Add(time.Minute), warned)
	if len(fake.refreshed) != 1 || strings.Count(logs.String(), "login ends soon") != 1 {
		t.Fatalf("second pass: refreshed = %v\n%s", fake.refreshed, logs.String())
	}
	// The next calendar day, not 24 hours: on the night the clocks go back
	// (2026-10-25 in Europe) 24 hours land on the same local date, and the
	// once-a-day rule rightly stays quiet.
	d.refreshDueLogins(ctx, now.AddDate(0, 0, 1), warned)
	if strings.Count(logs.String(), "login ends soon") != 2 {
		t.Fatalf("next day:\n%s", logs.String())
	}
}

// oneProfile answers the profile check with one account, for adding
// profiles of several accounts.
type oneProfile struct {
	*countingAnthropic
	account string
}

func (o *oneProfile) Profile(context.Context, string) (*claudeoauth.Profile, error) {
	return &claudeoauth.Profile{AccountUUID: o.account, OrganizationUUID: "org", Email: o.account + "@example.com", OrganizationName: "Example"}, nil
}
