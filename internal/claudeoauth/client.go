package claudeoauth

import (
	"bytes"
	"context"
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

// The endpoints and client id Claude Code 2.1.308 uses (read from its
// binary on 2026-10-22; the spike used the same with 2.1.296).
const (
	TokenURL   = "https://platform.claude.com/v1/oauth/token" //nolint:gosec // G101: a code or key name, not a credential
	ProfileURL = "https://api.anthropic.com/api/oauth/profile"
	ClientID   = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
)

const maxBody = 1 << 20

// Endpoints are the URLs the client calls. Production uses
// DefaultEndpoints; tests point them at a local server.
type Endpoints struct {
	Token   string
	Profile string
	Usage   string
}

// DefaultEndpoints are Anthropic's.
func DefaultEndpoints() Endpoints {
	return Endpoints{Token: TokenURL, Profile: ProfileURL, Usage: UsageURL}
}

// Client calls Anthropic for smithd. It refuses every host but the
// endpoints' own and every redirect: the egress proxy admits any public host
// for smithd's own token, so this check is what keeps a bearer token on
// Anthropic's hosts (the same rule as the image refresh, ADR-0027 D3).
type Client struct {
	http      *http.Client
	ep        Endpoints
	allowed   map[string]bool
	userAgent string
	now       func() time.Time
}

// New returns a client that goes through proxy, smithd's own egress token
// (nil connects directly, which only tests do). userAgent names Smith; it
// never claims to be Claude Code (ADR-0026 section 1).
func New(proxy *url.URL, userAgent string) *Client {
	t := &http.Transport{
		Proxy:                 http.ProxyURL(proxy),
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   2,
		ForceAttemptHTTP2:     true,
	}
	if proxy == nil {
		t.Proxy = nil
	}
	return NewWith(DefaultEndpoints(), t, userAgent)
}

// NewWith is New with other endpoints and transport, for tests.
func NewWith(ep Endpoints, transport http.RoundTripper, userAgent string) *Client {
	c := &Client{ep: ep, allowed: map[string]bool{}, userAgent: userAgent, now: time.Now}
	for _, raw := range []string{ep.Token, ep.Profile, ep.Usage} {
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil {
			c.allowed[strings.ToLower(u.Host)] = true
		}
	}
	c.http = &http.Client{
		Transport: transport,
		Timeout:   45 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return c
}

func (c *Client) check(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "bad Anthropic endpoint")
	}
	if u.Scheme != "https" || !c.allowed[strings.ToLower(u.Host)] {
		return ops.Newf(ops.CategoryInternal, "refusing %s: not one of the Anthropic endpoints", u.Redacted())
	}
	return nil
}

// Profile is the identity Anthropic reports for an access token.
type Profile struct {
	AccountUUID      string `json:"account_uuid"`
	Email            string `json:"email"`
	OrganizationUUID string `json:"organization_uuid"`
	OrganizationName string `json:"organization_name"`
	OrganizationType string `json:"organization_type"`
	RateLimitTier    string `json:"rate_limit_tier,omitempty"`
}

