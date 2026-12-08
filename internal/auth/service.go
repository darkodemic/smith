package auth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/codexauth"
	"github.com/darkodemic/smith/internal/gitforge"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Profile types as stored (ADR-0011) and the CLI/YAML projection.
const (
	// TypeClaudeSubscription is a Claude subscription: a claude.ai login
	// smithd refreshes, or a token from `claude setup-token` delivered as
	// CLAUDE_CODE_OAUTH_TOKEN (ADR-0026 D1); it has no route.
	TypeClaudeSubscription = "claude-subscription"
	// TypeAPIKey is a bearer credential for a Route; the specification calls
	// the Anthropic Messages flavour `anthropic-gateway`.
	TypeAPIKey = "api-key"
	// KindAnthropicGateway is the projection users see for TypeAPIKey plus a
	// route with ProtocolAnthropicMessages.
	KindAnthropicGateway = "anthropic-gateway"
	// KindOpenAIGateway is the projection for TypeAPIKey plus a route with
	// ProtocolOpenAIResponses: the OpenAI API itself or a gateway that
	// speaks its Responses API, which Codex talks (ADR-0032 D1).
	KindOpenAIGateway = "openai-gateway"
	// KindGateway is the projection of a TypeAPIKey profile with routes for
	// several protocols, and the type `auth add` takes with --protocol.
	KindGateway = "gateway"
	// ProtocolAnthropicMessages is the route protocol Claude Code speaks.
	ProtocolAnthropicMessages = "anthropic-messages"
	// ProtocolOpenAIResponses is the route protocol Codex speaks (ADR-0032).
	ProtocolOpenAIResponses = "openai-responses"
)

// Identity statuses of the declared account label.
const (
	IdentityUserDeclared = "user-declared"
	IdentityVerified     = "verified"
	IdentityUnknown      = "unknown"
)

// Model roles a gateway route must map for Claude Code.
var RequiredModelRoles = []string{"primary", "opus", "sonnet", "haiku"}

var aliasRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

// ValidAlias reports whether s is an acceptable profile alias.
func ValidAlias(s string) bool { return aliasRE.MatchString(s) }

// Service manages profiles, routes and defaults. Secret bytes pass through
// Add, Import and Resolve only.
type Service struct {
	store   *store.Store
	secrets secrets.Store
	now     func() time.Time
	newID   func() string
	// AllowInsecureGateway permits http:// gateway URLs on loopback for
	// isolated test fixtures. Production never sets it.
	AllowInsecureGateway bool
	// EgressAllowlist is the path of the egress allowlist a git-forge host
	// is checked against at `auth add` and `auth check` (ADR-0015); empty
	// skips the check with a warning.
	EgressAllowlist string
	// EgressProxyEnabled says whether the sandbox proxy is wired
	// (egress.sandbox_proxy). Without it a missing allowlist file is a
	// development daemon, not a policy failure.
	EgressProxyEnabled bool
	// EgressMode is the operator's egress ceiling (egress.mode). In
	// EgressModePublic a sandbox created with `--egress public` reaches any
	// public host, so a host missing from the allowlist is a warning at
	// `auth add` and `auth check`, not a refusal.
	EgressMode string
	// StartModels are the models each agent starts with when a sandbox
	// names none (sandbox_defaults.agent_model); `auth check` compares them
	// with a gateway's model map (T-0024).
	StartModels map[string]string
	// Gateway reaches a gateway route for `auth check --probe` and the
	// model pick of `auth add` (T-0027); nil in a daemon without
	// smith-egress, which then refuses the probe.
	Gateway GatewayProber
	// Login reaches Anthropic for login profiles (ADR-0026 D2); nil in a
	// daemon without smith-egress, which then refuses them.
	Login LoginVerifier
	// Codex revokes Codex logins at their issuer (ADR-0032 D5); nil in a
	// daemon without egress, where a removal is local.
	Codex CodexRevoker
	// LoginRefreshed is called after every refresh or new login of a login
	// profile, under that profile's login lock, so that the sandboxes that
	// run with it get the new access token at once: a refresh revokes the
	// previous one (ADR-0026 D4). smithd wires it to the sandbox service.
	LoginRefreshed func(ctx context.Context, profileID string, cred *claudeoauth.Credential, gen int)
	// loginMu makes the duplicate check and the write of a login one step,
	// so two logins of one account cannot both be stored. Calls to
	// Anthropic stay outside it.
	loginMu sync.Mutex
	// loginLocks holds one lock per login profile (loginLock).
	loginLocksMu sync.Mutex
	loginLocks   map[string]*sync.Mutex
	// refreshing is held for reading by every refresh between the call to
	// Anthropic and the stored secret (WaitForRefreshes).
	refreshing sync.RWMutex
	// pending holds, per login profile, a credential Anthropic issued that
	// the secret store then refused to write. The refresh spent the
	// previous refresh token, so this copy is the only working one: it
	// serves the sandboxes and the usage poll, and the write is tried
	// again at the next use (pendingLogin, storeRefreshed).
	pendingMu sync.Mutex
	pending   map[string]*claudeoauth.Credential
}

