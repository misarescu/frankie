-- +goose Up
-- modify "webhook_deliveries" table
ALTER TABLE "webhook_deliveries" ADD COLUMN "repo" text NULL;

-- +goose Down
-- reverse: modify "webhook_deliveries" table
ALTER TABLE "webhook_deliveries" DROP COLUMN "repo";
