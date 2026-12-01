-- +goose Up
-- create "change_sets" table
CREATE TABLE "change_sets" (
  "id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "issue_id" uuid NOT NULL,
  "run_id" uuid NOT NULL,
  "status" text NOT NULL DEFAULT 'pending',
  "reason" text NULL,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "change_sets_issue_id_fkey" FOREIGN KEY ("issue_id") REFERENCES "issues" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "change_sets_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "change_sets_run_id_fkey" FOREIGN KEY ("run_id") REFERENCES "runs" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "change_sets_status_check" CHECK (status = ANY (ARRAY['pending'::text, 'admitted'::text, 'ready'::text, 'merging'::text, 'merged'::text, 'released'::text, 'reverted'::text, 'broken'::text]))
);
-- create index "change_sets_issue_id_idx" to table: "change_sets"
CREATE INDEX "change_sets_issue_id_idx" ON "change_sets" ("issue_id");
-- create index "change_sets_run_id_idx" to table: "change_sets"
CREATE INDEX "change_sets_run_id_idx" ON "change_sets" ("run_id");
-- modify "change_requests" table
ALTER TABLE "change_requests" DROP CONSTRAINT "change_requests_status_check", ADD CONSTRAINT "change_requests_status_check" CHECK (status = ANY (ARRAY['open'::text, 'merged'::text, 'closed'::text, 'reverted'::text])), ADD COLUMN "change_set_id" uuid NULL, ADD COLUMN "revert_of" uuid NULL, ADD CONSTRAINT "change_requests_change_set_id_fkey" FOREIGN KEY ("change_set_id") REFERENCES "change_sets" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION, ADD CONSTRAINT "change_requests_revert_of_fkey" FOREIGN KEY ("revert_of") REFERENCES "change_requests" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION;

-- +goose Down
-- reverse: modify "change_requests" table
ALTER TABLE "change_requests" DROP CONSTRAINT "change_requests_revert_of_fkey", DROP CONSTRAINT "change_requests_change_set_id_fkey", DROP COLUMN "revert_of", DROP COLUMN "change_set_id", DROP CONSTRAINT "change_requests_status_check", ADD CONSTRAINT "change_requests_status_check" CHECK (status = ANY (ARRAY['open'::text, 'merged'::text, 'closed'::text]));
-- reverse: create index "change_sets_run_id_idx" to table: "change_sets"
DROP INDEX "change_sets_run_id_idx";
-- reverse: create index "change_sets_issue_id_idx" to table: "change_sets"
DROP INDEX "change_sets_issue_id_idx";
-- reverse: create "change_sets" table
DROP TABLE "change_sets";
