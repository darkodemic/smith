-- FailInFlightOperations and the journal listing filter on state; without an
-- index both scan the whole unbounded journal on every daemon start.
CREATE INDEX operations_state_idx ON operations(state, created_at);
