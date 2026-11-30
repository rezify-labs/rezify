import Foundation

/// One notification in a user's inbox. Titles and bodies are plain text.
public struct InboxItem: Equatable, Sendable, Identifiable {
    public let notificationId: String
    public let title: String
    public let body: String
    /// "" when there is none.
    public let imageUrl: String
    /// The notification's data, as the push carried it.
    public let data: [String: String]
    /// The workflow's category; "" for a notification sent without one.
    public let category: String
    /// When the notification was accepted, as RFC 3339 in UTC.
    public let createdAt: String
    public let read: Bool
    public let archived: Bool

    public var id: String { notificationId }
    public var createdDate: Date { InboxItem.parseTime(createdAt) }

    /// RFC 3339 in UTC with any fraction, which ISO8601DateFormatter does not read; 1970 for
    /// what is not a time.
    static func parseTime(_ s: String) -> Date {
        guard s.hasSuffix("Z") else { return Date(timeIntervalSince1970: 0) }
        let parts = s.dropLast().split(separator: ".", maxSplits: 1, omittingEmptySubsequences: false)
        guard let whole = ISO8601DateFormatter().date(from: parts[0] + "Z") else { return Date(timeIntervalSince1970: 0) }
        let fraction = parts.count > 1 ? Double("0." + parts[1]) ?? 0 : 0
        return whole.addingTimeInterval(fraction)
    }
}

/// `inbox`: not archived. `unread`: not archived and not read.
public enum InboxView: String, Sendable, CaseIterable { case inbox, unread, archived }

public struct InboxPage: Equatable, Sendable {
    public let items: [InboxItem]
    /// "" on the last page.
    public let nextPageToken: String
    /// 0 to 99, then 100, meaning "99+".
    public let unread: Int
}

/// The inbox or its user changed: read the first page again to show it.
public struct InboxChange: Equatable, Sendable {
    /// 0 to 99, then 100, meaning "99+".
    public let unread: Int
    /// nil when nobody is signed in; when it changes, drop the items of the user before.
    public let externalId: String?
}

enum InboxAction: String, CaseIterable { case read, unread, archive, unarchive }

/// Keep it while listening; `cancel`, or letting it go, stops.
public final class InboxSubscription: Sendable {
    private let stop: @Sendable () -> Void
    init(_ stop: @escaping @Sendable () -> Void) { self.stop = stop }
    public func cancel() { stop() }
    deinit { stop() }
}

/// Time, replaced in tests.
protocol InboxClock: Sendable {
    func now() -> Double
    /// Throws when cancelled.
    func sleep(_ seconds: Double) async throws
    func random() -> Double
}

struct SystemClock: InboxClock {
    func now() -> Double { Double(DispatchTime.now().uptimeNanoseconds) / 1_000_000_000 }
    func sleep(_ seconds: Double) async throws { try await Task.sleep(nanoseconds: UInt64(max(0, seconds) * 1_000_000_000)) }
    func random() -> Double { Double.random(in: 0..<1) }
}

/// The signed-in user's in-app inbox. The calls are on the main actor, so that no login or
/// logout there can come between the check of the user and the answer. Every call needs `Rezify.login` first.
///
///     let page = try await Rezify.inbox.list()
///     subscription = Rezify.inbox.onChange { badge = $0.unread }   // live until cancelled
public final class Inbox: @unchecked Sendable {
    /// Who is signed in, and where.
    struct Session: Sendable {
        let client: Client
        let identity: Identity

        func sameUser(_ o: Session?) -> Bool { o.map { $0.client.appKey == client.appKey && $0.identity.externalId == identity.externalId } ?? false }
        func same(_ o: Session?) -> Bool { sameUser(o) && o!.identity.hash == identity.hash && o!.client.base == client.base }
    }

    /// How the live connection behaves, in seconds.
    enum Timing {
        /// After the server ends a stream: spread, so phones do not return together.
        static let reconnect = 5.0
        static let backoff = 1.0
        static let maxBackoff = 60.0
        /// A connection that lasted less counts as a failure, however it ended.
        static let stable = 30.0
        /// A stream may drop an event; the count is read again this often.
        static let poll = 300.0
    }

    private static let maxIds = 50

    private let session: @Sendable () -> Session?
    private let visible: Visible
    private let clock: InboxClock
    private let deliver: @Sendable (@escaping @Sendable () -> Void) -> Void
    private let lock = NSRecursiveLock()
    private var listeners: [(id: Int, call: @Sendable (InboxChange) -> Void)] = []
    private var nextId = 0
    private var current: Session?
    private var last = 0
    private var live: Task<Void, Never>?
    private var gate: Gate?

