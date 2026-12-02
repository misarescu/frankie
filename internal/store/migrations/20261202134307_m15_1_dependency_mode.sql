-- +goose Up
-- modify "issue_dependencies" table
ALTER TABLE "issue_dependencies" ADD CONSTRAINT "issue_dependencies_mode_check" CHECK (mode = ANY (ARRAY['blocks'::text, 'together'::text, 'released'::text])), ADD COLUMN "mode" text NOT NULL DEFAULT 'blocks';

-- +goose Down
-- reverse: modify "issue_dependencies" table
ALTER TABLE "issue_dependencies" DROP COLUMN "mode", DROP CONSTRAINT "issue_dependencies_mode_check";
