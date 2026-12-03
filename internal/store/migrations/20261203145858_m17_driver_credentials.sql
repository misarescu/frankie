-- +goose Up
-- create "driver_credentials" table
CREATE TABLE "driver_credentials" (
  "id" uuid NOT NULL,
  "name" text NOT NULL,
  "kind" text NOT NULL,
  "endpoint" text NOT NULL,
  "username" text NOT NULL DEFAULT '',
  "secret_sealed" bytea NOT NULL,
  "secret_hint" text NOT NULL DEFAULT '',
  "created_by" text NOT NULL DEFAULT '',
  "updated_by" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "driver_credentials_name_key" UNIQUE ("name"),
  CONSTRAINT "driver_credentials_kind_check" CHECK (kind = ANY (ARRAY['argocd'::text, 'oci-registry'::text])),
  CONSTRAINT "driver_credentials_name_check" CHECK (name ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'::text)
);

-- +goose Down
-- reverse: create "driver_credentials" table
DROP TABLE "driver_credentials";
