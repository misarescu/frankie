-- Idempotent per gate StepRun: a retried Activity gets the approval it opened.
-- name: OpenApproval :one
INSERT INTO approvals (id, step_run_id, run_id, reason, commit_sha, change_request_url, expires_at, can_request_changes)
VALUES (@id, @step_run_id, @run_id, @reason, sqlc.narg('commit_sha'), sqlc.narg('change_request_url'), @expires_at, @can_request_changes)
ON CONFLICT (step_run_id) DO UPDATE SET updated_at = approvals.updated_at
RETURNING *;

-- name: GetApprovalByStepRun :one
SELECT * FROM approvals WHERE step_run_id = @step_run_id;

-- Compare-and-set from pending, so the first decision wins.
-- name: DecideApproval :one
UPDATE approvals
SET status = @status::text, decided_by = sqlc.narg('decided_by'), comment = sqlc.narg('comment'),
    decided_at = now(), updated_at = now()
WHERE step_run_id = @step_run_id AND status = 'pending'
RETURNING *;

-- The release agent's advice on a gate that still waits (M17, D211); a later
-- proposal replaces it. No row when the gate was decided.
-- name: SetApprovalAdvice :one
UPDATE approvals SET advice = @advice::jsonb, updated_at = now()
WHERE step_run_id = @step_run_id AND status = 'pending'
RETURNING *;

-- name: ExtendApproval :one
UPDATE approvals SET expires_at = @expires_at, updated_at = now()
WHERE step_run_id = @step_run_id AND status = 'pending'
RETURNING *;

-- The approvals inbox: pending decisions with what a human needs to decide
-- and what the API needs to signal the run's workflow. A release's gate (D139)
-- names the release where an issue's names the issue, and a preview check's
-- (D158) the change request, and a flag rollout's (D161) the flag.
-- name: ListPendingApprovals :many
SELECT a.*, s.step_id,
       COALESCE(i.key, 'release-' || left(rel.sha, 7), 'preview-' || pc.number, 'flag-' || f.key)::text AS issue_key,
       COALESCE(i.title, 'Release ' || left(rel.sha, 7) || ' of ' || rel.repo, pc.repo || '#' || pc.number || ' ' || pc.title,
                'Flag ' || f.key || ' of ' || fp.name)::text AS issue_title,
       COALESCE(fp.key_prefix, '')::text AS flag_project,
       r.temporal_workflow_id, r.temporal_run_id
FROM approvals a
JOIN step_runs s ON s.id = a.step_run_id
JOIN runs r ON r.id = a.run_id
LEFT JOIN issues i ON i.id = r.issue_id
LEFT JOIN releases rel ON rel.id = r.release_id
LEFT JOIN preview_checks pc ON pc.id = r.preview_check_id
LEFT JOIN flags f ON f.id = r.flag_id
LEFT JOIN projects fp ON fp.id = f.project_id
WHERE a.status = 'pending'
ORDER BY a.created_at, a.id;

-- name: GetPendingApproval :one
SELECT a.*, s.step_id,
       COALESCE(i.key, 'release-' || left(rel.sha, 7), 'preview-' || pc.number, 'flag-' || f.key)::text AS issue_key,
       COALESCE(i.title, 'Release ' || left(rel.sha, 7) || ' of ' || rel.repo, pc.repo || '#' || pc.number || ' ' || pc.title,
                'Flag ' || f.key || ' of ' || fp.name)::text AS issue_title,
       COALESCE(fp.key_prefix, '')::text AS flag_project,
       r.temporal_workflow_id, r.temporal_run_id
FROM approvals a
JOIN step_runs s ON s.id = a.step_run_id
JOIN runs r ON r.id = a.run_id
LEFT JOIN issues i ON i.id = r.issue_id
LEFT JOIN releases rel ON rel.id = r.release_id
LEFT JOIN preview_checks pc ON pc.id = r.preview_check_id
LEFT JOIN flags f ON f.id = r.flag_id
LEFT JOIN projects fp ON fp.id = f.project_id
WHERE a.step_run_id = @step_run_id AND a.status = 'pending';
