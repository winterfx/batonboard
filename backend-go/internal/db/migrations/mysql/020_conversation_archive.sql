-- Chat mode: soft-archive for conversations. MySQL twin of sqlite/020 — see
-- that file. NULL = active. Plain ADD COLUMN (tracked, runs once).
ALTER TABLE conversations ADD COLUMN archived_at VARCHAR(40) NULL;
