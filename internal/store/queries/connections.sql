-- name: CreateGitConnection :one
INSERT INTO git_connections (
  id, name, provider, auth_type, base_url, api_url,
  app_id, installation_id, username, encrypted_credential, credential_hint, created_by
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING *;

-- name: GetGitConnection :one
SELECT * FROM git_connections WHERE id = $1;

-- name: GetGitConnectionByName :one
SELECT * FROM git_connections WHERE name = $1;

-- name: ListGitConnections :many
SELECT
  c.*,
  count(r.id)::integer AS repository_count
FROM git_connections c
LEFT JOIN repositories r ON r.connection_id = c.id
GROUP BY c.id
ORDER BY c.created_at ASC, c.id ASC;

-- name: UpdateGitConnection :one
UPDATE git_connections
SET
  name = $2,
  base_url = $3,
  api_url = $4,
  app_id = $5,
  installation_id = $6,
  username = $7,
  encrypted_credential = $8,
  credential_hint = $9,
  updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeleteGitConnection :execrows
DELETE FROM git_connections WHERE id = $1;

-- name: CountRepositoriesByConnection :one
SELECT count(*) FROM repositories WHERE connection_id = $1;

-- name: CreateRepository :one
INSERT INTO repositories (id, connection_id, full_name, clone_url, base_branch)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetRepository :one
SELECT * FROM repositories WHERE id = $1;

-- name: GetRepositoryByFullName :one
SELECT * FROM repositories WHERE lower(full_name) = lower($1);

-- name: UpdateRepository :one
UPDATE repositories
SET
  connection_id = $2,
  clone_url = $3,
  base_branch = $4,
  updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeleteRepository :execrows
DELETE FROM repositories WHERE id = $1;

-- name: LinkProjectRepository :exec
INSERT INTO project_repositories (project_id, repository_id, is_primary)
VALUES ($1, $2, $3)
ON CONFLICT (project_id, repository_id) DO NOTHING;

-- name: UnlinkRepository :exec
DELETE FROM project_repositories WHERE repository_id = $1;

-- name: ListProjectIDsByRepository :many
SELECT project_id FROM project_repositories WHERE repository_id = $1;

-- name: CountProjectRepositories :one
SELECT count(*) FROM project_repositories WHERE project_id = $1;

-- name: CountProjectIssues :one
SELECT count(*) FROM issues WHERE project_id = $1;

-- name: CountProjectReleases :one
SELECT count(*) FROM releases WHERE project_id = $1;

-- name: DeleteProject :exec
DELETE FROM projects WHERE id = $1;

-- name: GetPrimaryRepositoryForProject :one
SELECT
  r.*,
  c.provider AS connection_provider,
  c.name AS connection_name
FROM project_repositories pr
JOIN repositories r ON r.id = pr.repository_id
JOIN git_connections c ON c.id = r.connection_id
WHERE pr.project_id = $1 AND pr.is_primary = true
LIMIT 1;

-- name: ListRepositoriesWithDetails :many
SELECT
  r.id,
  r.connection_id,
  r.full_name,
  r.clone_url,
  r.base_branch,
  r.created_at,
  r.updated_at,
  c.name AS connection_name,
  c.provider AS connection_provider,
  p.id AS project_id,
  p.name AS project_name,
  p.key_prefix AS project_key_prefix
FROM repositories r
JOIN git_connections c ON c.id = r.connection_id
LEFT JOIN project_repositories pr ON pr.repository_id = r.id AND pr.is_primary = true
LEFT JOIN projects p ON p.id = pr.project_id
ORDER BY r.full_name ASC;

-- name: ListActiveProjectRepositories :many
SELECT
  p.id AS project_id,
  p.name AS project_name,
  p.key_prefix AS project_key_prefix,
  r.id AS repository_id,
  r.connection_id,
  r.full_name,
  r.clone_url,
  r.base_branch,
  c.provider AS connection_provider
FROM project_repositories pr
JOIN projects p ON p.id = pr.project_id
JOIN repositories r ON r.id = pr.repository_id
JOIN git_connections c ON c.id = r.connection_id
WHERE pr.is_primary = true
ORDER BY p.name ASC;

-- name: HasBootstrapMarker :one
SELECT EXISTS (SELECT 1 FROM bootstrap_markers WHERE key = $1);

-- name: MarkBootstrapApplied :exec
INSERT INTO bootstrap_markers (key) VALUES ($1)
ON CONFLICT (key) DO NOTHING;
