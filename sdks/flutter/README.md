# Rezify for Flutter

A thin plugin over the [Android](../android) and [iOS](../ios) SDKs. Apache-2.0.
Flutter 3.24 or later, Android 6 (API 23), iOS 15.

> Android is built and run in an emulator. **iOS has not been built with Xcode yet.**

## Set up

```yaml
dependencies:
  rezify_flutter:
    path: ../rezify/sdks/flutter   # until it is on pub.dev
```

- **Android:** set up Firebase in the app (`google-services.json` and its Gradle plugin). Until
  the Android SDK is on Maven Central, publish it to Maven Local:
  `cd sdks/android && ./gradlew :rezify:publishReleasePublicationToMavenLocal`.
  A development server over plain `http://` needs `android:usesCleartextTraffic="true"` in the
  debug manifest.
- **iOS:** add the Push Notifications capability, and to the Podfile's Runner target
  `pod 'Rezify', :path => '../../rezify/sdks/ios'`. The plugin forwards the device token and
  other taps. To count the tap that launches the app, add `import Rezify`
  and `Rezify.prepare()` to AppDelegate's `didFinishLaunchingWithOptions`. If your AppDelegate overrides `didRegisterForRemoteNotificationsWithDeviceToken`, call
  `super`.

## Use

```dart
await Rezify.start(appKey: 'pk_live_...', baseUrl: 'https://push.example.com');
await Rezify.requestPermission();                 // from a screen that explains why
await Rezify.login(userId, hashFromBackend);      // hex(HMAC-SHA256(idv secret, userId))
await Rezify.setPreferences([const Preference('marketing', enabled: false)],
    quietHours: const QuietHours(22 * 60, 7 * 60, timezone: 'Asia/Dhaka'));
await Rezify.logout();

final advice = await Rezify.batteryGuidance();    // Android; null when nothing is needed
if (advice != null) await Rezify.openBatterySettings();
```

Opens are reported on both platforms without extra code. Calls throw `RezifyException` with a
`code` (`not_started`, `not_logged_in`, `user_changed`, `invalid_argument`, `server`), and for `server` the
HTTP `status`, `retryable` and `retryAfterSeconds`.

## In-app inbox

```dart
final page = await Rezify.inbox.list();                   // needs login
await Rezify.inbox.markRead([page.items.first.notificationId]);  // also markUnread, archive, unarchive
await Rezify.inbox.markAllRead(page.items.first);         // up to the newest item the user has seen

final sub = Rezify.inbox.changes.listen((change) {        // live until sub.cancel()
  badge(change.unread);                                   // 100 means "99+"
  reloadFirstPage(change.externalId);                     // clear it first when the user changed
});
```

## Developing

`scripts/check.sh` analyzes, tests, and builds an Android app with the plugin.
