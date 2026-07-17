-- Chat mode: soft-archive for conversations. Archiving hides a thread from the
-- active list (like tasks' archived_at) without deleting its transcript or
-- per-agent sessions, so it stays restorable. NULL = active. Plain ADD COLUMN
-- (tracked, runs once).
ALTER TABLE conversations ADD COLUMN archived_at TEXT;
