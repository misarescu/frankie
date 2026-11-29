-- Flags that have stayed at full for their project's cleanup days and have no
-- cleanup issue, opened or recorded (D154, D163). A project with 0 days is
-- due the moment its flag reaches full.
-- name: ListFlagsDueCleanup :many
SELECT f.* FROM flags f JOIN projects p ON p.id = f.project_id
WHERE f.project_id = @project_id
  AND f.state = 'full'
  AND f.at_full_since IS NOT NULL
  AND f.cleanup_issue_id IS NULL
  AND f.cleanup_issue_ref = ''
  AND f.at_full_since + make_interval(days => p.flag_cleanup_days) <= @now::timestamptz
ORDER BY f.at_full_since, f.key;

-- Flags whose cleanup issue is opened on the provider but not yet synced into
-- an issue of the factory.
-- name: ListFlagsAwaitingCleanupIssue :many
SELECT * FROM flags
WHERE project_id = @project_id AND cleanup_issue_ref <> '' AND cleanup_issue_id IS NULL
ORDER BY created_at, key;

-- The first reference and the first issue linked stay: a flag has one cleanup
-- issue, and recording it again returns the flag as it is.
-- name: SetFlagCleanupRef :one
UPDATE flags SET
  cleanup_issue_ref = CASE WHEN cleanup_issue_ref = '' THEN @ref ELSE cleanup_issue_ref END,
  updated_at = now()
WHERE id = @id
RETURNING *;

-- name: SetFlagCleanupIssue :one
UPDATE flags SET cleanup_issue_id = COALESCE(cleanup_issue_id, @issue_id), updated_at = now()
WHERE id = @id
RETURNING *;
