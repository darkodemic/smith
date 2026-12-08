package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Credential forms of a claude-subscription profile (ADR-0026 D1). The
// subscription is the billing relation; the form says what smithd holds.
const (
	// CredentialLogin is a full claude.ai login that smithd refreshes; the
	// sandbox gets only its access token and the account block.
	CredentialLogin = "login"
	// CredentialSetupToken is the long-lived token of `claude setup-token`,
	// delivered as CLAUDE_CODE_OAUTH_TOKEN.
	CredentialSetupToken = "setup-token"
)

// IdentitySourceAnthropic marks an identity read from Anthropic's profile
// endpoint with the login's own token.
const IdentitySourceAnthropic = "anthropic-profile"

// LoginVerifier talks to Anthropic for login profiles: it reads the
// account profile of an access token and refreshes a login. smithd's
// implementation goes through smith-egress under its own token.
type LoginVerifier interface {
	Profile(ctx context.Context, accessToken string) (*claudeoauth.Profile, error)
	Refresh(ctx context.Context, old claudeoauth.OAuth) (*claudeoauth.Refreshed, error)
	Revoke(ctx context.Context, refreshToken string) error
}

// credentialOf decides the credential form of a new subscription profile.
// An empty form is a setup-token: that is what clients before ADR-0026
// sent, and they never name a form.
func credentialOf(req AddRequest) (string, error) {
	switch req.Kind {
	case TypeClaudeSubscription:
		switch req.Credential {
		case "", CredentialSetupToken:
			if req.FromHost {
				return "", ops.New(ops.CategoryInvalidInput, "--from-host takes over a claude.ai login; a setup-token is pasted")
			}
			return CredentialSetupToken, nil
		case CredentialLogin:
			return CredentialLogin, nil
		}
		return "", ops.Newf(ops.CategoryInvalidInput, "credential form %q is not supported; use %s or %s", req.Credential, CredentialLogin, CredentialSetupToken)
	case TypeCodexSubscription:
		// The one form of a Codex login; --from-host reads the host's file
		// (the host keeps working, the login is shared).
		if req.Credential == "" || req.Credential == CredentialCodexLogin {
			return CredentialCodexLogin, nil
		}
		return "", ops.Newf(ops.CategoryInvalidInput, "credential form %q is not supported for a codex-subscription; it holds the login of `codex login` (%s)", req.Credential, CredentialCodexLogin)
	}
	if req.Credential != "" || req.FromHost {
		return "", ops.New(ops.CategoryInvalidInput, "a credential form and --from-host apply to --type claude-subscription and codex-subscription only")
	}
	return "", nil
}

// verifiedLogin is a login Anthropic has confirmed: the credential to
// store, the identity to record and the encoded secret.
type verifiedLogin struct {
	cred   *claudeoauth.Credential
	login  *store.ClaudeLogin
	secret []byte
	// source says how Anthropic confirmed the identity; empty when only
	// Claude Code's own account block names it.
	source string
	// tookOver is set once a takeover's refresh succeeded: the host's copy
	// of the login no longer works, so a later failure loses the login.
	tookOver bool
}

// Identity sources of a login. The token endpoint names the account in its
// answer too (spike S3), which is how a takeover of an expired host token
// is confirmed without a second call after the refresh.
const (
	identityFromProfile = IdentitySourceAnthropic
	identityFromToken   = "anthropic-token" //nolint:gosec // G101: a code or key name, not a credential
)

// loginBudget bounds smithd's calls to Anthropic for one add or import, so
// the daemon answers before the CLI gives up on the call (one minute of
// silence) and a takeover's locks are still held when the answer comes.
const loginBudget = 50 * time.Second

// accessMargin treats an access token this close to its expiry as expired.
const accessMargin = 2 * time.Minute

