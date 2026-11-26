# Push providers

The worker role sends notifications through push providers.
- **Built:** FCM, APNs, Web Push, HMS (Huawei), the Chinese OEM services (Xiaomi MiPush, OPPO Push for OPPO, OnePlus and realme, vivo Push, Honor Push), and UnifiedPush for de-Googled phones (off until an admin allows a push server).

## Phones with several identities

- **Why a phone has several:** a Xiaomi or Huawei phone often has both an FCM token and its vendor's own token, and the vendor's service is the one its system keeps alive.
- **Register every identity with one `installation_id`:** a stable id for the app installation, of up to 128 characters, sent with each registration.
- **What Rezify does:**
  - It sends each notification **once per phone**, through the best identity that has a provider worker. The order is APNs, HMS, Xiaomi, OPPO, vivo, Honor, FCM, Web Push: a vendor's own service comes before FCM. Between two identities of one provider (a refreshed token), the one seen most recently is used. Up to three other identities are kept as fallback.
  - If that identity cannot deliver, Rezify sends through the phone's next identity at once. That covers a gone token, a refused or missing credential, a refused message, and a retryable answer such as a quota used up. The first is recorded as `replaced`, or `invalid` when its token is gone, so the counts show the phone as delivered, not failed.
  - A phone handed on to an identity that is no longer usable, with none left, counts as `failed` (`no_identity`).
  - A phone that changed hands (its first identity now belongs to another user) is not handed on to its other identities.
- **Without an installation id,** each device is treated as a phone of its own, and a phone with two identities gets the notification twice.
- **Development environments with relaxed verification:** anyone can act as any subscriber there. That includes registering a token under someone else's installation id, so their phone's own identity becomes fallback only. Production always verifies.

## FCM (Android, and iOS or web through Firebase)

1. **Create a service account key.** In the Firebase console, go to Project settings → Service accounts → Generate new private key. You get a JSON file.
2. **Store it in Rezify,** sealed with your master keys:

   ```sh
   rezify admin set-credential ENVIRONMENT_ID fcm service-account.json
   ```

   The command prints only the project and the account e-mail. It never prints the key. Delete the file afterwards.
3. **Wait up to a minute.** Workers pick up a new or replaced credential within a minute.

- **Token endpoint:** Rezify always asks Google's token endpoint for access tokens. It ignores the file's own `token_uri`.
- **Token caching:** each access token is reused until a minute before it expires. The credential is re-read every minute, but a new sender (and a new token) is made only when the credential has changed.
- **Refused account:** if Google refuses the service account, Rezify does not ask again for a minute.

## APNs (iPhone)

1. **Create a key.** In Apple Developer, go to Certificates, Identifiers & Profiles → Keys → +, and enable Apple Push Notifications service (APNs). Download the `.p8` file (Apple lets you download it once) and note the Key ID and your Team ID.
2. **Write a credential file:**

   ```json
   {"key_id": "ABC123DEFG", "team_id": "TEAM123456", "bundle_id": "com.example.app",
    "private_key": "-----BEGIN PRIVATE KEY-----\n…\n-----END PRIVATE KEY-----\n",
    "sandbox": false}
   ```

   Set `sandbox: true` only for apps built and run from Xcode; TestFlight and App Store builds use production.
3. **Store it:**

   ```sh
   rezify admin set-credential ENVIRONMENT_ID apns apns.json
   ```

   It prints only the key id, team, bundle id and environment.

- **Tokens:** they are signed with ES256 and reused for 40 minutes; Apple refuses a token refreshed more often than every 20 minutes.
- **Payload:** the alert goes in `aps`; your data is at the top level; an image goes in `rezify.image` with `mutable-content`, for your app's notification service extension to download. Data keys `aps` and `rezify` are therefore reserved.
- **Only `410 Unregistered`, or a token that is not hex, deactivates a device.**
  - Apple answers `BadDeviceToken` for every device when `sandbox` does not match the build, so that is recorded as a bad request, never a gone token. When most of a job is refused like this, the worker logs a warning to check the environment's provider settings.
  - `DeviceTokenNotForTopic` (a wrong bundle id) is a credential error.
- **Connections:** each credential has its own HTTP/2 connections, because Apple refuses tokens of several keys on one connection.
- **Refused credential:** a credential Apple refused is not used again for a minute.
- **Duplicates:** `apns-collapse-id` carries the notification, so a retried copy replaces one that had already arrived.

## Web Push (browsers)

1. **Make a VAPID key** for each environment:

   ```sh
   rezify admin generate-vapid mailto:ops@example.com vapid.json
   ```

   It writes a new file readable only by you (it never overwrites one) and prints the public key. The subject is a `mailto:` or `https:` URL push services can contact you at.
