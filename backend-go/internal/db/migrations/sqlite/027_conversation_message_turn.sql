-- Persist each conversation event's turn id. The settled-transcript renderer
-- groups consecutive agent rows into collapsible turns; without a stored turn
-- boundary it buckets by author, which merges two back-to-back turns of the
-- SAME agent into one block — the earlier turn's answer gets folded into the
-- trace and reads as "my reply disappeared" (the follow-up-queue case: user
-- msg A, user msg B queued, answer A, answer B persist in that order).
-- NULL/'' = rows from before this migration; the renderer falls back to
-- author-bucketing for those.
ALTER TABLE conversation_messages ADD COLUMN turn_id TEXT;
