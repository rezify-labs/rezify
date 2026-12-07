# Changelog

## v1.0.2 (server), SDKs 0.1.1

- Anonymous devices not seen for 180 days are deleted by maintenance (migration 00030 adds a partial index, built concurrently). This bounds what the public app key can add.
- Android, Web and iOS SDKs 0.1.1 register again every 30 days even when nothing changed, so devices still in use are never pruned.

## v1.0.1

Hardening from the v1.0 security review; no API changes.

- Dashboard viewers and editors see webhook endpoint URLs without their query, which may hold a receiver's token.
- The webhook egress guard also refuses `3fff::/20` and `5f00::/16`.
- Single-host deploy: Redis gets its password through stdin, not its command line; the README explains the shared origin of the site and the dashboard.

## v1.0.0

The first public release.

### Server
- One install for many apps, each with development and production environments; backend services call the API with scoped keys (`rzf_live_` production, `rzf_test_` development).
- One protobuf contract served as REST, gRPC, gRPC-Web and Connect, with an OpenAPI description.
- Push through FCM, APNs, Web Push, Huawei (HMS), Xiaomi, OPPO, vivo, Honor and UnifiedPush, with per-device routing between a phone's push identities, retries, dedupe and token cleanup.
- Delivery pipeline: trigger API with idempotency keys, transactional outbox, planner, batch worker, transactional and bulk lanes, backpressure.
- Subscribers, devices, preferences per category, quiet hours per timezone, frequency caps.
- Templates with locales and workflows.
- Event webhooks (`notification.accepted`, `delivery.sent`, `delivery.failed`, `device.invalidated`, `delivery.opened`), HMAC-signed, with a delivery log and replay.
- Client API for SDKs with identity verification (HMAC), device rules, opens and preferences.
- In-app inbox: storage, API and live updates over Server-Sent Events (`realtime` role).
- Members, roles, sessions with TOTP, audit log, and a second person's approval for production sends from the dashboard.
- Security: forced row-level security on every tenant table, a runtime database role that owns nothing, envelope encryption of provider secrets and webhook secrets, an egress guard for webhooks, rate limits per address, key, environment and device.

### Dashboard
- Setup with credential upload and a test send, compose and send, templates and workflows, subscribers, notifications with delivery and open counts, overview, API keys, members, webhooks.

### SDKs
- Android, iOS, Web (with a `<rezify-inbox>` element), Flutter and React Native: registration, identity verification, opens, preferences and the inbox. Android includes OEM battery guidance.

### Operations
- Single-host Docker Compose deployment (`deploy/single-host`), signed container images and SBOMs on release.

### Known limits
- iOS SDK not yet built with Xcode or run on an iPhone; SDK packages not yet published to their registries.
- The Android SDK registers FCM tokens only; vendor push modules come later.
- Email, SMS and chat channels come after v1.
