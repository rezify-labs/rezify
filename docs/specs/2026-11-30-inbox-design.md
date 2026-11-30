# In-app inbox: Design

> 2026-11-30. Phase 4 of the core spec (`2026-11-25-rezify-core-design.md`, sections 4.1, 6, 7.2, 9.4). The owner left order and technical choices to the implementer.

## 1. Goal

Each signed-in user has a list of their notifications inside the app: newest first, with an unread count, read and archived state that follows them across devices, and new items appearing live. A push that was missed or swiped away is still there.

Not in v1: action buttons, pinned items, an inbox for anonymous devices, per-item expiry.

## 2. What goes into an inbox

- **Opt-in.** `SendNotificationRequest.inbox`, or `Workflow.inbox` for sends through a workflow. Off by default: one-time codes do not belong in an inbox, and existing installs do not start storing a row per recipient.
- **Who.** Every subscriber of the audience, with or without a device (an inbox needs no push token). Opted out of the category: no item. Critical sends ignore opt-outs, as push does.
- **Quiet hours and frequency caps do not apply:** an item makes no sound. An item is there at once even when its push is held.
- **When.** The batch worker writes a batch's items before it queues the pushes, so a tap never opens an inbox without the item.

## 3. Storage

`inbox_items (env_id, subscriber_id, notification_id, created_at, read_at, archived_at)`, primary key on the first four, partitioned by month on `created_at`, kept 13 months like `notifications` and dropped whole.

| Decision | Why |
|---|---|
| A row refers to the notification; the content is read from it (changes core 6, which stored `content` per item) | A broadcast to 1M users writes 1M small rows, not 1M copies. Both are kept 13 months. |
| Text is resolved when read: the user's locale now, templates with their attributes now | No per-user rendering at send. Changing language changes the inbox too. An item that no longer renders is left out of the page and marked read. |
| The query projects the one or two locale variants a user can get | A notification can hold 256 KB of locales; a page of 50 must not read 12 MB over the wire. |
| `created_at` is the notification's, not the insert's | A batch delivered twice inserts nothing new (`ON CONFLICT DO NOTHING`), and the row's partition is the notification's. |
| Bulk insert: one statement per batch (1,000) | No per-row round trips. |
| Partial index on unread, unarchived items | The count reads at most 100 entries: the API answers 0 to 99, then 100 meaning "99+". |
| No foreign keys; deleting a subscriber must delete its items | An inserting broadcast would lock and rewrite every subscriber row. Core 9.9 still holds, in the delete. |

Forced RLS, grants in the same migration, DELETE is granted for the subscriber delete.

## 4. API (ClientService, verified subscriber only)

| Call | REST | Notes |
|---|---|---|
| `ListInbox` | `GET /v1/client/inbox` | `view` (inbox, unread, archived), `page_size` 1 to 50 (20), keyset `page_token`; returns items and `unread` |
| `UpdateInbox` | `POST /v1/client/inbox:update` | Up to 50 notification ids and one action: read, unread, archive, unarchive. Archiving also marks read. Unknown ids are ignored and the answer is the same, so ids reveal nothing. |
| `MarkAllInboxRead` | `POST /v1/client/inbox:readAll` | Up to the newest item the user has seen (`before`), so a newer notification stays unread. Bounded batches. |

Anonymous callers get `permission_denied`, as for preferences. The client API's limits (address, environment) apply, plus one per subscriber. Nothing else is exposed: a user reads and changes only their own rows, by the verified external id.

Marking read does not count as an open; opening an item from the inbox may call `ReportOpened` as today.

## 5. Realtime

Role `realtime`; `GET /v1/client/inbox/stream` as Server-Sent Events, authenticated with the same headers as every client call. The SDK uses `fetch` streaming rather than `EventSource`, which cannot send headers: no credential ever goes in a URL.

- **Events are hints:** `changed` with the unread count. The SDK then reads the first page. A dropped connection is repaired by the same read, so there is no replay log and no `Last-Event-ID` (changes core 7.2): items of one broadcast become visible out of order, so a "last seen" cursor could skip some.
- **Fan-out:** Redis pub/sub on one channel: every node needs every message, so more channels would save nothing. A batch publishes one message with its subscriber ids (16 KB), so 1M users cost 1,000 messages. Nodes hold a map of connected subscribers and drop the rest. With the memory queue, an in-process bus.
- **Other devices:** `UpdateInbox` and `MarkAllInboxRead` publish too, so a badge clears everywhere.
- **Coalescing:** at most one event per second per connection. Counts are read in bulk (1,000 subscribers a query) and a broadcast's events are spread to 2,000 a second per node where 30 s is enough, so 50k clients do not read at once.
- **Limits:** 5 streams per subscriber per node (a sixth replaces the oldest, so half-open connections cannot lock a user out), 1,000 per address (carriers and offices share one; configurable), 1,000 of unverified identities, a per-node ceiling; a heartbeat comment every 25 s; a slow reader is disconnected; streams close on shutdown and after 1 hour (the hash is checked again on reconnect).
- **A lost Redis message** costs freshness only: the SDK also reads on foreground and every 5 minutes while connected.

WebSocket (core 4.1) is left until a client needs it: the calls above are ordinary requests, and SSE covers the live direction.

## 6. SDKs

`inbox.list`, `unread`, `markRead`, `archive`, `markAllRead` and a change listener in every SDK, over the calls above. Web also gets a small framework-free `<rezify-inbox>` element (bell, count, list), styled with CSS custom properties. Mobile SDKs give data and change events; the list is the app's own UI.

## 7. Dashboard

An **In-app inbox** switch on Compose and on workflows, shown on a pending approval. No per-user inbox browser in v1 (personal data).

## 8. Sub-phases

1. **4.1 Storage and API:** migration, worker, the three calls, the send and workflow flag, retention, dashboard switch.
2. **4.2 Realtime:** role, SSE, bus, limits; 50k-connection load test.
3. **4.3 Web SDK** inbox and element.
4. **4.4 Android, iOS, Flutter, React Native** inbox calls.

Each with the gate of `CLAUDE.md`: tests on real Postgres and Redis, own and independent review, `EXPLAIN` on 10M items, load at 2k, 20k and 50k.
