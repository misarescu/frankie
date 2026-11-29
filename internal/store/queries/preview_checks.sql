-- Idempotent per head: a retried Activity gets the check it recorded.
-- name: UpsertPreviewCheck :one
INSERT INTO preview_checks (id, repo, number, change_request_url, title, branch, base_branch, head_sha, temporal_workflow_id)
VALUES (@id, @repo, @number, @change_request_url, @title, @branch, @base_branch, @head_sha, @temporal_workflow_id)
ON CONFLICT (repo, number, head_sha) DO UPDATE SET updated_at = preview_checks.updated_at
RETURNING *;

-- name: GetPreviewCheck :one
SELECT * FROM preview_checks WHERE id = @id;

-- Holds the check's row until the transaction ends, so that its run is created
-- once.
-- name: LockPreviewCheck :one
SELECT id FROM preview_checks WHERE id = @id FOR UPDATE;

-- A check's runs, newest first.
-- name: ListPreviewCheckRuns :many
SELECT * FROM runs WHERE preview_check_id = @preview_check_id ORDER BY created_at DESC, id DESC;

-- Every check of the repo's change requests, newest first: the poller skips
-- the heads they cover, and the page of a project's runs shows them.
-- name: ListPreviewChecksForRepo :many
SELECT * FROM preview_checks WHERE repo = @repo ORDER BY created_at DESC, id DESC
LIMIT @max_checks;

-- The checks of one change request that still run or wait: a newer head
-- supersedes them.
-- name: ListActivePreviewChecksForChangeRequest :many
SELECT * FROM preview_checks
WHERE repo = @repo AND number = @number AND status IN ('running', 'waiting')
ORDER BY created_at, id;

-- Moves an active check to its next status, or repeats the one it has, so a
-- retried Activity reports what was recorded.
-- name: SetPreviewCheckStatus :one
UPDATE preview_checks
SET status       = @status::text,
    summary      = CASE WHEN status IN ('running', 'waiting') AND @summary::text <> '' THEN @summary::text ELSE summary END,
    preview_url  = CASE WHEN status IN ('running', 'waiting') AND @preview_url::text <> '' THEN @preview_url::text ELSE preview_url END,
    finished_at  = CASE WHEN @status::text IN ('running', 'waiting') THEN NULL ELSE coalesce(finished_at, now()) END,
    updated_at   = now()
WHERE id = @id AND (status IN ('running', 'waiting') OR status = @status::text)
RETURNING *;
