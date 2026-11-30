# Rezify for React Native

A thin TurboModule over the [Android](../android) and [iOS](../ios) SDKs. Apache-2.0.
React Native 0.80 or later with the New Architecture (0.88 is what is tested), iOS 15.1.

> Android is built and run in an emulator. **iOS has not been built with Xcode yet.**

## Set up

Until it is on npm: `npm run build && npm pack` here, then `npm install <the .tgz>` in the app.

- **Android:** set up Firebase in the app (`google-services.json` and its Gradle plugin). Until
  the Android SDK is on Maven Central, publish it to Maven Local:
  `cd sdks/android && ./gradlew :rezify:publishReleasePublicationToMavenLocal`.
  If the app can be tapped open before JavaScript first calls Rezify, add
  `override fun onNewIntent(intent: Intent) { super.onNewIntent(intent); setIntent(intent) }` to
  MainActivity.
  A development server over plain `http://` needs `android:usesCleartextTraffic="true"` in the
  debug manifest.
- **iOS:** add the Push Notifications capability, `pod 'Rezify', :path => '.../sdks/ios'` to the
  Podfile, and to `AppDelegate.swift`:

```swift
import Rezify

// in didFinishLaunchingWithOptions: catches a tap that launches the app before JavaScript runs
Rezify.prepare()

func application(_ application: UIApplication,
                 didRegisterForRemoteNotificationsWithDeviceToken token: Data) {
    Rezify.setDeviceToken(token)
}
```

## Use

```ts
import { Rezify } from '@rezify-labs/react-native';

await Rezify.start({ appKey: 'pk_live_...', baseUrl: 'https://push.example.com' });
await Rezify.requestPermission();                 // from a screen that explains why
await Rezify.login(user.id, hashFromBackend);     // hex(HMAC-SHA256(idv secret, user id))
await Rezify.setPreferences([{ category: 'marketing', enabled: false }],
  { quietHours: { startMinute: 1320, endMinute: 420, timezone: 'Asia/Dhaka' } });
await Rezify.logout();

const advice = await Rezify.batteryGuidance();    // Android; null when nothing is needed
if (advice) await Rezify.openBatterySettings();
```

Opens are reported on both platforms without extra code. Calls reject with `RezifyError`: a
`code` (`not_started`, `not_logged_in`, `user_changed`, `invalid_argument`, `server`), and for `server` the
HTTP `status`, `retryable` and `retryAfterSeconds`.

## In-app inbox

```ts
const page = await Rezify.inbox.list();                   // needs login
await Rezify.inbox.markRead(page.items[0].notificationId); // also markUnread, archive, unarchive
await Rezify.inbox.markAllRead(page.items[0]);            // up to the newest item the user has seen

const stop = Rezify.inbox.onChange(({ unread, externalId }) => {
  badge(unread);                                          // 100 means "99+"
  reloadFirstPage(externalId);                            // clear it first when the user changed
});
```

## Developing

`npm run typecheck`, `npm test`, and `scripts/android-build.sh`, which builds a fresh app with
the package.
