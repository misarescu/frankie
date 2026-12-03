-- +goose Up
-- modify "approvals" table
ALTER TABLE "approvals" ADD COLUMN "advice" jsonb NULL;

-- +goose Down
-- reverse: modify "approvals" table
ALTER TABLE "approvals" DROP COLUMN "advice";
