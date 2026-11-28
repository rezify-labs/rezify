# Push providers

Rezify delivers through nine push services. Each environment holds its own credentials, sealed with your master keys. Upload them in the dashboard (**Setup**, app admins) or with the CLI:

```bash
rezify admin set-credential ENVIRONMENT_ID <provider> credential.json
```

The command prints only identifying details (project, key id, app id), never the secret. Workers pick up a new or replaced credential within a minute. The dashboard's **Setup** screen can also send one test notification to a token.

## Phones with several identities

A Xiaomi or Huawei phone often has both an FCM token and its vendor's own token, and the vendor's service is the one its system keeps alive.

- **Register every identity with one `installation_id`**, a stable id for the app installation.
- Rezify then sends each notification **once per phone**, through the best identity: APNs, HMS, Xiaomi, OPPO, vivo, Honor, then FCM, then Web Push.
- If that identity cannot deliver (gone token, refused credential, quota used up), Rezify sends through the next one at once. The first is recorded as `replaced`, so the counts show the phone as delivered.
- Without an installation id, each identity counts as its own phone, and a phone with two identities gets the notification twice.

## FCM (Android, and iOS or web through Firebase)

1. In the Firebase console, go to **Project settings → Service accounts → Generate new private key**. You get a JSON file.
2. Upload it in **Setup → Firebase Cloud Messaging**, or `rezify admin set-credential ENV fcm service-account.json`.
3. Delete the downloaded file afterwards.

> **Use the service account key, not `google-services.json`.** Both are JSON files from Firebase. `google-services.json` is your Android app's own configuration (it has `project_info` and `client`) and belongs inside the app. Rezify needs the **service account key** (it has `type: "service_account"` and a `private_key`). The dashboard tells you when you upload the wrong one.

## APNs (iPhone and iPad)

1. In Apple Developer, go to **Certificates, Identifiers & Profiles → Keys → +** and enable Apple Push Notifications service. Download the `.p8` file (Apple lets you download it once) and note the **Key ID** and your **Team ID**.
2. In **Setup → Apple**, enter the Key ID, Team ID and bundle id, and upload the `.p8`. Or write a file for the CLI:

   ```json
   {"key_id": "ABC123DEFG", "team_id": "TEAM123456", "bundle_id": "com.example.app",
    "private_key": "-----BEGIN PRIVATE KEY-----\n…\n-----END PRIVATE KEY-----\n",
    "sandbox": false}
   ```

- Set `sandbox: true` only for builds run from Xcode; TestFlight and App Store builds use production.
- Images go in `rezify.image` with `mutable-content`, for your notification service extension to download. The data keys `aps` and `rezify` are reserved.
- Only `410 Unregistered` deactivates a device. A `sandbox` mismatch shows up as bad requests, and the worker logs a warning.

## Web Push (browsers)

1. Make a VAPID key per environment: `rezify admin generate-vapid mailto:ops@example.com vapid.json`. It prints the public key.
2. Give the public key to your web app (the [Web SDK](/docs/web-sdk)'s `vapidPublicKey`). Changing it later means every browser subscribes again.
3. Store it: `rezify admin set-credential ENV webpush vapid.json`.

- Subscriptions must be https on a known push service: Chrome and Edge (`fcm.googleapis.com`), Firefox (`push.services.mozilla.com`), Safari (`web.push.apple.com`), Edge on Windows (`*.notify.windows.com`).
- The encrypted message must fit in 4 KB. Transactional sends use `Urgency: high`.
- Only 404 and 410 deactivate a subscription.

## Huawei (HMS Push Kit)

Huawei phones sold since 2019 have no Google services, so FCM cannot reach them.

1. Enable **Push Kit** in AppGallery Connect (Grow → Push Kit).
2. Find the app's OAuth client in **Project settings → App information**: App ID, Client ID, Client secret.
3. Store `{"app_id": "…", "client_id": "…", "client_secret": "…"}` as the `hms` credential.
4. Register each phone with provider `PROVIDER_HMS` and the token from `HmsInstanceId.getToken()`.

Transactional sends ask for high priority; until Huawei approves it for your app, Rezify falls back to normal priority automatically. Use one environment per Huawei app.

## Xiaomi, OPPO, vivo and Honor

These phones often stop FCM in the background, and in China they have no Google services. Their own push services are the ones the system keeps alive. Register the vendor token and the FCM token under one `installation_id`, and Rezify tries the vendor first.

| Vendor | Credential file | Notes |
|---|---|---|
| **Xiaomi MiPush** (Xiaomi, Redmi, POCO) | `{"app_secret", "package_name", "region", "channel_id"}` | `region`: `china`, `global`, `europe`, `russia` or `india`; a token works only in its region |
| **OPPO Push** (OPPO, OnePlus, realme) | `{"app_key", "master_secret", "region", "channel_id"}` | `channel_id` required; notifications only (data messages go through FCM) |
| **vivo Push** (vivo, iQOO) | `{"app_id", "app_key", "app_secret", "system_category"}` | With an approved `system_category`, transactional sends go as system messages |
| **Honor Push** | `{"app_id", "client_id", "client_secret"}` | Client credentials from the Honor developer console |

- Tokens are trusted as gone only after the credential has delivered at least once, so a wrong-app credential never wipes your devices.
- OPPO and vivo daily limits pause that credential until the next day; phones with another identity still get their pushes.
- Text is cut to each vendor's limits. Images are not sent to these vendors.

> The Android SDK registers FCM tokens today. Vendor token registration in the SDK is on the roadmap; until then, register vendor tokens from your app through the client API.

## UnifiedPush (de-Googled phones)

Phones without Google services (GrapheneOS, CalyxOS, /e/OS) can get push through a UnifiedPush distributor such as ntfy. Because the app chooses the push server, **UnifiedPush is off until an admin allows a server**:

```bash
rezify admin allow-push-server ntfy.sh reviewed by ops
rezify admin generate-vapid mailto:ops@example.com up-vapid.json
rezify admin set-credential ENV unifiedpush up-vapid.json
```

Rezify only connects to public addresses on allowed hosts, uses no proxy and follows no redirects.
