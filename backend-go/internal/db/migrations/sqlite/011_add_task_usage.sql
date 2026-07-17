-- Per-task cumulative token usage and cost, summed across runs/retries/chats
-- from each turn's `result` event (mirrors run_duration_ms). The agent CLI
-- reports these in stream-json; the server folds them into the `done` frame
-- and accumulates here so the UI can show "how much did this conversation
-- cost". 0 = no run has reported usage yet (e.g. Codex, or failed pre-result).
ALTER TABLE tasks ADD COLUMN input_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN output_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN cache_creation_input_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN cache_read_input_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN cost_usd REAL NOT NULL DEFAULT 0;
