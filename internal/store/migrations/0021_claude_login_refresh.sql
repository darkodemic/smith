-- Refresh state of Claude subscription logins (ADR-0026 D3).
--
-- smithd refreshes a login itself. It records when the last refresh
-- succeeded and what the last failure was; whether a login is quarantined
-- is read from the failure (an RFC 6749 invalid_grant) and is never stored
-- as a state of its own. A successful refresh or a new login clears the
-- failure.
ALTER TABLE auth_claude_login ADD COLUMN refreshed_at TEXT;
ALTER TABLE auth_claude_login ADD COLUMN refresh_error_code TEXT NOT NULL DEFAULT '';
ALTER TABLE auth_claude_login ADD COLUMN refresh_error TEXT NOT NULL DEFAULT '';
ALTER TABLE auth_claude_login ADD COLUMN refresh_error_at TEXT;
