-- +goose Up
-- modify "step_runs" table
ALTER TABLE "step_runs" ADD COLUMN "node_name" text NULL;

-- +goose Down
-- reverse: modify "step_runs" table
ALTER TABLE "step_runs" DROP COLUMN "node_name";
