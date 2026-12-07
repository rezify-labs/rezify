-- name: CreateApp :one
INSERT INTO apps (id, name) VALUES ($1, $2) RETURNING *;

-- name: CreateEnvironment :one
INSERT INTO environments (id, app_id, kind, public_key) VALUES ($1, $2, $3, $4) RETURNING *;

-- name: GetEnvironment :one
SELECT * FROM environments WHERE id = $1;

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

-- name: GetSubscriberByID :one
SELECT * FROM subscribers WHERE env_id = $1 AND id = $2;

-- name: UpsertDevice :one
-- A token that moves to another subscriber (logout, login as someone else) follows them.
INSERT INTO devices (id, env_id, subscriber_id, platform, provider, token, app_version, manufacturer, installation_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, @installation_id)
ON CONFLICT (env_id, provider, token) DO UPDATE SET
    subscriber_id   = EXCLUDED.subscriber_id,
    platform        = EXCLUDED.platform,
    app_version     = EXCLUDED.app_version,
    manufacturer    = EXCLUDED.manufacturer,
    installation_id = COALESCE(EXCLUDED.installation_id, devices.installation_id),
    active          = true,
    last_seen_at    = now()
RETURNING *;

-- name: ListActiveDevicesForSubscribers :many
-- One query per fan-out batch (spec 5.4), never one per subscriber.
SELECT * FROM devices
WHERE env_id = $1 AND subscriber_id = ANY(@subscriber_ids::uuid[]) AND active
ORDER BY subscriber_id, id;

-- name: DeactivateDevice :execrows
UPDATE devices SET active = false WHERE env_id = $1 AND provider = $2 AND token = $3 AND active;

-- name: ListEnvironmentIDs :many
SELECT id FROM environments ORDER BY id;

-- name: CreateService :one
INSERT INTO services (id, name) VALUES ($1, $2) RETURNING *;

-- name: CreateAPIKey :one
INSERT INTO api_keys (id, service_id, key_hash, display_prefix, live, env_ids, scopes, lane, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: GetAPIKeyByHash :one
SELECT * FROM api_keys WHERE key_hash = $1;

-- name: TouchAPIKey :exec
-- At most one write per key per minute, so verifying keys at high request rates does not
-- turn every request into a database write.
-- Revoked and expired keys are never touched, so "last used" stays truthful.
UPDATE api_keys SET last_used_at = now()
WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute')
  AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now());

-- name: RevokeAPIKey :execrows
UPDATE api_keys SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL;

-- name: UpsertProviderCredential :one
INSERT INTO provider_credentials (id, env_id, provider, sealed, key_version, fingerprint)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (env_id, provider) DO UPDATE SET
    sealed      = EXCLUDED.sealed,
    key_version = EXCLUDED.key_version,
    fingerprint = EXCLUDED.fingerprint,
    status      = 'active',
    updated_at  = now()
RETURNING id, env_id, provider, key_version, fingerprint, status, created_at, updated_at;

-- name: GetProviderCredential :one
SELECT * FROM provider_credentials WHERE env_id = $1 AND provider = $2;

-- name: ListCredentialsNeedingRewrap :many
-- Keyset pagination: the caller passes the last id it saw.
SELECT id, provider, sealed, key_version FROM provider_credentials
WHERE env_id = $1 AND key_version <> @current_version::integer AND id > @after_id::uuid
ORDER BY id
LIMIT $2;

-- name: RewrapProviderCredential :execrows
-- Compare-and-swap on the exact blob that was read: a Save in between (even one sealed
-- under the same key version by an instance not yet restarted) must win, or rotation
-- would silently bring back a credential that was just replaced.
UPDATE provider_credentials SET sealed = $2, key_version = $3, updated_at = now()
WHERE id = $1 AND sealed = @old_sealed::bytea;

-- name: DeleteProviderCredential :execrows
DELETE FROM provider_credentials WHERE env_id = $1 AND provider = $2;

-- name: AppendAudit :exec
INSERT INTO audit_log (id, actor_type, actor_id, action, target, env_id, ip, meta)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: GetEnvironmentKinds :many
SELECT id, kind FROM environments WHERE id = ANY(@ids::uuid[]);

-- name: ListAuditByTarget :many
SELECT * FROM audit_log WHERE target = $1 ORDER BY at, id LIMIT 100;

