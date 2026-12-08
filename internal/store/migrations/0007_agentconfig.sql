-- Agent configuration profiles (ACP-1.0): declared profiles, defaults,
-- registered sources with owner and origin, immutable captures and
-- revisions, per-session config bindings and the config operation journal.
-- Additive; existing sessions have no binding (legacy-unmanaged).
CREATE TABLE agentconfig_profiles (
    name       TEXT PRIMARY KEY,
    agent      TEXT NOT NULL,
    spec       TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE agentconfig_defaults (
    agent      TEXT PRIMARY KEY,
    profile    TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE agentconfig_sources (
    id         TEXT PRIMARY KEY,
    alias      TEXT NOT NULL,
    agent      TEXT NOT NULL,
    owner      TEXT NOT NULL,
    origin     TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE (alias, owner, origin)
);

CREATE TABLE agentconfig_captures (
    id            TEXT PRIMARY KEY,
    source_id     TEXT NOT NULL REFERENCES agentconfig_sources(id),
    profile       TEXT NOT NULL,
    manifest      TEXT NOT NULL,
    filter_digest TEXT NOT NULL,
    created_at    TEXT NOT NULL
);

CREATE TABLE agentconfig_revisions (
    id         TEXT PRIMARY KEY,
    profile    TEXT NOT NULL,
    capture_id TEXT,
    manifest   TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE session_config_bindings (
    session_id      TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    agent           TEXT NOT NULL,
    profile         TEXT NOT NULL,
    selection       TEXT NOT NULL DEFAULT '',
    active_revision TEXT NOT NULL DEFAULT '',
    staged_revision TEXT NOT NULL DEFAULT '',
    generation      INTEGER NOT NULL DEFAULT 0,
    inventory       TEXT NOT NULL DEFAULT '{}',
    updated_at      TEXT NOT NULL
);

CREATE TABLE agentconfig_operations (
    id                  TEXT PRIMARY KEY,
    session_id          TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    kind                TEXT NOT NULL,
    plan                TEXT NOT NULL,
    expected_generation INTEGER NOT NULL,
    status              TEXT NOT NULL,
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL
);
CREATE INDEX idx_agentconfig_operations_session ON agentconfig_operations(session_id, created_at);