2. **Give the public key to your web app.** It is the `applicationServerKey` for `pushManager.subscribe()`. A browser's subscription only works with the key it was made with, so changing the key later means every browser subscribes again.
3. **Store it:**

   ```sh
   rezify admin set-credential ENVIRONMENT_ID webpush vapid.json
   ```

   It prints only the public key and subject.
4. **Register each browser** with provider `PROVIDER_WEBPUSH`, platform `PLATFORM_WEB`, and the token set to `JSON.stringify(subscription)`.

- **Which endpoints are accepted:** the subscription names the URL Rezify will send to, and any browser can register one. So the endpoint must be https on port 443 at a known push service:
  - `fcm.googleapis.com` (Chrome, Edge on Android, Opera, Samsung Internet);
  - `push.services.mozilla.com` and `updates.push.services.mozilla.com` (Firefox);
  - `web.push.apple.com` (Safari);
  - `*.notify.windows.com`, one label deep (Edge on Windows).

  Hosts must match exactly: no other subdomains. The endpoint may hold only URI characters (RFC 3986), and the keys must be a P-256 public key and a 16-byte secret. Anything else is refused with 400. The endpoint is checked again before each send, and redirects are never followed. A device whose push service is no longer on the list is recorded as a bad request, not deactivated.
- **One subscription, one device:** tokens are stored in one canonical form (host in lower case, no `:443`, keys unpadded), so a subscription sent again in another form is the same device.
- **Payload:** encrypted for the browser (RFC 8291, `aes128gcm`). Your service worker receives JSON: `{"title","body","image","data","notification_id"}`. The encrypted message must fit in 4 KB; a longer one is recorded as a bad request without being sent.
- **Headers:** a VAPID token (ES256, valid 12 hours, reused until an hour before it expires) per push service; `TTL` of one day; `Urgency: high` for transactional notifications, `normal` otherwise; `Topic` set to the notification, so a retried copy waiting at the push service replaces the first.
- **Only 404 and 410 deactivate a device.** Push services answer those for a subscription that has expired or been removed.
- **401 and 403** are recorded as credential errors for that device only. Unlike APNs and FCM, a refusal is not remembered for other sends: a browser subscribed with another key is refused alone, and anyone can register one. The worker logs a credential error only when most of a job is refused.
- **After changing the key,** old subscriptions are refused for ever but stay active until the browsers subscribe again. Deactivating a device after repeated refusals is not built yet.

## HMS (Huawei phones)

Huawei phones sold since 2019 have no Google services, so FCM cannot reach them; Huawei Push Kit can. Phones that have both get HMS first and FCM as fallback when they are registered under one `installation_id`.

1. **Enable Push Kit** for the app in AppGallery Connect (Grow → Push Kit).
2. **Find the app's OAuth 2.0 client** in AppGallery Connect → Project settings → App information: the App ID, the Client ID and the Client secret. On older apps the App ID and the Client ID are the same number.
3. **Write a credential file:**

   ```json
   {"app_id": "104123456", "client_id": "104123456", "client_secret": "…"}
   ```

   `app_id` may be left out when it equals `client_id`.
4. **Store it:**

   ```sh
   rezify admin set-credential ENVIRONMENT_ID hms hms.json
   ```

   It prints only the app and client ids.
5. **Register each phone** with provider `PROVIDER_HMS`, platform `PLATFORM_ANDROID`, and the token from `HmsInstanceId.getToken()`.

- **Access tokens:** Rezify asks Huawei's OAuth endpoint (`oauth-login.cloud.huawei.com`, client credentials) and reuses each token until a minute before it expires. A refused client, or a token refused right after it was issued, is not asked again for a minute; a failed token request (5xx, timeout) is not repeated for 5 seconds.
- **Sending:** Push Kit's v1 API, one device per request. A notification goes as a notification message that opens the app when tapped; `data` travels as a JSON string in `message.data`. A notification without title, body or image is a data message. Huawei limits a message to 4 KB; a longer one is recorded as a bad request.
- **Priority:** transactional notifications ask for `urgency: HIGH`. Huawei lets an app send high priority only after approving it; an app without approval gets `80300011`. Rezify then sends the same message at normal priority, and later ones at normal priority straight away for an hour, then tries high priority again.
- **Duplicates:** `android.notification.tag` and `bi_tag` carry the notification, so a retried copy replaces one that had already arrived.
- **When a device is deactivated:** Huawei answers `80300007` ("all tokens invalid") both for a gone token and, for every device, when the credential belongs to another app. So a device is deactivated only after this credential has delivered at least once since the worker started. Before that the answer is recorded as a bad request, and the worker warns when most of a job is refused that way: check that the credential is the app's own. A partial failure (`80100000`) deactivates a device only when its `illegal_tokens` names it.
- **One environment, one Huawei app:** the rule above trusts the credential once it has delivered to any device. If an environment held tokens of two Huawei apps, the other app's tokens would then be deactivated. Use one environment per app.
- **No permission (`80300002`, 403):** a credential error for that device only. Huawei also answers it for a token the app may not send to, and anyone can register a token, so it never stops other sends. When most of a job gets it, the worker logs a credential error.

