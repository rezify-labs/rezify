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

-- Events and delivery (migration 00022).

-- name: WantedEventTypes :many
-- The event types an environment's enabled endpoints want (at most 20 endpoints).
SELECT DISTINCT unnest(events)::text AS type FROM webhook_endpoints WHERE env_id = @env_id::uuid AND enabled;

-- name: ListExternalIDs :many
-- A job's subscribers (at most 500), for event data.
SELECT id, external_id FROM subscribers WHERE env_id = @env_id::uuid AND id = ANY(@ids::uuid[]);

-- name: InsertWebhookEvents :exec
INSERT INTO webhook_events (id, env_id, type, body, created_at)
SELECT unnest(@ids::uuid[]), @env_id::uuid, unnest(@types::text[]), unnest(@bodies::text[]), @created_at::timestamptz;

-- name: ClaimUndispatchedEvents :many
-- The dispatcher's next events, oldest first: never claimed, or claimed more than
-- @lease_seconds ago and still not queued. Served by webhook_events_unqueued.
UPDATE webhook_events SET dispatched_at = now()
WHERE id IN (
    SELECT id FROM webhook_events
    WHERE env_id = @env_id::uuid AND NOT queued
      AND (dispatched_at IS NULL OR dispatched_at < now() - make_interval(secs => @lease_seconds::double precision))
    ORDER BY created_at LIMIT @max_rows::integer FOR UPDATE SKIP LOCKED)
RETURNING id, type, created_at;

-- name: MarkEventsQueued :exec
UPDATE webhook_events SET queued = true WHERE env_id = @env_id::uuid AND id = ANY(@ids::uuid[]);

-- name: SavepointEvents :exec
-- Event writes run inside a savepoint, so a failure drops the events and keeps the
-- deliveries the same transaction records.
SAVEPOINT webhook_events;

-- name: RollbackToSavepointEvents :exec
ROLLBACK TO SAVEPOINT webhook_events;

-- name: ReleaseSavepointEvents :exec
RELEASE SAVEPOINT webhook_events;

-- name: UndispatchEvents :exec
-- Gives back events whose jobs could not be queued.
UPDATE webhook_events SET dispatched_at = NULL WHERE env_id = @env_id::uuid AND id = ANY(@ids::uuid[]);

-- name: ListEnabledEndpointEvents :many
SELECT id, events FROM webhook_endpoints WHERE env_id = @env_id::uuid AND enabled ORDER BY id;

-- name: GetWebhookEvent :one
SELECT type, body, created_at FROM webhook_events WHERE env_id = @env_id::uuid AND id = @id::uuid;

-- name: MarkEndpointHealthy :exec
UPDATE webhook_endpoints SET failing_since = NULL
WHERE env_id = @env_id::uuid AND id = @id::uuid AND failing_since IS NOT NULL;

-- name: MarkEndpointFailing :exec
-- The failing clock starts at the first failure after a success, or after a quiet
-- spell longer than the 24-hour retry window (25 h with margin).
UPDATE webhook_endpoints SET
    failing_since = CASE WHEN failing_since IS NULL OR last_failure_at IS NULL
                              OR last_failure_at < now() - interval '25 hours'
                         THEN now() ELSE failing_since END,
    last_failure_at = now()
WHERE env_id = @env_id::uuid AND id = @id::uuid;

-- name: DisableFailingEndpoint :execrows
-- Disables an endpoint that has been failing for longer than @after_seconds.
UPDATE webhook_endpoints SET enabled = false, disabled_reason = 'failing', updated_at = now()
WHERE env_id = @env_id::uuid AND id = @id::uuid AND enabled
  AND failing_since < now() - make_interval(secs => @after_seconds::double precision);

-- name: DeleteOldWebhookEvents :execrows
-- Retention, a bounded number of rows per call.
DELETE FROM webhook_events WHERE id IN (
    SELECT id FROM webhook_events WHERE env_id = @env_id::uuid AND created_at < @before::timestamptz
    ORDER BY created_at LIMIT @max_rows::integer);

-- The delivery log (migration 00023).

-- name: EnsureWebhookDeliveryPartitions :one
SELECT rezify_ensure_webhook_delivery_partitions(@days_ahead::integer)::integer AS created;

-- name: DropOldWebhookDeliveryPartitions :one
SELECT rezify_drop_old_webhook_delivery_partitions(@keep_days::integer)::integer AS dropped;

-- name: InsertWebhookDelivery :exec
INSERT INTO webhook_deliveries (id, env_id, endpoint_id, event_id, event_type, attempt, outcome, status_code, reason, duration_ms, replay)
VALUES (@id::uuid, @env_id::uuid, @endpoint_id::uuid, @event_id::uuid, @event_type::text, @attempt::integer,
        @outcome::text, sqlc.narg('status_code')::integer, @reason::text, @duration_ms::integer, @replay::boolean);

-- name: ListWebhookDeliveries :many
-- An endpoint's attempts newest first, before a (ts, id) cursor, within the retention
-- window (@since), so only live partitions are read. Served by webhook_deliveries_by_endpoint.
-- ts <= @before_ts repeats the cursor's bound in a form that prunes later partitions.
SELECT id, event_id, event_type, attempt, outcome, status_code, reason, duration_ms, replay, ts
FROM webhook_deliveries
WHERE env_id = @env_id::uuid AND endpoint_id = @endpoint_id::uuid
  AND ts >= @since::timestamptz AND ts <= @before_ts::timestamptz
  AND (ts, id) < (@before_ts::timestamptz, @before_id::uuid)
ORDER BY ts DESC, id DESC
LIMIT @max_rows::integer;

-- name: ListFailedWebhookDeliveries :many
-- As ListWebhookDeliveries, failures only. A separate statement so the literal predicate
-- always matches the partial index webhook_deliveries_failed.
SELECT id, event_id, event_type, attempt, outcome, status_code, reason, duration_ms, replay, ts
FROM webhook_deliveries
WHERE env_id = @env_id::uuid AND endpoint_id = @endpoint_id::uuid AND outcome = 'failed'
  AND ts >= @since::timestamptz AND ts <= @before_ts::timestamptz
  AND (ts, id) < (@before_ts::timestamptz, @before_id::uuid)
ORDER BY ts DESC, id DESC
LIMIT @max_rows::integer;