// New wires the service.
func New(st *store.Store, sec secrets.Store) *Service {
	return &Service{store: st, secrets: sec, now: time.Now, newID: uuid.NewString}
}

// Secrets exposes the backend for health checks.
func (s *Service) Secrets() secrets.Store { return s.secrets }

// GatewaySpec describes the route of an anthropic-gateway profile.
type GatewaySpec struct {
	BaseURL          string            `json:"base_url"`
	UpstreamDeclared string            `json:"upstream_declared,omitempty"`
	TrustDomain      string            `json:"trust_domain,omitempty"`
	Models           map[string]string `json:"models"`
	// DisableExperimentalBetas makes every launch through the route set
	// CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1 (T-0027).
	DisableExperimentalBetas bool `json:"disable_experimental_betas,omitempty"`
}

// AddRequest registers a profile with its first secret generation.
type AddRequest struct {
	Alias string
	Kind  string // claude-subscription | anthropic-gateway | openai-gateway | gateway | git-forge
	// Protocol is the route protocol of a gateway profile added as
	// --type gateway; anthropic-gateway and openai-gateway imply theirs.
	Protocol     string
	AccountLabel string
	Gateway      *GatewaySpec
	// GitForge carries the forge metadata of a git-forge profile.
	GitForge *GitForgeSpec
	// NoSigning leaves a git-forge profile without a commit signing key;
	// by default a github or gitlab profile gets one (ADR-0035 D1).
	NoSigning bool
	Secret    []byte
	// SetDefault makes the new profile the global default of the agent it
	// serves even when that agent already has one (ADR-0018 D10). Without
	// it the profile becomes the default only when the agent has none.
	SetDefault bool
	// Credential is the form of a claude-subscription credential, login or
	// setup-token; empty means setup-token, which older clients send.
	Credential string
	// FromHost marks a login taken over from the operator's host: smithd
	// refreshes it at once so that the chain moves to Smith (ADR-0026 D2).
	FromHost bool
}

