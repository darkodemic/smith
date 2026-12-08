-- Device key grants, loopback port leases and the access manifest generation.
CREATE TABLE device_key_grants (
    device_key_id TEXT NOT NULL REFERENCES device_keys(id) ON DELETE CASCADE,
    session_id    TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    created_at    TEXT NOT NULL,
    PRIMARY KEY (device_key_id, session_id)
);

CREATE TABLE port_leases (
    port       INTEGER PRIMARY KEY,
    session_id TEXT NOT NULL UNIQUE REFERENCES sessions(id) ON DELETE CASCADE,
    updated_at TEXT NOT NULL
);

CREATE TABLE access_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
