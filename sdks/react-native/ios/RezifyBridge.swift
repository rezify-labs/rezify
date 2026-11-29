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
