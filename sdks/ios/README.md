# Rezify iOS SDK

Registers the app's APNs token with Rezify, ties it to the signed-in user, reports opens, and
reads and sets the user's notification preferences. Apache-2.0, no dependencies.

Requires iOS 15 and Xcode 15 or later.

> **Not yet run on an Apple device or built with Xcode.** The rules, the client and the storage
> are tested on Linux and against a real Rezify; the iOS-only files are type-checked against
> stubs. Do the checklist below before using it in production.

## Set up

1. In Xcode, add the package (`sdks/ios`, **Add Local**; or CocoaPods:
   `pod 'Rezify', :path => '.../sdks/ios'`) and the **Push Notifications** capability.
2. In the dashboard's Setup screen, upload the APNs key (`.p8`, key id, team id, bundle id).
   Tick sandbox for apps run from Xcode; TestFlight and the App Store use production.
3. Start it while the app launches:

```swift
final class AppDelegate: NSObject, UIApplicationDelegate {
    func application(_ application: UIApplication,
                     didFinishLaunchingWithOptions options: [UIApplication.LaunchOptionsKey: Any]?) -> Bool {
        // The environment's public key (pk_live_... in production) and your Rezify server.
        try! Rezify.start(appKey: "pk_live_...", baseURL: URL(string: "https://push.example.com")!)
        return true
    }

    func application(_ application: UIApplication,
                     didRegisterForRemoteNotificationsWithDeviceToken token: Data) {
        Rezify.setDeviceToken(token)
    }
}
```

`start` throws only for wrong settings. SwiftUI apps add the delegate with
`@UIApplicationDelegateAdaptor`.

## Users

```swift
// After sign-in. The hash comes from your backend: hex(HMAC-SHA256(idv secret, userId)).
try Rezify.login(userId, hash: hashFromBackend)

// On sign-out. The phone stops getting this user's pushes and stays reachable anonymously.
try Rezify.logout()
```

Both are saved at once and sent in the background, with retries while the app runs; what is
left is sent at the next start or foreground. Never put the identity-verification secret
(`rzf_idv_...`) in the app.

If the server refuses a logout for good (the hash expired after the secret was rotated), the
phone leaves APNs and gets no pushes, not even anonymous ones, until the next login: iOS may
hand out the same token again, which the server still ties to the old user.

## Permission, opens and preferences

```swift
let granted = try await Rezify.requestPermission()   // from a screen that explains why

let prefs = try await Rezify.getPreferences()         // needs login
try await Rezify.setPreferences([Preference(category: "marketing", enabled: false)],
                                quietHours: QuietHours(startMinute: 22 * 60, endMinute: 7 * 60, timezone: "Asia/Dhaka"))
```

Opens are reported on their own, and pushes in the foreground show as banners: the SDK places
itself in front of `UNUserNotificationCenter`'s delegate and passes every call on. An app that
sets its own delegate after `start` calls `Rezify.handleOpen(response.notification.request.content.userInfo)`
from `didReceive`, and can pass `handlesNotifications: false` to `start`.

Calls throw `RezifyError`; `.server` has the HTTP status (0 when the server was not reached)
and `isRetryable`.

## In-app inbox

```swift
let page = try await Rezify.inbox.list()                  // needs login
try await Rezify.inbox.markRead(page.items[0].id)         // also markUnread, archive, unarchive
try await Rezify.inbox.markAllRead(page.items[0])         // up to the newest item the user has seen

subscription = Rezify.inbox.onChange { change in          // on the main actor, until cancelled or released
    badge = change.unread                                 // 100 means "99+"
    reloadFirstPage(change.externalId)                    // clear it first when the user changed
}
```

While something listens and the app is in the foreground, the SDK keeps one connection. The
list is your app's own UI; titles and bodies are plain text.

## Images

Add a Notification Service Extension, link `RezifyNotificationService`, and make its class a
subclass:

```swift
import RezifyNotificationService
final class NotificationService: RezifyNotificationService {}
```

## Storage

The state (token, installation id, the user's hash) is one file in Application Support, out of
backups and encrypted until the first unlock after a restart; one per app key.

## Developing

```sh
swift test             # Linux or macOS
./typecheck-ios.sh     # the iOS-only files (and the Flutter and React Native wrappers), Linux
dev/up.sh && sdks/ios/live-test.sh     # against a real Rezify, from the repository root
```

Without Swift: `docker run --rm -v "$PWD/..":/src -w /src/ios swift:6.0-jammy swift test`.

## Publishing

Swift Package Manager wants `Package.swift` at the root of a repository, so a release goes to
its own mirror repository; CocoaPods can use this one.

## Real-device checklist

1. It builds in Xcode, for a device and the simulator, without warnings.
2. A push to the anonymous device arrives in the foreground (banner), in the background and
   after the app is swiped away.
3. A tap counts one open in the dashboard, also when it launches the app.
4. Log in, send to that user: it arrives. Log out, send again: it does not.
5. Log out in flight mode, close the app, go online, open it: the user's pushes stop.
6. Restart the phone and do not unlock it, send a push: after unlocking, the user is still
   logged in.
7. A push with an image shows it (Notification Service Extension).
8. The inbox: a send with `"inbox": true` changes the count while the app is open, and after a
   minute in the background the count is right again at once.
9. An app with its own notification delegate still gets its calls.
