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
INSERT INTO workflows (id, env_id, key, category, lane, critical, template_key, cap_count, cap_window_seconds)
VALUES (@id::uuid, @env_id::uuid, @key::text, @category::text, @lane::text, @critical::boolean, @template_key::text,
    sqlc.narg('cap_count')::integer, sqlc.narg('cap_window_seconds')::integer)
ON CONFLICT (env_id, key) DO UPDATE SET category = EXCLUDED.category, lane = EXCLUDED.lane,
    critical = EXCLUDED.critical, template_key = EXCLUDED.template_key, cap_count = EXCLUDED.cap_count,
    cap_window_seconds = EXCLUDED.cap_window_seconds, updated_at = now()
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
SELECT w.key, w.category, w.lane, w.critical, w.cap_count, w.cap_window_seconds, t.version AS template_version, t.content, t.uses_subscriber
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
