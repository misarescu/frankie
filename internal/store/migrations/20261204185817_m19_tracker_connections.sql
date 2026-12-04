-- +goose Up
-- create "tracker_connections" table
CREATE TABLE "tracker_connections" (
  "id" uuid NOT NULL,
  "name" text NOT NULL,
  "kind" text NOT NULL,
  "base_url" text NOT NULL DEFAULT '',
  "auth_type" text NOT NULL,
  "username" text NOT NULL DEFAULT '',
  "credential_ciphertext" bytea NOT NULL DEFAULT '\x',
  "refresh_token_ciphertext" bytea NULL,
  "token_expires_at" timestamptz NULL,
  "cloud_id" text NOT NULL DEFAULT '',
  "credential_hint" text NOT NULL DEFAULT '',
  "acts_as" text NOT NULL DEFAULT '',
  "needs_reauth" boolean NOT NULL DEFAULT false,
  "webhook_secret_ciphertext" bytea NULL,
  "webhook_expires_at" timestamptz NULL,
  "webhook_error" text NOT NULL DEFAULT '',
  "created_by" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "tracker_connections_name_key" UNIQUE ("name"),
  CONSTRAINT "tracker_connections_auth_type_check" CHECK (auth_type = ANY (ARRAY['token'::text, 'oauth'::text])),
  CONSTRAINT "tracker_connections_kind_check" CHECK (kind = ANY (ARRAY['jira'::text, 'linear'::text]))
);
-- create "tracker_oauth_apps" table
CREATE TABLE "tracker_oauth_apps" (
  "kind" text NOT NULL,
  "client_id" text NOT NULL,
  "client_secret_ciphertext" bytea NOT NULL,
  "created_by" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("kind"),
  CONSTRAINT "tracker_oauth_apps_kind_check" CHECK (kind = ANY (ARRAY['jira'::text, 'linear'::text]))
);
-- modify "projects" table
ALTER TABLE "projects" ADD COLUMN "tracker_connection_id" uuid NULL, ADD COLUMN "tracker_scope" text NOT NULL DEFAULT '', ADD COLUMN "tracker_filter" text NOT NULL DEFAULT '', ADD CONSTRAINT "projects_tracker_connection_id_fkey" FOREIGN KEY ("tracker_connection_id") REFERENCES "tracker_connections" ("id") ON UPDATE NO ACTION ON DELETE RESTRICT;
-- create index "projects_tracker_scope_idx" to table: "projects"
CREATE UNIQUE INDEX "projects_tracker_scope_idx" ON "projects" ("tracker_connection_id", "tracker_scope") WHERE (tracker_connection_id IS NOT NULL);
-- create "tracker_oauth_states" table
CREATE TABLE "tracker_oauth_states" (
  "state" text NOT NULL,
  "user_id" uuid NOT NULL,
  "connection_id" uuid NOT NULL,
  "expires_at" timestamptz NOT NULL,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("state"),
  CONSTRAINT "tracker_oauth_states_connection_id_fkey" FOREIGN KEY ("connection_id") REFERENCES "tracker_connections" ("id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- create index "tracker_oauth_states_expires_at_idx" to table: "tracker_oauth_states"
CREATE INDEX "tracker_oauth_states_expires_at_idx" ON "tracker_oauth_states" ("expires_at");

-- +goose Down
-- reverse: create index "tracker_oauth_states_expires_at_idx" to table: "tracker_oauth_states"
DROP INDEX "tracker_oauth_states_expires_at_idx";
-- reverse: create "tracker_oauth_states" table
DROP TABLE "tracker_oauth_states";
-- reverse: create index "projects_tracker_scope_idx" to table: "projects"
DROP INDEX "projects_tracker_scope_idx";
-- reverse: modify "projects" table
ALTER TABLE "projects" DROP CONSTRAINT "projects_tracker_connection_id_fkey", DROP COLUMN "tracker_filter", DROP COLUMN "tracker_scope", DROP COLUMN "tracker_connection_id";
-- reverse: create "tracker_oauth_apps" table
DROP TABLE "tracker_oauth_apps";
-- reverse: create "tracker_connections" table
DROP TABLE "tracker_connections";
