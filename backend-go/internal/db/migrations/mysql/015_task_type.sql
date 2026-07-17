-- Task "type": a free-form category supplied by the public ingest API
-- (POST /api/ingest/tasks), e.g. "alert". See sqlite/015 for rationale.
-- Nullable; plain ADD COLUMN (runs once, tracked).
ALTER TABLE tasks ADD COLUMN type VARCHAR(128) NULL;
