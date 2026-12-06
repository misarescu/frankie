-- +goose Up
-- create "project_role_sizes" table
CREATE TABLE "project_role_sizes" (
  "project_id" uuid NOT NULL,
  "role" text NOT NULL,
  "cpu_request" text NOT NULL,
  "cpu_limit" text NOT NULL,
  "memory" text NOT NULL,
  "updated_by" text NOT NULL,
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("project_id", "role"),
  CONSTRAINT "project_role_sizes_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION
);

-- +goose Down
-- reverse: create "project_role_sizes" table
DROP TABLE "project_role_sizes";
