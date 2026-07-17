-- Reviewers: members to ping (via their personal Teams webhook) when a
-- task lands in review. task_reviewers is set at task creation;
-- watcher_reviewers is the template copied onto every task the watcher
-- imports. Members without a webhook configured are silently skipped at
-- notify time. Runs once (tracked).
CREATE TABLE task_reviewers (
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    PRIMARY KEY (task_id, user_id)
);

CREATE TABLE watcher_reviewers (
    watcher_id TEXT NOT NULL REFERENCES watchers(id) ON DELETE CASCADE,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    PRIMARY KEY (watcher_id, user_id)
);
