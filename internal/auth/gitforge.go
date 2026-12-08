package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/gitsign"
	"github.com/darkodemic/smith/internal/network/egress"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// TypeGitForge is a forge token for git and gh inside the sandbox
// (ADR-0015 Decision 2). It has no route and no agent: the grant applies to
// the sandbox as a whole (AgentAny) and the credential is staged as a file
// the credential helper reads, never as an agent's environment.
const TypeGitForge = "git-forge"

// AgentAny is the agent value of a sandbox-wide grant (git-forge).
const AgentAny = store.GrantAgentAny

// GitForgeSpec is the forge-side metadata of a git-forge profile as the
// CLI sends it and as inspect shows it. The token is not part of it.
type GitForgeSpec struct {
	Host        string    `json:"host"`
	Forge       string    `json:"forge"`
	Owner       string    `json:"owner,omitempty"`
	Username    string    `json:"username"`
	Repos       []string  `json:"repos"`
	Permissions []string  `json:"permissions"`
	ExpiresAt   time.Time `json:"expires_at"`
	// GitName and GitEmail are the commit identity of the profile
	// (ADR-0021 D1): sandboxes give it to the repositories with a remote on
	// Host. Both empty when the profile has none.
	GitName  string `json:"git_name,omitempty"`
	GitEmail string `json:"git_email,omitempty"`
	// Signing is the profile's commit signing key (ADR-0035 D1), nil for
	// none. smithd sets it; a request never carries one.
	Signing *SigningKey `json:"signing,omitempty"`
}

// GitIdentity returns the profile's commit identity, or nil.
func (g *GitForgeSpec) GitIdentity() *gitident.Identity {
	if g == nil || g.GitName == "" || g.GitEmail == "" {
		return nil
	}
	return &gitident.Identity{Name: g.GitName, Email: g.GitEmail}
}

// gitForgePort is the port git over HTTPS uses; the allowlist must admit it.
const gitForgePort = 443

// validateGitForge normalizes and checks the spec: a bare host, a known
// forge, a username, well-formed repositories and permissions and an
// expiry in the future.
func (s *Service) validateGitForge(spec *GitForgeSpec) error {
	host, err := gitforge.NormalizeHost(spec.Host)
	if err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, err.Error()).WithRemediation("pass --host with the forge host name, for example github.com")
	}
	spec.Host = host
	if spec.Forge == "" {
		spec.Forge = gitforge.DeriveForge(host)
	}
	if !gitforge.ValidForge(spec.Forge) {
		return ops.Newf(ops.CategoryInvalidInput, "forge %q is not supported; use github, gitlab or generic", spec.Forge)
	}
	if spec.Username == "" {
		spec.Username = gitforge.DefaultUsername(spec.Forge)
	}
	if spec.Username == "" {
		return ops.New(ops.CategoryInvalidInput, "a generic forge needs --username: git sends it next to the token and no convention exists").WithCode(CodeProviderUnsupp)
	}
	if !gitforge.ValidUsername(spec.Username) {
		return ops.Newf(ops.CategoryInvalidInput, "username %q is not valid", spec.Username)
	}
	if spec.Owner != "" && !gitforge.ValidOwner(spec.Owner) {
		return ops.Newf(ops.CategoryInvalidInput, "owner %q is not a valid resource owner", spec.Owner)
	}
	repos, err := gitforge.ParseRepoStrings(spec.Repos)
	if err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, err.Error())
	}
	// The resource owner is derived from the repositories, never given by
	// the operator. A GitHub fine-grained token has exactly one; a GitLab
	// token is account-wide, so its repositories may span groups and the
	// owner is recorded only when it is unambiguous.
	if len(repos) > 0 {
		owner, err := gitforge.SingleOwner(repos)
		switch {
		case err != nil && spec.Forge == gitforge.ForgeGitHub:
			return ops.Wrap(ops.CategoryInvalidInput, err, err.Error())
		case err != nil:
			spec.Owner = ""
		case spec.Owner != "" && spec.Owner != owner:
			return ops.Newf(ops.CategoryInvalidInput, "owner %q does not match the repositories, which belong to %s", spec.Owner, owner)
		default:
			spec.Owner = owner
		}
	}
	spec.Repos = gitforge.RepoStrings(repos)
	if spec.Permissions == nil {
		spec.Permissions = []string{}
	}
	for _, p := range spec.Permissions {
		if !gitforge.ValidPermission(p) {
			return ops.Newf(ops.CategoryInvalidInput, "permission %q must be key=level", p)
		}
	}
	if spec.ExpiresAt.IsZero() {
		return ops.New(ops.CategoryInvalidInput, "a git-forge profile needs an expiry (--expires-in DAYS); tokens without one are refused")
	}
	now := s.now()
	if !spec.ExpiresAt.After(now) {
		return ops.Newf(ops.CategoryInvalidInput, "expiry %s is not in the future", spec.ExpiresAt.UTC().Format(time.RFC3339)).WithCode(CodeExpired)
	}
	if spec.ExpiresAt.After(now.Add(time.Duration(gitforge.MaxExpiryDays+1) * 24 * time.Hour)) {
		return ops.Newf(ops.CategoryInvalidInput, "expiry %s is more than %d days away", spec.ExpiresAt.UTC().Format(time.RFC3339), gitforge.MaxExpiryDays)
	}
	spec.ExpiresAt = spec.ExpiresAt.UTC().Truncate(time.Second)
	id, err := gitident.New(spec.GitName, spec.GitEmail)
	if err != nil {
		return err
	}
	spec.GitName, spec.GitEmail = "", ""
	if id != nil {
		spec.GitName, spec.GitEmail = id.Name, id.Email
	}
	return nil
}

