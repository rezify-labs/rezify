-- name: EnsureInboxPartitions :one
SELECT rezify_ensure_inbox_partitions(@months_ahead::integer)::integer AS created;

-- name: DropOldInboxPartitions :one
SELECT rezify_drop_old_inbox_partitions(@keep_months::integer)::integer AS dropped;

-- name: InsertInboxItems :exec
-- One statement per batch; a batch delivered twice adds nothing.
INSERT INTO inbox_items (env_id, subscriber_id, notification_id, created_at)
SELECT @env_id::uuid, s.id, @notification_id::uuid, @created_at::timestamptz
FROM unnest(@subscriber_ids::uuid[]) AS s(id)
ON CONFLICT DO NOTHING;

-- name: ListInboxItems :many
-- A page of a subscriber's inbox, or of its archive, newest first.
SELECT notification_id, created_at, read_at, archived_at FROM inbox_items
WHERE env_id = @env_id::uuid AND subscriber_id = @subscriber_id::uuid
  AND (created_at, notification_id) < (@before_at::timestamptz, @before_id::uuid)
  AND (archived_at IS NOT NULL) = @archived::boolean
ORDER BY created_at DESC, notification_id DESC
LIMIT @n::integer;

-- name: ListUnreadInboxItems :many
SELECT notification_id, created_at, read_at, archived_at FROM inbox_items
WHERE env_id = @env_id::uuid AND subscriber_id = @subscriber_id::uuid
  AND (created_at, notification_id) < (@before_at::timestamptz, @before_id::uuid)
  AND read_at IS NULL AND archived_at IS NULL
ORDER BY created_at DESC, notification_id DESC
LIMIT @n::integer;

-- name: ListInboxContents :many
-- The contents of one page (at most 50). Only the locale variants the reader can get are
-- returned: a notification can hold 50 of them.
SELECT n.id, (n.content - 'localized')::jsonb AS content,
    COALESCE((SELECT jsonb_object_agg(l.k, n.content -> 'localized' -> l.k)
              FROM unnest(@locales::text[]) AS l(k)
              WHERE n.content -> 'localized' ? l.k), '{}'::jsonb)::jsonb AS localized
FROM (SELECT unnest(@ids::uuid[]) AS id, unnest(@ats::timestamptz[]) AS at) p
JOIN notifications n ON n.id = p.id AND n.created_at = p.at
WHERE n.env_id = @env_id::uuid AND n.status <> 'cancelled';

-- name: CountUnreadInbox :one
-- At most 100: an inbox shows "99+".
SELECT count(*) FROM (
    SELECT 1 FROM inbox_items
    WHERE env_id = @env_id::uuid AND subscriber_id = @subscriber_id::uuid
      AND read_at IS NULL AND archived_at IS NULL
    LIMIT 100
) u;

-- name: SetInboxRead :execrows
UPDATE inbox_items i SET read_at = CASE WHEN @read::boolean THEN now() END
FROM (SELECT unnest(@ids::uuid[]) AS id, unnest(@ats::timestamptz[]) AS at) p
WHERE i.env_id = @env_id::uuid AND i.subscriber_id = @subscriber_id::uuid
  AND i.notification_id = p.id AND i.created_at = p.at
  AND (i.read_at IS NULL) = @read::boolean;

-- name: SetInboxArchived :execrows
-- Archiving also marks read.
UPDATE inbox_items i SET
    archived_at = CASE WHEN @archived::boolean THEN now() END,
    read_at = CASE WHEN @archived::boolean THEN COALESCE(i.read_at, now()) ELSE i.read_at END
FROM (SELECT unnest(@ids::uuid[]) AS id, unnest(@ats::timestamptz[]) AS at) p
WHERE i.env_id = @env_id::uuid AND i.subscriber_id = @subscriber_id::uuid
  AND i.notification_id = p.id AND i.created_at = p.at
  AND (i.archived_at IS NULL) = @archived::boolean;

-- name: MarkInboxReadBefore :execrows
-- One bounded step of marking everything up to a time read.
UPDATE inbox_items i SET read_at = now()
FROM (
    SELECT u.created_at, u.notification_id FROM inbox_items u
    WHERE u.env_id = @env_id::uuid AND u.subscriber_id = @subscriber_id::uuid
      AND u.created_at <= @before::timestamptz AND u.read_at IS NULL AND u.archived_at IS NULL
    ORDER BY u.created_at, u.notification_id
    LIMIT @n::integer
) p
WHERE i.env_id = @env_id::uuid AND i.subscriber_id = @subscriber_id::uuid
  AND i.created_at = p.created_at AND i.notification_id = p.notification_id
  AND i.read_at IS NULL;
