-- +goose Up
-- create "model_providers" table
CREATE TABLE "model_providers" (
  "id" uuid NOT NULL,
  "kind" text NOT NULL,
  "name" text NOT NULL,
  "api_base" text NULL,
  "api_key_sealed" bytea NULL,
  "created_by" text NOT NULL DEFAULT '',
  "updated_by" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "model_providers_name_key" UNIQUE ("name"),
  CONSTRAINT "model_providers_kind_check" CHECK (kind = ANY (ARRAY['anthropic'::text, 'openai'::text, 'openrouter'::text, 'gemini'::text]))
);
-- create "model_provider_models" table
CREATE TABLE "model_provider_models" (
  "provider_id" uuid NOT NULL,
  "model_id" text NOT NULL,
  "input_usd_per_mtok" double precision NULL,
  "output_usd_per_mtok" double precision NULL,
  "rpm" integer NULL,
  "tpm" integer NULL,
  PRIMARY KEY ("provider_id", "model_id"),
  CONSTRAINT "model_provider_models_model_id_key" UNIQUE ("model_id"),
  CONSTRAINT "model_provider_models_provider_id_fkey" FOREIGN KEY ("provider_id") REFERENCES "model_providers" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "model_provider_models_input_usd_per_mtok_check" CHECK (input_usd_per_mtok >= (0)::double precision),
  CONSTRAINT "model_provider_models_output_usd_per_mtok_check" CHECK (output_usd_per_mtok >= (0)::double precision),
  CONSTRAINT "model_provider_models_rpm_check" CHECK (rpm > 0),
  CONSTRAINT "model_provider_models_tpm_check" CHECK (tpm > 0)
);

-- +goose Down
-- reverse: create "model_provider_models" table
DROP TABLE "model_provider_models";
-- reverse: create "model_providers" table
DROP TABLE "model_providers";
