package store

import (
	"context"
	"encoding/json"
	"time"
)

// GitForge is the forge-side metadata of a git-forge auth profile
// (ADR-0015 Decision 2). It never carries the token.
type GitForge struct {
	ProfileID   string    `json:"profile_id"`
	Host        string    `json:"host"`
	Forge       string    `json:"forge"`
	Owner       string    `json:"owner,omitempty"`
	Username    string    `json:"username"`
	Repos       []string  `json:"repos"`
	Permissions []string  `json:"permissions"`
	ExpiresAt   time.Time `json:"expires_at"`
	// GitName and GitEmail are the commit identity of the profile
	// (ADR-0021 D1); both empty when it has none.
	GitName  string `json:"git_name,omitempty"`
	GitEmail string `json:"git_email,omitempty"`
	// SigningPublicKey is the public half of the profile's commit signing
	// key (ADR-0035 D1), empty for none; the private half is in the secret
	// store at SigningGeneration. SigningKeyID and SigningRegisteredAt
	// record a registration smith made on the forge account; both zero
	// when the key was never registered through the token.
	SigningPublicKey    string    `json:"signing_public_key,omitempty"`
	SigningGeneration   int       `json:"signing_generation,omitempty"`
	SigningKeyID        string    `json:"signing_key_id,omitempty"`
	SigningRegisteredAt time.Time `json:"signing_registered_at,omitempty"`
}

// GrantAgentAny is the agent value of a grant that applies to the sandbox
// as a whole rather than to one agent adapter; git-forge grants use it.
const GrantAgentAny = "*"

func jsonList(list []string) string {
	if list == nil {
		list = []string{}
	}
	b, _ := json.Marshal(list)
	return string(b)
}

func parseJSONList(s string) []string {
	var out []string
	if json.Unmarshal([]byte(s), &out) != nil || out == nil {
		return []string{}
	}
	return out
}

// PutGitForge inserts or replaces the forge metadata of a profile.
func (s *Store) PutGitForge(ctx context.Context, g *GitForge) error {
	registered := ""
	if !g.SigningRegisteredAt.IsZero() {
		registered = formatTime(g.SigningRegisteredAt)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO auth_git_forge (profile_id, host, forge, owner, username, repos, permissions, expires_at, git_name, git_email,
		signing_public_key, signing_generation, signing_key_id, signing_registered_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(profile_id) DO UPDATE SET host = excluded.host, forge = excluded.forge, owner = excluded.owner, username = excluded.username,
		repos = excluded.repos, permissions = excluded.permissions, expires_at = excluded.expires_at, git_name = excluded.git_name, git_email = excluded.git_email,
		signing_public_key = excluded.signing_public_key, signing_generation = excluded.signing_generation, signing_key_id = excluded.signing_key_id, signing_registered_at = excluded.signing_registered_at`,
		g.ProfileID, g.Host, g.Forge, g.Owner, g.Username, jsonList(g.Repos), jsonList(g.Permissions), formatTime(g.ExpiresAt), g.GitName, g.GitEmail,
		g.SigningPublicKey, g.SigningGeneration, g.SigningKeyID, registered)
	return wrap(err, "git-forge metadata of profile "+g.ProfileID)
}

// GetGitForge loads the forge metadata of a profile; not_found when the
// profile is not a git-forge profile.
func (s *Store) GetGitForge(ctx context.Context, profileID string) (*GitForge, error) {
	var g GitForge
	var repos, perms, expires, registered string
	err := s.db.QueryRowContext(ctx, `SELECT profile_id, host, forge, owner, username, repos, permissions, expires_at, git_name, git_email,
		signing_public_key, signing_generation, signing_key_id, signing_registered_at FROM auth_git_forge WHERE profile_id = ?`, profileID).
		Scan(&g.ProfileID, &g.Host, &g.Forge, &g.Owner, &g.Username, &repos, &perms, &expires, &g.GitName, &g.GitEmail,
			&g.SigningPublicKey, &g.SigningGeneration, &g.SigningKeyID, &registered)
	if err != nil {
		return nil, wrap(err, "git-forge metadata of profile "+profileID)
	}
	g.Repos = parseJSONList(repos)
	g.Permissions = parseJSONList(perms)
	g.ExpiresAt = parseTime(expires)
	if registered != "" {
		g.SigningRegisteredAt = parseTime(registered)
	}
	return &g, nil
}

// ProjectsGrantingProfile lists the ids of projects that hold any grant of
// the profile, for re-staging a rotated git credential into their running
// sandboxes.
func (s *Store) ProjectsGrantingProfile(ctx context.Context, profileID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT project_id FROM project_grants WHERE profile_id = ? ORDER BY project_id`, profileID)
	if err != nil {
		return nil, wrap(err, "project grants")
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrap(err, "project grants")
		}
		out = append(out, id)
	}
	return out, wrap(rows.Err(), "project grants")
}
