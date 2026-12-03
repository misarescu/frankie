-- Roles are named permission sets (D188).
-- name: ListRoles :many
SELECT r.name, r.description, r.permissions, r.preset, r.created_at, r.updated_at,
       (SELECT count(*) FROM project_members m WHERE m.role = r.name)::bigint AS members,
       (SELECT count(*) FROM invite_projects ip JOIN user_invites i ON i.id = ip.invite_id
        WHERE ip.role = r.name AND i.accepted_at IS NULL AND i.expires_at > now())::bigint AS invites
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

-- Memberships and pending invites; an accepted or expired invite holds no role.
-- name: CountRoleUses :one
SELECT ((SELECT count(*) FROM project_members m WHERE m.role = @name)
      + (SELECT count(*) FROM invite_projects ip JOIN user_invites i ON i.id = ip.invite_id
         WHERE ip.role = @name AND i.accepted_at IS NULL AND i.expires_at > now()))::bigint;

-- What accepted and expired invites recorded of a role about to be deleted.
-- name: DeleteSpentInviteRoles :exec
DELETE FROM invite_projects ip USING user_invites i
WHERE ip.invite_id = i.id AND ip.role = @name AND (i.accepted_at IS NOT NULL OR i.expires_at <= now());