-- name: GetTLSCache :one
SELECT sealed FROM tls_cache WHERE name = $1;

-- name: PutTLSCache :exec
INSERT INTO tls_cache (name, sealed, key_version) VALUES ($1, $2, $3)
ON CONFLICT (name) DO UPDATE SET sealed = EXCLUDED.sealed, key_version = EXCLUDED.key_version, updated_at = now();

-- name: DeleteTLSCache :exec
DELETE FROM tls_cache WHERE name = $1;

-- name: ListTLSCacheNeedingRewrap :many
SELECT name, sealed FROM tls_cache WHERE key_version <> @current_version::integer ORDER BY name;

-- name: RewrapTLSCache :execrows
UPDATE tls_cache SET sealed = $2, key_version = $3, updated_at = now()
WHERE name = $1 AND sealed = @old_sealed::bytea;

-- name: SetIDVRequired :execrows
UPDATE environments SET idv_required = $2 WHERE id = $1;

-- name: InsertIDVSecret :exec
INSERT INTO idv_secrets (id, env_id, sealed, key_version) VALUES ($1, $2, $3, $4);

-- name: ExpireCurrentIDVSecret :exec
-- The current secret becomes the previous one, valid until expires_at.
UPDATE idv_secrets SET expires_at = $2 WHERE env_id = $1 AND expires_at IS NULL;

-- name: ShortenIDVSecrets :exec
-- No earlier secret outlives the grace period of the newest rotation.
UPDATE idv_secrets SET expires_at = @expires_at::timestamptz
WHERE env_id = $1 AND expires_at > @expires_at::timestamptz;

-- name: ExpireIDVSecretsBeyond :exec
-- Keeps the newest secrets valid (MaxValidSecrets in internal/idv) and ends the rest now,
-- so verification never silently skips a secret that is still meant to work.
UPDATE idv_secrets SET expires_at = now()
WHERE env_id = @env_id::uuid AND (expires_at IS NULL OR expires_at > now())
  AND id NOT IN (
      SELECT s.id FROM idv_secrets s WHERE s.env_id = @env_id::uuid
      ORDER BY s.created_at DESC, s.id DESC LIMIT @keep::integer
  );

-- name: DeleteExpiredIDVSecrets :exec
DELETE FROM idv_secrets WHERE env_id = $1 AND expires_at <= now();

-- name: ListValidIDVSecrets :many
-- Newest first. Rotation keeps at most the current secret plus those still in grace.
SELECT id, sealed FROM idv_secrets
WHERE env_id = $1 AND (expires_at IS NULL OR expires_at > now())
ORDER BY created_at DESC, id DESC
LIMIT 5;

-- name: ListIDVSecretsNeedingRewrap :many
SELECT id, sealed FROM idv_secrets WHERE env_id = $1 AND key_version <> @current_version::integer ORDER BY id;

-- name: RewrapIDVSecret :execrows
UPDATE idv_secrets SET sealed = $2, key_version = $3 WHERE id = $1 AND sealed = @old_sealed::bytea;

-- name: UpsertAnonymousDevice :one
-- A token on an active, identified device is left alone: an anonymous caller holding the
-- token cannot detach it from its subscriber (no row is returned). A deactivated device
-- (its user logged out) becomes anonymous.
INSERT INTO devices (id, env_id, subscriber_id, platform, provider, token, app_version, manufacturer, installation_id)
VALUES ($1, $2, NULL, $3, $4, $5, $6, $7, @installation_id)
ON CONFLICT (env_id, provider, token) DO UPDATE SET
    subscriber_id   = NULL,
    platform        = EXCLUDED.platform,
    app_version     = EXCLUDED.app_version,
    manufacturer    = EXCLUDED.manufacturer,
    installation_id = COALESCE(EXCLUDED.installation_id, devices.installation_id),
    active          = true,
    last_seen_at    = now()
WHERE NOT (devices.active AND devices.subscriber_id IS NOT NULL)
RETURNING *;

-- name: DeactivateSubscriberDevice :execrows
UPDATE devices d SET active = false
WHERE d.env_id = @env_id::uuid AND d.provider = @provider::text AND d.token = @token::text AND d.active
  AND d.subscriber_id = (SELECT s.id FROM subscribers s WHERE s.env_id = @env_id::uuid AND s.external_id = @external_id::text);