// View is the redacted description of a profile.
type View struct {
	ID               string     `json:"id"`
	Alias            string     `json:"alias"`
	Kind             string     `json:"kind"`
	Type             string     `json:"type"`
	Credential       string     `json:"credential,omitempty"`
	AccountLabel     string     `json:"account_label,omitempty"`
	IdentityStatus   string     `json:"identity_status"`
	IdentitySource   string     `json:"identity_source,omitempty"`
	IdentityAt       *time.Time `json:"identity_at,omitempty"`
	Enabled          bool       `json:"enabled"`
	MetadataRevision int        `json:"metadata_revision"`
	SecretGeneration int        `json:"secret_generation"`
	SecretStore      string     `json:"secret_store"`
	SecretAvailable  bool       `json:"secret_available"`
	ExpiryKnown      bool       `json:"expiry_known"`
	// Routes are the routes of a gateway profile, one per protocol
	// (ADR-0032 D1); Agents are the agents the profile serves.
	Routes         []*store.Route `json:"routes,omitempty"`
	Agents         []string       `json:"agents,omitempty"`
	GitForge       *GitForgeSpec  `json:"git_forge,omitempty"`
	BoundSandboxes int            `json:"bound_sandboxes"`
	Grants         int            `json:"grants"`
	Default        []string       `json:"default_for,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	RemovedAt      *time.Time     `json:"removed_at,omitempty"`
	// Login is the identity and the expiries of a login profile, and
	// LoginState what they mean now (LoginStateOf).
	Login      *store.ClaudeLogin `json:"login,omitempty"`
	LoginState string             `json:"login_state,omitempty"`
	// Usage is what smithd knows of a login's usage windows (ADR-0026 D5).
	Usage *store.ClaudeUsage `json:"usage,omitempty"`
	// Rotation reports whether a login takes part in account rotation
	// (ADR-0026 D8); nil for other profiles.
	Rotation *bool `json:"rotation,omitempty"`
	// Notes report what a mutation decided on its own, such as a profile
	// that became the global default of its agent (ADR-0018 D10).
	Notes []string `json:"notes,omitempty"`
}

// KindOf maps the stored type to the user-facing kind without the routes:
// a gateway shows as the generic kind. KindOfRoutes names the protocol
// when the routes are known.
func KindOf(p *store.AuthProfile) string {
	if p.Type == TypeAPIKey {
		return KindGateway
	}
	return p.Type
}

// KindOfRoutes is the user-facing kind with the routes loaded: a gateway
// with a single route shows as that route's kind (anthropic-gateway,
// openai-gateway), one with several as gateway.
func KindOfRoutes(p *store.AuthProfile, routes []*store.Route) string {
	if p.Type == TypeAPIKey && len(routes) == 1 {
		return KindForProtocol(routes[0].Protocol)
	}
	return KindOf(p)
}

// AgentClaude and AgentCodex are the adapter names of the two real agents.
const (
	AgentClaude = "claude"
	AgentCodex  = "codex"
)

// AgentsFor lists the agent adapters a profile can serve. A gateway serves
// the agent of each of its routes (ADR-0032 D1); a subscription serves the
// agent of its vendor; a git-forge profile serves no agent, its grant is
// sandbox-wide. An unknown type yields nothing, and the caller must then
// ask for --agent.
func AgentsFor(p *store.AuthProfile, routes []*store.Route) []string {
	if p == nil {
		return nil
	}
	if p.Type != TypeAPIKey {
		return AgentsForType(p.Type)
	}
	var out []string
	for _, protocol := range Protocols {
		for _, rt := range routes {
			if rt.Protocol == protocol {
				if a := AgentForProtocol(protocol); a != "" && !slices.Contains(out, a) {
					out = append(out, a)
				}
			}
		}
	}
	return out
}

// AgentsForType lists the agents a profile of the stored type can serve
// without its routes; a gateway's agents follow its routes (AgentsFor), and
// a git-forge profile serves none (it is granted to every agent's git).
func AgentsForType(profileType string) []string {
	switch profileType {
	case TypeClaudeSubscription:
		return []string{AgentClaude}
	case TypeCodexSubscription:
		return []string{AgentCodex}
	}
	return nil
}

func notFound(alias string) error {
	return ops.Newf(ops.CategoryNotFound, "auth profile %s does not exist", alias).WithCode(CodeProfileNotFound).
		WithRemediation("list profiles with `smith auth list`")
}

// ByAlias loads a live profile.
func (s *Service) ByAlias(ctx context.Context, alias string) (*store.AuthProfile, error) {
	p, err := s.store.GetAuthProfileByAlias(ctx, alias)
	if ops.CategoryOf(err) == ops.CategoryNotFound {
		return nil, notFound(alias)
	}
	return p, err
}

// ValidateGatewayURL checks the base URL: https (or loopback http in test
// fixtures), host, optional port and path, no userinfo, query or fragment.
func ValidateGatewayURL(raw string, allowInsecure bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, ops.New(ops.CategoryInvalidInput, "gateway base URL must be an absolute URL with a host").WithCode(CodeEndpointNotAppr)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, ops.New(ops.CategoryInvalidInput, "gateway base URL must not carry userinfo, query or fragment").WithCode(CodeEndpointNotAppr)
	}
	for _, r := range raw {
		if r < 0x21 || r == 0x7f {
			return nil, ops.New(ops.CategoryInvalidInput, "gateway base URL contains control or space characters").WithCode(CodeEndpointNotAppr)
		}
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		if !allowInsecure || (host != "127.0.0.1" && host != "localhost" && host != "::1") {
			return nil, ops.New(ops.CategoryPolicy, "gateway base URL must use https; http is allowed only for loopback test fixtures").WithCode(CodeEndpointNotAppr)
		}
	default:
		return nil, ops.Newf(ops.CategoryInvalidInput, "gateway base URL scheme %q is not supported", u.Scheme).WithCode(CodeEndpointNotAppr)
	}
	if strings.Contains(u.Path, "..") {
		return nil, ops.New(ops.CategoryInvalidInput, "gateway base URL path must not contain '..'").WithCode(CodeEndpointNotAppr)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u, nil
}

func validateModels(models map[string]string, protocol string) error {
	var missing []string
	roles := RequiredRolesFor(protocol)
	for _, role := range roles {
		if strings.TrimSpace(models[role]) == "" {
			missing = append(missing, role)
		}
	}
	if len(missing) > 0 {
		return ops.Newf(ops.CategoryInvalidInput, "gateway model map lacks roles: %s", strings.Join(missing, ", ")).WithCode(CodeModelMappingMiss).
			WithRemediation("map every role (" + strings.Join(roles, ", ") + ") to a gateway model alias the administrator confirmed")
	}
	for role, m := range models {
		if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`).MatchString(m) {
			return ops.Newf(ops.CategoryInvalidInput, "gateway model for role %s has an invalid name", role)
		}
	}
	return nil
}

