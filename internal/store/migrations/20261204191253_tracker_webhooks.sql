-- +goose Up
-- modify "provider_hints" table
ALTER TABLE "provider_hints" ADD CONSTRAINT "provider_hints_one_connection" CHECK ((connection_id IS NULL) <> (tracker_connection_id IS NULL)), ALTER COLUMN "connection_id" DROP NOT NULL, ALTER COLUMN "repo" SET DEFAULT '', ADD COLUMN "tracker_connection_id" uuid NULL, ADD COLUMN "scope" text NOT NULL DEFAULT '', ADD CONSTRAINT "provider_hints_tracker_connection_id_fkey" FOREIGN KEY ("tracker_connection_id") REFERENCES "tracker_connections" ("id") ON UPDATE NO ACTION ON DELETE CASCADE;
-- modify "webhook_deliveries" table
ALTER TABLE "webhook_deliveries" ADD CONSTRAINT "webhook_deliveries_one_connection" CHECK ((connection_id IS NULL) <> (tracker_connection_id IS NULL)), ALTER COLUMN "connection_id" DROP NOT NULL, ADD COLUMN "tracker_connection_id" uuid NULL, ADD CONSTRAINT "webhook_deliveries_tracker_connection_id_fkey" FOREIGN KEY ("tracker_connection_id") REFERENCES "tracker_connections" ("id") ON UPDATE NO ACTION ON DELETE CASCADE;

-- +goose Down
-- reverse: modify "webhook_deliveries" table
ALTER TABLE "webhook_deliveries" DROP CONSTRAINT "webhook_deliveries_tracker_connection_id_fkey", DROP COLUMN "tracker_connection_id", ALTER COLUMN "connection_id" SET NOT NULL, DROP CONSTRAINT "webhook_deliveries_one_connection";
-- reverse: modify "provider_hints" table
ALTER TABLE "provider_hints" DROP CONSTRAINT "provider_hints_tracker_connection_id_fkey", DROP COLUMN "scope", DROP COLUMN "tracker_connection_id", ALTER COLUMN "repo" DROP DEFAULT, ALTER COLUMN "connection_id" SET NOT NULL, DROP CONSTRAINT "provider_hints_one_connection";
