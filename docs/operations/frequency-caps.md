# Frequency caps

A workflow can limit how often one subscriber receives its **category**, for example at most 3 `marketing` notifications a day. Subscribers already at the cap are left out of that notification. Each phone left out is recorded as `skipped` with the class `frequency_cap`, so `GetNotification`'s counts still add up to the audience. Rezify does not hold these sends for later.

## Setting a cap

```sh
curl -X PUT "$REZIFY/v1/environments/$ENV/workflows/weekly-deals" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "workflow": {"category": "marketing", "templateKey": "deals",
               "frequencyCap": {"count": 3, "windowSeconds": 86400}}
}'
```

Saving a workflow needs the `templates:write` scope. To remove the cap, save the workflow again without `frequencyCap`.

## Rules

- `count` is 1 to 100, and `windowSeconds` is 60 (one minute) to 604800 (seven days).
- The window **slides**. "3 a day" means at most 3 in any 24 hours, not 3 per calendar day.
- **The count is per category, not per workflow.** Every capped workflow in a category adds to one count per subscriber, and each workflow checks that count against its own window. A workflow without a cap is neither counted nor limited, even when it shares the category.
- A subscriber is counted once Rezify decides to send to them: they have an active device of a provider this install sends for, and they did not opt out (`docs/operations/preferences.md`). They count even if the send then fails.
- A notification takes the cap the workflow had when the notification was accepted. Editing the cap later does not change notifications already accepted.
- A **critical** workflow ignores caps, so it cannot have one.
- Inline content, which has no workflow, is never capped.

## Where the counts live

The counts are kept in Redis under `rezify:cap:`. Each subscriber and category gets one small key, which holds at most 100 entries. After each write, the key is kept for the longest window any workflow of the category has used. That way a send counted by a 1-minute cap still counts toward a 7-day cap of the same category. If you lengthen a cap, the longer window cannot see sends older than the category's previous longest window. Plan for about 180 bytes per subscriber and category, plus about 25 bytes for each further entry: a capped broadcast to a million subscribers adds roughly 180 MB to Redis until its window ends. If Redis is wiped, the counts start again from zero, so subscribers can receive up to one window's worth of extra notifications. With `REZIFY_QUEUE_DRIVER=memory`, the counts are kept in that one process, for at most a million subscribers and categories. Past that, a tenth are forgotten and those subscribers can receive more than their cap.
