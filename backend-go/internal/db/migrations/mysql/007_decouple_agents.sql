-- Decouple agents from runtimes (MySQL twin of sqlite/007). See that file for
-- the rationale. MySQL refuses to drop a column still referenced by a foreign
-- key, so drop fk_agents_runtime first; dropping the column then removes its
-- single-column index automatically. working_dir is kept as-is.
ALTER TABLE agents DROP FOREIGN KEY fk_agents_runtime;
ALTER TABLE agents DROP COLUMN runtime_id;
ALTER TABLE agents DROP COLUMN kind;
ALTER TABLE agents ADD COLUMN preferred_runtime_id VARCHAR(128) NULL;
ALTER TABLE agents ADD COLUMN capabilities TEXT NOT NULL DEFAULT ('[]');
ALTER TABLE agents ADD KEY idx_agents_preferred_runtime (preferred_runtime_id);

ALTER TABLE tasks ADD COLUMN chosen_runtime_id VARCHAR(128) NULL;

ALTER TABLE users ADD COLUMN seeded_default_agents TINYINT(1) NOT NULL DEFAULT 0;
