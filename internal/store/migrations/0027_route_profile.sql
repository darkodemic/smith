-- A gateway profile owns a route per protocol (ADR-0032 D1, the model of
-- ADR-0011 D1): a route carries the profile it belongs to, and the pair
-- (profile, protocol) is unique. The old link auth_profiles.route_id is
-- copied over and no longer read; the column stays in the schema as a
-- stub, since SQLite keeps it cheaply and nothing writes it any more.
ALTER TABLE routes ADD COLUMN profile_id TEXT;
UPDATE routes SET profile_id = (SELECT p.id FROM auth_profiles p WHERE p.route_id = routes.id) WHERE profile_id IS NULL;
UPDATE auth_profiles SET route_id = NULL WHERE route_id IS NOT NULL;
CREATE UNIQUE INDEX idx_routes_profile_protocol ON routes(profile_id, protocol) WHERE profile_id IS NOT NULL;
