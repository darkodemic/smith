-- OAuth grants of the MCP servers a setup reaches through smithd's gateway
-- (ADR-0025 D10). The tokens and a client secret live in the secret store
-- under secret_ref; these rows hold where to refresh them and how. status is
-- 'active' or 'expired' (the authorization server refused the refresh token
-- and only a new login helps). A grant goes with its setup.
CREATE TABLE agent_setup_grants (
    setup          TEXT NOT NULL REFERENCES agent_setups(name) ON DELETE CASCADE,
    server         TEXT NOT NULL,
    resource       TEXT NOT NULL,
    url            TEXT NOT NULL,
    issuer         TEXT NOT NULL,
    token_endpoint TEXT NOT NULL,
    client_id      TEXT NOT NULL,
    auth_method    TEXT NOT NULL,
    scope          TEXT NOT NULL DEFAULT '',
    secret_ref     TEXT NOT NULL,
    expires_at     TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL,
    last_error     TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL,
    updated_at     TEXT NOT NULL,
    PRIMARY KEY (setup, server)
);
