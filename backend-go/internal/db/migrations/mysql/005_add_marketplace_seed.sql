-- Tracks which default marketplace URL has been auto-seeded into this
-- user's marketplace_sources (see DEFAULT_MARKETPLACE_URL). Empty = never
-- seeded. Comparing against the configured URL (not a boolean) lets an
-- admin rotate the default marketplace and have everyone re-seeded once,
-- while a user who deleted the current one stays unseeded. Runs once
-- (tracked).
ALTER TABLE users ADD COLUMN seeded_marketplace_url VARCHAR(1024) NOT NULL DEFAULT '';
