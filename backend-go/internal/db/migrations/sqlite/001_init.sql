-- Initial schema for batonboard. Squashed from the historical 002–030
-- migrations, plus the later run_duration_ms (tasks) and per-user credential
-- columns (user_settings). Every statement is idempotent (IF NOT EXISTS), so
-- this file can run as the migration-runner bootstrap on a fresh DB or as a
-- no-op on a database that already has the equivalent tables in place.
--
-- All timestamps are RFC 3339 UTC ('YYYY-MM-DDTHH:MM:SS.sssZ') so browsers
-- parse them as UTC. Use strftime('%Y-%m-%dT%H:%M:%fZ','now') in code.

CREATE TABLE IF NOT EXISTS schema_migrations (
    id         TEXT PRIMARY KEY,
    applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE TABLE IF NOT EXISTS users (
    id         TEXT PRIMARY KEY,
    email      TEXT NOT NULL UNIQUE,
    oauth_sub  TEXT NOT NULL UNIQUE,
    name       TEXT,
    avatar_url TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE TABLE IF NOT EXISTS oauth_states (
    state      TEXT PRIMARY KEY,
    next       TEXT,
    expires_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);

CREATE TABLE IF NOT EXISTS runtimes (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    hostname     TEXT,
    os           TEXT,
    arch         TEXT,
    status       TEXT NOT NULL CHECK (status IN ('online','offline')) DEFAULT 'offline',
    last_seen_at TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_runtimes_user ON runtimes(user_id);

CREATE TABLE IF NOT EXISTS daemon_tokens (
    id         TEXT PRIMARY KEY,
    token_hash TEXT NOT NULL UNIQUE,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    runtime_id TEXT NOT NULL REFERENCES runtimes(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    revoked_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_daemon_tokens_runtime ON daemon_tokens(runtime_id);

CREATE TABLE IF NOT EXISTS pairing_codes (
    code         TEXT PRIMARY KEY,
    status       TEXT NOT NULL CHECK (status IN ('pending','approved','consumed')),
    user_id      TEXT REFERENCES users(id) ON DELETE SET NULL,
    runtime_id   TEXT REFERENCES runtimes(id) ON DELETE SET NULL,
    runtime_name TEXT,
    hostname     TEXT,
    os           TEXT,
    arch         TEXT,
    callback_url TEXT NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    expires_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS agents (
    id              TEXT PRIMARY KEY,
    runtime_id      TEXT NOT NULL REFERENCES runtimes(id) ON DELETE CASCADE,
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind            TEXT NOT NULL,
    name            TEXT NOT NULL,
    description     TEXT,
    working_dir     TEXT NOT NULL,
    handles         TEXT NOT NULL DEFAULT '[]',
    is_default      INTEGER NOT NULL DEFAULT 0,
    max_concurrent  INTEGER NOT NULL DEFAULT 1,
    version         TEXT,
    status          TEXT NOT NULL DEFAULT 'idle',
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
-- NOTE: idx_agents_runtime is intentionally NOT created here. Migration 007
-- drops agents.runtime_id; this bootstrap file re-runs unconditionally on every
-- Open, and a standalone CREATE INDEX on a since-dropped column would fail. The
-- agents.runtime_id column itself still appears in the CREATE TABLE above (the
-- original squashed shape) — that's harmless because the table-create is a
-- no-op once the table exists, and 007 drops the column on fresh DBs.
CREATE INDEX IF NOT EXISTS idx_agents_user    ON agents(user_id);

-- workspace_path: per-task cp'd copy of the agent base. NULL = task hasn't
-- dispatched yet, or a legacy task that ran in agent.working_dir before
-- per-task workspaces existed. The daemon prepares it on first dispatch
-- and tears it down on archive.
CREATE TABLE IF NOT EXISTS tasks (
    id                TEXT PRIMARY KEY,
    user_id           TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title             TEXT NOT NULL,
    description       TEXT,
    status            TEXT NOT NULL CHECK (status IN ('todo','running','review','done')) DEFAULT 'todo',
    priority          TEXT CHECK (priority IS NULL OR priority IN ('high','medium','low','p1','p2','p3','p4')),
    assigned_agent_id TEXT REFERENCES agents(id) ON DELETE SET NULL,
    agent_session_id  TEXT,
    workspace_path    TEXT,
    external_source   TEXT,
    external_key      TEXT,
    started_at        TEXT,
    finished_at       TEXT,
    archived_at       TEXT,
    conclusion        TEXT,
    -- Accumulated agent compute time (ms) from the CLI's own `result` event,
    -- summed across runs/retries/chats. Excludes time waiting in review.
    -- 0 = no run has reported a duration yet (e.g. Codex, or failed runs).
    run_duration_ms   INTEGER NOT NULL DEFAULT 0,
    created_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_tasks_user_status ON tasks(user_id, status);
CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_external
    ON tasks(user_id, external_source, external_key)
    WHERE external_source IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_user_archived
    ON tasks(user_id, archived_at)
    WHERE archived_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS messages (
    id         TEXT PRIMARY KEY,
    task_id    TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    role       TEXT NOT NULL CHECK (role IN ('user','agent','system')),
    kind       TEXT,
    name       TEXT,
    content    TEXT,
    meta       TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_messages_task ON messages(task_id, created_at);

CREATE TABLE IF NOT EXISTS watchers (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    source       TEXT NOT NULL,
    query        TEXT NOT NULL,
    interval_sec INTEGER NOT NULL DEFAULT 300,
    agent_id     TEXT REFERENCES agents(id) ON DELETE SET NULL,
    title_tmpl   TEXT NOT NULL DEFAULT '{{.external_key}} {{.title}}',
    prompt_tmpl  TEXT NOT NULL DEFAULT '',
    auto_start   INTEGER NOT NULL DEFAULT 0,
    enabled      INTEGER NOT NULL DEFAULT 1,
    last_cursor  TEXT,
    last_run_at  TEXT,
    last_error   TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_watchers_user_enabled ON watchers(user_id, enabled);

-- Per-user integration credentials for the watcher subsystem. base_url/email
-- are plaintext identifiers; the *_enc columns hold base64 AES-256-GCM
-- ciphertext (see internal/secretbox), keyed by the server's ENCRYPTION_KEY.
-- Blank values fall back to the global env creds.
CREATE TABLE IF NOT EXISTS user_settings (
    user_id            TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    teams_webhook_url  TEXT NOT NULL DEFAULT '',
    notify_on_review   INTEGER NOT NULL DEFAULT 0,
    jira_base_url      TEXT NOT NULL DEFAULT '',
    jira_email         TEXT NOT NULL DEFAULT '',
    jira_api_token_enc TEXT NOT NULL DEFAULT '',
    github_token_enc   TEXT NOT NULL DEFAULT '',
    updated_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE TABLE IF NOT EXISTS marketplace_sources (
    id             TEXT PRIMARY KEY,
    user_id        TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name           TEXT NOT NULL,
    type           TEXT NOT NULL CHECK (type = 'plugin'),
    git_url        TEXT NOT NULL,
    branch         TEXT NOT NULL DEFAULT 'main',
    local_path     TEXT,
    last_synced_at TEXT,
    sync_status    TEXT NOT NULL DEFAULT 'pending',
    sync_error     TEXT,
    created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_marketplace_sources_user ON marketplace_sources(user_id);
