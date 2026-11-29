# Preferences, quiet hours and caps

Rezify gives users control over what reaches them, and gives you guard rails against sending too much. All three rules key on a workflow's **category**.

## Preferences

A subscriber can turn off a category, such as `marketing`. A notification sent through a workflow of that category skips them, and each phone left out is recorded as `skipped`, so the counts still add up to the audience.

From your backend:

```bash
curl -X PUT "$REZIFY/v1/environments/$ENV/subscribers/u-123/preferences" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "preferences": [{"category": "marketing", "enabled": false}]
}'
curl "$REZIFY/v1/environments/$ENV/subscribers/u-123/preferences" -H "Authorization: Bearer $KEY"
```

From the app, the [Android](/docs/android-sdk) and [Web](/docs/web-sdk) SDKs call `setPreferences` for the signed-in user.

- A category nobody set is enabled. Only categories that were set are returned.
- At most 50 per call and 500 per subscriber. Categories are 1 to 64 of `a-z 0-9 _ -`.
- **Critical** workflows (one-time codes, security alerts) ignore preferences.
- Inline content has no category and is never filtered.
- Anonymous devices cannot have preferences.

## Quiet hours

A subscriber can choose quiet hours, such as 22:00 to 07:00 in their own timezone. A **bulk** notification that reaches them inside that window is held and sent when it ends. **Transactional** and **critical** sends are never held.

```bash
curl -X PUT "$REZIFY/v1/environments/$ENV/subscribers/u-123/preferences" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "quietHours": {"startMinute": 1320, "endMinute": 420, "timezone": "Asia/Dhaka"}
}'
```

> A notification sent without a `lane` is bulk, so it can be held. Send one-time codes with `"lane": "LANE_TRANSACTIONAL"` or through a transactional workflow.

- `startMinute` and `endMinute` are minutes after local midnight (0 to 1439). A start after the end crosses midnight: 1320 to 420 is 22:00 to 07:00.
- Quiet hours need a timezone; `timezone` also becomes the subscriber's timezone.
- The window follows the local clock across daylight-saving changes.
- A held send goes out within about 10 seconds of the window ending; preferences and caps are checked then.
- `{"clearQuietHours": true}` removes them.
- Held sends are stored in PostgreSQL, so they survive restarts. The notification's `held` count shows how many subscribers are still waiting.

## Frequency caps

A workflow can limit how often one subscriber receives its category, for example at most 3 `marketing` notifications a day:

```bash
curl -X PUT "$REZIFY/v1/environments/$ENV/workflows/weekly-deals" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "workflow": {"category": "marketing", "templateKey": "deals",
               "frequencyCap": {"count": 3, "windowSeconds": 86400}}
}'
```

- Subscribers at the cap are left out and recorded as `skipped` (`frequency_cap`). Rezify does not hold them for later.
- `count` is 1 to 100; `windowSeconds` is 60 to 604,800. The window slides: "3 a day" means at most 3 in any 24 hours.
- The count is **per category**: every capped workflow in the category adds to one count per subscriber. A workflow without a cap is neither counted nor limited.
- A notification keeps the cap its workflow had when it was accepted.
- Critical workflows cannot have a cap; inline content is never capped.