// Add registers a profile and imports its secret. The secret reference is
// derived from the new profile id, never from the alias, so a recreated
// alias cannot inherit anything.
func (s *Service) Add(ctx context.Context, req AddRequest) (*View, error) {
	if !ValidAlias(req.Alias) {
		return nil, ops.New(ops.CategoryInvalidInput, "profile alias must be lowercase letters, digits and '-', up to 48 characters")
	}
	if len(req.Secret) == 0 {
		return nil, ops.New(ops.CategoryInvalidInput, "a credential is required").WithCode(CodeSecretUnavailable)
	}
	if len(req.Secret) > secrets.MaxSecretBytes {
		return nil, ops.New(ops.CategoryInvalidInput, "credential exceeds the size limit")
	}
	if len(req.AccountLabel) > 128 || strings.ContainsAny(req.AccountLabel, "\x00\n\r") {
		return nil, ops.New(ops.CategoryInvalidInput, "account label must be a short single line")
	}
	if _, err := s.store.GetAuthProfileByAlias(ctx, req.Alias); err == nil {
		return nil, ops.Newf(ops.CategoryConflict, "auth profile %s already exists", req.Alias).WithRemediation("choose another alias or remove the old profile first")
	}
	now := s.now()
	p := &store.AuthProfile{ID: s.newID(), Alias: req.Alias, AccountLabel: req.AccountLabel, IdentityStatus: IdentityUnknown,
		MetadataRevision: 1, Enabled: true, CreatedAt: now, UpdatedAt: now}
	if req.AccountLabel != "" {
		p.IdentityStatus = IdentityUserDeclared
		p.IdentitySource = "operator"
		at := now
		p.IdentityAt = &at
	}
	if req.GitForge != nil && req.Kind != TypeGitForge {
		return nil, ops.New(ops.CategoryInvalidInput, "forge metadata is only valid for --type git-forge")
	}
	if req.SetDefault && req.Kind == TypeGitForge {
		return nil, ops.New(ops.CategoryInvalidInput, "a git-forge profile has no default: every git-forge grant of a project is staged into its sandboxes").
			WithRemediation("drop --set-default")
	}
	credential, err := credentialOf(req)
	if err != nil {
		return nil, err
	}
	p.Credential = credential
	var forge *GitForgeSpec
	var route *store.Route
	switch req.Kind {
	case TypeClaudeSubscription:
		if req.Gateway != nil {
			return nil, ops.New(ops.CategoryInvalidInput, "a subscription profile has no gateway")
		}
		p.Type = TypeClaudeSubscription
	case TypeCodexSubscription:
		if req.Gateway != nil {
			return nil, ops.New(ops.CategoryInvalidInput, "a subscription profile has no gateway")
		}
		p.Type = TypeCodexSubscription
	case TypeGitForge:
		if req.Gateway != nil {
			return nil, ops.New(ops.CategoryInvalidInput, "a git-forge profile has no gateway")
		}
		if req.GitForge == nil {
			return nil, ops.New(ops.CategoryInvalidInput, "a git-forge profile needs --host")
		}
		spec := *req.GitForge
		spec.Signing = nil
		if err := s.validateGitForge(&spec); err != nil {
			return nil, err
		}
		if _, _, err := s.allowlistStatus(spec.Host, gitForgePort); err != nil {
			return nil, err
		}
		forge = &spec
		p.Type = TypeGitForge
	case KindAnthropicGateway, KindOpenAIGateway, KindGateway:
		protocol, err := gatewayProtocol(req.Kind, req.Protocol)
		if err != nil {
			return nil, err
		}
		if req.Gateway == nil {
			return nil, ops.New(ops.CategoryInvalidInput, "a gateway profile needs --base-url and a model map")
		}
		// The route is stored once the profile exists (it belongs to it,
		// ADR-0032 D1); it is validated here so nothing refuses later.
		if route, err = s.buildRoute(req.Gateway, protocol, now); err != nil {
			return nil, err
		}
		p.Type = TypeAPIKey
	default:
		return nil, ops.Newf(ops.CategoryInvalidInput, "profile type %q is not supported; use %s, %s, %s, %s, %s or %s", req.Kind, TypeClaudeSubscription, TypeCodexSubscription, KindAnthropicGateway, KindOpenAIGateway, KindGateway, TypeGitForge).WithCode(CodeProviderUnsupp)
	}
	agents := AgentsForType(p.Type)
	if route != nil {
		agents = []string{AgentForProtocol(route.Protocol)}
	}
	if req.SetDefault && len(agents) != 1 {
		return nil, ops.Newf(ops.CategoryInvalidInput, "profile %s does not serve exactly one agent, so --set-default cannot tell which default to move", req.Alias).
			WithRemediation("add the profile without --set-default, then run `smith auth default set AGENT --profile " + req.Alias + "`")
	}
	// A login is verified last: taking one over from the host refreshes it,
	// which ends the host's copy, so nothing that can still refuse the
	// request may come after it.
	secret := req.Secret
	var login *verifiedLogin
	if credential == CredentialCodexLogin {
		// A Codex login is parsed, never verified upstream: the tokens
		// declare the account, and the sandbox gets the file as it is.
		cl, err := codexauth.Parse(req.Secret)
		if err != nil {
			return nil, err
		}
		secret = cl.Raw
		identifyCodex(p, cl, now)
	}
	if credential == CredentialLogin {
		// The duplicate check uses the account Claude Code's files name, so
		// it comes before the takeover; verifyLogin then requires Anthropic
		// to confirm that same account.
		declared, err := declaredLogin(req.Secret)
		if err != nil {
			return nil, err
		}
		if err := s.refuseDuplicateLogin(ctx, declared, ""); err != nil {
			return nil, err
		}
		if login, err = s.verifyLogin(ctx, req.Secret, req.FromHost); err != nil {
			return nil, err
		}
		secret = login.secret
		login.identify(p, now)
	}
	p.SecretRef = "profile-" + strings.ToLower(strings.ReplaceAll(p.ID, "-", ""))
	if login != nil {
		if err := s.storeNewLogin(ctx, p, login); err != nil {
			return nil, login.lostTakeover(err)
		}
	} else {
		gen, err := s.secrets.Import(ctx, p.SecretRef, secret)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "secret store refused the credential").WithCode(CodeSecretUnavailable)
		}
		p.SecretGeneration = gen
		if err := s.store.CreateAuthProfile(ctx, p); err != nil {
			_ = s.secrets.Remove(ctx, p.SecretRef)
			return nil, err
		}
	}
	if route != nil {
		route.ProfileID = p.ID
		if err := s.store.CreateRoute(ctx, route); err != nil {
			// A gateway without its route serves nobody and no view could
			// say what it is; take it out again with its secret.
			_ = s.secrets.Remove(ctx, p.SecretRef)
			_ = s.store.DeleteAuthProfile(ctx, p.ID)
			return nil, err
		}
	}
	if forge != nil {
		err := error(nil)
		if !req.NoSigning && gitforge.SigningSupported(forge.Forge) {
			err = s.makeSigningKey(ctx, p, forge)
		}
		if err == nil {
			err = s.putGitForge(ctx, p.ID, forge)
		}
		if err != nil {
			// Half a profile breaks `auth list` for every profile: the row
			// without its forge metadata cannot be viewed. Take it out
			// again with its secrets.
			_ = s.secrets.Remove(ctx, p.SecretRef)
			_ = s.secrets.Remove(ctx, signingRef(p))
			_ = s.store.DeleteAuthProfile(ctx, p.ID)
			return nil, err
		}
	}
	notes, err := s.defaultAfterAdd(ctx, p, agents, req.SetDefault)
	if err != nil {
		return nil, err
	}
	v, err := s.view(ctx, p)
	if err != nil {
		return nil, err
	}
	v.Notes = notes
	return v, nil
}

