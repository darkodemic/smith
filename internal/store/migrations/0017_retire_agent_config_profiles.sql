-- ACP-1.0 agent configuration profiles are retired; agent setups replace
-- them (ADR-0025). Their tables go; the captured content under
-- <state>/agentconfig/ is no longer read and may be deleted by hand.
DROP TABLE IF EXISTS agentconfig_operations;
DROP TABLE IF EXISTS sandbox_config_bindings;
DROP TABLE IF EXISTS agentconfig_revisions;
DROP TABLE IF EXISTS agentconfig_captures;
DROP TABLE IF EXISTS agentconfig_sources;
DROP TABLE IF EXISTS agentconfig_defaults;
DROP TABLE IF EXISTS agentconfig_profiles;
