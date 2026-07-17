-- Global app settings. Integration credentials (Jira email + token, GitHub
-- token) and the team Teams webhook are now shared team-wide — one service
-- account and one notification channel — replacing the former per-user
-- user_settings. Stored as a generic key/value table so future global
-- settings just add a key. Secret values (jira_api_token_enc,
-- github_token_enc) are stored encrypted, same as before. Runs once (tracked).
CREATE TABLE app_settings (
    setting_key   VARCHAR(128) NOT NULL PRIMARY KEY,
    setting_value TEXT         NOT NULL,
    updated_at    VARCHAR(40)  NOT NULL DEFAULT (DATE_FORMAT(UTC_TIMESTAMP(3),'%Y-%m-%dT%H:%i:%s.%fZ'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- Per-user settings are gone — everything that lived here is now global.
DROP TABLE user_settings;
