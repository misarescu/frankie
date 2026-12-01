-- name: SetGitConnectionWebhookSecret :execrows
-- The secret does not bump updated_at: that column keys the connector cache.
UPDATE git_connections SET webhook_secret_ciphertext = $2 WHERE id = $1;

-- name: GetGitConnectionWebhookSecret :one
SELECT provider, webhook_secret_ciphertext FROM git_connections WHERE id = $1;

-- name: ConnectionHasRepository :one
SELECT EXISTS (
  SELECT 1 FROM repositories WHERE connection_id = $1 AND lower(full_name) = lower($2)
);

-- name: InsertWebhookDelivery :execrows
INSERT INTO webhook_deliveries (provider, delivery_id, connection_id)
VALUES ($1, $2, $3)
ON CONFLICT (provider, delivery_id) DO NOTHING;

-- name: InsertProviderHint :one
INSERT INTO provider_hints (connection_id, repo, kind, number, sha)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, received_at;

-- name: NotifyProviderHint :exec
SELECT pg_notify('frankie_provider_hint', $1::text);

-- name: PruneWebhookDeliveries :execrows
DELETE FROM webhook_deliveries WHERE received_at < $1;

-- name: PruneProviderHints :execrows
DELETE FROM provider_hints WHERE received_at < $1;

-- name: ListProviderHints :many
SELECT * FROM provider_hints WHERE connection_id = $1 ORDER BY id;

-- name: UpsertRepositoryWebhook :exec
INSERT INTO repository_webhooks (repository_id, status, hook_id, message, checked_at)
VALUES ($1, $2, $3, $4, now())
ON CONFLICT (repository_id) DO UPDATE
SET status = EXCLUDED.status, hook_id = EXCLUDED.hook_id, message = EXCLUDED.message, checked_at = EXCLUDED.checked_at;

-- name: ListRepositoryWebhooks :many
SELECT * FROM repository_webhooks;

-- name: ListConnectionRepositories :many
SELECT * FROM repositories WHERE connection_id = $1 ORDER BY full_name;

-- name: SetWebhookDeliveryRepo :exec
UPDATE webhook_deliveries SET repo = $3 WHERE provider = $1 AND delivery_id = $2;

-- name: LastWebhookDeliveryPerConnection :many
-- When each connection last had a delivery accepted that reported something
-- Frankie uses (ping and ignored events are not recorded). Deliveries are kept
-- 7 days, so a connection with none in the window has no row.
SELECT connection_id, max(received_at)::timestamptz AS last_at
FROM webhook_deliveries GROUP BY connection_id;

-- name: LastWebhookDeliveryPerRepository :many
SELECT r.id AS repository_id, max(d.received_at)::timestamptz AS last_at
FROM webhook_deliveries d
JOIN repositories r ON r.connection_id = d.connection_id AND lower(r.full_name) = lower(d.repo)
GROUP BY r.id;
