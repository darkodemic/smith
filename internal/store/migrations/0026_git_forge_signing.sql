-- The commit signing key of a git-forge profile (ADR-0035 D1). The public
-- key line is forge metadata; the private key lives in the secret store
-- under the profile's signing reference at signing_generation. signing_key_id
-- and signing_registered_at record the registration smith made on the forge
-- account; both empty when the operator added the key by hand or not yet.
-- Not secrets. Additive: existing profiles have no key.
ALTER TABLE auth_git_forge ADD COLUMN signing_public_key TEXT NOT NULL DEFAULT '';
ALTER TABLE auth_git_forge ADD COLUMN signing_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE auth_git_forge ADD COLUMN signing_key_id TEXT NOT NULL DEFAULT '';
ALTER TABLE auth_git_forge ADD COLUMN signing_registered_at TEXT NOT NULL DEFAULT '';
