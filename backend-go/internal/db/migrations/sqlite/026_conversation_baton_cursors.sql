-- Baton delivery cursors. buildHandoffBaton used to anchor on the reading
-- agent's own last reply timestamp; with parallel stages a sibling agent's
-- reply can be persisted BEFORE that anchor and would then never appear in
-- any future baton (permanent blind spot). The cursor records how far the
-- conversation transcript has actually been DELIVERED to each agent, advanced
-- only after a successful dispatch; the next baton resumes from there.
--
-- agent_id '' is the raw/default agent (it has no agents row, hence no FK on
-- this column). Rows are dropped with their conversation via the FK cascade.
CREATE TABLE IF NOT EXISTS conversation_baton_cursors (
    conversation_id   TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    agent_id          TEXT NOT NULL DEFAULT '',
    last_delivered_at TEXT NOT NULL,
    updated_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (conversation_id, agent_id)
);
