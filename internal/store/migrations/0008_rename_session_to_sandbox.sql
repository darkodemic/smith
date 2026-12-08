-- Rename the session object to sandbox (ADR-0015).
--
-- The word collided with the coding agent's own sessions, which the registry
-- keeps under native_session_id and which this migration deliberately leaves
-- alone. Docker labels are not touched either: they cannot be changed on a
-- volume that already holds the operator's work, so smith.session stays as an
-- on-disk value with a renamed constant in the code.
--
-- SQLite rewrites the foreign key clauses of child tables when a parent is
-- renamed, and carries indexes across a column rename, so no index is
-- recreated here.

ALTER TABLE sessions RENAME TO sandboxes;
ALTER TABLE session_locks RENAME TO sandbox_locks;
ALTER TABLE session_auth_bindings RENAME TO sandbox_auth_bindings;
ALTER TABLE session_config_bindings RENAME TO sandbox_config_bindings;

ALTER TABLE runs RENAME COLUMN session_id TO sandbox_id;
ALTER TABLE agent_bindings RENAME COLUMN session_id TO sandbox_id;
ALTER TABLE operations RENAME COLUMN session_id TO sandbox_id;
ALTER TABLE sandbox_locks RENAME COLUMN session_id TO sandbox_id;
ALTER TABLE terminal_bindings RENAME COLUMN session_id TO sandbox_id;
ALTER TABLE access_bindings RENAME COLUMN session_id TO sandbox_id;
ALTER TABLE device_key_grants RENAME COLUMN session_id TO sandbox_id;
ALTER TABLE port_leases RENAME COLUMN session_id TO sandbox_id;
ALTER TABLE sandbox_auth_bindings RENAME COLUMN session_id TO sandbox_id;
ALTER TABLE agent_executions RENAME COLUMN session_id TO sandbox_id;
ALTER TABLE sandbox_config_bindings RENAME COLUMN session_id TO sandbox_id;
ALTER TABLE agentconfig_operations RENAME COLUMN session_id TO sandbox_id;

-- A device key that was granted to every sandbox carries the scope as data.
UPDATE device_keys SET scope = 'all-sandboxes' WHERE scope = 'all-sessions';
