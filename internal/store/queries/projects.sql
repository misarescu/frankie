-- name: CreateProject :one
INSERT INTO projects (id, name, key_prefix)
VALUES (@id, @name, @key_prefix)
RETURNING *;

-- name: GetProjectByName :one
SELECT * FROM projects WHERE name = @name;

-- Allocates the next issue number; the row lock serializes concurrent callers.
-- name: AllocateIssueNumber :one
UPDATE projects
SET next_issue_number = next_issue_number + 1, updated_at = now()
WHERE id = @id
RETURNING key_prefix, (next_issue_number - 1)::integer AS number;

-- Takes an issue number the project's tracker chose (D231): the project's
-- counter moves past it, so a number is never allocated twice.
-- name: ReserveIssueNumber :one
UPDATE projects
SET next_issue_number = greatest(next_issue_number, sqlc.arg(number)::integer + 1), updated_at = now()
WHERE id = @id
RETURNING key_prefix;

-- Serializes changes to a project's issue graph, so two concurrent edits cannot
-- together close a cycle that each alone would not.
-- name: LockProject :exec
SELECT id FROM projects WHERE id = @id FOR UPDATE;

-- name: ListProjects :many
SELECT * FROM projects ORDER BY name;

-- name: GetProject :one
SELECT * FROM projects WHERE id = @id;

-- name: SetProjectSpecApproval :exec
UPDATE projects SET spec_approval = @spec_approval, updated_at = now()
WHERE id = @id AND spec_approval IS DISTINCT FROM @spec_approval;

-- planApproval of the repo's config, synced by intake (D273).
-- name: SetProjectPlanApproval :exec
UPDATE projects SET plan_approval = @plan_approval, updated_at = now()
WHERE id = @id AND plan_approval IS DISTINCT FROM @plan_approval;

-- flags.enabled of the repo's config, synced by intake (D159).
-- name: SetProjectFlagsEnabled :exec
UPDATE projects SET flags_enabled = @flags_enabled, updated_at = now()
WHERE id = @id AND flags_enabled IS DISTINCT FROM @flags_enabled;

-- name: LockProjectRow :one
SELECT * FROM projects WHERE id = @id FOR UPDATE;

-- name: SetProjectFlagCleanupDays :exec
UPDATE projects SET flag_cleanup_days = @flag_cleanup_days, updated_at = now() WHERE id = @id;

-- name: CreateProjectSettingChange :one
INSERT INTO project_setting_changes (id, project_id, setting, old_value, new_value, changed_by)
VALUES (@id, @project_id, @setting, @old_value, @new_value, @changed_by)
RETURNING *;

-- A project's setting changes, newest first.
-- name: ListProjectSettingChanges :many
SELECT * FROM project_setting_changes WHERE project_id = @project_id
ORDER BY created_at DESC, id DESC LIMIT @max_changes;

-- triage of the repo's config, synced by intake (D220, D270).
-- name: SetProjectTriageMode :exec
UPDATE projects SET triage_mode = @triage_mode, updated_at = now()
WHERE id = @id AND triage_mode IS DISTINCT FROM @triage_mode;
