-- Whether the agent's conversation has ever had saved state (finding #93).
-- Claude writes its conversation file only with the first message, so a
-- sandbox whose agent never got one has an ID but no state; such a
-- conversation is started fresh under the same ID. One that was seen and
-- then lost its state is still refused, never silently replaced.
ALTER TABLE agent_bindings ADD COLUMN conversation_seen INTEGER NOT NULL DEFAULT 0;
