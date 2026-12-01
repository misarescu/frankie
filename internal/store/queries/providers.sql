-- name: CreateModelProvider :one
INSERT INTO model_providers (id, kind, name, api_base, api_key_sealed, created_by, updated_by)
VALUES ($1, $2, $3, $4, $5, $6, $6)
RETURNING *;

-- name: GetModelProvider :one
SELECT * FROM model_providers WHERE id = $1;

-- name: ListModelProviders :many
SELECT * FROM model_providers ORDER BY created_at ASC, id ASC;

-- name: UpdateModelProvider :one
UPDATE model_providers
SET
  name = $2,
  api_base = $3,
  api_key_sealed = $4,
  updated_by = $5,
  updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeleteModelProvider :execrows
DELETE FROM model_providers WHERE id = $1;

-- name: AddModelProviderModel :exec
INSERT INTO model_provider_models (provider_id, model_id, input_usd_per_mtok, output_usd_per_mtok, rpm, tpm,
  upstream_id, display_name, reasoning_effort, context_window, price_source, price_fetched_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12);

-- name: SetModelProviderModelPrice :exec
UPDATE model_provider_models
SET input_usd_per_mtok = $2, output_usd_per_mtok = $3, price_source = $4, price_fetched_at = $5
WHERE model_id = $1;

-- name: DeleteModelProviderModels :exec
DELETE FROM model_provider_models WHERE provider_id = $1;

-- name: ListModelProviderModels :many
SELECT * FROM model_provider_models ORDER BY provider_id, model_id;
