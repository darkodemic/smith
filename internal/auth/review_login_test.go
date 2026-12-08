package auth

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/claudeoauth"
)

// refusingStore is a secret store whose Replace fails while refuse is set.
type refusingStore struct {
	secrets.Store
	refuse bool
	writes int
}

func (r *refusingStore) Replace(ctx context.Context, ref string, value []byte) (int, error) {
	if r.refuse {
		return 0, errors.New("disk full")
	}
	r.writes++
	return r.Store.Replace(ctx, ref, value)
}

// Review finding G1: when Anthropic has answered a refresh and the secret
// store then refuses the write, the new tokens are the only working ones.
// They are kept, handed to the sandboxes and served to readers, the
// failure is recorded on the login without quarantining it, and the write
// is tried again at the next use without asking Anthropic again.
func TestARefreshedLoginSurvivesARefusedStoreWrite(t *testing.T) {
	ctx := context.Background()
	s, st := newService(t)
	f := newFakeAnthropic()
	s.Login = f
	rs := &refusingStore{Store: s.secrets}
	s.secrets = rs
	v, err := s.Add(ctx, AddRequest{Alias: "work", Kind: TypeClaudeSubscription, Credential: CredentialLogin, Secret: f.login(t, "access-1", "acc-1", "org-1")})
	if err != nil {
		t.Fatal(err)
	}
	var delivered []string
	s.LoginRefreshed = func(_ context.Context, id string, cred *claudeoauth.Credential, gen int) {
		delivered = append(delivered, fmt.Sprintf("%s g%d", cred.OAuth.AccessToken, gen))
	}
	rs.refuse = true
	s.now = func() time.Time { return time.Date(2026, 9, 6, 19, 50, 0, 0, time.UTC) }
	err = s.UseLogin(ctx, v.ID, LoginRefreshAhead, nil)
	if err == nil || f.refreshes != 1 {
		t.Fatalf("refused write: err %v, refreshes %d", err, f.refreshes)
	}
	// The sandboxes got the token that works, under the generation they
	// know; the login says what went wrong and is not quarantined.
	if len(delivered) != 1 || delivered[0] != "access-1-r g1" {
		t.Fatalf("delivered %v", delivered)
	}
	l, _ := st.GetClaudeLogin(ctx, v.ID)
	if LoginStateOf(l, s.now()) != LoginRefreshFailing || l.RefreshErrorCode != "" {
		t.Fatalf("login = %+v", l)
	}
	// Readers see the pending token, not the dead stored one.
	if tok, _, err := s.AccessToken(ctx, v.ID); err != nil || tok != "access-1-r" {
		t.Fatalf("access token = %q %v", tok, err)
	}
	// Still refused: the pending copy serves, Anthropic is not asked.
	var used string
	if err := s.UseLogin(ctx, v.ID, LoginRefreshAhead, func(c *claudeoauth.Credential, gen int) error { used = c.OAuth.AccessToken; return nil }); err != nil || used != "access-1-r" || f.refreshes != 1 {
		t.Fatalf("pending use: %v %q refreshes %d", err, used, f.refreshes)
	}
	// The store works again: the write lands as generation 2, the login
	// is clean, and the sandboxes hear of the generation.
	rs.refuse = false
	if err := s.UseLogin(ctx, v.ID, LoginRefreshAhead, func(c *claudeoauth.Credential, gen int) error {
		used = fmt.Sprintf("%s g%d", c.OAuth.AccessToken, gen)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if used != "access-1-r g2" || f.refreshes != 1 || rs.writes != 1 || delivered[len(delivered)-1] != "access-1-r g2" {
		t.Fatalf("after the store recovered: %q refreshes %d writes %d delivered %v", used, f.refreshes, rs.writes, delivered)
	}
	l, _ = st.GetClaudeLogin(ctx, v.ID)
	if LoginStateOf(l, s.now()) != LoginActive {
		t.Fatalf("login = %+v", l)
	}
	if s.pendingLogin(v.ID) != nil {
		t.Fatal("the pending copy must be dropped once stored")
	}
}
