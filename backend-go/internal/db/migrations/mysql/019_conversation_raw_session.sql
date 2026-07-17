-- Chat mode: per-conversation session for the "raw" agent. MySQL twin of
-- sqlite/019 — see that file. Plain ADD COLUMN (tracked, runs once).
ALTER TABLE conversations ADD COLUMN raw_session_id VARCHAR(128);
