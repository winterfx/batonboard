-- Single required reviewer per task (and per watcher template). The reviewer is
-- the team member whose runtime RUNS the task and who reviews + acts on it
-- (chat/complete/cancel). This replaces the many-to-many task_reviewers /
-- watcher_reviewers: a task now runs on the reviewer's runtime, not necessarily
-- the creator's. Backfill picks any existing reviewer, else defaults to the
-- creator (self-review) so everything created before this keeps running on its
-- creator's runtime exactly as before. reviewer_id stays nullable (FK SET NULL);
-- dispatch treats a NULL reviewer as the creator. Runs once (tracked).
ALTER TABLE tasks ADD COLUMN reviewer_id TEXT REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE watchers ADD COLUMN reviewer_id TEXT REFERENCES users(id) ON DELETE SET NULL;

UPDATE tasks SET reviewer_id = COALESCE(
    (SELECT tr.user_id FROM task_reviewers tr WHERE tr.task_id = tasks.id LIMIT 1),
    user_id);
UPDATE watchers SET reviewer_id = COALESCE(
    (SELECT wr.user_id FROM watcher_reviewers wr WHERE wr.watcher_id = watchers.id LIMIT 1),
    user_id);

DROP TABLE task_reviewers;
DROP TABLE watcher_reviewers;

CREATE INDEX IF NOT EXISTS idx_tasks_reviewer ON tasks(reviewer_id);
