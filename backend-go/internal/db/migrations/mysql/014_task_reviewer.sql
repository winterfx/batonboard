-- Single required reviewer per task (and per watcher template). MySQL twin of
-- sqlite/014 — see that file for the rationale. The reviewer is the member whose
-- runtime runs the task and who reviews + acts on it. Backfill picks any existing
-- reviewer, else defaults to the creator. reviewer_id stays nullable (FK SET NULL);
-- dispatch treats a NULL reviewer as the creator. Runs once (tracked).
ALTER TABLE tasks ADD COLUMN reviewer_id VARCHAR(128) NULL;
ALTER TABLE watchers ADD COLUMN reviewer_id VARCHAR(128) NULL;
ALTER TABLE tasks ADD CONSTRAINT fk_tasks_reviewer FOREIGN KEY (reviewer_id) REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE watchers ADD CONSTRAINT fk_watchers_reviewer FOREIGN KEY (reviewer_id) REFERENCES users(id) ON DELETE SET NULL;

UPDATE tasks SET reviewer_id = COALESCE(
    (SELECT tr.user_id FROM task_reviewers tr WHERE tr.task_id = tasks.id LIMIT 1),
    user_id);
UPDATE watchers SET reviewer_id = COALESCE(
    (SELECT wr.user_id FROM watcher_reviewers wr WHERE wr.watcher_id = watchers.id LIMIT 1),
    user_id);

DROP TABLE task_reviewers;
DROP TABLE watcher_reviewers;

CREATE INDEX idx_tasks_reviewer ON tasks(reviewer_id);
