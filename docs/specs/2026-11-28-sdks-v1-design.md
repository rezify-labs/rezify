# Rezify SDKs v1: Design

> 2026-11-28. Core spec: `docs/specs/2026-11-25-rezify-core-design.md` (sections 9.4, 12 and roadmap phase 3). Client API guide: `docs/operations/identity-verification.md`. The owner left order and technical choices to the implementer.

## 1. Goal

An app developer adds one library and, with a few lines, their app:

1. registers its push token with Rezify (anonymous, then tied to the signed-in user),
2. proves the user's identity with the hash their backend computes (required in production),
3. reports when a notification is opened,
4. reads and sets the user's preferences and quiet hours,
5. on Android, asks for the notification permission and guides the user past OEM battery savers that kill push.

Platforms, in build order: **Android**, **Web**, **iOS**, then **Flutter** and **React Native** (thin wrappers over the native SDKs). Android goes first because the owner's apps (BanglaReels, MuslimReels) are Android, and their Firebase project is ready.

Not in v1: the in-app inbox (Phase 4), rich media beyond one image, action buttons, JWT/JWKS identity (HMAC only; core 9.4 lists both, JWT follows).

## 2. Server work SDKs need (Phase 3.1)

| Need | Change |
|---|---|
| The app must know which notification it is opening | Every push carries the notification id in its data as `rezify_nid` (FCM, HMS and the Chinese OEMs in `data`; APNs as a custom key; Web Push already has `notification_id`). A payload key starting with `rezify_` is reserved and refused at send. |
| Opens | `ClientService.ReportOpened` (`POST /v1/client/opens`, body `notificationId`, `provider`, `token`). Same auth as the other client calls. |
| Open counts | `GetNotification` gains `opened`; the dashboard's notification detail shows it. |
| Webhook | `delivery.opened` (`notificationId`, `deviceId`, `subscriberId` external id or empty, `openedAt`). |

**ReportOpened rules:**
- The token must be an active device of the environment (looked up by its hash, as `DeactivateDevice` does); the notification must belong to the environment and be at most 30 days old. Anything else answers 200 and records nothing, so the call reveals neither tokens nor notification ids.
- One open per device and notification: `delivery_opens (env_id, notification_id, device_id, opened_at)`, primary key on the first three, `ON CONFLICT DO NOTHING`, forced RLS. The webhook event is written only when the row is new.
- It does not check that the device was a target (that lookup would need a new index on the partitioned `deliveries` table). A device can therefore mark at most one open per notification id it knows. Ids are UUIDv7 and reach only the notification's own recipients, but every recipient of a broadcast holds the same id: an app user can register made-up tokens anonymously and report an open for each, so open counts are client-reported, like any app analytics, and not proof. Rate limits per address, per environment and per device bound it.
- Kept 90 days, pruned by maintenance in bounded batches.

## 3. Android SDK (Phase 3.2)

| Topic | Decision | Why |
|---|---|---|
| Where | `sdks/android/` (Gradle, Kotlin library module `rezify`, package `io.github.rezifylabs.rezify`, and a `sample` app), Apache-2.0 | Core 12: SDKs in the repo first |
| Versions | minSdk 23, compile/target 35, Kotlin 2, Java 17 toolchain | Covers ~99% of active devices; target 35 is the Play requirement |
| Dependencies | `firebase-messaging`, `androidx.work`, `androidx.core`. HTTP with `HttpURLConnection`, JSON with `org.json` (both in Android) | Small and few: every dependency is the app's dependency |
| Entry points | `Rezify.init(context, appKey, baseUrl)`; `Rezify.login(externalId, hash)`; `Rezify.logout()`; `Rezify.getPreferences()`, `setPreferences(...)` (suspend functions); `Rezify.requestPermission(activity)`; `Rezify.batteryGuidance(context)` | One object, as most push SDKs do |
| Token | `RezifyMessagingService` (a `FirebaseMessagingService`) registers on `onNewToken`; apps with their own service call `Rezify.onNewToken(token)` | Works with and without an existing FCM service |
| Registration | Through a unique WorkManager job with exponential backoff, so it survives no network and process death; it re-registers on init when the token, user or app version changed | Registration must never be lost silently |
| Installation id | A random UUID kept in the app's private storage, sent as `installation_id` | One phone = one identity (core 1.7b) |
| Logout | Deactivates the device as the user the server last saw, then re-registers the token anonymously, so the next user does not receive the previous user's pushes | An anonymous registration leaves a user's active device alone (server rule), so deactivating first is what frees it; the device stays reachable for anonymous sends |
| Opens | A lifecycle callback reads `rezify_nid` from the launch intent (FCM puts data in the extras when the user taps a system notification) and reports once; `Rezify.handleOpen(intent)` for apps that route taps themselves | No code needed in the common case |
| Notification display | The system tray shows FCM `notification` messages when the app is in the background or killed; in the foreground the SDK shows the same notification on the channel `rezify_default` | The system path is the one OEM battery savers kill least |
| Permission | `requestPermission` asks for `POST_NOTIFICATIONS` on Android 13+, and is a no-op below | Android 13 needs it at runtime |
| OEM guidance | `batteryGuidance` returns the settings intent and a short explanation for Xiaomi, OPPO/realme, vivo, Huawei/Honor, Samsung and others (ignore battery optimisation), or null when nothing is needed | Core roadmap: OEM battery guidance |
| Secrets | The SDK holds only the public app key and the hash from the developer's backend; tokens are never logged | Core 9.4 |
| Errors | Calls fail with `RezifyException` (status, message); background registration retries, logs at debug only | |

**Tests:**
- JVM unit tests (JUnit, MockWebServer) for the client: headers, bodies, retries, error mapping, and the login/logout re-registration rules.
- An instrumented test on an emulator against a local Rezify (fake FCM) for the service and the open flow, when an emulator is available.
- On a real phone (owner): a checklist in `sdks/android/README.md`: receive, tap, the open counted in the dashboard, login and logout, the battery guidance on one OEM phone.

## 4. Web SDK (Phase 3.3)

`sdks/web` (TypeScript, npm `@rezify-labs/web`): `start`, `subscribe()` (permission, service worker, `PushManager.subscribe` with the environment's VAPID key, given as the `vapidPublicKey` option: there is no client API to fetch it), `login`, `logout` (same rule as Android: deactivate as the old user, then register anonymously), preferences, and a service worker helper that shows the notification and reports the open on click. Calls use the Connect protocol (POST), which the client API's CORS policy allows; the REST mapping's PUT would fail the browser's preflight. Tests: Vitest for the client, rules and worker; a contract test and Playwright with Chromium against a real server (a browser's push service cannot be reached in CI, so the subscription is stubbed and pushes are delivered to the worker through DevTools).

## 5. iOS, Flutter, React Native (Phase 3.4–3.5)

iOS (Swift Package, APNs, `UNUserNotificationCenter`) needs a Mac or a macOS runner and an Apple Developer account (owner). Flutter and React Native wrap the native SDKs and follow them. Built ahead of the Mac and account on 2026-11-30 (owner): `docs/plans/2026-11-30-phase-3.4-3.5-ios-flutter-react-native.md`.

## 6. Sub-phases

1. **3.1 server:** `rezify_nid` in payloads, `ReportOpened`, `delivery_opens`, `delivery.opened`, open counts. Server gate as before (tests on real Postgres and Redis, reviews, `EXPLAIN`, load check on the send path since payloads change).
2. **3.2 Android SDK** and sample app.
3. **3.3 Web SDK.**
4. **3.4 iOS**, **3.5 Flutter and React Native**, when the owner's Apple account and Mac are ready.
