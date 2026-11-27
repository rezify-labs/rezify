# Subscriber preferences

A subscriber can turn off a **category** of notifications, such as `marketing`. Categories come from workflows (`docs/operations/templates.md`): a notification sent through a workflow is not sent to subscribers who opted out of its category. Each phone left out is recorded as `skipped`, so `GetNotification`'s counts still add up to the audience.

## From your backend

```sh
curl -X PUT "$REZIFY/v1/environments/$ENV/subscribers/u-123/preferences" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "preferences": [{"category": "marketing", "enabled": false}]
}'
curl "$REZIFY/v1/environments/$ENV/subscribers/u-123/preferences" -H "Authorization: Bearer $KEY"
```

Setting needs `subscribers:write`, reading `subscribers:read`.

## From the app

The app sends the same body to `PUT /v1/client/preferences` with its public key and the subscriber's identity headers (`docs/operations/identity-verification.md`). Anonymous devices cannot have preferences.

## Rules

- A category nobody set is enabled. Only the categories that were set are returned.
- At most 50 per call and 500 stored per subscriber. Categories are 1 to 64 of `a-z 0-9 _ -`.
- Only the `push` channel exists today.
- **Critical workflows** (one-time codes, security alerts) ignore preferences. Saving a critical workflow, changing one, or saving a new version of a template a critical workflow sends needs the `workflows:critical` scope, so a key that only edits templates cannot make a message bypass opt-outs.
- Inline content (sent without a workflow) has no category and is never filtered.
- The same calls set a subscriber's **quiet hours**: see `docs/operations/quiet-hours.md`.
