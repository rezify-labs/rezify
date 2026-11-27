# Event webhooks

Rezify can POST events about your notifications to your own HTTPS endpoints. This page covers registering endpoints, what you receive, and how to check it.

## Registering an endpoint

You need a key with the `webhooks:write` scope.

```sh
curl -X POST "$REZIFY/v1/environments/$ENV/webhooks" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "url": "https://api.example.com/rezify-events",
  "events": ["delivery.sent", "delivery.failed"],
  "description": "Order notifications"
}'
```

The response contains `secret` (`rzf_whsec_…`). **This is the only time the secret is shown.** Store it in your backend's secret store.

- **List, view and change:** `GET …/webhooks` lists endpoints and `GET …/webhooks/{id}` shows one. `PUT …/webhooks/{id}` replaces the URL, events and description, and changes `enabled` only if you include it. `DELETE …/webhooks/{id}` removes the endpoint.
- **Limits:** at most 20 endpoints per environment.
- **URL rules:** the URL must use `https`, and must not point to a private, loopback, link-local or cloud-metadata address. Rezify checks this when you save the endpoint, and again on every request.

## What you receive

Every request is a POST with a JSON body:

```json
{
  "id": "evt_0193…",
  "type": "delivery.sent",
  "createdAt": "2026-11-28T10:15:02.511Z",
  "data": {
    "notificationId": "0193…",
    "provider": "fcm",
    "deliveries": [
      {"deviceId": "0192…", "subscriberId": "u-123", "providerMessageId": "projects/…/messages/…"}
    ]
  }
}
```

| Event | When | `data` |
|---|---|---|
| `notification.accepted` | A notification is accepted | `notificationId`, `lane`, `workflow` |
| `delivery.sent` | A provider accepted messages | `notificationId`, `provider`, `deliveries` with `deviceId`, `subscriberId`, `providerMessageId` |
| `delivery.failed` | A send to a device failed for good. For `invalid`, the token is gone; Rezify may still reach the phone through another of its push identities | `notificationId`, `provider`, `deliveries` with `deviceId`, `subscriberId`, `status` (`failed` or `invalid`) and `errorClass` |
| `device.invalidated` | A provider said a token is gone, and Rezify deactivated the device | `provider`, `devices` with `deviceId` and `subscriberId` |

- **Batching:** one delivery event covers up to 500 devices. A broadcast to a million phones sends you about 2,000 `delivery.sent` events, not a million.
- **Subscriber ids:** `subscriberId` is your own id for the subscriber. It is missing for a device without one.
- **Not events:** devices skipped on purpose (preferences, frequency caps) are not reported.
- **Order and duplicates:** events arrive at least once, in no particular order.

## Answering, retries and disabling

- **Success:** answer with any 2xx within 10 seconds. Rezify reads at most 64 KB of your answer.
- **Retries:** anything else, including a timeout, is retried after 30 seconds, then 1, 2, 4 and up to 60 minutes between tries. Each delay varies by ±20%. After 24 hours the event is dropped.
- **Disabling:** an endpoint that keeps failing for 3 days, with no success in between, is disabled (`enabled: false`, `disabledReason: "failing"`) and recorded in the audit log. A quiet spell of more than a day without any events restarts the 3 days. Fix the endpoint, then send `PUT …/webhooks/{id}` with `"enabled": true`. Events from while it was disabled are not sent, apart from retries that were already scheduled.
- **Concurrency:** Rezify sends at most 8 requests at once to one endpoint (per worker process), so a slow endpoint delays only its own events.
- **Redirects:** Rezify does not follow redirects. A 3xx counts as a failure.

## The delivery log and replay

```sh
# The last attempts for an endpoint, newest first (pageSize 1 to 100; failedOnly=true for failures)
curl "$REZIFY/v1/environments/$ENV/webhooks/$ID/deliveries?pageSize=20&failedOnly=true" -H "Authorization: Bearer $KEY"

# Send one event to the endpoint again
curl -X POST "$REZIFY/v1/environments/$ENV/webhooks/$ID/replay" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{"eventId": "evt_0193…"}'
```

- **What a log entry shows:** the event, the attempt number, `delivered` or `failed`, your HTTP status, the reason it failed (`status 503`, `timeout`, `connection failed`, `address not allowed`), how long the request took, and whether it was a replay. The attempt number can skip values, because short waits while your endpoint is busy count too.
- **Not logged:** what your endpoint answered. Attempts are kept for 30 days. Pass `nextPageToken` as `pageToken` to get the next page.
- **Replay:** sends the event again, with the same body and a fresh signature. It works for events from the last 30 days. An event older than 24 hours is tried once and not retried. A disabled endpoint must be enabled first, and the endpoint must subscribe to the event's type.

## Checking a request

Each request carries two headers:

```
Rezify-Event-Id: evt_…
Rezify-Signature: t=1800000000,v1=5f2c…
```

To verify a request:

1. Take `t` and every `v1` from `Rezify-Signature`.
2. Compute `hex(HMAC-SHA256(secret, t + "." + raw_body))`, using the raw request body bytes as received, before parsing.
3. Accept the request if any `v1` matches. Use a constant-time comparison.
4. Reject the request if `t` is more than 5 minutes from your clock.
5. Ignore an event id you have already processed, because delivery is at least once.

## Rotating the secret

```sh
curl -X POST "$REZIFY/v1/environments/$ENV/webhooks/$ID/rotate-secret" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{"overlapSeconds": 86400}'
```

- **The overlap:** the response holds the new secret. For the overlap (0 to 7 days, 24 hours if unset), requests are signed with both secrets, so you can deploy the new one without dropping events. `GET …/webhooks/{id}` shows `previousSecretExpiresAt`.
- **Rotating again:** a second rotation during an overlap ends the oldest secret at once.
- **Master keys:** secrets are sealed with Rezify's master keys. `rezify keys rotate` re-wraps them along with every other stored secret.

## Local development

`REZIFY_WEBHOOK_ALLOW_PRIVATE=true` allows plain `http` and private addresses, such as `http://localhost:3000/hook`. Never set it in production: it lets anyone with `webhooks:write` make Rezify call into your network.
