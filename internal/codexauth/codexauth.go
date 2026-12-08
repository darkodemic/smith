// Package codexauth reads the login file of Codex (`$CODEX_HOME/auth.json`
// after `codex login`) and revokes a login at OpenAI, for codex-subscription
// profiles (ADR-0032 D2, D5). The shape of the file and the revoke call are
// what Codex 0.164.0 writes and does itself (docs/observations/codex-spike.md,
// 16 November 2026; codex-rs/login/src/auth/{storage,revoke}.rs). Smith never
// refreshes a Codex login: the agent in the sandbox does that on its own
// (ADR-0032 D4), so the file travels into the sandbox as it is.
package codexauth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// DefaultIssuer is where Codex refreshes and revokes a login when the file
// names no OAuth provenance, and DefaultClientID Codex CLI's public OAuth
// client (codex-rs/login/src/auth/manager.rs, rust-v0.164.0).
const (
	DefaultIssuer   = "https://auth.openai.com"
	DefaultClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
)

// Hosts are the hosts a sandbox with a Codex login reaches: the backend
// Codex talks to, its feature flags, the issuer for the refresh, and the
// regional content hosts (spike S3, 16 November 2026). The wildcard is in
// the allowlist's own spelling.
var Hosts = []string{"chatgpt.com", "ab.chatgpt.com", "auth.openai.com", "*.oaiusercontent.com"}

const maxBody = 1 << 20

// Login is a parsed Codex login: the file as it was given, which the
// sandbox gets verbatim, and what its tokens say about the account.
type Login struct {
	// Raw is the file, byte for byte.
	Raw []byte
	// AccountID is the ChatGPT account (workspace) the login belongs to,
	// UserID the user in it, Email and Name the user's as the token's
	// profile claim names them, Plan the ChatGPT plan type.
	AccountID, UserID, Email, Name, Plan string
	// AccessExpiresAt is the access token's exp; Codex refreshes the token
	// five minutes before it, through Issuer.
	AccessExpiresAt time.Time
	// LastRefresh is the file's last_refresh, which Codex requires.
	LastRefresh time.Time
	// Issuer is the OAuth issuer of the login's provenance (DefaultIssuer
	// when the file names none), ClientID its OAuth client.
	Issuer, ClientID string

	refreshToken string
}

// RefreshToken returns the token a revoke needs; it never appears in a
// log, an error or a view.
func (l *Login) RefreshToken() string { return l.refreshToken }

type authFile struct {
	AuthMode string  `json:"auth_mode"`
	APIKey   *string `json:"OPENAI_API_KEY"`
	Tokens   *struct {
		IDToken      string `json:"id_token"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		AccountID    string `json:"account_id"`
		Provenance   *struct {
			Issuer   string `json:"issuer"`
			ClientID string `json:"client_id"`
		} `json:"oauth_provenance"`
	} `json:"tokens"`
	LastRefresh string `json:"last_refresh"`
}

type claims struct {
	Exp   int64  `json:"exp"`
	Email string `json:"email"`
	Name  string `json:"name"`
	Auth  struct {
		AccountID string `json:"chatgpt_account_id"`
		UserID    string `json:"chatgpt_user_id"`
		Plan      string `json:"chatgpt_plan_type"`
	} `json:"https://api.openai.com/auth"`
	Profile struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	} `json:"https://api.openai.com/profile"`
}

// Parse reads a Codex auth.json of a ChatGPT login. An API-key login
// (`codex login --with-api-key`) is refused: a key is an openai-gateway
// profile with the official base URL. The JWT claims are read, not
// verified: the identity they name is what Codex itself shows, and the
// profile records it as declared by the token.
func Parse(raw []byte) (*Login, error) {
	var f authFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&f); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "the Codex login is not a JSON document")
	}
	if f.AuthMode != "" && f.AuthMode != "chatgpt" {
		return nil, ops.Newf(ops.CategoryInvalidInput, "the Codex login has auth_mode %q; only a ChatGPT login (`codex login`) is a codex-subscription", f.AuthMode).
			WithRemediation("an OpenAI API key is an openai-gateway profile: `smith auth add ALIAS --type openai-gateway --base-url https://api.openai.com/v1`")
	}
	if f.Tokens == nil || f.Tokens.AccessToken == "" || f.Tokens.RefreshToken == "" || f.Tokens.IDToken == "" {
		if f.APIKey != nil && *f.APIKey != "" {
			return nil, ops.New(ops.CategoryInvalidInput, "the Codex login holds an API key, not a ChatGPT login").
				WithRemediation("an OpenAI API key is an openai-gateway profile: `smith auth add ALIAS --type openai-gateway --base-url https://api.openai.com/v1`")
		}
		return nil, ops.New(ops.CategoryInvalidInput, "the Codex login has no tokens; `codex login` did not finish")
	}
	if f.LastRefresh == "" {
		return nil, ops.New(ops.CategoryInvalidInput, "the Codex login records no last_refresh, which Codex requires")
	}
	last, err := time.Parse(time.RFC3339Nano, f.LastRefresh)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "the Codex login's last_refresh is not a timestamp")
	}
	access, err := parseClaims(f.Tokens.AccessToken)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "the access token of the Codex login")
	}
	id, err := parseClaims(f.Tokens.IDToken)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "the id token of the Codex login")
	}
	l := &Login{Raw: bytes.Clone(raw), LastRefresh: last.UTC(), Issuer: DefaultIssuer, ClientID: DefaultClientID, refreshToken: f.Tokens.RefreshToken}
	l.AccountID = first(access.Auth.AccountID, id.Auth.AccountID, f.Tokens.AccountID)
	l.UserID = first(access.Auth.UserID, id.Auth.UserID)
	l.Plan = first(access.Auth.Plan, id.Auth.Plan)
	l.Email = first(access.Profile.Email, id.Email, id.Profile.Email)
	l.Name = first(access.Profile.Name, id.Name, id.Profile.Name)
	if access.Exp == 0 {
		return nil, ops.New(ops.CategoryInvalidInput, "the access token of the Codex login carries no expiry")
	}
	l.AccessExpiresAt = time.Unix(access.Exp, 0).UTC()
	if l.AccountID == "" {
		return nil, ops.New(ops.CategoryInvalidInput, "the Codex login names no ChatGPT account")
	}
	if p := f.Tokens.Provenance; p != nil {
		if p.Issuer != "" {
			u, err := url.Parse(p.Issuer)
			if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				return nil, ops.New(ops.CategoryInvalidInput, "the Codex login names an OAuth issuer that is not an https URL")
			}
			l.Issuer = strings.TrimRight(p.Issuer, "/")
		}
		if p.ClientID != "" {
			l.ClientID = p.ClientID
		}
	}
	return l, nil
}

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// parseClaims decodes a JWT's payload without checking its signature.
func parseClaims(token string) (*claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("is not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, errors.New("has a payload that is not base64url")
	}
	var c claims
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, errors.New("has a payload that is not a JSON object")
	}
	return &c, nil
}

