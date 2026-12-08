-- Verify runs, their evidence and findings, credentials and schedules (M20,
-- D217, D247).

-- name: CreateVerifyRun :one
INSERT INTO verify_runs (id, project_id, target, trigger, release_id, map_sha, budget_usd, temporal_workflow_id, requested_by)
VALUES (@id, @project_id, @target, @trigger, sqlc.narg('release_id'), @map_sha, @budget_usd, @temporal_workflow_id, @requested_by)
RETURNING *;

-- name: GetVerifyRun :one
SELECT * FROM verify_runs WHERE id = @id;

-- A queued run starts; a run already running is left as it is, so a retried
-- activity does not move started_at.
-- name: StartVerifyRun :one
UPDATE verify_runs
SET status = 'running', started_at = COALESCE(started_at, now())
WHERE id = @id AND status IN ('queued', 'running')
RETURNING *;

-- The map commit the run resolved, once known.
-- name: SetVerifyRunMapSHA :one
UPDATE verify_runs SET map_sha = @map_sha WHERE id = @id AND status IN ('queued', 'running') RETURNING *;

-- The budget the run resolved (the target's, else the verifier role's), once
-- known.
-- name: SetVerifyRunBudget :one
UPDATE verify_runs SET budget_usd = @budget_usd WHERE id = @id AND status IN ('queued', 'running') RETURNING *;

-- Holds the run's row until the transaction ends, so that its agent run is
-- created once.
-- name: LockVerifyRun :one
SELECT id FROM verify_runs WHERE id = @id FOR UPDATE;

-- A run that is not over ends with a status, its summary and report. A run
-- that is over is left as it is.
-- name: FinishVerifyRun :one
UPDATE verify_runs
SET status = @status, summary = @summary, report = sqlc.narg('report'),
    started_at = COALESCE(started_at, now()), finished_at = now()
WHERE id = @id AND status IN ('queued', 'running')
RETURNING *;

-- A project's runs, newest first, of one target when given.
-- name: ListVerifyRuns :many
SELECT * FROM verify_runs
WHERE project_id = @project_id AND (@target::text = '' OR target = @target::text)
ORDER BY created_at DESC, id DESC
LIMIT @max_runs;

-- The newest run of a target that a release started (D281).
-- name: LatestReleaseVerifyRun :one
SELECT * FROM verify_runs
WHERE project_id = @project_id AND target = @target AND release_id = @release_id::uuid
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- The newest run of each of a project's targets.
-- name: LatestVerifyRuns :many
SELECT DISTINCT ON (target) * FROM verify_runs
WHERE project_id = @project_id
ORDER BY target, created_at DESC, id DESC;

-- Runs that are not over, for a project (for its deletion and for a target's
-- single-flight check).
-- name: ListActiveVerifyRuns :many
SELECT * FROM verify_runs
WHERE project_id = @project_id AND status IN ('queued', 'running') AND (@target::text = '' OR target = @target::text)
ORDER BY created_at, id;

-- The agent runs of a Verify run, newest first.
-- name: ListVerifyRunRuns :many
SELECT * FROM runs WHERE verify_run_id = @verify_run_id ORDER BY created_at DESC, id DESC;

-- What a Verify run's agent steps spent on models.
-- name: VerifyRunSpend :one
SELECT coalesce(sum(s.cost_usd), 0)::float8
FROM step_runs s JOIN runs r ON r.id = s.run_id
WHERE r.verify_run_id = @verify_run_id;

-- name: AddVerifyEvidence :one
INSERT INTO verify_evidence (id, verify_run_id, object_key, kind, content_type, size_bytes, caption)
VALUES (@id, @verify_run_id, @object_key, @kind, @content_type, @size_bytes, @caption)
RETURNING *;

-- name: GetVerifyEvidence :one
SELECT * FROM verify_evidence WHERE id = @id;

-- name: ListVerifyEvidence :many
SELECT * FROM verify_evidence WHERE verify_run_id = @verify_run_id ORDER BY created_at, id;

-- Evidence rows by id, for the proofs that cite them (D286).
-- name: ListVerifyEvidenceByIDs :many
SELECT * FROM verify_evidence WHERE id = ANY(@ids::uuid[]) ORDER BY created_at, id;

