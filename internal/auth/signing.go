package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/gitsign"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Commit signing key of a git-forge profile (ADR-0035 D1). smithd makes
// the key; the private half is a secret of its own next to the token, the
// public half is forge metadata. The CLI registers the public key on the
// forge account when the token in hand may (auth add, auth import) and
// records the registration here; smithd never calls a forge.

// SigningKey is the public side of a profile's commit signing key as
// inspect shows it and as sandboxes write it into allowed_signers.
type SigningKey struct {
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
	// Generation is the secret store generation of the private key.
	Generation int `json:"generation"`
	// KeyID and RegisteredAt record a registration made through the token;
	// both empty when the key is not known to be on the account.
	KeyID        string     `json:"key_id,omitempty"`
	RegisteredAt *time.Time `json:"registered_at,omitempty"`
}

// Registered reports whether smith registered the key on the account.
func (k *SigningKey) Registered() bool { return k != nil && k.KeyID != "" }

// signingRef is the secret store reference of a profile's private key.
func signingRef(p *store.AuthProfile) string { return p.SecretRef + "-signing" }

// makeSigningKey generates a key for the profile, stores the private half
// and sets the public half on the spec. A key already there is replaced.
func (s *Service) makeSigningKey(ctx context.Context, p *store.AuthProfile, spec *GitForgeSpec) error {
	k, err := gitsign.Generate(gitsign.Comment(p.Alias))
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, err.Error())
	}
	ref := signingRef(p)
	gen, err := s.secrets.Replace(ctx, ref, k.Private)
	if err != nil {
		gen, err = s.secrets.Import(ctx, ref, k.Private)
	}
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "secret store refused the signing key").WithCode(CodeSecretUnavailable)
	}
	spec.Signing = &SigningKey{PublicKey: k.Public, Fingerprint: k.Fingerprint, Generation: gen}
	return nil
}

// dropSigningKey removes the private key and clears the public half.
func (s *Service) dropSigningKey(ctx context.Context, p *store.AuthProfile, spec *GitForgeSpec) error {
	if err := s.secrets.Remove(ctx, signingRef(p)); err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return ops.Wrap(ops.CategoryBackend, err, "secret store could not remove the signing key")
	}
	spec.Signing = nil
	return nil
}

// SigningPrivateKey resolves the private key of a profile, for staging.
// nil without an error when the profile has no key.
func (s *Service) SigningPrivateKey(ctx context.Context, p *store.AuthProfile) ([]byte, error) {
	spec, err := s.GitForgeOf(ctx, p)
	if err != nil {
		return nil, err
	}
	if spec.Signing == nil {
		return nil, nil
	}
	secret, err := s.secrets.Resolve(ctx, signingRef(p), spec.Signing.Generation)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "signing key of git-forge profile "+p.Alias+" is not available").WithCode(CodeSecretUnavailable).
			WithRemediation("make a new one with `smith auth set " + p.Alias + " --no-signing` and then `--signing`")
	}
	return secret.Bytes(), nil
}

// gitForgeProfile loads a git-forge profile by alias.
func (s *Service) gitForgeProfile(ctx context.Context, alias, what string) (*store.AuthProfile, *GitForgeSpec, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, nil, err
	}
	if p.Type != TypeGitForge {
		return nil, nil, ops.Newf(ops.CategoryInvalidInput, "auth profile %s is a %s profile; %s belongs to git-forge profiles", alias, KindOf(p), what)
	}
	spec, err := s.GitForgeOf(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	return p, spec, nil
}

