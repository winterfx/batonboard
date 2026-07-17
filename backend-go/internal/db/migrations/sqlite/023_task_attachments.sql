-- User-uploaded chat/task attachments, staged server-side until a dispatch
-- delivers them to the daemon (which writes them into the task workspace).
-- Blobs are small (per-file size capped at upload), so they live inline in
-- the row; delivered_at marks drained queue entries — they're kept for retry
-- semantics and cascade away with the task.
CREATE TABLE task_attachments (
    id           TEXT PRIMARY KEY,
    task_id      TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    size         INTEGER NOT NULL,
    sha256       TEXT NOT NULL,
    content      BLOB NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    delivered_at TEXT
);
CREATE INDEX idx_task_attachments_task ON task_attachments(task_id, created_at);
