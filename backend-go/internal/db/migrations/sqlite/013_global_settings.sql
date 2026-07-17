-- Global app settings. Integration credentials (Jira email + token, GitHub
-- token) and the team Teams webhook are now shared team-wide — one service
-- account and one notification channel — replacing the former per-user
-- user_settings. Stored as a generic key/value table so future global
-- settings just add a key. Secret values (jira_api_token_enc,
-- github_token_enc) are stored encrypted, same as before. Runs once (tracked).
CREATE TABLE app_settings (
    setting_key   TEXT PRIMARY KEY,
    setting_value TEXT NOT NULL DEFAULT '',
    updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

-- Per-user settings are gone — everything that lived here is now global.
DROP TABLE user_settings;
