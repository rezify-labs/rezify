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

-- name: CountUnreadInboxMany :many
-- One query for many connected subscribers, each bounded as above.
SELECT s.id::uuid AS subscriber_id, u.n::bigint AS unread
FROM unnest(@subscriber_ids::uuid[]) AS s(id)
CROSS JOIN LATERAL (
    SELECT count(*) AS n FROM (
        SELECT 1 FROM inbox_items i
        WHERE i.env_id = @env_id::uuid AND i.subscriber_id = s.id
          AND i.read_at IS NULL AND i.archived_at IS NULL
        LIMIT 100
    ) x
) u;

-- Every change locks its rows in (created_at, notification_id) order first, so two
-- devices of one user cannot deadlock.

-- name: SetInboxRead :execrows
WITH l AS (
    SELECT created_at, notification_id FROM inbox_items
    WHERE env_id = @env_id::uuid AND subscriber_id = @subscriber_id::uuid
      AND created_at = ANY(@ats::timestamptz[]) AND notification_id = ANY(@ids::uuid[])
      AND (read_at IS NULL) = @read::boolean
    ORDER BY created_at, notification_id FOR UPDATE
)
UPDATE inbox_items i SET read_at = CASE WHEN @read::boolean THEN now() END
FROM l
WHERE i.env_id = @env_id::uuid AND i.subscriber_id = @subscriber_id::uuid
  AND i.created_at = l.created_at AND i.notification_id = l.notification_id;

-- name: SetInboxArchived :execrows
-- Archiving also marks read.
WITH l AS (
    SELECT created_at, notification_id FROM inbox_items
    WHERE env_id = @env_id::uuid AND subscriber_id = @subscriber_id::uuid
      AND created_at = ANY(@ats::timestamptz[]) AND notification_id = ANY(@ids::uuid[])
      AND (archived_at IS NULL) = @archived::boolean
    ORDER BY created_at, notification_id FOR UPDATE
)
UPDATE inbox_items i SET
    archived_at = CASE WHEN @archived::boolean THEN now() END,
    read_at = CASE WHEN @archived::boolean THEN COALESCE(i.read_at, now()) ELSE i.read_at END
FROM l
WHERE i.env_id = @env_id::uuid AND i.subscriber_id = @subscriber_id::uuid
  AND i.created_at = l.created_at AND i.notification_id = l.notification_id;

-- name: MarkInboxReadBefore :execrows
-- One bounded step of marking everything up to a time read.
WITH l AS (
    SELECT created_at, notification_id FROM inbox_items
    WHERE env_id = @env_id::uuid AND subscriber_id = @subscriber_id::uuid
      AND created_at <= @before::timestamptz AND read_at IS NULL AND archived_at IS NULL
    ORDER BY created_at, notification_id LIMIT @n::integer FOR UPDATE
)
UPDATE inbox_items i SET read_at = now()
FROM l
WHERE i.env_id = @env_id::uuid AND i.subscriber_id = @subscriber_id::uuid
  AND i.created_at = l.created_at AND i.notification_id = l.notification_id;
