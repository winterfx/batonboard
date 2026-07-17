-- Per-task cumulative token usage and cost. See migrations/sqlite/011_add_task_usage.sql
-- for the rationale. Runs once (tracked in schema_migrations), so plain ADD COLUMN.
ALTER TABLE tasks ADD COLUMN input_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN output_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN cache_creation_input_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN cache_read_input_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN cost_usd DOUBLE NOT NULL DEFAULT 0;
