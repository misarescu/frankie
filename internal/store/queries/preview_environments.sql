-- What the preview reconciler reads and keeps beside the previews table
-- (M20.1, D219, D262).

-- The run each open change request of a repository belongs to: the change
-- requests of one run form one preview (change set, D179). A change request no
-- run opened has no row.
-- name: ListOpenChangeRequestRuns :many
SELECT number, run_id FROM change_requests WHERE repo = @repo AND status = 'open' AND revert_of IS NULL;

-- Keeps what the driver returned for a preview as soon as it has it, so that
-- taking the preview down never needs a workflow's memory. Not a status change.
-- name: SetPreviewDriverState :one
UPDATE previews SET driver_state = @driver_state::jsonb, updated_at = now()
WHERE id = @id AND status <> 'removed'
RETURNING *;
