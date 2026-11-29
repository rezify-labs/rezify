-- Templates and workflows (migration 00017). Env-scoped: reached through Store.InEnv.

-- name: LockTemplateKey :exec
-- Serialises saves of one template, so each takes the next version without a conflict.
-- Held until the transaction ends.
SELECT pg_advisory_xact_lock(hashtextextended(@env::text || '/' || @key::text, 7));

-- name: InsertTemplateVersion :one
-- The next version of a template; LockTemplateKey first, in the same transaction.
INSERT INTO templates (id, env_id, key, version, content, uses_subscriber, created_by)
SELECT @id::uuid, @env_id::uuid, @key::text, COALESCE(max(version), 0) + 1, @content::jsonb, @uses_subscriber::boolean, @created_by::text
FROM templates WHERE env_id = @env_id::uuid AND key = @key::text
RETURNING version;

-- name: GetTemplateVersion :one
-- version 0 is the latest.
SELECT id, key, version, content, uses_subscriber, created_at FROM templates
WHERE env_id = @env_id::uuid AND key = @key::text AND (@version::integer = 0 OR version = @version::integer)
ORDER BY version DESC LIMIT 1;

-- name: UpsertWorkflow :one
-- A workflow that is critical is changed only when may_critical: decided in this one
-- statement, so a save without the scope cannot race a critical save and clear it. No
-- row comes back when it is refused.
INSERT INTO workflows (id, env_id, key, category, lane, critical, template_key, cap_count, cap_window_seconds, inbox)
VALUES (@id::uuid, @env_id::uuid, @key::text, @category::text, @lane::text, @critical::boolean, @template_key::text,
    sqlc.narg('cap_count')::integer, sqlc.narg('cap_window_seconds')::integer, @inbox::boolean)
ON CONFLICT (env_id, key) DO UPDATE SET category = EXCLUDED.category, lane = EXCLUDED.lane,
    critical = EXCLUDED.critical, template_key = EXCLUDED.template_key, cap_count = EXCLUDED.cap_count,
    cap_window_seconds = EXCLUDED.cap_window_seconds, inbox = EXCLUDED.inbox, updated_at = now()
WHERE NOT workflows.critical OR @may_critical::boolean
RETURNING *;

-- name: CriticalWorkflowUsesTemplate :one
-- Whether a critical workflow sends this template: then only a key that may manage
-- critical workflows may save a new version of it.
SELECT EXISTS (SELECT 1 FROM workflows WHERE env_id = @env_id::uuid AND template_key = @template_key::text AND critical);

-- name: LockSubscriberPreferences :exec
-- Serialises preference writes for one subscriber, so the stored limit holds.
SELECT id FROM subscribers WHERE env_id = @env_id::uuid AND id = @id::uuid FOR UPDATE;

-- name: GetWorkflow :one
SELECT * FROM workflows WHERE env_id = $1 AND key = $2;

-- name: GetWorkflowForSend :one
-- A workflow and its template's latest version, read once per notification accepted.
SELECT w.key, w.category, w.lane, w.critical, w.cap_count, w.cap_window_seconds, w.inbox, t.version AS template_version, t.content, t.uses_subscriber
FROM workflows w
JOIN LATERAL (SELECT version, content, uses_subscriber FROM templates
              WHERE env_id = w.env_id AND key = w.template_key ORDER BY version DESC LIMIT 1) t ON true
WHERE w.env_id = $1 AND w.key = $2;

-- name: ListSubscribersForRender :many
-- The subscribers of one delivery job (at most 500), for templates that read them.
SELECT id, external_id, attributes FROM subscribers WHERE env_id = @env_id::uuid AND id = ANY(@ids::uuid[]);

-- name: UpsertPreferences :exec
-- One statement for every preference a call sets.
INSERT INTO preferences (env_id, subscriber_id, category, channel, enabled)
SELECT @env_id::uuid, @subscriber_id::uuid, unnest(@categories::text[]), unnest(@channels::text[]), unnest(@enabled::boolean[])
ON CONFLICT (env_id, subscriber_id, category, channel) DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = now();

-- name: ListPreferences :many
-- A subscriber's stored preferences; bounded by the per-call limit times how often a
-- subscriber is changed, so capped here as well.
SELECT category, channel, enabled, updated_at FROM preferences
WHERE env_id = @env_id::uuid AND subscriber_id = @subscriber_id::uuid ORDER BY category, channel LIMIT 1000;

-- name: CountPreferences :one
SELECT count(*) FROM preferences WHERE env_id = @env_id::uuid AND subscriber_id = @subscriber_id::uuid;