    init(session: @escaping @Sendable () -> Session?, visible: Visible, clock: InboxClock = SystemClock(),
         deliver: @escaping @Sendable (@escaping @Sendable () -> Void) -> Void = { f in DispatchQueue.main.async { f() } }) {
        self.session = session
        self.visible = visible
        self.clock = clock
        self.deliver = deliver
    }

    /// A page of the inbox, newest first. `pageSize` is 1 to 50.
    @MainActor
    public func list(_ view: InboxView = .inbox, pageSize: Int = 20, pageToken: String = "") async throws -> InboxPage {
        guard (1...Inbox.maxIds).contains(pageSize) else { throw RezifyError.invalidArgument("pageSize must be 1 to 50") }
        return try await asUser(signedIn()) { try await $0.client.listInbox($0.identity, view, pageSize: pageSize, pageToken: pageToken) }
    }

    /// The unread count: 0 to 99, then 100, meaning "99+".
    @MainActor
    public func unread() async throws -> Int { try await list(pageSize: 1).unread }

    /// These return the unread count after the change.
    @discardableResult
    @MainActor
    public func markRead(_ ids: String...) async throws -> Int { try await update(ids, .read) }
    @discardableResult
    @MainActor
    public func markUnread(_ ids: String...) async throws -> Int { try await update(ids, .unread) }
    /// Archiving also marks read.
    @discardableResult
    @MainActor
    public func archive(_ ids: String...) async throws -> Int { try await update(ids, .archive) }
    @discardableResult
    @MainActor
    public func unarchive(_ ids: String...) async throws -> Int { try await update(ids, .unarchive) }

    @discardableResult
    @MainActor
    public func markRead(_ ids: [String]) async throws -> Int { try await update(ids, .read) }
    @discardableResult
    @MainActor
    public func markUnread(_ ids: [String]) async throws -> Int { try await update(ids, .unread) }
    @discardableResult
    @MainActor
    public func archive(_ ids: [String]) async throws -> Int { try await update(ids, .archive) }
    @discardableResult
    @MainActor
    public func unarchive(_ ids: [String]) async throws -> Int { try await update(ids, .unarchive) }

    /// Marks everything up to `newest` read: the newest item the user has seen, so a
    /// notification that arrives meanwhile stays unread.
    @discardableResult
    @MainActor
    public func markAllRead(_ newest: InboxItem) async throws -> Int { try await markAllRead(before: newest.createdAt) }

    /// `before` is the `createdAt` of the newest item the user has seen.
    @discardableResult
    @MainActor
    public func markAllRead(before: String) async throws -> Int {
        try await changed { try await $0.client.markAllInboxRead($0.identity, before: before) }
    }

    /// Calls `listener` first with what is known, then whenever the inbox or the user changes
    /// (also from the user's other devices). Uses one connection while the app is in the
    /// foreground and a user is signed in.
    public func onChange(_ listener: @escaping @MainActor @Sendable (InboxChange) -> Void) -> InboxSubscription {
        observe { c in MainActor.assumeIsolated { listener(c) } } // deliver is the main queue
    }

    func observe(_ listener: @escaping @Sendable (InboxChange) -> Void) -> InboxSubscription {
        userChanged()
        let id: Int = locked {
            nextId += 1
            listeners.append((nextId, listener))
            if listeners.count == 1 { restart() }
            tell([nextId], last, current)
            return nextId
        }
        return InboxSubscription { [weak self] in
            self?.locked {
                guard let self, let at = self.listeners.firstIndex(where: { $0.id == id }) else { return }
                self.listeners.remove(at: at)
                if self.listeners.isEmpty { self.halt() }
            }
        }
    }

    /// After start, login and logout; a login also wakes a refused connection.
    func userChanged(login: Bool = false) {
        locked {
            let s = session(), before = current
            if s == nil && before == nil { return }
            if let s, s.same(before) {
                if login { gate?.open() }
                return
            }
            current = s
            if !listeners.isEmpty { restart() }
            if s == nil || !s!.sameUser(before) {
                last = 0
                tell(listeners.map(\.id), 0, s)
            }
        }
    }

