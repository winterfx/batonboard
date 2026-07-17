-- MySQL 8.0+ equivalent of the SQLite bootstrap schema. Mirrors
-- migrations/sqlite/001_init.sql table-for-table, with these dialect changes:
--   * TEXT primary/foreign keys -> VARCHAR(128) (UUIDs/tokens fit; TEXT can't be indexed without a prefix).
--   * INTEGER booleans -> TINYINT(1); INTEGER counters -> INT/BIGINT.
--   * RFC3339 timestamps stay STRINGS (VARCHAR(40)), not DATETIME, so the
--     existing Go time.Parse / lexical-ordering logic is unchanged.
--   * strftime() column defaults -> expression default DATE_FORMAT(UTC_TIMESTAMP(3),...) (8.0.13+).
--   * Indexes are declared INLINE (KEY/UNIQUE KEY) inside CREATE TABLE — MySQL has no
--     CREATE INDEX IF NOT EXISTS, and this file re-runs unconditionally as the bootstrap,
--     so inline-on-IF-NOT-EXISTS-table is the only idempotent form.
--   * The partial unique index idx_tasks_external becomes a plain UNIQUE KEY: MySQL treats
--     NULLs as distinct, so non-external tasks (external_source NULL) still don't collide.
-- CHECK constraints and ON DELETE actions are kept identical to SQLite for behavioral parity.

CREATE TABLE IF NOT EXISTS schema_migrations (
    id         VARCHAR(128) NOT NULL PRIMARY KEY,
    applied_at VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS users (
    id         VARCHAR(128) NOT NULL PRIMARY KEY,
    email      VARCHAR(255) NOT NULL,
    oauth_sub  VARCHAR(255) NOT NULL,
    name       VARCHAR(255),
    avatar_url TEXT,
    created_at VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    UNIQUE KEY uq_users_email (email),
    UNIQUE KEY uq_users_oauth_sub (oauth_sub)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS oauth_states (
    state      VARCHAR(128) NOT NULL PRIMARY KEY,
    next       TEXT,
    expires_at VARCHAR(40)  NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS sessions (
    id         VARCHAR(128) NOT NULL PRIMARY KEY,
    user_id    VARCHAR(128) NOT NULL,
    expires_at VARCHAR(40)  NOT NULL,
    created_at VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    KEY idx_sessions_user (user_id),
    CONSTRAINT fk_sessions_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS runtimes (
    id           VARCHAR(128) NOT NULL PRIMARY KEY,
    user_id      VARCHAR(128) NOT NULL,
    name         VARCHAR(255) NOT NULL,
    hostname     VARCHAR(255),
    os           VARCHAR(64),
    arch         VARCHAR(64),
    status       VARCHAR(16)  NOT NULL DEFAULT 'offline',
    last_seen_at VARCHAR(40),
    created_at   VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    KEY idx_runtimes_user (user_id),
    CONSTRAINT fk_runtimes_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
    CONSTRAINT chk_runtimes_status CHECK (status IN ('online','offline'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS daemon_tokens (
    id         VARCHAR(128) NOT NULL PRIMARY KEY,
    token_hash VARCHAR(128) NOT NULL,
    user_id    VARCHAR(128) NOT NULL,
    runtime_id VARCHAR(128) NOT NULL,
    created_at VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    revoked_at VARCHAR(40),
    UNIQUE KEY uq_daemon_tokens_hash (token_hash),
    KEY idx_daemon_tokens_runtime (runtime_id),
    CONSTRAINT fk_daemon_tokens_user    FOREIGN KEY (user_id)    REFERENCES users(id)    ON DELETE CASCADE,
    CONSTRAINT fk_daemon_tokens_runtime FOREIGN KEY (runtime_id) REFERENCES runtimes(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS pairing_codes (
    code         VARCHAR(128) NOT NULL PRIMARY KEY,
    status       VARCHAR(16)  NOT NULL,
    user_id      VARCHAR(128),
    runtime_id   VARCHAR(128),
    runtime_name VARCHAR(255),
    hostname     VARCHAR(255),
    os           VARCHAR(64),
    arch         VARCHAR(64),
    callback_url TEXT         NOT NULL,
    created_at   VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    expires_at   VARCHAR(40)  NOT NULL,
    CONSTRAINT fk_pairing_user    FOREIGN KEY (user_id)    REFERENCES users(id)    ON DELETE SET NULL,
    CONSTRAINT fk_pairing_runtime FOREIGN KEY (runtime_id) REFERENCES runtimes(id) ON DELETE SET NULL,
    CONSTRAINT chk_pairing_status CHECK (status IN ('pending','approved','consumed'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS agents (
    id              VARCHAR(128) NOT NULL PRIMARY KEY,
    runtime_id      VARCHAR(128) NOT NULL,
    user_id         VARCHAR(128) NOT NULL,
    kind            VARCHAR(64)  NOT NULL,
    name            VARCHAR(255) NOT NULL,
    description     TEXT,
    working_dir     TEXT         NOT NULL,
    handles         TEXT         NOT NULL DEFAULT ('[]'),
    is_default      TINYINT(1)   NOT NULL DEFAULT 0,
    max_concurrent  INT          NOT NULL DEFAULT 1,
    version         VARCHAR(64),
    status          VARCHAR(32)  NOT NULL DEFAULT 'idle',
    created_at      VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    KEY idx_agents_runtime (runtime_id),
    KEY idx_agents_user (user_id),
    CONSTRAINT fk_agents_runtime FOREIGN KEY (runtime_id) REFERENCES runtimes(id) ON DELETE CASCADE,
    CONSTRAINT fk_agents_user    FOREIGN KEY (user_id)    REFERENCES users(id)    ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS tasks (
    id                VARCHAR(128) NOT NULL PRIMARY KEY,
    user_id           VARCHAR(128) NOT NULL,
    title             TEXT         NOT NULL,
    description       TEXT,
    status            VARCHAR(16)  NOT NULL DEFAULT 'todo',
    priority          VARCHAR(16),
    assigned_agent_id VARCHAR(128),
    agent_session_id  VARCHAR(128),
    workspace_path    TEXT,
    external_source   VARCHAR(64),
    external_key      VARCHAR(255),
    started_at        VARCHAR(40),
    finished_at       VARCHAR(40),
    archived_at       VARCHAR(40),
    conclusion        VARCHAR(64),
    run_duration_ms   BIGINT       NOT NULL DEFAULT 0,
    created_at        VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    updated_at        VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    KEY idx_tasks_user_status (user_id, status),
    KEY idx_tasks_user_archived (user_id, archived_at),
    UNIQUE KEY idx_tasks_external (user_id, external_source, external_key),
    CONSTRAINT fk_tasks_user  FOREIGN KEY (user_id)           REFERENCES users(id)  ON DELETE CASCADE,
    CONSTRAINT fk_tasks_agent FOREIGN KEY (assigned_agent_id) REFERENCES agents(id) ON DELETE SET NULL,
    CONSTRAINT chk_tasks_status   CHECK (status IN ('todo','running','review','done')),
    CONSTRAINT chk_tasks_priority CHECK (priority IS NULL OR priority IN ('high','medium','low','p1','p2','p3','p4'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS messages (
    id         VARCHAR(128) NOT NULL PRIMARY KEY,
    task_id    VARCHAR(128) NOT NULL,
    role       VARCHAR(16)  NOT NULL,
    kind       VARCHAR(64),
    name       VARCHAR(255),
    content    LONGTEXT,
    meta       LONGTEXT,
    created_at VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    KEY idx_messages_task (task_id, created_at),
    CONSTRAINT fk_messages_task FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE,
    CONSTRAINT chk_messages_role CHECK (role IN ('user','agent','system'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS watchers (
    id           VARCHAR(128) NOT NULL PRIMARY KEY,
    user_id      VARCHAR(128) NOT NULL,
    name         VARCHAR(255) NOT NULL,
    source       VARCHAR(64)  NOT NULL,
    query        TEXT         NOT NULL,
    interval_sec INT          NOT NULL DEFAULT 300,
    agent_id     VARCHAR(128),
    title_tmpl   TEXT         NOT NULL DEFAULT ('{{.external_key}} {{.title}}'),
    prompt_tmpl  TEXT         NOT NULL DEFAULT (''),
    auto_start   TINYINT(1)   NOT NULL DEFAULT 0,
    enabled      TINYINT(1)   NOT NULL DEFAULT 1,
    last_cursor  TEXT,
    last_run_at  VARCHAR(40),
    last_error   TEXT,
    created_at   VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    updated_at   VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    KEY idx_watchers_user_enabled (user_id, enabled),
    CONSTRAINT fk_watchers_user  FOREIGN KEY (user_id)  REFERENCES users(id)  ON DELETE CASCADE,
    CONSTRAINT fk_watchers_agent FOREIGN KEY (agent_id) REFERENCES agents(id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS user_settings (
    user_id            VARCHAR(128) NOT NULL PRIMARY KEY,
    teams_webhook_url  TEXT         NOT NULL DEFAULT (''),
    notify_on_review   TINYINT(1)   NOT NULL DEFAULT 0,
    jira_base_url      TEXT         NOT NULL DEFAULT (''),
    jira_email         VARCHAR(255) NOT NULL DEFAULT '',
    jira_api_token_enc TEXT         NOT NULL DEFAULT (''),
    github_token_enc   TEXT         NOT NULL DEFAULT (''),
    updated_at         VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    CONSTRAINT fk_user_settings_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS marketplace_sources (
    id             VARCHAR(128) NOT NULL PRIMARY KEY,
    user_id        VARCHAR(128) NOT NULL,
    name           VARCHAR(255) NOT NULL,
    type           VARCHAR(32)  NOT NULL,
    git_url        TEXT         NOT NULL,
    branch         VARCHAR(255) NOT NULL DEFAULT 'main',
    local_path     TEXT,
    last_synced_at VARCHAR(40),
    sync_status    VARCHAR(32)  NOT NULL DEFAULT 'pending',
    sync_error     TEXT,
    created_at     VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    KEY idx_marketplace_sources_user (user_id),
    CONSTRAINT fk_marketplace_sources_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
    CONSTRAINT chk_marketplace_type CHECK (type = 'plugin')
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
