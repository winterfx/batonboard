-- Record the daemon's build version. See migrations/sqlite/012_runtime_daemon_version.sql
-- for the rationale. Runs once (tracked in schema_migrations), so plain ADD COLUMN.
ALTER TABLE runtimes ADD COLUMN daemon_version VARCHAR(64);
