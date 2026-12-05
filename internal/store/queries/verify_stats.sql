-- What the Verify pages show of each run beside its row (M20, D252): how much
-- evidence it saved, how many findings it filed, what its agent steps spent and
-- its newest agent run, read for many runs at once.
-- name: VerifyRunStats :many
SELECT v.id AS verify_run_id,
       (SELECT count(*) FROM verify_evidence e WHERE e.verify_run_id = v.id)::int AS evidence,
       (SELECT count(*) FROM verify_findings f WHERE f.verify_run_id = v.id)::int AS findings,
       (SELECT coalesce(sum(s.cost_usd), 0)::float8 FROM step_runs s JOIN runs r ON r.id = s.run_id WHERE r.verify_run_id = v.id) AS cost_usd,
       (SELECT r.id FROM runs r WHERE r.verify_run_id = v.id ORDER BY r.created_at DESC, r.id DESC LIMIT 1)::uuid AS run_id
FROM verify_runs v
WHERE v.id = ANY(@ids::uuid[]);
