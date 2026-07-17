-- Per-task auto-start. When a task is created with this flag off it stays in
-- To Do until a human starts it — the dispatcher's claim query skips it — so
-- you can queue work with an agent already chosen without it running yet.
-- Defaults to 1 so every existing task and every other insert path (watcher
-- imports, ingest) keeps its current "claimable as soon as notified" behaviour.
-- Plain ADD COLUMN (runs once, tracked).
ALTER TABLE tasks ADD COLUMN auto_start INTEGER NOT NULL DEFAULT 1;
