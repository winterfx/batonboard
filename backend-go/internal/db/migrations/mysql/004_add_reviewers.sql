-- Reviewers: members to ping (via their personal Teams webhook) when a
-- task lands in review. task_reviewers is set at task creation;
-- watcher_reviewers is the template copied onto every task the watcher
-- imports. Members without a webhook configured are silently skipped at
-- notify time. Runs once (tracked).
CREATE TABLE task_reviewers (
    task_id VARCHAR(128) NOT NULL,
    user_id VARCHAR(128) NOT NULL,
    PRIMARY KEY (task_id, user_id),
    CONSTRAINT fk_task_reviewers_task FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE,
    CONSTRAINT fk_task_reviewers_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE watcher_reviewers (
    watcher_id VARCHAR(128) NOT NULL,
    user_id    VARCHAR(128) NOT NULL,
    PRIMARY KEY (watcher_id, user_id),
    CONSTRAINT fk_watcher_reviewers_watcher FOREIGN KEY (watcher_id) REFERENCES watchers(id) ON DELETE CASCADE,
    CONSTRAINT fk_watcher_reviewers_user    FOREIGN KEY (user_id)    REFERENCES users(id)    ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
