-- +goose Up
-- modify "git_connections" table
ALTER TABLE "git_connections" ADD COLUMN "webhook_secret_ciphertext" bytea NULL;
-- create "provider_hints" table
CREATE TABLE "provider_hints" (
  "id" bigserial NOT NULL,
  "connection_id" uuid NOT NULL,
  "repo" text NOT NULL,
  "kind" text NOT NULL,
  "number" integer NULL,
  "sha" text NULL,
  "received_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "provider_hints_connection_id_fkey" FOREIGN KEY ("connection_id") REFERENCES "git_connections" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "provider_hints_kind_check" CHECK (kind = ANY (ARRAY['issue'::text, 'change_request'::text, 'ci'::text]))
);
-- create index "provider_hints_received_at_idx" to table: "provider_hints"
CREATE INDEX "provider_hints_received_at_idx" ON "provider_hints" ("received_at");
-- create "repository_webhooks" table
CREATE TABLE "repository_webhooks" (
  "repository_id" uuid NOT NULL,
  "status" text NOT NULL,
  "hook_id" text NOT NULL DEFAULT '',
  "message" text NOT NULL DEFAULT '',
  "checked_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("repository_id"),
  CONSTRAINT "repository_webhooks_repository_id_fkey" FOREIGN KEY ("repository_id") REFERENCES "repositories" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "repository_webhooks_status_check" CHECK (status = ANY (ARRAY['registered'::text, 'error'::text]))
);
-- create "webhook_deliveries" table
CREATE TABLE "webhook_deliveries" (
  "provider" text NOT NULL,
  "delivery_id" text NOT NULL,
  "connection_id" uuid NOT NULL,
  "received_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("provider", "delivery_id"),
  CONSTRAINT "webhook_deliveries_connection_id_fkey" FOREIGN KEY ("connection_id") REFERENCES "git_connections" ("id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- create index "webhook_deliveries_received_at_idx" to table: "webhook_deliveries"
CREATE INDEX "webhook_deliveries_received_at_idx" ON "webhook_deliveries" ("received_at");

-- +goose Down
-- reverse: create index "webhook_deliveries_received_at_idx" to table: "webhook_deliveries"
DROP INDEX "webhook_deliveries_received_at_idx";
-- reverse: create "webhook_deliveries" table
DROP TABLE "webhook_deliveries";
-- reverse: create "repository_webhooks" table
DROP TABLE "repository_webhooks";
-- reverse: create index "provider_hints_received_at_idx" to table: "provider_hints"
DROP INDEX "provider_hints_received_at_idx";
-- reverse: create "provider_hints" table
DROP TABLE "provider_hints";
-- reverse: modify "git_connections" table
ALTER TABLE "git_connections" DROP COLUMN "webhook_secret_ciphertext";
