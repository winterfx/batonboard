-- Per-agent daemon-side filesystem sandbox toggle. 1 = sandboxed, 0 = unrestricted.
-- See migrations/sqlite/002_add_agent_sandbox.sql for the rationale. Runs once
-- (tracked in schema_migrations), so a plain ADD COLUMN is fine.
ALTER TABLE agents ADD COLUMN sandbox TINYINT(1) NOT NULL DEFAULT 1;