-- name: DeactivateAnonymousDevice :execrows
UPDATE devices SET active = false
WHERE env_id = $1 AND provider = $2 AND token = $3 AND active AND subscriber_id IS NULL;

-- name: GetDeviceByToken :one
SELECT * FROM devices WHERE env_id = $1 AND provider = $2 AND token = $3;

-- name: DeactivateExcessDevices :exec
-- Keeps a subscriber's most recently seen active devices and deactivates the rest.
UPDATE devices SET active = false
WHERE env_id = @env_id::uuid AND subscriber_id = @subscriber_id::uuid AND active
  AND id NOT IN (
      SELECT d.id FROM devices d
      WHERE d.env_id = @env_id::uuid AND d.subscriber_id = @subscriber_id::uuid AND d.active
      ORDER BY d.last_seen_at DESC, d.id DESC
      LIMIT @keep::integer
  );

-- name: EnsureNotificationPartitions :one
SELECT rezify_ensure_notification_partitions(@months_ahead::integer)::integer AS created;

-- name: InsertNotification :exec
INSERT INTO notifications (id, env_id, service_id, api_key_id, lane, audience, content, idempotency_key, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: InsertPlannedNotification :exec
-- A list audience is one batch: stored planned, with that batch numbered 0.
INSERT INTO notifications (id, env_id, service_id, api_key_id, lane, audience, content, idempotency_key, created_at,
                           status, planned_at, plan_seq)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'planned', now(), 1);

