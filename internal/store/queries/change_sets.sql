-- Idempotent: submitting the same change set again keeps its status.
-- name: InsertChangeSet :one
INSERT INTO change_sets (id, project_id, issue_id, run_id)
VALUES (@id, @project_id, @issue_id, @run_id)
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
