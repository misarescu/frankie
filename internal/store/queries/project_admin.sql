-- The Settings > Projects page and the project delete (D183).

-- Issues of every project by status.
-- name: ListProjectIssueCounts :many
SELECT project_id, status, count(*)::bigint AS n FROM issues GROUP BY project_id, status;

-- People with a role override in a project (D173).
-- name: ListProjectMemberCounts :many
SELECT project_id, count(*)::bigint AS n FROM project_members GROUP BY project_id;

-- name: RenameProject :one
UPDATE projects SET name = @name, updated_at = now() WHERE id = @id RETURNING *;

-- What keeps a project from being deleted: work that is still moving.
-- name: ProjectDeleteBlockers :one
SELECT
  (SELECT count(*) FROM issues i
    WHERE i.project_id = @id AND i.status NOT IN ('merged', 'released', 'done', 'failed', 'canceled'))::bigint AS open_issues,
  (SELECT count(*) FROM runs r
    WHERE r.status IN ('pending', 'running')
      AND (r.issue_id IN (SELECT pi.id FROM issues pi WHERE pi.project_id = @id)
        OR r.release_id IN (SELECT pr.id FROM releases pr WHERE pr.project_id = @id)
        OR r.flag_id IN (SELECT pf.id FROM flags pf WHERE pf.project_id = @id)
        OR r.verify_run_id IN (SELECT pv.id FROM verify_runs pv WHERE pv.project_id = @id)))::bigint
    + (SELECT count(*) FROM verify_runs av WHERE av.project_id = @id AND av.status IN ('queued', 'running'))::bigint AS active_runs,
  (SELECT count(*) FROM change_requests cr JOIN issues i ON i.id = cr.issue_id
    WHERE i.project_id = @id AND cr.status = 'open')::bigint AS open_change_requests,
  (SELECT count(*) FROM change_sets cs
    WHERE cs.project_id = @id AND cs.status IN ('pending', 'admitted', 'ready', 'merging'))::bigint AS active_change_sets,
  (SELECT count(*) FROM releases rl
    WHERE rl.project_id = @id AND rl.status IN ('pending', 'in_progress'))::bigint AS active_releases;

-- The purge of a project's history, in the order the foreign keys allow. Each
-- statement reaches the project's issues, releases and flags by project_id.
-- name: PurgeProjectRunChildren :exec
WITH r AS (
  SELECT id FROM runs
  WHERE issue_id IN (SELECT pi.id FROM issues pi WHERE pi.project_id = @id)
     OR release_id IN (SELECT pr.id FROM releases pr WHERE pr.project_id = @id)
     OR flag_id IN (SELECT pf.id FROM flags pf WHERE pf.project_id = @id)
     OR verify_run_id IN (SELECT pv.id FROM verify_runs pv WHERE pv.project_id = @id)
), sr AS (SELECT id FROM step_runs WHERE run_id IN (SELECT id FROM r)),
e AS (DELETE FROM events WHERE run_id IN (SELECT id FROM r) OR step_run_id IN (SELECT id FROM sr)),
g AS (DELETE FROM gate_results WHERE step_run_id IN (SELECT id FROM sr)),
a AS (DELETE FROM approvals WHERE run_id IN (SELECT id FROM r) OR step_run_id IN (SELECT id FROM sr)),
q AS (DELETE FROM questions WHERE run_id IN (SELECT id FROM r) OR step_run_id IN (SELECT id FROM sr))
DELETE FROM agent_issues WHERE run_id IN (SELECT id FROM r) OR step_run_id IN (SELECT id FROM sr)
  OR issue_id IN (SELECT pi.id FROM issues pi WHERE pi.project_id = @id);

-- name: PurgeProjectChangeRequests :exec
DELETE FROM change_requests WHERE issue_id IN (SELECT pi.id FROM issues pi WHERE pi.project_id = @id);

-- name: PurgeProjectChangeSets :exec
DELETE FROM change_sets WHERE project_id = @id;

-- name: PurgeProjectStepRuns :exec
DELETE FROM step_runs WHERE run_id IN (SELECT id FROM runs WHERE issue_id IN (SELECT pi.id FROM issues pi WHERE pi.project_id = @id)
    OR release_id IN (SELECT pr.id FROM releases pr WHERE pr.project_id = @id) OR flag_id IN (SELECT pf.id FROM flags pf WHERE pf.project_id = @id)
    OR verify_run_id IN (SELECT pv.id FROM verify_runs pv WHERE pv.project_id = @id));

-- name: PurgeProjectRuns :exec
DELETE FROM runs WHERE issue_id IN (SELECT pi.id FROM issues pi WHERE pi.project_id = @id)
    OR release_id IN (SELECT pr.id FROM releases pr WHERE pr.project_id = @id) OR flag_id IN (SELECT pf.id FROM flags pf WHERE pf.project_id = @id)
    OR verify_run_id IN (SELECT pv.id FROM verify_runs pv WHERE pv.project_id = @id);

-- name: PurgeProjectFlags :exec
DELETE FROM flags WHERE project_id = @id;

-- A project's Verify runs go after their agent runs, with what hangs off them
-- (D247): its proofs, evidence, findings, credentials and schedule marks go
-- with it.
-- name: PurgeProjectVerify :exec
WITH vr AS (SELECT pv.id FROM verify_runs pv WHERE pv.project_id = @id),
vrc AS (DELETE FROM verify_run_changes WHERE verify_run_id IN (SELECT id FROM vr)),
ve AS (DELETE FROM verify_evidence WHERE verify_run_id IN (SELECT id FROM vr)),
vf AS (DELETE FROM verify_findings WHERE verify_run_id IN (SELECT id FROM vr)),
vc AS (DELETE FROM verify_credentials WHERE project_id = @id),
vs AS (DELETE FROM verify_schedules WHERE project_id = @id)
DELETE FROM verify_runs WHERE id IN (SELECT id FROM vr);

-- name: PurgeProjectReleaseChildren :exec
WITH rl AS (SELECT pr.id FROM releases pr WHERE pr.project_id = @id),
ri AS (DELETE FROM release_issues WHERE release_id IN (SELECT id FROM rl) OR issue_id IN (SELECT pi.id FROM issues pi WHERE pi.project_id = @id)),
rc AS (DELETE FROM release_commits WHERE release_id IN (SELECT id FROM rl))
DELETE FROM deployments WHERE release_id IN (SELECT id FROM rl);

-- name: PurgeProjectReleases :exec
DELETE FROM releases WHERE project_id = @id;

-- Issues of other projects that name one of this project's issues as their
-- parent lose the parent; dependency edges to or from this project's issues go.
-- name: PurgeProjectIssueLinks :exec
WITH p AS (UPDATE issues SET parent_id = NULL WHERE project_id <> @id AND parent_id IN (SELECT pi.id FROM issues pi WHERE pi.project_id = @id)),
s AS (DELETE FROM issue_spec_edits WHERE issue_id IN (SELECT pi.id FROM issues pi WHERE pi.project_id = @id))
DELETE FROM issue_dependencies WHERE issue_id IN (SELECT pi.id FROM issues pi WHERE pi.project_id = @id)
   OR depends_on_id IN (SELECT pi.id FROM issues pi WHERE pi.project_id = @id);

-- name: PurgeProjectIssues :exec
DELETE FROM issues WHERE project_id = @id;

-- name: PurgeProjectSettingChanges :exec
DELETE FROM project_setting_changes WHERE project_id = @id;

-- name: PurgeProjectMembers :exec
DELETE FROM project_members WHERE project_id = @id;
