-- +goose Up
-- modify "issues" table
ALTER TABLE "issues" ADD CONSTRAINT "issues_flag_name_check" CHECK ((flag_name = ''::text) OR (flag_name ~ '^[a-z][a-z0-9-]{0,62}$'::text)), ADD COLUMN "flag_name" text NOT NULL DEFAULT '';
-- modify "projects" table
ALTER TABLE "projects" ADD CONSTRAINT "projects_flag_cleanup_days_check" CHECK ((flag_cleanup_days >= 0) AND (flag_cleanup_days <= 365)), ADD COLUMN "flags_enabled" boolean NOT NULL DEFAULT false, ADD COLUMN "flag_cleanup_days" integer NOT NULL DEFAULT 14;
-- create "flags" table
CREATE TABLE "flags" (
  "id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "key" text NOT NULL,
  "issue_id" uuid NOT NULL,
  "release_id" uuid NULL,
  "state" text NOT NULL DEFAULT 'off',
  "percentage" integer NOT NULL DEFAULT 0,
  "at_full_since" timestamptz NULL,
  "held_reason" text NOT NULL DEFAULT '',
  "cleanup_issue_id" uuid NULL,
  "stage" jsonb NULL,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "flags_project_key_key" UNIQUE ("project_id", "key"),
  CONSTRAINT "flags_cleanup_issue_id_fkey" FOREIGN KEY ("cleanup_issue_id") REFERENCES "issues" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "flags_issue_id_fkey" FOREIGN KEY ("issue_id") REFERENCES "issues" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "flags_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "flags_release_id_fkey" FOREIGN KEY ("release_id") REFERENCES "releases" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "flags_check" CHECK (((percentage >= 0) AND (percentage <= 99)) AND ((state = 'percentage'::text) = (percentage > 0))),
  CONSTRAINT "flags_key_check" CHECK (key ~ '^[a-z][a-z0-9-]{0,62}$'::text),
  CONSTRAINT "flags_state_check" CHECK (state = ANY (ARRAY['off'::text, 'internal'::text, 'test_pool'::text, 'percentage'::text, 'full'::text]))
);
-- create index "flags_issue_id_idx" to table: "flags"
CREATE INDEX "flags_issue_id_idx" ON "flags" ("issue_id");
-- create "project_setting_changes" table
CREATE TABLE "project_setting_changes" (
  "id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "setting" text NOT NULL,
  "old_value" text NOT NULL,
  "new_value" text NOT NULL,
  "changed_by" text NOT NULL,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "project_setting_changes_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION
);
-- create index "project_setting_changes_project_idx" to table: "project_setting_changes"
CREATE INDEX "project_setting_changes_project_idx" ON "project_setting_changes" ("project_id", "created_at");
-- modify "runs" table
ALTER TABLE "runs" DROP CONSTRAINT "runs_one_subject_check", ADD CONSTRAINT "runs_one_subject_check" CHECK (num_nonnulls(issue_id, release_id, preview_check_id, flag_id) = 1), ADD COLUMN "flag_id" uuid NULL, ADD CONSTRAINT "runs_flag_id_fkey" FOREIGN KEY ("flag_id") REFERENCES "flags" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION;
-- create index "runs_flag_id_idx" to table: "runs"
CREATE INDEX "runs_flag_id_idx" ON "runs" ("flag_id");

-- +goose Down
-- reverse: create index "runs_flag_id_idx" to table: "runs"
DROP INDEX "runs_flag_id_idx";
-- reverse: modify "runs" table
ALTER TABLE "runs" DROP CONSTRAINT "runs_flag_id_fkey", DROP COLUMN "flag_id", DROP CONSTRAINT "runs_one_subject_check", ADD CONSTRAINT "runs_one_subject_check" CHECK (num_nonnulls(issue_id, release_id, preview_check_id) = 1);
-- reverse: create index "project_setting_changes_project_idx" to table: "project_setting_changes"
DROP INDEX "project_setting_changes_project_idx";
-- reverse: create "project_setting_changes" table
DROP TABLE "project_setting_changes";
-- reverse: create index "flags_issue_id_idx" to table: "flags"
DROP INDEX "flags_issue_id_idx";
-- reverse: create "flags" table
DROP TABLE "flags";
-- reverse: modify "projects" table
ALTER TABLE "projects" DROP COLUMN "flag_cleanup_days", DROP COLUMN "flags_enabled", DROP CONSTRAINT "projects_flag_cleanup_days_check";
-- reverse: modify "issues" table
ALTER TABLE "issues" DROP COLUMN "flag_name", DROP CONSTRAINT "issues_flag_name_check";
