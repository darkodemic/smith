package store

import (
	"context"
	"database/sql"
	"time"
)

// ClaudeLogin is the identity and the expiries of a Claude subscription
// login (ADR-0026 D2). It never carries a token.
type ClaudeLogin struct {
	ProfileID        string    `json:"profile_id"`
	AccountUUID      string    `json:"account_uuid"`
	OrganizationUUID string    `json:"organization_uuid"`
	Email            string    `json:"email,omitempty"`
	OrganizationName string    `json:"organization_name,omitempty"`
	OrganizationType string    `json:"organization_type,omitempty"`
	SubscriptionType string    `json:"subscription_type,omitempty"`
	RateLimitTier    string    `json:"rate_limit_tier,omitempty"`
	AccessExpiresAt  time.Time `json:"access_expires_at"`
	// LoginExpiresAt is the fixed end of the login; nil when Claude Code
	// did not record it.
	LoginExpiresAt *time.Time `json:"login_expires_at,omitempty"`
	VerifiedAt     time.Time  `json:"verified_at"`
	// RefreshedAt is the last successful refresh by smithd.
	RefreshedAt *time.Time `json:"refreshed_at,omitempty"`
	// RefreshErrorCode and RefreshError describe the last failed refresh
	// since the last success: the RFC 6749 code when Anthropic sent one,
	// and the message.
	RefreshErrorCode string     `json:"refresh_error_code,omitempty"`
	RefreshError     string     `json:"refresh_error,omitempty"`
	RefreshErrorAt   *time.Time `json:"refresh_error_at,omitempty"`
}

const claudeLoginColumns = `profile_id, account_uuid, organization_uuid, email, organization_name, organization_type, subscription_type,
	rate_limit_tier, access_expires_at, login_expires_at, verified_at, refreshed_at, refresh_error_code, refresh_error, refresh_error_at`

func scanClaudeLogin(r rowScanner) (*ClaudeLogin, error) {
	var l ClaudeLogin
	var access, verified string
	var login, refreshed, errAt sql.NullString
	if err := r.Scan(&l.ProfileID, &l.AccountUUID, &l.OrganizationUUID, &l.Email, &l.OrganizationName, &l.OrganizationType, &l.SubscriptionType,
		&l.RateLimitTier, &access, &login, &verified, &refreshed, &l.RefreshErrorCode, &l.RefreshError, &errAt); err != nil {
		return nil, err
	}
	l.AccessExpiresAt, l.VerifiedAt = parseTime(access), parseTime(verified)
	l.LoginExpiresAt, l.RefreshedAt, l.RefreshErrorAt = scanNullTime(login), scanNullTime(refreshed), scanNullTime(errAt)
	return &l, nil
}

// PutClaudeLogin inserts or replaces the login metadata of a profile.
func (s *Store) PutClaudeLogin(ctx context.Context, l *ClaudeLogin) error {
	return putClaudeLogin(ctx, s.db, l)
}

// CreateLoginProfile inserts a login profile and its login metadata in one
// transaction, so that neither exists without the other.
func (s *Store) CreateLoginProfile(ctx context.Context, p *AuthProfile, l *ClaudeLogin) error {
	return s.inTx(ctx, "auth profile "+p.Alias, func(tx *sql.Tx) error {
		if err := createAuthProfile(ctx, tx, p); err != nil {
			return err
		}
		return putClaudeLogin(ctx, tx, l)
	})
}

// UpdateLoginProfile stores a profile and its login metadata together, as a
// new login replaces both.
func (s *Store) UpdateLoginProfile(ctx context.Context, p *AuthProfile, l *ClaudeLogin) error {
	return s.inTx(ctx, "auth profile "+p.Alias, func(tx *sql.Tx) error {
		if err := updateAuthProfile(ctx, tx, p); err != nil {
			return err
		}
		return putClaudeLogin(ctx, tx, l)
	})
}

func (s *Store) inTx(ctx context.Context, what string, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, what)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return wrap(tx.Commit(), what)
}

