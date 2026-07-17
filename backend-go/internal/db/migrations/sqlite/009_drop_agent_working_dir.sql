-- Agents are pure manifests now: role (description) and capabilities live in
-- the DB, and the daemon builds each task workspace fresh from the manifest.
-- The per-agent working_dir is fully vestigial, so drop it. SQLite can drop a
-- plain (non-FK, no-index) column in place (verified against modernc.org/sqlite
-- 1.38), so no table rebuild is needed.
ALTER TABLE agents DROP COLUMN working_dir;