## Chinese OEM phones (Xiaomi, OPPO, vivo, Honor)

These phones often stop FCM in the background, and in China they have no Google services at all. Each vendor's own push service is the one the system keeps alive. Register the vendor token and the FCM token of a phone under one `installation_id`: Rezify sends through the vendor first and falls back to FCM.

**What all four share:**
- **Tokens are trusted only once the credential has delivered, and only while deliveries keep up.** Each vendor answers "token not found" both for a gone token and, for every device, when the credential belongs to another app. Until the credential has delivered once since the worker started, such an answer is recorded as a bad request. After that, a device is deactivated only while the credential's deliveries are at least its gone answers: with another app's credential, one real token of that app (anyone can register one) must not unlock every deactivation. The same rule applies to HMS.
- **An authentication error stops sends only before the credential has delivered.** Once it has, the error may be about one device, and anyone can register one, so it fails only that send.
- **A token that lists several devices is refused.** MiPush splits `registration_id` on commas, so a registered token holding a comma, semicolon or space would reach every device it lists. A token that is not printable ASCII without those separators is deactivated without a request, on HMS and all four vendors.
- **Daily limits pause the credential.** OPPO (`33`) and vivo (`10070`) ask senders to stop until the next day once an app's daily total is used up (vivo lowers the quota of apps that keep calling). One such answer pauses that credential's sends until midnight Beijing time; phones with another identity go through it at once.
- **Text is cut to each vendor's limits** (counted in characters); a notification with only a title or only a body uses it for both.
- **Duplicates:** each vendor's replace-or-dedupe id carries the notification.
- **Images** are not sent: these vendors take only images uploaded to them first.
- **Not yet checked against the vendors' real servers.** Their reference pages are mostly in Chinese or rendered by JavaScript; the API shapes and codes come from community SDKs and the Alibaba Cloud and Tencent Cloud code tables. Dogfooding will check them.

### Xiaomi MiPush (Xiaomi, Redmi, POCO)

1. In the Xiaomi developer console, enable Push for the app and copy its **AppSecret**.
2. Write a credential file:

   ```json
   {"app_secret": "…", "package_name": "com.example.app", "region": "global", "channel_id": "orders"}
   ```

   - `region`: `china`, `global` (every region below excepted), `europe` (the EEA and the UK), `russia` or `india`. MiPush runs a server per region, and a token works only on its region's server. An app whose users span regions needs one environment per region for now.
   - `channel_id` (optional): a notification channel registered with Xiaomi. Newer MIUI and HyperOS versions limit messages sent without one.
3. `rezify admin set-credential ENVIRONMENT_ID xiaomi xiaomi.json` (prints the package and region).

- **Sending:** `/v3/message/regid`, authenticated by the secret. Title up to 50 characters, description up to 128. A notification without text is a pass-through (data) message. `data` goes in `payload` as JSON; `notify_id` carries the notification.
- **Gone tokens:** `20301` (invalid target), or a token listed in `bad_regids`.
- **Refused secret (`21301`):** before the secret has delivered, sends stop for a minute.

### OPPO Push (OPPO, OnePlus, realme)

1. In the OPPO open platform (HeyTap), enable Push and copy the **AppKey** and **MasterSecret**.
2. Write a credential file:

   ```json
   {"app_key": "…", "master_secret": "…", "region": "global", "channel_id": "orders"}
   ```

   - `region` is `china` (`api.push.oppomobile.com`) or `global` (`api-intl.push.oppomobile.com`). OPPO requires an app outside China to be on OPPO's overseas store before it grants push.
   - `channel_id` is required: OPPO requires a notification channel from Android 9. Newer OPPO guides also describe message categories (`category`, `notify_level`) that Rezify does not set yet, so notifications may be counted as marketing messages.
3. `rezify admin set-credential ENVIRONMENT_ID oppo oppo.json` (prints the app key and region).