func putClaudeLogin(ctx context.Context, db execer, l *ClaudeLogin) error {
	_, err := db.ExecContext(ctx, `INSERT INTO auth_claude_login (`+claudeLoginColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(profile_id) DO UPDATE SET account_uuid = excluded.account_uuid, organization_uuid = excluded.organization_uuid,
		email = excluded.email, organization_name = excluded.organization_name, organization_type = excluded.organization_type,
		subscription_type = excluded.subscription_type, rate_limit_tier = excluded.rate_limit_tier, access_expires_at = excluded.access_expires_at,
		login_expires_at = excluded.login_expires_at, verified_at = excluded.verified_at, refreshed_at = excluded.refreshed_at,
		refresh_error_code = excluded.refresh_error_code, refresh_error = excluded.refresh_error, refresh_error_at = excluded.refresh_error_at`,
		l.ProfileID, l.AccountUUID, l.OrganizationUUID, l.Email, l.OrganizationName, l.OrganizationType, l.SubscriptionType,
		l.RateLimitTier, formatTime(l.AccessExpiresAt), nullTime(l.LoginExpiresAt), formatTime(l.VerifiedAt), nullTime(l.RefreshedAt),
		l.RefreshErrorCode, l.RefreshError, nullTime(l.RefreshErrorAt))
	return wrap(err, "login metadata of profile "+l.ProfileID)
}

// GetClaudeLogin loads the login metadata of a profile; not_found when the
// profile holds no login.
func (s *Store) GetClaudeLogin(ctx context.Context, profileID string) (*ClaudeLogin, error) {
	l, err := scanClaudeLogin(s.db.QueryRowContext(ctx, `SELECT `+claudeLoginColumns+` FROM auth_claude_login WHERE profile_id = ?`, profileID))
	if err != nil {
		return nil, wrap(err, "login metadata of profile "+profileID)
	}
	return l, nil
}

// LiveClaudeLogins lists every live login profile with its login metadata,
// for smithd's refresh loop.
func (s *Store) LiveClaudeLogins(ctx context.Context) ([]*AuthProfile, []*ClaudeLogin, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+authProfileColumns+` FROM auth_profiles WHERE removed_at IS NULL AND credential = 'login' ORDER BY alias`)
	if err != nil {
		return nil, nil, wrap(err, "login profiles")
	}
	var profiles []*AuthProfile
	for rows.Next() {
		p, err := scanAuthProfile(rows)
		if err != nil {
			_ = rows.Close()
			return nil, nil, wrap(err, "login profiles")
		}
		profiles = append(profiles, p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, nil, wrap(err, "login profiles")
	}
	_ = rows.Close()
	var outP []*AuthProfile
	var outL []*ClaudeLogin
	for _, p := range profiles {
		l, err := s.GetClaudeLogin(ctx, p.ID)
		if ErrNotFound(err) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		outP, outL = append(outP, p), append(outL, l)
	}
	return outP, outL, nil
}

// LiveClaudeLoginsFor lists the live profiles whose login belongs to the
// account in the organization.
func (s *Store) LiveClaudeLoginsFor(ctx context.Context, accountUUID, organizationUUID string) ([]*AuthProfile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+authProfileColumns+` FROM auth_profiles WHERE removed_at IS NULL AND id IN
		(SELECT profile_id FROM auth_claude_login WHERE account_uuid = ? AND organization_uuid = ?) ORDER BY alias`, accountUUID, organizationUUID)
	if err != nil {
		return nil, wrap(err, "login profiles")
	}
	defer func() { _ = rows.Close() }()
	var out []*AuthProfile
	for rows.Next() {
		p, err := scanAuthProfile(rows)
		if err != nil {
			return nil, wrap(err, "login profiles")
		}
		out = append(out, p)
	}
	return out, wrap(rows.Err(), "login profiles")
}

// ActiveLoginExecutions lists the open agent executions whose profile holds
// a login, of one profile or, with an empty id, of all of them: the
// sandboxes a refreshed access token must reach. A launch that is still
// under way counts too, or a refresh in its last seconds would start the
// agent on a revoked token; failed and ended executions do not.
func (s *Store) ActiveLoginExecutions(ctx context.Context, profileID string) ([]*AgentExecution, error) {
	q := `SELECT ` + executionColumns + ` FROM agent_executions WHERE ended_at IS NULL AND phase NOT IN ('FAILED', 'ENDED')
		AND profile_id IN (SELECT id FROM auth_profiles WHERE credential = 'login' AND removed_at IS NULL)`
	args := []any{}
	if profileID != "" {
		q += ` AND profile_id = ?`
		args = append(args, profileID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY created_at`, args...)
	if err != nil {
		return nil, wrap(err, "agent executions")
	}
	defer func() { _ = rows.Close() }()
	var out []*AgentExecution
	for rows.Next() {
		e, err := scanExecution(rows)
		if err != nil {
			return nil, wrap(err, "agent executions")
		}
		out = append(out, e)
	}
	return out, wrap(rows.Err(), "agent executions")
}

// SetExecutionGeneration records the secret generation an execution now
// runs with. An environment credential is fixed for the life of the
// process, but a login is rewritten in place after every refresh.
func (s *Store) SetExecutionGeneration(ctx context.Context, id string, gen int, at time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE agent_executions SET secret_generation = ?, updated_at = ? WHERE id = ?`, gen, formatTime(at), id)
	if err != nil {
		return wrap(err, "agent execution "+id)
	}
	return requireRows(res, "agent execution "+id)
}
