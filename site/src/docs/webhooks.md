# Webhooks

Rezify can POST events about your notifications to your own HTTPS endpoints, signed so you can trust them. Manage endpoints in the dashboard's **Webhooks** screen or with a key that has the `webhooks:write` scope.

## Register an endpoint

```bash
curl -X POST "$REZIFY/v1/environments/$ENV/webhooks" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "url": "https://api.example.com/rezify-events",
  "events": ["delivery.sent", "delivery.failed", "delivery.opened"],
  "description": "Order notifications"
}'
```

The response contains `secret` (`rzf_whsec_…`). **It is shown only once.** Store it in your secret store.

- `GET …/webhooks` lists endpoints, `PUT …/webhooks/{id}` changes one, `DELETE …/webhooks/{id}` removes it.
- At most 20 endpoints per environment. URLs must be `https` and must not point to private, loopback, link-local or cloud-metadata addresses; Rezify checks this on save and on every request.

## Events

```json
{
  "id": "evt_0193…",
  "type": "delivery.sent",
  "createdAt": "2026-11-28T10:15:02.511Z",
  "data": {
    "notificationId": "0193…",
    "provider": "fcm",
    "deliveries": [{"deviceId": "0192…", "subscriberId": "u-123", "providerMessageId": "projects/…"}]
  }
}
```

| Event | When |
|---|---|
| `notification.accepted` | A notification was accepted |
| `delivery.sent` | A push service accepted messages |
| `delivery.failed` | A send failed for good (`failed`) or the token was gone (`invalid`) |
| `device.invalidated` | A token was gone and Rezify deactivated the device |
| `delivery.opened` | A user opened a notification |

- One delivery event covers up to 500 devices: a broadcast to a million phones sends you about 2,000 `delivery.sent` events.
- `subscriberId` is your own id for the user.
- Events arrive at least once, in no particular order.

## Answering and retries

- Answer any 2xx within 10 seconds.
- Anything else is retried after 30 seconds, then 1, 2, 4 and up to 60 minutes apart, for 24 hours.
- An endpoint that keeps failing for 3 days is turned off and recorded in the audit log. Fix it, then turn it on again.
- At most 8 requests at once go to one endpoint, so a slow endpoint delays only its own events. Redirects are not followed.

## Verifying a request

Each request carries `Rezify-Event-Id: evt_…` and `Rezify-Signature: t=1800000000,v1=5f2c…`.

1. Take `t` and every `v1` from `Rezify-Signature`.
2. Compute `hex(HMAC-SHA256(secret, t + "." + raw_body))` over the raw body bytes, before parsing.
3. Accept if any `v1` matches, with a constant-time comparison.
4. Reject if `t` is more than 5 minutes from your clock.
5. Ignore event ids you have already processed.

```js
// Node.js
import crypto from "node:crypto";
function verify(secret, header, rawBody) {
  const parts = Object.groupBy(header.split(","), (p) => p.split("=")[0]);
  const t = parts.t?.[0]?.slice(2);
  if (!t || Math.abs(Date.now() / 1000 - Number(t)) > 300) return false;
  const want = crypto.createHmac("sha256", secret).update(`${t}.${rawBody}`).digest();
  return (parts.v1 ?? []).some((v) => {
    const got = Buffer.from(v.slice(3), "hex");
    return got.length === want.length && crypto.timingSafeEqual(got, want);
  });
}
```

## Delivery log and replay

The dashboard shows every attempt for an endpoint (status, event, attempt, reason, duration), with a filter for failures and a **Replay** button. Over the API: `GET …/webhooks/{id}/deliveries` and `POST …/webhooks/{id}/replay` with an `eventId`. Events are kept 30 days.

## Rotating the secret

`POST …/webhooks/{id}/rotate-secret` with `overlapSeconds` (0 to 7 days, default 24 hours) returns a new secret. Both secrets sign during the overlap, so you can deploy the new one without dropping events.
