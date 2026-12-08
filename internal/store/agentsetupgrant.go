package store

import (
	"context"
	"time"
)

// Grant states.
const (
	GrantActive  = "active"
	GrantExpired = "expired"
)

// AgentSetupGrant is the OAuth grant of one MCP server of one setup
// (ADR-0025 D10). The tokens are in the secret store under SecretRef.
type AgentSetupGrant struct {
	Setup  string `json:"setup"`
	Server string `json:"server"`
	// Resource is the resource indicator the tokens were issued for and URL
	// the MCP server they are used with.
	Resource      string `json:"resource"`
	URL           string `json:"url"`
	Issuer        string `json:"issuer"`
	TokenEndpoint string `json:"token_endpoint"`
	ClientID      string `json:"client_id"`
	AuthMethod    string `json:"auth_method"`
	Scope         string `json:"scope,omitempty"`
	SecretRef     string `json:"-"`
	// ExpiresAt is when the current access token ends; zero when the
	// authorization server did not say.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	Status    string    `json:"status"`
	LastError string    `json:"last_error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

const grantColumns = `setup, server, resource, url, issuer, token_endpoint, client_id, auth_method, scope, secret_ref, expires_at, status, last_error, created_at, updated_at`

// PutAgentSetupGrant inserts or replaces a grant.
func (s *Store) PutAgentSetupGrant(ctx context.Context, g *AgentSetupGrant) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_setup_grants (`+grantColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(setup, server) DO UPDATE SET resource = excluded.resource, url = excluded.url, issuer = excluded.issuer,
			token_endpoint = excluded.token_endpoint, client_id = excluded.client_id, auth_method = excluded.auth_method,
			scope = excluded.scope, secret_ref = excluded.secret_ref, expires_at = excluded.expires_at, status = excluded.status,
			last_error = excluded.last_error, updated_at = excluded.updated_at`,
		g.Setup, g.Server, g.Resource, g.URL, g.Issuer, g.TokenEndpoint, g.ClientID, g.AuthMethod, g.Scope, g.SecretRef,
		formatOptionalTime(g.ExpiresAt), g.Status, g.LastError, formatTime(g.CreatedAt), formatTime(g.UpdatedAt))
	return wrap(err, "grant "+g.Setup+"/"+g.Server)
}

// GetAgentSetupGrant loads one grant.
func (s *Store) GetAgentSetupGrant(ctx context.Context, setup, server string) (*AgentSetupGrant, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM agent_setup_grants WHERE setup = ? AND server = ?`, setup, server)
	g, err := scanGrant(row.Scan)
	return g, wrap(err, "grant "+setup+"/"+server)
}

// ListAgentSetupGrants lists the grants of one setup, or of every setup when
// setup is empty.
func (s *Store) ListAgentSetupGrants(ctx context.Context, setup string) ([]*AgentSetupGrant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+grantColumns+` FROM agent_setup_grants WHERE ? = '' OR setup = ? ORDER BY setup, server`, setup, setup)
	if err != nil {
		return nil, wrap(err, "grants")
	}
	defer func() { _ = rows.Close() }()
	var out []*AgentSetupGrant
	for rows.Next() {
		g, err := scanGrant(rows.Scan)
		if err != nil {
			return nil, wrap(err, "grants")
		}
		out = append(out, g)
	}
	return out, wrap(rows.Err(), "grants")
}

// DeleteAgentSetupGrant removes a grant; a missing one is not an error.
func (s *Store) DeleteAgentSetupGrant(ctx context.Context, setup, server string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agent_setup_grants WHERE setup = ? AND server = ?`, setup, server)
	return wrap(err, "grant "+setup+"/"+server)
}

func scanGrant(scan func(...any) error) (*AgentSetupGrant, error) {
	var g AgentSetupGrant
	var expires, created, updated string
	if err := scan(&g.Setup, &g.Server, &g.Resource, &g.URL, &g.Issuer, &g.TokenEndpoint, &g.ClientID, &g.AuthMethod, &g.Scope,
		&g.SecretRef, &expires, &g.Status, &g.LastError, &created, &updated); err != nil {
		return nil, err
	}
	g.ExpiresAt, g.CreatedAt, g.UpdatedAt = parseTime(expires), parseTime(created), parseTime(updated)
	return &g, nil
}

func formatOptionalTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return formatTime(t)
}
