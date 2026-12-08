-- Which agent setup a sandbox gets (ADR-0025 D4, D8). An empty pinned
-- revision follows the setup's current revision through its live tree; a
-- pinned one mounts that revision. home_conflicts lists the home entries the
-- last start could not link because the sandbox has its own file there.
-- A setup with bound sandboxes cannot be removed without unbinding them
-- first, hence no cascade from agent_setups.
CREATE TABLE sandbox_setups (
    sandbox_id       TEXT PRIMARY KEY REFERENCES sandboxes(id) ON DELETE CASCADE,
    setup            TEXT NOT NULL REFERENCES agent_setups(name),
    pinned_revision  TEXT NOT NULL DEFAULT '',
    applied_revision TEXT NOT NULL DEFAULT '',
    home_conflicts   TEXT NOT NULL DEFAULT '[]',
    source           TEXT NOT NULL DEFAULT '',
    updated_at       TEXT NOT NULL
);

CREATE INDEX sandbox_setups_by_setup ON sandbox_setups(setup);
