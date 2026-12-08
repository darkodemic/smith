package agentsetup

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/mcpoauth"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// OAuth grants for the MCP gateway (ADR-0025 D10). The operator logs in on
// the client; the client sends the result here; smithd keeps the tokens in
// the secret store and the gateway refreshes them. Every sandbox of the
// setup that declares the server uses the grant: the identity is the
// operator's, by decision.

// gatewayKeyRef is the secret store reference of the key sandbox gateway
// tokens are derived from.
const gatewayKeyRef = "mcp-gateway-key"

// GrantRef is the secret store reference of one grant's tokens.
func GrantRef(setup, server string) string {
	sum := sha256.Sum256([]byte(setup + "\x00" + server))
	return "setup-oauth-" + hex.EncodeToString(sum[:12])
}

// GrantSecret is what the secret store holds for a grant.
type GrantSecret struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
}

// Grant is a grant with its tokens, as the gateway uses it. Generation is
// the secret store generation the tokens were read at.
type Grant struct {
	store.AgentSetupGrant
	Secret     GrantSecret
	Generation int
}

// Client is the OAuth client the grant was issued to.
func (g *Grant) Client() mcpoauth.Client {
	return mcpoauth.Client{ID: g.ClientID, Secret: g.Secret.ClientSecret, AuthMethod: g.AuthMethod}
}

// GrantInput is a completed login as the client sends it.
type GrantInput struct {
	Setup         string
	Server        string
	URL           string
	Resource      string
	Issuer        string
	TokenEndpoint string
	ClientID      string
	AuthMethod    string
	Scope         string
	Tokens        mcpoauth.Tokens
	ClientSecret  string
}

// ErrGrantReplaced says a refresh lost against a newer login: the grant's
// tokens changed while the refresh was in flight, and the new ones win.
var ErrGrantReplaced = errors.New("the grant was replaced by a new login")

// owned loads a setup and checks the caller owns it.
func (s *Service) owned(ctx context.Context, owner, name string) error {
	a, err := s.store.GetAgentSetup(ctx, name)
	if err != nil {
		return err
	}
	if owner != "" && a.Owner != owner {
		return ops.Newf(ops.CategoryUnauthorized, "setup %s belongs to another account (%s)", name, a.Owner)
	}
	return nil
}

// PutGrant stores a grant, replacing an earlier one of the same server.
func (s *Service) PutGrant(ctx context.Context, owner string, in GrantInput) (*store.AgentSetupGrant, error) {
	if err := s.requireSecrets(); err != nil {
		return nil, err
	}
	fail := func(format string, args ...any) error {
		return ops.Newf(ops.CategoryInvalidInput, "grant: "+format, args...)
	}
	if !mcpServerRE.MatchString(in.Server) {
		return nil, fail("server name %q is not valid", in.Server)
	}
	if err := checkOAuthServer(in.URL, nil); err != nil {
		return nil, fail("%v", err)
	}
	if err := mcpoauth.CheckEndpoint("token endpoint", in.TokenEndpoint); err != nil {
		return nil, err
	}
	// An empty resource is a server without protected resource metadata,
	// whose tokens are requested without a resource indicator.
	if in.Resource != "" {
		ro, err1 := mcpoauth.Origin(in.Resource)
		uo, err2 := mcpoauth.Origin(in.URL)
		if err1 != nil || err2 != nil || ro != uo {
			return nil, fail("resource %q is not on the MCP server's origin", in.Resource)
		}
	}
	switch {
	case in.Issuer == "" || in.ClientID == "":
		return nil, fail("issuer and client ID are required")
	case in.Tokens.AccessToken == "":
		return nil, fail("an access token is required")
	}
	switch in.AuthMethod {
	case mcpoauth.AuthNone, mcpoauth.AuthBasic, mcpoauth.AuthSecretPost:
	default:
		return nil, fail("token endpoint auth method %q is not supported", in.AuthMethod)
	}
	if err := s.owned(ctx, owner, in.Setup); err != nil {
		return nil, err
	}
	// The tokens are serialized for the secret store and nowhere else.
	sec, _ := json.Marshal(GrantSecret{AccessToken: in.Tokens.AccessToken, RefreshToken: in.Tokens.RefreshToken, ClientSecret: in.ClientSecret}) //nolint:gosec // G117: the field carries a credential on purpose: the file is written for the agent

	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	ref := GrantRef(in.Setup, in.Server)
	if _, err := s.writeSecret(ctx, ref, sec); err != nil {
		return nil, err
	}
	now := s.now()
	g := &store.AgentSetupGrant{Setup: in.Setup, Server: in.Server, Resource: in.Resource, URL: in.URL, Issuer: in.Issuer,
		TokenEndpoint: in.TokenEndpoint, ClientID: in.ClientID, AuthMethod: in.AuthMethod, Scope: in.Tokens.Scope,
		SecretRef: ref, ExpiresAt: in.Tokens.ExpiresAt, Status: store.GrantActive, CreatedAt: now, UpdatedAt: now}
	if g.Scope == "" {
		g.Scope = in.Scope
	}
	if old, err := s.store.GetAgentSetupGrant(ctx, in.Setup, in.Server); err == nil {
		g.CreatedAt = old.CreatedAt
	}
	if err := s.store.PutAgentSetupGrant(ctx, g); err != nil {
		return nil, err
	}
	return g, nil
}

// writeSecret imports or replaces a secret store value.
func (s *Service) writeSecret(ctx context.Context, ref string, value []byte) (int, error) {
	gen, err := s.secrets.Current(ctx, ref)
	switch {
	case err == nil && gen > 0:
		gen, err = s.secrets.Replace(ctx, ref, value)
	case err == nil || errors.Is(err, secrets.ErrNotFound):
		gen, err = s.secrets.Import(ctx, ref, value)
	}
	if err != nil {
		return 0, ops.Wrap(ops.CategoryBackend, err, "the secret store refused the value")
	}
	return gen, nil
}