    private func restart() {
        halt()
        guard let s = current else { return }
        let g = Gate()
        gate = g
        let connection = InboxConnection(session: s, visible: visible, clock: clock, gate: g,
                                         onCount: { [weak self] in self?.emit(s, $0) },
                                         refresh: { [weak self] in await self?.refresh(s) })
        live = Task { await connection.run() }
    }

    private func halt() {
        live?.cancel()
        live = nil
        gate = nil
    }

    @MainActor
    private func update(_ ids: [String], _ action: InboxAction) async throws -> Int {
        var seen = Set<String>()
        let all = ids.filter { seen.insert($0).inserted }
        guard !all.isEmpty else { throw RezifyError.invalidArgument("no notification ids") }
        return try await changed { [self] s in
            var unread = 0
            for at in stride(from: 0, to: all.count, by: Inbox.maxIds) {
                guard isCurrent(s) else { throw RezifyError.userChanged }
                unread = try await s.client.updateInbox(s.identity, Array(all[at..<min(at + Inbox.maxIds, all.count)]), action)
            }
            return unread
        }
    }

    /// A call that answers with the new count.
    @MainActor
    private func changed(_ call: (Session) async throws -> Int) async throws -> Int {
        let s = try signedIn()
        let unread = try await asUser(s, call)
        emit(s, unread)
        return unread
    }

    private func signedIn() throws -> Session {
        guard let s = session() else {
            throw Rezify.isStarted ? RezifyError.notLoggedIn : RezifyError.notStarted
        }
        return s
    }

    /// Runs a call as `s`; its answer is dropped if the user changes meanwhile.
    @MainActor
    private func asUser<T>(_ s: Session, _ call: (Session) async throws -> T) async throws -> T {
        let out = try await call(s)
        guard isCurrent(s) else { throw RezifyError.userChanged }
        return out
    }

    private func isCurrent(_ s: Session) -> Bool { s.sameUser(session()) }

    private func emit(_ s: Session, _ unread: Int) {
        locked {
            guard isCurrent(s), s.sameUser(current) else { return }
            last = unread
            tell(listeners.map(\.id), unread, s)
        }
    }

    private func tell(_ to: [Int], _ unread: Int, _ of: Session?) {
        if to.isEmpty { return }
        let c = InboxChange(unread: unread, externalId: of?.identity.externalId)
        deliver { [weak self] in
            guard let self else { return }
            // The user may have changed while this waited for the main thread.
            // An earlier listener may also sign them out or cancel a later one.
            for id in to {
                let call: (@Sendable (InboxChange) -> Void)? = self.locked {
                    guard of == nil ? self.current == nil : of!.sameUser(self.current) else { return nil }
                    return self.listeners.first { $0.id == id }?.call
                }
                call?(c)
            }
        }
    }

    @MainActor
    private func refresh(_ s: Session) async {
        // A failure is repaired by the next event or poll.
        if let p = try? await asUser(s, { try await $0.client.listInbox($0.identity, .inbox, pageSize: 1, pageToken: "") }) { emit(s, p.unread) }
    }

    private func locked<T>(_ body: () -> T) -> T {
        lock.lock()
        defer { lock.unlock() }
        return body()
    }
}

/// Keeps a connection while the app is in the foreground.
private final class InboxConnection: @unchecked Sendable {
    private enum Rest { case none, replaced, noStream, refused }

    private let session: Inbox.Session
    private let visible: Visible
    private let clock: InboxClock
    private let gate: Gate
    private let onCount: @Sendable (Int) -> Void
    private let refresh: @Sendable () async -> Void
    private let lock = NSLock()
    private var restValue = Rest.none
    private var rest: Rest {
        get { lock.lock(); defer { lock.unlock() }; return restValue }
        set { lock.lock(); restValue = newValue; lock.unlock() }
    }

    init(session: Inbox.Session, visible: Visible, clock: InboxClock, gate: Gate,
         onCount: @escaping @Sendable (Int) -> Void, refresh: @escaping @Sendable () async -> Void) {
        self.session = session
        self.visible = visible
        self.clock = clock
        self.gate = gate
        self.onCount = onCount
        self.refresh = refresh
    }

    func run() async {
        await withTaskGroup(of: Void.self) { group in
            group.addTask { try? await self.poll() }
            group.addTask { try? await self.keep() }
            await group.waitForAll()
        }
    }

    private func poll() async throws {
        while true {
            try await clock.sleep(Inbox.Timing.poll)
            if !visible.value { continue }
            if rest == .refused { gate.open() } else { await refresh() } // a refusal may be the network's doing
        }
    }

