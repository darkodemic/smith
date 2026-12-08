// Package claudeoauth handles Claude subscription logins (ADR-0026): the
// credential Claude Code writes after `claude auth login`, the account
// profile and the refresh of the access token. None of it is documented by
// Anthropic. The endpoints, the client id and the file shapes were read from
// Claude Code and measured in the spike
// (docs/observations/subscription-login-spike.md); they are checked again
// whenever the pinned Claude Code changes (ADR-0026 D9).
package claudeoauth

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// MaxCredentialBytes bounds a credential document. Claude Code's files are
// a few kilobytes; the secret store takes 64 KiB.
const MaxCredentialBytes = 48 << 10

// Credential is a full login: the claudeAiOauth block of Claude Code's
// .credentials.json and the oauthAccount block of its .claude.json. The CLI
// hands it to smithd and the secret store keeps it; the refresh token never
// leaves smithd (ADR-0026 D3, D4).
type Credential struct {
	OAuth OAuth `json:"claudeAiOauth"`
	// Account is kept as Claude Code wrote it: the sandbox gets the same
	// block, and Smith reads only the fields of AccountInfo.
	Account json.RawMessage `json:"oauthAccount"`
}

// OAuth is the claudeAiOauth block. Times are milliseconds since the epoch,
// as Claude Code writes them.
type OAuth struct {
	AccessToken           string   `json:"accessToken"`
	RefreshToken          string   `json:"refreshToken,omitempty"`
	ExpiresAt             int64    `json:"expiresAt"`
	RefreshTokenExpiresAt int64    `json:"refreshTokenExpiresAt,omitempty"`
	Scopes                []string `json:"scopes"`
	SubscriptionType      string   `json:"subscriptionType,omitempty"`
	RateLimitTier         string   `json:"rateLimitTier,omitempty"`
}

// AccessExpiry is when the access token stops working.
func (o OAuth) AccessExpiry() time.Time { return time.UnixMilli(o.ExpiresAt) }

// LoginExpiry is the fixed end of the login, which no refresh moves
// (spike S3); zero when Claude Code did not record it.
func (o OAuth) LoginExpiry() time.Time {
	if o.RefreshTokenExpiresAt <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(o.RefreshTokenExpiresAt)
}

// Account is the part of oauthAccount Smith reads.
type Account struct {
	AccountUUID      string `json:"accountUuid"`
	OrganizationUUID string `json:"organizationUuid"`
	EmailAddress     string `json:"emailAddress"`
	OrganizationName string `json:"organizationName"`
	OrganizationType string `json:"organizationType"`
}

// FromFiles builds a credential from the two files `claude auth login`
// leaves in its config directory: .credentials.json and .claude.json.
func FromFiles(credentialsJSON, configJSON []byte) (*Credential, error) {
	var creds struct {
		OAuth *OAuth `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(credentialsJSON, &creds); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "Claude Code's .credentials.json is not JSON")
	}
	if creds.OAuth == nil {
		return nil, ops.New(ops.CategoryInvalidInput, "Claude Code's .credentials.json holds no claude.ai login (claudeAiOauth)")
	}
	var config struct {
		Account json.RawMessage `json:"oauthAccount"`
	}
	if err := json.Unmarshal(configJSON, &config); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "Claude Code's .claude.json is not JSON")
	}
	c := &Credential{OAuth: *creds.OAuth, Account: config.Account}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Parse reads a credential document and validates it.
func Parse(b []byte) (*Credential, error) {
	if len(b) > MaxCredentialBytes {
		return nil, ops.New(ops.CategoryInvalidInput, "the login credential exceeds the size limit")
	}
	var c Credential
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&c); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "the login credential is not a Claude Code login document")
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Validate checks that the credential is a complete claude.ai login: both
// tokens, an expiry, and an oauthAccount that names the account and the
// organization.
func (c *Credential) Validate() error {
	o := c.OAuth
	if o.AccessToken == "" || o.RefreshToken == "" {
		return ops.New(ops.CategoryInvalidInput, "the login has no access or refresh token; only a full claude.ai login can be added (a token from `claude setup-token` needs --credential setup-token)")
	}
	for _, s := range []string{o.AccessToken, o.RefreshToken, o.SubscriptionType, o.RateLimitTier} {
		if strings.ContainsAny(s, "\x00\r\n") {
			return ops.New(ops.CategoryInvalidInput, "the login credential contains control characters")
		}
	}
	if o.ExpiresAt <= 0 {
		return ops.New(ops.CategoryInvalidInput, "the login has no access token expiry")
	}
	a, err := c.AccountInfo()
	if err != nil {
		return err
	}
	if a.AccountUUID == "" || a.OrganizationUUID == "" {
		return ops.New(ops.CategoryInvalidInput, "the login's oauthAccount names no account or organization")
	}
	return nil
}

// AccountInfo reads the fields Smith needs from the oauthAccount block.
func (c *Credential) AccountInfo() (Account, error) {
	var a Account
	if len(bytes.TrimSpace(c.Account)) == 0 || bytes.Equal(bytes.TrimSpace(c.Account), []byte("null")) {
		return a, ops.New(ops.CategoryInvalidInput, "the login has no oauthAccount; Claude Code writes it to .claude.json at login")
	}
	if err := json.Unmarshal(c.Account, &a); err != nil {
		return a, ops.Wrap(ops.CategoryInvalidInput, err, "the login's oauthAccount is not an object")
	}
	return a, nil
}

// SandboxCredentials is the .credentials.json a sandbox gets: the access
// token and what Claude Code reads next to it, never the refresh token
// (ADR-0026 D4). Without a refresh token Claude Code never tries to refresh
// and leaves the file alone (spike S1).
func (c *Credential) SandboxCredentials() ([]byte, error) {
	o := c.OAuth
	o.RefreshToken, o.RefreshTokenExpiresAt = "", 0
	b, err := json.Marshal(map[string]OAuth{"claudeAiOauth": o}) //nolint:gosec // G117: the field carries a credential on purpose: the file is written for the agent
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot encode the sandbox credential")
	}
	return append(b, '\n'), nil
}

// Marshal encodes the credential for the secret store.
func (c *Credential) Marshal() ([]byte, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot encode the login credential")
	}
	return b, nil
}