// defaultAfterAdd applies ADR-0018 D10 to a freshly added profile: a profile
// that serves exactly one agent becomes that agent's global default when the
// agent has no live default yet, or always with setDefault. The rule mirrors
// the first grant of `project auth allow`, and the note says what happened so
// the operator never has to guess which profile a new sandbox will use.
func (s *Service) defaultAfterAdd(ctx context.Context, p *store.AuthProfile, agents []string, setDefault bool) ([]string, error) {
	var notes []string
	for _, agent := range agents {
		note := fmt.Sprintf("%s: made the global default for %s", p.Alias, agent)
		if !setDefault {
			current, err := s.Defaults(ctx)
			if err != nil {
				return nil, err
			}
			if _, ok := current[agent]; ok {
				continue
			}
			note += " (first profile for the agent)"
		}
		if err := s.store.SetAuthDefault(ctx, agent, p.ID, s.now()); err != nil {
			return nil, ops.Coerce(err).WithRemediation("the profile was added; set the default with `smith auth default set " + agent + " --profile " + p.Alias + "`")
		}
		notes = append(notes, note)
	}
	return notes, nil
}

// Import replaces the credential of a profile (rotation). Running executions
// keep the old value until restarted; the caller shows them.
func (s *Service) Import(ctx context.Context, alias string, secret []byte) (*View, []*store.AgentExecution, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, nil, err
	}
	if len(secret) == 0 {
		return nil, nil, ops.New(ops.CategoryInvalidInput, "a credential is required").WithCode(CodeSecretUnavailable)
	}
	active, err := s.store.ExecutionsForProfileGeneration(ctx, p.ID, p.SecretGeneration)
	if err != nil {
		return nil, nil, err
	}
	if p.Credential == CredentialLogin || p.Credential == CredentialCodexLogin {
		var notes []string
		if p.Credential == CredentialLogin {
			notes, err = s.importLogin(ctx, p, secret)
		} else {
			notes, err = s.importCodexLogin(ctx, p, secret)
		}
		if err != nil {
			return nil, nil, err
		}
		v, err := s.view(ctx, p)
		if v != nil {
			v.Notes = notes
		}
		return v, active, err
	}
	// The registry row names the next generation before the store holds
	// it (ADR-0026 D3, applied to every credential kind): a refused row
	// update then changes nothing in the store, and a refused store write
	// rolls the row back while the previous value is still there. The
	// other order left the store a generation ahead of the row with the
	// old value already gone, and every launch failing on a generation the
	// store did not have.
	previous := p.SecretGeneration
	current, err := s.secrets.Current(ctx, p.SecretRef)
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		current = 0
	case err != nil:
		return nil, nil, ops.Wrap(ops.CategoryBackend, err, "secret store cannot be read").WithCode(CodeSecretUnavailable)
	}
	p.SecretGeneration = current + 1
	p.UpdatedAt = s.now()
	if err := s.store.UpdateAuthProfile(ctx, p); err != nil {
		p.SecretGeneration = previous
		return nil, nil, err
	}
	gen, err := s.secrets.Replace(ctx, p.SecretRef, secret)
	if errors.Is(err, secrets.ErrNotFound) {
		gen, err = s.secrets.Import(ctx, p.SecretRef, secret)
	}
	if err != nil {
		p.SecretGeneration = previous
		_ = s.store.UpdateAuthProfile(ctx, p)
		return nil, nil, ops.Wrap(ops.CategoryBackend, err, "secret store refused the credential").WithCode(CodeSecretUnavailable)
	}
	if gen != p.SecretGeneration {
		// Another writer slipped in between the two steps; the store is
		// the authority on the number it assigned.
		p.SecretGeneration = gen
		if err := s.store.UpdateAuthProfile(ctx, p); err != nil {
			return nil, nil, err
		}
	}
	v, err := s.view(ctx, p)
	return v, active, err
}