-- One row per run and fingerprint: filing a finding again returns the row it
-- made the first time.
-- name: AddVerifyFinding :one
INSERT INTO verify_findings (id, verify_run_id, fingerprint, title, action, issue_id, issue_ref)
VALUES (@id, @verify_run_id, @fingerprint, @title, @action, sqlc.narg('issue_id'), @issue_ref)
ON CONFLICT (verify_run_id, fingerprint) DO UPDATE SET fingerprint = verify_findings.fingerprint
RETURNING *;

-- name: ListVerifyFindings :many
SELECT * FROM verify_findings WHERE verify_run_id = @verify_run_id ORDER BY created_at, id;

-- One row per run and issue: proving an issue again returns the row it made the
-- first time, so a retried activity records each proof once (D286).
-- name: RecordVerifyRunChange :one
INSERT INTO verify_run_changes (id, verify_run_id, release_id, issue_id, status, notes, steps, evidence_ids)
VALUES (@id, @verify_run_id, sqlc.narg('release_id'), @issue_id, @status, @notes, @steps, @evidence_ids::uuid[])
ON CONFLICT (verify_run_id, issue_id) DO UPDATE SET issue_id = verify_run_changes.issue_id
RETURNING *;

-- The proofs a release's Verify runs recorded, oldest first.
-- name: ListVerifyChangesForRelease :many
SELECT * FROM verify_run_changes WHERE release_id = @release_id::uuid ORDER BY created_at, id;

-- An issue's proofs, newest first.
-- name: ListVerifyChangesForIssue :many
SELECT * FROM verify_run_changes WHERE issue_id = @issue_id ORDER BY created_at DESC, id DESC;

-- A Verify run's proofs, oldest first.
-- name: ListVerifyChangesForRun :many
SELECT * FROM verify_run_changes WHERE verify_run_id = @verify_run_id ORDER BY created_at, id;

-- The verified proofs of a project that no feature-map update has fed yet
-- (D286).
-- name: ListUnmappedVerifiedChanges :many
SELECT c.* FROM verify_run_changes c
JOIN verify_runs v ON v.id = c.verify_run_id
WHERE v.project_id = @project_id AND c.status = 'verified' AND c.mapped_in_issue = ''
ORDER BY c.created_at, c.id;

-- Records that a feature-map issue took these proofs, so the next update does
-- not repeat them (D286). Returns how many rows changed.
-- name: MarkVerifyChangesMapped :execrows
UPDATE verify_run_changes SET mapped_in_issue = @mapped_in_issue WHERE id = ANY(@ids::uuid[]);

-- name: CreateVerifyCredential :one
INSERT INTO verify_credentials (id, project_id, target, name, secret_sealed, secret_hint, created_by, updated_by)
VALUES (@id, @project_id, @target, @name, @secret_sealed, @secret_hint, @by, @by)
RETURNING *;

-- name: GetVerifyCredential :one
SELECT * FROM verify_credentials WHERE id = @id;

-- A project's credentials, by target then name; of one target when given.
-- name: ListVerifyCredentials :many
SELECT * FROM verify_credentials
WHERE project_id = @project_id AND (@target::text = '' OR target = @target::text)
ORDER BY target, name;

-- name: UpdateVerifyCredentialSecret :one
UPDATE verify_credentials
SET secret_sealed = @secret_sealed, secret_hint = @secret_hint, updated_by = @updated_by, updated_at = now()
WHERE id = @id
RETURNING *;

-- name: DeleteVerifyCredential :execrows
DELETE FROM verify_credentials WHERE id = @id;

-- name: GetVerifySchedule :one
SELECT last_fired_at FROM verify_schedules WHERE project_id = @project_id AND target = @target AND kind = @kind;

-- name: SetVerifySchedule :exec
INSERT INTO verify_schedules (project_id, target, kind, last_fired_at)
VALUES (@project_id, @target, @kind, @last_fired_at)
ON CONFLICT (project_id, target, kind) DO UPDATE SET last_fired_at = EXCLUDED.last_fired_at;
