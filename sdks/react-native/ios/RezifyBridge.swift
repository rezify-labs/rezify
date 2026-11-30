import Foundation
import Rezify

/// The calls of NativeRezify.ts for RezifyModule.mm, which cannot call Swift enums or async.
@objc(RezifyBridge)
public final class RezifyBridge: NSObject {
    public typealias Resolve = (Any?) -> Void
    public typealias Reject = (String, String, [String: Any]) -> Void

    @objc(start:baseUrl:resolve:reject:)
    public static func start(_ appKey: String, baseUrl: String, resolve: @escaping Resolve, reject: @escaping Reject) {
        run(resolve, reject) {
            guard let url = URL(string: baseUrl) else { throw RezifyError.invalidArgument("baseUrl is not a URL") }
            try Rezify.start(appKey: appKey, baseURL: url)
            return nil
        }
    }

    @objc(login:hash:resolve:reject:)
    public static func login(_ externalId: String, hash: String, resolve: @escaping Resolve, reject: @escaping Reject) {
        run(resolve, reject) {
            try Rezify.login(externalId, hash: hash)
            return nil
        }
    }

    @objc(logout:reject:)
    public static func logout(_ resolve: @escaping Resolve, reject: @escaping Reject) {
        run(resolve, reject) {
            try Rezify.logout()
            return nil
        }
    }

    @objc(requestPermission:reject:)
    public static func requestPermission(_ resolve: @escaping Resolve, reject: @escaping Reject) {
        run(resolve, reject) { try await Rezify.requestPermission() }
    }

    @objc(getPreferences:reject:)
    public static func getPreferences(_ resolve: @escaping Resolve, reject: @escaping Reject) {
        run(resolve, reject) {
            let p = try await Rezify.getPreferences()
            var m: [String: Any] = ["preferences": p.preferences.map { ["category": $0.category, "enabled": $0.enabled] as [String: Any] }]
            if let q = p.quietHours {
                m["quietHours"] = ["startMinute": q.startMinute, "endMinute": q.endMinute, "timezone": q.timezone] as [String: Any]
            }
            return m
        }
    }

    @objc(setPreferences:quietHours:clearQuietHours:resolve:reject:)
    public static func setPreferences(_ preferences: [Any], quietHours: [String: Any]?, clearQuietHours: Bool,
                                      resolve: @escaping Resolve, reject: @escaping Reject) {
        run(resolve, reject) {
            let list = preferences.compactMap { $0 as? [String: Any] }.map {
                Preference(category: $0["category"] as? String ?? "", enabled: $0["enabled"] as? Bool ?? false)
            }
            let quiet = quietHours.map {
                // JavaScript numbers arrive as doubles.
                QuietHours(startMinute: ($0["startMinute"] as? NSNumber)?.intValue ?? -1,
                           endMinute: ($0["endMinute"] as? NSNumber)?.intValue ?? -1,
                           timezone: $0["timezone"] as? String ?? "")
            }
            try await Rezify.setPreferences(list, quietHours: quiet, clearQuietHours: clearQuietHours)
            return nil
        }
    }

    @objc(inboxList:pageSize:pageToken:resolve:reject:)
    public static func inboxList(_ view: String, pageSize: Double, pageToken: String,
                                 resolve: @escaping Resolve, reject: @escaping Reject) {
        run(resolve, reject) {
            guard let view = InboxView(rawValue: view) else { throw RezifyError.invalidArgument("unknown view") }
            let p = try await Rezify.inbox.list(view, pageSize: Int(exactly: pageSize) ?? 0, pageToken: pageToken)
            let items = p.items.map {
                ["notificationId": $0.notificationId, "title": $0.title, "body": $0.body, "imageUrl": $0.imageUrl, "data": $0.data,
                 "category": $0.category, "createdAt": $0.createdAt, "read": $0.read, "archived": $0.archived] as [String: Any]
            }
            return ["items": items, "nextPageToken": p.nextPageToken, "unread": p.unread] as [String: Any]
        }
    }

    @objc(inboxUpdate:action:resolve:reject:)
    public static func inboxUpdate(_ ids: [Any], action: String, resolve: @escaping Resolve, reject: @escaping Reject) {
        let all = ids.compactMap { $0 as? String }
        run(resolve, reject) {
            switch action {
            case "read": return try await Rezify.inbox.markRead(all)
            case "unread": return try await Rezify.inbox.markUnread(all)
            case "archive": return try await Rezify.inbox.archive(all)
            case "unarchive": return try await Rezify.inbox.unarchive(all)
            default: throw RezifyError.invalidArgument("unknown action")
            }
        }
    }

    @objc(inboxReadAll:resolve:reject:)
    public static func inboxReadAll(_ before: String, resolve: @escaping Resolve, reject: @escaping Reject) {
        run(resolve, reject) { try await Rezify.inbox.markAllRead(before: before) }
    }

    private static let subs = Subscriptions()

    /// One per module: a reload makes the next one before the last is gone.
    private final class Subscriptions: @unchecked Sendable {
        private let lock = NSLock()
        private var all: [ObjectIdentifier: InboxSubscription] = [:]

        func set(_ id: ObjectIdentifier, _ s: InboxSubscription?) {
            lock.lock()
            let old = all[id]
            all[id] = s
            lock.unlock()
            old?.cancel()
        }
    }

    @objc(inboxListen:change:)
    public static func inboxListen(_ module: AnyObject, change: @escaping ([String: Any]) -> Void) {
        nonisolated(unsafe) let call = change // on the main thread, as the changes are
        subs.set(ObjectIdentifier(module), Rezify.inbox.onChange { c in
            call(["unread": c.unread, "externalId": c.externalId ?? NSNull()])
        })
    }

    @objc(inboxUnlisten:)
    public static func inboxUnlisten(_ module: AnyObject) {
        subs.set(ObjectIdentifier(module), nil)
    }

    private static func run(_ resolve: @escaping Resolve, _ reject: @escaping Reject,
                            _ body: @escaping @MainActor () async throws -> Any?) {
        Task { @MainActor in
            do {
                resolve(try await body())
            } catch let e as RezifyError {
                let message = e.errorDescription ?? ""
                switch e {
                case .notStarted: reject("not_started", message, [:])
                case .notLoggedIn: reject("not_logged_in", message, [:])
                case .userChanged: reject("user_changed", message, [:])
                case .invalidArgument: reject("invalid_argument", message, [:])
                case .server(let status, _, let after):
                    var info: [String: Any] = ["status": status, "retryable": e.isRetryable]
                    if let after { info["retryAfterSeconds"] = after }
                    reject("server", message, info)
                }
            } catch {
                reject("invalid_argument", error.localizedDescription, [:])
            }
        }
    }
}
