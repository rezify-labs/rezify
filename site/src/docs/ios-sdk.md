# iOS SDK

The iOS SDK will do on iPhone and iPad what the [Android SDK](/docs/android-sdk) does today: register the APNs token, tie it to the signed-in user, report opens, and read and set the user's preferences. The server already sends through APNs, so you can [register iOS devices from your backend](/docs/api-reference#register-a-device) now.

## Planned shape

A Swift Package with no dependencies beyond Apple's frameworks, for iOS 15 and later:

```swift
import Rezify

@main
struct ShopApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) var delegate
    var body: some Scene { WindowGroup { ContentView() } }
}

final class AppDelegate: NSObject, UIApplicationDelegate {
    func application(_ application: UIApplication,
                     didFinishLaunchingWithOptions options: [UIApplication.LaunchOptionsKey: Any]?) -> Bool {
        // The environment's public key and your Rezify server, as on Android.
        Rezify.start(appKey: "pk_live_...", baseURL: URL(string: "https://push.example.com")!)
        return true
    }

    func application(_ application: UIApplication,
                     didRegisterForRemoteNotificationsWithDeviceToken token: Data) {
        Rezify.setDeviceToken(token)
    }
}

// Ask for permission from a screen that explains why.
try await Rezify.requestPermission()          // alert, sound, badge

// After sign-in and on sign-out, with the hash from your backend.
try await Rezify.login(userId, hash: hashFromBackend)
try await Rezify.logout()

// Preferences and quiet hours for the signed-in user.
try await Rezify.setPreferences([.init(category: "marketing", enabled: false)],
                                quietHours: .init(start: 22 * 60, end: 7 * 60, timeZone: "Asia/Dhaka"))
```

- **Opens** are reported from `UNUserNotificationCenter` when the user taps a notification, using the `rezify_nid` key Rezify already puts in every APNs payload.
- **Foreground** notifications are shown as banners by default.
- **Storage** stays on the device and out of iCloud backups, as on Android.

## Until it ships

- Upload your APNs key in the dashboard's **Setup** screen (key id, team id, bundle id and the `.p8` file; tick sandbox for development builds).
- Register each device's token from your app through your own backend, with `PROVIDER_APNS` and `PLATFORM_IOS`. Sends, templates, preferences, quiet hours and analytics already work for those devices.
