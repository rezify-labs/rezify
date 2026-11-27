# Event webhooks

Rezify can POST events about your notifications to your own HTTPS endpoints. This page covers registering endpoints and checking signatures. Sending events (`notification.accepted`, `delivery.sent`, `delivery.failed`, `device.invalidated`) arrives in Phase 2.2b.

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
