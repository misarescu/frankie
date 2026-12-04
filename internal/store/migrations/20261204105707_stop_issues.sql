-- +goose Up
-- modify "issues" table
ALTER TABLE "issues" ADD COLUMN "stopped_at" timestamptz NULL, ADD COLUMN "stopped_by" text NULL;
-- modify "runs" table
ALTER TABLE "runs" ADD COLUMN "stop_requested_at" timestamptz NULL, ADD COLUMN "stop_requested_by" text NULL;

-- +goose Down
-- reverse: modify "runs" table
ALTER TABLE "runs" DROP COLUMN "stop_requested_by", DROP COLUMN "stop_requested_at";
-- reverse: modify "issues" table
ALTER TABLE "issues" DROP COLUMN "stopped_by", DROP COLUMN "stopped_at";
