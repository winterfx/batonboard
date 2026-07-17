-- Email+password auth. password_hash holds a bcrypt hash for self-registered
-- accounts; it stays NULL for users created via the dev-login bypass (which
-- has no password). Login rejects accounts with no/empty hash.
ALTER TABLE users ADD COLUMN password_hash TEXT;
