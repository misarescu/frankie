-- +goose Up
-- modify "issues" table
ALTER TABLE "issues" ADD COLUMN "plan_proposal" jsonb NULL;

-- +goose Down
-- reverse: modify "issues" table
ALTER TABLE "issues" DROP COLUMN "plan_proposal";