// Client revokes Codex logins for smithd. It refuses every host but the
// login's issuer and every redirect: the egress proxy admits any public host
// for smithd's own token, so this check is what keeps a token on the issuer
// (the rule of the Claude login client, ADR-0026).
type Client struct {
	http          *http.Client
	userAgent     string
	allowInsecure bool
}

// New returns a client that goes through proxy, smithd's own egress token
// (nil connects directly, which only tests do).
func New(proxy *url.URL, userAgent string) *Client {
	t := &http.Transport{
		Proxy:                 http.ProxyURL(proxy),
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConnsPerHost:   1,
		ForceAttemptHTTP2:     true,
	}
	if proxy == nil {
		t.Proxy = nil
	}
	return NewWith(t, userAgent, false)
}

// NewWith is New with another transport, for tests; allowInsecure permits
// an http:// issuer on loopback.
func NewWith(transport http.RoundTripper, userAgent string, allowInsecure bool) *Client {
	return &Client{http: &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("the issuer redirected the request, which the client refuses")
	}}, userAgent: userAgent, allowInsecure: allowInsecure}
}

// Revoke ends a login at its issuer the way `codex logout` does: one POST
// of the refresh token to /oauth/revoke with the login's client id. It
// kills the login in every sandbox that holds a copy of it.
func (c *Client) Revoke(ctx context.Context, l *Login) error {
	endpoint := l.Issuer + "/oauth/revoke"
	u, err := url.Parse(endpoint)
	insecureLoopback := c.allowInsecure && u != nil && u.Scheme == "http" && isLoopback(u.Hostname())
	if err != nil || u.Host == "" || (u.Scheme != "https" && !insecureLoopback) {
		return ops.New(ops.CategoryInvalidInput, "the login's issuer is not an https URL")
	}
	payload, _ := json.Marshal(map[string]string{"token": l.refreshToken, "token_type_hint": "refresh_token", "client_id": l.ClientID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "cannot build the revoke request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, redact(err, l.refreshToken), "the issuer "+u.Host+" cannot be reached for the revoke")
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		return nil
	}
	return ops.Newf(ops.CategoryBackend, "the issuer answered %d to the revoke: %s", resp.StatusCode, errorMessage(body))
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// errorMessage reads the message of an OAuth or API error body.
func errorMessage(body []byte) string {
	var doc struct {
		Error any    `json:"error"`
		Desc  string `json:"error_description"`
	}
	if json.Unmarshal(body, &doc) == nil {
		switch e := doc.Error.(type) {
		case string:
			if doc.Desc != "" {
				return e + ": " + doc.Desc
			}
			return e
		case map[string]any:
			if m, ok := e["message"].(string); ok {
				return m
			}
		}
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 200 {
		s = s[:200]
	}
	if s == "" {
		return "no message"
	}
	return fmt.Sprintf("%q", s)
}

// redact makes sure a transport error never carries the token.
func redact(err error, token string) error {
	msg := err.Error()
	if token != "" && strings.Contains(msg, token) {
		msg = strings.ReplaceAll(msg, token, "***")
	}
	return errors.New(msg)
}
