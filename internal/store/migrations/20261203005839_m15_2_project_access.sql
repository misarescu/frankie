-- +goose Up
-- create "roles" table
CREATE TABLE "roles" (
  "name" text NOT NULL,
  "description" text NOT NULL DEFAULT '',
  "permissions" text[] NOT NULL,
  "preset" boolean NOT NULL DEFAULT false,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("name"),
  CONSTRAINT "roles_name_check" CHECK (name ~ '^[a-z][a-z0-9-]{0,31}$'::text)
);
-- seed the preset roles (D188); the application keeps their permission sets in
-- internal/domain/access.go, and an administrator may edit them afterwards
INSERT INTO "roles" ("name", "description", "permissions", "preset") VALUES
  ('admin', 'Everything in the project, including its members.',
   ARRAY['agents.interact', 'gates.changes', 'gates.releases', 'issues.run', 'issues.write', 'members.manage', 'project.settings', 'project.view', 'specs.edit', 'workflows.edit'], true),
  ('member', 'Everything in the project except managing its members.',
   ARRAY['agents.interact', 'gates.changes', 'gates.releases', 'issues.run', 'issues.write', 'project.settings', 'project.view', 'specs.edit', 'workflows.edit'], true),
  ('viewer', 'Read the project.', ARRAY['project.view'], true);
-- create "invite_projects" table
CREATE TABLE "invite_projects" (
  "invite_id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "role" text NOT NULL,
  PRIMARY KEY ("invite_id", "project_id"),
  CONSTRAINT "invite_projects_invite_id_fkey" FOREIGN KEY ("invite_id") REFERENCES "user_invites" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "invite_projects_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "invite_projects_role_fkey" FOREIGN KEY ("role") REFERENCES "roles" ("name") ON UPDATE CASCADE ON DELETE NO ACTION
);
-- modify "project_members" table
ALTER TABLE "project_members" DROP CONSTRAINT "project_members_role_check", ADD CONSTRAINT "project_members_role_fkey" FOREIGN KEY ("role") REFERENCES "roles" ("name") ON UPDATE CASCADE ON DELETE NO ACTION;

-- D187: a project becomes visible only to its members, so every existing user
-- becomes a member of every existing project with their deployment role; a
-- D173 override already in place wins. Administrators see every project
-- regardless, so their rows only record the role they held.
INSERT INTO "project_members" ("project_id", "user_id", "role", "created_by")
SELECT p."id", u."id", u."role", 'migration (D187)'
FROM "projects" p CROSS JOIN "users" u
ON CONFLICT ("project_id", "user_id") DO NOTHING;

-- +goose Down
-- reverse: modify "project_members" table
ALTER TABLE "project_members" DROP CONSTRAINT "project_members_role_fkey", ADD CONSTRAINT "project_members_role_check" CHECK (role = ANY (ARRAY['admin'::text, 'member'::text, 'viewer'::text]));
-- reverse: create "invite_projects" table
DROP TABLE "invite_projects";
-- reverse: create "roles" table
DROP TABLE "roles";