// Profile reads the account and organization of an access token
// (GET /api/oauth/profile, spike S4).
func (c *Client) Profile(ctx context.Context, accessToken string) (*Profile, error) {
	if err := c.check(c.ep.Profile); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.ep.Profile, nil)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot build the profile request")
	}
	// The headers Claude Code 2.1.308 sends; the endpoint is undocumented,
	// so Smith does not differ where it need not.
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", c.userAgent)
	status, body, err := c.do(req, "the Anthropic profile endpoint")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		e := ops.Newf(ops.CategoryBackend, "the Anthropic profile endpoint answered %d", status)
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			e = ops.Newf(ops.CategoryPrecondition, "Anthropic refused the login's access token (%d); sign in again", status)
		}
		return nil, e
	}
	var raw struct {
		Account struct {
			UUID  string `json:"uuid"`
			Email string `json:"email"`
		} `json:"account"`
		Organization struct {
			UUID          string `json:"uuid"`
			Name          string `json:"name"`
			Type          string `json:"organization_type"`
			RateLimitTier string `json:"rate_limit_tier"`
		} `json:"organization"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the Anthropic profile is not JSON")
	}
	if raw.Account.UUID == "" || raw.Organization.UUID == "" {
		return nil, ops.New(ops.CategoryBackend, "the Anthropic profile names no account or organization")
	}
	return &Profile{AccountUUID: raw.Account.UUID, Email: raw.Account.Email, OrganizationUUID: raw.Organization.UUID,
		OrganizationName: raw.Organization.Name, OrganizationType: raw.Organization.Type, RateLimitTier: raw.Organization.RateLimitTier}, nil
}

// Refreshed is the result of a refresh: the new OAuth block and the account
// and organization the token endpoint says it belongs to (spike S3).
type Refreshed struct {
	OAuth            OAuth
	AccountUUID      string
	Email            string
	OrganizationUUID string
	OrganizationName string
}

// Refresh exchanges the refresh token for a new access token
// (POST /v1/oauth/token with JSON, as Claude Code does). Each refresh
// rotates the refresh token and revokes the previous access token at once
// (spike S3), so the caller stores the result before anything else.
func (c *Client) Refresh(ctx context.Context, old OAuth) (*Refreshed, error) {
	if err := c.check(c.ep.Token); err != nil {
		return nil, err
	}
	body := map[string]string{"grant_type": "refresh_token", "refresh_token": old.RefreshToken, "client_id": ClientID}
	if len(old.Scopes) > 0 {
		body["scope"] = strings.Join(old.Scopes, " ")
	}
	payload, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.ep.Token, bytes.NewReader(payload))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot build the refresh request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	start := c.now()
	status, resp, err := c.do(req, "the Anthropic token endpoint")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, tokenError(status, resp)
	}
	var raw struct {
		AccessToken           string `json:"access_token"`
		RefreshToken          string `json:"refresh_token"`
		ExpiresIn             int64  `json:"expires_in"`
		RefreshTokenExpiresIn *int64 `json:"refresh_token_expires_in"`
		Scope                 string `json:"scope"`
		Account               struct {
			UUID  string `json:"uuid"`
			Email string `json:"email_address"`
		} `json:"account"`
		Organization struct {
			UUID string `json:"uuid"`
			Name string `json:"name"`
		} `json:"organization"`
	}
	if err := json.Unmarshal(resp, &raw); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "the token response is not JSON")
	}
	if raw.AccessToken == "" || raw.ExpiresIn <= 0 {
		return nil, ops.New(ops.CategoryBackend, "the token response has no access token or expiry")
	}
	next := old
	next.AccessToken = raw.AccessToken
	if raw.RefreshToken != "" {
		next.RefreshToken = raw.RefreshToken
	}
	// Expiries count from when the request left, so a slow answer never
	// stretches them.
	next.ExpiresAt = start.Add(time.Duration(raw.ExpiresIn) * time.Second).UnixMilli()
	if raw.RefreshTokenExpiresIn != nil {
		next.RefreshTokenExpiresAt = start.Add(time.Duration(*raw.RefreshTokenExpiresIn) * time.Second).UnixMilli()
	}
	if scopes := strings.Fields(raw.Scope); len(scopes) > 0 {
		next.Scopes = scopes
	}
	return &Refreshed{OAuth: next, AccountUUID: raw.Account.UUID, Email: raw.Account.Email, OrganizationUUID: raw.Organization.UUID,
		OrganizationName: raw.Organization.Name}, nil
}

// Revoke ends the login chain at Anthropic, as `claude auth logout` does with
// a full credential (spike S7): POST <token URL>/revoke with the refresh
// token. Both the refresh token and the access tokens of the chain stop
// working.
func (c *Client) Revoke(ctx context.Context, refreshToken string) error {
	endpoint := c.ep.Token + "/revoke"
	if err := c.check(endpoint); err != nil {
		return err
	}
	payload, _ := json.Marshal(map[string]string{"token": refreshToken, "token_type_hint": "refresh_token", "client_id": ClientID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "cannot build the revoke request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	status, body, err := c.do(req, "the Anthropic revoke endpoint")
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return tokenError(status, body)
	}
	return nil
}

func (c *Client) do(req *http.Request, what string) (int, []byte, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		cause := err
		var ue *url.Error
		if errors.As(err, &ue) {
			// The URL carries no secret, but the cause is what the
			// operator needs.
			cause = ue.Err
		}
		return 0, nil, ops.Wrap(ops.CategoryBackend, err, "cannot reach "+what+": "+cause.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, nil, ops.Wrap(ops.CategoryBackend, err, "cannot read the answer of "+what)
	}
	return resp.StatusCode, body, nil
}

func readLimited(resp *http.Response) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read the Anthropic answer")
	}
	return body, nil
}

// TokenError is a refused refresh. Only an RFC 6749 error code in the JSON
// body says what kind (the rule claude-swap follows, ADR-0026 section 1):
// invalid_grant means the chain is dead for whoever holds this refresh
// token, invalid_client that Anthropic refuses the client itself.
type TokenError struct {
	Status      int
	Code        string
	Description string
}

func (e *TokenError) Error() string {
	msg := fmt.Sprintf("the Anthropic token endpoint answered %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}
	if e.Description != "" {
		msg += ": " + e.Description
	}
	return msg
}

// InvalidGrant reports a refresh token the server no longer accepts.
func (e *TokenError) InvalidGrant() bool { return e.Code == "invalid_grant" }

// InvalidClient reports that the server refuses Claude Code's client id.
func (e *TokenError) InvalidClient() bool {
	return e.Code == "invalid_client" || e.Code == "unauthorized_client"
}

func tokenError(status int, body []byte) error {
	te := &TokenError{Status: status}
	var e struct {
		Error       json.RawMessage `json:"error"`
		Description string          `json:"error_description"`
	}
	if json.Unmarshal(body, &e) == nil {
		// Only a string is an RFC 6749 code; Anthropic's API errors are
		// objects and say nothing about the grant.
		var code string
		if json.Unmarshal(e.Error, &code) == nil {
			te.Code = code
		}
		if len(e.Description) <= 200 && !strings.ContainsAny(e.Description, "\x00\r\n") {
			te.Description = e.Description
		}
	}
	return te
}
