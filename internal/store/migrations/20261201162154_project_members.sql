-- +goose Up
-- create "project_members" table
CREATE TABLE "project_members" (
  "project_id" uuid NOT NULL,
  "user_id" uuid NOT NULL,
  "role" text NOT NULL,
  "created_by" text NOT NULL,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("project_id", "user_id"),
  CONSTRAINT "project_members_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "project_members_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "project_members_role_check" CHECK (role = ANY (ARRAY['admin'::text, 'member'::text, 'viewer'::text]))
);
-- create index "project_members_user_idx" to table: "project_members"
CREATE INDEX "project_members_user_idx" ON "project_members" ("user_id");

-- +goose Down
-- reverse: create index "project_members_user_idx" to table: "project_members"
DROP INDEX "project_members_user_idx";
-- reverse: create "project_members" table
DROP TABLE "project_members";
