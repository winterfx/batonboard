-- Sticky routing target for chat conversations. See
-- migrations/sqlite/024_conversation_target.sql for the rationale.
ALTER TABLE conversations ADD COLUMN target_agent_ids TEXT;
