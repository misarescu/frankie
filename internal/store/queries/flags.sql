-- Records a flag a release introduces (D159); one that exists is returned as
-- it is, so introducing it again changes nothing.
-- name: UpsertFlag :one
INSERT INTO flags (id, project_id, key, issue_id, release_id, stage)
VALUES (@id, @project_id, @key, @issue_id, sqlc.narg('release_id'), sqlc.narg('stage'))
ON CONFLICT (project_id, key) DO UPDATE SET key = flags.key
RETURNING *;

-- name: GetFlag :one
SELECT * FROM flags WHERE project_id = @project_id AND key = @key;

-- A project's flags with the key of the issue that named each and the key of
-- its cleanup issue, once intake synced it, newest first.
-- name: ListProjectFlags :many
SELECT sqlc.embed(f), i.key AS issue_key, i.title AS issue_title, COALESCE(ci.key, '')::text AS cleanup_issue_key
FROM flags f JOIN issues i ON i.id = f.issue_id
LEFT JOIN issues ci ON ci.id = f.cleanup_issue_id
WHERE f.project_id = @project_id
ORDER BY f.created_at DESC, f.key;

-- name: GetFlagByID :one
SELECT * FROM flags WHERE id = @id;

-- Where a rollout step moved the flag (D161). Reaching full starts the cleanup
-- clock once; any step clears what held the rollout.
-- name: SetFlagState :one
UPDATE flags
SET state = @state::text, percentage = @percentage::int, held_reason = '',
    at_full_since = CASE WHEN @state::text = 'full' THEN COALESCE(at_full_since, now()) END,
    updated_at = now()
WHERE id = @id
RETURNING *;

-- Why a rollout waits: a rejected or timed-out step, a promotion that failed.
-- name: HoldFlag :one
UPDATE flags SET held_reason = @held_reason, updated_at = now() WHERE id = @id RETURNING *;

-- A flag's rollout runs, newest first.
-- name: ListFlagRuns :many
SELECT * FROM runs WHERE flag_id = @flag_id ORDER BY created_at DESC, id DESC;

-- The human gates of a project's flags that wait for a decision.
-- name: ListPendingFlagGates :many
SELECT f.key AS flag_key, a.step_run_id, a.run_id, s.step_id, a.reason, a.expires_at
FROM approvals a
JOIN step_runs s ON s.id = a.step_run_id
JOIN runs r ON r.id = a.run_id
JOIN flags f ON f.id = r.flag_id
WHERE a.status = 'pending' AND f.project_id = @project_id
ORDER BY a.created_at;

-- The flags of a project whose rollout runs (a run of the flag not ended).
-- name: ListFlagsWithActiveRun :many
SELECT DISTINCT r.flag_id::uuid AS flag_id
FROM runs r JOIN flags f ON f.id = r.flag_id
WHERE f.project_id = @project_id AND r.status IN ('pending', 'running');
