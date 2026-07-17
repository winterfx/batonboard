-- Task "type": a free-form category supplied by the public ingest API
-- (POST /api/ingest/tasks), e.g. "alert". Nullable — existing/UI-created tasks
-- have no type. Plain ADD COLUMN (runs once, tracked in schema_migrations).
ALTER TABLE tasks ADD COLUMN type TEXT;
