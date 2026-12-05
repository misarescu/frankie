-- +goose Up
-- M20, D247: the permission verify.run joins the admin and member presets, as
-- the M15.2 migration seeded them. A custom role an administrator made does
-- not get it; they add it in Settings > Roles. The set stays sorted.
UPDATE "roles"
SET "permissions" = (SELECT array_agg(p ORDER BY p) FROM unnest(array_append("permissions", 'verify.run')) AS p),
    "updated_at" = now()
WHERE "preset" AND "name" IN ('admin', 'member') AND NOT ('verify.run' = ANY ("permissions"));

-- +goose Down
UPDATE "roles"
SET "permissions" = array_remove("permissions", 'verify.run'), "updated_at" = now()
WHERE "preset" AND "name" IN ('admin', 'member');
