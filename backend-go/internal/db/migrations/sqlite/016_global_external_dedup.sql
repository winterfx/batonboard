-- Global external-ticket dedup. The dedup index used to be keyed on
-- (user_id, external_source, external_key) — per-user — so the same Jira/GitHub
-- ticket imported under different user_ids (legacy per-user watchers, or a
-- watcher reassigned to admin re-importing on its old cursor, or a second
-- watcher with the same JQL starting from an empty cursor) produced several
-- task rows for one ticket. Make "one task per external ticket, team-wide" a
-- hard database guarantee instead of relying on the soft "all watchers are
-- admin-owned" invariant.
--
-- Step 1: collapse existing duplicates to one row per (source, key). Keep the
-- row with real work over a fresh re-import: anything running/review/done or
-- archived or carrying a session outranks a plain unstarted todo; ties go to
-- the most recently updated (usually the admin-owned row with the correct
-- assignee). Deleting a duplicate cascade-deletes its messages, but the dropped
-- rows are unstarted todos with no conversation, so nothing of value is lost.
-- This MUST clear every duplicate or step 2's unique index would fail and roll
-- the whole migration back.
DELETE FROM tasks WHERE id IN (
    SELECT id FROM (
        SELECT id, ROW_NUMBER() OVER (
            PARTITION BY external_source, external_key
            ORDER BY
                (CASE WHEN status = 'todo' AND agent_session_id IS NULL AND archived_at IS NULL
                      THEN 1 ELSE 0 END) ASC,
                updated_at DESC,
                id ASC
        ) AS rn
        FROM tasks
        WHERE external_source IS NOT NULL
    ) ranked
    WHERE rn > 1
);

-- Step 2: swap the per-user index for a global one. Still partial so locally
-- authored tasks (external_source NULL) never collide.
DROP INDEX IF EXISTS idx_tasks_external;
CREATE UNIQUE INDEX idx_tasks_external
    ON tasks(external_source, external_key)
    WHERE external_source IS NOT NULL;
