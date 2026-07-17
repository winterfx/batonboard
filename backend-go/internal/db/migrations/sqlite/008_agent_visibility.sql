-- Per-agent visibility. 'private' (default) = only the owner sees it; 'public'
-- = shows up in every user's agent list. Set at create time. Ownership is
-- still agents.user_id; a public agent is just visible more widely.
ALTER TABLE agents ADD COLUMN visibility TEXT NOT NULL DEFAULT 'private';
CREATE INDEX IF NOT EXISTS idx_agents_visibility ON agents(visibility);