// allowlistStatus reports whether host:port is reachable through the egress
// proxy: PASS when the allowlist admits it, FAIL when it does not, and WARN
// when there is no allowlist file to consult or when the operator's egress
// mode is public, where a sandbox created with `--egress public` reaches
// the host anyway. A missing file is an error only where the sandbox proxy
// is actually wired (egress.sandbox_proxy): a development daemon has
// neither the proxy nor the file, and the sandbox's egress is then
// unrestricted anyway. Git-forge hosts and gateway hosts share the row.
func (s *Service) allowlistStatus(host string, port int) (status, detail string, err error) {
	path := s.EgressAllowlist
	if path == "" {
		return "WARN", "no egress allowlist configured (egress.allowlist); the host cannot be checked", nil
	}
	al, lerr := egress.LoadAllowlist(path)
	switch {
	case lerr != nil && ops.CategoryOf(lerr) == ops.CategoryNotFound && !s.EgressProxyEnabled:
		return "WARN", fmt.Sprintf("egress allowlist %s does not exist and the sandbox proxy is off (development daemon); the host is not enforced", path), nil
	case lerr != nil:
		return "FAIL", lerr.Error(), lerr
	}
	if _, ok := al.Allows(host, port); !ok {
		remedy := fmt.Sprintf("add `- {host: %s, ports: [%d]}` to %s and restart smith-egress", host, port, path)
		if s.EgressMode == EgressModePublic {
			return "WARN", fmt.Sprintf("%s:%d is not on the egress allowlist %s; only a sandbox created with `--egress public` reaches it (%s)", host, port, path, remedy), nil
		}
		return "FAIL", fmt.Sprintf("%s:%d is not on the egress allowlist %s; a connection from the sandbox would fail at CONNECT and the error would look like a bad token", host, port, path),
			ops.Newf(ops.CategoryPolicy, "%s:%d is not on the egress allowlist", host, port).WithCode(CodeEndpointNotAppr).WithRemediation(remedy)
	}
	return "PASS", fmt.Sprintf("%s:%d is on the egress allowlist", host, port), nil
}