    private func keep() async throws {
        var failures = 0
        var wait = 0.0
        while !Task.isCancelled {
            switch rest {
            case .replaced, .noStream:
                // A newer stream took its place, or there is no realtime role: until the user comes back.
                try await visible.wait(until: false)
                try await visible.wait(until: true)
            case .refused:
                // A wrong hash, say: until a login, or the next poll.
                gate.close()
                try await gate.pass()
                wait = 0
            case .none: break
            }
            rest = .none
            if wait > 0 { try await clock.sleep(wait) } // also when the app came back meanwhile
            try await visible.wait(until: true)
            let opened = clock.now()
            var hidden = false, failed = false, retryAfter = 0.0
            do {
                hidden = try await !connect()
                failed = !hidden && rest == .none && clock.now() - opened < Inbox.Timing.stable
            } catch let e as RezifyError {
                failed = true
                retryAfter = Double(min(max(e.retryAfter ?? 0, 0), 3600))
                if !e.isRetryable, case .server(let status, _, _) = e { rest = status == 404 ? .noStream : .refused }
            }
            try Task.checkCancellation()
            if clock.now() - opened >= Inbox.Timing.stable { failures = 0 }
            if failed {
                let back = min(Inbox.Timing.maxBackoff, Inbox.Timing.backoff * Double(1 << min(failures, 16)))
                failures += 1
                // Many lose a server at once, and are told the same Retry-After.
                let spread = retryAfter > 0 || failures == 1 ? Inbox.Timing.reconnect : 0
                wait = max(retryAfter, back / 2) + clock.random() * (back / 2 + spread)
            } else {
                wait = hidden ? 0 : clock.random() * Inbox.Timing.reconnect
            }
            if rest == .noStream { await refresh() }
        }
    }

    /// One stream, until it ends (true) or the app leaves the foreground (false): iOS
    /// suspends the app soon after, and a connection that died asleep looks alive.
    private func connect() async throws -> Bool {
        try await withThrowingTaskGroup(of: Bool.self) { group in
            group.addTask {
                try await self.session.client.inboxStream(self.session.identity) { event, data in
                    switch event {
                    case "changed":
                        let o = (try? JSONSerialization.jsonObject(with: Data(data.utf8))) as? [String: Any]
                        if let n = o?["unread"] as? Int { self.onCount(n) }
                    case "replaced": self.rest = .replaced
                    default: break
                    }
                }
                return true
            }
            group.addTask {
                try await self.visible.wait(until: false)
                return false
            }
            defer { group.cancelAll() }
            return try await group.next() ?? true
        }
    }
}

/// A boolean that tasks can wait for.
final class Visible: @unchecked Sendable {
    private let lock = NSLock()
    private var current: Bool
    private var waiters: [Int: (want: Bool, k: CheckedContinuation<Void, Error>)] = [:]
    private var cancelled = Set<Int>()
    private var nextId = 0

    init(_ value: Bool) { current = value }

    var value: Bool {
        get { locked { current } }
        set {
            let ready: [CheckedContinuation<Void, Error>] = locked {
                current = newValue
                let r = waiters.filter { $0.value.want == newValue }
                r.keys.forEach { waiters[$0] = nil }
                return r.values.map(\.k)
            }
            ready.forEach { $0.resume() }
        }
    }

    func wait(until want: Bool) async throws {
        let id: Int = locked { nextId += 1; return nextId }
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (k: CheckedContinuation<Void, Error>) in
                let now: Result<Void, Error>? = locked {
                    if cancelled.remove(id) != nil { return .failure(CancellationError()) }
                    if current == want { return .success(()) }
                    waiters[id] = (want, k)
                    return nil
                }
                if let now { k.resume(with: now) }
            }
        } onCancel: {
            let k = locked { () -> CheckedContinuation<Void, Error>? in
                if let w = waiters.removeValue(forKey: id) { return w.k }
                cancelled.insert(id)
                return nil
            }
            k?.resume(throwing: CancellationError())
        }
        // A cancel that came after the wait was over.
        locked { _ = cancelled.remove(id) }
        try Task.checkCancellation()
    }

    private func locked<T>(_ body: () -> T) -> T {
        lock.lock()
        defer { lock.unlock() }
        return body()
    }
}

/// Lets one waiter pass each time it is opened.
final class Gate: Sendable {
    private let opened = Visible(false)
    func open() { opened.value = true }
    func close() { opened.value = false }
    func pass() async throws { try await opened.wait(until: true) }
}
