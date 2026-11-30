# Live inbox (realtime role)

`rezify serve --roles realtime` (or `all`) keeps one Server-Sent Events connection open per app that is on screen, so its inbox changes at once.

- `GET /v1/client/inbox/stream`, with the client headers of every SDK call. The subscriber must be verified.
- `event: changed`, `data: {"unread":3}`: read the first inbox page again. 100 means "99+". The first one comes right after connecting (within 30 s when thousands connect at once).
- `event: replaced`: the same subscriber opened more than 5 streams on this process and the oldest made room. Do not connect again until the app is used.
- The server ends a stream after 50 to 60 minutes, on shutdown, and when a client stops reading. Connect again, with a random delay.
- Events are hints: nothing is replayed. After a reconnect the first event covers what was missed.

## Settings

| Setting | Default | Meaning |
|---|---|---|
| `REZIFY_REALTIME_MAX_STREAMS` | `20000` | Open streams per process. Allow about 40 KB each (50,000 streams: 2.2 GB) and one file descriptor each |
| `REZIFY_REALTIME_MAX_STREAMS_PER_IP` | `1000` | Open streams per client address and process. Offices and phone carriers put many users behind one address |
| `REZIFY_RATE_LIMIT_INBOX`, `REZIFY_RATE_LIMIT_CLIENT_*` | | Opening a stream counts as one inbox call |

A stream whose identity was not verified (development environments that allow it) counts toward a fixed 1,000 per process.

## Behind a proxy

- Turn response buffering off (nginx: Rezify sends `X-Accel-Buffering: no`) and allow idle time above 25 s, the heartbeat.
- nginx needs two connections per stream: raise `worker_connections` (often 1,024).
- Route `/v1/client/inbox/stream` to the realtime processes when they are separate from the API. Any node will do: no sticky sessions.

## How it scales

- A worker announces each batch's inbox items (up to 1,000 subscribers, 16 KB) on one Redis pub/sub channel. Every realtime process hears it and drops the subscribers it does not hold. The memory queue uses a bus inside the process.
- Unread counts are read 1,000 subscribers at a time (15 ms with 10 million items), at most once a second.
- A broadcast's events are spread to about 2,000 a second per process, over at most 30 seconds, because every app reads its inbox when told. A change for one user is not held back by it.
- Redis being down costs freshness, never items. When a realtime process has been cut off from Redis, it tells every connected app to read again once it is back. A change whose announcement failed at the sender shows at the app's next read.
- A Redis user with ACLs needs the channel `rezify:rt:<database>:inbox`; without it the realtime process logs an error every few seconds.
