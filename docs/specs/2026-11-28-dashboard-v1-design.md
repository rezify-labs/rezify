# Rezify Dashboard v1: Design

> 2026-11-28. Core spec: `docs/specs/2026-11-25-rezify-core-design.md` (sections 3, 9.5, 9.8, 12 and roadmap phase 2). Owner's decisions (2026-11-28): Tailwind + Radix; English first behind i18n; production sends from the dashboard need a second member's approval. Ordering and technical choices were left to the implementer, planned for few, larger PRs.

## 1. Goal

A member signs in to the web dashboard served by the Rezify binary itself, and can do everything an integration needs without the CLI or curl:

1. connect a push provider and prove it works (a test send),
2. create API keys for backends,
3. write templates and workflows, with locales and a live preview,
4. find a subscriber and see their devices, preferences and quiet hours,
5. compose and send a notification, then watch its counts,
6. register webhook endpoints and read their delivery log, with replay,
7. manage members and their roles.

Not in v1: OIDC SSO and WebAuthn (TOTP exists), the large-send rule for API keys (core 9.8; dashboard production sends are always approved, section 2), analytics charts beyond a notification's counts, dead-letter inspection, dark-launch features of later channels (email, SMS, in-app).

## 2. Users and permissions

Roles exist already (Phase 1.9, `docs/operations/members.md`): an install `owner`, and per app `admin`, `editor` or `viewer`.

| Action | viewer | editor | admin | owner |
|---|---|---|---|---|
| Read anything in the app's environments (subscribers, templates, workflows, notifications, webhooks and their log) | ✓ | ✓ | ✓ | ✓ |
| Templates and workflows (not critical ones), compose and send | | ✓ | ✓ | ✓ |
| Critical workflows (`workflows:critical`) | | | ✓ | ✓ |
| Provider credentials, test sends | | | ✓ | ✓ |
| API keys, webhook endpoints and replays | | | ✓ | ✓ |
| Roles on the app | | | ✓ | ✓ |
| Apps, environments, members, require TOTP | | | | ✓ |

