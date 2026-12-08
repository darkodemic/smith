-- Project repositories, the per-sandbox repository state and the task
-- hand-over (ADR-0015 Decisions 1 and 3, milestone M10b). Additive: existing
-- projects have no repositories, existing sandboxes no task.

-- The ordered repository list of a project. position is the order the
-- operator gave; exactly one row per project is the primary, whose
-- .smith.yaml the project reads (ADR-0015 Decision 0).
CREATE TABLE project_repos (
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    position   INTEGER NOT NULL,
    name       TEXT NOT NULL,
    url        TEXT NOT NULL,
    ref        TEXT NOT NULL DEFAULT '',
    is_primary INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (project_id, position),
    UNIQUE (project_id, name)
);

-- What a sandbox's workspace init did with each repository of its policy:
-- pending (never started), cloned, exists (already there at start), failed.
-- reason and warnings are what `smith-session-init workspace init` reported;
-- head is the checked-out commit, so a resume can prove it re-cloned nothing.
CREATE TABLE sandbox_repos (
    sandbox_id TEXT NOT NULL REFERENCES sandboxes(id) ON DELETE CASCADE,
    position   INTEGER NOT NULL,
    name       TEXT NOT NULL,
    url        TEXT NOT NULL,
    ref        TEXT NOT NULL DEFAULT '',
    is_primary INTEGER NOT NULL DEFAULT 0,
    status     TEXT NOT NULL DEFAULT 'pending',
    reason     TEXT NOT NULL DEFAULT '',
    warnings   TEXT NOT NULL DEFAULT '[]',
    head       TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL,
    PRIMARY KEY (sandbox_id, name)
);

-- The task text handed to the agent as the first prompt of a conversation.
-- It is not a secret, but it is operator content: it stays out of the
-- container environment and out of list output, and reaches the agent as a
-- file plus the launch argv (ADR-0015 Decision 3).
ALTER TABLE sandboxes ADD COLUMN task TEXT NOT NULL DEFAULT '';
ALTER TABLE sandboxes ADD COLUMN task_set_at TEXT;
ALTER TABLE sandboxes ADD COLUMN task_handed_at TEXT;
