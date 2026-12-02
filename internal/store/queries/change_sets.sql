-- Idempotent: submitting the same change set again keeps its status.
-- name: InsertChangeSet :one
INSERT INTO change_sets (id, project_id, issue_id, run_id, story_id)
VALUES (@id, @project_id, @issue_id, @run_id, @story_id)
ON CONFLICT (id) DO UPDATE SET updated_at = change_sets.updated_at
RETURNING *;

-- name: GetChangeSet :one
SELECT * FROM change_sets WHERE id = @id;

-- A change set that ended (merged, released, reverted, broken) keeps its status.
-- name: TransitionChangeSet :one
UPDATE change_sets
SET status = @status::text, reason = sqlc.narg('reason')::text, updated_at = now()
WHERE id = @id AND status NOT IN ('merged', 'released', 'reverted', 'broken')
RETURNING *;

-- The change requests of a set, in the order they were made.
-- name: ListChangeSetChangeRequests :many
SELECT * FROM change_requests WHERE change_set_id = @change_set_id ORDER BY created_at, id;

-- Whether a change request belongs to a change set across issues that has not
-- merged as a whole yet (D199): its issue then waits for the set, not for its
-- own merge.
-- name: IsJointChangeSetOpen :one
SELECT EXISTS (SELECT 1 FROM change_sets WHERE id = @change_set_id AND story_id IS NOT NULL AND status <> 'merged')::boolean AS open;

-- The issues of the merged change requests of a set, each once.
-- name: ListChangeSetMergedIssues :many
SELECT DISTINCT issue_id FROM change_requests WHERE change_set_id = @change_set_id AND status = 'merged' AND revert_of IS NULL;
