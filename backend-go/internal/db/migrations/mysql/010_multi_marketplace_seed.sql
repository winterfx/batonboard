-- Multi-value default marketplace seeding (MySQL twin of sqlite/010). See that
-- file for the rationale. The old users.seeded_marketplace_url column is left
-- in place (dead). git_url is indexed by a 191-char prefix in the PRIMARY KEY
-- so the composite key stays under InnoDB's utf8mb4 key-length limit; the
-- configured marketplace URLs are far shorter, so uniqueness is exact.
CREATE TABLE IF NOT EXISTS user_seeded_marketplaces (
    user_id   VARCHAR(128)  NOT NULL,
    git_url   VARCHAR(1024) NOT NULL,
    seeded_at VARCHAR(40)   NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ')),
    PRIMARY KEY (user_id, git_url(191)),
    CONSTRAINT fk_user_seeded_marketplaces_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

INSERT IGNORE INTO user_seeded_marketplaces (user_id, git_url)
SELECT id, seeded_marketplace_url FROM users WHERE seeded_marketplace_url <> '';
