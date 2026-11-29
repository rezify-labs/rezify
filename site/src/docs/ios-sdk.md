# iOS SDK

The iOS SDK does on iPhone and iPad what the [Android SDK](/docs/android-sdk) does: registers the APNs token, ties it to the signed-in user, reports opens, and reads and sets the user's preferences. The code is written and tested off-device; it is being checked on real iPhones before it is published. Until then you can [register iOS devices from your backend](/docs/api-reference#register-a-device).

## How it looks

A Swift Package with no dependencies beyond Apple's frameworks, for iOS 15 and later:

```swift
import Rezify

final class AppDelegate: NSObject, UIApplicationDelegate {
    func application(_ application: UIApplication,
                     didFinishLaunchingWithOptions options: [UIApplication.LaunchOptionsKey: Any]?) -> Bool {
        // The environment's public key and your Rezify server. Throws only for wrong settings.
        try! Rezify.start(appKey: "pk_live_...", baseURL: URL(string: "https://push.example.com")!)
        return true
    }

    func application(_ application: UIApplication,
                     didRegisterForRemoteNotificationsWithDeviceToken token: Data) {
        Rezify.setDeviceToken(token)
    }
}

// Ask for permission from a screen that explains why.
let granted = try await Rezify.requestPermission()

// After sign-in, with the hash from your backend, and on sign-out.
try Rezify.login(userId, hash: hashFromBackend)
try Rezify.logout()

// Preferences and quiet hours for the signed-in user.
try await Rezify.setPreferences([Preference(category: "marketing", enabled: false)],
                                quietHours: QuietHours(startMinute: 22 * 60, endMinute: 7 * 60, timezone: "Asia/Dhaka"))
```

SwiftUI apps add the delegate with `@UIApplicationDelegateAdaptor`.

- **Login and logout** are saved at once and sent in the background with retries; what is left goes out at the next start or foreground.
- **Opens** are reported when the user taps a notification, without extra code.
- **Foreground** notifications show as banners.
- **Images** need a Notification Service Extension: subclass `RezifyNotificationService`.
- **Storage** stays on the device, encrypted and out of backups.

## Until it ships

- Upload your APNs key in the dashboard's **Setup** screen (key id, team id, bundle id and the `.p8` file; tick sandbox for development builds).
- Register each device's token from your app through your own backend, with `PROVIDER_APNS` and `PLATFORM_IOS`. Sends, templates, preferences, quiet hours and analytics already work for those devices.
