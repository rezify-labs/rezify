# Sending notifications

Your backend sends with one call:

```
POST /v1/environments/{environment_id}/notifications
Authorization: Bearer rzf_live_…        (scope notifications:send)
```

The same method is `rezify.v1.NotificationService/SendNotification` over gRPC, gRPC-Web and Connect.

## Send inline content

```bash
curl -X POST "$REZIFY/v1/environments/$ENV/notifications" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "audience": {"subscribers": {"externalIds": ["u-123", "u-456"]}},
  "lane": "LANE_TRANSACTIONAL",
  "content": {
    "title": "Your order has shipped",
    "body": "It will arrive on Thursday.",
    "imageUrl": "https://cdn.example.com/parcel.png",
    "data": {"screen": "orders", "order": "4821"},
    "localized": {
      "bn": {"title": "আপনার অর্ডার পাঠানো হয়েছে", "body": "বৃহস্পতিবার পৌঁছাবে।"}
    }
  },
  "idempotencyKey": "order-4821-shipped"
}'
```

The answer is the stored notification:

```json
{"notification": {"id": "0193…", "status": "NOTIFICATION_STATUS_PLANNED", "lane": "LANE_TRANSACTIONAL", "createdAt": "…"}, "duplicate": false}
```

## Send through a workflow

Instead of `content`, name a workflow and pass the values its template needs:

```bash
curl -X POST "$REZIFY/v1/environments/$ENV/notifications" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "audience": {"subscribers": {"externalIds": ["u-123"]}},
  "workflow": "order-shipped",
  "payload": {"order_id": "4821", "items": 3, "express": true}
}'
```

The workflow decides the lane and category, and its template's latest version is copied into the notification, so editing the template later never changes a send already made. See [Templates and workflows](/docs/templates).

## Send to everyone

```json
{"audience": {"all": true}, "content": {"title": "Weekend sale", "body": "20% off everything"}}
```

A broadcast reaches every subscriber's active devices in the environment. It must use the bulk lane. Rezify splits it into batches of 1,000 subscribers and delivers through every provider in parallel. Devices that have never been tied to a subscriber (anonymous devices) are not part of `all`.

## Content rules

| Field | Rule |
|---|---|
| `title`, `body` | Plain text. Each resolved variant must fit in 3.5 KB of JSON |
| `imageUrl` | `https` only |
| `data` | Up to 30 keys of up to 64 characters. `from`, `notification`, `message_type`, `google.*`, `gcm.*`, `rezify` and `rezify_*` are reserved |
| `localized` | Up to 50 locales. Rezify picks the exact locale (`bn-BD`), then the language (`bn`), then the defaults |

Every push carries `rezify_nid` (the notification id) in its data, so the SDKs can report opens.

## Audiences

- A list holds 1 to 1,000 external ids. Duplicates are dropped, and ids that do not exist are skipped.
- Use `all` for everyone; there is no size limit.

## Idempotency

Pass `idempotencyKey` (up to 255 characters) and retry freely. A repeat within at least 24 hours, even a concurrent one, returns the first notification with `"duplicate": true` and sends nothing.

## Checking a notification

```bash
curl "$REZIFY/v1/environments/$ENV/notifications/$ID" -H "Authorization: Bearer $KEY"
```

```json
{"id": "0193…", "status": "NOTIFICATION_STATUS_PLANNED",
 "deliveries": {"sent": "48210", "invalid": "12", "failed": "25", "skipped": "1204", "held": "0", "opened": "9310"}}
```

| Count | Meaning |
|---|---|
| `sent` | Accepted by the push service |
| `invalid` | The token was gone; the device is deactivated |
| `failed` | Refused, no credential, or retries ran out |
| `skipped` | Not sent on purpose: opted out, or at a frequency cap |
| `held` | Subscribers waiting for their quiet hours to end |
| `opened` | Devices that reported a tap |

`GET …/notifications` lists notifications newest first, each with the same counts.

## Errors

Errors use the `{code, message, details}` shape. Over REST: 400 invalid input, 401 a missing or wrong key, 403 a missing scope or the wrong lane, 404 not found, 429 rate limited (with `Retry-After`). Messages never echo ids or say whether something exists.
