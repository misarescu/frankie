-- +goose Up
-- modify "issues" table
ALTER TABLE "issues" ADD COLUMN "triage" jsonb NULL;
-- modify "projects" table
ALTER TABLE "projects" ADD CONSTRAINT "projects_triage_mode_check" CHECK (triage_mode = ANY (ARRAY['off'::text, 'auto'::text, 'confirm'::text])), ADD COLUMN "triage_mode" text NOT NULL DEFAULT 'off';

-- +goose Down
-- reverse: modify "projects" table
ALTER TABLE "projects" DROP COLUMN "triage_mode", DROP CONSTRAINT "projects_triage_mode_check";
-- reverse: modify "issues" table
ALTER TABLE "issues" DROP COLUMN "triage";
