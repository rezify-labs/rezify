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

## Rotating the secret

```sh
rezify admin idv-secret ENVIRONMENT_ID 24h
```

- **Grace period:** the previous secret keeps working for the grace period, so you can deploy the new secret to your backends first. The default is 24h; 720h is the most allowed.
- **Ending it at once:** use `0` to end the old secret immediately, for example after a leak.
- **Several rotations:** no older secret ever outlives the newest grace period.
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

- **Per address and failed logins** (see `rate-limits.md`) apply here too. An unknown app key or a wrong hash counts as a failed login.
- **Per device:** each push token also has its own limit, `REZIFY_RATE_LIMIT_PER_DEVICE`, default `0.2,10` (a burst of 10, then one call every 5 s).

## Browsers

- **CORS:** client API paths answer CORS for any origin, without credentials.
- **Why that is safe:** client calls authenticate with headers, never cookies, so a page on another site can do nothing it could not do by sending the same headers itself.
- **Server API:** it does not answer CORS. Browsers must never hold a service key.

## Not yet

- **JWT identity verification** (spec 9.4), validated through your JWKS URL. HMAC covers the Phase 3 SDKs.
- **Per-environment CORS origin lists** come with the dashboard.
- **Without master keys,** secrets cannot be opened, so only anonymous registration works and `serve` warns about it.

## Code

- `internal/idv`
- `internal/api/client.go`
- `proto/rezify/v1/client.proto`
- `internal/store/migrations/00006_identity_verification.sql`
- `internal/cli/admin.go`
