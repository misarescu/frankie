-- +goose Up
-- modify "model_provider_models" table
ALTER TABLE "model_provider_models" ADD CONSTRAINT "model_provider_models_context_window_check" CHECK (context_window > 0), ADD COLUMN "upstream_id" text NULL, ADD COLUMN "display_name" text NULL, ADD COLUMN "reasoning_effort" text NULL, ADD COLUMN "context_window" integer NULL, ADD COLUMN "price_source" text NULL, ADD COLUMN "price_fetched_at" timestamptz NULL;

-- +goose Down
-- reverse: modify "model_provider_models" table
ALTER TABLE "model_provider_models" DROP COLUMN "price_fetched_at", DROP COLUMN "price_source", DROP COLUMN "context_window", DROP COLUMN "reasoning_effort", DROP COLUMN "display_name", DROP COLUMN "upstream_id", DROP CONSTRAINT "model_provider_models_context_window_check";
