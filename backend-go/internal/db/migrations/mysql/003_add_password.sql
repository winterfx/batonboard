-- Email+password auth. bcrypt hashes are 60 chars; VARCHAR(255) leaves headroom.
-- NULL for dev-login accounts (no password). Runs once (tracked).
ALTER TABLE users ADD COLUMN password_hash VARCHAR(255);
