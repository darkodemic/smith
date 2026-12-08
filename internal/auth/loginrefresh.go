package auth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// LoginRefreshAhead is how long before its access token ends smithd
// refreshes a login (ADR-0026 D3). The ADR asks for a quiet moment of the
// agents within the last hour; until the hooks that report one exist, the
// refresh comes at this fixed point and a turn that coincides with it fails
// once (spike S2).
const LoginRefreshAhead = 15 * time.Minute

// Login states, computed when read and never stored (ADR-0026 D5).
const (
	LoginActive = "active"
	// LoginQuarantined: Anthropic refused the refresh token (invalid_grant);
	// only a new login (`smith auth import`) helps.
	LoginQuarantined = "quarantined"
	// LoginEnded: the fixed end of the login has passed.
	LoginEnded = "ended"
	// LoginRefreshFailing: the last refresh failed for a reason that may
	// pass; smithd keeps trying.
	LoginRefreshFailing = "refresh-failing"
)

// LoginStateOf reads the state of a login at now.
func LoginStateOf(l *store.ClaudeLogin, now time.Time) string {
	switch {
	case l == nil:
		return ""
	case l.RefreshErrorCode == "invalid_grant":
		return LoginQuarantined
	case l.LoginExpiresAt != nil && !now.Before(*l.LoginExpiresAt):
		return LoginEnded
	case l.RefreshError != "":
		return LoginRefreshFailing
	}
	return LoginActive
}

// loginLock returns the lock of one profile's login: one refresh at a time,
// and no write of the credential into a sandbox while a refresh replaces it.
func (s *Service) loginLock(profileID string) *sync.Mutex {
	s.loginLocksMu.Lock()
	defer s.loginLocksMu.Unlock()
	if s.loginLocks == nil {
		s.loginLocks = map[string]*sync.Mutex{}
	}
	l, ok := s.loginLocks[profileID]
	if !ok {
		l = &sync.Mutex{}
		s.loginLocks[profileID] = l
	}
	return l
}

// currentLogin reads the newest generation of a login. A refresh writes the
// new generation before the profile row; when smithd stopped in between, or
// the row write failed, the row and the login metadata are brought up to
// the secret, which is the only working copy: the refresh revoked
// everything older (spike S3). adopted reports that case, so that the
// caller hands the token to the sandboxes, which may never have got it.
func (s *Service) currentLogin(ctx context.Context, p *store.AuthProfile) (cred *claudeoauth.Credential, gen int, err error) {
	cred, gen, _, err = s.adoptLogin(ctx, p)
	return cred, gen, err
}

func (s *Service) adoptLogin(ctx context.Context, p *store.AuthProfile) (*claudeoauth.Credential, int, bool, error) {
	gen, err := s.secrets.Current(ctx, p.SecretRef)
	if err != nil {
		return nil, 0, false, ops.Wrap(ops.CategoryPrecondition, err, "the login of profile "+p.Alias+" is not in the secret store").WithCode(CodeSecretUnavailable).
			WithRemediation("sign in again with `smith auth import " + p.Alias + "`")
	}
	sec, err := s.secrets.Resolve(ctx, p.SecretRef, gen)
	if err != nil {
		return nil, 0, false, ops.Wrap(ops.CategoryPrecondition, err, "the login of profile "+p.Alias+" cannot be read").WithCode(CodeSecretUnavailable)
	}
	cred, err := claudeoauth.Parse(sec.Bytes())
	if err != nil {
		return nil, 0, false, err
	}
	if gen == p.SecretGeneration {
		return cred, gen, false, nil
	}
	now := s.now()
	p.SecretGeneration, p.UpdatedAt = gen, now
	l, err := s.store.GetClaudeLogin(ctx, p.ID)
	if err != nil {
		if !store.ErrNotFound(err) {
			return nil, 0, false, err
		}
		if err := s.store.UpdateAuthProfile(ctx, p); err != nil {
			return nil, 0, false, err
		}
		return cred, gen, true, nil
	}
	s.loginRefreshed(l, cred, now)
	if err := s.store.UpdateLoginProfile(ctx, p, l); err != nil {
		return nil, 0, false, err
	}
	return cred, gen, true, nil
}

// loginRefreshed puts a refreshed credential's expiries into the login
// metadata and clears the last failure.
func (s *Service) loginRefreshed(l *store.ClaudeLogin, cred *claudeoauth.Credential, now time.Time) {
	l.AccessExpiresAt = cred.OAuth.AccessExpiry().UTC()
	if end := cred.OAuth.LoginExpiry(); !end.IsZero() {
		end = end.UTC()
		l.LoginExpiresAt = &end
	}
	l.RefreshedAt, l.RefreshError, l.RefreshErrorCode, l.RefreshErrorAt = &now, "", "", nil
}

