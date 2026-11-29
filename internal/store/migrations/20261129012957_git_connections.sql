-- +goose Up
-- create "bootstrap_markers" table
CREATE TABLE "bootstrap_markers" (
  "key" text NOT NULL,
  "applied_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("key")
);
-- create "git_connections" table
CREATE TABLE "git_connections" (
  "id" uuid NOT NULL,
  "name" text NOT NULL,
  "provider" text NOT NULL,
  "auth_type" text NOT NULL,
  "base_url" text NOT NULL,
  "api_url" text NOT NULL DEFAULT '',
  "app_id" bigint NULL,
  "installation_id" bigint NULL,
  "username" text NOT NULL DEFAULT '',
  "encrypted_credential" bytea NOT NULL,
  "credential_hint" text NOT NULL DEFAULT '',
  "created_by" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "git_connections_name_key" UNIQUE ("name"),
  CONSTRAINT "git_connections_auth_check" CHECK (((auth_type = 'github_app'::text) AND (provider = 'github'::text) AND (app_id IS NOT NULL) AND (app_id > 0) AND (installation_id IS NOT NULL) AND (installation_id > 0)) OR ((auth_type = 'token'::text) AND (app_id IS NULL) AND (installation_id IS NULL))),
  CONSTRAINT "git_connections_auth_type_check" CHECK (auth_type = ANY (ARRAY['token'::text, 'github_app'::text])),
  CONSTRAINT "git_connections_provider_check" CHECK (provider = ANY (ARRAY['github'::text, 'gitlab'::text, 'bitbucket'::text]))
);
-- create "repositories" table
CREATE TABLE "repositories" (
  "id" uuid NOT NULL,
  "connection_id" uuid NOT NULL,
  "full_name" text NOT NULL,
  "clone_url" text NOT NULL,
  "base_branch" text NOT NULL DEFAULT 'main',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "repositories_full_name_key" UNIQUE ("full_name"),
  CONSTRAINT "repositories_connection_id_fkey" FOREIGN KEY ("connection_id") REFERENCES "git_connections" ("id") ON UPDATE NO ACTION ON DELETE RESTRICT
);
-- create index "repositories_connection_id_idx" to table: "repositories"
CREATE INDEX "repositories_connection_id_idx" ON "repositories" ("connection_id");
-- create "project_repositories" table
CREATE TABLE "project_repositories" (
  "project_id" uuid NOT NULL,
  "repository_id" uuid NOT NULL,
  "is_primary" boolean NOT NULL DEFAULT true,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("project_id", "repository_id"),
  CONSTRAINT "project_repositories_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "project_repositories_repository_id_fkey" FOREIGN KEY ("repository_id") REFERENCES "repositories" ("id") ON UPDATE NO ACTION ON DELETE RESTRICT
);
-- create index "project_repositories_one_primary_idx" to table: "project_repositories"
CREATE UNIQUE INDEX "project_repositories_one_primary_idx" ON "project_repositories" ("project_id") WHERE is_primary;
-- create index "project_repositories_repository_id_idx" to table: "project_repositories"
CREATE INDEX "project_repositories_repository_id_idx" ON "project_repositories" ("repository_id");

-- +goose Down
-- reverse: create index "project_repositories_repository_id_idx" to table: "project_repositories"
DROP INDEX "project_repositories_repository_id_idx";
-- reverse: create index "project_repositories_one_primary_idx" to table: "project_repositories"
DROP INDEX "project_repositories_one_primary_idx";
-- reverse: create "project_repositories" table
DROP TABLE "project_repositories";
-- reverse: create index "repositories_connection_id_idx" to table: "repositories"
DROP INDEX "repositories_connection_id_idx";
-- reverse: create "repositories" table
DROP TABLE "repositories";
-- reverse: create "git_connections" table
DROP TABLE "git_connections";
-- reverse: create "bootstrap_markers" table
DROP TABLE "bootstrap_markers";