// verifyLogin parses a login and asks Anthropic whose it is; the account
// block Claude Code wrote must name the same account and organization. A
// login taken over from the host is refreshed, so that the chain moves to
// smithd (ADR-0026 D2). The refresh ends the host's copy, so it is the
// last call that may refuse the request: the profile check runs before it
// while the host's access token still works, and after it only the token
// endpoint's own answer is compared.
func (s *Service) verifyLogin(ctx context.Context, raw []byte, fromHost bool) (*verifiedLogin, error) {
	cred, err := claudeoauth.Parse(raw)
	if err != nil {
		return nil, err
	}
	if s.Login == nil {
		return nil, ops.New(ops.CategoryPrecondition, "this daemon cannot reach Anthropic, so it cannot hold a claude.ai login").
			WithRemediation("login profiles need smithd with the sandbox proxy (a host set up with `smith install`); add a token from `claude setup-token` with --credential setup-token instead")
	}
	declared, err := cred.AccountInfo()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, loginBudget)
	defer cancel()
	v := &verifiedLogin{cred: cred}
	id := store.ClaudeLogin{AccountUUID: declared.AccountUUID, OrganizationUUID: declared.OrganizationUUID, Email: declared.EmailAddress,
		OrganizationName: declared.OrganizationName, OrganizationType: declared.OrganizationType}
	if !fromHost || cred.OAuth.AccessExpiry().After(s.now().Add(accessMargin)) {
		prof, err := s.Login.Profile(ctx, cred.OAuth.AccessToken)
		if err != nil {
			return nil, err
		}
		if prof.AccountUUID != declared.AccountUUID || prof.OrganizationUUID != declared.OrganizationUUID {
			return nil, ops.Newf(ops.CategoryPrecondition, "Anthropic says the login belongs to %s in %s, but Claude Code's account block names another account or organization",
				prof.Email, prof.OrganizationName).WithRemediation("sign in again; the login files were mixed up")
		}
		id.Email, id.OrganizationName, id.OrganizationType = prof.Email, prof.OrganizationName, prof.OrganizationType
		v.source = identityFromProfile
	}
	if fromHost {
		r, err := s.Login.Refresh(ctx, cred.OAuth)
		if err != nil {
			return nil, loginRefreshError(err)
		}
		v.tookOver = true
		if (r.AccountUUID != "" && r.AccountUUID != declared.AccountUUID) || (r.OrganizationUUID != "" && r.OrganizationUUID != declared.OrganizationUUID) {
			return nil, ops.New(ops.CategoryPrecondition, "the refreshed login belongs to another account than the host's .claude.json names, so it cannot be stored; the host's login was already used up by the refresh").
				WithRemediation("sign in again on the host with `claude`, or add the profile with a fresh login (drop --from-host)")
		}
		cred.OAuth = r.OAuth
		if v.source == "" && r.AccountUUID != "" && r.OrganizationUUID != "" {
			if r.Email != "" {
				id.Email = r.Email
			}
			if r.OrganizationName != "" {
				id.OrganizationName = r.OrganizationName
			}
			v.source = identityFromToken
		}
	}
	if v.secret, err = cred.Marshal(); err != nil {
		return nil, err
	}
	id.SubscriptionType, id.RateLimitTier = cred.OAuth.SubscriptionType, cred.OAuth.RateLimitTier
	id.AccessExpiresAt, id.VerifiedAt = cred.OAuth.AccessExpiry().UTC(), s.now()
	if end := cred.OAuth.LoginExpiry(); !end.IsZero() {
		end = end.UTC()
		id.LoginExpiresAt = &end
	}
	v.login = &id
	return v, nil
}

// identify records on the profile how its identity is known.
func (v *verifiedLogin) identify(p *store.AuthProfile, now time.Time) {
	p.IdentityAt = &now
	if v.source == "" {
		p.IdentityStatus, p.IdentitySource = IdentityUserDeclared, "claude-code"
		return
	}
	p.IdentityStatus, p.IdentitySource = IdentityVerified, v.source
}