// List returns redacted views of the live profiles.
func (s *Service) List(ctx context.Context) ([]*View, error) {
	profiles, err := s.store.ListAuthProfiles(ctx, false)
	if err != nil {
		return nil, err
	}
	out := make([]*View, 0, len(profiles))
	for _, p := range profiles {
		v, err := s.view(ctx, p)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// Inspect returns the redacted view of one profile.
func (s *Service) Inspect(ctx context.Context, alias string) (*View, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, p)
}

func (s *Service) view(ctx context.Context, p *store.AuthProfile) (*View, error) {
	v := &View{ID: p.ID, Alias: p.Alias, Kind: KindOf(p), Type: p.Type, Credential: p.Credential, AccountLabel: p.AccountLabel, IdentityStatus: p.IdentityStatus,
		IdentitySource: p.IdentitySource, IdentityAt: p.IdentityAt, Enabled: p.Enabled, MetadataRevision: p.MetadataRevision,
		SecretGeneration: p.SecretGeneration, SecretStore: s.secrets.Kind(), CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, RemovedAt: p.RemovedAt}
	if cur, err := s.secrets.Current(ctx, p.SecretRef); err == nil && cur == p.SecretGeneration {
		v.SecretAvailable = true
	}
	routes, err := s.routesOf(ctx, p)
	if err != nil {
		return nil, err
	}
	v.Routes = routes
	v.Kind = KindOfRoutes(p, routes)
	v.Agents = AgentsFor(p, routes)
	if p.Type == TypeGitForge {
		spec, err := s.GitForgeOf(ctx, p)
		if err != nil {
			return nil, err
		}
		v.GitForge = spec
		v.ExpiryKnown = true
	}
	if p.Credential == CredentialLogin {
		l, err := s.store.GetClaudeLogin(ctx, p.ID)
		if err != nil && !store.ErrNotFound(err) {
			return nil, err
		}
		v.Login = l
		v.LoginState = LoginStateOf(l, s.now())
		if u, err := s.store.GetClaudeUsage(ctx, p.ID); err == nil {
			v.Usage = u
		}
		if on, err := s.store.LoginRotation(ctx, p.ID); err == nil {
			v.Rotation = &on
		}
		v.ExpiryKnown = l != nil && l.LoginExpiresAt != nil
	}
	bound, err := s.store.SandboxesBoundToProfile(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	v.BoundSandboxes = len(bound)
	if v.Grants, err = s.store.GrantsForProfile(ctx, p.ID); err != nil {
		return nil, err
	}
	defaults, err := s.store.AuthDefaults(ctx)
	if err != nil {
		return nil, err
	}
	for agent, id := range defaults {
		if id == p.ID {
			v.Default = append(v.Default, agent)
		}
	}
	sort.Strings(v.Default)
	return v, nil
}

// Rename changes the alias; bindings and grants follow the stable id.
func (s *Service) Rename(ctx context.Context, alias, newAlias string) (*View, error) {
	if !ValidAlias(newAlias) {
		return nil, ops.New(ops.CategoryInvalidInput, "profile alias must be lowercase letters, digits and '-', up to 48 characters")
	}
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	if _, err := s.store.GetAuthProfileByAlias(ctx, newAlias); err == nil {
		return nil, ops.Newf(ops.CategoryConflict, "auth profile %s already exists", newAlias)
	}
	p.Alias = newAlias
	p.UpdatedAt = s.now()
	if err := s.store.UpdateAuthProfile(ctx, p); err != nil {
		return nil, err
	}
	return s.view(ctx, p)
}

// SetEnabled enables or disables new launches with the profile. Disabling
// does not revoke anything upstream; the caller shows active executions.
func (s *Service) SetEnabled(ctx context.Context, alias string, enabled bool) (*View, []*store.AgentExecution, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, nil, err
	}
	active, err := s.store.ExecutionsForProfileGeneration(ctx, p.ID, p.SecretGeneration)
	if err != nil {
		return nil, nil, err
	}
	p.Enabled = enabled
	p.UpdatedAt = s.now()
	if err := s.store.UpdateAuthProfile(ctx, p); err != nil {
		return nil, nil, err
	}
	v, err := s.view(ctx, p)
	return v, active, err
}

// Remove tombstones a profile and deletes its secret. A profile that is
// still granted or bound is refused unless force is set; the tombstone keeps
// the audit trail and a recreated alias gets a new id. A claude.ai login is
// revoked at Anthropic first (ADR-0026 D3); a failed revocation is reported
// and does not stop the removal.
func (s *Service) Remove(ctx context.Context, alias string, force bool) (*RemoveResult, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	v, err := s.view(ctx, p)
	if err != nil {
		return nil, err
	}
	if (v.Grants > 0 || v.BoundSandboxes > 0 || len(v.Default) > 0) && !force {
		remedy := "revoke the grants and rebind the sandboxes first, or pass --force; removal is local and does not revoke the credential upstream"
		if p.Credential == CredentialLogin {
			remedy = "revoke the grants and rebind the sandboxes first, or pass --force; removal also revokes the login at Anthropic"
		}
		if p.Credential == CredentialCodexLogin {
			remedy = "revoke the grants and rebind the sandboxes first, or pass --force; removal also revokes the Codex login at its issuer, for every sandbox that holds it"
		}
		return nil, ops.Newf(ops.CategoryConflict, "auth profile %s is still referenced (%d grants, %d bound sandboxes, default for %d agents)", alias, v.Grants, v.BoundSandboxes, len(v.Default)).
			WithRemediation(remedy)
	}
	res := &RemoveResult{}
	switch p.Credential {
	case CredentialLogin:
		res = s.revokeOnRemove(ctx, p)
	case CredentialCodexLogin:
		res = s.revokeCodexOnRemove(ctx, p)
	}
	if err := s.secrets.Remove(ctx, p.SecretRef); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "secret store could not remove the credential")
	}
	if v.GitForge != nil && v.GitForge.Signing != nil {
		if err := s.secrets.Remove(ctx, signingRef(p)); err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return nil, ops.Wrap(ops.CategoryBackend, err, "secret store could not remove the signing key")
		}
	}
	for _, agent := range v.Default {
		if err := s.store.ClearAuthDefault(ctx, agent); err != nil {
			return nil, err
		}
	}
	now := s.now()
	p.RemovedAt = &now
	p.Enabled = false
	p.UpdatedAt = now
	return res, s.store.UpdateAuthProfile(ctx, p)
}

