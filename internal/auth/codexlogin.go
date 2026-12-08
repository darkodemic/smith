package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/codexauth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// A codex-subscription profile (ADR-0032 D2): a ChatGPT login of Codex,
// held as the login file Codex wrote and delivered into the sandbox as it
// is (D3). The agent refreshes it on its own in the sandbox; smithd keeps
// the original tokens, which stay valid until a revoke (D4, spike S5).
const (
	// TypeCodexSubscription is the profile type.
	TypeCodexSubscription = "codex-subscription"
	// CredentialCodexLogin is its one credential form: the file of
	// `codex login`, not a key and not a token smithd refreshes.
	CredentialCodexLogin = "codex-login"
	// IdentitySourceCodexToken marks an identity read from the claims of
	// the login's own tokens, which Smith does not verify against OpenAI.
	IdentitySourceCodexToken = "codex-token"
)

// CodexRevoker ends a Codex login at its issuer; smithd's implementation
// goes through smith-egress under its own token.
type CodexRevoker interface {
	Revoke(ctx context.Context, l *codexauth.Login) error
}

// codexAccessWarn is how close to the access token's expiry the check
// warns: the sandbox refreshes it five minutes before, but a profile whose
// token is about to end has not been used for ten days, and its refresh
// token may have ended too (its expiry is not visible).
const codexAccessWarn = 24 * time.Hour

// codexLabel names a login for the identity column: the e-mail and plan
// the tokens carry.
func codexLabel(l *codexauth.Login) string {
	who := l.Email
	if who == "" {
		who = "account " + l.AccountID
	}
	if l.Plan != "" {
		return who + " (" + l.Plan + " plan)"
	}
	return who
}

// identifyCodex records on the profile what the login's tokens say.
func identifyCodex(p *store.AuthProfile, l *codexauth.Login, now time.Time) {
	if p.AccountLabel == "" {
		p.AccountLabel = codexLabel(l)
	}
	p.IdentityStatus, p.IdentitySource = IdentityUserDeclared, IdentitySourceCodexToken
	p.IdentityAt = &now
}

// codexLoginOf reads and parses the profile's stored login.
func (s *Service) codexLoginOf(ctx context.Context, p *store.AuthProfile) (*codexauth.Login, error) {
	sec, err := s.secrets.Resolve(ctx, p.SecretRef, p.SecretGeneration)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "the Codex login of profile "+p.Alias+" is not in the secret store").WithCode(CodeSecretUnavailable)
	}
	return codexauth.Parse(sec.Bytes())
}

// importCodexLogin replaces the login of a codex-subscription profile with
// a new one of the same account and revokes the previous one, which no new
// launch uses any more; a sandbox that runs on the previous login loses it
// and needs a restart. The notes say how the revocation went.
func (s *Service) importCodexLogin(ctx context.Context, p *store.AuthProfile, raw []byte) ([]string, error) {
	next, err := codexauth.Parse(raw)
	if err != nil {
		return nil, err
	}
	previous, prevErr := s.codexLoginOf(ctx, p)
	if prevErr == nil && previous.AccountID != next.AccountID {
		return nil, ops.Newf(ops.CategoryConflict, "the new login belongs to account %s (%s), but profile %s holds account %s (%s)",
			next.AccountID, next.Email, p.Alias, previous.AccountID, previous.Email).
			WithRemediation("sign in with the profile's account, or add the other account as a profile of its own")
	}
	gen, err := s.secrets.Replace(ctx, p.SecretRef, next.Raw)
	if errors.Is(err, secrets.ErrNotFound) {
		gen, err = s.secrets.Import(ctx, p.SecretRef, next.Raw)
	}
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "secret store refused the login").WithCode(CodeSecretUnavailable)
	}
	now := s.now()
	p.SecretGeneration = gen
	p.AccountLabel = ""
	identifyCodex(p, next, now)
	p.UpdatedAt = now
	if err := s.store.UpdateAuthProfile(ctx, p); err != nil {
		return nil, err
	}
	notes := []string{"sandboxes that run on the previous login keep it until they restart; a restart delivers the new one"}
	if prevErr != nil || previous.RefreshToken() == next.RefreshToken() {
		return notes, nil
	}
	if err := s.revokeCodexLogin(ctx, previous); err != nil {
		return append(notes, "the previous login could not be revoked at "+previous.Issuer+": "+ops.Coerce(err).Message), nil
	}
	return append(notes, "revoked the previous login at "+previous.Issuer+"; a sandbox that still runs on it loses it"), nil
}

// revokeCodexLogin ends a login at its issuer, bounded like the Claude
// revoke.
func (s *Service) revokeCodexLogin(ctx context.Context, l *codexauth.Login) error {
	if s.Codex == nil {
		return errors.New("this daemon cannot reach the login's issuer")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.Codex.Revoke(ctx, l)
}

// revokeCodexOnRemove revokes the login of a codex-subscription profile that
// is being removed: the login dies in every sandbox that holds a copy and
// on the host it was taken from with --from-host.
func (s *Service) revokeCodexOnRemove(ctx context.Context, p *store.AuthProfile) *RemoveResult {
	res := &RemoveResult{}
	l, err := s.codexLoginOf(ctx, p)
	if err == nil {
		err = s.revokeCodexLogin(ctx, l)
	}
	if err != nil {
		res.RevokeError = "the Codex login could not be revoked at its issuer: " + ops.Coerce(err).Message
		return res
	}
	res.Revoked = true
	return res
}

// codexChecks adds the local checks of a codex-subscription profile: whose
// login it is, when its access token ends, and whether the egress admits
// the hosts a Codex sandbox needs.
func (s *Service) codexChecks(ctx context.Context, p *store.AuthProfile, add func(check, status, detail string)) {
	l, err := s.codexLoginOf(ctx, p)
	if err != nil {
		add("login", "FAIL", "the stored login does not parse: "+ops.Coerce(err).Message+"; sign in again with `smith auth import "+p.Alias+"`")
		return
	}
	add("login", "PASS", fmt.Sprintf("%s, account %s (%s); the identity is what the login's tokens declare, not verified with OpenAI", codexLabel(l), l.AccountID, l.Issuer))
	left := l.AccessExpiresAt.Sub(s.now())
	when := l.AccessExpiresAt.Local().Format("2006-01-02 15:04")
	switch {
	case left <= 0:
		add("expiry", "WARN", "the stored access token ended on "+when+"; a sandbox refreshes it at its first request if the refresh token still works, else sign in again with `smith auth import "+p.Alias+"`")
	case left < codexAccessWarn:
		add("expiry", "WARN", fmt.Sprintf("the stored access token ends on %s, in %s; a sandbox refreshes it on its own, but a login unused for ten days may have lost its refresh token (its expiry is not visible)", when, left.Round(time.Minute)))
	default:
		add("expiry", "PASS", "the stored access token is valid until "+when+"; Codex refreshes it in the sandbox (ADR-0032 D4), smithd keeps this copy")
	}
	var missing []string
	for _, host := range codexauth.Hosts {
		probe := host
		if strings.HasPrefix(host, "*.") {
			probe = "example" + host[1:]
		}
		status, _, err := s.allowlistStatus(probe, 443)
		if err != nil || status != "PASS" {
			missing = append(missing, host)
		}
	}
	if len(missing) > 0 {
		add("egress", "WARN", "the egress allowlist does not admit "+strings.Join(missing, ", ")+"; a Codex sandbox with this login reaches ChatGPT only with `--egress public` until they are added (ports [443])")
	} else {
		add("egress", "PASS", "the egress allowlist admits "+strings.Join(codexauth.Hosts, ", "))
	}
}
