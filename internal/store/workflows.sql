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
INSERT INTO workflows (id, env_id, key, category, lane, critical, template_key)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (env_id, key) DO UPDATE SET category = EXCLUDED.category, lane = EXCLUDED.lane,
    critical = EXCLUDED.critical, template_key = EXCLUDED.template_key, updated_at = now()
RETURNING *;

-- name: GetWorkflow :one
SELECT * FROM workflows WHERE env_id = $1 AND key = $2;

-- name: GetWorkflowForSend :one
-- A workflow and its template's latest version, read once per notification accepted.
SELECT w.key, w.category, w.lane, w.critical, t.version AS template_version, t.content, t.uses_subscriber
FROM workflows w
JOIN LATERAL (SELECT version, content, uses_subscriber FROM templates
              WHERE env_id = w.env_id AND key = w.template_key ORDER BY version DESC LIMIT 1) t ON true
WHERE w.env_id = $1 AND w.key = $2;

-- name: ListSubscribersForRender :many
-- The subscribers of one delivery job (at most 500), for templates that read them.
SELECT id, external_id, attributes FROM subscribers WHERE env_id = @env_id::uuid AND id = ANY(@ids::uuid[]);
