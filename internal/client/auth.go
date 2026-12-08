package client

import (
	"context"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
)

// Profile kinds a front end can register with a credential it was handed
// (auth.TypeClaudeSubscription, auth.KindAnthropicGateway,
// auth.KindOpenAIGateway; the client does not link internal/auth, and a
// test holds these equal). The other kinds need a flow of their own: a
// browser login, which no front end but the CLI has, and a forge token
// with its verification (forge.go).
const (
	KindClaudeSubscription = "claude-subscription"
	KindAnthropicGateway   = "anthropic-gateway"
	KindOpenAIGateway      = "openai-gateway"
	// credentialSetupToken says that the secret of a claude-subscription
	// profile is a setup token (auth.CredentialSetupToken).
	credentialSetupToken = "setup-token"
	// CredentialLogin and CredentialCodexLogin are the credentials of a
	// profile that was signed in to through a browser (auth.CredentialLogin,
	// auth.CredentialCodexLogin): a login document, not a secret a person
	// can paste. Such a profile gets a new credential by signing in again.
	CredentialLogin      = "login"
	CredentialCodexLogin = "codex-login"
	// TypeGitForge is the type of a git-forge profile (auth.TypeGitForge).
	// Its grant applies to a sandbox as a whole, under the agent GrantAny
	// (auth.AgentAny), and the daemon stages its token into the running
	// sandboxes of the project at once.
	TypeGitForge = "git-forge"
	// TypeAPIKey is the type of a gateway profile (auth.TypeAPIKey): a key
	// sent through routes, one per protocol.
	TypeAPIKey = "api-key"
	GrantAny   = "*"
	// UpstreamBedrock is the declared upstream of a gateway for which the
	// experimental betas of Claude Code are turned off unless the person
	// says otherwise (auth.UpstreamBedrock): Bedrock refuses the beta
	// fields a gateway does not bridge.
	UpstreamBedrock = "aws-bedrock"
)

// GatewayRoles lists the roles the model map of a gateway profile must
// fill: Claude Code resolves four roles, Codex starts one model. It is
// empty for a kind that is not a gateway (auth.RequiredRolesFor).
func GatewayRoles(kind string) []string {
	switch kind {
	case KindAnthropicGateway:
		return []string{"primary", "opus", "sonnet", "haiku"}
	case KindOpenAIGateway:
		return []string{"primary"}
	}
	return nil
}

// AuthProfile is an auth profile as the daemon describes it (auth.View):
// metadata only. The credential of a profile goes to the daemon once and
// never comes back, so this type has nowhere to put one.
type AuthProfile struct {
	ID           string `json:"id"`
	Alias        string `json:"alias"`
	Kind         string `json:"kind"`
	Type         string `json:"type"`
	Credential   string `json:"credential,omitempty"`
	AccountLabel string `json:"account_label,omitempty"`
	// IdentityStatus says whether the account behind the profile was
	// verified, and how.
	IdentityStatus string `json:"identity_status"`
	Enabled        bool   `json:"enabled"`
	// SecretAvailable is false when the profile exists and its credential
	// cannot be read, for example after a restore without the secret store.
	SecretAvailable bool         `json:"secret_available"`
	Routes          []*AuthRoute `json:"routes,omitempty"`
	Agents          []string     `json:"agents,omitempty"`
	BoundSandboxes  int          `json:"bound_sandboxes"`
	// MetadataRevision moves when what a grant of the profile approved
	// changes (a route); a grant change can expect it (GrantExpect).
	MetadataRevision int           `json:"metadata_revision"`
	Grants           int           `json:"grants"`
	Default          []string      `json:"default_for,omitempty"`
	CreatedAt        time.Time     `json:"created_at"`
	UpdatedAt        time.Time     `json:"updated_at"`
	Login            *ProfileLogin `json:"login,omitempty"`
	LoginState       string        `json:"login_state,omitempty"`
	Rotation         *bool         `json:"rotation,omitempty"`
	Notes            []string      `json:"notes,omitempty"`
	// GitForge describes the token of a git-forge profile; nil for every
	// other kind.
	GitForge *ForgeProfile `json:"git_forge,omitempty"`
}

// ForgeProfile is the forge-side metadata of a git-forge profile
// (auth.GitForgeSpec): where the token works and what it was asked for.
// The token is not part of it.
type ForgeProfile struct {
	Host        string    `json:"host"`
	Forge       string    `json:"forge"`
	Owner       string    `json:"owner,omitempty"`
	Username    string    `json:"username"`
	Repos       []string  `json:"repos"`
	Permissions []string  `json:"permissions"`
	ExpiresAt   time.Time `json:"expires_at"`
	// GitName and GitEmail are the identity the sandbox's commits carry in
	// repositories on Host; both empty for none.
	GitName  string           `json:"git_name,omitempty"`
	GitEmail string           `json:"git_email,omitempty"`
	Signing  *ForgeSigningKey `json:"signing,omitempty"`
}

// ForgeSigningKey is the public side of a profile's commit signing key
// (auth.SigningKey). KeyID and RegisteredAt are set when Smith registered
// the key on the forge account.
type ForgeSigningKey struct {
	PublicKey    string     `json:"public_key"`
	Fingerprint  string     `json:"fingerprint"`
	KeyID        string     `json:"key_id,omitempty"`
	RegisteredAt *time.Time `json:"registered_at,omitempty"`
}

