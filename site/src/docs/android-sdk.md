# Android SDK

The Android SDK registers the app's push token with Rezify, ties it to the signed-in user, shows and reports opens, reads and sets the user's preferences, and helps users keep pushes alive on phones with aggressive battery savers.

**Requirements:** minSdk 23, Kotlin or Java 17, and Firebase Cloud Messaging in the app (`google-services.json` and the `com.google.gms.google-services` plugin).

## Set up

Add the SDK from Maven Central:

```kotlin
// build.gradle.kts (app). The artifact is on Maven Central.
dependencies { implementation("io.github.rezify-labs:rezify-android:0.1.1") }
```

Then start it in your `Application`:

```kotlin
class App : Application() {
    override fun onCreate() {
        super.onCreate()
        // The environment's public key (pk_live_... in production) and your Rezify server.
        Rezify.init(this, "pk_live_...", "https://push.example.com")
    }
}
```

That is enough for anonymous pushes. The SDK's `RezifyMessagingService` registers each new FCM token.

If your app has its own `FirebaseMessagingService`, call `Rezify.onNewToken(token)` from its `onNewToken`, and `Notifications.show(context, title, body, message.data)` from `onMessageReceived` for messages that arrive in the foreground.

## Users

```kotlin
// After sign-in. The hash comes from your backend: hex(HMAC-SHA256(secret, userId)).
Rezify.login(userId, hashFromBackend)

// On sign-out. The phone stops getting this user's pushes and stays reachable anonymously.
Rezify.logout()
```

Registration runs in a WorkManager job with backoff, so it survives the phone being offline or the app being killed. It re-registers when the token, the user or the app version changes. See [Client access and identity](/docs/client-access) for the hash.

## Opens

Opens are reported automatically when a tap creates an activity. If the tap reaches an activity that already exists (`singleTop`, `singleTask`), pass the intent on:

```kotlin
override fun onNewIntent(intent: Intent) {
    super.onNewIntent(intent)
    Rezify.handleOpen(intent)
}
```

Each notification is reported once per device.

## Preferences

```kotlin
val prefs = Rezify.getPreferences()          // suspend; needs a signed-in user
Rezify.setPreferences(
    listOf(Preference("marketing", false)),
    quietHours = QuietHours(22 * 60, 7 * 60, "Asia/Dhaka"),
)
```

Calls throw `RezifyException` with the HTTP `status` (0 when the server was not reached) and `retryable`.

## Permission and battery savers

```kotlin
Rezify.requestPermission(activity)          // POST_NOTIFICATIONS on Android 13+, no-op below
Rezify.batteryGuidance(context)?.let {      // null when nothing is needed
    showDialog(it.title, it.steps) { startActivity(it.intent) }
}
```

`batteryGuidance` opens the right auto-start or background screen on Xiaomi, OPPO, realme, OnePlus, vivo, Huawei and Honor, gives advice for Samsung, and falls back to Android's battery optimisation list.

## Storage and backups

The SDK keeps its state (token, installation id, the user's hash) in `noBackupFilesDir`, which Android never backs up, so restoring a backup on another phone does not carry this phone's identity over.

## Tested on

The SDK is tested with unit tests, against a live Rezify server, on the emulator, and on real phones (Samsung Galaxy A34, Android 16): pushes arrive in the foreground, in the background and after the app is killed; taps count as opens; login and logout move the phone between users.
