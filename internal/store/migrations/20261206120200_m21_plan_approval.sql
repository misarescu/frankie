-- +goose Up
-- modify "issues" table
ALTER TABLE "issues" ADD COLUMN "planned" boolean NOT NULL DEFAULT false;
-- modify "projects" table
ALTER TABLE "projects" ADD CONSTRAINT "projects_plan_approval_check" CHECK (plan_approval = ANY (ARRAY['required'::text, 'auto'::text])), ADD COLUMN "plan_approval" text NOT NULL DEFAULT 'required';

-- +goose Down
-- reverse: modify "projects" table
ALTER TABLE "projects" DROP COLUMN "plan_approval", DROP CONSTRAINT "projects_plan_approval_check";
-- reverse: modify "issues" table
ALTER TABLE "issues" DROP COLUMN "planned";
