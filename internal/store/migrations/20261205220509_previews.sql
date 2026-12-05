-- +goose Up
-- create "previews" table
CREATE TABLE "previews" (
  "id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "key" text NOT NULL,
  "anchor_repo" text NOT NULL,
  "anchor_number" integer NOT NULL,
  "run_id" uuid NULL,
  "status" text NOT NULL DEFAULT 'queued',
  "desired" jsonb NOT NULL DEFAULT '[]',
  "deployed" jsonb NOT NULL DEFAULT '[]',
  "entries" jsonb NOT NULL DEFAULT '[]',
  "driver_state" jsonb NOT NULL DEFAULT '{}',
  "error" text NOT NULL DEFAULT '',
  "remove_reason" text NULL,
  "last_push_at" timestamptz NOT NULL DEFAULT now(),
  "expires_at" timestamptz NOT NULL,
  "queued_at" timestamptz NULL,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  "removed_at" timestamptz NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "previews_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "previews_run_id_fkey" FOREIGN KEY ("run_id") REFERENCES "runs" ("id") ON UPDATE NO ACTION ON DELETE SET NULL,
  CONSTRAINT "previews_remove_reason_check" CHECK (remove_reason = ANY (ARRAY['merged'::text, 'closed'::text, 'ttl'::text, 'evicted'::text, 'config'::text])),
  CONSTRAINT "previews_status_check" CHECK (status = ANY (ARRAY['queued'::text, 'deploying'::text, 'ready'::text, 'failed'::text, 'removing'::text, 'removed'::text]))
);
-- create index "previews_anchor_idx" to table: "previews"
CREATE UNIQUE INDEX "previews_anchor_idx" ON "previews" ("project_id", "anchor_repo", "anchor_number") WHERE (status <> 'removed'::text);
-- create index "previews_key_idx" to table: "previews"
CREATE UNIQUE INDEX "previews_key_idx" ON "previews" ("key") WHERE (status <> 'removed'::text);
-- create index "previews_run_id_idx" to table: "previews"
CREATE INDEX "previews_run_id_idx" ON "previews" ("run_id") WHERE (run_id IS NOT NULL);
-- create index "previews_status_idx" to table: "previews"
CREATE INDEX "previews_status_idx" ON "previews" ("status");

-- +goose Down
-- reverse: create index "previews_status_idx" to table: "previews"
DROP INDEX "previews_status_idx";
-- reverse: create index "previews_run_id_idx" to table: "previews"
DROP INDEX "previews_run_id_idx";
-- reverse: create index "previews_key_idx" to table: "previews"
DROP INDEX "previews_key_idx";
-- reverse: create index "previews_anchor_idx" to table: "previews"
DROP INDEX "previews_anchor_idx";
-- reverse: create "previews" table
DROP TABLE "previews";