// Grants lists grants, of one setup or of all.
func (s *Service) Grants(ctx context.Context, setup string) ([]*store.AgentSetupGrant, error) {
	if setup != "" {
		if _, err := s.store.GetAgentSetup(ctx, setup); err != nil {
			return nil, err
		}
	}
	return s.store.ListAgentSetupGrants(ctx, setup)
}

// RemoveGrant deletes a grant and its tokens.
func (s *Service) RemoveGrant(ctx context.Context, owner, setup, server string) error {
	if err := s.owned(ctx, owner, setup); err != nil {
		return err
	}
	g, err := s.store.GetAgentSetupGrant(ctx, setup, server)
	if err != nil {
		return err
	}
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	if err := s.store.DeleteAgentSetupGrant(ctx, setup, server); err != nil {
		return err
	}
	if s.secrets != nil {
		if err := s.secrets.Remove(ctx, g.SecretRef); err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return ops.Wrap(ops.CategoryBackend, err, "the grant's tokens could not be removed")
		}
	}
	return nil
}

// LoadGrant reads a grant with its tokens.
func (s *Service) LoadGrant(ctx context.Context, setup, server string) (*Grant, error) {
	if err := s.requireSecrets(); err != nil {
		return nil, err
	}
	row, err := s.store.GetAgentSetupGrant(ctx, setup, server)
	if err != nil {
		return nil, err
	}
	g := &Grant{AgentSetupGrant: *row}
	gen, err := s.secrets.Current(ctx, row.SecretRef)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryNotFound, err, "the tokens of grant "+setup+"/"+server+" are missing")
	}
	val, err := s.secrets.Resolve(ctx, row.SecretRef, gen)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryNotFound, err, "the tokens of grant "+setup+"/"+server+" are missing")
	}
	if err := json.Unmarshal(val.Bytes(), &g.Secret); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "the tokens of grant "+setup+"/"+server+" do not decode")
	}
	g.Generation = gen
	return g, nil
}

// SaveRefreshed stores the tokens of a refresh. When a login replaced the
// tokens since g was loaded, nothing is written and ErrGrantReplaced says
// the caller should load the grant again.
func (s *Service) SaveRefreshed(ctx context.Context, g *Grant) error {
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	if gen, err := s.secrets.Current(ctx, g.SecretRef); err != nil || gen != g.Generation {
		return ErrGrantReplaced
	}
	sec, _ := json.Marshal(g.Secret) //nolint:gosec // G117: the field carries a credential on purpose: the file is written for the agent
	gen, err := s.secrets.Replace(ctx, g.SecretRef, sec)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "the refreshed tokens could not be stored")
	}
	g.Generation, g.Status, g.LastError, g.UpdatedAt = gen, store.GrantActive, "", s.now()
	return s.store.PutAgentSetupGrant(ctx, &g.AgentSetupGrant)
}

// ExpireGrant records that only a new login helps the grant. A grant whose
// tokens changed since generation is left alone.
func (s *Service) ExpireGrant(ctx context.Context, g *Grant, reason string) error {
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	if gen, err := s.secrets.Current(ctx, g.SecretRef); err != nil || gen != g.Generation {
		return ErrGrantReplaced
	}
	row := g.AgentSetupGrant
	row.Status, row.LastError, row.UpdatedAt = store.GrantExpired, reason, s.now()
	return s.store.PutAgentSetupGrant(ctx, &row)
}

// GatewayRoute is what the gateway needs to serve one sandbox's request for
// one server.
type GatewayRoute struct {
	Setup  string
	Server string
	URL    string
	Tools  []string
}

// GatewayRoute finds the server in the setup the sandbox is bound to, at
// the revision the sandbox gets.
func (s *Service) GatewayRoute(ctx context.Context, sandboxID, server string) (*GatewayRoute, error) {
	b, err := s.store.GetSandboxSetup(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	rev, err := s.RevisionOf(ctx, b)
	if err != nil {
		return nil, err
	}
	o, ok := rev.OAuthMCP[server]
	if !ok {
		return nil, ops.Newf(ops.CategoryNotFound, "setup %s has no OAuth MCP server %s", rev.Setup, server)
	}
	return &GatewayRoute{Setup: rev.Setup, Server: server, URL: o.URL, Tools: o.Tools}, nil
}

// GatewayToken is the bearer one sandbox presents to the gateway. It is
// derived from a key in the secret store, so it survives a daemon restart
// and needs no record per sandbox; replacing the key retires every token.
func (s *Service) GatewayToken(ctx context.Context, sandboxID string) (string, error) {
	key, err := s.gatewayKey(ctx)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("smith-mcp-gateway\x00" + sandboxID))
	return "smcp1." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (s *Service) gatewayKey(ctx context.Context) ([]byte, error) {
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	if s.gwKey != nil {
		return s.gwKey, nil
	}
	if err := s.requireSecrets(); err != nil {
		return nil, err
	}
	gen, err := s.secrets.Current(ctx, gatewayKeyRef)
	if err == nil && gen > 0 {
		val, err := s.secrets.Resolve(ctx, gatewayKeyRef, gen)
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "the gateway key is unreadable")
		}
		s.gwKey = append([]byte(nil), val.Bytes()...)
		return s.gwKey, nil
	}
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the gateway key is unreadable")
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "no randomness for the gateway key")
	}
	if _, err := s.secrets.Import(ctx, gatewayKeyRef, key); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the gateway key could not be stored")
	}
	s.gwKey = key
	return key, nil
}