// GitForgeOf loads the forge metadata of a git-forge profile.
func (s *Service) GitForgeOf(ctx context.Context, p *store.AuthProfile) (*GitForgeSpec, error) {
	if p.Type != TypeGitForge {
		return nil, ops.Newf(ops.CategoryInvalidInput, "auth profile %s is a %s profile, not git-forge", p.Alias, KindOf(p))
	}
	g, err := s.store.GetGitForge(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	spec := &GitForgeSpec{Host: g.Host, Forge: g.Forge, Owner: g.Owner, Username: g.Username, Repos: g.Repos, Permissions: g.Permissions, ExpiresAt: g.ExpiresAt,
		GitName: g.GitName, GitEmail: g.GitEmail}
	if g.SigningPublicKey != "" {
		spec.Signing = &SigningKey{PublicKey: g.SigningPublicKey, Fingerprint: gitsign.Fingerprint(g.SigningPublicKey), Generation: g.SigningGeneration, KeyID: g.SigningKeyID}
		if !g.SigningRegisteredAt.IsZero() {
			at := g.SigningRegisteredAt
			spec.Signing.RegisteredAt = &at
		}
	}
	return spec, nil
}

// putGitForge stores the forge metadata of a profile, identity and signing
// key included.
func (s *Service) putGitForge(ctx context.Context, profileID string, spec *GitForgeSpec) error {
	g := &store.GitForge{ProfileID: profileID, Host: spec.Host, Forge: spec.Forge, Owner: spec.Owner, Username: spec.Username,
		Repos: spec.Repos, Permissions: spec.Permissions, ExpiresAt: spec.ExpiresAt, GitName: spec.GitName, GitEmail: spec.GitEmail}
	if k := spec.Signing; k != nil {
		g.SigningPublicKey, g.SigningGeneration, g.SigningKeyID = k.PublicKey, k.Generation, k.KeyID
		if k.RegisteredAt != nil {
			g.SigningRegisteredAt = *k.RegisteredAt
		}
	}
	return s.store.PutGitForge(ctx, g)
}

// IsGitForge reports whether a profile is a git-forge profile.
func IsGitForge(p *store.AuthProfile) bool { return p != nil && p.Type == TypeGitForge }

// gitForgeChecks adds the git-forge lines of `auth check`: days to expiry
// with a warning below ExpiryWarnDays and a failure once expired, and the
// host on the egress allowlist. There is no network call: the credential
// is not available to the CLI and the daemon has no route out.
func (s *Service) gitForgeChecks(ctx context.Context, p *store.AuthProfile, add func(check, status, detail string)) {
	spec, err := s.GitForgeOf(ctx, p)
	if err != nil {
		add("forge", "FAIL", "git-forge metadata missing: "+err.Error())
		return
	}
	scope := fmt.Sprintf("%d repositories", len(spec.Repos))
	if len(spec.Repos) == 0 {
		// Nothing was verified beyond authentication: the scope is what the
		// form granted, and GitHub's default there is all repositories.
		scope = "no repositories listed (scope as chosen on the form, by default all repositories of the account)"
	}
	add("forge", "PASS", fmt.Sprintf("%s on %s as %s, owner %s, %s", spec.Forge, spec.Host, spec.Username, orDash(spec.Owner), scope))
	left := spec.ExpiresAt.Sub(s.now())
	days := int(left.Hours() / 24)
	switch {
	case left <= 0:
		add("expiry", "FAIL", fmt.Sprintf("token expired on %s (%s); create a new one with `smith auth import %s`", spec.ExpiresAt.Format("2006-01-02"), CodeExpired, p.Alias))
	case days < gitforge.ExpiryWarnDays:
		add("expiry", "WARN", fmt.Sprintf("token expires in %d days, on %s; rotate with `smith auth import %s`", days, spec.ExpiresAt.Format("2006-01-02"), p.Alias))
	default:
		add("expiry", "PASS", fmt.Sprintf("token expires in %d days, on %s", days, spec.ExpiresAt.Format("2006-01-02")))
	}
	status, detail, _ := s.allowlistStatus(spec.Host, gitForgePort)
	add("egress", status, detail)
	if spec.Forge == gitforge.ForgeGitHub && !gitforge.HasPermission(spec.Permissions, gitforge.WorkflowsWrite) {
		add("workflows", "PASS", "token was requested without Workflows: a push that changes .github/workflows is refused by GitHub")
	}
	s.signingChecks(ctx, p, spec, add)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ExpiryFileMissing reports whether an allowlist load error is the missing
// file case (exported for tests of the development-daemon behaviour).
func ExpiryFileMissing(err error) bool {
	return err != nil && (errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "not readable"))
}

// SetGitForgeExpiry records the expiry of a rotated git-forge token. It
// bumps nothing else: the host, owner and repositories stay, so existing
// grants remain valid.
func (s *Service) SetGitForgeExpiry(ctx context.Context, alias string, expiresAt time.Time) (*View, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	spec, err := s.GitForgeOf(ctx, p)
	if err != nil {
		return nil, ops.Coerce(err).WithRemediation("--expires-in applies to git-forge profiles only")
	}
	spec.ExpiresAt = expiresAt
	if err := s.validateGitForge(spec); err != nil {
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

// SetGitIdentity sets or, with nil, clears the commit identity of a
// git-forge profile (ADR-0021 D2). The caller re-stages running sandboxes.
func (s *Service) SetGitIdentity(ctx context.Context, alias string, id *gitident.Identity) (*View, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	if p.Type != TypeGitForge {
		return nil, ops.Newf(ops.CategoryInvalidInput, "auth profile %s is a %s profile; a git identity belongs to git-forge profiles", alias, KindOf(p)).
			WithRemediation("set it on the git-forge profile the project's repositories push through (`smith auth list`)")
	}
	spec, err := s.GitForgeOf(ctx, p)
	if err != nil {
		return nil, err
	}
	spec.GitName, spec.GitEmail = "", ""
	if id != nil {
		if err := id.Validate(); err != nil {
			return nil, err
		}
		spec.GitName, spec.GitEmail = id.Name, id.Email
	}
	if err := s.putGitForge(ctx, p.ID, spec); err != nil {
		return nil, err
	}
	// The metadata revision stays: it makes grants stale and asks for a
	// new approval, while an identity changes nothing the token may do.
	p.UpdatedAt = s.now()
	if err := s.store.UpdateAuthProfile(ctx, p); err != nil {
		return nil, err
	}
	return s.view(ctx, p)
}