- **Auth token:** `sha256(app_key + timestamp + master_secret)`, valid a day; Rezify renews it a minute before.
- **Notifications only.** A data-only message is refused without a request, so the phone's FCM identity carries it. Title up to 50 characters; text up to 50, or 128 in the long-text style, which Rezify picks when needed. `data` goes in `action_parameters`.
- **Duplicates:** `app_message_id` is a hash of the notification and the device. OPPO sends an id once, so an id shared by every device would let a broadcast reach only one phone.
- **Gone tokens:** `10000` (invalid registration id).

### vivo Push

1. In the vivo developer platform, enable Push and copy the **AppID**, **AppKey** and **AppSecret**.
2. Write a credential file:

   ```json
   {"app_id": "10004", "app_key": "…", "app_secret": "…", "system_category": "ACCOUNT"}
   ```

   `system_category` (optional) is the category vivo approved for the app's system messages. With it, transactional notifications go as system messages; without it, every notification is an operational one, which vivo limits per user per day.
3. `rezify admin set-credential ENVIRONMENT_ID vivo vivo.json` (prints the app id and key).

- **Auth token:** `md5(appId + appKey + timestamp + appSecret)`, renewed every hour (vivo issues them for a day).
- **Notifications only,** like OPPO. Title up to 40 units and content up to 100, where vivo counts a non-ASCII character (Chinese, Bengali) as two. `data` goes in `clientCustomMap` (vivo allows 10 keys).
- **Duplicates:** `requestId` is a hash of the notification and the device. vivo refuses an id it has seen (`10303`), which Rezify records as sent. If vivo stores an id even for a request it refuses, a retry would be recorded as sent; vivo's documentation does not say, and this is not handled yet.
- **Gone tokens:** `10302`, or `invalidUser` with status 1 (not in this app), 2 (uninstalled or notifications turned off) or 3 (offline for 90 days). A device deactivated for status 2 is active again when the app registers it again.
- **Auth calls:** vivo allows 10,000 a day, so a failing auth endpoint is asked at most once a minute.
- **Server:** `api-push.vivo.com.cn`.

### Honor Push

1. In the Honor developer console, enable Push and copy the **App ID**, **Client ID** and **Client Secret**.
2. Write a credential file:

   ```json
   {"app_id": "10005", "client_id": "…", "client_secret": "…"}
   ```

3. `rezify admin set-credential ENVIRONMENT_ID honor honor.json` (prints the app and client ids).

- **Access token:** client credentials at `iam.developer.honor.com`, reused until a minute before it expires.
- **Sending:** `push-api.cloud.honor.com/api/v1/{app_id}/sendMessage`, one device per request, with a `timestamp` header. Notifications open the app; a message without text is a data message. `biTag` and the notification `tag` carry the notification.
- **Gone tokens:** a token listed in `expireTokens`. A token in `failTokens` is a bad request.
- **403** fails only that send: Honor's service grew out of Huawei's, where 403 also answers a token the app may not send to.

## UnifiedPush (de-Googled phones)

Phones without Google services (GrapheneOS, CalyxOS, /e/OS, LineageOS without GApps) get push through UnifiedPush: the user installs a distributor app (ntfy, NextPush, Sunup and others) that keeps one connection to a push server, and your app receives an endpoint on that server. UnifiedPush servers speak Web Push, so Rezify sends to them as it does to browsers.

**It is off by default.** The app, not you, chooses the push server, and the endpoint is a URL Rezify's servers will send to. So Rezify sends only to push servers an admin has reviewed and allowed.

1. **Review the push server** your users' distributor uses (for example `ntfy.sh`, or your own ntfy). You are trusting it with notification metadata (payloads are end-to-end encrypted) and with its users' availability.
2. **Allow it** (install-wide, audited):

   ```sh
   rezify admin allow-push-server ntfy.sh reviewed by ops, public ntfy
   rezify admin list-push-servers
   rezify admin revoke-push-server ntfy.sh
   ```

   A host name of up to 188 characters, optionally with a port (`up.example.org:8443`); no IP addresses, no wildcards, no all-digit top label (resolvers read `127.1` as an address). At most 500. Registrations and workers notice a change within 30 seconds.
3. **Give each environment a VAPID key:** `rezify admin generate-vapid mailto:ops@example.com up-vapid.json`, then `rezify admin set-credential ENVIRONMENT_ID unifiedpush up-vapid.json`. Your app passes the public key to the UnifiedPush connector library when it registers (some push servers require it). The same file as the environment's Web Push key works too.
4. **Register each phone** with provider `PROVIDER_UNIFIEDPUSH`, platform `PLATFORM_ANDROID`, and the token set to the endpoint and keys as JSON: `{"endpoint": "...", "keys": {"p256dh": "...", "auth": "..."}}`, as the connector library gives them.

