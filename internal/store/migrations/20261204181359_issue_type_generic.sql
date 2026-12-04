-- +goose Up
-- modify "issues" table
ALTER TABLE "issues" DROP CONSTRAINT "issues_type_check", ADD CONSTRAINT "issues_type_check" CHECK (type = ANY (ARRAY['epic'::text, 'story'::text, 'task'::text, 'bug'::text, 'issue'::text]));

-- +goose Down
-- reverse: modify "issues" table
ALTER TABLE "issues" DROP CONSTRAINT "issues_type_check", ADD CONSTRAINT "issues_type_check" CHECK (type = ANY (ARRAY['epic'::text, 'story'::text, 'task'::text, 'bug'::text]));
