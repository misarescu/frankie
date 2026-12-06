-- The issue an agent's open-issue request wrote (D177), if it wrote one.
-- name: GetAgentIssue :one
SELECT i.* FROM issues i JOIN agent_issues a ON a.issue_id = i.id
WHERE a.step_run_id = @step_run_id AND a.request_id = @request_id;

-- name: CountAgentIssues :one
SELECT count(*) FROM agent_issues WHERE step_run_id = @step_run_id;

-- Idempotent per request, as the write it records.
-- name: AddAgentIssue :exec
INSERT INTO agent_issues (step_run_id, request_id, run_id, issue_id)
VALUES (@step_run_id, @request_id, @run_id, @issue_id)
ON CONFLICT (step_run_id, request_id) DO NOTHING;

-- Where an agent-proposed issue came from: the run and step that opened it, and
-- the issue that run works on (none for a run of no issue).
-- name: GetAgentIssueOrigin :one
SELECT a.run_id, a.step_run_id, sr.step_id, src.key AS source_issue_key
FROM agent_issues a
JOIN step_runs sr ON sr.id = a.step_run_id
JOIN runs r ON r.id = a.run_id
LEFT JOIN issues src ON src.id = r.issue_id
WHERE a.issue_id = @issue_id;

-- An open issue of the project that an agent proposed with this folded title
-- (D268): the oldest, so the answer stays the same. The fold is
-- domain.FoldTitle: lower case, white space runs as one space, no trailing
-- spaces or punctuation. A canceled, merged, released or done proposal no longer
-- blocks a new one.
-- name: FindAgentProposedByTitle :one
SELECT * FROM issues
WHERE project_id = @project_id
  AND labels @> ARRAY['agent-proposed']::text[]
  AND status NOT IN ('canceled', 'merged', 'released', 'done')
  AND regexp_replace(lower(regexp_replace(btrim(title), '\s+', ' ', 'g')), '[ .,;:!?''"`)-]+$', '') = @folded_title::text
ORDER BY created_at, id
LIMIT 1;