- **Which endpoints are accepted:** https on an allowed host and port exactly (no subdomains), at most 1,000 bytes (the UnifiedPush limit), URI characters only, no credentials. Both APIs refuse anything else with 400, without echoing the endpoint.
- **Public addresses only.** The sender connects only to public addresses: loopback, private, link-local, carrier-grade NAT, cloud metadata (`169.254.169.254`), documentation, NAT64 and 6to4 ranges are refused. The check runs on the address actually dialled, after DNS, so a name that later resolves elsewhere (DNS rebinding) is caught too. A refused address is a bad request for that device, not a retry. A push server on a private network cannot be used.
- **No proxy, no redirects.** The sender ignores `HTTPS_PROXY` (a proxy would connect in its place, unchecked) and never follows a redirect.
- **A revoked push server** is not sent to: its devices are recorded as bad requests, not deactivated, so allowing it again restores them.
- **Before the list is first read** (a worker starting, or the database briefly unreachable at start), it is unknown, not empty: sends are retried and registrations get 503 (try again), rather than refused. Callers wait up to 3 seconds for the first read; a failed one is tried again after 2 seconds.
- **`Retry-After` is capped at a minute** for UnifiedPush: one job can hold devices on several push servers, and its retry waits for the longest answer, so one server must not hold back the others for an hour.
- **Answers** are Web Push's: 404 and 410 deactivate the device; 401 and 403 are credential errors for that device; 429 and 5xx are retried; a message must fit in 4 KB encrypted.
- **Routing:** a phone with both a UnifiedPush and an FCM identity goes through UnifiedPush first, since its user chose it.

## What happens to each device

| Provider answer | Rezify |
|---|---|
| Accepted | Recorded as `sent`, with the provider's message id |
| Token gone (FCM `UNREGISTERED`, APNs 410, Web Push 404 or 410; HMS, Xiaomi, OPPO, vivo and Honor once the credential has delivered) | The device is deactivated and recorded as `invalid`. It is never retried |
| 429, 5xx, timeout | Retried as a new job after `Retry-After` or a backoff, at most 5 sends, then recorded as `failed` (`retry_exhausted`) |
| The message was refused (bad request) | `failed` (`bad_request`) |
| The credential was refused (401 on a fresh token, 403, unknown project, `SENDER_ID_MISMATCH`) | `failed` (`credential`), with one error logged per job. Fix the credential with `set-credential`. `SENDER_ID_MISMATCH` is how FCM answers every device when the credential belongs to another project, so it never deactivates devices |
| No credential stored | `failed` (`no_credential`), with a warning at most once a minute per environment |
| No worker for the provider (one the running build or `--roles` does not send for) | `failed` (`no_provider`); nothing is queued for it |

- **Message priority:** transactional notifications are sent with high priority (Android `HIGH`, APNs `10`, HMS `HIGH` where Huawei allows it); bulk ones with normal priority.
- **Counts:** `GET /v1/environments/{env}/notifications/{id}` returns `deliveries {sent, invalid, failed}`.

## Duplicates

- **At least once:** queues deliver jobs at least once, so each device is deduplicated per notification.
- **Claim:** before a send, the device is claimed for 2 minutes by its job. While it is claimed, no other job can send to it at the same moment. The same job, delivered again after a timeout or a crash, takes its own claims back, and so do its retries.
- **Final outcome:** the device is then remembered for 24 hours, so a repeated job does not send again.
- **Deadline:** no send starts within 30 s of a job's deadline. Devices left over go, unclaimed, to a retry job.
- **Crash:** if a worker dies in the middle of a send, the job is sent again. This is a rare duplicate; a device is never lost.
- **Where it is kept:** dedupe lives in Redis, or in process memory with `REZIFY_QUEUE_DRIVER=memory`.

## Safety

- **Tokens:** they never enter the queue. Workers read them at send time, only for devices that are still active and still owned by the subscriber the message was planned for. A phone that changed hands never gets the previous user's message.
- **Status check:** a cancelled or failed notification is not sent.

## Retention

- Delivery rows are kept for 30 days in daily partitions. The scheduler drops older days whole.
- The retention function can never drop the last week.

## Not yet

- UnifiedPush push servers on private networks.
- Xiaomi apps whose users span MiPush regions (one environment per region for now).
- Images on the OEM services, which need images uploaded to them first.
- A circuit breaker that pauses an environment's provider after a credential failure, instead of failing its deliveries (spec 5.5).
- Per-credential rate limits in Redis.
