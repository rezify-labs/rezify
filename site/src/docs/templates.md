# Templates and workflows

A **template** holds a message with `{{tags}}`. A **workflow** names a template and says what kind of message it is: its category, its lane, an optional frequency cap, and whether it is critical. Your backend sends by workflow key and passes the values the template needs. Both can be edited in the dashboard's **Templates** screen, with a live preview.

## Save a template

```bash
curl -X PUT "$REZIFY/v1/environments/$ENV/templates/order-shipped" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "content": {
    "title": "Order #{{order_id}} shipped",
    "body": "Hi {{subscriber.name | default \"there\"}}, {{items}} item(s) on the way{{#express}} (express){{/express}}",
    "data": {"screen": "orders", "order": "{{order_id}}"},
    "localized": {"bn": {"title": "অর্ডার #{{order_id}} পাঠানো হয়েছে"}}
  }
}'
# {"version":1}
```

The key needs `templates:write`. Every save is a new, immutable version; `GET …/templates/order-shipped?version=1` reads an old one. Keys are 1 to 64 of `a-z 0-9 _ -`.

## Tags

| Tag | Reads |
|---|---|
| `{{order_id}}`, `{{payload.order.id}}` | The send's payload |
| `{{subscriber.name}}`, `{{subscriber.external_id}}` | The subscriber's attributes and id |
| `{{#paid}}…{{/paid}}` | Shown when `paid` is true; repeated for each item of a list |
| `{{^paid}}…{{/paid}}` | Shown when `paid` is false, empty or missing |
| `{{name \| upper}}`, `\| lower`, `\| default "text"` | Filters, applied in order |
| `{{! note }}` | A comment |

- Missing values print nothing. Values are data: a value that looks like a tag is printed as text, never rendered.
- Limits: 8 KB of source per field, 8 nested sections, 100 items per list. The rendered message must fit in 3.5 KB.
- Send large numeric ids as strings: payload numbers pass through JSON doubles.

### Rendering cost

A template that reads `{{subscriber.…}}` is rendered once per subscriber, by the workers. One that does not is rendered once per locale when the notification is accepted, as cheap as inline content. Prefer payload values when they are the same for everyone.

## Save a workflow

```bash
curl -X PUT "$REZIFY/v1/environments/$ENV/workflows/order-shipped" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "workflow": {
    "category": "orders",
    "lane": "LANE_TRANSACTIONAL",
    "templateKey": "order-shipped",
    "frequencyCap": {"count": 5, "windowSeconds": 3600}
  }
}'
```

| Field | Meaning |
|---|---|
| `category` | What users opt out of, such as `orders` or `marketing` |
| `lane` | `LANE_TRANSACTIONAL` or `LANE_BULK` (default) |
| `templateKey` | The template it sends |
| `frequencyCap` | At most `count` sends of this category per subscriber in any `windowSeconds` (60 s to 7 days) |
| `critical` | Always delivered: ignores opt-outs and caps; must be transactional |

Saving a critical workflow, changing one, or saving a template a critical workflow sends needs the `workflows:critical` scope, so a key that only edits templates cannot make a message bypass opt-outs.

## Send

```bash
curl -X POST "$REZIFY/v1/environments/$ENV/notifications" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "audience": {"subscribers": {"externalIds": ["u-123"]}},
  "workflow": "order-shipped",
  "payload": {"order_id": "4821", "items": 3, "express": true}
}'
```

- The notification uses the template's latest version at that moment.
- Leave `lane` out, or set the workflow's own.
- `payload` is a JSON object of at most 16 KB.
- A message that renders too large, without a title and body, or with a non-https image is refused when it can be checked at once, and otherwise recorded as `failed` for that subscriber.
