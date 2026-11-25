# Rezify: Core Design

Status: draft for review · 2026-11-25

Rezify is an open source, self-hosted notification platform. A company installs it once and sends push, in-app, email, SMS and chat notifications from many apps and many backend services, configured from a web dashboard. This document covers the core: tenancy, architecture, delivery pipeline, data model, scalability and security. Client SDK internals, the dashboard's screens and the docs site get their own specs.

---

## 1. Goals and non-goals

**Goals**
- One install serves one company: many apps, each with dev and prod environments, called by many backend services.
- Every channel and provider fits one model (subscriber, preference, workflow, template, provider), so a new provider is a plugin, not a core change.
- Transactional sends (OTP, payment) are never delayed by a bulk send.
- A leaked key or a compromised dashboard account can do only bounded damage.
- Runs as one binary for a small install and scales out by role for a large one.

**Non-goals for v1**
- Many companies in one install (SaaS multi-org). A hosted offering, if ever, runs one install per customer.
- Marketing automation beyond workflows (journeys, CRM sync).
- Our own transport to devices. Push always goes through FCM, APNs, Web Push, HMS or another OS vendor channel.

## 2. Release scope

| Release | Channels and providers |
|---|---|
| v1 | Push: FCM (HTTP v1), APNs (direct, HTTP/2, token auth), Web Push (VAPID). In-app inbox (SSE). |
| v2 | Push: HMS, Honor. Email: SMTP, SES, SendGrid, Mailgun, Postmark, Resend. SMS: Twilio, Vonage, SNS, generic HTTP SMS (covers local gateways such as NovoCom). Cross-channel fallback. |
| v3 | Push: Xiaomi, OPPO, vivo, Meizu, Amazon ADM, UnifiedPush. Chat: WhatsApp Cloud API, Telegram, Slack, Discord, Teams, Google Chat. Generic webhook. |

The core in this document is built for all of them from v1. Each OEM channel has its own message classification, daily quota and approval rules, which are verified against the vendor's documentation before that provider is built.

---

## 3. Tenancy and access

```
Install (one company)
 ├── Members           dashboard users, role per app
 ├── App               e.g. BanglaReels, MuslimReels
 │    └── Environment  development | production
 │         ├── Provider credentials (encrypted)
 │         ├── Subscribers, devices, preferences
 │         ├── Templates, workflows, topics
 │         ├── Public app key (client SDKs, not secret)
 │         └── Identity-verification secret
 └── Services          backend callers, each with scoped API keys
```

- No `org` table. Every tenant-owned row carries `env_id` (and `app_id` where useful). All queries are scoped by `env_id` (section 9.6).
- Dev and prod are separate environments: separate credentials, subscribers and templates. APNs sandbox and production tokens differ, and a test send can never reach real users. Templates and workflows can be promoted from dev to prod.
- A subscriber is scoped to one environment. The same person in two apps is two subscribers, because each app has its own user-ID space.
- Member roles per app: `admin`, `editor` (templates, workflows, send from dashboard), `viewer`. One install-level `owner`.

---

## 4. Architecture

One Go binary, `rezify`, with roles. Small installs run `rezify all`. Large installs run each role as its own deployment and scale them separately.

| Role | Job | Scales by |
|---|---|---|
| `api` | Public REST API, client SDK API, dashboard API, embedded dashboard SPA | Request rate. Stateless. |
| `planner` | Turns an accepted notification into delivery batches (audience resolution, fan-out) | Bulk sends |
| `worker` | Runs workflow steps, renders templates, calls providers | Queue depth. One pool per provider. |
| `scheduler` | Delays, digests, fallback timers, scheduled sends, outbox sweeper, retention jobs | Light. Leader-elected. |
| `realtime` | In-app inbox connections (SSE and WebSocket) | Open connections |

**Dependencies:** PostgreSQL (source of truth) and Redis (queues, rate limits, dedupe, pub/sub, caches). ClickHouse is optional for analytics at large scale. Nothing else is required.

