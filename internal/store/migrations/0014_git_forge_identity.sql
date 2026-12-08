-- The commit identity of a git-forge profile (ADR-0021 D1): the name and
-- email the sandbox's repositories with a remote on the profile's host
-- commit under. Both empty means the profile carries no identity. Not a
-- secret. Additive: existing profiles have none.
ALTER TABLE auth_git_forge ADD COLUMN git_name TEXT NOT NULL DEFAULT '';
ALTER TABLE auth_git_forge ADD COLUMN git_email TEXT NOT NULL DEFAULT '';
