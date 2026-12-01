-- +goose Up
-- create "settings_changes" table
CREATE TABLE "settings_changes" (
  "id" uuid NOT NULL,
  "kind" text NOT NULL,
  "subject" text NOT NULL,
  "actor" text NOT NULL,
  "detail" jsonb NOT NULL DEFAULT '{}',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("id")
);
-- create index "settings_changes_created_idx" to table: "settings_changes"
CREATE INDEX "settings_changes_created_idx" ON "settings_changes" ("created_at" DESC);

-- +goose Down
-- reverse: create index "settings_changes_created_idx" to table: "settings_changes"
DROP INDEX "settings_changes_created_idx";
-- reverse: create "settings_changes" table
DROP TABLE "settings_changes";
