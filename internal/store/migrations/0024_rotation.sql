-- Account rotation (ADR-0026 D8).
--
-- Rotation is on for every project unless the project turns it off
-- (operator, 2026-10-23: granting accounts to a project already says they
-- are to be used); a project without a row rotates. A sandbox may set its
-- own on or off over the project's. The pool is the login profiles granted
-- to the project whose rotation column is on. The column lives on the login
-- row, outside the profile's metadata revision, so turning a profile out of
-- rotation does not void its grants.
ALTER TABLE auth_claude_login ADD COLUMN rotation INTEGER NOT NULL DEFAULT 1;

CREATE TABLE project_rotation (
    project_id    TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    enabled       INTEGER NOT NULL DEFAULT 1,
    auto_continue INTEGER NOT NULL DEFAULT 1,
    strategy      TEXT NOT NULL DEFAULT 'best',
    updated_at    TEXT NOT NULL
);

-- Rotation's state of one sandbox: its own setting ('on', 'off', or ''
-- for the project's), its last move, which the anti-flap guards compare
-- against, the automatic "continue": how many ran in a row without a turn
-- that ended normally and when rotation gave up, the reset it waits for
-- when every account is at its limit, and the last move that failed.
CREATE TABLE sandbox_rotation (
    sandbox_id    TEXT PRIMARY KEY REFERENCES sandboxes(id) ON DELETE CASCADE,
    setting       TEXT NOT NULL DEFAULT '',
    from_profile  TEXT NOT NULL DEFAULT '',
    to_profile    TEXT NOT NULL DEFAULT '',
    moved_at      TEXT,
    move_trigger  TEXT NOT NULL DEFAULT '',
    left_headroom REAL,
    left_recovery TEXT,
    continues     INTEGER NOT NULL DEFAULT 0,
    halted_at     TEXT,
    waiting_until TEXT,
    waiting_for   TEXT NOT NULL DEFAULT '',
    last_error    TEXT NOT NULL DEFAULT '',
    failed_at     TEXT,
    updated_at    TEXT NOT NULL
);
