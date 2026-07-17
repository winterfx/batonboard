-- Multi-value default marketplace seeding. The single-value
-- users.seeded_marketplace_url (migration 005) tracked exactly one auto-seeded
-- marketplace per user. This junction table tracks one row per
-- (user, marketplace URL) so several default marketplaces can be seeded
-- independently (DEFAULT_MARKETPLACE_URL is now a comma-separated list).
--
-- The old users.seeded_marketplace_url column is intentionally left in place
-- (dead): dropping it would force a full users-table rebuild on SQLite, which
-- isn't worth the risk for a now-unused column. Existing claims are backfilled
-- so a user who deleted a previously seeded source is NOT re-seeded.
CREATE TABLE IF NOT EXISTS user_seeded_marketplaces (
    user_id   TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    git_url   TEXT NOT NULL,
    seeded_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (user_id, git_url)
);

INSERT OR IGNORE INTO user_seeded_marketplaces (user_id, git_url)
SELECT id, seeded_marketplace_url FROM users WHERE seeded_marketplace_url <> '';
