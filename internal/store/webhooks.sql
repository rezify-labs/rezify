-- Event webhook endpoints and their secrets (migration 00021). Env-scoped: reached
-- through Store.InEnv.

-- name: LockWebhookEndpoints :exec
-- Serialises endpoint creation in an environment, so the per-environment limit holds.
SELECT pg_advisory_xact_lock(hashtextextended('webhook_endpoints/' || @env::text, 11));

-- name: CountWebhookEndpoints :one
SELECT count(*) FROM webhook_endpoints WHERE env_id = @env_id::uuid;

-- name: InsertWebhookEndpoint :one
INSERT INTO webhook_endpoints (id, env_id, url, events, description)
VALUES (@id::uuid, @env_id::uuid, @url::text, @events::text[], @description::text)
RETURNING *;

-- name: ListWebhookEndpoints :many
-- Keyset pages; at most 20 exist per environment, so one page in practice.
SELECT * FROM webhook_endpoints
WHERE env_id = @env_id::uuid AND id > @after::uuid
ORDER BY id LIMIT @max_rows::integer;

-- name: GetWebhookEndpoint :one
SELECT * FROM webhook_endpoints WHERE env_id = @env_id::uuid AND id = @id::uuid;

-- name: UpdateWebhookEndpoint :one
-- enabled NULL keeps the current state. Re-enabling clears the failure state;
-- disabling here is the owner's.
UPDATE webhook_endpoints SET url = @url::text, events = @events::text[], description = @description::text,
    enabled = COALESCE(sqlc.narg('enabled')::boolean, enabled),
    disabled_reason = CASE WHEN sqlc.narg('enabled')::boolean IS NULL THEN disabled_reason
                           WHEN sqlc.narg('enabled')::boolean THEN NULL
                           WHEN enabled THEN 'owner' ELSE disabled_reason END,
    failing_since = CASE WHEN sqlc.narg('enabled')::boolean THEN NULL ELSE failing_since END,
    updated_at = now()
WHERE env_id = @env_id::uuid AND id = @id::uuid
RETURNING *;

-- name: LockWebhookEndpoint :one
-- Serialises rotations of one endpoint's secrets.
SELECT id FROM webhook_endpoints WHERE env_id = @env_id::uuid AND id = @id::uuid FOR UPDATE;

-- name: DeleteWebhookEndpoint :execrows
DELETE FROM webhook_endpoints WHERE env_id = @env_id::uuid AND id = @id::uuid;

-- name: InsertWebhookSecret :exec
INSERT INTO webhook_secrets (id, env_id, endpoint_id, sealed, key_version)
VALUES (@id::uuid, @env_id::uuid, @endpoint_id::uuid, @sealed, @key_version::integer);

-- name: ExpireWebhookSecrets :exec
-- Before a new secret is added: the newest (the current one, which has no expiry) keeps
-- signing until @until, any older one stops now. Two stay valid at most.
UPDATE webhook_secrets SET expires_at = CASE
        WHEN id = (SELECT s.id FROM webhook_secrets s
                   WHERE s.env_id = @env_id::uuid AND s.endpoint_id = @endpoint_id::uuid
                   ORDER BY s.created_at DESC, s.id DESC LIMIT 1)
        THEN @until::timestamptz
        ELSE now() END
WHERE env_id = @env_id::uuid AND endpoint_id = @endpoint_id::uuid
  AND (expires_at IS NULL OR expires_at > now());

-- name: DeleteExpiredWebhookSecrets :exec
DELETE FROM webhook_secrets
WHERE env_id = @env_id::uuid AND endpoint_id = @endpoint_id::uuid AND expires_at <= now();

-- name: ListValidWebhookSecrets :many
-- An endpoint's signing secrets, newest first: the current one, and one in overlap.
SELECT id, sealed, expires_at, created_at FROM webhook_secrets
WHERE env_id = @env_id::uuid AND endpoint_id = @endpoint_id::uuid
  AND (expires_at IS NULL OR expires_at > now())
ORDER BY created_at DESC, id DESC LIMIT 2;

-- name: ListWebhookSecretsNeedingRewrap :many
SELECT id, sealed FROM webhook_secrets
WHERE env_id = @env_id::uuid AND key_version <> @current_version::integer
ORDER BY id LIMIT 1000;

-- name: RewrapWebhookSecret :execrows
-- Applies only if the row still holds what was read.
UPDATE webhook_secrets SET sealed = @sealed, key_version = @key_version::integer
WHERE id = @id::uuid AND sealed = @old_sealed;