```
SDKs ──► api ──► Postgres (notification + outbox, one tx)
                   │
Services ──► api ──┘──► Redis queue ──► planner ──► batch jobs ──► worker pools ──► providers
                                                                       │            (per provider)
                                                     delivery results ◄┘
                                                       ├─► Postgres (bulk write)
                                                       ├─► Redis counters ─► rollups
                                                       └─► realtime (inbox) ──► SDK
```

### 4.1 How other systems connect

| Surface | Direction | Used by | Protocol | Release |
|---|---|---|---|---|
| Public API | In | Backends, dashboard, scripts | REST, HTTP/JSON under `/v1` | v1 |
| gRPC API | In | Backends calling service-to-service | gRPC, gRPC-Web and Connect over HTTP/2, same port | v1 |
| Bulk ingest | In | Backends importing millions of subscribers or devices | gRPC client streaming | v1.x |
| Event stream | Out (client pulls) | Backends behind a firewall that cannot receive webhooks | gRPC server streaming, resumable by event id | v1.x |
| Event webhooks | Out (Rezify pushes) | Backends that want delivery status | HTTPS POST, HMAC-signed | Phase 2 |
| Realtime inbox | Out | Client SDKs | SSE by default, WebSocket for two-way clients | Phase 4 |
| Provider callbacks | In | SMS and email providers (delivery reports, bounces) | HTTPS POST, verified with the provider's signature | v2 |
| Webhook channel | Out | A notification sent to any URL | HTTPS POST, HMAC-signed | v3 |

**One contract for every protocol.**
- **Source of truth:** protobuf (`proto/rezify/v1`, managed with `buf`).
- **Serving:** ConnectRPC serves gRPC, gRPC-Web and Connect from the same handlers. Vanguard transcodes REST onto those same handlers through `google.api.http` annotations.
- **Docs and SDKs:** the OpenAPI document is generated from the protos and drives the REST docs and REST SDKs. A test keeps the router and the contract in sync.
- **Probes:** health probes stay plain HTTP.
- **Spike result:** confirmed on 2026-11-25 by spike 1.1 (`docs/spikes/2026-11-25-api-contract.md`). connect-go v2, Vanguard v0.5.0 (pinned), errors in the `google.rpc.Status` shape.

**One rule set for every protocol.** Business logic lives in a transport-agnostic service layer. A single interceptor applies authentication (the same service API key, sent as `authorization: Bearer` header or metadata), scope checks, rate limits and the audit log to REST and gRPC alike, so no protocol can bypass a check.

**Event webhooks** (Phase 2):
- **Registration:** each environment registers endpoints and picks the events it wants: `notification.accepted`, `delivery.sent`, `delivery.failed`, `delivery.opened`, `device.invalidated`.
- **Body:** `{ "id", "type", "createdAt", "data" }`.
- **Signature:**
  - Headers: `Rezify-Event-Id` and `Rezify-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256(secret, t + "." + body)>`.
  - Receivers reject a timestamp more than 5 minutes off and deduplicate on the event id, which blocks forgery and replay.
- **Secret:** shown once. It rotates with an overlap: during the overlap, both the old and the new secret sign every request.
- **Delivery:**
  - Goes through the queue on its own `webhooks` queue, at least once, with no ordering guarantee.
  - Retries back off for up to 24 hours, then the event is dead-lettered.
  - An endpoint that keeps failing for 3 days is disabled, and the admins are alerted.
  - Every URL passes the egress guard (9.7).
  - The dashboard shows the delivery log and has a replay button.

**Event stream** (v1.x): the same events, served over a gRPC server stream with a resume cursor. Events are retained for 24 hours, so a client that reconnects with its last event id misses nothing within that window.

**Realtime inbox** (Phase 4):
- SSE is the default: it passes through proxies and resumes with `Last-Event-ID`.
- WebSocket serves clients that need two-way traffic, for example marking items read without a separate call.
- Both use the same inbox API and the same identity verification (9.4).

---

## 5. Delivery pipeline

### 5.1 Trigger

`POST /v1/notifications` with a workflow key, the audience, a payload and an optional `idempotencyKey`.

Audience types:
- `subscribers`: up to 1,000 IDs
- `segment`: a saved filter
- `topic`: subscribers who joined a named topic
- `all`: the whole environment

