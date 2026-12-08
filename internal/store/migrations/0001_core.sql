-- Core registry: sessions, runs, agent bindings, operation journal and locks.
CREATE TABLE sessions (
    id                     TEXT PRIMARY KEY,
    name                   TEXT NOT NULL UNIQUE,
    project                TEXT NOT NULL DEFAULT '',
    backend                TEXT NOT NULL,
    profile                TEXT NOT NULL,
    network                TEXT NOT NULL,
    image_ref              TEXT NOT NULL,
    image_digest           TEXT NOT NULL DEFAULT '',
    workspace_volume       TEXT NOT NULL,
    home_volume            TEXT NOT NULL,
    cache_volume           TEXT NOT NULL DEFAULT '',
    desired_runtime_state  TEXT NOT NULL,
    observed_runtime_state TEXT NOT NULL,
    policy                 TEXT NOT NULL DEFAULT '{}',
    created_at             TEXT NOT NULL,
    updated_at             TEXT NOT NULL
);

CREATE TABLE runs (
    id               TEXT PRIMARY KEY,
    session_id       TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    runtime_id       TEXT NOT NULL DEFAULT '',
    started_at       TEXT NOT NULL,
    stopped_at       TEXT,
    effective_policy TEXT NOT NULL DEFAULT '{}',
    versions         TEXT NOT NULL DEFAULT '{}',
    exit_code        INTEGER,
    oom_killed       INTEGER NOT NULL DEFAULT 0,
    unclean_stop     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX runs_session_idx ON runs(session_id, started_at);

CREATE TABLE agent_bindings (
    session_id           TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    adapter              TEXT NOT NULL,
    version              TEXT NOT NULL DEFAULT '',
    native_session_id    TEXT NOT NULL DEFAULT '',
    native_source        TEXT NOT NULL DEFAULT '',
    launch_config        TEXT NOT NULL DEFAULT '{}',
    desired_agent_state  TEXT NOT NULL,
    observed_agent_state TEXT NOT NULL,
    updated_at           TEXT NOT NULL
);

-- Operations are kept after a session is deleted, so there is no foreign key.
-- idempotency_key is NULL when the caller supplied none; SQLite UNIQUE allows
-- multiple NULLs.
CREATE TABLE operations (
    id              TEXT PRIMARY KEY,
    kind            TEXT NOT NULL,
    session_id      TEXT NOT NULL DEFAULT '',
    principal       TEXT NOT NULL DEFAULT '',
    idempotency_key TEXT UNIQUE,
    state           TEXT NOT NULL,
    request         TEXT NOT NULL DEFAULT '{}',
    result          TEXT,
    error           TEXT,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    deadline        TEXT
);
CREATE INDEX operations_session_idx ON operations(session_id, created_at);

CREATE TABLE session_locks (
    session_id  TEXT PRIMARY KEY,
    holder      TEXT NOT NULL,
    acquired_at TEXT NOT NULL,
    expires_at  TEXT NOT NULL
);