-- name: ClaimIdempotencyKey :execrows
-- 1 when this request owns the key; 0 when an earlier request already holds it.
INSERT INTO notification_idempotency (env_id, service_id, idempotency_key, notification_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (env_id, service_id, idempotency_key) DO NOTHING;

-- name: GetIdempotentNotificationID :one
SELECT notification_id FROM notification_idempotency WHERE env_id = $1 AND service_id = $2 AND idempotency_key = $3;

-- name: PruneIdempotencyKeys :execrows
DELETE FROM notification_idempotency WHERE env_id = $1 AND created_at < @before::timestamptz;

-- name: GetNotification :one
SELECT * FROM notifications WHERE env_id = $1 AND id = $2 AND created_at = $3;

-- name: InsertOutbox :exec
-- kind: plan (the planner pages through the audience) or batch (a list: one batch, the
-- API planned it).
INSERT INTO outbox (notification_id, env_id, lane, notification_created_at, kind) VALUES ($1, $2, $3, $4, $5);

-- name: DeleteOutbox :exec
DELETE FROM outbox WHERE notification_id = $1;

-- name: ListStaleOutbox :many
-- Rows whose job may never have been queued: older than the grace the API gets to
-- queue it itself. Not locked: the sweeper calls the queue outside any transaction,
-- and a job queued twice is harmless (the planner claims a notification once; the
-- provider workers send each device once).
SELECT * FROM outbox
WHERE created_at < now() - make_interval(secs => @older_than_seconds::double precision)
ORDER BY created_at
LIMIT $1;

-- name: AcquireLease :execrows
-- 1 when holder now holds the lease (newly, or renewed); 0 when another holder's lease
-- has not expired.
INSERT INTO leader_leases (name, holder, expires_at)
VALUES (@name::text, @holder::uuid, now() + make_interval(secs => @ttl_seconds::double precision))
ON CONFLICT (name) DO UPDATE SET holder = EXCLUDED.holder, expires_at = EXCLUDED.expires_at
WHERE leader_leases.expires_at < now() OR leader_leases.holder = EXCLUDED.holder;

-- name: ReleaseLease :exec
UPDATE leader_leases SET expires_at = now() WHERE name = @name::text AND holder = @holder::uuid;


-- name: ClaimForPlanning :one
-- Takes a notification for planning: a fresh one, or one whose lease has lapsed. The
-- planner token belongs to one delivery of a plan job, so even two deliveries in one
-- process cannot both hold it.
UPDATE notifications SET status = 'planning', planner_id = @planner::uuid,
    planner_until = now() + make_interval(secs => @lease_seconds::double precision)
WHERE env_id = @env_id::uuid AND id = @id::uuid AND created_at = @created_at::timestamptz
  AND (status = 'accepted' OR (status = 'planning' AND planner_until < now()))
RETURNING *;

-- name: LastSubscriberID :one
SELECT id FROM subscribers WHERE env_id = $1 ORDER BY id DESC LIMIT 1;

-- name: BatchBoundary :one
-- The id that ends the next batch: the size-th subscriber after the cursor.
SELECT id FROM subscribers WHERE env_id = @env_id::uuid AND id > @after::uuid
ORDER BY id OFFSET @size_minus_one::integer LIMIT 1;

-- name: SavePlanProgress :execrows
-- Records progress and renews the lease; 0 rows means the lease was lost.
UPDATE notifications SET plan_cursor = @plan_cursor, plan_upper = @plan_upper, plan_pending = @plan_pending, plan_seq = @plan_seq::integer,
    planner_until = now() + make_interval(secs => @lease_seconds::double precision)
WHERE env_id = @env_id::uuid AND id = @id::uuid AND created_at = @created_at::timestamptz
  AND status = 'planning' AND planner_id = @planner::uuid;

-- name: PausePlanning :exec
-- Lets the lease lapse now, so any planner may resume once the job comes back.
UPDATE notifications SET planner_until = now()
WHERE env_id = @env_id::uuid AND id = @id::uuid AND created_at = @created_at::timestamptz
  AND status = 'planning' AND planner_id = @planner::uuid;

-- name: FailPlanning :exec
UPDATE notifications SET status = 'failed', planner_until = NULL
WHERE env_id = @env_id::uuid AND id = @id::uuid AND created_at = @created_at::timestamptz
  AND status = 'planning' AND planner_id = @planner::uuid;

-- name: ListStalledPlans :many
-- Notifications that should be planning but nobody is: accepted or paused, past their
-- lease, older than the grace the API and planners get, younger than the give-up age.
SELECT id, created_at, lane FROM notifications
WHERE env_id = @env_id::uuid AND status IN ('accepted', 'planning')
  AND (planner_until IS NULL OR planner_until < now())
  AND created_at < now() - make_interval(secs => @grace_seconds::double precision)
  AND created_at > now() - make_interval(secs => @give_up_seconds::double precision)
ORDER BY created_at
LIMIT @max_rows::integer;

-- name: FailAbandonedPlans :execrows
-- Gives up on notifications that could not be planned within the give-up age.
UPDATE notifications SET status = 'failed', planner_until = NULL
WHERE env_id = @env_id::uuid AND status IN ('accepted', 'planning')
  AND (planner_until IS NULL OR planner_until < now())
  AND created_at <= now() - make_interval(secs => @give_up_seconds::double precision);

-- name: FinishPlanning :execrows
UPDATE notifications SET status = 'planned', planned_at = now(), planner_until = NULL
WHERE env_id = @env_id::uuid AND id = @id::uuid AND created_at = @created_at::timestamptz
  AND status = 'planning' AND planner_id = @planner::uuid;

-- name: ListSubscribersByExternalIDs :many
-- A list batch: the notification's external ids, resolved in one query; unknown ids drop out.
SELECT id, locale, timezone, quiet_start, quiet_end FROM subscribers WHERE env_id = $1 AND external_id = ANY(@external_ids::text[]);

-- name: ListSubscribersInRange :many
-- A range batch: (after, through] in id order, served by subscribers_by_env_id.
SELECT id, locale, timezone, quiet_start, quiet_end FROM subscribers
WHERE env_id = @env_id::uuid AND id > @after::uuid AND id <= @through::uuid
ORDER BY id;

-- name: ListActiveDeviceRefsPage :many
-- A batch's active devices without their tokens, one page at a time in (subscriber, id)
-- order, so a subscriber with very many devices cannot make one batch load them all.
SELECT id, subscriber_id, provider, installation_id, last_seen_at FROM devices
WHERE env_id = @env_id::uuid AND subscriber_id = ANY(@subscriber_ids::uuid[]) AND active
  AND (subscriber_id, id) > (@after_subscriber::uuid, @after_id::uuid)
ORDER BY subscriber_id, id
LIMIT @page_size::integer;

-- name: EnsureDeliveryPartitions :one
SELECT rezify_ensure_delivery_partitions(@days_ahead::integer)::integer AS created;

-- name: DropOldDeliveryPartitions :one
SELECT rezify_drop_old_delivery_partitions(@keep_days::integer)::integer AS dropped;

-- name: DropOldNotificationPartitions :one
SELECT rezify_drop_old_notification_partitions(@keep_months::integer)::integer AS dropped;

-- name: InsertDeliveries :exec
-- One statement per delivery job (up to 500 rows): the provider worker's bulk write. It
-- also adds the job's outcomes to delivery_stats and notification_stats; rows are added
-- in key order, so two jobs lock shared rows in the same order and cannot deadlock.
WITH ins AS (
    INSERT INTO deliveries (id, env_id, notification_id, batch, subscriber_id, device_id, provider, status, error_class, provider_message_id, attempts)
    SELECT unnest(@ids::uuid[]), @env_id::uuid, @notification_id::uuid, @batch::integer,
           unnest(@subscriber_ids::uuid[]), unnest(@device_ids::uuid[]), @provider::text,
           unnest(@statuses::text[]), NULLIF(unnest(@error_classes::text[]), ''),
           NULLIF(unnest(@provider_message_ids::text[]), ''), unnest(@attempts::integer[])
    RETURNING status, error_class
), per_notification AS (
    INSERT INTO notification_stats (env_id, notification_id, status, shard, n)
    SELECT @env_id::uuid, @notification_id::uuid, status,
           (extract(microseconds FROM clock_timestamp())::integer % 8)::smallint, count(*)
    FROM ins GROUP BY status ORDER BY status
    ON CONFLICT (env_id, notification_id, status, shard) DO UPDATE SET n = notification_stats.n + EXCLUDED.n
)
INSERT INTO delivery_stats (env_id, bucket, provider, status, error_class, shard, n)
SELECT @env_id::uuid, date_bin('5 minutes', now(), '2000-01-01'), @provider::text, status, COALESCE(error_class, ''),
       (extract(microseconds FROM clock_timestamp())::integer % 8)::smallint, count(*)
FROM ins GROUP BY status, COALESCE(error_class, '') ORDER BY status, COALESCE(error_class, '')
ON CONFLICT (env_id, bucket, provider, status, error_class, shard) DO UPDATE SET n = delivery_stats.n + EXCLUDED.n;

-- name: ListDeliveryTargets :many
-- The tokens a delivery job may use: active devices still owned by the subscriber the job
-- names. A device that moved to someone else (logout, login) is not among them.
SELECT id, subscriber_id, token, platform FROM devices
WHERE env_id = @env_id::uuid AND id = ANY(@device_ids::uuid[]) AND active;

-- name: DeactivateDeviceByID :exec
-- The provider says the token is gone (FCM UNREGISTERED, APNs 410, Web Push 404/410).
-- Only the token that was sent to: a device whose token changed meanwhile stays.
UPDATE devices SET active = false WHERE env_id = @env_id::uuid AND id = @id::uuid AND token = @token::text;

-- name: CountDeliveries :many
-- Bounded by the notification's creation, so only partitions since then are read.
SELECT status, count(*)::bigint AS n FROM deliveries
WHERE env_id = @env_id::uuid AND notification_id = @notification_id::uuid AND ts >= @since::timestamptz
GROUP BY status;

-- name: AllowPushServer :exec
INSERT INTO push_servers (host, note, added_by) VALUES ($1, $2, $3)
ON CONFLICT (host) DO UPDATE SET note = EXCLUDED.note, added_by = EXCLUDED.added_by, added_at = now();

-- name: RevokePushServer :execrows
DELETE FROM push_servers WHERE host = $1;

-- name: ListPushServers :many
-- Bounded: the CLI refuses to allow more than a few hundred push servers.
SELECT host, note, added_by, added_at FROM push_servers ORDER BY host LIMIT 1000;

-- name: CountPushServers :one
SELECT count(*) FROM push_servers;

-- name: PushServerListed :one
SELECT EXISTS (SELECT 1 FROM push_servers WHERE host = $1);

-- name: ListProviderCredentials :many
-- An environment's credentials as the dashboard shows them: never the sealed secret.
SELECT provider, fingerprint, status, updated_at FROM provider_credentials
WHERE env_id = @env_id::uuid ORDER BY provider;

-- name: ListKeysForEnvironment :many
-- The keys that can use an environment, newest first (keys are few; capped).
SELECT k.id, s.name AS service_name, k.display_prefix, k.live, k.env_ids, k.scopes, k.lane,
       k.expires_at, k.revoked_at, k.last_used_at, k.created_at
FROM api_keys k JOIN services s ON s.id = k.service_id
WHERE @env_id::uuid = ANY(k.env_ids)
ORDER BY k.created_at DESC LIMIT 200;

-- name: GetServiceByName :one
SELECT * FROM services WHERE name = $1;

-- name: GetAPIKeyEnvironments :one
SELECT env_ids FROM api_keys WHERE id = $1;

-- name: ListSubscribersPage :many
-- By external id in the "C" collation (index subscribers_external_c), after @after, with
-- ids in [@lo, @hi) when @hi is not empty: the range of one prefix.
SELECT * FROM subscribers
WHERE env_id = @env_id::uuid
  AND (external_id COLLATE "C") > @after::text
  AND (external_id COLLATE "C") >= @lo::text
  AND (@hi::text = '' OR (external_id COLLATE "C") < @hi::text)
ORDER BY (external_id COLLATE "C") LIMIT @n::integer;

-- name: ListSubscriberDevices :many
-- A subscriber's active devices (index devices_page), newest seen first.
SELECT id, platform, provider, active, last_seen_at, app_version, manufacturer FROM devices
WHERE env_id = @env_id::uuid AND subscriber_id = @subscriber_id::uuid AND active
ORDER BY last_seen_at DESC LIMIT 100;

-- name: ListNotificationsPage :many
-- Newest first, before (@before_at, @before_id) when @before_at is set (index notifications_by_env).
SELECT id, status, lane, created_at, COALESCE(content->>'title', '')::text AS title,
    (COALESCE(audience->>'all', 'false') = 'true')::boolean AS audience_all,
    COALESCE(jsonb_array_length(audience->'subscribers'), 0)::integer AS audience_count
FROM notifications
WHERE env_id = @env_id::uuid
  AND (sqlc.narg('before_at')::timestamptz IS NULL OR (created_at, id) < (sqlc.narg('before_at')::timestamptz, @before_id::uuid))
ORDER BY created_at DESC, id DESC LIMIT @n::integer;

-- name: NotificationStatsFor :many
-- Outcomes of a page of notifications (at most 100 ids, each at most 6 statuses x 8 shards).
SELECT notification_id, status, sum(n)::bigint AS n FROM notification_stats
WHERE env_id = @env_id::uuid AND notification_id = ANY(@ids::uuid[])
GROUP BY 1, 2;

-- name: DeleteOldNotificationStats :execrows
-- Rows of notifications created before the UUIDv7 @before, a bounded number per call.
DELETE FROM notification_stats WHERE ctid IN (
    SELECT ctid FROM notification_stats WHERE env_id = @env_id::uuid AND notification_id < @before::uuid LIMIT 10000);

-- name: EstimateListAudience :one
-- The subscribers of a list audience that exist, and their active devices.
SELECT count(DISTINCT s.id)::bigint AS subscribers, count(d.id)::bigint AS devices
FROM subscribers s LEFT JOIN devices d ON d.env_id = s.env_id AND d.subscriber_id = s.id AND d.active
WHERE s.env_id = @env_id::uuid AND s.external_id = ANY(@external_ids::text[]);

-- name: CountSubscribersUpTo :one
-- Every subscriber, counted to at most @cap (index-only on subscribers_by_env_id).
SELECT count(*)::bigint FROM (SELECT 1 FROM subscribers WHERE env_id = @env_id::uuid LIMIT @cap::integer) s;

-- name: DeliverySeries :many
-- Outcomes since @since in steps of @step (a whole number of 5-minute buckets).
SELECT date_bin(@step::interval, bucket, '2000-01-01')::timestamptz AS at, status, sum(n)::bigint AS n
FROM delivery_stats WHERE env_id = @env_id::uuid AND bucket >= @since::timestamptz
GROUP BY 1, 2 ORDER BY 1;

-- name: DeliveryProblems :many
-- What went wrong since @since, by provider and error class.
SELECT provider, status, error_class, sum(n)::bigint AS n
FROM delivery_stats WHERE env_id = @env_id::uuid AND bucket >= @since::timestamptz AND status IN ('invalid', 'failed')
GROUP BY 1, 2, 3 ORDER BY 4 DESC LIMIT 20;

-- name: DeleteOldDeliveryStats :execrows
-- Buckets older than 90 days, a bounded number per call.
DELETE FROM delivery_stats WHERE ctid IN (
    SELECT ctid FROM delivery_stats WHERE env_id = @env_id::uuid AND bucket < now() - interval '90 days' LIMIT 10000);

-- name: OverviewCounts :one
-- The readiness and monitoring numbers of one environment, each bounded. Notifications
-- are counted among the newest 100,000 of the last day.
WITH recent AS (
    SELECT status FROM notifications WHERE env_id = @env_id::uuid AND created_at >= now() - interval '24 hours'
    ORDER BY created_at DESC LIMIT 100000
)
SELECT
    (SELECT count(*) FROM provider_credentials WHERE env_id = @env_id::uuid)::bigint AS credentials,
    (SELECT count(*) FROM (SELECT 1 FROM subscribers WHERE env_id = @env_id::uuid LIMIT 1000001) s)::bigint AS subscribers,
    (SELECT count(*) FROM (SELECT 1 FROM devices WHERE env_id = @env_id::uuid AND active LIMIT 1000001) d)::bigint AS devices,
    (SELECT count(*) FROM (SELECT 1 FROM templates WHERE env_id = @env_id::uuid LIMIT 10001) t)::bigint AS template_versions,
    (SELECT count(*) FROM (SELECT 1 FROM workflows WHERE env_id = @env_id::uuid LIMIT 10001) w)::bigint AS workflows,
    (SELECT count(*) FROM webhook_endpoints WHERE env_id = @env_id::uuid)::bigint AS webhooks,
    (SELECT count(*) FROM webhook_endpoints WHERE env_id = @env_id::uuid AND disabled_reason = 'failing')::bigint AS webhooks_failing,
    (SELECT count(*) FROM (SELECT 1 FROM notification_approvals WHERE env_id = @env_id::uuid AND decision IS NULL LIMIT 101) a)::bigint AS pending_approvals,
    (SELECT count(*) FROM recent)::bigint AS notifications_24h,
    (SELECT count(*) FROM recent WHERE status = 'failed')::bigint AS failed_24h,
    (SELECT count(*) FROM api_keys WHERE @env_id::uuid = ANY(env_ids) AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()))::bigint AS keys;

