-- Per-project defaults for new sandboxes (ADR-0018 D2): agent, model,
-- agent configuration profile, egress mode and memory limit, as a JSON
-- object. The daemon applies them in sandbox.create to the fields a request
-- leaves empty; an explicit flag always wins. Additive: existing projects
-- have no defaults.
ALTER TABLE projects ADD COLUMN create_defaults TEXT NOT NULL DEFAULT '{}';
