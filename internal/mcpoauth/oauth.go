// Package mcpoauth is the OAuth 2.1 client side of MCP authorization as
// Smith uses it (ADR-0025 D10): discovery of the authorization server
// through protected resource metadata (RFC 9728) and authorization server
// metadata (RFC 8414), dynamic client registration (RFC 7591), the
// authorization code flow with PKCE S256 and a loopback redirect (RFC 8252),
// resource indicators (RFC 8707), and the refresh grant. The client runs the
// login on the operator's device; smithd's gateway uses Refresh.
package mcpoauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// maxBody bounds every response this package reads.
const maxBody = 1 << 20

// Auth methods at the token endpoint (RFC 7591 §2).
const (
	AuthNone       = "none"
	AuthSecretPost = "client_secret_post"
	AuthBasic      = "client_secret_basic"
)

// Discovery is what a client needs to know about an MCP server's
// authorization: the resource to ask tokens for and the endpoints of its
// authorization server.
type Discovery struct {
	// Resource is the resource indicator (RFC 8707) tokens are requested
	// for: the protected resource metadata's resource. A server without
	// that metadata predates resource indicators, so Resource stays empty
	// and no request carries the parameter, as the reference MCP SDK does.
	Resource              string   `json:"resource,omitempty"`
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint,omitempty"`
	ScopesSupported       []string `json:"scopes_supported,omitempty"`
	// Scope is the scope the server asked for in its challenge, if any.
	Scope string `json:"scope,omitempty"`
}

// Client is a registered OAuth client.
type Client struct {
	ID         string `json:"client_id"`
	Secret     string `json:"client_secret,omitempty"`
	AuthMethod string `json:"token_endpoint_auth_method"`
}

// Tokens is a token response. ExpiresAt is zero when the server did not say.
type Tokens struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitzero"`
	Scope        string    `json:"scope,omitempty"`
}

// TokenError is an error response of a token endpoint (RFC 6749 §5.2).
type TokenError struct {
	Status      int
	Code        string
	Description string
}

func (e *TokenError) Error() string {
	msg := fmt.Sprintf("token endpoint answered %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}
	if e.Description != "" {
		msg += ": " + e.Description
	}
	return msg
}

// Revoked reports whether the error means the grant itself is gone, so that
// only a new login helps: the refresh token was refused or the client is
// no longer known.
func (e *TokenError) Revoked() bool {
	return e.Code == "invalid_grant" || e.Code == "invalid_client" || e.Code == "unauthorized_client"
}

// ForTestsAllowLoopbackHTTP admits plain http to a loopback host, for test
// servers. Production never sets it: the gateway cannot reach loopback
// anyway, and on the operator's device a server must not steer the login
// to local services.
var ForTestsAllowLoopbackHTTP = false

// CheckEndpoint refuses an endpoint a token or a code would travel to in the
// clear: https is required.
func CheckEndpoint(what, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return ops.Newf(ops.CategoryInvalidInput, "%s %q is not an absolute URL", what, raw)
	}
	if u.User != nil || u.Fragment != "" {
		return ops.Newf(ops.CategoryInvalidInput, "%s %q must not carry credentials or a fragment", what, raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if ForTestsAllowLoopbackHTTP && IsLoopbackHost(u.Hostname()) {
			return nil
		}
	}
	return ops.Newf(ops.CategoryInvalidInput, "%s %q must use https", what, raw)
}

// IsLoopbackHost reports whether host names this machine.
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Origin is scheme://host[:port] of an absolute URL.
func Origin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return "", ops.Newf(ops.CategoryInvalidInput, "%q is not an absolute URL", raw)
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), nil
}

// NewPKCE returns a code verifier and its S256 challenge (RFC 7636).
func NewPKCE() (verifier, challenge string, err error) {
	verifier, err = randomString(32)
	if err != nil {
		return "", "", err
	}
	return verifier, S256(verifier), nil
}

