package mcpoauth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// protectedResource is RFC 9728 protected resource metadata.
type protectedResource struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

// serverMetadata is RFC 8414 authorization server metadata (the fields
// this client reads).
type serverMetadata struct {
	Issuer                     string   `json:"issuer"`
	AuthorizationEndpoint      string   `json:"authorization_endpoint"`
	TokenEndpoint              string   `json:"token_endpoint"`
	RegistrationEndpoint       string   `json:"registration_endpoint"`
	ScopesSupported            []string `json:"scopes_supported"`
	CodeChallengeMethods       []string `json:"code_challenge_methods_supported"`
	ResponseTypesSupported     []string `json:"response_types_supported"`
	TokenEndpointAuthMethods   []string `json:"token_endpoint_auth_methods_supported"`
	AuthorizationResponseIssID bool     `json:"authorization_response_iss_parameter_supported"`
}

// Discover finds the authorization server of an MCP server the way the MCP
// authorization specification orders it: the server's 401 challenge names
// its protected resource metadata, or the metadata is at the well-known
// location (path form first, then the root); the metadata names the
// authorization server, whose own metadata is at its RFC 8414 or OpenID
// location. A server without protected resource metadata is taken to be its
// own authorization server, as the March 2025 revision of the specification
// had it.
func Discover(ctx context.Context, c *http.Client, mcpURL string) (*Discovery, error) {
	if err := CheckEndpoint("MCP server URL", mcpURL); err != nil {
		return nil, err
	}
	origin, err := Origin(mcpURL)
	if err != nil {
		return nil, err
	}
	challenge := probe(ctx, c, mcpURL)
	d := &Discovery{Scope: challenge["scope"]}

	var prm protectedResource
	found := false
	var locations []string
	if rm := challenge["resource_metadata"]; rm != "" {
		locations = append(locations, rm)
	}
	u, _ := url.Parse(mcpURL)
	if p := strings.TrimSuffix(u.EscapedPath(), "/"); p != "" {
		locations = append(locations, origin+"/.well-known/oauth-protected-resource"+p)
	}
	locations = append(locations, origin+"/.well-known/oauth-protected-resource")
	for _, loc := range locations {
		if err := CheckEndpoint("protected resource metadata", loc); err != nil {
			return nil, err
		}
		if found, err = getJSON(ctx, c, loc, &prm); err != nil {
			return nil, err
		}
		if found {
			break
		}
	}

	var issuer string
	if found {
		if len(prm.AuthorizationServers) == 0 {
			return nil, ops.Newf(ops.CategoryBackend, "the protected resource metadata of %s names no authorization server", mcpURL)
		}
		ro, err := Origin(prm.Resource)
		if err != nil || ro != origin {
			return nil, ops.Newf(ops.CategoryBackend, "the protected resource metadata of %s is for another resource (%q)", mcpURL, prm.Resource)
		}
		d.Resource = prm.Resource
		d.ScopesSupported = prm.ScopesSupported
		issuer = prm.AuthorizationServers[0]
	} else {
		issuer = origin
	}
	if err := CheckEndpoint("authorization server", issuer); err != nil {
		return nil, err
	}

	var md serverMetadata
	mdFound := false
	for _, loc := range metadataLocations(issuer) {
		if mdFound, err = getJSON(ctx, c, loc, &md); err != nil {
			return nil, err
		}
		if mdFound {
			break
		}
	}
	switch {
	case mdFound:
		if strings.TrimSuffix(md.Issuer, "/") != strings.TrimSuffix(issuer, "/") {
			return nil, ops.Newf(ops.CategoryBackend, "the authorization server metadata of %s names another issuer (%q)", issuer, md.Issuer)
		}
		if len(md.CodeChallengeMethods) > 0 && !slices.Contains(md.CodeChallengeMethods, "S256") {
			return nil, ops.Newf(ops.CategoryBackend, "the authorization server %s does not support PKCE S256", issuer)
		}
		if len(md.ResponseTypesSupported) > 0 && !slices.Contains(md.ResponseTypesSupported, "code") {
			return nil, ops.Newf(ops.CategoryBackend, "the authorization server %s does not offer the authorization code flow", issuer)
		}
		d.Issuer = md.Issuer
		d.AuthorizationEndpoint, d.TokenEndpoint, d.RegistrationEndpoint = md.AuthorizationEndpoint, md.TokenEndpoint, md.RegistrationEndpoint
		if len(d.ScopesSupported) == 0 {
			d.ScopesSupported = md.ScopesSupported
		}
	case !found:
		// The March 2025 default endpoints of a server that is its own
		// authorization server and publishes no metadata.
		d.Issuer = origin
		d.AuthorizationEndpoint, d.TokenEndpoint, d.RegistrationEndpoint = origin+"/authorize", origin+"/token", origin+"/register"
	default:
		return nil, ops.Newf(ops.CategoryBackend, "the authorization server %s publishes no metadata", issuer)
	}
	if d.AuthorizationEndpoint == "" || d.TokenEndpoint == "" {
		return nil, ops.Newf(ops.CategoryBackend, "the authorization server %s names no authorization or token endpoint", issuer)
	}
	for what, ep := range map[string]string{"authorization endpoint": d.AuthorizationEndpoint, "token endpoint": d.TokenEndpoint} {
		if err := CheckEndpoint(what, ep); err != nil {
			return nil, err
		}
	}
	if d.RegistrationEndpoint != "" {
		if err := CheckEndpoint("registration endpoint", d.RegistrationEndpoint); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// metadataLocations are the RFC 8414 and OpenID Connect discovery URLs of an
// issuer, path-inserted forms first.
func metadataLocations(issuer string) []string {
	u, err := url.Parse(issuer)
	if err != nil {
		return nil
	}
	origin := u.Scheme + "://" + u.Host
	p := strings.TrimSuffix(u.EscapedPath(), "/")
	if p == "" {
		return []string{origin + "/.well-known/oauth-authorization-server", origin + "/.well-known/openid-configuration"}
	}
	return []string{
		origin + "/.well-known/oauth-authorization-server" + p,
		origin + "/.well-known/openid-configuration" + p,
		origin + p + "/.well-known/openid-configuration",
	}
}

// probe sends an unauthenticated initialize and returns the parameters of a
// Bearer challenge in the answer, if there is one. Any failure is an empty
// challenge: discovery then goes on to the well-known locations.
func probe(ctx context.Context, c *http.Client, mcpURL string) map[string]string {
	body := []byte(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"smith","version":"1"}}}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := c.Do(req)
	if err != nil {
		return nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		return nil
	}
	for _, h := range resp.Header.Values("WWW-Authenticate") {
		if params, ok := ParseBearerChallenge(h); ok {
			return params
		}
	}
	return nil
}