// SetDefault records the global default profile for an agent.
func (s *Service) SetDefault(ctx context.Context, agent, alias string) error {
	if !ValidAlias(agent) {
		return ops.New(ops.CategoryInvalidInput, "agent name is not valid")
	}
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return err
	}
	return s.store.SetAuthDefault(ctx, agent, p.ID, s.now())
}

// ClearDefault removes the global default of an agent.
func (s *Service) ClearDefault(ctx context.Context, agent string) error {
	return s.store.ClearAuthDefault(ctx, agent)
}

// Defaults returns agent -> alias for live defaults.
func (s *Service) Defaults(ctx context.Context) (map[string]string, error) {
	ids, err := s.store.AuthDefaults(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for agent, id := range ids {
		p, err := s.store.GetAuthProfile(ctx, id)
		if err != nil || p.RemovedAt != nil {
			continue
		}
		out[agent] = p.Alias
	}
	return out, nil
}

// CheckResult is one local validation finding.
type CheckResult struct {
	Check  string `json:"check"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// Check validates a profile locally: metadata, secret availability and
// route shape. It never contacts a provider.
func (s *Service) Check(ctx context.Context, alias string) ([]CheckResult, error) {
	p, err := s.ByAlias(ctx, alias)
	if err != nil {
		return nil, err
	}
	var out []CheckResult
	add := func(check, status, detail string) {
		out = append(out, CheckResult{Check: check, Status: status, Detail: detail})
	}
	if p.Enabled {
		add("enabled", "PASS", "profile accepts new launches")
	} else {
		add("enabled", "WARN", "profile is disabled; new launches are refused ("+CodeProfileDisabled+")")
	}
	if err := s.secrets.Health(ctx); err != nil {
		add("secret-store", "FAIL", err.Error())
	} else {
		add("secret-store", "PASS", s.secrets.Kind()+" backend healthy")
	}
	switch cur, err := s.secrets.Current(ctx, p.SecretRef); {
	case err != nil:
		add("secret", "FAIL", "credential is not in the secret store ("+CodeSecretUnavailable+")")
	case cur != p.SecretGeneration:
		add("secret", "FAIL", fmt.Sprintf("secret generation %d in the store does not match profile generation %d (%s)", cur, p.SecretGeneration, CodeSecretUnavailable))
	default:
		add("secret", "PASS", fmt.Sprintf("generation %d present", cur))
	}
	switch {
	case p.Type == TypeGitForge:
		s.gitForgeChecks(ctx, p, add)
	case p.Credential == CredentialLogin:
		s.loginChecks(ctx, p, add)
	case p.Credential == CredentialCodexLogin:
		s.codexChecks(ctx, p, add)
	default:
		add("expiry", "WARN", "expiry unknown; the provider does not expose it")
	}
	switch p.IdentityStatus {
	case IdentityVerified:
		add("identity", "PASS", "verified via "+p.IdentitySource)
	default:
		add("identity", "WARN", p.IdentityStatus+"; the account label is not proof of identity ("+CodeIdentityUnverified+")")
	}
	if p.Type == TypeAPIKey {
		routes, err := s.store.RoutesOf(ctx, p.ID)
		switch {
		case err != nil:
			add("route", "FAIL", "routes cannot be listed: "+err.Error())
		case len(routes) == 0:
			add("route", "FAIL", "no route: the profile serves no agent ("+CodeProviderUnsupp+")")
		}
		for _, rt := range routes {
			name := routeCheckName(routes, rt)
			if _, err := ValidateGatewayURL(rt.BaseURL, s.AllowInsecureGateway); err != nil {
				add(name("route"), "FAIL", err.Error())
			} else {
				add(name("route"), "PASS", rt.Protocol+" via "+rt.BaseURL+", serves "+AgentForProtocol(rt.Protocol))
			}
			if err := validateModels(rt.Models, rt.Protocol); err != nil {
				add(name("models"), "FAIL", err.Error())
			} else {
				add(name("models"), "PASS", fmt.Sprintf("%d roles mapped", len(rt.Models)))
			}
			if rt.UpstreamDeclared != "" {
				add(name("upstream"), "WARN", rt.UpstreamDeclared+" is administrator-declared, not verified")
			}
			s.gatewayChecks(ctx, p, rt, func(check, status, detail string) { add(name(check), status, detail) })
		}
	}
	return out, nil
}

// routeCheckName prefixes a check row with the route's protocol when the
// profile has several routes, so the rows of `auth check` tell them apart.
func routeCheckName(routes []*store.Route, rt *store.Route) func(string) string {
	if len(routes) < 2 {
		return func(check string) string { return check }
	}
	return func(check string) string { return check + " (" + rt.Protocol + ")" }
}

// gatewayChecks adds the rows of a gateway route that reach beyond its
// shape: whether the egress proxy admits the host, the row a git-forge
// profile has too, and whether the start models of the configuration and
// of the projects granting the profile are role names or models of the map
// (T-0024). Both are local: nothing is sent to the gateway.
func (s *Service) gatewayChecks(ctx context.Context, p *store.AuthProfile, rt *store.Route, add func(check, status, detail string)) {
	if u, err := url.Parse(rt.BaseURL); err == nil && u.Hostname() != "" {
		status, detail, _ := s.allowlistStatus(u.Hostname(), gatewayPort(u))
		add("egress", status, detail)
	}
	starts, err := s.startModelsOf(ctx, p, []string{AgentForProtocol(rt.Protocol)})
	if err != nil {
		add("start-model", "WARN", "the projects granting the profile cannot be listed: "+err.Error())
		return
	}
	var problems []string
	for _, sm := range starts {
		if _, err := RouteStartModel(rt.Models, sm.Model); err == nil {
			continue
		}
		if sm.Project == "" {
			problems = append(problems, fmt.Sprintf("%s is %s, which the route does not map: a new sandbox starts with the route's primary %s instead", sm.Where, sm.Model, rt.Models[RolePrimary]))
		} else {
			problems = append(problems, fmt.Sprintf("project %s starts with %s, which the route does not map: a create of that project with this profile is refused (%s); `smith project set %s --model opus` names a role instead", sm.Project, sm.Model, CodeModelNotInRoute, sm.Project))
		}
	}
	switch {
	case len(problems) > 0:
		add("start-model", "WARN", strings.Join(problems, "; "))
	case len(starts) == 0:
		add("start-model", "PASS", "no configured or project start model to compare; agents start with the route's primary "+rt.Models[RolePrimary])
	default:
		add("start-model", "PASS", fmt.Sprintf("%d start model(s) of the configuration and the granting projects are role names or models of the route", len(starts)))
	}
}

// startModel is a model new sandboxes would start with and where it is set:
// the configuration (Where names the key) or a project's defaults.
type startModel struct {
	Where, Project, Model string
}

// startModelsOf lists the start models that concern a profile through the
// given agents (those of one route): the configuration's for each agent,
// and the default model of every project granting the profile whose
// default agent is one of them.
func (s *Service) startModelsOf(ctx context.Context, p *store.AuthProfile, agents []string) ([]startModel, error) {
	var out []startModel
	for _, agent := range agents {
		if m := s.StartModels[agent]; m != "" {
			out = append(out, startModel{Where: "sandbox_defaults.agent_model." + agent, Model: m})
		}
	}
	ids, err := s.store.ProjectsGrantingProfile(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		proj, err := s.store.GetProject(ctx, id)
		if err != nil || proj.Defaults.Model == "" || (proj.Defaults.Agent != "" && !slices.Contains(agents, proj.Defaults.Agent)) {
			continue
		}
		out = append(out, startModel{Where: "project " + proj.Name, Project: proj.Name, Model: proj.Defaults.Model})
	}
	return out, nil
}

// gatewayPort is the port a gateway URL names, else the scheme's default.
func gatewayPort(u *url.URL) int {
	if n, err := strconv.Atoi(u.Port()); err == nil && n > 0 {
		return n
	}
	if u.Scheme == "http" {
		return 80
	}
	return 443
}
