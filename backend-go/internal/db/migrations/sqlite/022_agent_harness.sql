-- Which CLI drives this agent. Closed vocabulary validated in the app layer
-- ('claude' | 'codex'); existing rows are Claude by construction.
ALTER TABLE agents ADD COLUMN harness TEXT NOT NULL DEFAULT 'claude';
