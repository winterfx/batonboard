-- User-uploaded chat/task attachments. See migrations/sqlite/023_task_attachments.sql
-- for the rationale.
CREATE TABLE IF NOT EXISTS task_attachments (
    id           VARCHAR(128) NOT NULL PRIMARY KEY,
    task_id      VARCHAR(128) NOT NULL,
    name         VARCHAR(255) NOT NULL,
    size         BIGINT NOT NULL,
    sha256       VARCHAR(64)  NOT NULL,
    content      LONGBLOB NOT NULL,
    created_at   VARCHAR(40) NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    delivered_at VARCHAR(40),
    KEY idx_task_attachments_task (task_id, created_at),
    CONSTRAINT fk_task_attachments_task FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
