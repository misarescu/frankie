-- The projects runs belong to (D187), whichever their subject: an issue's,
-- a release's, a flag's or a Verify run's project; a preview check's are the projects that
-- link its repository.
-- name: RunProjects :many
SELECT t.run_id, t.project_id FROM (
  SELECT r.id AS run_id, i.project_id FROM runs r JOIN issues i ON i.id = r.issue_id
  UNION
  SELECT r.id, rel.project_id FROM runs r JOIN releases rel ON rel.id = r.release_id
  UNION
  SELECT r.id, f.project_id FROM runs r JOIN flags f ON f.id = r.flag_id
  UNION
  SELECT r.id, v.project_id FROM runs r JOIN verify_runs v ON v.id = r.verify_run_id
  UNION
  SELECT r.id, pr.project_id
  FROM runs r
  JOIN preview_checks pc ON pc.id = r.preview_check_id
  JOIN repositories rp ON rp.full_name = pc.repo
  JOIN project_repositories pr ON pr.repository_id = rp.id
) t
WHERE t.run_id = ANY(@run_ids::uuid[]);

-- ListRecentRuns for a person who sees some projects only: a run is listed
-- when any project it belongs to is among them.
-- name: ListRecentRunsIn :many
SELECT r.id, r.status, r.created_at, r.started_at, r.finished_at,
       coalesce(i.key, '')::text AS issue_key, coalesce(i.title, '')::text AS issue_title,
       r.release_id, coalesce(rel.sha, '')::text AS release_sha, coalesce(rel.version, '')::text AS release_version,
       r.preview_check_id, coalesce(pc.repo, '')::text AS preview_check_repo, coalesce(pc.number, 0)::int AS preview_check_number,
       coalesce(pc.title, '')::text AS preview_check_title, coalesce(pc.change_request_url, '')::text AS preview_check_url,
       r.verify_run_id, coalesce(vr.target, '')::text AS verify_target,
       (SELECT coalesce(sum(s.cost_usd), 0)::float8 FROM step_runs s WHERE s.run_id = r.id) AS cost_usd
FROM runs r
LEFT JOIN issues i ON i.id = r.issue_id
LEFT JOIN releases rel ON rel.id = r.release_id
LEFT JOIN preview_checks pc ON pc.id = r.preview_check_id
LEFT JOIN verify_runs vr ON vr.id = r.verify_run_id
WHERE r.id IN (
  SELECT t.run_id FROM (
    SELECT r2.id AS run_id, i2.project_id FROM runs r2 JOIN issues i2 ON i2.id = r2.issue_id
    UNION
    SELECT r2.id, rel2.project_id FROM runs r2 JOIN releases rel2 ON rel2.id = r2.release_id
    UNION
    SELECT r2.id, f2.project_id FROM runs r2 JOIN flags f2 ON f2.id = r2.flag_id
    UNION
    SELECT r2.id, v2.project_id FROM runs r2 JOIN verify_runs v2 ON v2.id = r2.verify_run_id
    UNION
    SELECT r2.id, pr2.project_id
    FROM runs r2
    JOIN preview_checks pc2 ON pc2.id = r2.preview_check_id
    JOIN repositories rp2 ON rp2.full_name = pc2.repo
    JOIN project_repositories pr2 ON pr2.repository_id = rp2.id
  ) t
  WHERE t.project_id = ANY(@project_ids::uuid[])
)
ORDER BY r.created_at DESC
LIMIT @max_runs;
