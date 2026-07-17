-- MySQL twin of sqlite/027 — see that file for rationale. Stored turn id so
-- the settled-transcript renderer can split back-to-back turns of the same
-- agent instead of merging them into one collapsible block.
ALTER TABLE conversation_messages ADD COLUMN turn_id VARCHAR(128) NULL;
