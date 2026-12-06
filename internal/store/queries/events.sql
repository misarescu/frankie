-- name: AppendEvent :one
INSERT INTO events (id, run_id, step_run_id, session_id, ts, type, payload)
VALUES (@id, sqlc.narg('run_id'), sqlc.narg('step_run_id'), sqlc.narg('session_id'), @ts, @type, @payload)
RETURNING *;

-- Replay or resume a run's stream: events strictly after after_seq, in order.
-- name: ListRunEvents :many
SELECT * FROM events
WHERE run_id = @run_id AND seq > @after_seq
ORDER BY seq
LIMIT @max_events;

-- Whether a step run has an event of a type (M21, D271): a step that must act
-- once on a retry looks for the event that records its act.
-- name: HasStepRunEvent :one
SELECT EXISTS (SELECT 1 FROM events WHERE step_run_id = @step_run_id AND type = @type)::boolean AS found;

-- Wakes live transcript streams; inside a transaction it is delivered on commit.
-- name: NotifyEvent :exec
SELECT pg_notify('frankie_events', @run_id::text);
