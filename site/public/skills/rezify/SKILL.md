---
name: rezify
description: Integrate and operate Rezify, the self-hosted push and in-app notification platform. Use when sending notifications from a backend (REST, gRPC or Connect), registering devices, wiring the Android or Web SDK, signing users for identity verification, writing templates and workflows, setting preferences, quiet hours or frequency caps, verifying webhooks, uploading push provider credentials (FCM, APNs, Web Push, Huawei, Xiaomi, OPPO, vivo, Honor, UnifiedPush), or debugging why a push did not arrive.
---

# Rezify

Rezify is a self-hosted notification platform. One install serves one company. Inside it are **apps**, each with a `development` and a `production` **environment**, and **services** (backends) that call the API with scoped keys. Subscribers, devices, templates, workflows and credentials all belong to one environment.

Full documentation: `https://rezify.arifahammedreza.com.bd/docs`. Every customer runs their own server, so ask for (or find in config) the base URL; examples below use `$REZIFY`, the environment id `$ENV` and a service key `$KEY`.

## What exists today

- Published: the server (every push service below), the **Android SDK** (FCM), the **Web SDK**, and the **in-app inbox** (server API and Web SDK, see `/docs/inbox`).
- Not yet published (do not write code against them): the iOS SDK, Flutter and React Native packages, the Android add-ons for Huawei, Xiaomi, OPPO, vivo and Honor tokens, and inbox calls in the mobile SDKs. Until then, register iOS (`PROVIDER_APNS`) or Huawei (`PROVIDER_HMS`) tokens from the customer's backend with the server API.

## Ground rules

- **Two kinds of keys, never mixed up.**
  - Service keys (`rzf_live_…` production only, `rzf_test_…` development only) are secrets for backends. Never put one in a mobile app, a web page or a repository.
  - App keys (`pk_live_…`, `pk_test_…`) are public. They only name the environment and go in apps.
- **Identity hash:** apps prove who the user is with `hex(HMAC-SHA256(idv_secret, external_id))`. The backend computes it; the `rzf_idv_…` secret never leaves the backend. Production always requires it.
- **Scopes** on service keys: `notifications:send`, `subscribers:write`, `subscribers:read`, `templates:write`, `workflows:critical`, `webhooks:write`, `analytics:read`. Ask for the narrowest set.
- **Lanes:** `LANE_TRANSACTIONAL` for one-time codes, receipts and alerts; `LANE_BULK` (the default) for campaigns. Bulk sends can be held by quiet hours; transactional never are.
- Errors are `{"code","message","details"}`: 400 invalid input (message names the field), 401 bad key, 403 missing scope or wrong lane or wrong environment kind, 404 not found, 429 rate limited (honour `Retry-After`). Messages never reveal whether an id exists.
- Limits: bodies up to 1 MiB, 15 s per call; audiences up to 1,000 external ids or `all`; subscriber attributes up to 50 keys (~8 KB).

## Getting keys and ids

- Dashboard (`$REZIFY/` or wherever it is served): **API keys** creates service keys (shown once); the app switcher shows each environment's id and public key.
- CLI on the server, with the database and master keys configured:
  ```bash
  rezify admin create-app "Shop"                       # prints both environments and their public keys
  rezify admin create-service checkout
  rezify admin create-key SERVICE_ID ENV_ID notifications:send,subscribers:write 2160h
  rezify admin idv-secret ENV_ID                        # identity verification secret, shown once
  rezify admin set-credential ENV_ID fcm service-account.json
  ```

## Send a notification (backend)

```bash
curl -X POST "$REZIFY/v1/environments/$ENV/notifications" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "audience": {"subscribers": {"externalIds": ["u-123"]}},
  "lane": "LANE_TRANSACTIONAL",
  "content": {
    "title": "Your order has shipped",
    "body": "It will arrive on Thursday.",
    "data": {"screen": "orders", "order": "4821"},
    "localized": {"bn": {"title": "আপনার অর্ডার পাঠানো হয়েছে"}}
  },
  "idempotencyKey": "order-4821-shipped"
}'
```

- Audience is `{"subscribers": {"externalIds": [...]}}` (1–1,000; unknown ids skipped) or `{"all": true}` (must be bulk). `all` reaches subscribers only, never anonymous devices.
- `title`/`body` plain text, each locale variant ≤ 3.5 KB; `imageUrl` https only; `data` ≤ 30 keys; reserved data keys: `from`, `notification`, `message_type`, `google.*`, `gcm.*`, `rezify`, `rezify_*`.
- Always pass `idempotencyKey` when a caller may retry; a repeat within 24 h returns the first notification with `"duplicate": true` and sends nothing.
- Same method over gRPC/Connect: `rezify.v1.NotificationService/SendNotification`.
- Check outcomes: `GET $REZIFY/v1/environments/$ENV/notifications/{id}` returns `deliveries` with `sent`, `invalid`, `failed`, `skipped`, `held`, `opened`. `GET …/notifications` lists newest first with the same counts.

