-- Token usage over time, for every profile type (ADR-0026 D6).
--
-- smithd sums what Claude Code's OpenTelemetry exporter reports (delta
-- sums) into buckets per sandbox, profile and model: one row per minute,
-- rolled up into one row per day after thirty days. The sandbox, its name
-- and its project are copied in, so the history outlives `smith destroy`.
-- No attribute of the exporter's that names a person is stored.
CREATE TABLE agent_usage (
    bucket                TEXT NOT NULL,
    span                  TEXT NOT NULL,
    sandbox_id            TEXT NOT NULL,
    sandbox_name          TEXT NOT NULL DEFAULT '',
    project_id            TEXT NOT NULL DEFAULT '',
    profile_id            TEXT NOT NULL DEFAULT '',
    model                 TEXT NOT NULL DEFAULT '',
    input_tokens          INTEGER NOT NULL DEFAULT 0,
    output_tokens         INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens     INTEGER NOT NULL DEFAULT 0,
    cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
    cost_usd              REAL NOT NULL DEFAULT 0,
    active_seconds        REAL NOT NULL DEFAULT 0,
    PRIMARY KEY (bucket, span, sandbox_id, profile_id, model)
);
