-- Usage windows of Claude subscription logins and the rate-limit state of
-- sandboxes (ADR-0026 D5, D7).
--
-- smithd is the only collector, per profile: it polls Anthropic's usage
-- endpoint within a budget and takes the session and weekly windows the
-- sandboxes' statusline reports in between. windows is a JSON list; each
-- entry carries where it came from and when.
CREATE TABLE auth_claude_usage (
    profile_id      TEXT PRIMARY KEY REFERENCES auth_profiles(id) ON DELETE CASCADE,
    windows         TEXT NOT NULL DEFAULT '[]',
    polled_at       TEXT,
    passive_at      TEXT,
    poll_error      TEXT NOT NULL DEFAULT '',
    poll_error_at   TEXT,
    next_poll_at    TEXT,
    backoff_seconds INTEGER NOT NULL DEFAULT 0
);

-- A sandbox whose agent stopped a turn at a usage limit (StopFailure with
-- rate_limit). The row goes away with the next turn that ends normally.
CREATE TABLE sandbox_limits (
    sandbox_id TEXT PRIMARY KEY REFERENCES sandboxes(id) ON DELETE CASCADE,
    profile_id TEXT NOT NULL,
    limited_at TEXT NOT NULL,
    resets_at  TEXT,
    reason     TEXT NOT NULL
);