// SetSigning makes a signing key for a git-forge profile (on) or removes
// it (off) (ADR-0035 D1). The caller re-stages running sandboxes. The
// metadata revision stays: a key changes nothing the token may do.
func (s *Service) SetSigning(ctx context.Context, alias string, on bool) (*View, error) {
	p, spec, err := s.gitForgeProfile(ctx, alias, "a signing key")
	if err != nil {
		return nil, err
	}
	switch {
	case on && !gitforge.SigningSupported(spec.Forge):
		return nil, ops.Newf(ops.CategoryInvalidInput, "profile %s is on a %s forge, which has no documented signing key API or settings page", alias, spec.Forge).
			WithRemediation("commit signing is available for github and gitlab profiles")
	case on && spec.Signing != nil:
		return nil, ops.Newf(ops.CategoryConflict, "profile %s already has a signing key (%s)", alias, spec.Signing.Fingerprint).
			WithRemediation("remove it first with `smith auth set " + alias + " --no-signing` to make a new one")
	case !on && spec.Signing == nil:
		return nil, ops.Newf(ops.CategoryInvalidInput, "profile %s has no signing key", alias)
	case on:
		err = s.makeSigningKey(ctx, p, spec)
	default:
		err = s.dropSigningKey(ctx, p, spec)
	}
	if err != nil {
		return nil, err
	}
	if err := s.putGitForge(ctx, p.ID, spec); err != nil {
		return nil, err
	}
	p.UpdatedAt = s.now()
	if err := s.store.UpdateAuthProfile(ctx, p); err != nil {
		return nil, err
	}
	return s.view(ctx, p)
}

// SetSigningRegistered records that the CLI registered the profile's key
// on the forge account under keyID (ADR-0035 D2).
func (s *Service) SetSigningRegistered(ctx context.Context, alias, keyID string) (*View, error) {
	p, spec, err := s.gitForgeProfile(ctx, alias, "a signing key registration")
	if err != nil {
		return nil, err
	}
	if spec.Signing == nil {
		return nil, ops.Newf(ops.CategoryInvalidInput, "profile %s has no signing key to record a registration for", alias)
	}
	if keyID == "" || len(keyID) > 128 {
		return nil, ops.New(ops.CategoryInvalidInput, "a registration needs the forge's key id")
	}
	now := s.now()
	spec.Signing.KeyID, spec.Signing.RegisteredAt = keyID, &now
	// A registration through the token proves the token carries the
	// account permission, whatever the form was asked for.
	spec.Permissions = gitforge.WithSigningPermission(spec.Forge, spec.Permissions)
	if err := s.putGitForge(ctx, p.ID, spec); err != nil {
		return nil, err
	}
	p.UpdatedAt = now
	if err := s.store.UpdateAuthProfile(ctx, p); err != nil {
		return nil, err
	}
	return s.view(ctx, p)
}

// signingChecks adds the `auth check` rows of a profile's signing key
// (ADR-0035 D4). All local: whether the key exists, whether it was
// registered through the token, and whether an identity makes the
// signature verifiable on the forge.
func (s *Service) signingChecks(ctx context.Context, p *store.AuthProfile, spec *GitForgeSpec, add func(check, status, detail string)) {
	if !gitforge.SigningSupported(spec.Forge) {
		return
	}
	k := spec.Signing
	if k == nil {
		add("signing", "WARN", "no signing key: commits from sandboxes are not signed; make one with `smith auth set "+p.Alias+" --signing`")
		return
	}
	switch cur, err := s.secrets.Current(ctx, signingRef(p)); {
	case err != nil:
		add("signing", "FAIL", "signing key is not in the secret store ("+CodeSecretUnavailable+"); make a new one with `smith auth set "+p.Alias+" --no-signing` and then `--signing`")
	case cur != k.Generation:
		add("signing", "FAIL", fmt.Sprintf("signing key generation %d in the store does not match profile generation %d (%s)", cur, k.Generation, CodeSecretUnavailable))
	default:
		add("signing", "PASS", "SSH ed25519 "+k.Fingerprint)
	}
	if k.Registered() {
		add("signing-registered", "PASS", fmt.Sprintf("registered on %s as key %s on %s", spec.Host, k.KeyID, k.RegisteredAt.Format("2006-01-02")))
	} else {
		add("signing-registered", "WARN", "registration not recorded: if commits show as unverified, add the key at "+gitforge.SigningKeyURL(spec.Forge, spec.Host)+" (`smith auth signing-key "+p.Alias+"` prints it)")
	}
	if id := spec.GitIdentity(); id != nil {
		add("signing-identity", "PASS", "signatures verify for "+id.Email)
	} else {
		add("signing-identity", "WARN", "no git identity: signed commits show as unverified on the forge; set one with `smith auth set "+p.Alias+" --git-name NAME --git-email EMAIL`")
	}
}
