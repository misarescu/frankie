-- +goose Up
-- D286: one release issue a Verify run proved, with its evidence, so a
-- release's features and fixes can be shown proven where they are deployed and
-- fed into the feature map.
CREATE TABLE "verify_run_changes" (
  "id" uuid NOT NULL,
  "verify_run_id" uuid NOT NULL,
  "release_id" uuid NULL,
  "issue_id" uuid NOT NULL,
  "status" text NOT NULL,
  "notes" text NOT NULL DEFAULT '',
  "steps" jsonb NOT NULL DEFAULT '[]',
  "evidence_ids" uuid[] NOT NULL DEFAULT '{}',
  "mapped_in_issue" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "verify_run_changes_run_issue_key" UNIQUE ("verify_run_id", "issue_id"),
  CONSTRAINT "verify_run_changes_verify_run_id_fkey" FOREIGN KEY ("verify_run_id") REFERENCES "verify_runs" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "verify_run_changes_release_id_fkey" FOREIGN KEY ("release_id") REFERENCES "releases" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "verify_run_changes_issue_id_fkey" FOREIGN KEY ("issue_id") REFERENCES "issues" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "verify_run_changes_status_check" CHECK (status = ANY (ARRAY['verified'::text, 'failed'::text, 'inconclusive'::text, 'not-verifiable'::text]))
);
-- create index "verify_run_changes_run_idx" to table: "verify_run_changes"
CREATE INDEX "verify_run_changes_run_idx" ON "verify_run_changes" ("verify_run_id", "created_at");
-- create index "verify_run_changes_release_idx" to table: "verify_run_changes"
CREATE INDEX "verify_run_changes_release_idx" ON "verify_run_changes" ("release_id", "created_at");
-- create index "verify_run_changes_issue_idx" to table: "verify_run_changes"
CREATE INDEX "verify_run_changes_issue_idx" ON "verify_run_changes" ("issue_id", "created_at" DESC);
-- create index "verify_run_changes_unmapped_idx" to table: "verify_run_changes"
CREATE INDEX "verify_run_changes_unmapped_idx" ON "verify_run_changes" ("verify_run_id", "created_at") WHERE (status = 'verified'::text) AND (mapped_in_issue = ''::text);

-- +goose Down
DROP TABLE "verify_run_changes";
