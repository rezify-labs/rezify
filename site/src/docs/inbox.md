# In-app inbox

The in-app inbox will keep a list of each user's notifications inside your app or website: a bell with an unread count, items that stay after the push is dismissed, and read state that follows the user across devices.

## Planned shape

- Every notification can also be written to the user's inbox, with the same content, templates and preferences as the push.
- Apps fetch the inbox and receive new items live over **Server-Sent Events**, with **WebSocket** for apps that send read and archive updates the same way. A dropped connection resumes from the last item it saw, so nothing is missed.
- The same identity rules as push apply: the public app key plus your backend's hash for the user.
- Ready-made inbox components for the Web SDK, and inbox calls in the Android and iOS SDKs.
- A separate `realtime` role holds the open connections, so you can scale it on its own (see [Scaling](/docs/scaling)).

## Until it ships

Use [webhooks](/docs/webhooks) to copy `notification.accepted` and `delivery.sent` events into your own store and show them in your app.