// AuthRoute is one route of a gateway profile (store.Route).
type AuthRoute struct {
	Protocol         string            `json:"protocol"`
	BaseURL          string            `json:"base_url"`
	UpstreamDeclared string            `json:"upstream_declared,omitempty"`
	Models           map[string]string `json:"models,omitempty"`
	// DisableExperimentalBetas says that a launch through the route sends
	// none of the experimental beta fields of Claude Code.
	DisableExperimentalBetas bool `json:"disable_experimental_betas,omitempty"`
}

// ProfileLogin describes the claude.ai login behind a subscription profile
// (store.ClaudeLogin): who it is and whether it still refreshes. It holds
// no token.
type ProfileLogin struct {
	Email            string     `json:"email,omitempty"`
	OrganizationName string     `json:"organization_name,omitempty"`
	SubscriptionType string     `json:"subscription_type,omitempty"`
	LoginExpiresAt   *time.Time `json:"login_expires_at,omitempty"`
	RefreshError     string     `json:"refresh_error,omitempty"`
}

// ListProfiles returns the auth profiles.
func ListProfiles(ctx context.Context, s *Session) ([]AuthProfile, error) {
	var out []AuthProfile
	if err := ListProfilesInto(ctx, s, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListProfilesInto decodes the auth profiles into out, a pointer to a
// slice of the caller's type.
func ListProfilesInto(ctx context.Context, s *Session, out any) error {
	return s.Call(ctx, controlapi.MethodAuthList, nil, out, nil, readTimeout)
}

// DefaultProfiles returns the global default profile of each agent, by
// agent name.
func DefaultProfiles(ctx context.Context, s *Session) (map[string]string, error) {
	var out map[string]string
	err := s.Call(ctx, controlapi.MethodAuthDefaultList, nil, &out, nil, readTimeout)
	return out, err
}

// NewProfile is a profile to register with a credential the person was
// handed: a setup token of a Claude subscription, or the key of a gateway.
type NewProfile struct {
	Alias string
	// Kind is KindClaudeSubscription, KindAnthropicGateway or
	// KindOpenAIGateway.
	Kind         string
	AccountLabel string
	// BaseURL and Models describe a gateway; Models maps each role of
	// GatewayRoles(Kind) to a model of the gateway.
	BaseURL string
	Models  map[string]string
	// Upstream is what the gateway's administrator says is behind it
	// (UpstreamBedrock), empty when nothing is declared.
	// DisableExperimentalBetas makes every launch of Claude Code through
	// the route send none of its beta fields; BetasOffByDefault says when a
	// front end should propose that.
	Upstream                 string
	DisableExperimentalBetas bool
	// Secret is the credential. It is sent to the daemon and not kept.
	Secret string
	// SetDefault makes the profile the global default of its agent even
	// when the agent already has one.
	SetDefault bool
}

// AddProfile registers a profile and stores its credential. The result is
// the profile's metadata; the credential is not in it.
func AddProfile(ctx context.Context, s *Session, p NewProfile) (*AuthProfile, error) {
	params := controlapi.AuthAddParams{Alias: p.Alias, Kind: p.Kind, AccountLabel: p.AccountLabel, BaseURL: p.BaseURL,
		Models: p.Models, Secret: p.Secret, SetDefault: p.SetDefault, Upstream: p.Upstream, DisableExperimentalBetas: p.DisableExperimentalBetas}
	if p.Kind == KindClaudeSubscription {
		params.Credential = credentialSetupToken
	}
	var out AuthProfile
	if err := AddProfileInto(ctx, s, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AddProfileInto registers a profile from the full parameters of the
// control method and decodes its metadata into out.
func AddProfileInto(ctx context.Context, s *Session, params controlapi.AuthAddParams, out any) error {
	return s.Call(ctx, controlapi.MethodAuthAdd, params, out, nil, readTimeout)
}

// GatewayModels asks a gateway which models a key may use, before the
// profile exists, so that a front end can offer them for the roles. The key
// is sent to the daemon, which asks the gateway.
func GatewayModels(ctx context.Context, s *Session, baseURL, secret string) ([]string, error) {
	var out controlapi.AuthGatewayModelsResult
	err := s.Call(ctx, controlapi.MethodAuthGatewayModels, controlapi.AuthGatewayModelsParams{BaseURL: baseURL, Secret: secret}, &out, nil, readTimeout)
	return out.Models, err
}

// SetProfileEnabled enables or disables a profile. A disabled profile
// starts no new agent; running ones keep theirs.
func SetProfileEnabled(ctx context.Context, s *Session, alias string, enabled bool) error {
	method := controlapi.MethodAuthDisable
	if enabled {
		method = controlapi.MethodAuthEnable
	}
	return s.Call(ctx, method, controlapi.AuthAliasParams{Alias: alias}, nil, nil, readTimeout)
}

// RemoveProfile removes a profile and its credential. The daemon refuses
// while sandboxes are bound to it unless force is set.
func RemoveProfile(ctx context.Context, s *Session, alias string, force bool) error {
	return s.Call(ctx, controlapi.MethodAuthRemove, controlapi.AuthAliasParams{Alias: alias, Force: force}, nil, nil, readTimeout)
}

// SetDefaultProfile makes a profile the global default of an agent; an
// empty alias clears the default.
func SetDefaultProfile(ctx context.Context, s *Session, agent, alias string) error {
	if alias == "" {
		return s.Call(ctx, controlapi.MethodAuthDefaultClear, controlapi.AuthDefaultParams{Agent: agent}, nil, nil, readTimeout)
	}
	return s.Call(ctx, controlapi.MethodAuthDefaultSet, controlapi.AuthDefaultParams{Agent: agent, Alias: alias}, nil, nil, readTimeout)
}
