-- +goose Up
-- modify "project_repositories" table
ALTER TABLE "project_repositories" ADD COLUMN "position" integer NOT NULL DEFAULT 0;

-- +goose Down
-- reverse: modify "project_repositories" table
ALTER TABLE "project_repositories" DROP COLUMN "position";
