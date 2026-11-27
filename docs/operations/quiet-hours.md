# Quiet hours

A subscriber can choose quiet hours, such as 22:00 to 07:00 in their own timezone. A **bulk** notification that reaches them during that window is held, and is sent when the window ends. **Transactional** notifications (one-time codes, receipts) and critical workflows are never held.

> A notification sent without a `lane` is **bulk**, so it can be held. Send one-time codes and other urgent messages with `"lane": "LANE_TRANSACTIONAL"`, or through a transactional workflow.

## Setting them

From your backend (`subscribers:write`):

```sh
curl -X PUT "$REZIFY/v1/environments/$ENV/subscribers/u-123/preferences" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "quietHours": {"startMinute": 1320, "endMinute": 420, "timezone": "Asia/Dhaka"}
}'
```

From the app, send the same body to `PUT /v1/client/preferences` with the subscriber's identity headers (`docs/operations/identity-verification.md`). Anonymous devices cannot have quiet hours.

To remove them, send `{"clearQuietHours": true}`. `GET` on the same path returns them next to the subscriber's preferences.

## Rules

- **The window:** `startMinute` and `endMinute` are minutes after local midnight (0 to 1439), and they must differ. A start after the end crosses midnight: 1320 to 420 is 22:00 to 07:00.
- **The timezone:** quiet hours need one. `timezone` (an IANA name) also becomes the subscriber's timezone. Leave it out only if the subscriber already has a timezone; otherwise the call is refused.
- **Daylight saving:** the window follows the local clock. "Until 07:00" ends when the subscriber's clock first shows 07:00.
  - If the end time doesn't exist that night, the window ends when the clock jumps past it: quiet until 02:30 ends at 03:00 on a night when 02:00 becomes 03:00.
  - If the clock falls back out of the window, it ends then: quiet 01:30 to 02:30 ends when 02:00 becomes 01:00.
- **What happens to a held send:** it goes out within about 10 seconds of the window ending. Preferences and frequency caps are checked when it goes out, not when it was held.
- **Counts:** `GetNotification` reports `deliveries.held`, the number of subscribers still waiting. A held subscriber appears in the other counts once their send goes out.

## Where held sends live

Held sends are stored in PostgreSQL (`held_sends`), so they survive a restart or the loss of Redis. A send is held for at most the length of the window: under a day, or up to 25 hours on a night the clocks go back. A held send that still could not go out two days after it was due is dropped and logged as an error.