// lostTakeover explains a failure that came after a takeover's refresh.
func (v *verifiedLogin) lostTakeover(err error) error {
	if v == nil || !v.tookOver {
		return err
	}
	return ops.Wrap(ops.CategoryOf(err), err, "the profile could not be stored after the host's login was refreshed, so that login is gone").
		WithRemediation("sign in again on the host with `claude`, or add the profile with a fresh login (drop --from-host)")
}

// loginRefreshError says what a refused takeover means for the operator.
func loginRefreshError(err error) error {
	var te *claudeoauth.TokenError
	if errors.As(err, &te) {
		switch {
		case te.InvalidGrant():
			return ops.Wrap(ops.CategoryPrecondition, err, "Anthropic no longer accepts the host login's refresh token: Claude Code on the host refreshed it in the meantime, or the login has ended").
				WithRemediation("run the command again, or add the profile with a fresh login (drop --from-host)")
		case te.InvalidClient():
			return ops.Wrap(ops.CategoryBackend, err, "Anthropic refuses Claude Code's OAuth client; login profiles cannot be refreshed now").
				WithRemediation("add a token from `claude setup-token` with --credential setup-token instead")
		}
	}
	return err
}

// declaredLogin reads the account and organization Claude Code's files name
// for a login, without asking Anthropic.
func declaredLogin(raw []byte) (*store.ClaudeLogin, error) {
	cred, err := claudeoauth.Parse(raw)
	if err != nil {
		return nil, err
	}
	a, err := cred.AccountInfo()
	if err != nil {
		return nil, err
	}
	return &store.ClaudeLogin{AccountUUID: a.AccountUUID, OrganizationUUID: a.OrganizationUUID, Email: a.EmailAddress, OrganizationName: a.OrganizationName}, nil
}

// refuseDuplicateLogin keeps one live profile per account and organization:
// two chains of one account share its limits, and rotation would count the
// account twice.
func (s *Service) refuseDuplicateLogin(ctx context.Context, l *store.ClaudeLogin, except string) error {
	live, err := s.store.LiveClaudeLoginsFor(ctx, l.AccountUUID, l.OrganizationUUID)
	if err != nil {
		return err
	}
	for _, p := range live {
		if p.ID != except {
			return ops.Newf(ops.CategoryConflict, "profile %s already holds a login of %s in %s", p.Alias, l.Email, l.OrganizationName).
				WithRemediation("sign in again into that profile with `smith auth import " + p.Alias + "`, or remove it first")
		}
	}
	return nil
}

// importLogin replaces the login of a login profile with a new one of the
// same account and organization, hands it to the running sandboxes and then
// revokes the previous chain, which nothing uses any more. The notes say
// how the revocation went.
func (s *Service) importLogin(ctx context.Context, p *store.AuthProfile, raw []byte) ([]string, error) {
	v, err := s.verifyLogin(ctx, raw, false)
	if err != nil {
		return nil, err
	}
	pl := s.loginLock(p.ID)
	pl.Lock()
	defer pl.Unlock()
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	previous, _, prevErr := s.currentLogin(ctx, p)
	cur, err := s.store.GetClaudeLogin(ctx, p.ID)
	switch {
	case err == nil:
		if v.login.AccountUUID != cur.AccountUUID || v.login.OrganizationUUID != cur.OrganizationUUID {
			return nil, ops.Newf(ops.CategoryConflict, "the new login belongs to %s in %s, but profile %s holds %s in %s",
				v.login.Email, v.login.OrganizationName, p.Alias, cur.Email, cur.OrganizationName).
				WithRemediation("sign in with the profile's account, or add the other account as a profile of its own")
		}
	case store.ErrNotFound(err):
		// The metadata was lost; the new login restores it, unless another
		// profile already holds that account.
		if err := s.refuseDuplicateLogin(ctx, v.login, p.ID); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	gen, err := s.secrets.Replace(ctx, p.SecretRef, v.secret)
	if errors.Is(err, secrets.ErrNotFound) {
		gen, err = s.secrets.Import(ctx, p.SecretRef, v.secret)
	}
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "secret store refused the login").WithCode(CodeSecretUnavailable)
	}
	now := s.now()
	p.SecretGeneration = gen
	v.identify(p, now)
	p.UpdatedAt = now
	v.login.ProfileID = p.ID
	if err := s.store.UpdateLoginProfile(ctx, p, v.login); err != nil {
		return nil, err
	}
	s.handOn(ctx, p.ID, v.cred, gen)
	// A document that carries the same chain as before (a backup, a
	// script) must not revoke the login it just stored.
	if prevErr != nil || previous.OAuth.RefreshToken == v.cred.OAuth.RefreshToken {
		return nil, nil
	}
	if err := s.revokeLogin(ctx, previous); err != nil {
		return []string{"the previous login could not be revoked at Anthropic: " + ops.Coerce(err).Message}, nil
	}
	return []string{"revoked the previous login at Anthropic"}, nil
}

