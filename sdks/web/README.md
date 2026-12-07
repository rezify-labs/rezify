# @rezify-labs/web

Web push for [Rezify](../../README.md): subscribes the browser, ties it to your signed-in
user, shows notifications from a service worker, reports opens, reads and sets
preferences, and shows the in-app inbox. Apache-2.0. No dependencies.

## Install

```bash
npm install @rezify-labs/web
```

## Use

In your page:

```ts
import { Rezify } from "@rezify-labs/web";

const rezify = new Rezify({
  appKey: "pk_live_...",                   // the environment's public key, never a service key
  baseUrl: "https://push.example.com",
  vapidPublicKey: "B...",                  // from `rezify admin generate-vapid`
});

await rezify.start();                      // every page load: picks up changes, never prompts

button.onclick = () => rezify.subscribe(); // asks permission: call it from a click

await rezify.login(user.id, hashFromYourBackend); // hex(HMAC-SHA256(secret, user.id))
await rezify.logout();                     // this browser stops getting the user's pushes

await rezify.getPreferences();
await rezify.setPreferences([{ category: "marketing", enabled: false }],
  { quietHours: { startMinute: 22 * 60, endMinute: 7 * 60, timezone: "Asia/Dhaka" } });
```

In your service worker, served as `/rezify-sw.js` (or set `serviceWorkerUrl`; add
`serviceWorkerType: "module"` for an ES module worker):

```ts
import { installRezify } from "@rezify-labs/web/sw";
installRezify({ appKey: "pk_live_...", baseUrl: "https://push.example.com" });
```

It shows Rezify pushes (other pushes are left to your own handlers), and on a click it
reports the open and opens the push's `url` data when it is on your own origin, else `/`.

## Inbox

```ts
const { items, nextPageToken, unread } = await rezify.inbox.list();
await rezify.inbox.markRead(items[0].notificationId);  // markUnread, archive, unarchive: one id or many
await rezify.inbox.markAllRead(items[0]);              // up to the newest item the user has seen
const stop = rezify.inbox.onChange(({ unread, externalId }) => { /* live */ });
```

Or the ready-made bell and list, a custom element with no dependencies:

```ts
import { defineRezifyInbox } from "@rezify-labs/web/inbox-element";
defineRezifyInbox();
document.querySelector("rezify-inbox")!.rezify = rezify;   // <rezify-inbox></rezify-inbox>
```

It fires a cancelable `rezify-open` event (the item in `detail`), then opens the item's
`url` data when that is on this origin; another origin's is left to you. `theme="light|dark|auto"`, `placement="start"`,
`labels` for translations, `--rezify-*` CSS properties for the look (see `src/inbox-element.ts`).
It shows content as text only and needs no `'unsafe-inline'`.

`onChange` keeps one connection while the page is visible and a user is signed in. It
follows logins and logouts, also from other tabs. A page that only shows the inbox can
leave `vapidPublicKey` out.

## Errors and state

Errors are `RezifyError` (`status`, `message`, `retryable`). Registration retries a few
times in the page; what still fails is finished by the next `start()`.

`unsubscribe()` turns push off for this browser until `subscribe()` is called again.
The SDK keeps the user's hash in localStorage until logout completes: like any token in
the page, keep your origin free of XSS.

The SDK calls the client API over the Connect protocol (`POST /rezify.v1.ClientService/...`),
which the server's CORS policy allows from any origin.

## Develop

```bash
npm ci && npm run typecheck && npm run build && npm test
scripts/server-it.sh   # contract test + Playwright (Chromium) against a real Rezify; needs dev/up.sh's PostgreSQL
```

## Browser checklist (owner, optional)

With a real VAPID credential set on a development environment:

1. Open your site in Chrome, click subscribe, allow. The dashboard shows a web device.
2. Send a notification: it appears with the tab closed. Click it: the page opens and the
   notification's detail shows **opened 1**.
3. Log in, send to that subscriber: it arrives. Log out: it no longer does; a broadcast still does.
4. Repeat 2 in Firefox.
