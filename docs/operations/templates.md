# Templates and workflows

A **template** holds a message with `{{tags}}`. A **workflow** names a template and says what kind of message it is (its category), which lane it uses and whether it is critical. Backends send by workflow key and pass the values the template needs.

## 1. Save a template

```sh
curl -X PUT "$REZIFY/v1/environments/$ENV/templates/order-paid" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "content": {
    "title": "Order #{{order.id}} is paid",
    "body": "Thanks {{subscriber.first_name | default \"there\"}}!",
    "data": {"order": "{{order.id}}"},
    "localized": {"bn": {"title": "অর্ডার #{{order.id}} পরিশোধিত"}}
  }
}'
# {"version":1}
```

The key needs the `templates:write` scope. Each save is a new version; `GET …/templates/order-paid?version=1` reads an old one.

### Tags

| Tag | Reads |
|---|---|
| `{{order.id}}`, `{{payload.order.id}}` | the payload of the send |
| `{{subscriber.first_name}}`, `{{subscriber.external_id}}` | the subscriber's attributes and external id |
| `{{#paid}}…{{/paid}}` | shown when `paid` is true; repeated for each item when it is a list (inside, names read the item first) |
| `{{^paid}}…{{/paid}}` | shown when `paid` is false, empty or missing |
| `{{name \| upper}}`, `\| lower`, `\| default "text"` | filters, in order |
| `{{! note }}` | a comment |

Missing values print nothing. Lists and objects print nothing; numbers print as written in JSON.

### Cost

A template that reads `{{subscriber.…}}` is rendered once per subscriber, by the provider workers, which read each job's subscribers in one query. One that does not is rendered once per locale when the notification is accepted, which is as cheap as inline content. Prefer passing values in the payload when they are the same for everyone.

## 2. Save a workflow

```sh
curl -X PUT "$REZIFY/v1/environments/$ENV/workflows/order-paid" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "workflow": {"category": "orders", "lane": "LANE_TRANSACTIONAL", "templateKey": "order-paid"}
}'
```

`critical: true` marks a message that must always arrive (a one-time code); it must be transactional.

## 3. Send

```sh
curl -X POST "$REZIFY/v1/environments/$ENV/notifications" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "audience": {"subscribers": {"externalIds": ["u-123"]}},
  "workflow": "order-paid",
  "payload": {"order": {"id": 9812}}
}'
```

- The notification uses the template's latest version at that moment; editing the template later does not change it.
- Leave `lane` out (or set the workflow's).
- `payload` is a JSON object of at most 16 KB.
- A message that renders over 3.5 KB, without a title and body, or with a non-https image is refused when it can be checked at accept time, and otherwise recorded as `failed` (`bad_request`) for that subscriber.