// storeNewLogin writes the secret and then the profile with its login
// metadata in one transaction. The duplicate check runs again here, under
// loginMu: the first one ran before the calls to Anthropic, without it.
func (s *Service) storeNewLogin(ctx context.Context, p *store.AuthProfile, v *verifiedLogin) error {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	if err := s.refuseDuplicateLogin(ctx, v.login, ""); err != nil {
		return err
	}
	gen, err := s.secrets.Import(ctx, p.SecretRef, v.secret)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "secret store refused the login").WithCode(CodeSecretUnavailable)
	}
	p.SecretGeneration = gen
	v.login.ProfileID = p.ID
	if err := s.store.CreateLoginProfile(ctx, p, v.login); err != nil {
		_ = s.secrets.Remove(ctx, p.SecretRef)
		return err
	}
	return nil
}

// loginWarnDays is how long before the end of a login Smith starts to warn
// (ADR-0026 D3).
const loginWarnDays = 7

// loginChecks adds the local checks of a login profile: when the login
// ends and whom Anthropic said it belongs to.
func (s *Service) loginChecks(ctx context.Context, p *store.AuthProfile, add func(check, status, detail string)) {
	l, err := s.store.GetClaudeLogin(ctx, p.ID)
	if err != nil {
		add("login", "FAIL", "login metadata missing; sign in again with `smith auth import "+p.Alias+"`")
		return
	}
	add("login", "PASS", fmt.Sprintf("%s in %s (%s plan)", l.Email, l.OrganizationName, orDash(l.SubscriptionType)))
	switch LoginStateOf(l, s.now()) {
	case LoginQuarantined:
		add("refresh", "FAIL", "Anthropic refused the refresh token ("+l.RefreshError+"); the login is quarantined, sign in again with `smith auth import "+p.Alias+"`")
	case LoginRefreshFailing:
		add("refresh", "WARN", "the last refresh failed ("+l.RefreshError+"); smithd keeps trying")
	default:
		if l.RefreshedAt != nil {
			add("refresh", "PASS", "smithd refreshed the login at "+l.RefreshedAt.Local().Format("2006-01-02 15:04")+"; the access token is valid until "+l.AccessExpiresAt.Local().Format("2006-01-02 15:04"))
		} else {
			add("refresh", "PASS", "the access token is valid until "+l.AccessExpiresAt.Local().Format("2006-01-02 15:04")+"; smithd refreshes it before then")
		}
	}
	if l.LoginExpiresAt == nil {
		add("expiry", "WARN", "the login's end is unknown; Claude Code did not record it")
		return
	}
	left := l.LoginExpiresAt.Sub(s.now())
	day := l.LoginExpiresAt.Format("2006-01-02")
	switch {
	case left <= 0:
		add("expiry", "FAIL", "the login ended on "+day+"; sign in again with `smith auth import "+p.Alias+"` ("+CodeExpired+")")
	case left < loginWarnDays*24*time.Hour:
		add("expiry", "WARN", fmt.Sprintf("the login ends on %s, in %d days; sign in again with `smith auth import %s`", day, int(left.Hours()/24), p.Alias))
	default:
		add("expiry", "PASS", "the login ends on "+day+"; a refresh does not move that date")
	}
}
