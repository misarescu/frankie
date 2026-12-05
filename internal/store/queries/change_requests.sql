-- Idempotent: re-recording the same provider change request updates its head.
-- name: UpsertChangeRequest :one
INSERT INTO change_requests (id, issue_id, run_id, repo, number, provider_ref, branch, head_sha)
VALUES (@id, @issue_id, @run_id, @repo, @number, @provider_ref, @branch, @head_sha)
ON CONFLICT (repo, number) DO UPDATE
SET head_sha = EXCLUDED.head_sha, run_id = EXCLUDED.run_id, updated_at = now()
RETURNING *;

-- name: ListChangeRequestsForIssue :many
SELECT * FROM change_requests WHERE issue_id = @issue_id ORDER BY created_at;

-- The repositories of the run, other than this change request, with no merged
-- change request: an issue across several repositories (M15, D175) is merged
-- only when the last one is. A closed one holds the issue back too, since its
-- change never merged; a repository whose closed change request was replaced and
-- merged does not count.
-- name: CountRepositoriesLeftToMerge :one
SELECT count(DISTINCT c.repo)::int AS remaining
FROM change_requests c
WHERE c.run_id = @run_id AND c.id <> @id AND c.revert_of IS NULL
  AND NOT EXISTS (
    SELECT 1 FROM change_requests m WHERE m.run_id = c.run_id AND m.repo = c.repo AND m.status = 'merged' AND m.revert_of IS NULL);

-- A change request of a revert (M15, D179): the change request it reverts is the
-- one its change set merged, and it belongs to the same set.
-- name: UpsertRevertChangeRequest :one
INSERT INTO change_requests (id, issue_id, run_id, repo, number, provider_ref, branch, head_sha, change_set_id, revert_of)
VALUES (@id, @issue_id, @run_id, @repo, @number, @provider_ref, @branch, @head_sha, @change_set_id, @revert_of)
ON CONFLICT (repo, number) DO UPDATE
SET head_sha = EXCLUDED.head_sha, updated_at = now()
RETURNING *;

-- name: SetChangeRequestChangeSet :one
UPDATE change_requests SET change_set_id = @change_set_id, updated_at = now() WHERE id = @id RETURNING *;

-- Compare-and-set from merged to reverted: a revert change request took the
-- merge back out (M15, D179).
-- name: MarkChangeRequestReverted :one
UPDATE change_requests SET status = 'reverted', updated_at = now() WHERE id = @id AND status = 'merged' RETURNING *;

-- Whether a run of an issue opened the change request, in any state (D158).
-- name: ChangeRequestRecorded :one
SELECT EXISTS (SELECT 1 FROM change_requests WHERE repo = @repo AND number = @number)::bool AS recorded;

-- name: GetChangeRequest :one
SELECT * FROM change_requests WHERE id = @id;

-- Open change requests whose issue waits for a person: the ones that can be merged
-- on the provider (D61).
-- name: ListChangeRequestsAwaitingMerge :many
SELECT * FROM change_requests
WHERE status = 'open' AND issue_id IN (SELECT id FROM issues WHERE status = 'awaiting_human')
  -- An issue whose run is still going waits inside it (D91); its run, or the
  -- merge queue, sees a merge made by hand.
  AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.issue_id = change_requests.issue_id AND r.status IN ('pending', 'running'))
ORDER BY created_at, id;

-- Compare-and-set from open to merged or closed. A merge records when, and
-- the commit it made when known (D110).
-- name: FinishChangeRequest :one
UPDATE change_requests
SET status     = @status::text,
    merge_sha  = CASE WHEN @status::text = 'merged' THEN sqlc.narg('merge_sha')::text ELSE merge_sha END,
    merged_at  = CASE WHEN @status::text = 'merged' THEN now() ELSE merged_at END,
    updated_at = now()
WHERE id = @id AND status = 'open'
RETURNING *;

-- A project's change requests that merged through an issue's run, or were
-- reverted since, newest first, with their issue and whether a person's revert
-- of the issue is in flight (D228).
-- name: ListRecentMergedChangeRequests :many
SELECT sqlc.embed(c), i.key AS issue_key, i.title AS issue_title, i.status AS issue_status,
  EXISTS (SELECT 1 FROM runs r WHERE r.issue_id = i.id AND r.workflow_version = 'revert@1' AND r.status IN ('pending', 'running'))::bool AS reverting
FROM change_requests c
JOIN issues i ON i.id = c.issue_id
WHERE i.project_id = @project_id AND c.revert_of IS NULL AND c.status IN ('merged', 'reverted')
ORDER BY c.merged_at DESC NULLS LAST, c.updated_at DESC
LIMIT @max_rows;

-- A change request's address on its provider, for the previews page (M20.1, D264).
-- name: GetChangeRequestRef :one
SELECT provider_ref FROM change_requests WHERE repo = @repo AND number = @number;
