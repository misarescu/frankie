-- Records a flag a release introduces (D159); one that exists is returned as
-- it is, so introducing it again changes nothing.
-- name: UpsertFlag :one
INSERT INTO flags (id, project_id, key, issue_id, release_id, stage)
VALUES (@id, @project_id, @key, @issue_id, sqlc.narg('release_id'), sqlc.narg('stage'))
ON CONFLICT (project_id, key) DO UPDATE SET key = flags.key
RETURNING *;

-- name: GetFlag :one
SELECT * FROM flags WHERE project_id = @project_id AND key = @key;

-- A project's flags with the key of the issue that named each and the key of
-- its cleanup issue, once intake synced it, newest first.
-- name: ListProjectFlags :many
SELECT sqlc.embed(f), i.key AS issue_key, i.title AS issue_title, COALESCE(ci.key, '')::text AS cleanup_issue_key
FROM flags f JOIN issues i ON i.id = f.issue_id
LEFT JOIN issues ci ON ci.id = f.cleanup_issue_id
WHERE f.project_id = @project_id
ORDER BY f.created_at DESC, f.key;
