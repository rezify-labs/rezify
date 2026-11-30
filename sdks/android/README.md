# Rezify Android SDK

Registers the app's push token with Rezify, ties it to the signed-in user, reports opens,
and reads and sets the user's notification preferences. Apache-2.0.

Requires minSdk 23, Kotlin or Java 17, and Firebase Cloud Messaging set up in the app
(`google-services.json` and the `com.google.gms.google-services` plugin).

## Set up

```kotlin
// settings.gradle.kts: include the module, or add the published artifact once it exists.
dependencies { implementation(project(":rezify")) }
```

```kotlin
class App : Application() {
    override fun onCreate() {
        super.onCreate()
        // The environment's public key (pk_live_... in production) and your Rezify server.
        Rezify.init(this, "pk_live_...", "https://push.example.com")
    }
}
```

That is enough for anonymous pushes. The SDK's `RezifyMessagingService` registers each new
FCM token. If the app has its own `FirebaseMessagingService`, call `Rezify.onNewToken(token)`
from its `onNewToken`, and `Notifications.show(context, title, body, message.data)` from its
`onMessageReceived` for messages that arrive in the foreground.

## Users

```kotlin
// After sign-in. The hash comes from your backend: hex(HMAC-SHA256(idv secret, userId)).
Rezify.login(userId, hashFromBackend)

// On sign-out. The phone stops getting this user's pushes and stays reachable anonymously.
Rezify.logout()
```

Never put the identity-verification secret (`rzf_idv_...`) in the app. See
`docs/operations/identity-verification.md`.

Registration runs in a WorkManager job with backoff, so it is not lost when the phone is
offline or the app is killed. It re-registers when the token, the user or the app version
changes.

## Opens

Opens are reported on their own when the user taps a notification that creates an
activity. When the tap reaches an activity that already exists (`singleTop`, `singleTask`),
Android delivers it to `onNewIntent` instead, so pass it on:

```kotlin
override fun onNewIntent(intent: Intent) {
    super.onNewIntent(intent)
    Rezify.handleOpen(intent)
}
```

Apps that route taps themselves call `Rezify.handleOpen(intent)` too. Each notification is
reported once per device.

## Preferences

```kotlin
val prefs = Rezify.getPreferences()                       // suspend; needs login
Rezify.setPreferences(listOf(Preference("marketing", false)),
    quietHours = QuietHours(22 * 60, 7 * 60, "Asia/Dhaka"))
```

Calls throw `RezifyException` with the HTTP `status` (0 when the server was not reached)
and `retryable`.

## In-app inbox

```kotlin
val page = Rezify.inbox.list()                            // suspend; needs login
Rezify.inbox.markRead(page.items[0].notificationId)       // also markUnread, archive, unarchive
Rezify.inbox.markAllRead(page.items[0])                   // up to the newest item the user has seen

val sub = Rezify.inbox.onChange { change ->               // on the main thread, until sub.close()
    badge(change.unread)                                  // 100 means "99+"
    reloadFirstPage(change.externalId)                    // clear it first when the user changed
}
```

While something listens and the app is on screen, the SDK keeps one connection. The list is
your app's own UI; titles and bodies are plain text. An answer that comes after the user
changed is dropped with an `IllegalStateException`.

## Permission and battery savers

```kotlin
Rezify.requestPermission(activity)        // POST_NOTIFICATIONS on Android 13+, no-op below
Rezify.batteryGuidance(context)?.let {    // null when nothing is needed
    showDialog(it.title, it.steps) { startActivity(it.intent) }
}
```

`batteryGuidance` knows the auto-start and background screens of Xiaomi, OPPO/realme/OnePlus,
vivo, Huawei/Honor and Samsung, and falls back to Android's battery optimisation list.

## Backups

The SDK keeps its state (token, installation id, the user's hash) in
`noBackupFilesDir/rezify-state.json`, which Android never backs up, so a restore on another
phone does not carry this phone's identity over. No backup rules are needed for it.

## Developing

```sh
export JAVA_HOME=/path/to/jdk17 ANDROID_HOME=/path/to/android-sdk
./gradlew :rezify:testDebugUnitTest :rezify:lintDebug :sample:assembleDebug   # what CI runs
dev/up.sh && sdks/android/live-test.sh      # the SDK against a real Rezify (from the repo root)
sdks/android/emulator-test.sh               # WorkManager, storage and opens on an emulator
```

The sample app reads `rezify.appKey`, `rezify.baseUrl` and `rezify.sample.applicationId`
from Gradle properties; put the owner's `google-services.json` in `sample/` for real pushes.

## Real-phone checklist

Run once per release on a real phone (the emulator covers the rest):

1. Install the sample with the real Firebase config and a development app key.
2. Send a push to the anonymous device from the dashboard: it arrives with the app in the
   foreground, in the background, and after the app is swiped away.
3. Tap it: the notification's detail in the dashboard counts one open.
4. Log in with a hash from the backend, send to that user: it arrives. Log out, send to
   that user again: it does not arrive; an anonymous broadcast still does.
5. On a Xiaomi, OPPO, vivo or Samsung phone: "Battery advice" opens the right screen, and
   after following it a push arrives when the app has been closed for an hour.
