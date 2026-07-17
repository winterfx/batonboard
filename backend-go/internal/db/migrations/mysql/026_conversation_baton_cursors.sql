-- MySQL twin of sqlite/026 — see that file for rationale. Per-(conversation,
-- agent) baton delivery cursor; agent_id '' is the raw/default agent (no FK).
CREATE TABLE IF NOT EXISTS conversation_baton_cursors (
    conversation_id   VARCHAR(128) NOT NULL,
    agent_id          VARCHAR(128) NOT NULL DEFAULT '',
    last_delivered_at VARCHAR(40)  NOT NULL,
    updated_at        VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    PRIMARY KEY (conversation_id, agent_id),
    CONSTRAINT fk_conv_baton_cursors_conv FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
