-- Drop the vestigial per-agent working_dir (MySQL twin of sqlite/009). Agents
-- are pure manifests now; the daemon builds each task workspace fresh. The
-- column carries no foreign key, so a plain DROP COLUMN suffices.
ALTER TABLE agents DROP COLUMN working_dir;
