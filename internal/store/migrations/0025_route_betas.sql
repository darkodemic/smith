-- Gateway route option (T-0027): whether a launch through the route sets
-- CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1, which keeps Claude Code's beta
-- fields and headers away from an upstream that refuses them (Bedrock
-- behind LiteLLM answers "Extra inputs are not permitted"). The column is
-- route metadata outside the profile's metadata revision: it changes what
-- the agent sends, not whom it trusts.
ALTER TABLE routes ADD COLUMN disable_experimental_betas INTEGER NOT NULL DEFAULT 0;