**Production sends need a second member (owner's decision):**
- A send to a production environment from the dashboard is stored as `pending_approval`: not planned, not queued, nothing reaches a device.
- Another member with editor or a higher role on the app approves it, or rejects it. Approval accepts it in one transaction (status and outbox row), exactly as the API would have.
- The requester can never approve their own send, owner included. An install with one member sends to production through an API key, or adds a second member.
- A pending send expires after 24 hours. Every request, approval, rejection and expiry is audited.
- The approver sees the full content, the audience and its estimate before deciding.
- Development sends are not held. Sends by API keys are unchanged.

## 3. Architecture

| Topic | Decision | Why |
|---|---|---|
| Where | `dashboard/` (React + TypeScript + Vite), built into `internal/dashboardui` and embedded with `go:embed`; served by the `api` role at `/` (the API keeps `/v1/` and the RPC paths) | Core spec 12; one binary, same origin, so the session cookie never crosses sites |
| Talking to the server | The dashboard server (Phase 1.9's third Connect server, session cookie + `X-Rezify-CSRF`) gains the existing services: `SubscriberService`, `NotificationService`, `TemplateService`, `WorkflowService`, `WebhookService`, plus the new ones in section 4. Handlers are shared; only the caller differs | One contract, one validation path. No second implementation of any rule |
| Authorization | A `dashboardPermissions` table maps each procedure to the least role (viewer, editor, admin, owner), denied by default, like `procedureScopes` for keys. `environment(ctx, id)` accepts a member caller and checks their role on the environment's app. A test fails if a dashboard procedure has no entry, and every procedure is tested for each role | Core 9.5: "enforced on the server for every route, denied by default; a route without a declared permission fails a CI check" |
| Audit | The member is the actor (`member:<id>`) wherever a service key is today | Who did what, whichever door they used |
| Client | TypeScript clients generated from the protos (`buf` + `protoc-gen-es`, Connect-ES), TanStack Query for fetching and caching, React Router | The proto stays the single source of truth; no hand-written API layer to drift |
| UI kit (owner) | Tailwind CSS with Radix UI primitives (accessible, unstyled), a small own component set; colors from `brand/` | Small bundle, no heavy design system to fight, accessible by default |
| Language (owner) | English only in v1, with every string behind an i18n function so Bangla can follow | Costs nothing now to keep the door open |
| Security headers | Strict CSP (`default-src 'self'`; no inline script or style; `connect-src 'self'`; `frame-ancestors 'none'`), `X-Content-Type-Options: nosniff`, `Referrer-Policy: same-origin`; hashed asset names cached for a year, `index.html` never cached | Core 9.5; XSS cannot load or send anywhere else |
| Secrets in the UI | Shown once in a copy box (API keys, webhook secrets), never stored in the browser; credential uploads are read from a file input and sent, never echoed | Core 9.2 |
| Build | `make dashboard` (npm ci + vite build); `make build` embeds the result; CI builds it, runs `npm audit` (core 10), type checks, unit tests (Vitest) and Playwright end-to-end tests against a real server (testcontainers Postgres and Redis, fake providers) | One binary still builds with one command |

## 4. Backend work the screens need

| Screen | New or changed API (all also served to members, per section 3) |
|---|---|
| Shell | `ListApps` / `ListEnvironments` for the member (only apps they hold a role on; all for the owner); owner-only `CreateApp` |
| Setup wizard | `CredentialService`: `SetCredential` (upload; returns the fingerprint, never the secret), `ListCredentials` (provider, fingerprint, updated), `DeleteCredential`, `TestSend` (one device or a token, through the real provider) |
| Keys | `KeyService`: `CreateService`, `CreateKey` (scopes, lane, live or test; the key shown once), `ListKeys` (prefix, scopes, last used), `RevokeKey`. Admin on the app |
| Templates | `ListTemplates` (key, latest version, updated), `ListTemplateVersions`; `RenderPreview` (template + payload + optional subscriber → the rendered message, no send) |
| Workflows | `ListWorkflows` |
| Subscribers | `ListSubscribers`: keyset pages, search by external id prefix and by attribute equality (the existing GIN index); `ListDevices` for one subscriber |
| Compose and notifications | `ListNotifications` (keyset by creation, newest first, 13 months as retained); `EstimateAudience` (count for an `all` audience: exact up to 100k, then estimated, core 7); the existing `SendNotification` and `GetNotification`; `ApproveNotification`, `RejectNotification`, and `ListPendingApprovals` for production sends (migration: statuses `pending_approval`, `rejected`, `expired`; the scheduler expires them) |
| Webhooks | Existing (2.2) |
| Members | Existing (1.9), plus `ListApps` for the role picker |

Each list is keyset-paged with a bounded page size, each count is bounded or estimated, and each is checked with `EXPLAIN` on the load-test data set (scale-first rule).

## 5. Screens (routes)

- `/login` (email, password, TOTP code), `/account` (sessions, TOTP enrolment).
- `/:app/:env/` overview: credentials status, recent notifications, failing webhook endpoints.
- `/:app/:env/setup`: wizard: pick a provider, upload its credential, test send to a device token.
- `/:app/:env/send`: compose (inline content or a workflow and payload), audience (list or all, with the estimate), preview per locale, send; then `/:app/:env/notifications/:id` with live counts (polled every 2 s while running).
- `/:app/:env/notifications`: list.
- `/:app/:env/templates`, `/:app/:env/templates/:key`: editor per locale with variables help, live preview against a sample payload and a chosen subscriber, version history; `/:app/:env/workflows`.
- `/:app/:env/subscribers`, `/:app/:env/subscribers/:externalId`: devices, preferences, quiet hours.
- `/:app/:env/webhooks`, `/:app/:env/webhooks/:id`: endpoint, secret rotation, delivery log with replay.
- `/:app/keys`, `/:app/members` (admins), `/settings` (owner: apps, members, TOTP requirement).

An environment switcher (development / production) is always visible; production is marked in color throughout.

## 6. Sub-phases: four PRs, backend before screens (tests first)

Planned to keep reviews and load runs few: all server work lands first, so the screens then need no backend changes and no load runs.

1. **2.3a Server for the dashboard:**
   - member callers in `environment()`, the permission table and its CI check, role tests for every procedure, audit as the member;
   - every new API of section 4 (apps and environments, credentials with test send, keys, lists, preview, estimate);
   - production approval.

   No UI. `EXPLAIN` on each new list and count query against a large seeded set. No 1M broadcast run, because the send path is unchanged except for the approval gate in front of it.
2. **2.3b Shell and setup screens:** the Vite app, embedding, headers, login, account, switchers, the setup wizard, keys. Includes the Playwright harness.
3. **2.3c Content and sending screens:** templates, workflows, subscribers, compose, notifications, approvals.
4. **2.3d Webhooks and members screens**, and the docs pass.

Each ends as before: own review, independent review, mutation checks (server code), and `docs/TOPICS.md`. The screens get Playwright tests per role rather than mutation checks.
