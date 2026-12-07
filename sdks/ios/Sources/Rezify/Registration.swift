import Foundation

/// What the app wants the server to know (token, user, app version) and what the server was
/// last told. `sync` closes the gap; callers run one at a time. The state is on disk, so a
/// change made offline or before the app is killed is still delivered.
final class Registration: Sendable {
    private let kv: KeyValue
    private let now: @Sendable () -> Date

    init(_ kv: KeyValue, now: @escaping @Sendable () -> Date = { Date() }) {
        self.kv = kv
        self.now = now
    }

    /// An unchanged install registers again after this long, keeping the device's last_seen_at
    /// current: the server deletes anonymous devices it has not seen for 180 days.
    static let refresh: TimeInterval = 30 * 24 * 60 * 60

    private struct Known: Equatable {
        let token: String
        let externalId: String?
        let appVersion: String
    }

    private enum K {
        static let token = "token", id = "identity.id", hash = "identity.hash", version = "app.version"
        static let installation = "installation.id"
        static let sentToken = "sent.token", sentId = "sent.id", sentVersion = "sent.version", sentAt = "sent.at"
        // The user the server may hold the device for: written before a registration is sent,
        // since its answer can be lost, and kept until the device is freed.
        static let ownerToken = "owner.token", ownerId = "owner.id", ownerHash = "owner.hash"
        static let retired = "token.retired", refused = "identity.refused"
        static let opens = "opens.recent", openQueue = "opens.queue"
    }

    static let maxOpens = 50
    static let maxQueuedOpens = 20

    var isReady: Bool { kv.isReady }
    var token: String? { kv.snapshot()[K.token] }
    var identity: Identity? { Registration.identity(kv.snapshot(), K.id, K.hash) }

    var installationId: String {
        kv.update { m in
            if let id = m[K.installation] { return id }
            let id = UUID().uuidString.lowercased()
            m[K.installation] = id
            return id
        }
    }

    func setToken(_ token: String) {
        guard !token.isEmpty else { return }
        kv.update { $0[K.token] = token }
    }

    func setAppVersion(_ v: String) { kv.update { $0[K.version] = v } }

    /// Log in: a verified registration moves the token to this user.
    func login(_ identity: Identity) {
        kv.update { m in
            m[K.id] = identity.externalId
            m[K.hash] = identity.hash
            m[K.refused] = nil
            // Same user, fresh hash (the secret was rotated): logout must use the new one.
            if m[K.ownerId] == identity.externalId { m[K.ownerHash] = identity.hash }
        }
    }

    /// Log out. The server leaves a user's active device alone on an anonymous registration,
    /// so `sync` first deactivates the device as the user the server may hold it for, then registers
    /// it anonymously: the next user of the phone does not get the previous user's pushes.
    func logout() {
        kv.update { m in
            m[K.id] = nil
            m[K.hash] = nil
        }
    }

    /// The server still gives this device's token to a user who logged out (it refused the
    /// deactivation), and APNs may hand the same token back after unregistering, so the app
    /// must stay unregistered from APNs until a user logs in, and that login is accepted.
    var isHeld: Bool { Registration.held(kv.snapshot()) }

    /// Whether `sync` has anything to send.
    var isPending: Bool {
        let m = kv.snapshot()
        return m[K.token] != nil && !Registration.held(m) && (Registration.desired(m) != Registration.known(m) || stale(m))
    }

    /// Sent long enough ago (or at a time never recorded) to register again. A clock set back
    /// also refreshes, rather than waiting years.
    private func stale(_ m: [String: String]) -> Bool {
        guard let at = m[K.sentAt].flatMap(TimeInterval.init) else { return true }
        let age = now().timeIntervalSince1970 - at
        return age > Registration.refresh || age < 0
    }