## Subscribers and devices (backend)

```bash
# Create or update a subscriber (attributes feed {{subscriber.*}} in templates)
curl -X PUT "$REZIFY/v1/environments/$ENV/subscribers/u-123" -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' -d '{"locale":"bn-BD","timezone":"Asia/Dhaka","attributes":{"name":"Reza"}}'

# Register a device from the backend (apps normally do this through the SDK)
curl -X POST "$REZIFY/v1/environments/$ENV/devices" -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' -d '{"subscriberExternalId":"u-123","platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"<fcm token>","installationId":"<stable install id>"}'
```

Provider and platform must match: `PROVIDER_APNS`→`PLATFORM_IOS`; `PROVIDER_WEBPUSH`→`PLATFORM_WEB` (token is the subscription JSON); `PROVIDER_HMS`, `_XIAOMI`, `_OPPO`, `_VIVO`, `_HONOR`, `_UNIFIEDPUSH`→`PLATFORM_ANDROID`; `PROVIDER_FCM`→any. Register every identity of one phone with the same `installationId` so it gets each notification once.

## Templates and workflows

```bash
curl -X PUT "$REZIFY/v1/environments/$ENV/templates/order-shipped" -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' -d '{"content":{
    "title":"Order #{{order_id}} shipped",
    "body":"Hi {{subscriber.name | default \"there\"}}, {{items}} item(s) on the way{{#express}} (express){{/express}}"}}'

curl -X PUT "$REZIFY/v1/environments/$ENV/workflows/order-shipped" -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' -d '{"workflow":{"category":"orders","lane":"LANE_TRANSACTIONAL","templateKey":"order-shipped","frequencyCap":{"count":5,"windowSeconds":3600}}}'

curl -X POST "$REZIFY/v1/environments/$ENV/notifications" -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' -d '{"audience":{"subscribers":{"externalIds":["u-123"]}},"workflow":"order-shipped","payload":{"order_id":"4821","items":3,"express":true}}'
```

- Tags: `{{name}}` / `{{payload.a.b}}` read the payload; `{{subscriber.attr}}`, `{{subscriber.external_id}}` the subscriber; `{{#x}}…{{/x}}` if true or per list item; `{{^x}}…{{/x}}` if empty; filters `| upper`, `| lower`, `| default "text"`; `{{! comment }}`. No HTML escaping. Missing values print nothing.
- Every template save is a new immutable version; sends copy the latest version at accept time.
- Prefer payload values over `{{subscriber.*}}` for large sends: subscriber tags render once per subscriber.
- Send ids as strings (payload numbers pass through JSON doubles). Payload ≤ 16 KB.
- `critical: true` workflows (OTP, security alerts) ignore opt-outs and caps, must be transactional, cannot have a cap, and need the `workflows:critical` scope to save or change.

## Preferences, quiet hours, frequency caps

All key on a workflow's `category`. Inline content has no category and is never filtered.

```bash
curl -X PUT "$REZIFY/v1/environments/$ENV/subscribers/u-123/preferences" -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' -d '{
  "preferences": [{"category": "marketing", "enabled": false}],
  "quietHours": {"startMinute": 1320, "endMinute": 420, "timezone": "Asia/Dhaka"}
}'
```

- Opted-out or capped subscribers are recorded as `skipped`; quiet hours hold **bulk** sends until the window ends (`held`), then send within ~10 s.
- Minutes are after local midnight (0–1439); a start after the end crosses midnight. `{"clearQuietHours": true}` removes them.
- Caps: `count` 1–100 per sliding `windowSeconds` 60–604,800, counted per category per subscriber.

## Android SDK (Kotlin)

Needs FCM in the app (`google-services.json` + the `com.google.gms.google-services` plugin), minSdk 23.

```kotlin
class App : Application() {
    override fun onCreate() {
        super.onCreate()
        Rezify.init(this, "pk_live_...", "https://push.example.com")   // public key only
    }
}
Rezify.requestPermission(activity)                 // Android 13+ notification permission
Rezify.login(userId, hashFromBackend)              // after sign-in
Rezify.logout()                                    // on sign-out; phone stays reachable anonymously
Rezify.setPreferences(listOf(Preference("marketing", false)), quietHours = QuietHours(22 * 60, 7 * 60, "Asia/Dhaka"))
Rezify.batteryGuidance(context)?.let { startActivity(it.intent) }   // Xiaomi, OPPO, vivo, Huawei, Samsung...
```

