# Client access and identity

Apps call Rezify directly to register their push tokens, report opens and manage the user's preferences. These calls go to the **client API**, which never takes a service key: anything shipped inside an app can be extracted.

## How a call is authenticated

| Header | Value | Secret? |
|---|---|---|
| `X-Rezify-App-Key` | The environment's public key, `pk_live_…` or `pk_test_…` | No, it only names the environment |
| `X-Rezify-Subscriber-Id` | The signed-in user's id, the same `external_id` your backend uses | No |
| `X-Rezify-Subscriber-Hash` | `hex(HMAC-SHA256(secret, external_id))`, computed **by your backend** | Proof that your backend vouches for the id |

- Without the subscriber headers, the device is registered as **anonymous**.
- With them, the hash stops one user from claiming another user's id.
- **Production always requires the hash.** Development can relax it for testing.

## Set up identity verification

1. Create a secret per environment (needs the master keys; shown once):

   ```bash
   rezify admin idv-secret ENVIRONMENT_ID
   ```

   Keep the `rzf_idv_…` secret in your backend's secret store. Never ship it in an app.

2. Sign each user's id in your backend and hand the hash to the app with the user's session. The whole secret string is the HMAC key:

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

3. The SDKs send the headers for you after `login(userId, hash)`.

## Rotating the secret

`rezify admin idv-secret ENVIRONMENT_ID 24h` issues a new secret and keeps the previous one valid for the grace period, so apps holding old hashes keep working while your backend switches.

## Device rules

- A verified login moves a token to that user.
- An anonymous caller cannot detach or deactivate a signed-in user's device.
- Answers never reveal whether a token, user or notification exists.
- A subscriber keeps at most 20 active devices through the client API.

## Opens

When a user taps a notification, the SDK reports it with `POST /v1/client/opens` and the push's `rezify_nid`. Each device counts once per notification, for notifications up to 30 days old.

## Endpoints

| Method | REST | Connect |
|---|---|---|
| Register a device | `POST /v1/client/devices` | `rezify.v1.ClientService/RegisterDevice` |
| Deactivate a device | `POST /v1/client/devices:deactivate` | `…/DeactivateDevice` |
| Report an open | `POST /v1/client/opens` | `…/ReportOpened` |
| Preferences | `GET/PUT /v1/client/preferences` | `…/GetPreferences`, `…/SetPreferences` |

Client calls have their own rate limits (per address, per environment and per push token), apart from the server API's, so users behind one carrier NAT do not share a budget with your backend. CORS allows any origin on client paths, without credentials.
