# Client SDK access and identity verification

Apps (Android, iOS, web) call Rezify directly to register their push tokens. The calls go to the **client API**, not the server API. The client API does not take a service key, because anything shipped inside an app can be extracted.

## How a call is authenticated

| Header | Value | Secret? |
|---|---|---|
| `X-Rezify-App-Key` | The environment's public key, `pk_live_…` or `pk_test_…`. `rezify admin create-app` prints it. | No. It only names the environment. |
| `X-Rezify-Subscriber-Id` | The logged-in user's id, the same `external_id` your backend uses. | No |
| `X-Rezify-Subscriber-Hash` | `hex(HMAC-SHA256(identity verification secret, external_id))`, computed **by your backend**. | Proof that your backend vouches for the id |

- **Without the subscriber headers,** the device is registered as anonymous.
- **With them,** the hash stops one user from claiming another user's id.
- **Production environments always require the hash.**

## Setting up

1. **Create a secret** for each environment:

   ```sh
   rezify admin idv-secret ENVIRONMENT_ID
   ```

   - This needs `REZIFY_MASTER_KEYS`, because the secret is stored sealed.
   - The secret (`rzf_idv_…`) is shown **once**. Put it in your backend's secret store. It must never be shipped in an app.
2. **Sign** each user's id in your backend, and hand the hash to the app with the user's session. The whole secret string, including `rzf_idv_`, is the HMAC key:

   ```js
   // Node.js
   const hash = crypto.createHmac("sha256", process.env.REZIFY_IDV_SECRET).update(userId).digest("hex");
   ```

   ```go
   // Go
   m := hmac.New(sha256.New, []byte(os.Getenv("REZIFY_IDV_SECRET")))
   m.Write([]byte(userID))
   hash := hex.EncodeToString(m.Sum(nil))
   ```

   ```python
   # Python
   hash = hmac.new(os.environ["REZIFY_IDV_SECRET"].encode(), user_id.encode(), hashlib.sha256).hexdigest()
   ```

3. **Call the client API** from the app:

   ```
   POST /v1/client/devices
   X-Rezify-App-Key: pk_live_…
   X-Rezify-Subscriber-Id: user-42
   X-Rezify-Subscriber-Hash: <hash from step 2>
   {"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"<FCM token>"}
   ```

   The same methods are available over gRPC and Connect as `rezify.v1.ClientService`.

## Device rules

- **Anonymous registration** records a new token as anonymous. If the token belongs to a logged-in user's active device, nothing changes: someone holding only the public key and a token cannot take a device away from its user.
- **Verified registration** moves the token to that subscriber. This is how a second user logging in on the same phone takes it over.
- **Log out:** first call `POST /v1/client/devices:deactivate` as the verified user, then register the token anonymously.
- **Deactivation:** a verified user can deactivate only its own devices, and an anonymous caller only anonymous ones.
- **Responses** are the same whether or not anything changed. They never reveal whether a subscriber or token exists.

## Reporting opens

When the user taps a notification, the SDK reports it with the `rezify_nid` value from the push's data:

```
POST /v1/client/opens
X-Rezify-App-Key: pk_live_…
{"notificationId":"<rezify_nid>","provider":"PROVIDER_FCM","token":"<FCM token>"}
```

- **Who can call:** anonymous or verified callers; the token proves the device, as for registration.
- **What is recorded:** one open per device and notification, only for an active device of this environment and a notification at most 30 days old. Repeats are ignored.
- **The answer is always `{}`,** so it reveals neither tokens nor notifications. Only a malformed id is refused (400).
- **Limits:** the per-device limit below applies.
- **Counts are client-reported.** Every recipient of a broadcast holds its id, and the server does not check that a device was a target, so a user who registers made-up tokens can raise the count. Treat open counts as analytics.
- **Results:** `GetNotification` reports `deliveries.opened`, and endpoints subscribed to `delivery.opened` get one event per open.

## Rotating the secret

```sh
rezify admin idv-secret ENVIRONMENT_ID 24h
```

- **Grace period:** the previous secret keeps working for the grace period, so you can deploy the new secret to your backends first. The default is 24h; 720h is the most allowed.
- **Ending it at once:** use `0` to end the old secret immediately, for example after a leak.
- **Several rotations:** no older secret ever outlives the newest grace period, and at most five secrets are valid at once. A sixth rotation within the grace period ends the oldest at once.
- **Propagation:** instances cache environments for 30 s, so a rotation takes up to 30 s to reach all of them.
- **Master key rotation:** `rezify keys rotate` re-wraps identity verification secrets along with the other sealed data.

## Development environments

```sh
rezify admin idv-required ENVIRONMENT_ID false
```

- **Effect:** a development environment can accept a subscriber id without a hash while you integrate.
- **A hash that is sent is still checked,** so signing bugs show up before production.
- **Production refuses** this setting, and the database enforces it.

## Limits

Client calls have their own limits, separate from the server API's. Phones share addresses behind carrier NAT, so these limits are looser, and a misbehaving app user can never lock out a backend that calls from the same address.

| Variable | Default | Counts |
|---|---|---|
| `REZIFY_RATE_LIMIT_CLIENT_PER_IP` | `10,100` | Client calls from one address |
| `REZIFY_RATE_LIMIT_CLIENT_AUTH_FAILURES` | `10,100` | Unknown app keys and wrong hashes from one address. Once used up, the address is refused before any lookup |
| `REZIFY_RATE_LIMIT_CLIENT_PER_ENV` | `1000,10000` | One app's client calls from every address together. This bounds what the public key can write |
| `REZIFY_RATE_LIMIT_PER_DEVICE` | `0.2,10` | Calls for one push token (a burst of 10, then one every 5 s) |
| `REZIFY_RATE_LIMIT_INBOX` | `1,30` | One subscriber's in-app inbox calls |

- **Raising the per-environment limit:** do this for a large app whose launches register more than 1000 devices a second.
- **Devices per subscriber:** a subscriber keeps at most **20** active devices through the client API. Registering another deactivates the one seen least recently, so made-up tokens cannot multiply every notification to a user into provider sends.

## Browsers

- **CORS:** client API paths answer CORS for any origin, without credentials.
- **Why that is safe:** client calls authenticate with headers, never cookies, so a page on another site can do nothing it could not do by sending the same headers itself.
- **Server API:** it does not answer CORS. Browsers must never hold a service key.

## What a hash does not protect

- **A hash never expires.** It is a permanent credential for its user until the environment's secret is rotated, so treat it like a session token. JWT identity verification, with expiry, is planned.
- **A push token is the only proof that a device is owned.** A verified user who learns someone else's token can move it to themselves. Push tokens are not shown anywhere and are never logged, but an app should not expose them.

## Not yet

- **JWT identity verification** (spec 9.4), validated through your JWKS URL. HMAC covers the Phase 3 SDKs.
- **Per-environment CORS origin lists** come with the dashboard.
- **Without master keys,** secrets cannot be opened, so only anonymous registration works and `serve` warns about it.

## Code

- `internal/idv`
- `internal/api/client.go`
- `proto/rezify/v1/client.proto`
- `internal/store/migrations/00006_identity_verification.sql`
- `internal/store/migrations/00027_delivery_opens.sql` (opens)
- `internal/cli/admin.go`