The API:
1. Authenticates the service key and checks its scope.
2. Applies the per-service rate limit.
3. Validates the payload against the per-channel size limits (FCM 4 KB, APNs 4 KB, Web Push about 4 KB after encryption).
4. In one transaction, inserts the `notification` row and an `outbox` row. A unique constraint on `(env_id, idempotency_key)` returns the earlier notification instead of creating a second one.
5. After commit, enqueues the plan job directly and marks the outbox row dispatched. If the enqueue fails or the process dies, the scheduler's outbox sweeper re-enqueues rows still undispatched after 10 seconds. No accepted notification is lost when Redis blips.
6. Returns `202 Accepted` with the notification ID.

### 5.2 Priority lanes

Every queue exists in two lanes: `transactional` and `bulk`. The workflow declares its category, and a service key can be limited to one lane. Workers always drain transactional first, with a reserved share of concurrency, so a 10-million-device broadcast never delays an OTP.

### 5.3 Planning and fan-out

- **Small audience** (1,000 subscribers or fewer): one batch job.
- **Large audience:**
  - The planner walks the audience with keyset pagination on `(env_id, id)` and emits batches of 1,000 subscribers.
  - The audience is fixed at plan time.
  - The planner applies backpressure: it pauses when the batch queue for that environment is deeper than a set limit, so one huge send cannot fill Redis memory.
- **Topic and `all` sends** also fan out through our own device registry by default. That way every token gets a result, invalid tokens are cleaned up, and analytics are exact. FCM's native topic send is an opt-in "fast broadcast" mode for very large Android-only sends. It is documented as having no per-device results.

### 5.4 Step execution (worker)

For each batch, the worker loads all subscribers, devices and preferences with one query per table. For each subscriber and channel step it:

1. Applies preferences: subscriber × category × channel opt-out.
2. Applies quiet hours and timezone rules. A blocked send is deferred to the scheduler, not dropped.
3. Applies the frequency cap per subscriber per category, using a Redis counter.
4. Renders the template for the subscriber's locale. The fallback chain is `bn-BD` → `bn` → the environment's default locale.
5. Routes to devices. A device can hold several push identities (FCM, HMS, ...). The routing policy picks the primary and keeps the others as fallback.
6. Writes a delivery job to the provider's queue.

### 5.5 Provider workers

- **Bulkhead:** each provider type has its own worker pool and queue. A slow HMS endpoint cannot starve FCM.
- **Connection reuse:** long-lived HTTP/2 clients per credential. APNs and FCM both multiplex many requests on one connection.
- **Rate limit:** a token bucket per credential, kept in Redis so it holds across all worker replicas. It is configured from the provider's quota (FCM's default is about 600k messages per minute per project; this is to be confirmed per project).
- **Circuit breaker** per credential:
  - An auth or credential failure opens it immediately, pauses that provider for that environment, alerts the admins, and leaves jobs queued.
  - Repeated 5xx responses open it for a cool-down.
- **Error classes:**

| Class | Examples | Action |
|---|---|---|
| Retryable | 429, 5xx, timeout | Exponential backoff with jitter, honors `Retry-After`. Max attempts per category. Then dead-letter. |
| Invalid recipient | FCM `UNREGISTERED`, APNs 410, Web Push 404/410 | Deactivate that device identity. No retry. |
| Bad request | Payload too large, bad field | Fail the delivery. Count it per template so the dashboard can show broken templates. |
| Credential | 401/403 from provider | Open the circuit, alert. |

- **Dedupe:** queues are at-least-once. Before calling a provider, the worker sets `dedupe:{notification}:{step}:{device}` in Redis with `SET NX` and a TTL. A redelivered job skips devices already sent. There is a tiny window (crash between provider accept and dedupe write) where FCM can deliver twice. This is documented.

### 5.6 Delays, digests and fallback

