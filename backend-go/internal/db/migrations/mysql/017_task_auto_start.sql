-- Per-task auto-start. MySQL twin of sqlite/017 — see that file. A task with
-- this flag off stays in To Do (the dispatcher's claim query skips it) until a
-- human starts it. Defaults to 1 so existing rows and other insert paths are
-- unchanged. Plain ADD COLUMN (runs once, tracked).
ALTER TABLE tasks ADD COLUMN auto_start TINYINT NOT NULL DEFAULT 1;
