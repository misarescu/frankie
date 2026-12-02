-- +goose Up
-- create index "project_repositories_primary_of_one_idx" to table: "project_repositories"
CREATE UNIQUE INDEX "project_repositories_primary_of_one_idx" ON "project_repositories" ("repository_id") WHERE is_primary;

-- +goose Down
-- reverse: create index "project_repositories_primary_of_one_idx" to table: "project_repositories"
DROP INDEX "project_repositories_primary_of_one_idx";
