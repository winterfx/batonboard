-- Chat mode. MySQL twin of sqlite/018 — see that file for rationale. A
-- conversation is a free-form, multi-agent thread alongside (not inside) tasks,
-- with no kanban lifecycle; each (conversation, agent) keeps its own claude
-- session and they collaborate via files in the shared workspace_path.
CREATE TABLE IF NOT EXISTS conversations (
    id             VARCHAR(128) NOT NULL PRIMARY KEY,
    user_id        VARCHAR(128) NOT NULL,
    title          TEXT,
    workspace_path TEXT NOT NULL,
    input_tokens                BIGINT NOT NULL DEFAULT 0,
    output_tokens               BIGINT NOT NULL DEFAULT 0,
    cache_creation_input_tokens BIGINT NOT NULL DEFAULT 0,
    cache_read_input_tokens     BIGINT NOT NULL DEFAULT 0,
    cost_usd        DOUBLE NOT NULL DEFAULT 0,
    run_duration_ms BIGINT NOT NULL DEFAULT 0,
    created_at     VARCHAR(40) NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    last_active_at VARCHAR(40) NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    KEY idx_conversations_user (user_id, last_active_at),
    CONSTRAINT fk_conversations_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS conversation_messages (
    id              VARCHAR(128) NOT NULL PRIMARY KEY,
    conversation_id VARCHAR(128) NOT NULL,
    role            VARCHAR(16)  NOT NULL,
    kind            VARCHAR(64),
    name            VARCHAR(255),
    content         LONGTEXT,
    meta            LONGTEXT,
    target_agent_id VARCHAR(128),
    author_agent_id VARCHAR(128),
    created_at      VARCHAR(40) NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    KEY idx_conv_messages (conversation_id, created_at),
    CONSTRAINT fk_conv_messages_conv   FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE,
    CONSTRAINT fk_conv_messages_target FOREIGN KEY (target_agent_id) REFERENCES agents(id) ON DELETE SET NULL,
    CONSTRAINT fk_conv_messages_author FOREIGN KEY (author_agent_id) REFERENCES agents(id) ON DELETE SET NULL,
    CONSTRAINT chk_conv_messages_role  CHECK (role IN ('user','agent','system'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS conversation_agent_sessions (
    conversation_id VARCHAR(128) NOT NULL,
    agent_id        VARCHAR(128) NOT NULL,
    session_id      VARCHAR(128),
    updated_at      VARCHAR(40) NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    PRIMARY KEY (conversation_id, agent_id),
    CONSTRAINT fk_conv_sessions_conv  FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE,
    CONSTRAINT fk_conv_sessions_agent FOREIGN KEY (agent_id)        REFERENCES agents(id)        ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
