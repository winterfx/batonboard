-- Chat mode: per-conversation session for the "raw" agent — a plain `claude -p`
-- in the workspace with no plugins/role, used when a message @-mentions no
-- agent. It has no agents row, so its --resume session can't live in
-- conversation_agent_sessions (agent_id FK). Park it on the conversation. Plain
-- ADD COLUMN (tracked, runs once).
ALTER TABLE conversations ADD COLUMN raw_session_id TEXT;
