-- name: CreateApp :one
INSERT INTO apps (id, name) VALUES ($1, $2) RETURNING *;

-- name: CreateEnvironment :one
INSERT INTO environments (id, app_id, kind, public_key) VALUES ($1, $2, $3, $4) RETURNING *;

-- name: GetEnvironmentByPublicKey :one
SELECT * FROM environments WHERE public_key = $1;

-- name: UpsertSubscriber :one
INSERT INTO subscribers (id, env_id, external_id, locale, timezone, attributes)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (env_id, external_id) DO UPDATE SET
    locale     = COALESCE(EXCLUDED.locale, subscribers.locale),
    timezone   = COALESCE(EXCLUDED.timezone, subscribers.timezone),
    attributes = subscribers.attributes || EXCLUDED.attributes,
    updated_at = now()
RETURNING *;

-- name: GetSubscriberByExternalID :one
SELECT * FROM subscribers WHERE env_id = $1 AND external_id = $2;

-- name: UpsertDevice :one
-- A token that moves to another subscriber (logout, login as someone else) follows them.
INSERT INTO devices (id, env_id, subscriber_id, platform, provider, token, app_version, manufacturer)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (env_id, provider, token) DO UPDATE SET
    subscriber_id = EXCLUDED.subscriber_id,
    platform      = EXCLUDED.platform,
    app_version   = EXCLUDED.app_version,
    manufacturer  = EXCLUDED.manufacturer,
    active        = true,
    last_seen_at  = now()
RETURNING *;

-- name: ListActiveDevicesForSubscribers :many
-- One query per fan-out batch (spec 5.4), never one per subscriber.
SELECT * FROM devices
WHERE env_id = $1 AND subscriber_id = ANY(@subscriber_ids::uuid[]) AND active
ORDER BY subscriber_id, id;

-- name: DeactivateDevice :execrows
UPDATE devices SET active = false WHERE env_id = $1 AND provider = $2 AND token = $3 AND active;