- **Delay steps and scheduled sends** use a Redis sorted set keyed by due time. The leader `scheduler` moves due jobs into the queue. Durable state for each pending step is in Postgres, so a Redis loss only delays these jobs, it does not drop them.
- **Digest** collects events for the same subscriber and workflow during a window, then sends one message.
- **Fallback** (v2), for example "push, then SMS if not opened in 10 minutes": the scheduler arms a timer. An open event from the SDK cancels it. When it fires, the next channel step runs.

### 5.7 Results

- Workers buffer results and write them in bulk (`COPY` into a staging table, then insert) every second or every 1,000 rows.
- Counters (sent, delivered, failed, by provider and error class) go to Redis and are rolled up to Postgres every minute.
- Opens and clicks come from the SDKs through the client API.

---

## 6. Data model (core tables)

All IDs are UUIDv7: time-ordered and friendly to B-tree indexes. All tenant tables carry `env_id`.

```
apps(id, name, created_at)
environments(id, app_id, kind[development|production], public_key, idv_secret_enc,
             default_locale, settings jsonb)
members(id, email, password_hash, totp_secret_enc, status)
member_roles(member_id, app_id, role)
services(id, name, created_at)
api_keys(id, service_id, prefix, key_hash, scopes jsonb, env_ids uuid[],
         lane, expires_at, last_used_at, revoked_at)
provider_credentials(id, env_id, provider, enc_blob, key_version, fingerprint,
                     status, rate_limit jsonb)

subscribers(id, env_id, external_id, locale, timezone, attributes jsonb, email, phone,
            created_at, deleted_at)
  unique (env_id, external_id)
  gin (attributes jsonb_path_ops)
devices(id, env_id, subscriber_id, platform, provider, token, app_version,
        manufacturer, last_seen_at, active)
  unique (env_id, provider, token)
  index  (env_id, subscriber_id) where active
preferences(env_id, subscriber_id, category, channel, enabled)
topics(id, env_id, key) · topic_members(topic_id, subscriber_id)

templates(id, env_id, key, channel, version, locales jsonb, status)
workflows(id, env_id, key, category, lane, steps jsonb, version, status)
segments(id, env_id, key, filter jsonb)

notifications(id, env_id, workflow_id, service_id, audience jsonb, payload jsonb,
              idempotency_key, status, created_at)        PARTITION BY RANGE (created_at) monthly
outbox(notification_id, dispatched_at)
deliveries(id, env_id, notification_id, step, subscriber_id, device_id, channel,
           provider, status, error_class, provider_msg_id, attempts, ts)
                                                           PARTITION BY RANGE (ts) daily
delivery_stats(notification_id, step, channel, provider, sent, delivered, opened,
               failed, invalid, bucket_minute)
inbox_items(id, env_id, subscriber_id, notification_id, content jsonb, read_at,
            archived_at, created_at)                        PARTITION BY RANGE (created_at) monthly
webhook_endpoints(id, env_id, url, events text[], secret_enc, prev_secret_enc,
                  prev_secret_expires_at, status, failing_since)
webhook_deliveries(id, env_id, endpoint_id, event_id, status, attempts, last_status_code,
                   ts)                                      PARTITION BY RANGE (ts) daily
audit_log(id, actor_type, actor_id, action, target, env_id, ip, at, meta jsonb)  append-only
```

- **Retention:** `deliveries` keeps 30 days by default. Old partitions are dropped, not deleted row by row. `notifications` and `inbox_items` keep 13 months. All periods are configurable per environment.
- **Segments:**
  - A segment filter is a JSON tree using only allowed operators (`eq`, `in`, `gt`, `lt`, `exists`, `contains`) on attributes and known columns.
  - It compiles to parameterized SQL. User input never builds SQL text.
  - The dashboard shows an estimated size before sending.

---

## 7. Scalability

### 7.1 Targets (to be proven by load tests before v1)

| Metric | Target |
|---|---|
| Transactional accept → provider hand-off | p99 < 1 s at 2k triggers/s |
| Broadcast throughput | 1M devices in under 5 min on 4 workers, bounded by provider quota |
| Devices per environment | 50M without schema change |
| API | 5k req/s per `api` node for token registration |
| Inbox | 50k open SSE connections per `realtime` node |

### 7.2 How each layer scales

