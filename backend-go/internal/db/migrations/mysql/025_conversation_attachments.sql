-- Attachments uploaded into a chat-mode conversation. See
-- migrations/sqlite/025_conversation_attachments.sql for the rationale.
CREATE TABLE IF NOT EXISTS conversation_attachments (
    id              VARCHAR(128) NOT NULL PRIMARY KEY,
    conversation_id VARCHAR(128) NOT NULL,
    name            VARCHAR(255) NOT NULL,
    size            BIGINT NOT NULL,
    sha256          VARCHAR(64)  NOT NULL,
    content         LONGBLOB NOT NULL,
    created_at      VARCHAR(40) NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    delivered_at    VARCHAR(40),
    KEY idx_conversation_attachments_conv (conversation_id, created_at),
    CONSTRAINT fk_conversation_attachments_conv FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
