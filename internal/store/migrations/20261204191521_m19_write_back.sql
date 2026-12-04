-- +goose Up
-- modify "issues" table
ALTER TABLE "issues" ADD COLUMN "source_started_at" timestamptz NULL;
-- modify "projects" table
ALTER TABLE "projects" ADD COLUMN "tracker_statuses" jsonb NOT NULL DEFAULT '{}';

-- +goose Down
-- reverse: modify "projects" table
ALTER TABLE "projects" DROP COLUMN "tracker_statuses";
-- reverse: modify "issues" table
ALTER TABLE "issues" DROP COLUMN "source_started_at";
