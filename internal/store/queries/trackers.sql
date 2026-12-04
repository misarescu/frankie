-- Issue tracker connections, their OAuth apps and a project's tracker (M19,
-- D213, D232).

-- name: UpsertTrackerOAuthApp :one
INSERT INTO tracker_oauth_apps (kind, client_id, client_secret_ciphertext, created_by)
VALUES (@kind, @client_id, @client_secret_ciphertext, @created_by)
ON CONFLICT (kind) DO UPDATE
SET client_id = EXCLUDED.client_id,
    client_secret_ciphertext = EXCLUDED.client_secret_ciphertext,
    updated_at = now()
RETURNING *;

-- name: GetTrackerOAuthApp :one
SELECT * FROM tracker_oauth_apps WHERE kind = @kind;

-- name: ListTrackerOAuthApps :many
SELECT * FROM tracker_oauth_apps ORDER BY kind;

-- name: DeleteTrackerOAuthApp :execrows
DELETE FROM tracker_oauth_apps WHERE kind = @kind;

-- name: CreateTrackerConnection :one
INSERT INTO tracker_connections (
  id, name, kind, base_url, auth_type, username, credential_ciphertext, credential_hint, created_by
)
VALUES (@id, @name, @kind, @base_url, @auth_type, @username, @credential_ciphertext, @credential_hint, @created_by)
RETURNING *;

-- name: GetTrackerConnection :one
SELECT * FROM tracker_connections WHERE id = @id;

-- The connection row held for the rest of the transaction, so two refreshes of
-- a rotating refresh token cannot race.
-- name: LockTrackerConnection :one
SELECT * FROM tracker_connections WHERE id = @id FOR UPDATE;

-- name: ListTrackerConnections :many
SELECT
  c.*,
  (SELECT count(*) FROM projects p WHERE p.tracker_connection_id = c.id)::integer AS project_count
FROM tracker_connections c
ORDER BY c.created_at ASC, c.id ASC;

-- name: UpdateTrackerConnection :one
UPDATE tracker_connections
SET name = @name, base_url = @base_url, username = @username, updated_at = now()
WHERE id = @id
RETURNING *;

-- A token or key a person typed: it replaces the credential and clears the
-- reauthorization flag.
-- name: SetTrackerConnectionCredential :one
UPDATE tracker_connections
SET credential_ciphertext = @credential_ciphertext,
    credential_hint = @credential_hint,
    needs_reauth = false,
    updated_at = now()
WHERE id = @id
RETURNING *;

-- An OAuth grant or refresh: the token pair, with the site the grant reaches
-- when it is known (empty keeps the stored one).
-- name: SetTrackerConnectionTokens :one
UPDATE tracker_connections
SET credential_ciphertext = @credential_ciphertext,
    refresh_token_ciphertext = @refresh_token_ciphertext,
    token_expires_at = @token_expires_at,
    credential_hint = @credential_hint,
    base_url = CASE WHEN @base_url::text = '' THEN base_url ELSE @base_url::text END,
    cloud_id = CASE WHEN @cloud_id::text = '' THEN cloud_id ELSE @cloud_id::text END,
    acts_as = CASE WHEN @acts_as::text = '' THEN acts_as ELSE @acts_as::text END,
    needs_reauth = false,
    updated_at = now()
WHERE id = @id
RETURNING *;

-- name: SetTrackerConnectionActsAs :exec
UPDATE tracker_connections SET acts_as = @acts_as, updated_at = now() WHERE id = @id;

-- name: SetTrackerConnectionNeedsReauth :exec
UPDATE tracker_connections SET needs_reauth = @needs_reauth, updated_at = now()
WHERE id = @id AND needs_reauth IS DISTINCT FROM @needs_reauth;

-- name: DeleteTrackerConnection :execrows
DELETE FROM tracker_connections WHERE id = @id;

-- name: CountProjectsOfTrackerConnection :one
SELECT count(*) FROM projects WHERE tracker_connection_id = @id;

-- name: CreateTrackerOAuthState :exec
INSERT INTO tracker_oauth_states (state, user_id, connection_id, expires_at)
VALUES (@state, @user_id, @connection_id, @expires_at);

-- A state is used once: reading it deletes it.
-- name: ConsumeTrackerOAuthState :one
DELETE FROM tracker_oauth_states
WHERE state = @state AND expires_at > @now
RETURNING *;

-- name: DeleteExpiredTrackerOAuthStates :execrows
DELETE FROM tracker_oauth_states WHERE expires_at <= @now;

-- name: GetProjectTracker :one
SELECT tracker_connection_id, tracker_scope, tracker_filter, tracker_statuses FROM projects WHERE id = @id;

-- name: SetProjectTracker :exec
UPDATE projects
SET tracker_connection_id = @tracker_connection_id,
    tracker_scope = @tracker_scope,
    tracker_filter = @tracker_filter,
    updated_at = now()
WHERE id = @id;

-- The projects other than one that take issues from a connection's scope.
-- name: ListOtherProjectsUsingTrackerScope :many
SELECT * FROM projects
WHERE tracker_connection_id = @connection_id AND tracker_scope = @scope AND id <> @except_id
ORDER BY name;

-- The projects that use a connection.
-- name: ListProjectsOfTrackerConnection :many
SELECT * FROM projects WHERE tracker_connection_id = @id ORDER BY name;

-- tracker.statuses of the repo's config, synced by intake (D233).
-- name: SetProjectTrackerStatuses :exec
UPDATE projects SET tracker_statuses = @tracker_statuses, updated_at = now()
WHERE id = @id AND tracker_statuses IS DISTINCT FROM @tracker_statuses::jsonb;
