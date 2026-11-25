# Push providers

The worker role sends notifications through push providers.
- **Built:** FCM and APNs.
- **Planned:** Web Push, HMS (Huawei), the Chinese OEM services (Xiaomi, OPPO/OnePlus/realme, vivo, Honor) and UnifiedPush (de-Googled phones).

## Phones with several identities

- **Why a phone has several:** a Xiaomi or Huawei phone often has both an FCM token and its vendor's own token, and the vendor's service is the one its system keeps alive.
- **Register every identity with one `installation_id`:** a stable id for the app installation, of up to 128 characters, sent with each registration.
- **What Rezify does:**
  - It sends each notification **once per phone**, through the best identity that has a provider worker. The order is APNs, HMS, Xiaomi, OPPO, vivo, Honor, FCM, Web Push: a vendor's own service comes before FCM. Between two identities of one provider (a refreshed token), the one seen most recently is used. Up to three other identities are kept as fallback.
  - If that identity cannot deliver, Rezify sends through the phone's next identity at once. That covers a gone token, a refused or missing credential, a refused message, and a retryable answer such as a quota used up. The first is recorded as `replaced`, or `invalid` when its token is gone, so the counts show the phone as delivered, not failed.
  - A phone handed on to an identity that is no longer usable, with none left, counts as `failed` (`no_identity`).
  - A phone that changed hands (its first identity now belongs to another user) is not handed on to its other identities.
  - A vendor token can be registered today. Until that vendor's provider worker exists, the phone is reached through FCM.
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

## What happens to each device

| Provider answer | Rezify |
|---|---|
| Accepted | Recorded as `sent`, with the provider's message id |
| Token gone (FCM `UNREGISTERED`) | The device is deactivated and recorded as `invalid`. It is never retried |
| 429, 5xx, timeout | Retried as a new job after `Retry-After` or a backoff, at most 5 sends, then recorded as `failed` (`retry_exhausted`) |
| The message was refused (bad request) | `failed` (`bad_request`) |
| The credential was refused (401 on a fresh token, 403, unknown project, `SENDER_ID_MISMATCH`) | `failed` (`credential`), with one error logged per job. Fix the credential with `set-credential`. `SENDER_ID_MISMATCH` is how FCM answers every device when the credential belongs to another project, so it never deactivates devices |
| No credential stored | `failed` (`no_credential`), with a warning at most once a minute per environment |
| No worker for the provider yet (APNs, Web Push, HMS until 1.7b) | `failed` (`no_provider`); nothing is queued for them |

- **Message priority:** transactional notifications are sent with high priority (Android `HIGH`, APNs `10`); bulk ones with normal priority.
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

- APNs, Web Push and HMS.
- A circuit breaker that pauses an environment's provider after a credential failure, instead of failing its deliveries (spec 5.5).
- Per-credential rate limits in Redis.
- Routing a phone with several identities (for example FCM and HMS) to one.