| Layer | Approach |
|---|---|
| `api` | Stateless, horizontal behind any load balancer. Hot reads (key lookup, environment config, credential metadata) cached in-process with a short TTL and invalidated through Redis pub/sub. |
| Fan-out | Keyset pagination with batched queries per 1,000 subscribers. No N+1. No per-device rows in the queue for planning. |
| Providers | Bulkheaded pools, HTTP/2 reuse, global token buckets, so throughput grows with workers up to the provider's quota. |
| Postgres | Partitioned high-volume tables, bulk writes, partial indexes, PgBouncer in transaction mode, read replicas for dashboard and analytics reads. Writes per send are O(batches), plus bulk delivery rows. |
| Redis | Single primary for v1, with queue memory bounded by planner backpressure. Redis Cluster support (hash-tagged keys per environment) is planned for v2. |
| Analytics | Postgres rollups by default. Optional ClickHouse sink for installs above about 100M deliveries per month. |
| `realtime` | Each node subscribes to Redis pub/sub channels for the subscribers it holds. No sticky sessions. The SDK reconnects with `Last-Event-ID` and the server replays missed items from `inbox_items`. |

### 7.3 Load testing

- The repo ships **fake FCM, APNs and Web Push servers**. They have configurable latency and error rates, can inject `UNREGISTERED` responses, and enforce 429 limits. They serve the provider contract tests and the load tests. Load tests never call real providers.
- k6 scenarios at 2k, 20k and 50k:
  - token registration,
  - transactional trigger,
  - broadcast fan-out,
  - inbox connections.
- Each scenario asserts zero lost notifications, exact row counts, and latency targets.
- Run `EXPLAIN ANALYZE` on every fan-out and analytics query at 10M rows.

---

## 8. Reliability

- **At-least-once** everywhere, with idempotent consumers. Notification and step state changes are conditional updates (`UPDATE … WHERE status = 'planning'`), so a duplicate job is a no-op.
- **Outbox sweeper:** no accepted notification is lost (5.1).
- **Dead-letter queue** per provider. Items can be inspected and replayed from the dashboard.
- **Graceful shutdown:** stop pulling, finish in-flight jobs up to a deadline, nack the rest.
- **Leader election** for `scheduler` uses a Postgres advisory lock. Only one instance moves timers.
- **Migrations:** embedded, run with `rezify migrate`. Expand-then-contract only, so old and new binaries can run side by side during a rolling deploy.

---

## 9. Security

### 9.1 Threat model

| Threat | Main control |
|---|---|
| Leaked service API key spams millions | Scoped keys (9.3), per-key rate limits and daily caps, approval rule for large sends (9.8) |
| Attacker uses the public app key to impersonate a user and read their inbox or hijack their push | Identity verification (9.4) |
| Dashboard account takeover | Argon2id, TOTP/WebAuthn, OIDC SSO, session controls (9.5) |
| Database dump exposes provider credentials | Envelope encryption with a key outside the database (9.2) |
| One app reads another app's data | Scope enforcement in the data layer, plus Row-Level Security (9.6) |
| SSRF through webhook URLs or remote images | Egress guard (9.7) |
| Forged or replayed event webhooks | HMAC signature over timestamp and body, 5-minute window, event-id dedupe (4.1) |
| A protocol that skips a check | One interceptor for REST and gRPC; per-route authorization tests run against both (4.1) |
| Template injection or XSS in the dashboard or email | Sandboxed templates, contextual escaping (9.7) |
| Compromised release or dependency | Signed builds, SBOM, vulnerability scanning (9.10) |

### 9.2 Provider credentials

- **Envelope encryption.** Each credential gets its own random 256-bit data key (AES-256-GCM). That data key is encrypted with the key-encryption key (KEK). The KEK comes from:
  - a file or environment variable (default),
  - AWS KMS, GCP KMS, or HashiCorp Vault.
- Every row stores `key_version`. `rezify keys rotate` re-wraps data keys under a new KEK without downtime.
- **Write-only.** After upload, the API never returns a credential. The dashboard shows a fingerprint (for example the FCM project ID and key ID, or the APNs Key ID and Team ID) and a "test send" button.
- Decrypted credentials live only in worker memory. They never appear in logs, errors or metrics.

