-- Roles are named permission sets (D188).
-- name: ListRoles :many
SELECT r.name, r.description, r.permissions, r.preset, r.created_at, r.updated_at,
       (SELECT count(*) FROM project_members m WHERE m.role = r.name)::bigint AS members,
       (SELECT count(*) FROM invite_projects ip WHERE ip.role = r.name)::bigint AS invites
FROM roles r
ORDER BY r.preset DESC, r.name ASC;

-- name: GetRole :one
SELECT * FROM roles WHERE name = @name;

-- name: CreateRole :one
INSERT INTO roles (name, description, permissions) VALUES (@name, @description, @permissions)
RETURNING *;

-- A preset keeps its name; the caller checks.
-- name: UpdateRole :one
UPDATE roles
SET name = @new_name, description = @description, permissions = @permissions, updated_at = now()
WHERE name = @name
RETURNING *;

-- name: DeleteRole :execrows
DELETE FROM roles WHERE name = @name AND NOT preset;

-- name: CountRoleUses :one
SELECT ((SELECT count(*) FROM project_members m WHERE m.role = @name)
      + (SELECT count(*) FROM invite_projects ip WHERE ip.role = @name))::bigint;
