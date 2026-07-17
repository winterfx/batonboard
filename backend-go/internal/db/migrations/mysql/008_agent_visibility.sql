-- Per-agent visibility (MySQL twin of sqlite/008). 'private' (default) = owner
-- only; 'public' = shows up in every user's agent list.
ALTER TABLE agents ADD COLUMN visibility VARCHAR(16) NOT NULL DEFAULT 'private';
ALTER TABLE agents ADD KEY idx_agents_visibility (visibility);