// UseLogin runs fn with the current login of a profile, refreshed first
// when its access token ends within ahead. The profile's login lock is held
// while fn runs, so no refresh replaces the credential fn writes out. A
// refresh runs to its end even when the caller gives up: once Anthropic
// answers, the old tokens are gone and the new ones must be stored.
func (s *Service) UseLogin(ctx context.Context, profileID string, ahead time.Duration, fn func(cred *claudeoauth.Credential, gen int) error) error {
	l := s.loginLock(profileID)
	l.Lock()
	defer l.Unlock()
	p, err := s.store.GetAuthProfile(ctx, profileID)
	if err != nil {
		return err
	}
	if p.RemovedAt != nil || p.Credential != CredentialLogin {
		return ops.Newf(ops.CategoryPrecondition, "profile %s holds no claude.ai login", p.Alias)
	}
	cred, gen, adopted, err := s.adoptLogin(ctx, p)
	if err != nil {
		return err
	}
	if adopted {
		// A refresh stored the secret but not the rest; its delivery may
		// never have happened.
		s.handOn(ctx, p.ID, cred, gen)
	}
	if s.now().Add(ahead).After(cred.OAuth.AccessExpiry()) {
		if cred, gen, err = s.refreshLocked(ctx, p, cred); err != nil {
			return err
		}
	}
	if fn == nil {
		return nil
	}
	return fn(cred, gen)
}

// AccessToken returns the current access token of a login and when it ends,
// never refreshing it: a reader such as the usage poll must not be what
// makes smithd spend a refresh token.
func (s *Service) AccessToken(ctx context.Context, profileID string) (string, time.Time, error) {
	l := s.loginLock(profileID)
	l.Lock()
	defer l.Unlock()
	p, err := s.store.GetAuthProfile(ctx, profileID)
	if err != nil {
		return "", time.Time{}, err
	}
	if p.RemovedAt != nil || p.Credential != CredentialLogin {
		return "", time.Time{}, ops.Newf(ops.CategoryPrecondition, "profile %s holds no claude.ai login", p.Alias)
	}
	cred, gen, adopted, err := s.adoptLogin(ctx, p)
	if err != nil {
		return "", time.Time{}, err
	}
	if adopted {
		s.handOn(ctx, p.ID, cred, gen)
	}
	if pend := s.pendingLogin(p.ID); pend != nil {
		// The store refused the last refresh; the token it issued is the
		// one that works.
		return pend.OAuth.AccessToken, pend.OAuth.AccessExpiry(), nil
	}
	return cred.OAuth.AccessToken, cred.OAuth.AccessExpiry(), nil
}

// pendingLogin returns the refreshed credential the store refused to write,
// or nil.
func (s *Service) pendingLogin(profileID string) *claudeoauth.Credential {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.pending[profileID]
}

func (s *Service) setPendingLogin(profileID string, cred *claudeoauth.Credential) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if cred == nil {
		delete(s.pending, profileID)
		return
	}
	if s.pending == nil {
		s.pending = map[string]*claudeoauth.Credential{}
	}
	s.pending[profileID] = cred
}

// refreshLocked refreshes a login under its lock, stores the new
// generation, records the outcome and hands the new credential to
// LoginRefreshed, which delivers it to the sandboxes that run with it.
func (s *Service) refreshLocked(ctx context.Context, p *store.AuthProfile, cred *claudeoauth.Credential) (*claudeoauth.Credential, int, error) {
	l, err := s.store.GetClaudeLogin(ctx, p.ID)
	if err != nil {
		return nil, 0, err
	}
	switch LoginStateOf(l, s.now()) {
	case LoginQuarantined:
		return nil, 0, quarantineError(p.Alias, l.RefreshError)
	case LoginEnded:
		return nil, 0, ops.Newf(ops.CategoryPrecondition, "the login of profile %s ended on %s", p.Alias, l.LoginExpiresAt.Format("2006-01-02")).
			WithCode(CodeExpired).WithRemediation("sign in again with `smith auth import " + p.Alias + "`")
	}
	if pend := s.pendingLogin(p.ID); pend != nil {
		// Anthropic already answered an earlier refresh and the store
		// refused the result; the stored refresh token is spent, so asking
		// Anthropic again would only quarantine the login. The write is
		// tried again, and until it lands the agents run on the pending
		// copy.
		if next, gen, err := s.storeRefreshed(ctx, p, l, pend); err == nil {
			return next, gen, nil
		}
		return pend, p.SecretGeneration, nil
	}
	if s.Login == nil {
		return nil, 0, ops.New(ops.CategoryPrecondition, "this daemon cannot reach Anthropic, so it cannot refresh the login of profile "+p.Alias)
	}
	// Once Anthropic answers, the stored refresh token is spent; smithd
	// waits for this before it exits (WaitForRefreshes).
	s.refreshing.RLock()
	defer s.refreshing.RUnlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loginBudget)
	defer cancel()
	r, err := s.Login.Refresh(ctx, cred.OAuth)
	if err != nil {
		now := s.now()
		l.RefreshError, l.RefreshErrorAt, l.RefreshErrorCode = ops.Coerce(err).Message, &now, ""
		var te *claudeoauth.TokenError
		if errors.As(err, &te) {
			l.RefreshErrorCode = te.Code
		}
		if serr := s.store.PutClaudeLogin(ctx, l); serr != nil {
			return nil, 0, serr
		}
		if l.RefreshErrorCode == "invalid_grant" {
			return nil, 0, quarantineError(p.Alias, l.RefreshError)
		}
		return nil, 0, loginRefreshError(err)
	}
	next := *cred
	next.OAuth = r.OAuth
	stored, gen, err := s.storeRefreshed(ctx, p, l, &next)
	if err != nil {
		// Anthropic rotated the tokens; the previous refresh token is dead
		// and the new pair exists only here. It is kept for the next try
		// and handed to the sandboxes now, so that they keep working, and
		// the failure is on the login for `smith auth list` to show.
		s.setPendingLogin(p.ID, &next)
		now := s.now()
		l.RefreshError, l.RefreshErrorAt, l.RefreshErrorCode = ops.Coerce(err).Message, &now, ""
		_ = s.store.PutClaudeLogin(ctx, l)
		s.handOn(ctx, p.ID, &next, p.SecretGeneration)
		return nil, 0, err
	}
	return stored, gen, nil
}

