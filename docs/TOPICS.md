# Documentation topics

The register of everything that will need user-facing documentation. It records:

- what each feature is;
- where it lives in the code;
- which settings it reads;
- the decisions an operator or developer must know.

When the docs site is written, start here instead of auditing the codebase.

**Rule:** every change that adds or alters behaviour updates this file in the same PR (see `CLAUDE.md`).

Status: ✅ built and merged · 🚧 in an open PR · 📋 planned

---

## 1. Operator guide (installing and running Rezify)

### 1.1 Configuration reference ✅
All settings are `REZIFY_*` environment variables, validated at start-up. Every problem is reported at once, and errors name the variable but never echo its value. Code: `internal/config/config.go`.

| Variable | Default | Meaning |
|---|---|---|
| `REZIFY_HTTP_ADDR` | `127.0.0.1:8080` | Listen address. Anything beyond loopback needs TLS or `REZIFY_TLS_BEHIND_PROXY=true` (1.6) |
| `REZIFY_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `REZIFY_QUEUE_DRIVER` | `redis` | `redis` or `memory` (one process only, for tests and local runs; loses jobs on restart) |
| `REZIFY_REDIS_URL` | | `redis://` or `rediss://`; required for the redis driver |
| `REZIFY_DATABASE_URL` | | Runtime role (owns nothing). Without it only health probes are served |
| `REZIFY_MIGRATION_DATABASE_URL` | | Owner role, used only by `rezify migrate` |
| `REZIFY_MASTER_KEYS` / `REZIFY_MASTER_KEYS_FILE` | | `version:base64key[,…]`, current first; never both |
| `REZIFY_SHUTDOWN_TIMEOUT` | `30s` | Grace period for in-flight requests on SIGTERM |
| `REZIFY_TLS_*` | | See 1.6 |
| `REZIFY_TRUSTED_PROXIES` | | Proxies whose `X-Forwarded-For` is believed (IPs or CIDRs, or `none`); required with `REZIFY_TLS_BEHIND_PROXY=true`. See 1.10 |
| `REZIFY_RATE_LIMIT_PER_IP` | `2000,4000` | `RATE,BURST` or `off`. See 1.10 |
| `REZIFY_RATE_LIMIT_AUTH_FAILURES` | `2,20` | `RATE,BURST` or `off`. See 1.10 |
| `REZIFY_RATE_LIMIT_PER_KEY` | `1000,2000` | `RATE,BURST` or `off`. See 1.10 |
| `REZIFY_RATE_LIMIT_PER_DEVICE` | `0.2,10` | Client SDK calls per push token. See 2.4 |
| `REZIFY_RATE_LIMIT_INBOX` | `1,30` | In-app inbox calls per subscriber. See 2.14 |
| `REZIFY_REALTIME_MAX_STREAMS` / `_REALTIME_MAX_STREAMS_PER_IP` | `20000` / `1000` | Open inbox streams per process (about 40 KB each), and per client address. See 2.14 |
| `REZIFY_WEBHOOK_ALLOW_PRIVATE` | `false` | Development and tests only: lets webhook endpoints use plain `http` and private or loopback addresses (2.6) |
| `REZIFY_TEST_PROVIDER_URL` | unset | Load tests only: points FCM, HMS, Xiaomi, OPPO, vivo and Honor at fake providers. Loopback addresses only; `serve` warns while it is set |
| `REZIFY_RATE_LIMIT_CLIENT_PER_IP` / `_CLIENT_AUTH_FAILURES` / `_CLIENT_PER_ENV` | `10,100` / `10,100` / `1000,10000` | Client SDK limits, kept apart from the server API's. See 2.4 |
| `REZIFY_RATE_LIMIT_DASHBOARD_PER_IP` / `_DASHBOARD_LOGIN_FAILURES` / `_DASHBOARD_MEMBER_FAILURES` / `_DASHBOARD_ACCOUNT_FAILURES` | `20,200` / `0.1,10` / `0.02,5` / `0.2,50` | Dashboard calls per address; sign-in attempts and TOTP codes per address and per account and address; failed ones per account from every address (the names keep "failures" for the limits' purpose). See 2.7 |

### 1.2 Roles and process layout ✅
- **Command:** `rezify serve --roles api,planner,worker,scheduler,realtime` (or `all`).
- **What runs today:** `api`, `planner`, `worker` (batch and provider steps), `scheduler` and `realtime` (live inbox, 2.14). Every role but `api` needs `REZIFY_DATABASE_URL`.
- **Worker (batch step, spec 5.4):**
  - Each batch loads its subscribers and their active devices with one query each, and picks each subscriber's message by locale.
  - It reads devices 2,000 at a time, without tokens, and queues delivery jobs of up to 500 devices on each provider's own queue (`deliver.<provider>`, e.g. `deliver.fcm`, `deliver.apns`, `deliver.webpush`, `deliver.hms`), in the notification's lane.
  - **Job contents:** device ids and message keys only. No tokens, and no message text (the provider worker reads that from the notification).
  - **Unique keys** hash a job's device ids, so a retried batch never drops a device. A duplicate is possible, and the 1.7 per-device dedupe absorbs it.
  - **Mismatch:** a batch whose kind does not match the stored audience is refused.
- **Worker (provider step, spec 5.5):** it sends FCM, APNs, Web Push, HMS, Xiaomi, OPPO, vivo, Honor and UnifiedPush. It needs `REZIFY_MASTER_KEYS` to open credentials, and refuses to start without them.
  - Each device is deduplicated per notification: a 2-minute in-flight claim owned by its job (and inherited by retries), then 24 hours (Redis, or memory with the memory queue). No send starts within 30 s of a job's deadline.
  - Invalid tokens are deactivated; retryable devices are sent again as new jobs, up to 5 sends.
  - Outcomes go to `deliveries` in one statement per job.
  - Guide: `docs/operations/providers.md`.
  - **Preferences** ✅ (2.1b): a workflow's notification skips subscribers who opted out of its category; each such phone is recorded `skipped` / `preference`. One query per batch (`ListOptedOut`, partial index `preferences_opted_out`). Critical workflows and inline content (no category) are not filtered. A batch delivered twice records its skipped phones twice, so `skipped` can over-report after a redelivery. Migrating 00018 down leaves `skipped` rows behind its narrower check (NOT VALID): delete them before validating.
  - **Frequency caps** ✅ (2.1c): a workflow with `frequency_cap {count, window_seconds}` sends a category to one subscriber at most `count` times in any `window_seconds` (sliding, exact). Subscribers at the cap are recorded `skipped` / `frequency_cap`, not delayed. Counted per subscriber and category across every capped workflow of the category, each against its own window; uncapped workflows neither count nor are limited. Only subscribers with an active device that a provider worker sends for, who did not opt out, are counted. Checked in one Redis Lua call per device page (one per batch in practice); a redelivered batch decides the same way (the notification id is the counter entry). Counters: `internal/freqcap`, Redis keys `rezify:cap:s:…`, one sorted set per subscriber and category (about 180 bytes), at most 100 entries, kept after each write for the longest window the category has ever used (`rezify:cap:w:…`, one key per category, never expires), so a short-window send stays visible to a longer window. A cap edited to a longer window does not see sends older than the category's previous longest window. In memory with the memory queue; that one evicts a tenth of its 1M counters when full, which can let those subscribers past their cap. The cap is copied into the notification when it is accepted. Critical workflows cannot have one. A subscriber counts when admitted, even if every send to them then fails. A batch redelivered after a refused subscriber's window has passed decides afresh and may then send to them (both outcomes are recorded). Redis Cluster: not supported yet (one call names many keys). Migration 00019 (NOT VALID check as in 00018; before validating after a down migration, delete `skipped` / `frequency_cap` rows). Guide: `docs/operations/frequency-caps.md`.
  - **Quiet hours** ✅ (2.1d): a bulk send to a subscriber inside their quiet hours (wall-clock minutes in their timezone, DST followed; `internal/quiethours`) is not sent now: the subscriber is written to `held_sends`, one row per notification, batch and due minute, in one statement per batch (`InsertHeldSends`), read from the batch's own subscriber query. Transactional and critical sends are never held. The scheduler (`SweepHeld`, every 10 s, 500 rows per environment at a time) claims due rows and queues each as a held batch (unique key `held:<row>`); the worker sends it (preferences and caps apply, quiet hours do not) and deletes the row. A redelivered batch adds to the rows it wrote before (a subscriber who became quiet between attempts is not dropped). A claim whose job could not be queued is given back; one older than 10 minutes with its row still present is taken again. A row whose notification is gone, cancelled or failed is dropped when released; maintenance drops rows two days past due (logged as an error). Sends without a lane are bulk, so they can be held. The due time is the first minute the local clock is outside the window, walked across zone changes with `ZoneBounds`, so a gap or a repeated hour ends the window when the clock jumps past it. `GetNotification` reports `held` (subscribers waiting). A missing or unknown timezone is UTC (the APIs refuse unknown ones). Migration 00020: subscriber columns (NOT VALID check, `lock_timeout` 5 s) and `held_sends` (forced RLS). Guide: `docs/operations/quiet-hours.md`.
- **Database pool:** up to 32 connections per process (pgx's default was 8 here and starved the load tests), unless `REZIFY_DATABASE_URL` sets `pool_max_conns`. Keep processes × 32 under PostgreSQL's `max_connections` (100 by default), or put PgBouncer in transaction mode in front. Guide: `docs/operations/database-roles.md`.
- **Provider jobs:** 64 at once per provider per process, a transactional job being one device; sends are bounded per provider across jobs (256). Devices a job could not start before its deadline keep their attempt (up to 10 deferrals).
- **Planner backpressure** also pauses while the provider queues together hold 20,000 jobs.
- **Devices per subscriber:** at most 100 stay active through the server API, and 20 through the client API. Registering more deactivates the least recently seen. Every role serves `/healthz` and `/readyz`, and a role that fails stops the process.
- **Planner:**
  - It needs the database. Any number of instances can run it.
  - Each delivery of a plan job claims its notification with a 2-minute lease under its own token, so two plan jobs (or two deliveries in one process) never fan out twice. A dead planner is replaced.
  - An `all` audience becomes batches of 1,000 subscribers by id range, fixed at the last subscriber that existed when planning started. A subscriber list becomes one batch.
  - Progress is saved per batch, and each batch's end is saved before it is queued, so a resumed planner queues the same range.
  - **No waiting inside a job:** on any error, on backpressure (10,000 jobs or more in the `batch` queue) and near its 10-minute deadline, a planner releases the lease at once. Errors are retried by the queue; paused notifications are re-queued by the scheduler. Waiting costs no planner slot and no attempt.
  - **Backpressure applies to `all` sends only.** List sends (one batch, often OTPs) are never held back.
- **Scheduler:**
  - It needs the database.
  - Any number of instances can run it. One leads, through a lease row (`leader_leases`, 15 s, renewed before every task), which works through any pooler including PgBouncer in transaction mode. Another instance takes over within about 20 s if the leader dies.
  - While leading, it sweeps the outbox every 2 s. Every hour it keeps notification partitions 3 months ahead and delivery partitions 7 days ahead, drops notification months older than 13 and delivery days older than 30, and prunes idempotency keys older than 24 h.
  - **Stalled-plan backstop:** every 30 s it re-queues notifications nobody is planning: accepted or paused, past their lease, older than 1 minute. Notifications still unplanned after 7 days are marked `FAILED`. This recovers planners that died, paused plans, and plan jobs that were lost or dead-lettered.
- **Queue:** `REZIFY_QUEUE_DRIVER=memory` keeps jobs inside one process. With a database configured, Rezify refuses to start unless that process runs every role (`--roles all`).
- **Code:** `internal/cli/roles.go`, `serve.go`, `internal/scheduler`. Spec section 4.

### 1.3 Database setup and roles ✅
- **Two roles:** an owner that migrates, and a runtime role (member of `rezify_runtime`) that owns nothing.
- **Start-up refuses** a superuser, a `BYPASSRLS` role, any role that owns tables, or any role that can create objects in a schema. PostgreSQL ≤ 14 grants CREATE on `public` to everyone: revoke it.
- Step-by-step setup: `docs/operations/database-roles.md`.
- **Code:** `internal/store/store.go` (`Open`, `OpenMigrator`), `migrations/00003_runtime_role.sql`.
- **Migrations:** `rezify migrate` runs them under an advisory lock, so it is safe from several instances.
- **Supported versions:** PostgreSQL 17 is the tested minimum.

### 1.4 Master keys and rotation ✅
- **What they protect:** envelope encryption for provider credentials and the TLS cache.
- **Commands:** `rezify keys generate` and `rezify keys rotate`.
- **Runbook:**
  1. Put the new key first in the key list.
  2. Restart **every** instance.
  3. Run `rezify keys rotate`.
  4. Run it again and confirm it reports 0.
  5. Remove the old key.
- **What `keys rotate` re-wraps:** provider credentials, the TLS cache, identity verification secrets and members' TOTP secrets.
- **Code:** `internal/secrets`, `internal/credentials` (`Rotate`), `internal/tlsserve/acme.go` (`DBCache.Rotate`), `internal/idv` (`Rewrap`), `internal/cli/keys.go`.
- **Docs:** `docs/operations/database-roles.md#master-key-rotation`.

### 1.5 Bootstrap without the dashboard ✅
- `rezify admin create-app NAME` creates development and production environments, each with a public key.
- `rezify admin create-service NAME` creates a service.
- `create-key SERVICE ENV SCOPES [EXPIRES_IN]` issues a key and shows it once.
- `revoke-key ID` revokes a key.
- `idv-secret ENV [GRACE]` issues an identity verification secret, shown once. The previous secret keeps working for the grace period. ✅
- `idv-required ENV true|false` relaxes verification, for development environments only. ✅
- `set-credential ENV fcm FILE` stores an FCM service account, sealed, and prints only its project and account. The other providers take the same command (2.5). ✅
- The dashboard's credential upload refuses the app's `google-services.json` for FCM with a message that names it and says where the service account key is (Firebase console, Project settings, Service accounts); other bad files get the generic message. Neither quotes the file.
- `create-owner EMAIL` creates a dashboard owner; `reset-password EMAIL` and `reset-totp EMAIL` recover a member. Passwords are read from stdin, never from arguments, and both resets end the member's sessions. ✅ (2.7)
- All of these are audited. Code: `internal/cli/admin.go`.

### 1.6 TLS ✅
`REZIFY_TLS_MODE`:

| Mode | Needs |
|---|---|
| `off` (default) | Loopback only, unless `REZIFY_TLS_BEHIND_PROXY=true` |
| `file` | `REZIFY_TLS_CERT_FILE`, `REZIFY_TLS_KEY_FILE`; renewed files are picked up within a minute without a restart; a broken renewal keeps the old certificate |
| `acme` | `REZIFY_TLS_DOMAINS` (plain host names), `REZIFY_TLS_ACME_ACCEPT_TOS=true`, database + master keys; optional `REZIFY_TLS_ACME_EMAIL`, `REZIFY_TLS_ACME_DIRECTORY` (https). Uses TLS-ALPN-01, so Rezify must answer on **port 443** for the domains. Certificates are shared by all instances via the database, sealed |

- **Policy:** TLS 1.2+ (1.3 preferred) and AEAD ciphers only on 1.2. HTTP/2 is negotiated through ALPN, which gRPC needs.
- **HSTS:** `max-age=63072000`, without `includeSubDomains`.
- **ACME limits:** handshakes for unknown names are refused before any certificate or database work. Entries that cannot be opened are re-issued. Instances that start at the same moment each order once. With more than about 3 instances, terminate TLS at the load balancer to stay inside the CA's rate limits.
- **Container image:** sets `REZIFY_HTTP_ADDR=:8080` and refuses to start until TLS or a proxy (with `REZIFY_TRUSTED_PROXIES`) is declared.
- **Code:** `internal/tlsserve`, `internal/config` (`loadTLS`), `internal/cli/serve.go` (`tlsConfig`), `migrations/00005_tls_cache.sql`.

### 1.7 Health and readiness ✅
- `/healthz` is liveness and checks no dependencies.
- `/readyz` checks the database when it is configured. It caches the result for 1 s, names failing checks only (never their errors), and returns 503 when something fails.
- Code: `internal/health`.

### 1.8 Logs ✅
- **Format:** JSON (slog).
- **Request ids:** random; a client-sent `X-Request-Id` is ignored.
- **Access logs:** query strings are dropped, and REST paths are logged as `/v1/…` because they contain customers' user ids. Panics are logged by type only.
- **Code:** `internal/httpserver/server.go`.

### 1.9 Deployment artefacts ✅
- **Release:** signed multi-arch releases with cosign keyless signing and an SPDX SBOM.
- **Image:** distroless, non-root (UID 65532), on `ghcr.io/rezify-labs/rezify`.
- **Releases are drafts** until the owner publishes them.
- **Files:** `.goreleaser.yaml`, `Dockerfile`, `.github/workflows/release.yml`.
- **Verifying a release:** `SECURITY.md`.
- **One-host deployment ✅:** `deploy/single-host/` (Compose: PostgreSQL 17, Redis 7, Rezify, nginx; only nginx published, on `127.0.0.1:8095`), behind a Cloudflare Tunnel or any TLS proxy: the site at `/`, docs at `/docs/`, the dashboard at `/app/`, the API at `/v1/`, `/rezify.v1.*`, `/healthz`, `/readyz`. `deploy.sh SSH_HOST` builds and copies; the host makes its own secrets (`.env`) and the owner sign-in (`owner.txt`) on the first run. nginx takes the visitor address from `CF-Connecting-IP` and Rezify trusts only the Compose subnet. The project's own instance (rezify.arifahammedreza.com.bd) runs this way. Guide: `deploy/single-host/README.md`. Redis gets its password through a config on stdin, so it never shows in `ps`. The site and the dashboard share one origin there: a script on the site could read the dashboard's CSRF token from `sessionStorage`, so serve only the project's own static site beside it, or give the dashboard a hostname of its own.
- **Marketing site and docs ✅:** `site/` (Vite, React, Tailwind 4, the dashboard's theme): the home page (features, how it works, security, a business section with self-hosted license, managed setup and support plans, all "contact for pricing") and 21 docs pages from Markdown in `site/src/docs/` (index in `index.ts`), including four marked **Soon** (not yet published: iOS SDK, Flutter and React Native, Android vendor push modules, in-app inbox; `unpublished` in `index.ts` adds the sidebar chip and a banner), **Scaling** (roles, splitting processes, PostgreSQL pool and PgBouncer, Redis, worker limits) and, above Get started, **AI agents**: the Rezify agent skill at `/skills/rezify/SKILL.md` (`site/public/skills/rezify/`, Agent Skills format, install commands for Claude Code and Codex, an `AGENTS.md` line for others) plus `/llms.txt`. Update the skill in the same PR as any API, SDK or CLI change it describes. It never mentions open source, licences or the repository. The contact address is one constant, `site/src/config.ts` (`CONTACT_EMAIL`, the owner's address at the owner's request).

### 1.10 Rate limits and client addresses ✅
- **Three limits:**
  - per client address, before authentication;
  - failed authentications per address, charged only on failure and checked before the key is looked up;
  - per API key.
- **Refusals:** HTTP 429 / `ResourceExhausted` with `Retry-After` in whole seconds, over REST and gRPC alike.
- **Redis:** with Redis configured, limits are shared by every instance on Redis's clock. If Redis fails, each instance falls back to its own memory budget instead of switching limits off.
- **IPv6:** limited per /64.
- **Hardening:** failures are always charged, with debt capped at 10 windows. The key lookup runs on the server's clock. Redis calls are cut off at 250 ms. Rates are bounded to 0.001–100,000/s, and the window to a day.
- **Behind a proxy:** `REZIFY_TRUSTED_PROXIES`, with ranges no wider than /8. `X-Forwarded-For` is read right to left; only `X-Forwarded-For` is supported, not `Forwarded`.
- **To document:**
  - a misconfigured service exhausting the failed-login allowance also blocks good keys from the same address;
  - N instances without Redis allow N times the limit.
- **Load test (1.8):** each call costs up to three Redis round trips (address, failed logins, key). Measure them at 50k rps, and consider merging the first two into one script.
- **Guide:** `docs/operations/rate-limits.md`.
- **Code:** `internal/ratelimit`, `internal/clientip`, `internal/api/api.go` (`authenticate`), `internal/cli/serve.go` (`rateLimiter`).

### 1.11 SDK packages ✅ (Web, Android; 2026-12-08)
- **npm:** `@rezify-labs/web` (org `rezify-labs`, owner `md-arif-ahammed-reza`, 2FA required to publish). Published with `npm publish --access public` from `sdks/web` after `npm run build`; the 2FA approval happens in the browser.
- **Maven Central:** `io.github.rezify-labs:rezify-android` (namespace verified on the Central Portal). Signed with the release key `77E65B9075D540BA` (ed25519, on keyserver.ubuntu.com), staged by `./gradlew :rezify:publishReleasePublicationToStagingRepository -Psign`, uploaded as one bundle. Guide: `docs/operations/publishing-sdks.md`.
- **Not yet (📋):** iOS (Swift Package Manager or CocoaPods, after an Xcode build), then React Native (npm) and Flutter (pub.dev, `publish_to: none` until then), which depend on the iOS pod.

## 2. API reference

### 2.1 Protocols and contract ✅
- **Contract:** `proto/rezify/v1` is the source of truth.
- **Protocols:** one port serves REST (`/v1/...`, through Vanguard), gRPC, gRPC-Web and Connect (`/rezify.v1.<Service>/<Method>`).
- **Generated OpenAPI:** `openapi/gen/`.
- **Errors:** the `google.rpc.Status` shape `{code, message, details}`. HTTP mapping: 401 Unauthenticated, 403 PermissionDenied, 400 InvalidArgument, 404 NotFound, 429 ResourceExhausted (body too large, or a rate limit with `Retry-After`).
- **Decision record:** `docs/spikes/2026-11-25-api-contract.md`.

### 2.2 Authentication and scopes ✅
- **Header:** `Authorization: Bearer rzf_live_…|rzf_test_…`. The scheme is case-insensitive; a bare key is not accepted.
- **Live and test keys:** `rzf_live_` keys work only on production environments, and `rzf_test_` keys only on development ones.
- **Scopes:** `notifications:send`, `subscribers:write`, `subscribers:read`, `templates:write`, `analytics:read`, `workflows:critical` (saves critical workflows, or changes one; 2.8), `webhooks:write` (manages event webhook endpoints; 2.6).
- **Deny by default:** every method must declare a scope.
- **Code:** `internal/auth`, `internal/api/api.go` (`procedureScopes`, `environment()`).

### 2.3 Subscribers and devices ✅ (server-to-server)
- **Subscribers:** `PUT/GET /v1/environments/{env}/subscribers/{external_id}`.
  - Attributes merge into the stored object.
  - Limits: 50 keys and about 8 KiB stored; locale in BCP 47; timezone as an IANA name.
- **Register a device:** `POST /v1/environments/{env}/devices`.
  - A token moves to the newest subscriber.
  - The provider must match the platform: apns→ios, webpush→web, hms, xiaomi, oppo, vivo, honor and unifiedpush→android, fcm→any.
  - A web push token is the browser's subscription JSON. Its endpoint must be https on a known push service, and it is stored in one canonical form (both APIs).
- **Deactivate a device:** `POST …/devices:deactivate`.
- **Limits:** 1 MiB body, 15 s per call. NUL bytes are rejected.
- **Preferences:** `PUT/GET /v1/environments/{env}/subscribers/{external_id}/preferences` (`subscribers:write` / `subscribers:read`): up to 50 `{category, channel, enabled}` per call, at most 500 stored per subscriber; a category not set is enabled; only the `push` channel exists. Unknown subscribers get 404 without the id. Table `preferences` (migration 00018), forced RLS. The same call sets or clears **quiet hours** (`quietHours {startMinute, endMinute, timezone}` or `clearQuietHours`, 2.1d), alone or with preferences; `timezone` also sets the subscriber's, and quiet hours need one (400 otherwise). `GetPreferences` returns them.
- Code: `internal/api/subscribers.go`, `internal/api/preferences.go`.

### 2.4 Client SDK access ✅
- **API:** `ClientService` (`POST /v1/client/devices`, `…/devices:deactivate`, or gRPC/Connect `rezify.v1.ClientService`).
- **Headers:** `X-Rezify-App-Key` (public `pk_live_`/`pk_test_`), plus `X-Rezify-Subscriber-Id` and `X-Rezify-Subscriber-Hash` = hex HMAC-SHA256(secret, id). The hash is required in production.
- **Device rules:**
  - an anonymous caller cannot detach or deactivate a logged-in user's device;
  - anonymous devices not seen for 180 days are deleted by maintenance (v1.0.2; `pruneAnonymousDevices`, 10,000 a transaction, up to 100,000 an hour per environment, oldest first through the partial index `devices_anonymous_seen`, migration 00030). The conditions are rechecked outside the delete's subquery, so a device re-registered meanwhile is kept. The SDKs (0.1.1) register again every 30 days even when nothing changed, so a device in use stays recent; installs of SDK 0.1.0 refresh on their first start after updating;
  - a verified login moves the token;
  - responses never reveal whether anything exists.
- **Limits:** client calls have their own address, failed-login and per-environment buckets, apart from the server API's (carrier NAT). There is also a per-device limit, kept in its own limiter, and at most 20 active devices per subscriber.
- **Caching:** environments and secrets are cached for 30 s, so a rotation takes up to 30 s to apply.
- **CORS:** any origin, without credentials, on client paths only.
- **To document:**
  - the logout flow (deactivate as the user, then register anonymously; the Android SDK does this, 2.10);
  - examples in each language;
  - the generated OpenAPI is `openapi/gen/rezify/v1/client.openapi.yaml`, with its own base (`openapi/base-client.yaml`, `buf.gen.client.yaml`).
- **Opens (3.1 ✅):** `POST /v1/client/opens` (`rezify.v1.ClientService/ReportOpened`; `notificationId` from the push's `rezify_nid`, `provider`, `token`), anonymous or verified. Recorded in `delivery_opens` (migration 00027, forced RLS) once per device and notification, only for this environment's active device holding the token and a notification at most 30 days old (its id gives `created_at`, so one partition is read). The answer is `{}` whatever was recorded, so it reveals neither tokens nor notifications; a malformed id is 400. The per-device limit applies. A recorded open emits `delivery.opened` (2.6) and counts in `GetNotification`'s `deliveries.opened`. Opens are kept 90 days (maintenance, 10,000 rows at a time). Opens are client-reported: a recipient who knows a notification id can register made-up tokens and report an open for each, bounded only by the client rate limits, so counts are analytics, not proof (spec section 2). Plans: `RecordOpen` is a unique-index lookup of the device (≈2 ms); `CountOpens` an index-only scan of the primary key, no more rows than `CountDeliveries` reads in the same call.
- **Preferences:** `PUT/GET /v1/client/preferences` (or `rezify.v1.ClientService/SetPreferences`, `GetPreferences`) for a verified subscriber only; anonymous callers get 403. A verified subscriber the backend has not created yet is created, as `RegisterDevice` does. Quiet hours as in the server API (2.1d): the app's only way to set the subscriber's timezone.
- **Not yet (📋):** JWT/JWKS verification and per-environment CORS origins.
- **Guide:** `docs/operations/identity-verification.md`.
- **Code:** `internal/api/client.go`, `internal/idv`, `proto/rezify/v1/client.proto`, migrations 00006 and 00027 (opens); tests `internal/api/client_test.go`, `opens_test.go`.

### 2.5 Sending notifications ✅ (trigger, planning, batch worker and every v1 provider)
- **Endpoint:** `POST /v1/environments/{env}/notifications` (`NotificationService.SendNotification`, scope `notifications:send`).
  - **Audience:** `{"subscribers":{"externalIds":[…]}}` (1–1,000, duplicates dropped, unknown ids skipped later), or `{"all":true}`.
- **Content:** inline (below), or a workflow and its payload instead (2.8).
  - Fields: `title`, `body`, `data`, `imageUrl` (https), and `localized` variants by BCP 47 locale.
  - Locale resolution: the exact locale (bn-BD), then its language (bn), then the defaults. Empty variant fields fall back to the defaults.
  - **Limits:**
    - each resolved variant must fit in 3.5 KB of JSON;
    - at most 50 locales;
    - at most 30 data keys of up to 64 characters;
    - FCM-reserved data keys (`from`, `notification`, `message_type`, `google.*`, `gcm.*`) and Rezify's own (`rezify`, `rezify_*`) are refused.
    - every push carries `rezify_nid` (the notification id) in its data, so an SDK can report the open (3.1).
- **Lane:** `LANE_TRANSACTIONAL` or `LANE_BULK` (the default). A key limited to one lane gets 403 for the other. An audience of `all` must be bulk, because lanes are shared by every tenant.
- **Audience size:** at most 60,000 bytes of external ids. Locale keys are at most 35 characters.
- **Idempotency:** `idempotencyKey` (up to 255 characters), scoped to the calling service. A repeat within at least 24 h, even a concurrent one, returns the first notification with `duplicate: true` and sends nothing. The first request's content wins; a later request with the same key and different content is not compared.
- **Response:** 200 (Vanguard cannot answer 202) with `notification {id, status, lane, createdAt}`: `PLANNED` for a list, `ACCEPTED` for a broadcast.
- **Status:** `GET /v1/environments/{env}/notifications/{id}` returns the notification, or 404 without echoing the id.
- **Durability:** the notification and an outbox row are written in one transaction. The job is queued after commit, and the scheduler re-queues anything left over after 10 s, so a queue outage never loses an accepted notification.
- **Lists skip the planner** (1.8): a subscriber list is one batch, so the API stores the notification as `PLANNED` and queues that batch straight to the worker; the outbox row (`kind` batch, migration 00013) lets the sweeper re-queue it. Broadcasts (`all`) go through the planner (`kind` plan).
  - **Upgrade order for 00013:** schedulers and planners before APIs; an old scheduler would turn a batch row into a plan job that an old planner drops. Migrating down is refused while batch rows are pending.
  - A batch queued twice (the API's outbox delete failed) never sends twice, but its unsendable devices (`no_provider`, `no_credential`, `no_identity`) can be recorded twice.
- **Storage:** `notifications` is partitioned by month. The id is a UUIDv7 and `created_at` is the time inside it.
  - Partitions are created by a `SECURITY DEFINER` function owned by the migrating role, called by `migrate`, by the scheduler, and by the API as a fallback.
  - **Retention** ✅: the scheduler drops whole months older than 13 (besides the current one) every hour, through `rezify_drop_old_notification_partitions` (migration 00015, owner-run, callable by the runtime role, never fewer than 2 months). Deliveries are kept 30 days the same way. Neither is an environment variable yet.
- **Code:** `internal/api/notifications.go`, `internal/pipeline`, `internal/scheduler`, migration 00007, `proto/rezify/v1/notifications.proto`.
- **Statuses:** broadcasts `ACCEPTED` → `PLANNING` → `PLANNED`, or `FAILED` (an unreadable audience, or unplanned for 7 days); lists are `PLANNED` from the start.
- **Delivery outcomes:** `GetNotification` returns `deliveries {sent, invalid, failed, skipped}`, counted from the `deliveries` rows (1.7a; `skipped` from 2.1b).
- **Providers:**
  - FCM ✅;
  - APNs ✅ (1.7c, `set-credential ENV apns FILE`);
  - Web Push ✅ (1.7c, `generate-vapid SUBJECT FILE`, then `set-credential ENV webpush FILE`). Subscriptions must be https on an exact known push host, are checked again at send time, and are stored in one canonical form;
  - HMS ✅ (1.7d, `set-credential ENV hms FILE` with the app's OAuth client). `80300007` deactivates a device only after the credential has delivered once, since Huawei answers it for every device of a wrong-app credential. High priority falls back to normal when Huawei has not approved it (`80300011`);
  - Xiaomi, OPPO, vivo and Honor ✅ (1.7e, `set-credential ENV xiaomi|oppo|vivo|honor FILE`). Xiaomi takes a region; OPPO and vivo send notifications only (data-only messages go to the phone's FCM identity); gone tokens are trusted only after the credential has delivered; an auth error stops sends only before then; tokens holding a separator are deactivated unsent;
  - UnifiedPush ✅ (1.7f). Off until an admin allows a push server (`allow-push-server HOST`, `revoke-push-server`, `list-push-servers`; table `push_servers`, migration 00012, install-wide, audited). Tokens are endpoint and keys JSON on an allowed host, at most 1,000 bytes; the sender dials public addresses only (checked on the dialled address), uses no proxy and follows no redirects; credential `set-credential ENV unifiedpush VAPID_FILE`;
- **One identity per phone** ✅ (1.7b):
  - devices sharing an `installation_id` are one phone, sent once through its best identity with a provider worker;
  - the others are fallback;
  - an identity that cannot deliver is recorded as `replaced`.
  - Guide: `docs/operations/providers.md`.
- **Upgrade note:** migrations 00009 (`subscribers_by_env_id`) and 00014 (`devices_page`, replacing `devices_by_subscriber`) build their indexes `CONCURRENTLY`, outside a transaction. If one is interrupted, drop the invalid index and run `rezify migrate` again.
- **Device page index** (00014): `devices_page (env_id, subscriber_id, id) INCLUDE (provider, installation_id, last_seen_at) WHERE active` makes the batch worker's device page an index-only scan without a sort. Trade-off: `last_seen_at` is in the index, so re-registering a device is no longer a HOT update.

### 2.8 Templates and workflows ✅ (Phase 2.1a)
- **API:** `TemplateService` (`PUT/GET /v1/environments/{env}/templates/{key}`, `?version=N`) and `WorkflowService` (`PUT/GET …/workflows/{key}`), scope `templates:write`.
- **Lists and preview (2.3c ✅):** `ListTemplates` (`GET …/templates`: each key's latest version and title, keyset by key, page size 1–100), `ListTemplateVersions` (`GET …/templates/{key}/versions`, newest first), `ListWorkflows` (`GET …/workflows`, by key), and `RenderPreview` (`POST …/templates:preview`: content plus a sample payload and subscriber, at most 64 KiB each, rendered by the workers' renderer; nothing is stored). Same scope; members need `viewer`. The template list walks keys with one index probe each (recursive CTE over `UNIQUE (env_id, key, version)`): 0.8 ms for a page out of 100k versions. OpenAPI: `openapi/gen/rezify/v1/templates.openapi.yaml`.
- **Templates:** the shape of inline content (title, body, image, data, localized variants) with `{{tags}}`. Every save is a new, immutable version; keys are 1 to 64 of `a-z 0-9 _ -`.
- **Tags:** `{{name}}` and `{{payload.a.b}}` read the send's payload; `{{subscriber.attr}}` and `{{subscriber.external_id}}` the subscriber; `{{#x}}…{{/x}}` shows a part when x is true or repeats it for each item of a list; `{{^x}}…{{/x}}` when x is empty; `{{! comment }}`; filters `| upper`, `| lower`, `| default "text"`. No escaping (push is text). Values are data: a value that looks like a tag is printed, never rendered.
- **Limits:** 8 KB of source per field, 8 nested sections, 100 items per list. Work is counted in steps (a node, a section item, 64 bytes a filter changes): 20,000 for a whole message, 100,000 for every locale of a notification rendered at accept time. The rendered message must fit the 3.5 KB variant limit and keep an https image.
- **Numbers** in the payload pass through JSON doubles: integers above 2^53 lose precision. Send large ids as strings.
- **Workflows:** a key, a `category` (what 2.1b–d's preferences, caps and quiet hours key on), a lane, an optional `frequency_cap` (2.1c; count 1 to 100, window 60 s to 7 days), `critical` (must be transactional, ignores preferences and caps, cannot have a cap; saving one, changing a workflow that is critical, or saving a template a critical workflow sends needs `workflows:critical`) and a template key. One push step for now.
- **Sending:** `SendNotification` with `workflow` and `payload` (a JSON object, at most 16 KB) instead of `content`. The lane is the workflow's (a different `lane` is refused; a key limited to the other lane gets 403). The workflow and the template's latest version are copied into the notification when it is accepted, so later edits never change it; the stored content names the workflow, category and template version.
- **Where it renders:** a template without `{{subscriber.…}}` is rendered in the API, once per locale, and stored as plain content: a broadcast costs what inline content costs. One with subscriber tags is stored as source with the payload, and each provider job reads its subscribers in one query and renders each one; a subscriber whose message does not render is recorded `failed` / `bad_request`, not sent and not handed on to the phone's other identities, and the job logs one warning with the workflow and template version. Rendering happens before a send slot is taken, and a subscriber's phones share one render. `GetTemplate` reports `usesSubscriber`.
- **Idempotency:** a retry with the same key returns the first notification before the workflow is read, so later template or workflow edits cannot turn a retry into an error.
- **Concurrent saves** of one template are serialised by an advisory lock; each gets the next version.
- **Audit:** `template.saved` (with the version) and `workflow.saved`, actor the service.
- **Tables:** `templates`, `workflows` (migration 00017; cap columns 00019), forced RLS.
- **Not yet (📋):** delay, digest and fallback steps (after v1, core roadmap); promotion from development to production.
- **Guide:** `docs/operations/templates.md`. **Code:** `internal/template`, `internal/pipeline/render.go`, `internal/api/templates.go`, `internal/deliver` (`messages`), `proto/rezify/v1/templates.proto`.

### 2.6 Event webhooks, gRPC event stream, realtime inbox (endpoints ✅ 2.2a; events and delivery ✅ 2.2b; log and replay ✅ 2.2c; screens ✅ 2.3d)
Design: spec section 4.1; plan `docs/plans/2026-11-28-phase-2.2-webhooks.md`.
- **API:** `WebhookService`, scope `webhooks:write`: `POST/GET /v1/environments/{env}/webhooks`, `GET/PUT/DELETE …/webhooks/{id}`, `POST …/webhooks/{id}/rotate-secret`, `GET …/webhooks/{id}/deliveries`, `POST …/webhooks/{id}/replay`. OpenAPI: `openapi/gen/rezify/v1/webhooks.openapi.yaml`. Code: `internal/api/webhooks.go`, `internal/webhooks`.
- **Who sees URLs:** service keys (scope `webhooks:write`) and app admins and owners see endpoint URLs in full; dashboard viewers and editors see them without the query (`https://host/path?…`), which may hold a receiver's token (v1.0.1, `seesFullWebhookURLs`).
- **Endpoints:** at most 20 per environment (advisory lock and count); `https` only, at most 2,048 bytes, no user info or fragment; 1 to 5 events of `notification.accepted`, `delivery.sent`, `delivery.failed`, `device.invalidated`, `delivery.opened`; description up to 200 characters. Update replaces the URL, events and description, and sets `enabled` only when given; disabling records `disabledReason: owner`, re-enabling clears it and any failure state. Any port is allowed on a public address. Unknown or malformed ids are 404 without echoing them.
- **Secrets:** `rzf_whsec_` + 256 random bits, returned only by create and rotate, sealed with the master keys (AAD: environment and secret row), in `webhook_secrets`. Rotation keeps the previous secret signing for `overlapSeconds` (0 to 7 days, default 24 h); a second rotation ends any older one at once, so at most two sign; rotations of one endpoint are serialised by a row lock. `GetWebhookEndpoint` shows when the previous one stops. `rezify keys rotate` re-wraps them. Without master keys, create and rotate are refused.
- **Events (2.2b):** written in the same transaction as what they describe (`SendNotification`; `deliver.Record`; the batch worker's `recordUnsent`), only when an enabled endpoint wants the type (one query, `WantedEventTypes`). One event per provider job: `delivery.sent` (`deliveries`: `deviceId`, `subscriberId` as the external id, `providerMessageId`), `delivery.failed` (`status` `failed` or `invalid`, `errorClass`), `device.invalidated` (`devices`); `notification.accepted` (`notificationId`, `lane`, `workflow`); `delivery.opened` (3.1: `notificationId`, `deviceId`, `subscriberId` as the external id, omitted for an anonymous device, `openedAt`), written in `ReportOpened`'s transaction, once per device. Skipped and replaced outcomes are not events. A body that would pass 384 KB is split into halves (and provider message ids are cut at 1,024 bytes), and event writes run inside a savepoint: if they still fail, the events are dropped and logged, and the deliveries commit. Body `{id: evt_<uuid>, type, createdAt, data}`, stored as sent (`webhook_events`, migration 00022, forced RLS; 30 days, pruned by maintenance 10,000 rows at a time).
- **Dispatch (2.2b):** the scheduler, every second, claims each environment's unqueued events and queues one `webhooks` job per subscribed enabled endpoint (unique key `webhook:<event>:<endpoint>`), at most 5,000 jobs per second in all; an event is claimed (a 5-minute lease), its jobs queued, then it is marked `queued`, so one whose claim was lost (a crash) is taken again; a failed enqueue gives the rest back at once.
- **Sending (2.2b):** the worker role (with master keys) consumes `webhooks`, 64 at once: it drops jobs of deleted or disabled endpoints and of events past retention, refuses an `http` URL unless private addresses are allowed, allows at most 8 requests at once per endpoint (others wait 5 to 10 s without counting as failures), signs with every valid secret and posts through the egress guard. A secret Rezify cannot open is logged and retried, never blamed on the endpoint. Failures are logged (first attempt and giving up) with a reason but never the URL. 2xx clears `failing_since`. Otherwise it retries after min(30 s × 2^(attempt−1), 1 h) ± 20 % until the event is 24 h old, then dead-letters; an endpoint failing for over 3 days without a success is disabled (`disabledReason: failing`, audit `webhook_endpoint.disabled`); `last_failure_at` restarts that clock after a quiet spell over 25 h. Code: `internal/webhooks/events.go`, `sender.go`.
- **Delivery log (2.2c):** every attempt the sender makes is a row in `webhook_deliveries` (migration 00023): event id and type, attempt (the queue's delivery number: retries and busy deferrals both raise it), `delivered` or `failed`, HTTP status (none outside 100-599; the reason says it), reason (`status N`, `timeout`, `connection failed`, `address not allowed`), duration, and whether it was a replay. Never a response body or the URL. Busy deferrals and dropped jobs are not attempts. Written in the health-update transaction inside a savepoint: a row that cannot be written is lost and logged, the send is not repeated. Partitioned by day (owner functions `rezify_ensure_webhook_delivery_partitions`, `rezify_drop_old_webhook_delivery_partitions`; a week made ahead by maintenance; 30 days kept), forced RLS on every partition. `ListWebhookDeliveries`: newest first, 1 to 100 per page (50 by default), an opaque keyset token on `(ts, id)`, `failedOnly` (its own statement and partial index `webhook_deliveries_failed`), bounded to 30 days (index `webhook_deliveries_by_endpoint`); both are index-only scans of the live partitions. Partitions are also made at startup (`store.Migrate`).
- **Replay (2.2c):** `ReplayWebhookEvent` (`eventId` as `evt_…` or the bare id) queues one job for a kept event (30 days) to an enabled endpoint, unique while pending (`webhook-replay:<event>:<endpoint>`), audited `webhook_event.replayed` once queued. The same body, freshly signed; an event older than 24 h is tried once and not retried. A disabled endpoint, or one not subscribed to the event's type, is refused (400).
- **Signature:** `Rezify-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, t + "." + body)>`, one `v1` per valid secret; `webhooks.Verify` is the receiver's check (5-minute tolerance).
- **Egress guard** (`internal/egress`, spec 9.7): refuses loopback, private, link-local and cloud metadata, CGNAT, unspecified, multicast, broadcast and reserved, documentation (with `3fff::/20`), segment routing (`5f00::/16`), benchmarking, 6to4 relay, Teredo, ORCHID, discard, site-local, IPv4-compatible and IPv4-translated, and IPv4-mapped, NAT64 and 6to4 forms of blocked IPv4; a name with any blocked answer is refused. Checked when an endpoint is saved (the lookup bounded to 5 s) and again at every connection (one lookup, then a connection to the checked address), no redirects, no proxy, 10 s per request, 64 KB of a response read; one client per guard, so connections are reused. `REZIFY_WEBHOOK_ALLOW_PRIVATE=true` turns it off for development, and `serve` warns while it is set.
- **Audit:** `webhook_endpoint.created`, `.updated`, `.deleted`, `webhook_secret.rotated`; URLs are recorded without their query, which may hold a receiver's token.
- **Tables:** `webhook_endpoints`, `webhook_secrets` (migration 00021), forced RLS; a secret's foreign key includes `env_id`, so it can only belong to an endpoint of its own environment.
- **Not yet (📋):** the gRPC event stream (v1.x). The realtime inbox is in 2.14.

### 2.9 Dashboard UI ✅ (2.3b–d)
- **App:** `dashboard/` (React 19, TypeScript, Vite, Tailwind CSS 4, Radix UI, TanStack Query, React Router). It is built into `internal/dashboardui/dist` (`make dashboard`) and embedded in the binary. The `api` role serves it for every path that is not the API (`/v1/` and each service's Connect path) or a health check. The app's own routes return `index.html`, and a missing asset is 404.
- **Under a path:** built with `REZIFY_DASHBOARD_BASE=/app/` (Vite `base`, the router's basename, asset URLs and the sign-out redirect follow it), the dashboard runs behind a proxy that strips the prefix; the API stays at the root. Default `/`.
- **Headers:**
  - **Look and feedback:** one glass theme from shared components (`dashboard/src/ui/`): cards, dialogs for every form, skeletons while loading, toasts for action results, and an animated error page for any failure a screen does not handle (reads that fail with anything but 401/403/404 land there; a failed change raises a toast).
  - **Templates screen (2.3c ✅):** template cards and workflow cards (tabs); the editor at `/templates/{key}` has languages, data, sample values, a live server-rendered preview and the version list. Workflows are edited in a dialog (category, lane, template, critical, frequency cap).
  - **Provider logos:** from `simple-icons` (CC0), shown only to name the service a setup card connects; Web Push uses a generic globe.
  - **Screens (2.3c ✅):** Overview (readiness checklist, delivery KPIs and chart for 24h/7d, delivery problems, monitoring; refreshes every 30s), Subscribers (prefix search, details, devices, and read-only preferences and quiet hours, 2.3e), Send (list or everyone, message or workflow, reach estimate; production asks for approval), Notifications (newest first, delivery counts (sent, invalid, failed, skipped, held, opened) polled every 2 s for 15 minutes after a send unless it failed, was cancelled, rejected or expired, or waits for approval, 2.3e; and the approvals tab).
  - **CSP:** `default-src 'self'`, scripts and connections from this origin only, styles from this origin plus inline (Radix injects a `<style>` for scroll locking), `object-src 'none'`, `base-uri 'none'`, `frame-ancestors 'none'`.
  - **Others:** `X-Frame-Options: DENY`, `nosniff`, `Referrer-Policy: same-origin`.
  - **Caching:** hashed assets cached for a year, `index.html` never.
  - **Not built:** a binary built without the app answers 503 with how to build it.
- **Screens so far:**
  - **Sign-in in two steps:** the code is asked only when the account has TOTP. The first step never tells whether an account exists.
  - **Shell:** brand watermark, an app and environment switcher remembered per browser, production marked in color, and owners can make apps.
  - **Setup:** credentials per provider with upload, replace, remove and a test send.
  - **API keys:** create (shown once, copy), list and revoke.
  - **Webhooks (2.3d):** endpoint cards with their state (enabled, turned off, off for failing); create (secret shown once); `/webhooks/{id}` edits URL, events and description, turns it on or off, rotates the secret (no overlap, 1 h or 24 h; shows until when the old one signs) and deletes it after a second click. Its delivery log (newest first, failed only, refreshed every 10 s, load more) shows status, event, attempt, reason and duration, with replay per row. Viewers see everything read-only; admins and owners change.
  - **Members (2.3d):** for the current app's admins and owners. "This app" lists members with a role on it (`ListAppMembers`), with a role picker and remove (second click); a member cannot change or remove their own role there. Owners also add an existing member to the app, and on "Everyone" create members (owner or not), disable them (second click) and switch the install-wide TOTP requirement. Admins add no members: they see only the app's own, so the screen never reveals who else has an account.
  - **Account (2.3d):** `/account` (the sidebar's member card): TOTP enrolment with a QR code (drawn in the page by `qrcode-generator`, a `data:` image) and the key for typing in, confirmed with a code; the member's sessions with sign-out of the others. When the install requires TOTP and the member has none (`GetMe.totpEnrollmentRequired`), this page is all the app shows, with sign-out.
  - **Strings:** every string goes through `t()` (English first, Bangla later).
- **Local development:** `dev/up.sh` starts PostgreSQL in Docker and Rezify with every role, and prints a dev owner's sign-in; `dev/down.sh` removes it. `npm run dev` in `dashboard/` serves the app with live reload on :5173 and forwards API paths to :8080.
- **CI:** a `dashboard` job runs `npm ci --ignore-scripts`, the type check and build, and `npm audit --audit-level=high`.
- **End-to-end tests (2.3d):** Playwright (`dashboard/e2e`, `npm run e2e` after `npm run build`). `e2e/stack.sh` starts a throwaway PostgreSQL in Docker and Rezify with every role and the memory queue on :8090 (sign-in limits raised, private webhook addresses allowed); the global setup seeds an admin, an editor and a viewer next to the owner and runs a webhook receiver on :8091. Tests: what each role sees, webhooks (create, log, replay, on/off, rotate, delete, failed filter, read-only viewer), members (create, role add/change/remove, disable, admin cannot change their own role), TOTP enrolment and the code at the next sign-in, a subscriber's preferences and quiet hours, and the install-wide TOTP gate (runs last). One worker, Chromium. CI job `dashboard-e2e`.
- **Not yet (📋):** Bangla strings; a command palette behind the search box; template promotion between environments.

### 2.7 Dashboard members, roles and sessions ✅ (Phase 1.9; screens 2.3d)
- **API:** `DashboardAuthService` (Login, Logout, GetMe, ListSessions, RevokeSession, EnrollTotp, ConfirmTotp) and `MemberService` (CreateMember, ListMembers, SetRole, ListAppMembers, RemoveRole, DisableMember, SetRequireTotp), REST under `/v1/dashboard/...`. OpenAPI: `openapi/gen/rezify/v1/dashboard.openapi.yaml` (base `openapi/base-dashboard.yaml`, `buf.gen.dashboard.yaml`).
- **Its own server and interceptor:** no key reaches a dashboard method. **Members use the services keys use (2.3a ✅):** a call with the session cookie and no `Authorization` header is routed to the dashboard server, which serves `SubscriberService`, `NotificationService`, `TemplateService`, `WorkflowService` and `WebhookService` with the same handlers. Its CSRF header forces a CORS preflight, so other sites cannot make such a call. Each procedure has a level in `procedurePermissions`: reads are `viewer`; subscriber writes, templates, workflows and sends are `editor`; webhook management and replay are `admin`. `environment()` checks the member's role on the environment's app (`MemberRoleForEnvironment`; owners pass) and answers the same whether the environment exists or not (owners pass every check, and so are told nothing either way). Critical workflows need an admin role (keys: `workflows:critical`). Members' sends take no idempotency key and no lane limit. The audit log records `member` as the actor. A test requires a dashboard permission for every server procedure; spec: `docs/specs/2026-11-28-dashboard-v1-design.md`.
- **Production approvals (2.3a ✅):**
  - **Holding:** a member's send to a production environment is stored as `pending_approval`, with no outbox row, so nothing plans it, and with a `notification_approvals` row (migration 00024, forced RLS).
  - **Deciding:** another member with an editor or higher role on the app approves it (`ApproveNotification`: status, outbox row, `notification.accepted` event and audit in one transaction, the approval row locked; then queued as the API would) or rejects it (`RejectNotification`). The requester can never decide, owner included. A send already decided is refused (400), and an unknown one is 404.
  - **Listing:** `ListPendingApprovals` (viewer) shows the held sends of the last 24 hours, oldest first, at most 100, with their content and audience. The 24-hour window is the database's clock everywhere (list, decision, expiry).
  - **Expiry:** the scheduler's stalled sweep expires undecided sends after 24 hours (`expired`, audited as `notification.expired`, no webhook event), in its own transaction. Decided rows are kept 30 days, then deleted by maintenance.
  - **What it does not prove:** two accounts held by one person can approve each other, and a send stays approvable after its requester is disabled. It is a second-pair-of-eyes control between accounts.
  - **Not held:** development sends, and every API key send.
  - **Statuses:** `PENDING_APPROVAL`, `REJECTED`, `EXPIRED`; the check is widened NOT VALID. Dashboard only: keys get 403.
- **Roles:** an install-level `owner` flag, and per app `admin`, `editor` or `viewer`. Owners manage members and settings; an app's admins manage roles on that app. Editors and viewers manage no members; their content rights are below (2.3a).
- **Permissions:** `procedurePermissions` (anyone: Login; any session: Logout, GetMe, TOTP enrolment; member: sessions; app admin: roles and `ListAppMembers`; owner: the rest). Missing means denied; a test calls every procedure as every role.
- **Passwords:** Argon2id, 64 MiB, 1 pass, 4 lanes, PHC strings. 12 to 1,024 bytes. An unknown email is hashed against a dummy, and every failure says "wrong email, password or code". At most 4 hashes run at once per process, so a login flood cannot exhaust memory.
- **Sessions:** cookie `__Host-rezify_session` (`HttpOnly`, `Secure`, `SameSite=Lax`, `Path=/`), 30 minutes idle and 12 hours at most; only SHA-256 hashes stored. A CSRF token, returned at login, is required in `X-Rezify-CSRF` on every call. Members list and revoke their own sessions; disabling a member or resetting their password ends theirs. Sessions expired a day ago are deleted hourly.
- **TOTP:** RFC 6238 (SHA-1, 30 s, 6 digits, one step either side), sealed with the master keys, each code accepted once. `SetRequireTotp` makes it mandatory: until a member enrols, only GetMe, Logout and enrolment work. Without `REZIFY_MASTER_KEYS`, enrolment is refused.
- **Brute force:** every sign-in attempt and TOTP confirmation takes a token per address, per account and address, and per account (12 a minute after 50) before hashing; successful ones too, so no concurrent burst gets past a limit. IPv6 counts by /48 for these (`clientip.LoginKey`). One address cannot lock a member out (v1.0 review); only about a dozen addresses at once can slow a known email, and the account limit bounds guessing. Only a call with the CSRF token keeps a session alive. TOTP enrolment is trust-on-first-use. Test `TestDashboardLoginLimitsDoNotLockOutFromOneAddress`.
- **Last owner:** the last active owner cannot be disabled (owners are locked while checking).
- **Audit:** sign-ins (failed ones without the email), sign-outs, session revokes, member, role, TOTP and setting changes.
- **Tables:** `members`, `member_roles`, `member_sessions`, `install_settings` (migration 00016), install-wide.
- **Dashboard-only services (2.3b ✅):**
  - **`WorkspaceService`:** `ListApps` returns the apps the member holds a role on (all for an owner), with their environments and public keys. `CreateApp` (owners) makes an app with both environments.
  - **`CredentialService`** (app admins): `ListCredentials` shows provider, fingerprint and date, never the secret. `SetCredential` checks the file with the provider's parser; a bad file is refused without quoting it. `DeleteCredential`, and `TestSend`, which sends one fixed message to one token with the same provider code as the workers (the token is not stored; the outcome is audited).
  - **`KeyService`** (app admins): `ListKeys` lists the keys reaching the environment (at most 200). `CreateKey` makes a key for one environment (the service is found by name or made; shown once; scopes, lane and expiry checked by `auth`; duplicate scopes are dropped). `RevokeKey` revokes a key only through an environment it reaches; a key reaching several environments can only be revoked by an owner. Revoking a revoked key is 404. The screen asks for a second click before revoking.
  - **Paths:** REST under `/v1/dashboard/...` and Connect under `/rezify.v1.WorkspaceService/` (and the other two); keys get no route to any of them. Credential parsers moved from the CLI to `credentials.Parser`.
  - **Test send limit (2.3d):** besides the per-address limit, each environment gets 10 test sends, then 12 a minute, whoever asks (`REZIFY_RATE_LIMIT_DASHBOARD_TEST_SENDS`, default `0.2,10`; bucket `dtestsend:<env>`); over it is 429 with `Retry-After`. Each call still builds a fresh provider client, which the limit keeps cheap.
- **Overview API (2.3c ✅):** `OverviewService.GetOverview` (`GET /v1/dashboard/environments/{env}/overview?range=24h|7d`, viewers): readiness counts (bounded), delivery series and problems from `delivery_stats`, and health (pending approvals, sends and failed sends among the newest 100,000 of 24h, failing webhooks). `delivery_stats` (migration 00026, forced RLS) holds 5-minute buckets written by `InsertDeliveries` in the same statement (8 shards, key-ordered upserts so jobs cannot deadlock); kept 90 days by maintenance.
- **Lists for the dashboard (2.3c ✅):** `SubscriberService.ListSubscribers` (`GET …/subscribers?prefix=`, keyset by external id in the "C" collation, index `subscribers_external_c`, migration 00025; 0.07 ms on 200k), `ListDevices` (active devices, never tokens), `NotificationService.ListNotifications` (newest first, keyset on `(created_at, id)`; each summary carries its `deliveries` counts: sent, invalid, failed, skipped, opened, never held) and `EstimateAudience` (`POST …/notifications:estimate`; everyone is counted to 1,000,000). Scopes `subscribers:read` and `notifications:send`.
- **Outcome counts per notification:** `notification_stats` (migration 00028, forced RLS): `InsertDeliveries` and `RecordOpen` add to it in the same statement, into one of 8 shards picked by the clock (as `delivery_stats`), so a list page reads at most 6 statuses x 8 shards per notification (`NotificationStatsFor`) instead of counting deliveries. `GetNotification` reads the same rows (plus held), so the list and the detail agree for as long as the notification is kept. The migration counts what deliveries (30 days) and opens (90 days) still hold, one environment at a time under its RLS scope (no table lock). Rows go when their notification's month would (scheduler, `DeleteOldNotificationStats`, by the time inside the UUIDv7 id, 10,000 a call, up to 100 calls an hour). The dashboard's Notifications page shows Sent, Failed (failed plus invalid), Skipped and Opened in each row, and refreshes every 5 s while the newest send is under 15 minutes old.
- **Members of one app (2.3d):** `ListAppMembers` (`GET /v1/dashboard/apps/{app}/members`, owners and the app's admins; others get the same 403 whether the app exists or not): email, role, owner, disabled, TOTP and last sign-in, keyset by member id (1 to 500, 100 by default) on index `member_roles_by_app` (0.33 ms for a page of an app with 20k members out of 200k).
- **`GetMe`** also returns `totpEnrollmentRequired` and the install's `requireTotp`, so the dashboard can show only enrolment, and the owner's switch its state. Every member sees `requireTotp` (accepted: it is the rule they are under).
- **Not yet (📋):** WebAuthn, OIDC SSO, email invitations and password reset (no email channel); changing one's own password (owners reset it with `rezify admin reset-password`).
- **Guide:** `docs/operations/members.md`. **Code:** `internal/members`, `internal/api/dashboard.go`, `internal/cli/admin_members.go`, `proto/rezify/v1/dashboard.proto`.

### 2.10 Android SDK ✅ (Phase 3.2; real-phone checklist run, see below)
- **Where:** `sdks/android` (Gradle; library module `rezify`, package `io.github.rezifylabs.rezify`; `sample` app), Apache-2.0. minSdk 23, compile and target 35, Kotlin 2.0, Java 17. Not published to Maven yet.
- **API:** `Rezify.init(context, appKey, baseUrl)`, `login(externalId, hash)`, `logout()`, `onNewToken(token)`, `handleOpen(intent)`, `getPreferences()` / `setPreferences(...)` (suspend), `requestPermission(activity)`, `batteryGuidance(context)`; `RezifyMessagingService`; `Notifications.show` for apps with their own FCM service; errors are `RezifyException(status, retryable, retryAfterSeconds)`.
- **Registration:** a state machine (`Registration`) compares what the app wants (token, user, app version) with what the server was last told, and a unique WorkManager job (`rezify.sync`, exponential backoff, network required) sends the difference. Before a verified registration is sent its user is recorded as the device's possible owner (the answer can be lost); a refused one records nothing. What the server was last told is forgotten before any call that can change who holds the token. Logout, and a login as another user, first deactivates the device as that owner (which may not be the latest login); a logout then registers it anonymously, because an anonymous registration leaves a user's active device alone (2.4). A 4xx other than 429 is dropped, not retried; but when the logout's deactivation is refused (a hash past its rotation grace), the server would keep the device for that user, so the SDK retires the token (FCM `deleteToken`, which makes the server invalidate it on the next send) and registers the new one anonymously. An `installation_id` (random UUID) is kept per install.
- **Opens:** an activity-lifecycle callback reads `rezify_nid` from the launching intent (FCM puts the data in the extras on a tap) and queues one `rezify.open.<id>` job; only well-formed UUIDs count, and the last 50 ids are remembered so a re-created activity does not report twice. In the foreground the SDK shows the notification itself on channel `rezify_default`, with the data in the tap intent.
- **Battery guidance:** vendor auto-start or background screens for Xiaomi/Redmi/POCO, OPPO/realme/OnePlus, vivo/iQOO, Huawei/Honor, advice for Samsung, else Android's battery optimisation list; null when the app is exempt and the vendor is not a known killer.
- **Security:** only the public key and the backend's hash are in the app; `Identity.toString` hides the hash; redirects are not followed (they would resend the hash); tokens are never logged. State lives in one JSON file in `noBackupFilesDir` (never backed up, so a restore cannot move this phone's identity to another), one instance per process behind a lock; the installation id is created atomically. The manifest declares `<queries>` for the vendor screens (Android 11 package visibility).
- **Server kept:** the app key and base URL of the last `init` are stored, so workers and a new token work when the process starts without `init`; `init` with another app key starts clean (log in again); a new base URL alone keeps the user and a waiting logout. A tap before `init` is kept and reported by it.
- **Tests:** JVM unit tests with MockWebServer (`RezifyClientTest`, `RegistrationTest`); `LiveServerTest` against `dev/up.sh` (`sdks/android/live-test.sh`); `DeviceFlowTest` on an emulator (`sdks/android/emulator-test.sh`); CI job `android-sdk` runs unit tests, lint (warnings are errors) and the sample build. The real-phone checklist is in `sdks/android/README.md`.
- **Real-phone run (2026-11-29, Samsung Galaxy A34, Android 16, wireless adb, dev stack):** arrives in the foreground, the background and after the process is killed; a tap counts one open; login ties the device to the user and logout stops that user's sends. Templates, workflows, frequency caps, a category opt-out and a critical workflow behave as on the server. Samsung's battery advice opens the generic battery usage list. Not yet: a Recents swipe-away and a push after an hour closed. Found: an `all` audience reaches subscribers only, so an anonymous device gets no broadcast (open product question; the checklist's "anonymous broadcast" lines assume it does).
- **Sample app:** the layout keeps its fields below the status and action bars (target 35 draws edge to edge); the id and hash fields are single-line.
- **To document:** a published artifact and its coordinates; Java examples.

- **Inbox** (4.4): `Rezify.inbox`: suspend `list`, `unread`, `markRead`, `markUnread`, `archive`, `unarchive`, `markAllRead`; `onChange` (main thread, `AutoCloseable`). The web SDK's rules (2.11): one `HttpURLConnection` stream while something listens, the app is on screen (30 s grace; `VisibilityProvider` counts activities from the start of the process, so a late `init` is right) and a user is signed in; same reconnect, back-off and rest rules. An answer or event of a user who left is dropped (`UserChangedException`; `.userChanged` on iOS, `user_changed` in Flutter and React Native). An id or hash with control characters is refused at `login`. `createdAt` stays the server's string, so `markAllRead` covers the item to the microsecond. Code: `Inbox.kt`, `Visibility.kt`; plan `docs/plans/2026-12-01-phase-4.4-mobile-inbox.md`.

### 2.11 Web SDK ✅ (Phase 3.3: tested in Chromium against a real server; real-browser checklist optional)

- **What:** `sdks/web` (npm `@rezify-labs/web`, Apache-2.0, no dependencies, ES2020 modules): `Rezify` (`start`, `subscribe`, `unsubscribe`, `login`, `logout`, `getPreferences`, `setPreferences`, `permission`, `isSupported`, `inbox`), `@rezify-labs/web/inbox-element` (`<rezify-inbox>`) and `@rezify-labs/web/sw` (`installRezify` for the app's service worker).
- **Options:** `appKey` (public key), `baseUrl`, `vapidPublicKey` (the environment's VAPID public key, base64url; there is no client API to fetch it), `serviceWorkerUrl` (default `/rezify-sw.js`), `serviceWorkerScope`, `serviceWorkerType` (`module` for ES module workers), `storage`.
- **Protocol:** every call is Connect (`POST /rezify.v1.ClientService/<Method>`, JSON). The client API's CORS allows only POST (plus safelisted GET), so the REST `PUT /v1/client/preferences` would fail its preflight in browsers.
- **Subscription:** `subscribe()` asks for permission (from a user gesture), registers the service worker, subscribes with `userVisibleOnly` and the VAPID key, and registers `{endpoint, keys}` as a `PROVIDER_WEBPUSH` device. A subscription made with another VAPID key is dropped and renewed. `start()` on each page load re-registers when the subscription or user changed and finishes pending work; it never prompts.
- **Login / logout:** logout deactivates as the old user, then registers anonymously (the server never detaches an active user's device on an anonymous register). Logouts that have not reached the server are queued, never replaced, so an offline logout of one user is not lost when another user logs in and out; a login as another user without a logout queues one too. A deactivate the server refuses (the stored hash no longer verifies, for example after the secret was rotated) leaves the subscription with that user on the server, so the SDK drops the push subscription, takes a new one and registers that anonymously; the need is stored, so a page that leaves first renews on the next `start()`. `unsubscribe()` deactivates, drops the subscription and is remembered: `start()` does not quietly resubscribe until `subscribe()` is called again.
- **Inbox** (4.3): `rezify.inbox` (`list`, `unread`, `markRead`, `markUnread`, `archive`, `unarchive`, `markAllRead`, `onChange`). `onChange` keeps one `fetch` stream (headers, no credential in a URL) while something listens, the page is visible (30 s grace) and a user is signed in; jittered reconnect (the first try after a lost server is spread over 5 s), back-off to 60 s, `Retry-After` up to an hour, 60 s silence watchdog, count read every 5 minutes; a connection that lasted under 30 s counts as a failure; `replaced` and 404 (or anything that is not an event stream) rest until the page is shown again, another refusal until a login or the next 5 minutes. It follows the user across tabs (storage events), and an answer that arrives after the user changed is dropped. `vapidPublicKey` is optional for a page without push.
- **`<rezify-inbox>`:** `defineRezifyInbox()` (nothing touches the DOM on import); shadow DOM with an adopted stylesheet (no `'unsafe-inline'`), text only, https images without referrer, same-origin `data.url` only, cancelable `rezify-open`; keyboard and screen reader names, `labels`, `theme`, `placement`, `--rezify-*`. The list is read again at most every 2 s while open; a change the server refuses is taken back and said so; a user change or a detach forgets everything. Opening an item marks it read; it is not counted as an open.
- **State and retries:** installation id, subscription, user, hash and the logout queue are in localStorage under `rezify:<appKey>:` (memory when storage is unavailable). The hash is a non-expiring credential for that user's client calls, so an XSS on the app's origin could read it; logout removes it once the deactivate is done. In-page retries after 1 s and 4 s, or the server's `Retry-After` when longer (up to 60 s; longer waits are left to the next `start()`); a refused registration throws.
- **Service worker:** shows a push only when its payload has a UUID `notification_id` (Rezify's web push payload); others are left to the app. Title, body, an https `image`, `tag` = notification id. A click closes it, reports the open with the worker's own subscription, and focuses or opens the push's `data.url` when it is same-origin, else `defaultUrl` (`/`): a push cannot send the user to another site.
- **Tests:** Vitest (client over a fake fetch, registration rules, service worker handlers; mutation checks on logout, sync, origin and payload filters, retry classes). `scripts/server-it.sh`: a Node contract test and Playwright in Chromium (new headless; a stub push subscription, pushes delivered through DevTools `ServiceWorker.deliverPushMessage`) against a real Rezify, then a database check that the logged-out subscription is anonymous and active. CI job `web-sdk`.
- **Not yet (📋):** `pushsubscriptionchange` re-registration from the worker (picked up by the next `start()` instead), Safari-specific testing.
- **Code:** `sdks/web/src/`; plans `docs/plans/2026-11-28-phase-3.3-web-sdk.md`, `docs/plans/2026-11-30-phase-4.3-web-inbox.md`.

### 2.12 iOS SDK 🚧 (Phase 3.4: tested on Linux; never built with Xcode or run on a device)
- **Where:** `sdks/ios`, Swift Package and podspecs, Apache-2.0, no dependencies; iOS 15. Products `Rezify` and `RezifyNotificationService` (image of a push, for a Notification Service Extension; https, JPEG/PNG/GIF, at most 10 MB).
- **API:** `Rezify.start(appKey:baseURL:handlesNotifications:)`, `prepare()`, `setDeviceToken`, `login`, `logout`, `handleOpen(userInfo)`, `getPreferences` / `setPreferences`, `requestPermission`, `openSettings`; errors are `RezifyError`.
- **Registration:** the Android state machine (2.10) without a background worker: state is saved at once and sent in the app with retries (2, 8, 30, 120, then every 300 s, or a longer Retry-After up to an hour) while it runs, and at each start, foreground or unlock; a background task covers a logout right before the app closes.
- **Refused logout:** APNs may hand the same token back after unregistering, so the device leaves APNs (checked after every sync) and stays unreachable until a login the server accepts (Android retires the token instead).
- **Opens:** the SDK sits in front of the app's notification delegate and passes calls on (once: never re-chained, so two chaining SDKs cannot loop), answering Rezify's own notifications itself; opens are queued on disk (20) and deduplicated (50).
- **Storage:** one JSON file per app key in Application Support, out of backups, protected until the first unlock. While it is unreadable (restart, not unlocked) changes wait in memory and are replayed on it, and nothing is sent.
- **Security:** no redirects, ephemeral session, the hash is hidden from descriptions and dumps, ids and hashes with control characters are refused, https required for `pk_live_`.
- **Tests:** `swift test` (Linux), `live-test.sh` against `dev/up.sh`, `typecheck-ios.sh` (iOS-only files and the wrappers' Swift against stubs); CI workflow `mobile-sdks`; `apple` (by hand) builds with Xcode.
- **Not yet (📋):** Xcode build, device checklist (`sdks/ios/README.md`), publishing (Swift Package Manager needs a mirror repository).

- **Inbox** (4.4): `Rezify.inbox`, as Android (2.10), async; `onChange` on the main actor, an `InboxSubscription` that stops when released. The stream is dropped as the app leaves the foreground (iOS suspends it and a dead connection looks alive) and taken up at once when it returns. Code: `Inbox.swift`, `StreamDelegate` in `Client.swift`.

### 2.13 Flutter and React Native SDKs 🚧 (Phase 3.5: Android built; iOS side never built)
- **Where:** `sdks/flutter` (`rezify_flutter`; Flutter 3.24+) and `sdks/react-native` (`@rezify-labs/react-native`, TurboModule, New Architecture, 0.80+), Apache-2.0. Thin calls into the native SDKs: `start`, `login`, `logout`, `requestPermission`, `getPreferences`, `setPreferences`, `batteryGuidance`, `openBatterySettings`.
- **Inbox** (4.4): `Rezify.inbox` with the same calls; Dart `changes` (a broadcast stream over an EventChannel), JavaScript `onChange` (a TurboModule event emitter, one native subscription for all listeners).
- **Errors:** `RezifyException` / `RezifyError` with `code` `not_started`, `not_logged_in`, `invalid_argument` or `server` (status, retryable, retryAfterSeconds).
- **Late start:** Dart and JavaScript start after the activity or app did, so the wrappers pass the launch intent on (Android) and `Rezify.prepare()` catches the launch tap (iOS; React Native apps call it in AppDelegate). The Android SDK remembers the last `init`'s server, so its workers and a new token work before Dart or JavaScript runs.
- **Dependency:** the Android SDK is on Maven Central (`io.github.rezify-labs:rezify-android:0.1.1`); before that it came from Maven Local (`io.github.rezify-labs:rezify-android`, `:rezify:publishReleasePublicationToMavenLocal`) until Maven Central; the `Rezify` pod by path.
- **Tests:** Dart and Vitest unit tests; `scripts/check.sh` and `scripts/android-build.sh` build a fresh Android app with the package; CI workflow `mobile-sdks`.

### 2.14 In-app inbox 🚧 (Phase 4; storage and API ✅ 4.1, realtime ✅ 4.2, Web SDK ✅ 4.3, mobile SDKs ✅ 4.4; iOS never built with Xcode)
Design: `docs/specs/2026-11-30-inbox-design.md`; plans `docs/plans/2026-11-30-phase-4.1-inbox.md`, `docs/plans/2026-11-30-phase-4.2-realtime.md`; guide `docs/operations/realtime-inbox.md`.
- **Opt-in:** `inbox` on a send, or on a workflow (its sends then always do); off by default. Copied into the notification's content, so the pending approval shows it. Dashboard: a checkbox on Send (written messages) and in the workflow dialog.
- **Who gets an item:** every subscriber of the audience, with or without a device. Opt-outs of the category apply (not to critical sends); quiet hours and frequency caps do not, because an item is silent. The batch worker writes a batch's items (one statement) before it queues the pushes; a batch delivered twice adds nothing.
- **Storage:** `inbox_items` (migration 00029), one small row per subscriber pointing at the notification, partitioned by month (`created_at` is the notification's), forced RLS, dropped with notifications after 13 months (`rezify_ensure_inbox_partitions`, `rezify_drop_old_inbox_partitions`). No foreign keys: a broadcast would lock every subscriber row. **Deleting a subscriber (not built yet) must delete its items.**
- **Reading:** the text is resolved when read, for the subscriber's locale and attributes now; an item whose template no longer renders is left out and marked read (the user could not clear it from the count). Only the one or two locale variants the reader can get are fetched.
- **API** (`ClientService`, verified subscriber only; anonymous is 403): `ListInbox` (`GET /v1/client/inbox`: view inbox, unread or archived; 1 to 50 a page, keyset; unread count up to 100 meaning "99+"), `UpdateInbox` (`POST /v1/client/inbox:update`: up to 50 ids; read, unread, archive, unarchive; unknown ids are ignored and the answer is the same), `MarkAllInboxRead` (`POST /v1/client/inbox:readAll`: up to `before`, at most 10,000 a call). Limit: `REZIFY_RATE_LIMIT_INBOX` (`1,30`) per subscriber, in the per-device buckets' memory.
- **Robustness:** every change locks its rows in one order, so two devices of a user cannot deadlock. A missing month partition is made by the worker; if that fails, the push still goes and the items are skipped (logged).
- **Live changes** (4.2): `GET /v1/client/inbox/stream`, Server-Sent Events, served by the `realtime` role (not part of the protobuf contract; described in `openapi/rezify.yaml`). The same headers and limits as other client calls (`clientAuth`, with its own 30 s environment cache); a request body is refused; verified subscriber only.
  - Events are hints: `changed` with the unread count, on connecting and after each change; `replaced` when a sixth stream of a subscriber on one process takes the oldest's place. Heartbeat 25 s, write deadline 10 s, a stream lives 50 to 60 minutes. No replay, no `Last-Event-ID`.
  - Announcements go out after the commit, from the batch worker and from `UpdateInbox`/`MarkAllInboxRead`, over Redis pub/sub (one channel per Redis database, up to 1,000 subscribers a message) or an in-process bus with the memory queue. A failure to announce never fails the batch or the call. A reconnect to Redis marks every connected subscriber as changed.
  - The hub counts unread items 1,000 subscribers per query, at most one round a second, and spreads events to 2,000 a second per process, one round after another (30 s at most, and faster if that would not be enough). Up to 100 single-user changes or newly opened streams a round are sent at once.
  - Limits per process: `REZIFY_REALTIME_MAX_STREAMS`, `REZIFY_REALTIME_MAX_STREAMS_PER_IP`, 5 per subscriber, 1,000 unverified.
- **Files:** `internal/api/inbox.go`, `internal/api/inboxstream.go`, `internal/realtime`, `internal/store/inbox.sql`, `internal/worker/worker.go` (`toInbox`, `announce`).

## 3. Security model (for a security page and SECURITY.md)

| Topic | Status | Where |
|---|---|---|
| Tenant isolation: `InEnv` scoping, forced RLS, catalog test for every `env_id` table | ✅ | `internal/store`, spec 9.6 |
| Database role split; runtime role owns nothing; audit log append-only by grants and triggers | ✅ | migrations 00002/00003, `docs/operations/database-roles.md` |
| Envelope encryption: per-secret data keys, versioned master keys, AAD per row, compare-and-swap rotation | ✅ | `internal/secrets`, `internal/credentials` |
| API keys: SHA-256 only, display prefix, uniform failures, bad-key cache, throttled `last_used_at` | ✅ | `internal/auth` |
| Input limits and error hygiene: no ids or input echoed; NUL bytes, body sizes, attribute limits | ✅ | `internal/api` |
| TLS policy, HSTS, refusal of plain HTTP on public addresses | ✅ | `internal/tlsserve` |
| Rate limits (address, failed logins, key); spoof-resistant client addresses behind trusted proxies | ✅ | `internal/ratelimit`, `internal/clientip`, `docs/operations/rate-limits.md` |
| Client SDK identity verification: sealed HMAC secrets with graceful rotation; separate servers for service and app keys; anonymous callers cannot take over devices | ✅ | `internal/idv`, `internal/api/client.go` |
| Dashboard login: Argon2id with bounded parameters and concurrency, uniform failures, `__Host-` session cookies with CSRF tokens, single-use TOTP codes, per-role authorization test for every procedure | ✅ | `internal/members`, `internal/api/dashboard.go` |
| Supply chain: SHA-pinned actions, 14-day cooldown (security fixes excepted), signed releases, SBOM, govulncheck | ✅ | `.github/`, `CONTRIBUTING.md` |
| Independent security reviews and their findings | ✅ | each phase plan in `docs/plans/` |

## 4. Architecture (for contributors)

| Topic | Status | Where |
|---|---|---|
| Overall design, roles, data model, scalability targets | ✅ design | `docs/specs/2026-11-25-rezify-core-design.md` |
| Rate limiter contract (memory, Redis Lua GCRA, Redis-with-fallback) | ✅ | `internal/ratelimit/ratelimittest` |
| Queue contract (21 cases), memory driver, Redis Streams driver (Lua fetch, per-delivery deadlines) | ✅ | `internal/queue`, `docs/plans/2026-11-25-phase-1.2-redis-queue.md` |
| Store: goose migrations, sqlc queries, `InEnv`/`Admin` | ✅ | `internal/store`, `make sqlc-generate` |
| Partitioned tables: the partition and retention functions run as owner (`SECURITY DEFINER`), partitions grant nothing, the catalog tests check them separately; `Store.TryLead` leader election | ✅ | migration 00007, `internal/store` |
| Pipeline jobs and queues (`plan`, `batch`), stored content and locale resolution | ✅ | `internal/pipeline` |
| Planner: lease claim, resumable keyset fan-out, backpressure through `queue.Driver.Depth` | ✅ | `internal/planner`, migrations 00008/00009 |
| Batch worker: one query per table per batch, paged devices, delivery jobs per provider (bulkhead) keyed by their contents | ✅ | `internal/worker`, `internal/pipeline` |
| Provider workers: sender interface and answer classes, FCM (JWT bearer grant on the standard library), dedupe, retries as new jobs, bulk outcome writes | ✅ | `internal/provider`, `internal/deliver`, migration 00010 |
| Access-token cache shared by providers with OAuth-style tokens (one mint for all callers, refusals remembered for a minute, the refusal policy before and after a delivery) | ✅ | `internal/provider/tokens` (HMS, OPPO, vivo, Honor) |
| UnifiedPush allowlist cache (read every 30 s outside the lock, last list kept on failure, empty before any read) and the public-address dialer | ✅ | `internal/pushservers`, `internal/provider/unifiedpush` |
| Provider contract suite: sends, gone tokens trusted after a delivery, per-device auth errors, multi-device tokens, retries, deadlines, concurrency, no secrets in results | ✅ | `internal/provider/providertest` (HMS, Xiaomi, OPPO, vivo, Honor) |
| Template engine: logic-less, parsed when saved, bounded renders, values never treated as source; fuzzed | ✅ | `internal/template` |
| Code generation: buf + plugins in pinned tool modules | ✅ | `tools/`, `make proto-generate` |
| Fake providers for tests and load tests; every HTTP fake on one address (`fakeproviders.NewAll`) | ✅ | `test/fakeproviders`, `rezify-fakes` |
| Load harness: containers, seeding, Rezify as real processes, k6 scenarios, exact-count checks, `pg_stat_statements` and `auto_explain` reports | ✅ | `cmd/rezify-load`, `test/load`, `docs/plans/2026-11-26-phase-1.8-load-tests.md` |
| Concurrency defaults from the load tests: 64 provider jobs and 256 sends per provider per process, 32 batches, a 32-connection pool | ✅ | `internal/deliver`, `internal/worker`, `internal/store` |
| Testing practice: real PostgreSQL/Redis via testcontainers, mutation checks, independent reviews | ✅ | `CONTRIBUTING.md`, phase plans |

## 5. Contributor guide ✅
`CONTRIBUTING.md`, `make check`, the CLA (`CLA.md`, signed by a pull request comment; `.github/workflows/cla.yml` keeps signatures on the `cla-signatures` branch), Conventional Commits, and DTO/schema rules in `CLAUDE.md`.
