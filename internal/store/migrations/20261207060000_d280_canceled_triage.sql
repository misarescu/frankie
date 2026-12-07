-- +goose Up
-- D280: an issue canceled while its triage pick waited for a person kept the
-- pick `awaiting`, so the approvals inbox listed it for good. Canceling now
-- ends the wait as `canceled`; this moves the picks canceled before it.
UPDATE "issues"
SET "triage" = jsonb_set("triage", '{state}', '"canceled"'), "updated_at" = now()
WHERE "status" = 'canceled' AND "triage"->>'state' = 'awaiting';

-- +goose Down
UPDATE "issues"
SET "triage" = jsonb_set("triage", '{state}', '"awaiting"'), "updated_at" = now()
WHERE "status" = 'canceled' AND "triage"->>'state' = 'canceled';
