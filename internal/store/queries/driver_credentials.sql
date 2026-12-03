-- name: CreateDriverCredential :one
INSERT INTO driver_credentials (id, name, kind, endpoint, username, secret_sealed, secret_hint, created_by, updated_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
RETURNING *;

-- name: GetDriverCredential :one
SELECT * FROM driver_credentials WHERE id = $1;

-- name: GetDriverCredentialByName :one
SELECT * FROM driver_credentials WHERE name = $1;

-- name: ListDriverCredentials :many
SELECT * FROM driver_credentials ORDER BY name ASC;

-- name: UpdateDriverCredential :one
UPDATE driver_credentials
SET
  endpoint = $2,
  username = $3,
  secret_sealed = $4,
  secret_hint = $5,
  updated_by = $6,
  updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeleteDriverCredential :execrows
DELETE FROM driver_credentials WHERE id = $1;
