-- Plan proposals (D178): the planner's breakdown of an epic, kept on the epic.
-- Every change locks the epic first, so edits, decisions and the writes of an
-- approval do not interleave.

-- name: LockIssue :one
SELECT * FROM issues WHERE id = @id FOR UPDATE;

-- name: SetPlanProposal :one
UPDATE issues SET plan_proposal = @plan_proposal, updated_at = now()
WHERE id = @id
RETURNING *;

-- name: ClearPlanProposal :exec
UPDATE issues SET plan_proposal = NULL, updated_at = now() WHERE id = @id;

-- The proposals that wait for a person or are being written, oldest first.
-- name: ListIssuesWithPlan :many
SELECT * FROM issues
WHERE plan_proposal IS NOT NULL AND plan_proposal->>'state' IN ('proposed', 'approving')
ORDER BY updated_at, number;
