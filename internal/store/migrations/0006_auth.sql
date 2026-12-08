-- Auth profiles, routes, trusted projects with grants, session auth bindings
-- and agent executions (pre-v1 auth, ADR-0011, ADR-0012). Additive: sessions
-- gain a trusted project id; existing rows keep '' (auth-unconfigured).
CREATE TABLE routes (
    id                TEXT PRIMARY KEY,
    protocol          TEXT NOT NULL,
    base_url          TEXT NOT NULL,
    transport         TEXT NOT NULL DEFAULT 'https',
    upstream_declared TEXT NOT NULL DEFAULT '',
    trust_domain      TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);

CREATE TABLE route_models (
    route_id TEXT NOT NULL REFERENCES routes(id) ON DELETE CASCADE,
    role     TEXT NOT NULL,
    model    TEXT NOT NULL,
    PRIMARY KEY (route_id, role)
);

CREATE TABLE auth_profiles (
    id                TEXT PRIMARY KEY,
    alias             TEXT NOT NULL,
    type              TEXT NOT NULL,
    account_label     TEXT NOT NULL DEFAULT '',
    identity_status   TEXT NOT NULL DEFAULT 'unknown',
    identity_source   TEXT NOT NULL DEFAULT '',
    identity_at       TEXT,
    route_id          TEXT REFERENCES routes(id),
    secret_ref        TEXT NOT NULL,
    secret_generation INTEGER NOT NULL DEFAULT 0,
    metadata_revision INTEGER NOT NULL DEFAULT 1,
    enabled           INTEGER NOT NULL DEFAULT 1,
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL,
    removed_at        TEXT
);
-- One live alias at a time; tombstones keep their alias for the audit trail.
CREATE UNIQUE INDEX idx_auth_profiles_alias_live ON auth_profiles(alias) WHERE removed_at IS NULL;

CREATE TABLE auth_defaults (
    agent      TEXT PRIMARY KEY,
    profile_id TEXT NOT NULL REFERENCES auth_profiles(id),
    updated_at TEXT NOT NULL
);

CREATE TABLE projects (
    id                     TEXT PRIMARY KEY,
    name                   TEXT NOT NULL UNIQUE,
    trust_domain           TEXT NOT NULL DEFAULT '',
    policy_revision        INTEGER NOT NULL DEFAULT 1,
    approved_config_digest TEXT NOT NULL DEFAULT '',
    approved_config        TEXT NOT NULL DEFAULT '',
    created_at             TEXT NOT NULL,
    updated_at             TEXT NOT NULL
);

CREATE TABLE project_grants (
    project_id       TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    agent            TEXT NOT NULL,
    profile_id       TEXT NOT NULL REFERENCES auth_profiles(id),
    profile_revision INTEGER NOT NULL,
    is_default       INTEGER NOT NULL DEFAULT 0,
    created_at       TEXT NOT NULL,
    PRIMARY KEY (project_id, agent, profile_id)
);

CREATE TABLE session_auth_bindings (
    session_id      TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    agent           TEXT NOT NULL,
    profile_id      TEXT NOT NULL,
    source          TEXT NOT NULL,
    policy_revision INTEGER NOT NULL DEFAULT 0,
    config_digest   TEXT NOT NULL DEFAULT '',
    updated_at      TEXT NOT NULL
);

CREATE TABLE agent_executions (
    id                TEXT PRIMARY KEY,
    session_id        TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    native_id         TEXT NOT NULL DEFAULT '',
    profile_id        TEXT NOT NULL DEFAULT '',
    profile_revision  INTEGER NOT NULL DEFAULT 0,
    secret_generation INTEGER NOT NULL DEFAULT 0,
    phase             TEXT NOT NULL,
    operation_id      TEXT NOT NULL DEFAULT '',
    auth_evidence     TEXT NOT NULL DEFAULT '',
    started_at        TEXT,
    ended_at          TEXT,
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);
CREATE INDEX idx_agent_executions_session ON agent_executions(session_id, created_at);

ALTER TABLE sessions ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
