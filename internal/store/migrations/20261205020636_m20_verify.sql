-- +goose Up
-- create "verify_runs" table
CREATE TABLE "verify_runs" (
  "id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "target" text NOT NULL,
  "trigger" text NOT NULL,
  "release_id" uuid NULL,
  "map_sha" text NOT NULL DEFAULT '',
  "status" text NOT NULL DEFAULT 'queued',
  "summary" text NOT NULL DEFAULT '',
  "report" jsonb NULL,
  "budget_usd" double precision NOT NULL DEFAULT 0,
  "temporal_workflow_id" text NOT NULL DEFAULT '',
  "requested_by" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "started_at" timestamptz NULL,
  "finished_at" timestamptz NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "verify_runs_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "verify_runs_release_id_fkey" FOREIGN KEY ("release_id") REFERENCES "releases" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "verify_runs_budget_usd_check" CHECK (budget_usd >= (0)::double precision),
  CONSTRAINT "verify_runs_status_check" CHECK (status = ANY (ARRAY['queued'::text, 'running'::text, 'passed'::text, 'failed'::text, 'inconclusive'::text, 'error'::text])),
  CONSTRAINT "verify_runs_target_check" CHECK (target ~ '^[a-z][a-z0-9-]{0,39}$'::text),
  CONSTRAINT "verify_runs_trigger_check" CHECK (trigger = ANY (ARRAY['schedule'::text, 'release'::text, 'on-demand'::text, 'prove'::text]))
);
-- create index "verify_runs_project_target_idx" to table: "verify_runs"
CREATE INDEX "verify_runs_project_target_idx" ON "verify_runs" ("project_id", "target", "created_at" DESC);
-- modify "runs" table
ALTER TABLE "runs" DROP CONSTRAINT "runs_one_subject_check", ADD CONSTRAINT "runs_one_subject_check" CHECK (num_nonnulls(issue_id, release_id, preview_check_id, flag_id, verify_run_id) = 1), ADD COLUMN "verify_run_id" uuid NULL, ADD CONSTRAINT "runs_verify_run_id_fkey" FOREIGN KEY ("verify_run_id") REFERENCES "verify_runs" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION;
-- create index "runs_verify_run_id_idx" to table: "runs"
CREATE INDEX "runs_verify_run_id_idx" ON "runs" ("verify_run_id");
-- create "verify_credentials" table
CREATE TABLE "verify_credentials" (
  "id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "target" text NOT NULL,
  "name" text NOT NULL,
  "secret_sealed" bytea NOT NULL,
  "secret_hint" text NOT NULL DEFAULT '',
  "created_by" text NOT NULL DEFAULT '',
  "updated_by" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "verify_credentials_project_target_name_key" UNIQUE ("project_id", "target", "name"),
  CONSTRAINT "verify_credentials_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "verify_credentials_name_check" CHECK (name ~ '^[A-Z][A-Z0-9_]{0,63}$'::text),
  CONSTRAINT "verify_credentials_target_check" CHECK (target ~ '^[a-z][a-z0-9-]{0,39}$'::text)
);
-- create "verify_evidence" table
CREATE TABLE "verify_evidence" (
  "id" uuid NOT NULL,
  "verify_run_id" uuid NOT NULL,
  "object_key" text NOT NULL,
  "kind" text NOT NULL,
  "content_type" text NOT NULL DEFAULT '',
  "size_bytes" bigint NOT NULL DEFAULT 0,
  "caption" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "verify_evidence_verify_run_id_fkey" FOREIGN KEY ("verify_run_id") REFERENCES "verify_runs" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "verify_evidence_kind_check" CHECK (kind = ANY (ARRAY['screenshot'::text, 'response'::text, 'log'::text, 'other'::text])),
  CONSTRAINT "verify_evidence_size_bytes_check" CHECK (size_bytes >= 0)
);
-- create index "verify_evidence_run_idx" to table: "verify_evidence"
CREATE INDEX "verify_evidence_run_idx" ON "verify_evidence" ("verify_run_id", "created_at");
-- create "verify_findings" table
CREATE TABLE "verify_findings" (
  "id" uuid NOT NULL,
  "verify_run_id" uuid NOT NULL,
  "fingerprint" text NOT NULL,
  "title" text NOT NULL DEFAULT '',
  "action" text NOT NULL,
  "issue_id" uuid NULL,
  "issue_ref" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "verify_findings_run_fingerprint_key" UNIQUE ("verify_run_id", "fingerprint"),
  CONSTRAINT "verify_findings_issue_id_fkey" FOREIGN KEY ("issue_id") REFERENCES "issues" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "verify_findings_verify_run_id_fkey" FOREIGN KEY ("verify_run_id") REFERENCES "verify_runs" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "verify_findings_action_check" CHECK (action = ANY (ARRAY['opened'::text, 'commented'::text]))
);
-- create "verify_schedules" table
CREATE TABLE "verify_schedules" (
  "project_id" uuid NOT NULL,
  "target" text NOT NULL DEFAULT '',
  "kind" text NOT NULL,
  "last_fired_at" timestamptz NOT NULL,
  PRIMARY KEY ("project_id", "target", "kind"),
  CONSTRAINT "verify_schedules_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "verify_schedules_kind_check" CHECK (kind = ANY (ARRAY['run'::text, 'maintain'::text]))
);

-- +goose Down
-- reverse: create "verify_schedules" table
DROP TABLE "verify_schedules";
-- reverse: create "verify_findings" table
DROP TABLE "verify_findings";
-- reverse: create index "verify_evidence_run_idx" to table: "verify_evidence"
DROP INDEX "verify_evidence_run_idx";
-- reverse: create "verify_evidence" table
DROP TABLE "verify_evidence";
-- reverse: create "verify_credentials" table
DROP TABLE "verify_credentials";
-- reverse: create index "runs_verify_run_id_idx" to table: "runs"
DROP INDEX "runs_verify_run_id_idx";
-- reverse: modify "runs" table
ALTER TABLE "runs" DROP CONSTRAINT "runs_verify_run_id_fkey", DROP COLUMN "verify_run_id", DROP CONSTRAINT "runs_one_subject_check", ADD CONSTRAINT "runs_one_subject_check" CHECK (num_nonnulls(issue_id, release_id, preview_check_id, flag_id) = 1);
-- reverse: create index "verify_runs_project_target_idx" to table: "verify_runs"
DROP INDEX "verify_runs_project_target_idx";
-- reverse: create "verify_runs" table
DROP TABLE "verify_runs";
