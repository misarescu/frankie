-- +goose Up
-- modify "issues" table
ALTER TABLE "issues" ADD COLUMN "source_updated_at" timestamptz NULL;
-- create "issue_spec_edits" table
CREATE TABLE "issue_spec_edits" (
  "id" uuid NOT NULL,
  "issue_id" uuid NOT NULL,
  "kind" text NOT NULL,
  "edited_by" text NOT NULL,
  "note" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id"),
  CONSTRAINT "issue_spec_edits_issue_id_fkey" FOREIGN KEY ("issue_id") REFERENCES "issues" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "issue_spec_edits_kind_check" CHECK (kind = ANY (ARRAY['source'::text, 'proposal'::text, 'copy'::text]))
);
-- create index "issue_spec_edits_issue_idx" to table: "issue_spec_edits"
CREATE INDEX "issue_spec_edits_issue_idx" ON "issue_spec_edits" ("issue_id", "created_at");

-- +goose Down
-- reverse: create index "issue_spec_edits_issue_idx" to table: "issue_spec_edits"
DROP INDEX "issue_spec_edits_issue_idx";
-- reverse: create "issue_spec_edits" table
DROP TABLE "issue_spec_edits";
-- reverse: modify "issues" table
ALTER TABLE "issues" DROP COLUMN "source_updated_at";
