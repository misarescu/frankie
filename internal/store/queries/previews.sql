-- Preview environments (M20.1, D219, D260).

-- A change request's preview is created queued, or has its desired heads and
-- entry points replaced. Its last push and expiry move forward only when the
-- desired heads changed (a new push), never back; a preview being removed is
-- left as it is (no row comes back, the caller reads it).
-- name: UpsertPreviewDesired :one
INSERT INTO previews (id, project_id, key, anchor_repo, anchor_number, run_id, desired, entries, last_push_at, expires_at, queued_at)
VALUES (@id, @project_id, @key, @anchor_repo, @anchor_number, sqlc.narg('run_id'), @desired::jsonb, @entries::jsonb, @pushed_at, @expires_at, now())
ON CONFLICT (project_id, anchor_repo, anchor_number) WHERE status <> 'removed' DO UPDATE SET
  run_id       = coalesce(EXCLUDED.run_id, previews.run_id),
  desired      = EXCLUDED.desired,
  entries      = EXCLUDED.entries,
  last_push_at = CASE WHEN previews.desired IS DISTINCT FROM EXCLUDED.desired THEN greatest(previews.last_push_at, EXCLUDED.last_push_at) ELSE previews.last_push_at END,
  expires_at   = CASE WHEN previews.desired IS DISTINCT FROM EXCLUDED.desired THEN greatest(previews.expires_at, EXCLUDED.expires_at) ELSE previews.expires_at END,
  updated_at   = now()
WHERE previews.status <> 'removing'
RETURNING *;

-- The preview of an anchor that still exists.
-- name: GetLivePreviewByAnchor :one
SELECT * FROM previews WHERE project_id = @project_id AND anchor_repo = @anchor_repo AND anchor_number = @anchor_number AND status <> 'removed';

-- name: GetPreview :one
SELECT * FROM previews WHERE id = @id;

-- The preview that exists under the key, else the latest that did.
-- name: GetPreviewByKey :one
SELECT * FROM previews WHERE key = @key ORDER BY (status <> 'removed') DESC, created_at DESC LIMIT 1;

-- The preview that exists and has an entry point on the host.
-- name: GetPreviewByHost :one
SELECT * FROM previews
WHERE status <> 'removed' AND entries @> jsonb_build_array(jsonb_build_object('host', @host::text))
LIMIT 1;

-- A project's previews that exist, oldest first.
-- name: ListLivePreviews :many
SELECT * FROM previews WHERE project_id = @project_id AND status <> 'removed' ORDER BY created_at, id;

-- A project's removed previews, the latest first.
-- name: ListRemovedPreviews :many
SELECT * FROM previews WHERE project_id = @project_id AND status = 'removed' ORDER BY removed_at DESC, id LIMIT @max_previews;

-- The previews of every project that exist, oldest first: what the reconciler keeps.
-- name: ListAllLivePreviews :many
SELECT * FROM previews WHERE status <> 'removed' ORDER BY created_at, id;

-- Moves a preview from one status to the next, only while it is still in the one
-- the caller saw. The error is replaced, deployed and driver state only when
-- given, the removal reason only when given, and a preview entering the queue
-- keeps the place it first took in it.
-- name: TransitionPreview :one
UPDATE previews
SET status        = @to_status::text,
    deployed      = coalesce(sqlc.narg('deployed')::jsonb, deployed),
    driver_state  = coalesce(sqlc.narg('driver_state')::jsonb, driver_state),
    error         = @error::text,
    remove_reason = coalesce(sqlc.narg('remove_reason')::text, remove_reason),
    queued_at     = CASE WHEN @to_status::text = 'queued' THEN coalesce(queued_at, now()) ELSE queued_at END,
    removed_at    = CASE WHEN @to_status::text = 'removed' THEN now() ELSE removed_at END,
    updated_at    = now()
WHERE id = @id AND status = @from_status::text
RETURNING *;

-- Moves the expiry of a preview that is not going away later, never earlier.
-- name: ExtendPreview :one
UPDATE previews SET expires_at = greatest(expires_at, @until), updated_at = now()
WHERE id = @id AND status NOT IN ('removing', 'removed')
RETURNING *;

-- The previews of an issue's change requests: the change request that anchors
-- one, or one of its run (the change requests of a run share a preview). The
-- ones that exist first.
-- name: ListPreviewsForIssue :many
SELECT p.* FROM previews p
WHERE EXISTS (
  SELECT 1 FROM change_requests c
  WHERE c.issue_id = @issue_id
    AND ((p.anchor_repo = c.repo AND p.anchor_number = c.number) OR (p.run_id IS NOT NULL AND p.run_id = c.run_id)))
ORDER BY (p.status <> 'removed') DESC, p.created_at DESC, p.id
LIMIT @max_previews;
