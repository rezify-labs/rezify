<p align="center"><img src="brand/rezify-cover.jpg" alt="Rezify: all brands, all platforms, one notification platform. Rezify sends one notification to iPhones, Android, Huawei, Xiaomi, OPPO, vivo, Honor, browsers and de-Googled phones."></p>

<h1 align="center">Rezify</h1>
<p align="center"><b>All brands. All platforms. One notification platform.</b></p>
<p align="center">Open source notification infrastructure. Push, in-app, email, SMS and chat from one self-hosted service.</p>

> **Status: pre-alpha.** Phase 1 (core) is nearly done: the delivery pipeline and every push provider are built and load-tested; the dashboard, the SDKs and the in-app inbox come next. Nothing here is ready for production yet.

## What Rezify will do

- Send push notifications through FCM, APNs, Web Push, Huawei (HMS), Xiaomi, OPPO, vivo, Honor and UnifiedPush from one API, reaching each phone once through the service its system keeps alive.
- Serve many apps and many backend services from one install, each app with development and production environments.
- Let teams configure everything from a web dashboard: credentials, templates, segments, workflows.
- Scale out by role (`api`, `planner`, `worker`, `scheduler`, `realtime`) on PostgreSQL and Redis.

Read the [core design](docs/specs/2026-11-25-rezify-core-design.md) for the full picture.

## Load test results

Every number below comes from one command (`rezify-load`, Phase 1.8) on a single 8-core, 12 GB laptop that ran **everything at once**: PostgreSQL, Redis, Rezify, fake push providers answering after 50 ms, and the load generator. Each run checks exact counts, not samples: every phone delivered once, none lost, none sent twice.

**Broadcast: one notification to every phone**

| Phones | Worker processes | Time | Throughput | Result |
|---|---|---|---|---|
| 2,000 | 1 | 0.9 s | 2,300/s | ✅ each phone exactly once |
| 20,000 | 1 | 3.0 s | 6,700/s | ✅ each phone exactly once |
| 50,000 | 1 | 7.2 s | 6,900/s | ✅ each phone exactly once |
| 200,000 | 1 | 42 s | 4,800/s | ✅ each phone exactly once |
| **1,000,000** | **4** | **2 min 23 s** | **7,000/s** | ✅ **each phone exactly once** (target: under 5 min) |

A fifth of the phones held two push identities (a Huawei or Xiaomi token plus FCM); each was reached once, through its vendor's own service.

**Transactional: a one-time code to one user, accepted → handed to the provider**

| Rate | p50 | p99 | Result |
|---|---|---|---|
| 200/s | 57 ms | 62 ms | ✅ all delivered once |
| 300/s | 59 ms | 338 ms | ✅ all delivered once |
| 500/s | 849 ms | 1.2 s | all delivered once; the laptop's CPU was full |

The fake provider's own 50 ms is inside these numbers.

**Token registration**

| Rate | p50 / p95 | Result |
|---|---|---|
| 1,000/s | 3.4 / 25 ms | ✅ no errors, a device row for every request |

**At 10 million subscribers and 12 million devices**, sampled query plans during a broadcast showed no sequential scan of any large table: every query used its index. The slowest page queries took about 0.4 s each on the laptop's disk; a covering index to speed them up is the next step.

The spec's targets for transactional sends (2,000/s at p99 under 1 s) and registration (5,000/s per API node) assume PostgreSQL and the API on servers of their own; on the shared laptop the CPU ran out first, and nothing was ever lost or duplicated while it did. The full method, every run and what the load tests changed in Rezify are in [the Phase 1.8 plan](docs/plans/2026-11-26-phase-1.8-load-tests.md).

## Build from source

Requires Go 1.26 or newer.

```bash
git clone https://github.com/rezify-labs/rezify.git
cd rezify
make build
REZIFY_QUEUE_DRIVER=memory ./bin/rezify serve --roles api
curl localhost:8080/healthz
```

With PostgreSQL set up as in [docs/operations/database-roles.md](docs/operations/database-roles.md):

```bash
export REZIFY_DATABASE_URL=postgres://rezify:...@localhost/rezify
REZIFY_MIGRATION_DATABASE_URL=postgres://rezify_owner:...@localhost/rezify ./bin/rezify migrate
./bin/rezify admin create-app "My App"            # prints the environment ids
./bin/rezify admin create-service backend          # prints the service id
./bin/rezify admin create-key <service> <env> subscribers:write,subscribers:read
REZIFY_QUEUE_DRIVER=memory ./bin/rezify serve --roles api &

curl -X PUT localhost:8080/v1/environments/<env>/subscribers/user-1 \
  -H "Authorization: Bearer rzf_test_..." -H "Content-Type: application/json" \
  -d '{"locale":"bn-BD","attributes":{"plan":"free"}}'
```

The same API speaks gRPC on the same port; the contract is in `proto/rezify/v1`.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report security issues privately, as described in [SECURITY.md](SECURITY.md).

## License

The Rezify server is licensed under [AGPL-3.0](LICENSE). Client and server SDKs are licensed under Apache-2.0.
