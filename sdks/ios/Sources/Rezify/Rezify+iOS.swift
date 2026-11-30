#if os(iOS) || REZIFY_UIKIT_STUBS
import Foundation
import UIKit
import UserNotifications

extension Rezify {
    /// `appKey` is the environment's public key (pk_live_... or pk_test_...); `baseURL` is
    /// your Rezify server. Registers for remote notifications (this shows no prompt).
    ///
    /// `handlesNotifications` reports taps and shows banners in the foreground by placing the
    /// SDK in front of the app's `UNUserNotificationCenterDelegate`, which still gets every
    /// call. Pass false to keep your own delegate alone and call `handleOpen` from it.
    @MainActor
    public static func start(appKey: String, baseURL: URL, handlesNotifications: Bool = true) throws {
        if try alreadyStarted(appKey: appKey, baseURL: baseURL) { return }
        let client = try Client(baseURL: baseURL, appKey: appKey, transport: URLSessionTransport())
        let dir = try FileManager.default.url(for: .applicationSupportDirectory, in: .userDomainMask, appropriateFor: nil, create: true)
        let registration = Registration(FileStore(url: stateURL(in: dir, appKey: appKey)))
        registration.setAppVersion(Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "")
        let engine = Engine(registration: registration, client: client, onHeld: {
            Task { @MainActor in
                // A login may have come in since.
                if registration.isReady, registration.isHeld { UIApplication.shared.unregisterForRemoteNotifications() }
            }
        })
        let state = State(appKey: appKey, baseURL: baseURL, client: client, registration: registration, engine: engine)
        install(state)
        if handlesNotifications { prepare() }
        Lifecycle.observe()
        registerIfAllowed(state)
        syncInBackground(state)
    }

    /// Catches a tap that launches the app when `start` runs later than `didFinishLaunching`
    /// (Flutter and React Native). Call it there; `start` then reports what was caught.
    @MainActor
    public static func prepare() { NotificationDelegate.shared.install() }

    /// Asks for permission to show alerts, play sounds and badge the icon. Call it from a
    /// screen that explains why: iOS asks only once.
    @MainActor
    public static func requestPermission(_ options: UNAuthorizationOptions = [.alert, .sound, .badge]) async throws -> Bool {
        let state = try current()
        let granted = try await UNUserNotificationCenter.current().requestAuthorization(options: options)
        registerIfAllowed(state)
        return granted
    }

    /// Opens the app's page in Settings, for a user who refused the permission before.
    @MainActor
    public static func openSettings() {
        guard let url = URL(string: UIApplication.openSettingsURLString) else { return }
        UIApplication.shared.open(url)
    }

    @MainActor
    private static func registerIfAllowed(_ s: State) {
        // While the file is locked the state is unknown, so the next foreground registers.
        guard s.registration.isReady, !s.registration.isHeld else { return }
        UIApplication.shared.registerForRemoteNotifications()
    }

    static func resumeRemoteNotifications() {
        Task { @MainActor in
            if let s = try? current() { registerIfAllowed(s) }
        }
    }

    /// Asks iOS for time to finish, so a logout right before the app closes is still sent.
    static func syncInBackground(_ s: State) {
        Task { @MainActor in
            let time = BackgroundTime()
            await s.engine.sync()
            time.end()
        }
    }

    @MainActor
    private final class BackgroundTime {
        private var id = UIBackgroundTaskIdentifier.invalid

        init() {
            id = UIApplication.shared.beginBackgroundTask(withName: "rezify.sync") { [weak self] in
                // UIKit calls this on the main thread, shortly before it suspends the app.
                MainActor.assumeIsolated { self?.end() }
            }
        }

        func end() {
            guard id != .invalid else { return }
            UIApplication.shared.endBackgroundTask(id)
            id = .invalid
        }
    }

    /// Each foreground and unlock sends what is pending and renews the token.
    @MainActor
    private enum Lifecycle {
        private static var observing = false

        static func observe() {
            if observing { return }
            observing = true
            visible.value = UIApplication.shared.applicationState != .background
            for (name, on) in [(UIApplication.willEnterForegroundNotification, true), (UIApplication.didEnterBackgroundNotification, false)] {
                _ = NotificationCenter.default.addObserver(forName: name, object: nil, queue: .main) { _ in visible.value = on }
            }
            for name in [UIApplication.willEnterForegroundNotification, UIApplication.protectedDataDidBecomeAvailableNotification] {
                _ = NotificationCenter.default.addObserver(forName: name, object: nil, queue: .main) { _ in
                    Task { @MainActor in
                        guard let s = try? current() else { return }
                        inbox.userChanged() // readable only now, after a restart
                        registerIfAllowed(s)
                        syncInBackground(s)
                    }
                }
            }
        }
    }
}

/// In front of the app's delegate: reports Rezify opens, then hands the call on.
final class NotificationDelegate: NSObject, UNUserNotificationCenterDelegate {
    @MainActor static let shared = NotificationDelegate()
    private weak var next: UNUserNotificationCenterDelegate?
    @MainActor private var installed = false

    /// Once: a push SDK that later put itself in front forwards to us, and taking the front
    /// again would make the two call each other forever.
    @MainActor func install() {
        if installed { return }
        installed = true
        let center = UNUserNotificationCenter.current()
        next = center.delegate
        center.delegate = self
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse,
                                withCompletionHandler done: @escaping () -> Void) {
        let info = response.notification.request.content.userInfo
        guard Registration.notificationId(info) != nil else {
            if next?.userNotificationCenter?(center, didReceive: response, withCompletionHandler: done) == nil { done() }
            return
        }
        if response.actionIdentifier != UNNotificationDismissActionIdentifier { Rezify.handleOpen(info) }
        // Answered here: a delegate such as Flutter's takes the call but may never answer it.
        _ = next?.userNotificationCenter?(center, didReceive: response, withCompletionHandler: {})
        done()
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification,
                                withCompletionHandler done: @escaping (UNNotificationPresentationOptions) -> Void) {
        guard Registration.notificationId(notification.request.content.userInfo) != nil else {
            if next?.userNotificationCenter?(center, willPresent: notification, withCompletionHandler: done) == nil { done([]) }
            return
        }
        _ = next?.userNotificationCenter?(center, willPresent: notification, withCompletionHandler: { (_: UNNotificationPresentationOptions) in })
        done([.banner, .list, .sound, .badge])
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter, openSettingsFor notification: UNNotification?) {
        next?.userNotificationCenter?(center, openSettingsFor: notification)
    }
}
#endif