-- name: RecordOpen :one
-- An open from the device holding the token, for a notification of this environment at
-- most 30 days old (the notifications partition key bounds the lookup). No row: not
-- recorded (unknown token or notification, or already opened on this device).
-- It also adds the open to notification_stats.
WITH ins AS (
    INSERT INTO delivery_opens (env_id, notification_id, device_id, subscriber_id)
    SELECT d.env_id, n.id, d.id, d.subscriber_id
    FROM devices d
    JOIN notifications n ON n.env_id = d.env_id AND n.id = @notification_id::uuid
        AND n.created_at = @created_at::timestamptz AND n.created_at > now() - interval '30 days'
    WHERE d.env_id = @env_id::uuid AND d.provider = @provider::text AND d.token = @token::text AND d.active
    ON CONFLICT DO NOTHING
    RETURNING env_id, notification_id, device_id, subscriber_id, opened_at
), counted AS (
    INSERT INTO notification_stats (env_id, notification_id, status, shard, n)
    SELECT env_id, notification_id, 'opened', (extract(microseconds FROM clock_timestamp())::integer % 8)::smallint, 1 FROM ins
    ON CONFLICT (env_id, notification_id, status, shard) DO UPDATE SET n = notification_stats.n + EXCLUDED.n
)
SELECT device_id, subscriber_id, opened_at FROM ins;

-- name: DeleteOldOpens :execrows
-- Opens older than 90 days, a bounded number per call.
DELETE FROM delivery_opens WHERE ctid IN (
    SELECT ctid FROM delivery_opens WHERE env_id = @env_id::uuid AND opened_at < now() - interval '90 days' LIMIT 10000);

-- name: SubscriberExternalID :one
SELECT external_id FROM subscribers WHERE env_id = @env_id::uuid AND id = @id::uuid;

-- name: DeleteStaleAnonymousDevices :execrows
-- Anonymous devices not seen for 180 days, oldest first, a bounded number per call. The
-- conditions are repeated outside the subquery: a row re-registered or logged in to after
-- the subquery read it is rechecked against its new version and kept.
DELETE FROM devices WHERE id IN (
    SELECT id FROM devices
    WHERE env_id = @env_id::uuid AND subscriber_id IS NULL AND last_seen_at < now() - interval '180 days'
    ORDER BY last_seen_at LIMIT 10000)
  AND env_id = @env_id::uuid AND subscriber_id IS NULL AND last_seen_at < now() - interval '180 days';
