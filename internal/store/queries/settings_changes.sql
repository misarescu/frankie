-- name: CreateSettingsChange :one
INSERT INTO settings_changes (id, kind, subject, actor, detail)
VALUES (@id, @kind, @subject, @actor, @detail)
RETURNING *;

-- name: ListSettingsChanges :many
SELECT * FROM settings_changes ORDER BY created_at DESC, id DESC LIMIT @max_changes;
