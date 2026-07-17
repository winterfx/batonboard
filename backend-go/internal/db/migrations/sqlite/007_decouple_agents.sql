-- Decouple agents from runtimes. An agent is no longer bound to one runtime
-- at creation; it keeps a working_dir (defaulted from its name) and a declared
-- capability set, and the runtime is chosen at task dispatch. We DROP
-- runtime_id (was NOT NULL + ON DELETE CASCADE) and kind (only claude remains),
-- add a nullable preferred_runtime_id (a dispatch hint, no FK), and a
-- capabilities JSON column. working_dir is kept as-is. No git/repo concept.
--
-- SQLite can DROP a column that carries its own FK clause once its index is
-- gone (verified against modernc.org/sqlite 1.38), so this needs no table
-- rebuild and the tasks/watchers SET NULL bindings to agents stay intact.
DROP INDEX IF EXISTS idx_agents_runtime;
ALTER TABLE agents DROP COLUMN runtime_id;
ALTER TABLE agents DROP COLUMN kind;
ALTER TABLE agents ADD COLUMN preferred_runtime_id TEXT;
ALTER TABLE agents ADD COLUMN capabilities TEXT NOT NULL DEFAULT '[]';
CREATE INDEX IF NOT EXISTS idx_agents_preferred_runtime ON agents(preferred_runtime_id);

-- The runtime chosen for a task at dispatch (so chat/retry/cancel reach the
-- same one, and a re-dispatch can prefer it).
ALTER TABLE tasks ADD COLUMN chosen_runtime_id TEXT;

-- One-shot default-agent seeding flag (mirrors users.seeded_marketplace_url).
ALTER TABLE users ADD COLUMN seeded_default_agents INTEGER NOT NULL DEFAULT 0;
