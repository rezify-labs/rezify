import Flutter
import Foundation
import Rezify
import UIKit

/// Hands the Dart calls to the iOS SDK, which does the work.
public final class RezifyFlutterPlugin: NSObject, FlutterPlugin, FlutterStreamHandler {
    private var inboxSub: InboxSubscription?

    public static func register(with registrar: FlutterPluginRegistrar) {
        let channel = FlutterMethodChannel(name: "io.github.rezifylabs/rezify", binaryMessenger: registrar.messenger())
        let plugin = RezifyFlutterPlugin()
        registrar.addMethodCallDelegate(plugin, channel: channel)
        FlutterEventChannel(name: "io.github.rezifylabs/rezify/inbox", binaryMessenger: registrar.messenger()).setStreamHandler(plugin)
        registrar.addApplicationDelegate(plugin) // for the device token
        // On the main thread. With scenes this is after didFinishLaunching, too late for the tap
        // that launched the app, so the README asks for prepare() in the AppDelegate.
        MainActor.assumeIsolated { Rezify.prepare() }
    }

    public func application(_ application: UIApplication, didRegisterForRemoteNotificationsWithDeviceToken deviceToken: Data) {
        Rezify.setDeviceToken(deviceToken)
    }

    public func onListen(withArguments arguments: Any?, eventSink events: @escaping FlutterEventSink) -> FlutterError? {
        // Flutter calls it on the main thread, where the changes arrive too.
        nonisolated(unsafe) let sink = events
        inboxSub = Rezify.inbox.onChange { c in
            sink(["unread": c.unread, "externalId": c.externalId ?? NSNull()] as [String: Any])
        }
        return nil
    }

    public func onCancel(withArguments arguments: Any?) -> FlutterError? {
        inboxSub?.cancel()
        inboxSub = nil
        return nil
    }

    public func detachFromEngine(for registrar: FlutterPluginRegistrar) {
        inboxSub?.cancel()
        inboxSub = nil
    }

    public func handle(_ call: FlutterMethodCall, result: @escaping FlutterResult) {
        let a = call.arguments as? [String: Any] ?? [:]
        let method = call.method
        Task { @MainActor in
            do {
                result(try await RezifyFlutterPlugin.run(method, a))
            } catch let e as RezifyError {
                result(RezifyFlutterPlugin.flutterError(e))
            } catch {
                result(FlutterError(code: "invalid_argument", message: error.localizedDescription, details: nil))
            }
        }
    }

    @MainActor
    private static func run(_ method: String, _ a: [String: Any]) async throws -> Any? {
        switch method {
        case "start":
            guard let url = URL(string: a["baseUrl"] as? String ?? "") else {
                throw RezifyError.invalidArgument("baseUrl is not a URL")
            }
            try Rezify.start(appKey: a["appKey"] as? String ?? "", baseURL: url)
        case "login":
            try Rezify.login(a["externalId"] as? String ?? "", hash: a["hash"] as? String ?? "")
        case "logout":
            try Rezify.logout()
        case "requestPermission":
            return try await Rezify.requestPermission()
        case "getPreferences":
            let p = try await Rezify.getPreferences()
            var m: [String: Any] = ["preferences": p.preferences.map { ["category": $0.category, "enabled": $0.enabled] as [String: Any] }]
            if let q = p.quietHours {
                m["quietHours"] = ["startMinute": q.startMinute, "endMinute": q.endMinute, "timezone": q.timezone] as [String: Any]
            }
            return m
        case "setPreferences":
            let list = (a["preferences"] as? [[String: Any]] ?? []).map {
                Preference(category: $0["category"] as? String ?? "", enabled: $0["enabled"] as? Bool ?? false)
            }
            let quiet = (a["quietHours"] as? [String: Any]).map {
                QuietHours(startMinute: $0["startMinute"] as? Int ?? -1, endMinute: $0["endMinute"] as? Int ?? -1,
                           timezone: $0["timezone"] as? String ?? "")
            }
            try await Rezify.setPreferences(list, quietHours: quiet, clearQuietHours: a["clearQuietHours"] as? Bool ?? false)
        case "inboxList":
            guard let view = InboxView(rawValue: a["view"] as? String ?? "") else { throw RezifyError.invalidArgument("unknown view") }
            let p = try await Rezify.inbox.list(view, pageSize: a["pageSize"] as? Int ?? 20, pageToken: a["pageToken"] as? String ?? "")
            let items = p.items.map {
                ["notificationId": $0.notificationId, "title": $0.title, "body": $0.body, "imageUrl": $0.imageUrl, "data": $0.data,
                 "category": $0.category, "createdAt": $0.createdAt, "read": $0.read, "archived": $0.archived] as [String: Any]
            }
            return ["items": items, "nextPageToken": p.nextPageToken, "unread": p.unread] as [String: Any]
        case "inboxUpdate":
            let ids = a["ids"] as? [String] ?? []
            switch a["action"] as? String {
            case "read": return try await Rezify.inbox.markRead(ids)
            case "unread": return try await Rezify.inbox.markUnread(ids)
            case "archive": return try await Rezify.inbox.archive(ids)
            case "unarchive": return try await Rezify.inbox.unarchive(ids)
            default: throw RezifyError.invalidArgument("unknown action")
            }
        case "inboxReadAll":
            return try await Rezify.inbox.markAllRead(before: a["before"] as? String ?? "")
        case "batteryGuidance": // Android only
            return nil
        case "openBatterySettings":
            return false
        default:
            return FlutterMethodNotImplemented
        }
        return nil
    }

    private static func flutterError(_ e: RezifyError) -> FlutterError {
        let message = e.errorDescription
        switch e {
        case .notStarted: return FlutterError(code: "not_started", message: message, details: nil)
        case .notLoggedIn: return FlutterError(code: "not_logged_in", message: message, details: nil)
        case .userChanged: return FlutterError(code: "user_changed", message: message, details: nil)
        case .invalidArgument: return FlutterError(code: "invalid_argument", message: message, details: nil)
        case .server(let status, _, let after):
            var d: [String: Any] = ["status": status, "retryable": e.isRetryable]
            if let after { d["retryAfterSeconds"] = after }
            return FlutterError(code: "server", message: message, details: d)
        }
    }
}