### 9.3 Service API keys

- **Format:** `rzf_live_` or `rzf_test_` + 32 random bytes in base62. A live key may only cover production environments and a test key only development ones, so a test key can never reach real users (built in Phase 1.4). The prefix makes leaked keys easy to find with secret scanners (we register the pattern with GitHub secret scanning).
- **Storage:** only the SHA-256 hash is stored, which is safe for high-entropy keys. The full key is shown once. Comparison is constant-time.
- **Scope:** environments, permissions (`notifications:send`, `subscribers:write`, `subscribers:read`, `templates:write`, `analytics:read`), lane (`transactional` / `bulk`), optional IP allowlist, optional expiry.
- **Rotation:** create a new key, use both during an overlap, then revoke the old one. `last_used_at` is shown so stale keys can be removed.

### 9.4 Client SDK and identity verification

- The public app key only identifies the environment. On its own it can:
  - register an anonymous device,
  - report opens,
  - read the inbox of a verified subscriber only.
- **Identity verification:** the developer's backend signs the subscriber's `external_id`. It can use HMAC-SHA256 with the environment's IDV secret, or a short-lived JWT (EdDSA/RS256) from the developer's own key, which Rezify validates through a configured JWKS URL. **This is required in production environments** and can be relaxed in development only.
- Client endpoints are rate-limited per IP and per device. Responses never reveal whether a given subscriber ID exists.

### 9.5 Dashboard

- **Login:** passwords hashed with Argon2id. TOTP and WebAuthn second factors, with an owner switch to require them. OIDC SSO (Google, GitHub, Keycloak, any OIDC provider).
- **Sessions:**
  - `HttpOnly`, `Secure`, `SameSite=Lax` cookies, short idle timeout,
  - members can revoke their sessions, the owner can revoke anyone's,
  - CSRF tokens on state-changing requests,
  - strict Content-Security-Policy on the embedded SPA.
- **Brute force:** login rate limit per account and per IP, with progressive delays.
- **RBAC:**
  - Enforced on the server for every route, and denied by default.
  - A route without a declared permission fails a CI check.
  - Every route has an authorization test for each role.

### 9.6 Tenant isolation

- **Primary control:** the repository layer takes a mandatory `Scope{EnvID}` argument. No query function exists without it. sqlc-generated queries all have `env_id = $1`.
- **Defense in depth:** Postgres Row-Level Security with `FORCE` on tenant tables, policies with `USING` and `WITH CHECK`. Each transaction sets `set_config('rezify.env_id', ..., true)`, which is transaction-local, so it works with PgBouncer transaction pooling. Rezify refuses to start as a superuser or `BYPASSRLS` role, since those skip RLS (built in Phase 1.3).
- **Tests:** integration tests create two environments and prove that every endpoint refuses cross-environment access.

### 9.7 Input, templates and egress

- **Request validation:** strict JSON schemas, unknown fields rejected, body size limits per endpoint, per-channel payload limits checked before queueing.
- **Templates:** a logic-less engine (variables, conditionals, loops, filters; no code execution, no file or network access) with a render-time limit. Email HTML is auto-escaped by context. Subscriber data is always data, never template source.
- **Egress guard** for every outbound URL that comes from a user (webhook provider, image fetch for email inlining, JWKS URL):
  - resolve DNS once and connect to that IP, which blocks DNS rebinding,
  - block private, loopback and link-local ranges and cloud metadata addresses,
  - optional allowlist,
  - timeouts and response size caps.

### 9.8 Abuse limits

- Per-key and per-environment rate limits, and a daily send cap per environment (owner-configurable).
- **Large-send approval:** sends to more than N recipients (default 100k) from the dashboard, or from a key without the `bulk:unrestricted` scope, need a second member to approve.
- Kill switch: an owner can pause all sends for an environment immediately.

### 9.9 Audit and privacy

