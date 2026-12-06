-- Triage (D220, D270): which workflow an issue runs, kept on the issue as a
-- domain.TriageDecision. Every change locks the issue first (LockIssue), so a
-- person's decision and the workflow's result do not interleave.

-- name: SetIssueTriage :one
UPDATE issues SET triage = @triage, updated_at = now()
WHERE id = @id
RETURNING *;

-- The decisions that wait for a person, oldest first.
-- name: ListIssuesAwaitingTriage :many
SELECT * FROM issues
WHERE triage IS NOT NULL AND triage->>'state' = 'awaiting'
ORDER BY updated_at, number;
