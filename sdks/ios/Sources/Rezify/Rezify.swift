import Foundation

/// The Rezify iOS SDK. Call `start` once in `didFinishLaunching`, `login` when the user signs
/// in (with the hash from your backend), and `logout` when they sign out.
public enum Rezify {
    struct State: Sendable {
        let appKey: String
        let baseURL: URL
        let client: Client
        let registration: Registration
        let engine: Engine
    }

    private static let box = Box()

    private final class Box: @unchecked Sendable {
        private let lock = NSLock()
        private var state: State?
        private var early = Early()

        /// What arrived before `start`: a cross-platform app calls it late, from Dart or JS.
        struct Early {
            var token: String?
            var opens: [String] = []
        }

        func get() -> State? { locked { state } }

        func set(_ s: State?) -> Early {
            locked {
                state = s
                defer { early = Early() }
                return early
            }
        }

        /// The state, or nil after `body` has recorded the value for `start`.
        func getOr(_ body: (inout Early) -> Void) -> State? {
            locked {
                if state == nil { body(&early) }
                return state
            }
        }

        private func locked<T>(_ body: () -> T) -> T {
            lock.lock()
            defer { lock.unlock() }
            return body()
        }
    }

    /// Set by the app's lifecycle.
    static let visible = Visible(false)

    /// The signed-in user's in-app inbox.
    public static let inbox = Inbox(session: {
        guard let s = box.get(), let id = s.registration.identity else { return nil }
        return Inbox.Session(client: s.client, identity: id)
    }, visible: visible)

    static func current() throws -> State {
        guard let s = box.get() else { throw RezifyError.notStarted }
        return s
    }

    static var isStarted: Bool { box.get() != nil }

    static func install(_ s: State) {
        let early = box.set(s)
        if let t = early.token { s.registration.setToken(t) }
        early.opens.forEach { s.registration.queueOpen($0) }
        inbox.userChanged()
    }

    /// Tests only.
    static func reset() { _ = box.set(nil); inbox.userChanged() }

    /// Ties this device to `externalId`. `hash` is hex(HMAC-SHA256(secret, externalId)) from
    /// your backend. Saved at once and sent in the background.
    public static func login(_ externalId: String, hash: String) throws {
        let s = try current()
        s.registration.login(try Identity(externalId: externalId, hash: hash))
        inbox.userChanged(login: true)
        resumeRemoteNotifications() // after a held logout
        syncInBackground(s)
    }

    /// The device stops receiving this user's pushes and stays reachable anonymously. Saved at
    /// once and sent in the background.
    public static func logout() throws {
        let s = try current()
        s.registration.logout()
        inbox.userChanged()
        syncInBackground(s)
    }

    /// Pass the token from `didRegisterForRemoteNotificationsWithDeviceToken`.
    public static func setDeviceToken(_ deviceToken: Data) {
        guard !deviceToken.isEmpty else { return }
        let hex = deviceToken.map { String(format: "%02x", $0) }.joined()
        guard let s = box.getOr({ $0.token = hex }) else { return }
        s.registration.setToken(hex)
        syncInBackground(s)
    }

    /// Reports the open of a tapped notification, once per notification. For apps that route
    /// taps themselves: pass `response.notification.request.content.userInfo`. False when the
    /// notification is not from Rezify.
    @discardableResult
    public static func handleOpen(_ userInfo: [AnyHashable: Any]) -> Bool {
        guard let nid = Registration.notificationId(userInfo) else { return false }
        guard let s = box.getOr({ if $0.opens.count < Registration.maxQueuedOpens { $0.opens.append(nid) } }) else { return true }
        if s.registration.queueOpen(nid) { syncInBackground(s) }
        return true
    }

    /// The logged-in user's preferences.
    public static func getPreferences() async throws -> Preferences {
        let s = try current()
        guard let id = s.registration.identity else { throw RezifyError.notLoggedIn }
        return try await s.client.getPreferences(id)
    }

    /// Sets opt-outs and quiet hours for the logged-in user.
    public static func setPreferences(_ preferences: [Preference], quietHours: QuietHours? = nil,
                                      clearQuietHours: Bool = false) async throws {
        let s = try current()
        guard let id = s.registration.identity else { throw RezifyError.notLoggedIn }
        try await s.client.setPreferences(id, preferences, quietHours: quietHours, clearQuietHours: clearQuietHours)
    }

    /// The state file: one per app key, which names one environment of one server. The base
    /// URL is left out, so that moving the server keeps the user and a pending logout.
    static func stateURL(in directory: URL, appKey: String) -> URL {
        var h: UInt64 = 0xcbf2_9ce4_8422_2325 // FNV-1a: a stable name, nothing secret
        for b in appKey.utf8 { h = (h ^ UInt64(b)) &* 0x100_0000_01b3 }
        return directory.appendingPathComponent("Rezify/state-\(String(h, radix: 16)).json")
    }

    /// Whether `start` already ran with these settings; throws when it ran with others.
    static func alreadyStarted(appKey: String, baseURL: URL) throws -> Bool {
        guard let s = try? current() else { return false }
        guard s.appKey == appKey, s.baseURL == baseURL else {
            throw RezifyError.invalidArgument("Rezify is already started with other settings")
        }
        return true
    }

    #if !(os(iOS) || REZIFY_UIKIT_STUBS)
    static func syncInBackground(_ s: State) { Task { await s.engine.sync() } }
    static func resumeRemoteNotifications() {}
    #endif
}