    /// Sends what is pending. Throws a retryable error when it should run again later; a
    /// permanent failure (a wrong hash, say) is dropped so it does not loop.
    func sync(_ client: Client) async throws {
        guard kv.isReady else { return }
        let m = kv.snapshot() // one snapshot: a login or logout during the calls is the next sync's
        guard let want = Registration.desired(m), !Registration.held(m) else { return }
        if want == Registration.known(m), !stale(m) { return }
        let id = Registration.identity(m, K.id, K.hash)
        if let owner = Registration.identity(m, K.ownerId, K.ownerHash), let token = m[K.ownerToken], owner.externalId != id?.externalId {
            // Before the next user too: their registration may be refused. What was sent is
            // forgotten first: the answer can be lost after the server acted on the call.
            kv.update { Registration.forgetSent(&$0) }
            let freed = try await Registration.droppingPermanent { try await client.deactivateDevice(owner, token: token) }
            kv.update { m in
                Registration.forgetOwner(&m)
                // Refused for good (a hash past its rotation grace): an anonymous registration
                // would not free the device, so its token is retired.
                if !freed {
                    m[K.retired] = token
                    if m[K.id] == nil, m[K.token] == token { m[K.token] = nil }
                }
            }
            if !freed { return try await sync(client) } // another token or user goes on; a held one stops
        }
        let before: String? = id.flatMap { id in
            kv.update { m in
                let before = m[K.ownerToken] // this user's: another's was freed above
                Registration.forgetSent(&m)
                m[K.ownerToken] = want.token
                m[K.ownerId] = id.externalId
                m[K.ownerHash] = m[K.id] == id.externalId ? m[K.hash] : id.hash
                return before
            }
        }
        let sent = try await Registration.droppingPermanent {
            try await client.registerDevice(id, token: want.token, appVersion: want.appVersion, installationId: installationId)
        }
        let sentAt = String(now().timeIntervalSince1970)
        kv.update { m in
            guard sent else {
                guard let id else { return }
                m[K.refused] = Registration.mark(id)
                // Nothing changed on the server: this user owns only what they did before.
                if let before { m[K.ownerToken] = before } else { Registration.forgetOwner(&m) }
                return
            }
            m[K.sentToken] = want.token
            m[K.sentVersion] = want.appVersion
            m[K.sentId] = id?.externalId
            m[K.sentAt] = sentAt
            if id != nil, m[K.retired] == want.token { m[K.retired] = nil } // moved to this user
        }
    }

    /// Queues an open once per notification; false when it was already reported or queued.
    @discardableResult
    func queueOpen(_ notificationId: String) -> Bool {
        kv.update { m in
            let nid = notificationId.lowercased()
            let seen = Registration.list(m[K.opens])
            if seen.contains(nid) { return false }
            m[K.opens] = (seen.suffix(Registration.maxOpens - 1) + [nid]).joined(separator: ",")
            let queue = Registration.list(m[K.openQueue])
            m[K.openQueue] = (queue.suffix(Registration.maxQueuedOpens - 1) + [nid]).joined(separator: ",")
            return true
        }
    }

    var hasQueuedOpens: Bool { kv.snapshot()[K.openQueue] != nil }

    /// Reports the queued opens. Waits for a token; a permanent refusal drops the open.
    func flushOpens(_ client: Client) async throws {
        guard kv.isReady else { return }
        while true {
            let m = kv.snapshot()
            guard let nid = Registration.list(m[K.openQueue]).first, let token = m[K.token] else { return }
            _ = try await Registration.droppingPermanent { try await client.reportOpened(token: token, notificationId: nid) }
            kv.update { m in
                let rest = Registration.list(m[K.openQueue]).filter { $0 != nid }
                m[K.openQueue] = rest.isEmpty ? nil : rest.joined(separator: ",")
            }
        }
    }

    /// The rezify_nid of a push, when it is a well-formed id.
    static func notificationId(_ userInfo: [AnyHashable: Any]) -> String? {
        guard let s = userInfo["rezify_nid"] as? String, s.utf8.count == 36, UUID(uuidString: s) != nil else { return nil }
        return s
    }

    private static func droppingPermanent(_ body: () async throws -> Void) async throws -> Bool {
        do {
            try await body()
            return true
        } catch let e as RezifyError where !e.isRetryable {
            return false
        }
    }

    private static func held(_ m: [String: String]) -> Bool {
        guard let retired = m[K.retired], m[K.token] == nil || m[K.token] == retired else { return false }
        guard let id = identity(m, K.id, K.hash) else { return true }
        return m[K.refused] == mark(id)
    }

    private static func mark(_ i: Identity) -> String { "\(i.externalId)\n\(i.hash)" }

    private static func desired(_ m: [String: String]) -> Known? {
        m[K.token].map { Known(token: $0, externalId: m[K.id], appVersion: m[K.version] ?? "") }
    }

    private static func known(_ m: [String: String]) -> Known? {
        m[K.sentToken].map { Known(token: $0, externalId: m[K.sentId], appVersion: m[K.sentVersion] ?? "") }
    }

    private static func identity(_ m: [String: String], _ id: String, _ hash: String) -> Identity? {
        guard let i = m[id], let h = m[hash] else { return nil }
        return try? Identity(externalId: i, hash: h)
    }

    private static func forgetSent(_ m: inout [String: String]) {
        for k in [K.sentToken, K.sentId, K.sentVersion, K.sentAt] { m[k] = nil }
    }

    private static func forgetOwner(_ m: inout [String: String]) {
        for k in [K.ownerToken, K.ownerId, K.ownerHash] { m[k] = nil }
    }

    private static func list(_ s: String?) -> [String] { s?.split(separator: ",").map(String.init) ?? [] }
}
