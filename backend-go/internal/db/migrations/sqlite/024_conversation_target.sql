-- Sticky routing target for chat conversations: the agent id set a no-mention
-- message routes to (JSON array). Written back on every user message; NULL =
-- not yet determined (new conversation → default chain / raw agent).
-- See docs/design-docs/2026-07-04-chat-default-routing-design.md.
ALTER TABLE conversations ADD COLUMN target_agent_ids TEXT;