-- name: ListOptedOut :many
-- Which of a batch's subscribers (at most 1,000) opted out of a category's push.
SELECT subscriber_id FROM preferences
WHERE env_id = @env_id::uuid AND category = @category::text AND channel = 'push' AND NOT enabled
  AND subscriber_id = ANY(@subscriber_ids::uuid[]);

-- Quiet hours and held sends (migration 00020).

-- name: SetQuietHours :exec
-- Both NULL clears them. A NULL timezone keeps the subscriber's.
UPDATE subscribers SET quiet_start = sqlc.narg('quiet_start')::smallint, quiet_end = sqlc.narg('quiet_end')::smallint,
    timezone = COALESCE(sqlc.narg('timezone')::text, timezone), updated_at = now()
WHERE env_id = @env_id::uuid AND id = @id::uuid;

-- name: InsertHeldSends :exec
-- A batch's held subscribers, one row per due minute, in one statement. rows is a JSON
-- array of {"id", "due_at", "subscriber_ids"}. A redelivered batch adds to the rows it
-- wrote before, so a subscriber who became quiet between attempts is not dropped; the
-- union stays within the batch's 1,000. A row is released only after its due minute, and
-- a retry holds only until a later one, so no released row is added to.
INSERT INTO held_sends (id, env_id, notification_id, notification_created_at, seq, due_at, subscriber_ids)
SELECT r.id, @env_id::uuid, @notification_id::uuid, @notification_created_at::timestamptz, @seq::integer, r.due_at,
       ARRAY(SELECT jsonb_array_elements_text(r.subscriber_ids)::uuid)
FROM jsonb_to_recordset(@rows::jsonb) AS r(id uuid, due_at timestamptz, subscriber_ids jsonb)
ON CONFLICT (env_id, notification_id, seq, due_at) DO UPDATE SET subscriber_ids =
    ARRAY(SELECT DISTINCT unnest(held_sends.subscriber_ids || EXCLUDED.subscriber_ids));

-- name: ReleaseDueHeldSends :many
-- Claims an environment's due rows for the scheduler: never released, or released more
-- than stale_seconds ago and still here (the job was lost). Served by held_sends_due.
UPDATE held_sends SET released_at = now()
WHERE id IN (
    SELECT id FROM held_sends
    WHERE env_id = @env_id::uuid AND due_at <= now()
      AND (released_at IS NULL OR released_at < now() - make_interval(secs => @stale_seconds::double precision))
    ORDER BY due_at LIMIT @max_rows::integer
    FOR UPDATE SKIP LOCKED)
RETURNING id, notification_id, notification_created_at, seq;

-- name: GetHeldSend :one
SELECT notification_id, subscriber_ids FROM held_sends WHERE env_id = @env_id::uuid AND id = @id::uuid;

-- name: DeleteHeldSend :exec
DELETE FROM held_sends WHERE env_id = @env_id::uuid AND id = @id::uuid;

-- name: CountHeld :one
-- Subscribers of a notification still waiting for their quiet hours to end.
SELECT COALESCE(sum(cardinality(subscriber_ids)), 0)::bigint FROM held_sends
WHERE env_id = @env_id::uuid AND notification_id = @notification_id::uuid;

-- name: ListSubscribersByIDs :many
-- A held batch's subscribers (at most 1,000).
SELECT id, locale FROM subscribers WHERE env_id = @env_id::uuid AND id = ANY(@ids::uuid[]);

-- name: UnreleaseHeldSend :exec
-- Gives back a claim whose job could not be queued, so the next sweep retries it.
UPDATE held_sends SET released_at = NULL WHERE env_id = @env_id::uuid AND id = @id::uuid;

-- name: DeleteAbandonedHeldSends :one
-- Rows two days past due that are still here could never be sent (their batch fails
-- permanently): dropped by maintenance, so the sweeper stops re-queueing them.
WITH gone AS (DELETE FROM held_sends WHERE env_id = @env_id::uuid AND due_at < now() - interval '2 days' RETURNING 1)
SELECT count(*) FROM gone;

-- Production approvals (migration 00024).

-- name: InsertPendingNotification :exec
-- A member's production send, held: no outbox row until it is approved.
INSERT INTO notifications (id, env_id, lane, audience, content, status, created_at)
VALUES (@id::uuid, @env_id::uuid, @lane::text, @audience::jsonb, @content::jsonb, 'pending_approval', @created_at::timestamptz);

-- name: InsertApproval :exec
INSERT INTO notification_approvals (notification_id, env_id, notification_created_at, requested_by)
VALUES (@notification_id::uuid, @env_id::uuid, @notification_created_at::timestamptz, @requested_by::uuid);

