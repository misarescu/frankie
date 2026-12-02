-- +goose Up
-- modify "deployments" table
ALTER TABLE "deployments" ADD COLUMN "repo" text NOT NULL DEFAULT '';
-- create "release_versions" table
CREATE TABLE "release_versions" (
  "release_id" uuid NOT NULL,
  "repo" text NOT NULL,
  "sha" text NOT NULL,
  "position" integer NOT NULL,
  "bump" text NOT NULL DEFAULT '',
  "notes" text NOT NULL DEFAULT '',
  "notes_source" text NOT NULL DEFAULT '',
  "version" text NOT NULL DEFAULT '',
  "provider_release_url" text NOT NULL DEFAULT '',
  "publish_error" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY ("release_id", "repo"),
  CONSTRAINT "release_versions_release_id_fkey" FOREIGN KEY ("release_id") REFERENCES "releases" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "release_versions_bump_check" CHECK (bump = ANY (ARRAY[''::text, 'major'::text, 'minor'::text, 'patch'::text])),
  CONSTRAINT "release_versions_notes_source_check" CHECK (notes_source = ANY (ARRAY[''::text, 'agent'::text, 'fallback'::text])),
  CONSTRAINT "release_versions_position_check" CHECK ("position" >= 1)
);
-- Releases made before this have the primary's version on the release itself
-- (D129): copy it, so the newest version of a repository is found in one place.
INSERT INTO "release_versions" ("release_id", "repo", "sha", "position", "bump", "notes", "notes_source", "version", "provider_release_url", "publish_error", "created_at", "updated_at")
SELECT "id", "repo", "sha", 1, "bump", "notes", "notes_source", "version", "provider_release_url", "publish_error", "created_at", "updated_at"
FROM "releases" WHERE "bump" <> '' OR "version" <> '';

-- +goose Down
-- reverse: create "release_versions" table
DROP TABLE "release_versions";
-- reverse: modify "deployments" table
ALTER TABLE "deployments" DROP COLUMN "repo";
