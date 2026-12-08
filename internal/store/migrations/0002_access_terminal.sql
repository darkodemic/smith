-- Terminal and access bindings plus device keys.
CREATE TABLE terminal_bindings (
    session_id  TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    provider    TEXT NOT NULL,
    server_name TEXT NOT NULL DEFAULT '',
    socket_path TEXT NOT NULL DEFAULT '',
    pane_id     TEXT NOT NULL DEFAULT '',
    pane_title  TEXT NOT NULL DEFAULT '',
    updated_at  TEXT NOT NULL
);

CREATE TABLE access_bindings (
    session_id           TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    host_key_fingerprint TEXT NOT NULL DEFAULT '',
    endpoint_port        INTEGER NOT NULL DEFAULT 0,
    grant_generation     INTEGER NOT NULL DEFAULT 0,
    state                TEXT NOT NULL,
    updated_at           TEXT NOT NULL
);

CREATE TABLE device_keys (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    public_key  TEXT NOT NULL,
    fingerprint TEXT NOT NULL UNIQUE,
    scope       TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    revoked_at  TEXT
);
