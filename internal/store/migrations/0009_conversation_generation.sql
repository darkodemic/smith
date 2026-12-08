-- A sandbox can abandon its conversation and start a fresh one (ADR-0015
-- follow-up, T2 finding #75). Adapters derive the native conversation ID
-- deterministically from the sandbox UUID, so a new conversation needs a
-- nonce; this counter is it. Existing bindings keep generation 1, which is
-- exactly what the adapters already assume when no generation is given.
ALTER TABLE agent_bindings ADD COLUMN conversation_generation INTEGER NOT NULL DEFAULT 1;
