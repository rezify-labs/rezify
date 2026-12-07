# In-app inbox

Keeps a list of each user's notifications inside your app or website: a bell with an unread count, items that stay after the push is dismissed, and read state that follows the user across devices. New items appear live.

The server API, the Web SDK and the Android SDK support it. The iOS, Flutter and React Native packages have the same calls but are not published yet.

## Put a notification in the inbox

Add `"inbox": true` to a send, or switch **In-app inbox** on for a workflow:

```bash
curl -X POST "$REZIFY/v1/environments/$ENV/notifications" \
  -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"audience":{"subscribers":{"externalIds":["user-42"]}},"content":{"title":"Order shipped","data":{"url":"/orders/7"}},"inbox":true}'
```

- Every subscriber of the audience gets an item, with or without a device that receives push.
- A user who opted out of the category gets none (critical sends ignore that). Quiet hours and frequency caps do not apply: an item makes no sound.
- Items are kept 13 months. The text is resolved when it is read, in the user's language at that time.

## Show it on your website

```ts
import { Rezify } from "@rezify-labs/web";
import { defineRezifyInbox } from "@rezify-labs/web/inbox-element";

const rezify = new Rezify({ appKey: "pk_live_...", baseUrl: "https://push.example.com" });
await rezify.login(user.id, hashFromYourBackend);

defineRezifyInbox();
document.querySelector("rezify-inbox")!.rezify = rezify;
```

```html
<rezify-inbox></rezify-inbox>
```

`vapidPublicKey` is only needed for push. Choosing an item marks it read and opens its `url` data when that is on your own origin. To handle it yourself (a router, say), cancel the event:

```ts
inbox.addEventListener("rezify-open", (e) => {
  const { url } = (e as CustomEvent<InboxItem>).detail.data;
  if (!url || !/^\/(?!\/)/.test(url)) return;   // only paths of your own site
  e.preventDefault();
  router.push(url);
});
```

| Setting | What |
|---|---|
| `placement="start"` | Opens the list toward the other side (a bell on the left of the page) |
| `theme` | `light` (default), `dark` or `auto` (as the system) |
| `labels` property | The texts, for another language |
| `--rezify-accent`, `--rezify-background`, `--rezify-text`, `--rezify-muted`, `--rezify-border`, `--rezify-hover`, `--rezify-badge`, `--rezify-on-badge`, `--rezify-radius`, `--rezify-font`, `--rezify-bell`, `--rezify-z-index` | CSS custom properties |

The element needs no `'unsafe-inline'` in your Content Security Policy; allow your Rezify server in `connect-src`, and `https:` images in `img-src` if your notifications have pictures.

## Build your own list

```ts
const { items, nextPageToken, unread } = await rezify.inbox.list({ view: "inbox", pageSize: 20 });
await rezify.inbox.markRead(items[0].notificationId);
await rezify.inbox.archive([id1, id2]);          // also markUnread, unarchive
await rezify.inbox.markAllRead(items[0]);        // up to the newest item the user has seen

const stop = rezify.inbox.onChange(({ unread, externalId }) => {
  showBadge(unread);                             // 100 means "99+"
  reloadFirstPage();                             // clear it first when externalId changed (null: signed out)
});
```

While something listens and the page is visible, the SDK keeps one live connection. It reconnects by itself, and reads the count every five minutes in case an event was lost.

Titles and bodies are plain text: never insert them as HTML.

## Android

```kotlin
val page = Rezify.inbox.list()                            // suspend; needs login
Rezify.inbox.markRead(page.items[0].notificationId)       // also markUnread, archive, unarchive
Rezify.inbox.markAllRead(page.items[0])                   // up to the newest item the user has seen

val sub = Rezify.inbox.onChange { change ->               // on the main thread, until sub.close()
    badge(change.unread)                                  // 100 means "99+"
    reloadFirstPage(change.externalId)                    // clear it first when the user changed
}
```

The list is your app's own UI. The SDK keeps one connection while something listens and the app is on screen.

## Run it

The `realtime` role holds the open connections (`--roles all` includes it), so you can scale it on its own. See [Scaling](/docs/scaling). Behind a proxy, turn response buffering off for `/v1/client/inbox/stream`.
