-- Claude subscription logins (ADR-0026 D1, D2).
--
-- A claude-subscription profile holds one of two credential forms: a full
-- claude.ai login (`login`) that smithd refreshes, or the long-lived token
-- of `claude setup-token` (`setup-token`), which is all Smith knew before.
-- Every existing subscription profile is a setup-token; other types leave
-- the column empty.
ALTER TABLE auth_profiles ADD COLUMN credential TEXT NOT NULL DEFAULT '';
UPDATE auth_profiles SET credential = 'setup-token' WHERE type = 'claude-subscription';

-- The identity Anthropic reported for a login and the expiries Smith shows
-- without reading the secret. The identity key is the account and the
-- organization together: one email may belong to several organizations,
-- and one organization holds several accounts. Secret bytes never enter
-- this table.
CREATE TABLE auth_claude_login (
    profile_id        TEXT PRIMARY KEY REFERENCES auth_profiles(id) ON DELETE CASCADE,
    account_uuid      TEXT NOT NULL,
    organization_uuid TEXT NOT NULL,
    email             TEXT NOT NULL DEFAULT '',
    organization_name TEXT NOT NULL DEFAULT '',
    organization_type TEXT NOT NULL DEFAULT '',
    subscription_type TEXT NOT NULL DEFAULT '',
    rate_limit_tier   TEXT NOT NULL DEFAULT '',
    access_expires_at TEXT NOT NULL,
    login_expires_at  TEXT,
    verified_at       TEXT NOT NULL
);
