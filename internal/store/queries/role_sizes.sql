-- name: ListProjectRoleSizes :many
SELECT * FROM project_role_sizes WHERE project_id = @project_id ORDER BY role;

-- name: GetProjectRoleSize :one
SELECT * FROM project_role_sizes WHERE project_id = @project_id AND role = @role;

-- name: UpsertProjectRoleSize :exec
INSERT INTO project_role_sizes (project_id, role, cpu_request, cpu_limit, memory, updated_by)
VALUES (@project_id, @role, @cpu_request, @cpu_limit, @memory, @updated_by)
ON CONFLICT (project_id, role) DO UPDATE
SET cpu_request = EXCLUDED.cpu_request, cpu_limit = EXCLUDED.cpu_limit, memory = EXCLUDED.memory,
    updated_by = EXCLUDED.updated_by, updated_at = now();

-- name: DeleteProjectRoleSize :exec
DELETE FROM project_role_sizes WHERE project_id = @project_id AND role = @role;

-- The sizes of the project an issue is in, as a run of it starts.
-- name: ListRoleSizesForIssue :many
SELECT s.* FROM project_role_sizes s JOIN issues i ON i.project_id = s.project_id
WHERE i.id = @issue_id ORDER BY s.role;

-- What a project's recent finished agent steps used, per role: the last 30 of
-- each role finished since a time, with every reading present (D276).
-- name: ListRoleUsageSamples :many
SELECT role::text AS role, peak_memory_bytes::bigint AS peak_memory_bytes, cpu_seconds::float8 AS cpu_seconds,
       peak_cpu_millicores::int AS peak_cpu_millicores, started_at::timestamptz AS started_at, finished_at::timestamptz AS finished_at
FROM (
  SELECT sr.role, sr.peak_memory_bytes, sr.cpu_seconds, sr.peak_cpu_millicores, sr.started_at, sr.finished_at,
         row_number() OVER (PARTITION BY sr.role ORDER BY sr.finished_at DESC) AS n
  FROM step_runs sr
  JOIN runs r ON r.id = sr.run_id
  JOIN issues i ON i.id = r.issue_id
  WHERE i.project_id = @project_id AND sr.kind = 'agent' AND sr.status IN ('succeeded', 'failed')
    AND sr.role IS NOT NULL AND sr.peak_memory_bytes IS NOT NULL AND sr.cpu_seconds IS NOT NULL
    AND sr.peak_cpu_millicores IS NOT NULL AND sr.started_at IS NOT NULL AND sr.finished_at >= @since
) t
WHERE n <= 30
ORDER BY role, finished_at DESC;