// storeRefreshed writes a refreshed credential as the next generation of
// the profile's secret, records the refresh on the login and the profile,
// and hands the credential to the sandboxes. On a store failure nothing is
// recorded and the error says so; the caller keeps the credential.
func (s *Service) storeRefreshed(ctx context.Context, p *store.AuthProfile, l *store.ClaudeLogin, next *claudeoauth.Credential) (*claudeoauth.Credential, int, error) {
	secret, err := next.Marshal()
	if err != nil {
		return nil, 0, err
	}
	gen, err := s.secrets.Replace(ctx, p.SecretRef, secret)
	if errors.Is(err, secrets.ErrNotFound) {
		gen, err = s.secrets.Import(ctx, p.SecretRef, secret)
	}
	if err != nil {
		return nil, 0, ops.Wrap(ops.CategoryBackend, err, "secret store refused the refreshed login of "+p.Alias).WithCode(CodeSecretUnavailable)
	}
	s.setPendingLogin(p.ID, nil)
	now := s.now()
	p.SecretGeneration, p.UpdatedAt = gen, now
	s.loginRefreshed(l, next, now)
	rowErr := s.store.UpdateLoginProfile(ctx, p, l)
	// The sandboxes get the token whatever happened to the row: their old
	// token is revoked, and the secret holds the new one. A row that lags
	// is brought up to the secret on the next read.
	s.handOn(ctx, p.ID, next, gen)
	if rowErr != nil {
		return nil, 0, rowErr
	}
	return next, gen, nil
}

// handOn gives a new credential to LoginRefreshed, with a context of its
// own: the refresh may have used up most of the caller's budget.
func (s *Service) handOn(ctx context.Context, profileID string, cred *claudeoauth.Credential, gen int) {
	if s.LoginRefreshed == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loginBudget)
	defer cancel()
	s.LoginRefreshed(ctx, profileID, cred, gen)
}

// WaitForRefreshes waits until no refresh is between Anthropic's answer and
// the stored secret, at most for timeout, and keeps new ones from starting.
// smithd calls it before it exits: a refresh cut off there would leave a
// spent refresh token in the store.
func (s *Service) WaitForRefreshes(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		s.refreshing.Lock()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func quarantineError(alias, reason string) error {
	return ops.Newf(ops.CategoryPrecondition, "Anthropic no longer accepts the login of profile %s (%s); it is quarantined", alias, reason).
		WithCode(CodeExpired).WithRemediation("sign in again with `smith auth import " + alias + "`")
}

// revokeLogin ends a login chain at Anthropic. It is best effort: the
// caller reports a failure and goes on.
func (s *Service) revokeLogin(ctx context.Context, cred *claudeoauth.Credential) error {
	if s.Login == nil {
		return errors.New("this daemon cannot reach Anthropic")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.Login.Revoke(ctx, cred.OAuth.RefreshToken)
}

// RemoveResult says what removing a profile did beyond the local record.
type RemoveResult struct {
	// Revoked is set when a login chain was revoked at Anthropic.
	Revoked bool `json:"revoked,omitempty"`
	// RevokeError says why a login could not be revoked; the profile is
	// removed anyway.
	RevokeError string `json:"revoke_error,omitempty"`
}

// revokeOnRemove revokes the login of a profile that is being removed.
func (s *Service) revokeOnRemove(ctx context.Context, p *store.AuthProfile) *RemoveResult {
	res := &RemoveResult{}
	l := s.loginLock(p.ID)
	l.Lock()
	defer l.Unlock()
	cred, _, err := s.currentLogin(ctx, p)
	if err == nil {
		err = s.revokeLogin(ctx, cred)
	}
	if err != nil {
		res.RevokeError = fmt.Sprintf("the login could not be revoked at Anthropic: %s", ops.Coerce(err).Message)
		return res
	}
	res.Revoked = true
	return res
}
