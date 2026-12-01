-- +goose Up
-- modify "deployments" table
ALTER TABLE "deployments" ADD COLUMN "not_deployed" text[] NOT NULL DEFAULT '{}';
-- modify "releases" table
ALTER TABLE "releases" DROP CONSTRAINT "releases_project_repo_sha_key", ADD COLUMN "member_key" text NOT NULL DEFAULT '', ADD CONSTRAINT "releases_project_repo_sha_members_key" UNIQUE ("project_id", "repo", "sha", "member_key");
-- create "release_commits" table
CREATE TABLE "release_commits" (
  "release_id" uuid NOT NULL,
  "repo" text NOT NULL,
  "sha" text NOT NULL,
  "position" integer NOT NULL,
  PRIMARY KEY ("release_id", "repo"),
  CONSTRAINT "release_commits_release_id_fkey" FOREIGN KEY ("release_id") REFERENCES "releases" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "release_commits_position_check" CHECK ("position" >= 1)
);

-- +goose Down
-- reverse: create "release_commits" table
DROP TABLE "release_commits";
-- reverse: modify "releases" table
ALTER TABLE "releases" DROP CONSTRAINT "releases_project_repo_sha_members_key", DROP COLUMN "member_key", ADD CONSTRAINT "releases_project_repo_sha_key" UNIQUE ("project_id", "repo", "sha");
-- reverse: modify "deployments" table
ALTER TABLE "deployments" DROP COLUMN "not_deployed";