-- name: LockPendingApproval :one
-- The held send to decide on, locked so two deciders are ordered. No row once decided
-- or past its 24 hours (on the database's clock, as the list and the expiry use).
SELECT notification_id, notification_created_at, requested_by, created_at FROM notification_approvals
WHERE env_id = @env_id::uuid AND notification_id = @notification_id::uuid AND decision IS NULL
  AND created_at > now() - interval '24 hours'
FOR UPDATE;

-- name: GetApproval :one
SELECT decision FROM notification_approvals WHERE env_id = @env_id::uuid AND notification_id = @notification_id::uuid;

-- name: DecideApproval :exec
UPDATE notification_approvals SET decision = @decision::text, decided_by = sqlc.narg('decided_by')::uuid, decided_at = now()
WHERE env_id = @env_id::uuid AND notification_id = @notification_id::uuid AND decision IS NULL;

-- name: SetNotificationStatusFrom :execrows
-- Moves a notification from one status to another, only if it is still in the first.
-- Moving to planned (an approved list send) records it as InsertPlannedNotification does.
UPDATE notifications SET status = @to_status::text,
    planned_at = CASE WHEN @to_status::text = 'planned' THEN now() ELSE planned_at END,
    plan_seq = CASE WHEN @to_status::text = 'planned' THEN 1 ELSE plan_seq END
WHERE env_id = @env_id::uuid AND id = @id::uuid AND created_at = @created_at::timestamptz AND status = @from_status::text;

-- name: ListPendingApprovals :many
-- An environment's held sends, oldest first (at most 100), with what they would send.
SELECT a.notification_id, a.requested_by, a.created_at, n.lane, n.audience, n.content
FROM notification_approvals a
JOIN notifications n ON n.env_id = a.env_id AND n.id = a.notification_id AND n.created_at = a.notification_created_at
WHERE a.env_id = @env_id::uuid AND a.decision IS NULL AND a.created_at > now() - interval '24 hours'
ORDER BY a.created_at LIMIT 100;

-- name: ExpirePendingApprovals :many
-- Held sends older than 24 hours, expired (a bounded number per call).
UPDATE notification_approvals SET decision = 'expired', decided_at = now()
WHERE notification_id IN (
    SELECT notification_id FROM notification_approvals
    WHERE env_id = @env_id::uuid AND decision IS NULL AND created_at <= now() - interval '24 hours'
    ORDER BY created_at LIMIT 500 FOR UPDATE SKIP LOCKED)
RETURNING notification_id, notification_created_at;

-- name: DeleteOldApprovals :execrows
-- Decided held sends are kept 30 days for the record, then deleted (bounded per call).
DELETE FROM notification_approvals WHERE notification_id IN (
    SELECT notification_id FROM notification_approvals
    WHERE env_id = @env_id::uuid AND decision IS NOT NULL AND decided_at < now() - interval '30 days'
    LIMIT 10000);

-- name: ListTemplatesPage :many
-- Each template's latest version, by key after @after (keyset), at most @n. One index
-- probe per key (UNIQUE (env_id, key, version)), never a scan of every version.
WITH RECURSIVE k AS (
    (SELECT key FROM templates WHERE env_id = @env_id::uuid AND key > @after::text ORDER BY key LIMIT 1)
    UNION ALL
    SELECT (SELECT t.key FROM templates t WHERE t.env_id = @env_id::uuid AND t.key > k.key ORDER BY t.key LIMIT 1)
    FROM k WHERE k.key IS NOT NULL
)
SELECT l.key, l.version, l.title, l.uses_subscriber, l.created_at
FROM (SELECT key FROM k WHERE key IS NOT NULL LIMIT @n::integer) keys
JOIN LATERAL (
    SELECT t.key, t.version, COALESCE(t.content->>'title', '')::text AS title, t.uses_subscriber, t.created_at
    FROM templates t WHERE t.env_id = @env_id::uuid AND t.key = keys.key ORDER BY t.version DESC LIMIT 1
) l ON true
ORDER BY l.key;

-- name: ListTemplateVersionsPage :many
-- One template's versions below @before (0: from the newest), newest first.
SELECT version, created_by, created_at FROM templates
WHERE env_id = @env_id::uuid AND key = @key::text AND (@before::integer = 0 OR version < @before::integer)
ORDER BY version DESC LIMIT @n::integer;

-- name: ListWorkflowsPage :many
SELECT * FROM workflows WHERE env_id = @env_id::uuid AND key > @after::text ORDER BY key LIMIT @n::integer;
