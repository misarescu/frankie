-- +goose Up
-- modify "flags" table
ALTER TABLE "flags" ADD COLUMN "cleanup_issue_ref" text NOT NULL DEFAULT '';

-- +goose Down
-- reverse: modify "flags" table
ALTER TABLE "flags" DROP COLUMN "cleanup_issue_ref";
