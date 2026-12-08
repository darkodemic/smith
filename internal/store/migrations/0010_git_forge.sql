-- git-forge auth profiles (ADR-0015 Decision 2, milestone M10a).
--
-- A git-forge profile is an auth profile whose secret is a forge token for
-- git and gh rather than an agent's inference credential. The profile row
-- stays in auth_profiles (same secret store, same grants, same tombstones);
-- this table carries the forge-side metadata that `auth inspect`, `auth
-- check`, the template URL on `auth import` and the staged credential need.
-- Secret bytes never enter it. repos and permissions are JSON arrays of
-- strings ("owner/name" and "key=level").
CREATE TABLE auth_git_forge (
    profile_id  TEXT PRIMARY KEY REFERENCES auth_profiles(id) ON DELETE CASCADE,
    host        TEXT NOT NULL,
    forge       TEXT NOT NULL,
    owner       TEXT NOT NULL DEFAULT '',
    username    TEXT NOT NULL,
    repos       TEXT NOT NULL DEFAULT '[]',
    permissions TEXT NOT NULL DEFAULT '[]',
    expires_at  TEXT NOT NULL
);

-- A git token serves the sandbox as a whole (git and gh run under any
-- process), not one agent adapter. Such a grant is stored in project_grants
-- with agent = '*'; the primary key (project_id, agent, profile_id) already
-- admits it and the resolver ignores '*' when it selects an agent's
-- credential. No schema change is needed for that.

-- A project may declare that its git token must carry the Workflows
-- permission (pushes that change .github/workflows fail without it);
-- `project auth allow` then refuses a git-forge profile created without
-- --allow-workflows. Existing projects keep 0.
ALTER TABLE projects ADD COLUMN requires_workflows INTEGER NOT NULL DEFAULT 0;
