-- +goose Up
-- modify "deployments" table
ALTER TABLE "deployments" ADD COLUMN "flag_verifications" jsonb NULL;

-- +goose Down
-- reverse: modify "deployments" table
ALTER TABLE "deployments" DROP COLUMN "flag_verifications";
