-- Chat mode. A conversation is a free-form, multi-agent thread that lives
-- alongside (not inside) the kanban tasks table: it has NO status/priority/
-- reviewer/board lifecycle. The user @-mentions different agents in one
-- thread; each (conversation, agent) pair keeps its own claude session and
-- they collaborate through files in the shared workspace_path (which the user
-- picks at creation, and may point at a real repo). Token/cost columns mirror
-- tasks so the UI can show a conversation's cumulative spend.
CREATE TABLE IF NOT EXISTS conversations (
    id             TEXT PRIMARY KEY,
    user_id        TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title          TEXT,
    workspace_path TEXT NOT NULL,
    input_tokens                INTEGER NOT NULL DEFAULT 0,
    output_tokens               INTEGER NOT NULL DEFAULT 0,
    cache_creation_input_tokens INTEGER NOT NULL DEFAULT 0,
    cache_read_input_tokens     INTEGER NOT NULL DEFAULT 0,
    cost_usd        REAL NOT NULL DEFAULT 0,
    run_duration_ms INTEGER NOT NULL DEFAULT 0,
    created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    last_active_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_conversations_user ON conversations(user_id, last_active_at);

-- Transcript rows. Same shape as messages, plus the two agent-routing columns
-- that tasks can't express: target_agent_id (who the user @-addressed; NULL
-- on a follow-up that defaults to the last-mentioned agent) and
-- author_agent_id (which agent produced an agent row — lets one thread show
-- replies from several agents).
CREATE TABLE IF NOT EXISTS conversation_messages (
    id              TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    role            TEXT NOT NULL CHECK (role IN ('user','agent','system')),
    kind            TEXT,
    name            TEXT,
    content         TEXT,
    meta            TEXT,
    target_agent_id TEXT REFERENCES agents(id) ON DELETE SET NULL,
    author_agent_id TEXT REFERENCES agents(id) ON DELETE SET NULL,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_conv_messages ON conversation_messages(conversation_id, created_at);

-- Per-(conversation, agent) claude session id, for --resume. This is what
-- gives each @-mentioned agent its own independent context within the thread.
CREATE TABLE IF NOT EXISTS conversation_agent_sessions (
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    agent_id        TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    session_id      TEXT,
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (conversation_id, agent_id)
);
