-- Attachments uploaded into a chat-mode conversation. Same staging queue
-- semantics as task_attachments (023): rows wait undelivered until a
-- conversation turn dispatch drains them; the daemon writes the files into
-- the conversation's shared workspace under attachments/.
CREATE TABLE conversation_attachments (
    id              TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    size            INTEGER NOT NULL,
    sha256          TEXT NOT NULL,
    content         BLOB NOT NULL,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    delivered_at    TEXT
);
CREATE INDEX idx_conversation_attachments_conv ON conversation_attachments(conversation_id, created_at);
