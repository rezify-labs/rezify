# Web SDK

The Web SDK subscribes the browser to push, ties it to your signed-in user, shows notifications from a service worker, reports opens, reads and sets preferences, and shows the [in-app inbox](/docs/inbox). It has no dependencies.

## Install

```bash
npm install @rezify-labs/web
```

## In your page

```ts
import { Rezify } from "@rezify-labs/web";

const rezify = new Rezify({
  appKey: "pk_live_...",              // the environment's public key, never a service key
  baseUrl: "https://push.example.com",
  vapidPublicKey: "B...",             // from `rezify admin generate-vapid`; not needed for the inbox alone
});

await rezify.start();                 // on every page load: picks up changes, never prompts

button.onclick = () => rezify.subscribe();   // asks permission: call it from a click

await rezify.login(user.id, hashFromYourBackend); // hex(HMAC-SHA256(secret, user.id))
await rezify.logout();                // this browser stops getting the user's pushes

await rezify.getPreferences();
await rezify.setPreferences([{ category: "marketing", enabled: false }], {
  quietHours: { startMinute: 22 * 60, endMinute: 7 * 60, timezone: "Asia/Dhaka" },
});
```

## In your service worker

Serve it as `/rezify-sw.js` (or set `serviceWorkerUrl`; add `serviceWorkerType: "module"` for an ES module worker):

```ts
import { installRezify } from "@rezify-labs/web/sw";
installRezify({ appKey: "pk_live_...", baseUrl: "https://push.example.com" });
```

It shows Rezify pushes and leaves other pushes to your own handlers. On a click it reports the open and opens the push's `url` data when it is on your own origin, otherwise `/`.

## Behaviour

- Errors are `RezifyError` with `status`, `message` and `retryable`. Registration retries a few times in the page, and whatever still fails is finished by the next `start()`.
- `unsubscribe()` turns push off for this browser until `subscribe()` is called again.
- The user's hash is kept in localStorage until logout completes. Like any token in the page, keep your origin free of XSS.
- The SDK calls the client API over the Connect protocol, which allows any origin.

## Checklist

1. Open your site in Chrome, click subscribe and allow. The dashboard shows a web device.
2. Send a notification: it appears with the tab closed. Click it: the page opens and the notification shows **opened 1**.
3. Log in and send to that subscriber: it arrives. Log out: it no longer does.
4. Repeat in Firefox and Safari.