// ParseBearerChallenge reads the auth-params of a Bearer challenge
// (RFC 6750 §3): key=token or key="quoted string", comma separated.
func ParseBearerChallenge(h string) (map[string]string, bool) {
	h = strings.TrimSpace(h)
	scheme, rest, _ := strings.Cut(h, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return nil, false
	}
	out := map[string]string{}
	s := rest
	for {
		s = strings.TrimLeft(s, " ,\t")
		if s == "" {
			return out, true
		}
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			return out, true
		}
		key := strings.ToLower(strings.TrimSpace(s[:eq]))
		s = strings.TrimLeft(s[eq+1:], " \t")
		var val string
		if strings.HasPrefix(s, `"`) {
			var b strings.Builder
			i := 1
			for ; i < len(s); i++ {
				if s[i] == '\\' && i+1 < len(s) {
					i++
					b.WriteByte(s[i])
					continue
				}
				if s[i] == '"' {
					break
				}
				b.WriteByte(s[i])
			}
			val = b.String()
			if i < len(s) {
				i++
			}
			s = s[i:]
		} else {
			end := strings.IndexByte(s, ',')
			if end < 0 {
				end = len(s)
			}
			val = strings.TrimSpace(s[:end])
			s = s[end:]
		}
		out[key] = val
	}
}

// Register creates a public client at the registration endpoint (RFC 7591)
// for one loopback redirect URI.
func Register(ctx context.Context, c *http.Client, d *Discovery, redirectURI, name, scope string) (*Client, error) {
	if d.RegistrationEndpoint == "" {
		return nil, ops.Newf(ops.CategoryPrecondition, "the authorization server %s offers no dynamic client registration", d.Issuer).
			WithRemediation("register a client with the provider and pass its ID with --client-id")
	}
	doc := map[string]any{
		"client_name":                name,
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": AuthNone,
	}
	if scope != "" {
		doc["scope"] = scope
	}
	body, _ := json.Marshal(doc)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.RegistrationEndpoint, bytes.NewReader(body))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "bad registration endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := noRedirect(c).Do(req)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot reach the registration endpoint")
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read the registration response")
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(data, &e)
		return nil, ops.Newf(ops.CategoryBackend, "client registration answered %d %s %s", resp.StatusCode, e.Error, e.Description)
	}
	var cl Client
	if err := json.Unmarshal(data, &cl); err != nil || cl.ID == "" {
		return nil, ops.New(ops.CategoryBackend, "the registration response has no client_id")
	}
	switch cl.AuthMethod {
	case AuthNone, AuthBasic, AuthSecretPost:
	case "":
		cl.AuthMethod = AuthNone
		if cl.Secret != "" {
			cl.AuthMethod = AuthBasic
		}
	default:
		return nil, ops.Newf(ops.CategoryBackend, "the authorization server registered the client for %s, which Smith does not speak", cl.AuthMethod)
	}
	return &cl, nil
}