- **Audit log:** append-only. The runtime role owns no tables and holds only `SELECT`/`INSERT` on `audit_log`, and triggers block changes even for the owner. Migrations run as a separate owner role (built in Phase 1.4, `docs/operations/database-roles.md`). It records:
  - every credential, key, member, role, template, workflow and settings change,
  - every dashboard send,
  - every large-send approval,

  with actor, IP and time. Secrets are never logged.
- **Privacy:**
  - Device tokens, emails and phones are treated as personal data and are not written to logs.
  - `DELETE /v1/subscribers/{id}` removes the subscriber, devices, preferences and inbox items, and anonymizes delivery rows.
  - Retention periods are configurable per environment.
- TLS is expected in front of `api` and `realtime`. The docs give reverse-proxy examples. Connections to Postgres and Redis support TLS.

### 9.10 Supply chain and disclosure (open source)

- Releases built with goreleaser, signed with cosign, with an SBOM (SPDX) for each release.
- Container image on a distroless base, running as non-root with a read-only filesystem.
- CI runs `govulncheck`, `gosec`, dependency review, `npm audit` for the dashboard, and secret scanning. Dependabot keeps Go modules and GitHub Actions current with a 14-day cooldown (built into GitHub, no app to install). Every action is pinned to a commit SHA.
- `SECURITY.md` explains private disclosure through GitHub Security Advisories, with a 90-day disclosure window.

---

## 10. Observability

- **Metrics:** Prometheus at `/metrics`:
  - queue depth and age per lane and provider,
  - sends and errors by provider and error class,
  - provider latency,
  - circuit state,
  - fan-out progress.
- **Tracing:** OpenTelemetry traces from trigger to provider call, with the notification ID as a span attribute.
- **Logs:** structured JSON, with no personal data and no secrets.
- **Alerts:** built-in sinks (Slack, Telegram, email, webhook) for credential failures, open circuits, queue lag over a threshold, and dead-letter growth.
- **Health:** `/healthz` (process) and `/readyz` (Postgres, Redis, migrations current).

---

## 11. Technology

| Area | Choice | Why |
|---|---|---|
| Language | Go | Single static binary, cheap concurrency for I/O fan-out, low memory per node |
| HTTP | `net/http` + chi | Standard library first, small router |
| API contract | Protobuf as the source of truth (`buf`), ConnectRPC for gRPC/gRPC-Web/Connect, Vanguard for REST, generated OpenAPI 3.0.3 for docs (4.1) | One contract for every protocol, so they cannot drift. Confirmed by spike 1.1; Phase 0 hand-writes OpenAPI only for the health probes |
| Database access | pgx + sqlc | Type-safe SQL, no ORM, full control of every query plan |
| Migrations | goose (embedded) | Simple up/down SQL, runs from the binary |
| Queue | Pluggable `queue.Driver`, selected by `REZIFY_QUEUE_DRIVER`. v1: `redis` (`internal/queue/redisqueue`, Redis 6.2+: Redis Streams with one consumer group per lane, a per-delivery deadline set, and every state change in one Lua script; see `docs/plans/2026-11-25-phase-1.2-redis-queue.md`). v1.x: `nats` (JetStream). Later, optional: `postgres`. | Redis is already required, and our own driver gives full control of lanes, delay, ack and claim. asynq was rejected: one release in the 22 months before 2026-11, 292 open issues. JetStream adds native clustering, redelivery and dedupe for very large installs. |
| Dashboard | React + TypeScript + Vite, embedded with `go:embed` | Largest contributor pool |
| Load tests | k6 + in-repo fake provider servers | Repeatable, no real provider traffic |
| Tests | Go tests, testcontainers (Postgres, Redis), Playwright for the dashboard | Real dependencies in integration tests |

**Repository layout**

```
rezify/
  cmd/rezify/            main, role flags
  internal/
    api/  planner/  worker/  scheduler/  realtime/
    channel/push/{fcm,apns,webpush,hms}/  channel/inapp/  channel/email/...  (plugins)
    store/ (sqlc)   queue/   crypto/   auth/   template/   ratelimit/   egress/
  migrations/
  openapi/rezify.yaml
  dashboard/             React app
  sdks/                  client SDKs (separate repos later if needed)
  test/fakeproviders/  test/load/
  docs/
```