With its own `FirebaseMessagingService`, the app calls `Rezify.onNewToken(token)` and, for foreground messages, `Notifications.show(context, title, body, message.data)`. For `singleTop`/`singleTask` activities call `Rezify.handleOpen(intent)` from `onNewIntent`.

## Web SDK (TypeScript, `@rezify-labs/web`)

```ts
import { Rezify } from "@rezify-labs/web";
const rezify = new Rezify({ appKey: "pk_live_...", baseUrl: "https://push.example.com", vapidPublicKey: "B..." });
await rezify.start();                                // every page load, never prompts
button.onclick = () => rezify.subscribe();           // must come from a user gesture
await rezify.login(user.id, hashFromYourBackend);
await rezify.logout();
```

Service worker served at `/rezify-sw.js`:

```ts
import { installRezify } from "@rezify-labs/web/sw";
installRezify({ appKey: "pk_live_...", baseUrl: "https://push.example.com" });
```

Make the VAPID key pair with `rezify admin generate-vapid mailto:you@example.com vapid.json`, upload it with `rezify admin set-credential ENV_ID webpush vapid.json`, and give the page its public key.

## Identity hash (backend)

```js
const hash = crypto.createHmac("sha256", process.env.REZIFY_IDV_SECRET).update(userId).digest("hex");
```
```python
hash = hmac.new(os.environ["REZIFY_IDV_SECRET"].encode(), user_id.encode(), hashlib.sha256).hexdigest()
```
```go
m := hmac.New(sha256.New, []byte(os.Getenv("REZIFY_IDV_SECRET"))); m.Write([]byte(userID)); hash := hex.EncodeToString(m.Sum(nil))
```

Return the hash to the app with the user's session. Rotate with `rezify admin idv-secret ENV_ID 24h` (old secret stays valid for the grace period).

## Webhooks

Register with `POST $REZIFY/v1/environments/$ENV/webhooks` (`{"url":"https://…","events":["delivery.sent","delivery.failed","delivery.opened"]}`, scope `webhooks:write`); the `rzf_whsec_…` secret is shown once. Events: `notification.accepted`, `delivery.sent`, `delivery.failed`, `device.invalidated`, `delivery.opened`; at least once, any order; answer 2xx within 10 s.

Verify every request: from `Rezify-Signature: t=…,v1=…` compute `hex(HMAC-SHA256(secret, t + "." + raw_body))` on the raw bytes, accept if any `v1` matches in constant time, reject if `t` is more than 5 minutes off, and skip `Rezify-Event-Id` values already processed.

## Provider credentials

Upload in the dashboard (**Setup**) or with `rezify admin set-credential ENV_ID <provider> FILE`:

- **FCM:** the **service account key** (Firebase console → Project settings → Service accounts → Generate new private key). Not `google-services.json`: that file is the app's config and goes inside the Android app.
- **APNs:** JSON with `key_id`, `team_id`, `bundle_id`, `private_key` (the `.p8` contents) and `sandbox` (true for development builds).
- **Web Push:** the VAPID file from `rezify admin generate-vapid SUBJECT FILE`.
- **Huawei, Xiaomi, OPPO, vivo, Honor:** each vendor's app credentials; UnifiedPush needs `rezify admin allow-push-server HOST` first.

## Scaling an install

- One process can run every role: `rezify serve --roles all`. To grow, run roles as separate processes: `--roles api` (stateless, behind any load balancer), `--roles planner`, `--roles worker` (add these first for throughput), and `--roles scheduler` (any number; one leads).
- Splitting roles needs `REZIFY_QUEUE_DRIVER=redis` and `REZIFY_REDIS_URL`; the memory queue only works with `--roles all` in one process.
- Each process opens up to 32 PostgreSQL connections (`pool_max_conns` in `REZIFY_DATABASE_URL` changes it). Keep processes × pool under `max_connections`, or put PgBouncer in transaction mode in front.
- Throughput is bounded by the push providers' quotas; workers scale up to that. Every replica needs the same `REZIFY_MASTER_KEYS`.
- Full guide: `https://rezify.arifahammedreza.com.bd/docs/scaling`.

## When a push does not arrive

1. `GET …/notifications/{id}`: look at `sent`, `failed`, `invalid`, `skipped`, `held`.
2. `skipped` → the subscriber opted out of the workflow's category or hit its frequency cap. `held` → quiet hours on a bulk send. `invalid` → the token was gone; the app must register a fresh one. `failed` → missing or wrong provider credential, or the provider refused.
3. No delivery at all → the external id has no active device in that environment (check `GET …/subscribers/{id}/devices`), or the device is anonymous and the send used a subscriber list or `all`.
4. Delivered but not shown on Android → battery savers (offer `Rezify.batteryGuidance`), or notifications are not allowed (`Rezify.requestPermission`).
5. Production 401/403 from an app → the app is using a test key, or the identity hash is missing or computed with the wrong secret.
