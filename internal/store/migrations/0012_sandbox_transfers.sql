-- File transfers into and out of a sandbox (ADR-0016 F1). Metadata only:
-- direction, sandbox path, the base name on the host side, size, SHA-256 and
-- the transport that carried the bytes. Content never enters the registry.
-- Rows belong to their sandbox and go with it on purge, like the other
-- per-sandbox tables.
CREATE TABLE sandbox_transfers (
    id          TEXT PRIMARY KEY,
    sandbox_id  TEXT NOT NULL REFERENCES sandboxes(id) ON DELETE CASCADE,
    direction   TEXT NOT NULL CHECK (direction IN ('put', 'get')),
    remote_path TEXT NOT NULL,
    local_name  TEXT NOT NULL,
    bytes       INTEGER NOT NULL CHECK (bytes >= 0),
    sha256      TEXT NOT NULL,
    transport   TEXT NOT NULL,
    created_at  TEXT NOT NULL
);
CREATE INDEX sandbox_transfers_sandbox_idx ON sandbox_transfers(sandbox_id, created_at);