**Provider plugin contract**

```go
type Provider interface {
    Kind() string                         // "fcm", "apns", ...
    Capabilities() Capabilities           // image, buttons, silent, ttl, category, maxPayload
    ValidateCredential(ctx, Credential) error
    Send(ctx context.Context, cred Credential, batch []Message) []Result
}
// Result.ErrorClass ∈ {none, retryable, invalid_recipient, bad_request, credential}
```

Every provider passes the same contract test suite against its fake server.

---

## 12. Open source foundation

- **Ownership:** personal project. Built on the owner's own time and accounts. BanglaReels and MuslimReels are users, not owners.
- **Name:** **Rezify** (Reza + notify), `rezify` everywhere. Renamed from the working name "Rusher" on 2026-11-25. Checked 2026-11-25:

| Registry | Name | Status |
|---|---|---|
| GitHub | org `rezify-labs` | Created 2026-11-25. `rezify` is reserved by GitHub (retired name, invisible to the API). Repo: `github.com/rezify-labs/rezify` |
| Go module | `github.com/rezify-labs/rezify` | Follows the org |
| npm | org and scope `@rezify-labs` (created 2026-11-25); unscoped `rezify` | Scope owned. `rezify` is still free and is kept for the CLI package |
| pub.dev | `rezify` | Free. A verified publisher needs a domain |
| PyPI | `rezify` | Free |
| CocoaPods | `Rezify` | Free |
| Docker Hub | `rezify` | Taken. Publish to `ghcr.io/rezify-labs/rezify` |
| Maven Central | `io.github.rezify-labs` | Available through GitHub verification. A custom group needs a domain |
| Domain | | Not checked yet |

  Only a few zero-star GitHub repos use the word (for example an AI resume builder). Brand line: "Rezify, open source notification infrastructure".
- **License (confirmed 2026-11-25):**
  - Server under AGPL-3.0, so a hosted fork must share its changes.
  - SDKs under Apache-2.0, so they can be embedded in any app, closed or open.
  - Contributors sign a CLA through the CLA Assistant bot, which keeps dual licensing possible later.

**Ships with v0.1:** `README` with a five-minute quickstart, `CONTRIBUTING.md`, `CODE_OF_CONDUCT.md`, `SECURITY.md`, issue and PR templates, CI, semantic versioning and a `CHANGELOG`.

---

## 13. Roadmap

| Phase | Output |
|---|---|
| 0. Foundation | Decisions in section 12, repo skeleton, CI, OpenAPI skeleton, fake provider servers, `queue.Driver` interface and its contract test suite |
| 1. Core | API contract spike (protobuf + ConnectRPC + Vanguard), Redis Streams queue driver passing `queuetest`, then tenancy, members and roles, services and keys, credential encryption, subscribers and devices, trigger API, outbox, planner, worker, FCM, APNs, Web Push, retries, dedupe, token cleanup, audit log |
| 2. Dashboard v1 | Setup wizard (credential upload and test send), compose and send, templates with locales, subscriber search, delivery stats, keys and members, event webhooks with delivery log and replay |
| 3. SDKs v1 | Android, iOS, Web, Flutter, React Native: registration, identity verification, opens, OEM battery guidance (Android) |
| 4. In-app inbox | `realtime` with SSE and WebSocket, inbox API, web and mobile inbox components |
| 5. Dogfood | BanglaReels and MuslimReels on Rezify next to OneSignal, compare delivery, then cut over |
| 6. v1.0 | Load-test targets met, security review done, docs site, public release |
| Then | gRPC bulk ingest and event stream, v2 and v3 channels (section 2), workflows with fallback and digest, segments UI, ClickHouse sink, Redis Cluster |

## 14. Open questions

1. CLA text and CLA Assistant setup (Phase 0).
2. Large-send approval default threshold (proposed 100k).
3. Is SMTP enough for email in v2, or are API providers needed at the same time?
4. Will hosted Rezify ever be offered? AGPL plus a CLA keeps that option open.
5. ~~API source of truth~~: resolved 2026-11-25, protobuf (spike 1.1).