// S256 is the PKCE S256 transformation of a verifier.
func S256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "no randomness")
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// getJSON fetches a JSON document. found is false on 404 and 405, which
// discovery treats as "try the next location".
func getJSON(ctx context.Context, c *http.Client, raw string, out any) (found bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return false, ops.Wrap(ops.CategoryInvalidInput, err, "bad URL "+raw)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return false, ops.Wrap(ops.CategoryBackend, err, "cannot reach "+raw)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return false, ops.Wrap(ops.CategoryBackend, err, "cannot read "+raw)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		return false, nil
	case resp.StatusCode != http.StatusOK:
		return false, ops.Newf(ops.CategoryBackend, "%s answered %d", raw, resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return false, ops.Wrap(ops.CategoryBackend, err, raw+" is not a JSON document")
	}
	return true, nil
}

// noRedirect is c that never follows a redirect: a 307 or 308 would send
// the request body (a code, a refresh token, a client secret) to wherever
// the Location points.
func noRedirect(c *http.Client) *http.Client {
	cp := *c
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cp
}

// postToken sends a token endpoint request with the client's
// authentication and decodes the answer.
func postToken(ctx context.Context, c *http.Client, endpoint string, cl Client, form url.Values) (*Tokens, error) {
	if err := CheckEndpoint("token endpoint", endpoint); err != nil {
		return nil, err
	}
	c = noRedirect(c)
	switch cl.AuthMethod {
	case AuthBasic:
	case AuthSecretPost:
		form.Set("client_id", cl.ID)
		form.Set("client_secret", cl.Secret)
	default:
		form.Set("client_id", cl.ID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "bad token endpoint")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if cl.AuthMethod == AuthBasic {
		// RFC 6749 §2.3.1: both parts are form-encoded before the basic
		// scheme joins them.
		req.SetBasicAuth(url.QueryEscape(cl.ID), url.QueryEscape(cl.Secret))
	}
	start := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot reach the token endpoint")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read the token response")
	}
	if resp.StatusCode != http.StatusOK {
		te := &TokenError{Status: resp.StatusCode}
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		if json.Unmarshal(body, &e) == nil {
			te.Code, te.Description = e.Error, e.Description
		}
		return nil, te
	}
	var raw struct {
		AccessToken  string          `json:"access_token"`
		TokenType    string          `json:"token_type"`
		RefreshToken string          `json:"refresh_token"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
		Scope        string          `json:"scope"`
	}
	if ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); ct != "" && ct != "application/json" {
		return nil, ops.Newf(ops.CategoryBackend, "the token endpoint answered %s instead of JSON", ct)
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the token response is not JSON")
	}
	if raw.AccessToken == "" {
		return nil, ops.New(ops.CategoryBackend, "the token response has no access_token")
	}
	if raw.TokenType != "" && !strings.EqualFold(raw.TokenType, "bearer") {
		return nil, ops.Newf(ops.CategoryBackend, "the token endpoint issued a %s token; MCP needs a bearer token", raw.TokenType)
	}
	t := &Tokens{AccessToken: raw.AccessToken, RefreshToken: raw.RefreshToken, Scope: raw.Scope}
	if secs := parseExpiresIn(raw.ExpiresIn); secs > 0 {
		t.ExpiresAt = start.Add(time.Duration(secs) * time.Second).UTC()
	}
	return t, nil
}

// parseExpiresIn accepts the number RFC 6749 specifies and the quoted
// number some servers send.
func parseExpiresIn(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(bytes.Trim(raw, `"`)))
	dec.UseNumber()
	if err := dec.Decode(&n); err != nil {
		return 0
	}
	v, err := n.Int64()
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// Exchange redeems an authorization code (RFC 6749 §4.1.3 with PKCE and a
// resource indicator).
func Exchange(ctx context.Context, c *http.Client, d *Discovery, cl Client, code, redirectURI, verifier string) (*Tokens, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("code_verifier", verifier)
	if d.Resource != "" {
		form.Set("resource", d.Resource)
	}
	return postToken(ctx, c, d.TokenEndpoint, cl, form)
}

// Refresh uses a refresh token. The answer may carry a new refresh token
// (rotation); when it does not, the old one stays valid and the caller keeps
// it.
func Refresh(ctx context.Context, c *http.Client, tokenEndpoint, resource string, cl Client, refreshToken string) (*Tokens, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	if resource != "" {
		form.Set("resource", resource)
	}
	return postToken(ctx, c, tokenEndpoint, cl, form)
}
