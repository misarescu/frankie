-- +goose Up
-- modify "issues" table
ALTER TABLE "issues" ADD COLUMN "repository_id" uuid NULL, ADD CONSTRAINT "issues_repository_id_fkey" FOREIGN KEY ("repository_id") REFERENCES "repositories" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION;
-- create index "issues_repository_id_idx" to table: "issues"
CREATE INDEX "issues_repository_id_idx" ON "issues" ("repository_id") WHERE (repository_id IS NOT NULL);

-- +goose Down
-- reverse: create index "issues_repository_id_idx" to table: "issues"
DROP INDEX "issues_repository_id_idx";
-- reverse: modify "issues" table
ALTER TABLE "issues" DROP CONSTRAINT "issues_repository_id_fkey", DROP COLUMN "repository_id";
