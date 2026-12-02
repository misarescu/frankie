-- +goose Up
-- modify "issues" table
ALTER TABLE "issues" ADD COLUMN "release_not_needed_at" timestamptz NULL;
-- modify "change_sets" table
ALTER TABLE "change_sets" ADD COLUMN "story_id" uuid NULL, ADD CONSTRAINT "change_sets_story_id_fkey" FOREIGN KEY ("story_id") REFERENCES "issues" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION;

-- +goose Down
-- reverse: modify "change_sets" table
ALTER TABLE "change_sets" DROP CONSTRAINT "change_sets_story_id_fkey", DROP COLUMN "story_id";
-- reverse: modify "issues" table
ALTER TABLE "issues" DROP COLUMN "release_not_needed_at";
