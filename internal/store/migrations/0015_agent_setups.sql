-- Agent setups (ADR-0025): named bundles of the operator's agent
-- configuration. File content lives in the blob directory of the state dir;
-- these rows hold the setup, its owner and immutable revision manifests.
-- Additive: the ACP-1.0 tables stay until the step that retires them.
CREATE TABLE agent_setups (
    name             TEXT PRIMARY KEY,
    owner            TEXT NOT NULL,
    origin           TEXT NOT NULL,
    mode             TEXT NOT NULL,
    current_revision TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL
);

CREATE TABLE agent_setup_revisions (
    id         TEXT PRIMARY KEY,
    setup      TEXT NOT NULL REFERENCES agent_setups(name) ON DELETE CASCADE,
    manifest   TEXT NOT NULL,
    files      INTEGER NOT NULL,
    bytes      INTEGER NOT NULL,
    created_at TEXT NOT NULL
);

CREATE INDEX agent_setup_revisions_by_setup ON agent_setup_revisions(setup, created_at);

-- The default setup of new sandboxes; scope 'global' is the only row today.
CREATE TABLE agent_setup_defaults (
    scope      TEXT PRIMARY KEY,
    setup      TEXT NOT NULL REFERENCES agent_setups(name) ON DELETE CASCADE,
    updated_at TEXT NOT NULL
);
