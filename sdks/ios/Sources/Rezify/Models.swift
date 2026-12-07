import Foundation

/// A logged-in user: the external id and the hash the app's backend computed for it.
struct Identity: Equatable, Sendable, CustomStringConvertible, CustomDebugStringConvertible, CustomReflectable {
    let externalId: String
    let hash: String

    init(externalId: String, hash: String) throws {
        guard !externalId.isEmpty, externalId.utf16.count <= 255, Identity.headerSafe(externalId) else {
            throw RezifyError.invalidArgument("externalId must be 1 to 255 printable characters")
        }
        guard !hash.isEmpty, Identity.headerSafe(hash) else {
            throw RezifyError.invalidArgument("hash is required")
        }
        self.externalId = externalId
        self.hash = hash
    }

    // Both travel in HTTP headers, which cannot carry control characters.
    private static func headerSafe(_ s: String) -> Bool {
        s.unicodeScalars.allSatisfy { $0.value >= 0x20 && $0.value != 0x7F }
    }

    // The hash proves the identity; keep it out of logs and crash reports.
    var description: String { "Identity(externalId: \(externalId))" }
    var debugDescription: String { description }
    var customMirror: Mirror { Mirror(self, children: ["externalId": externalId]) }
}

/// One opt-out or opt-in for a workflow category on the push channel.
public struct Preference: Equatable, Sendable {
    public let category: String
    public let enabled: Bool

    public init(category: String, enabled: Bool) {
        self.category = category
        self.enabled = enabled
    }
}

/// Bulk notifications wait outside this window. Minutes after midnight, 0 to 1439; start and
/// end must differ. `timezone` is an IANA name such as "Asia/Dhaka"; empty keeps the user's.
public struct QuietHours: Equatable, Sendable {
    public let startMinute: Int
    public let endMinute: Int
    public let timezone: String

    public init(startMinute: Int, endMinute: Int, timezone: String = "") {
        self.startMinute = startMinute
        self.endMinute = endMinute
        self.timezone = timezone
    }

    var isValid: Bool {
        (0...1439).contains(startMinute) && (0...1439).contains(endMinute) && startMinute != endMinute
    }
}

public struct Preferences: Equatable, Sendable {
    public let preferences: [Preference]
    public let quietHours: QuietHours?
}

public enum RezifyError: Error, Equatable, Sendable, LocalizedError {
    /// `Rezify.start` has not been called.
    case notStarted
    /// The call needs `Rezify.login` first.
    case notLoggedIn
    /// The user changed before the answer came: it was for the one before.
    case userChanged
    case invalidArgument(String)
    /// A failed call. `status` is the HTTP status, 0 when the server was not reached.
    case server(status: Int, message: String, retryAfterSeconds: Int?)

    /// Worth retrying later: no network, a server error or a rate limit.
    public var isRetryable: Bool {
        guard case .server(let status, _, _) = self else { return false }
        return status == 0 || status == 429 || status >= 500
    }

    var retryAfter: Int? {
        guard case .server(_, _, let s) = self else { return nil }
        return s
    }

    public var errorDescription: String? {
        switch self {
        case .notStarted: return "call Rezify.start first"
        case .notLoggedIn: return "call Rezify.login first"
        case .userChanged: return "the user changed"
        case .invalidArgument(let m): return m
        case .server(_, let m, _): return m
        }
    }
}
