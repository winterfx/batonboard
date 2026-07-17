-- Global external-ticket dedup. MySQL twin of sqlite/016 — see that file for
-- the rationale and the keep-the-row-with-work ranking. The derived `ranked`
-- table is materialised, which lets MySQL DELETE from tasks while ranking it in
-- a subquery (a direct self-reference would be rejected).
--
-- Step 1: collapse duplicates to one row per (source, key). Must clear every
-- duplicate or step 2's UNIQUE KEY fails and rolls the migration back.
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

-- Step 2: swap the per-user UNIQUE KEY for a global one. MySQL treats NULLs as
-- distinct, so locally authored tasks (external_source NULL) still never
-- collide — matching the pre-change behaviour.
ALTER TABLE tasks DROP INDEX idx_tasks_external,
    ADD UNIQUE KEY idx_tasks_external (external_source, external_key);
