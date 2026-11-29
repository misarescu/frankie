-- +goose Up
-- create "preview_checks" table
CREATE TABLE "preview_checks" (
  "id" uuid NOT NULL,
  "repo" text NOT NULL,
  "number" integer NOT NULL,
  "change_request_url" text NOT NULL,
  "title" text NOT NULL DEFAULT '',
  "branch" text NOT NULL,
  "base_branch" text NOT NULL,
  "head_sha" text NOT NULL,
  "status" text NOT NULL DEFAULT 'running',
  "summary" text NOT NULL DEFAULT '',
  "preview_url" text NOT NULL DEFAULT '',
  "temporal_workflow_id" text NOT NULL,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  "finished_at" timestamptz NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "preview_checks_head_key" UNIQUE ("repo", "number", "head_sha"),
  CONSTRAINT "preview_checks_status_check" CHECK (status = ANY (ARRAY['running'::text, 'waiting'::text, 'passed'::text, 'failed'::text, 'inconclusive'::text, 'rejected'::text, 'canceled'::text]))
);
-- create index "preview_checks_repo_number_idx" to table: "preview_checks"
CREATE INDEX "preview_checks_repo_number_idx" ON "preview_checks" ("repo", "number");
-- modify "runs" table
ALTER TABLE "runs" DROP CONSTRAINT "runs_issue_or_release_check", ADD CONSTRAINT "runs_one_subject_check" CHECK (num_nonnulls(issue_id, release_id, preview_check_id) = 1), ADD COLUMN "preview_check_id" uuid NULL, ADD CONSTRAINT "runs_preview_check_id_fkey" FOREIGN KEY ("preview_check_id") REFERENCES "preview_checks" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION;
-- create index "runs_preview_check_id_idx" to table: "runs"
CREATE INDEX "runs_preview_check_id_idx" ON "runs" ("preview_check_id");

-- +goose Down
-- reverse: create index "runs_preview_check_id_idx" to table: "runs"
DROP INDEX "runs_preview_check_id_idx";
-- reverse: modify "runs" table
ALTER TABLE "runs" DROP CONSTRAINT "runs_preview_check_id_fkey", DROP COLUMN "preview_check_id", DROP CONSTRAINT "runs_one_subject_check", ADD CONSTRAINT "runs_issue_or_release_check" CHECK ((issue_id IS NULL) <> (release_id IS NULL));
-- reverse: create index "preview_checks_repo_number_idx" to table: "preview_checks"
DROP INDEX "preview_checks_repo_number_idx";
-- reverse: create "preview_checks" table
DROP TABLE "preview_checks";
