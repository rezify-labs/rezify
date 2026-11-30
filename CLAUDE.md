# Rezify

Open source, self-hosted notification platform: push, in-app, email, SMS and chat from many apps and many backend services, configured from a web dashboard. Written in Go. Server is AGPL-3.0, SDKs are Apache-2.0.

- Repo: `github.com/rezify-labs/rezify` (private until v1.0)
- Go module: `github.com/rezify-labs/rezify`
- npm scope: `@rezify-labs` (unscoped `rezify` is kept for the CLI)
- Image: `ghcr.io/rezify-labs/rezify`

## Where things are

| Path | What |
|---|---|
| `docs/specs/2026-11-25-rezify-core-design.md` | **Core design: read this first.** Tenancy, pipeline, data model, scalability, security, roadmap |
| `docs/specs/` | One design spec per sub-project (core, dashboard, SDKs, ...) |
| `docs/plans/` | Implementation plans, one per phase |
| `docs/TOPICS.md` | **Documentation register:** every user-facing feature, where it lives, its settings and decisions. Update it in the same PR as the change |
| `brand/` | Logo source (SVG) and exported PNGs |
| `LICENSE` | AGPL-3.0 (server). Each SDK directory carries its own Apache-2.0 `LICENSE` |
| `.private/` | Owner's private notes. Gitignored, never commit or quote it in public files |
| `cmd/rezify`, `cmd/rezify-fakes` | The binary, and the fake-provider runner for load tests |
| `internal/` | One package per concern: `cli`, `config`, `health`, `httpserver`, `queue`... |
| `internal/queue/queuetest` | Contract suite every queue driver must pass |
| `internal/store` | PostgreSQL: goose migrations (`migrations/`), sqlc queries (`queries.sql` → `db/`, regenerate with `make sqlc-generate`), `InEnv` scoping + row-level security |
| `internal/secrets` | Envelope encryption (AES-256-GCM data keys wrapped by versioned master keys, AAD per row) |
| `internal/auth` | Service API keys: `rzf_live_` production-only, `rzf_test_` development-only, SHA-256 stored |
| `internal/credentials` | Provider secrets sealed at rest, audited, rotated by `rezify keys rotate` |
| `proto/rezify/v1` | **API contract (source of truth).** `make proto-generate` → `internal/gen`, `openapi/gen`; never edit generated files |
| `internal/api` | Handlers for every protocol; `procedureScopes` (deny by default) and `environment()` guard every call |
| `tools/`, `tools/buf/` | Pinned codegen tools, run with `go tool -modfile=...` |
| `internal/realtime` | Live inbox: the change bus (Redis pub/sub or in-process) and the hub of open streams; the SSE handler is `internal/api/inboxstream.go` |
| `internal/queue/redisqueue` | Production queue driver (Redis Streams + Lua); its tests start Redis with testcontainers (`go test -short` skips them) |
| `openapi/rezify.yaml` | API contract (OpenAPI 3.0.3); a test fails if the router differs |
| `test/fakeproviders` | Fake FCM, APNs and Web Push used by all tests |
| `Makefile` | `make check` runs every CI gate locally |

Everything for this project lives inside this folder. There is no need to search elsewhere on the machine.

## Fixed decisions (see the spec for the reasons)

- One install = one company. Inside it: apps, each with `development` and `production` environments, and services that call the API with scoped keys. No `org` table. Every tenant row carries `env_id`.
- Omnichannel core (subscriber, preference, workflow, template, provider plugin). Channels ship in tiers: v1 push (FCM, APNs, Web Push) and the in-app inbox.
- Go, PostgreSQL and Redis. Queue is a pluggable `queue.Driver`: own Redis Streams driver first, NATS JetStream later. No asynq.
- pgx + sqlc (no ORM), chi, goose migrations, React + Vite dashboard embedded with `go:embed`.
- API: one protobuf contract served as REST, gRPC, gRPC-Web and Connect (connect-go v2 + Vanguard), confirmed by spike 1.1 (`docs/spikes/`). One interceptor applies auth, scopes and rate limits to every protocol. Event webhooks are HMAC-signed; the realtime inbox uses SSE and WebSocket (spec 4.1).
- Every provider implements the same `Provider` interface and passes one shared contract test suite against an in-repo fake server.

## Rules for working here

- **Claude commits, reviews and merges its own PRs** (owner OK, 2026-11-28): branch from `main`, PR into `main`, merge only after the full gate below and green CI. Never push to `main` directly.
- **No AI attribution** in commits, PRs or comments (no `Co-Authored-By`, no "Generated with" footer).
- Commits use the owner's personal identity (`mdarifahammedreza@gmail.com`), never a work email.
- Every change goes through: plan → build (tests first) → test (real Postgres/Redis via testcontainers) → security review (own review plus an independent one, verify every finding) → load check (2k / 20k / 50k against the fake providers, `EXPLAIN ANALYZE` on hot queries) → PR.
- Scale-first: set-based queries, keyset pagination, bulk writes, no N+1, no unbounded queries.
- Secrets never appear in logs, errors, metrics or API responses. Error messages do not reveal whether an id exists.
- PostgreSQL: migrations run as the owner role; Rezify runs as `rezify_runtime`, which owns nothing. Every new table needs its GRANT in the same migration, and env-scoped tables need forced RLS; tests enforce both.
- Keep comments short and only for the "why".
- Every change that adds or alters behaviour updates `docs/TOPICS.md` (topic, status, code paths, settings, decisions), so future documentation never needs a codebase audit.
