-- Provider version recorded when the primary agent is launched in a pane, so
-- that attach can compare it with the client's herdr before going native.
ALTER TABLE terminal_bindings ADD COLUMN version TEXT NOT NULL DEFAULT '';
