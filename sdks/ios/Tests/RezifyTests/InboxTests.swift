import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
import XCTest
@testable import Rezify

/// Time that moves only when a test says so.
final class FakeClock: InboxClock, @unchecked Sendable {
    private let lock = NSLock()
    private var t = 0.0
    private var next = 0
    private var sleepers: [Int: (until: Double, k: CheckedContinuation<Void, Error>)] = [:]
    private var cancelled = Set<Int>()

    func now() -> Double { locked { t } }
    func random() -> Double { 0.5 }

    func sleep(_ seconds: Double) async throws {
        let id: Int = locked { next += 1; return next }
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (k: CheckedContinuation<Void, Error>) in
                let gone: Bool = locked {
                    if cancelled.contains(id) { return true }
                    sleepers[id] = (t + seconds, k)
                    return false
                }
                if gone { k.resume(throwing: CancellationError()) }
            }
        } onCancel: {
            let k = locked { () -> CheckedContinuation<Void, Error>? in
                cancelled.insert(id)
                return sleepers.removeValue(forKey: id)?.k
            }
            k?.resume(throwing: CancellationError())
        }
    }

    /// Wakes what is due, in order, letting each run before the next.
    func advance(_ seconds: Double) async {
        let end = now() + seconds
        await settle()
        while let due = pop(end) {
            due.resume()
            await settle()
        }
        locked { t = end }
        await settle()
    }

    private func pop(_ end: Double) -> CheckedContinuation<Void, Error>? {
        locked {
            guard let first = sleepers.min(by: { ($0.value.until, $0.key) < ($1.value.until, $1.key) }), first.value.until <= end else { return nil }
            t = max(t, first.value.until)
            sleepers[first.key] = nil
            return first.value.k
        }
    }

    private func locked<T>(_ body: () -> T) -> T { lock.lock(); defer { lock.unlock() }; return body() }
}

/// Lets the other tasks run until they wait.
func settle() async {
    for _ in 0..<6 {
        for _ in 0..<40 { await Task.yield() }
        try? await Task.sleep(nanoseconds: 1_000_000)
    }
}

/// Streams the test writes to; calls answer with `unread`.
final class StreamServer: Transport, @unchecked Sendable {
    final class Stream: @unchecked Sendable {
        let who: String
        let k: AsyncThrowingStream<StreamPart, Error>.Continuation
        private let lock = NSLock()
        private var done = false
        var ended: Bool { lock.lock(); defer { lock.unlock() }; return done }
        init(_ who: String, _ k: AsyncThrowingStream<StreamPart, Error>.Continuation) {
            self.who = who
            self.k = k
            k.onTermination = { [weak self] _ in self?.lock.lock(); self?.done = true; self?.lock.unlock() }
        }
        func send(_ s: String) { k.yield(.body(Data(s.utf8))) }
        func changed(_ n: Int) { send("event: changed\ndata: {\"unread\":\(n)}\n\n") }
        func end() { k.finish() }
    }

    private let lock = NSLock()
    private var all: [Stream] = [], refusals: [FakeServer.Answer] = [], count = 0, asked: [String] = []
    var unread = 0
    var during: () -> Void = {}
    var streams: [Stream] { lock.lock(); defer { lock.unlock() }; return all }
    var tries: Int { lock.lock(); defer { lock.unlock() }; return count }
    var calls: [String] { lock.lock(); defer { lock.unlock() }; return asked }
    func refuse(_ status: Int, _ headers: [String: String] = [:], times: Int = 1) {
        lock.lock(); defer { lock.unlock() }
        for _ in 0..<times { refusals.append(.init(status: status, headers: headers)) }
    }

    func send(_ r: URLRequest) async throws -> (Data, HTTPURLResponse) {
        let ids = r.httpBody.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] }?["notificationIds"] as? [String]
        note(r.url!.lastPathComponent + (ids.map { " \($0.count)" } ?? ""))
        during()
        return (Data("{\"unread\":\(unread)}".utf8), HTTPURLResponse(url: r.url!, statusCode: 200, httpVersion: nil, headerFields: nil)!)
    }

    private func note(_ s: String) { lock.lock(); asked.append(s); lock.unlock() }

    func stream(_ r: URLRequest) -> AsyncThrowingStream<StreamPart, Error> {
        AsyncThrowingStream { k in
            lock.lock(); defer { lock.unlock() }
            count += 1
            if !refusals.isEmpty {
                let a = refusals.removeFirst()
                k.yield(.head(HTTPURLResponse(url: r.url!, statusCode: a.status, httpVersion: nil, headerFields: a.headers)!))
                k.finish()
                return
            }
            all.append(Stream(r.value(forHTTPHeaderField: "X-Rezify-Subscriber-Id") ?? "", k))
            k.yield(.head(HTTPURLResponse(url: r.url!, statusCode: 200, httpVersion: nil, headerFields: ["Content-Type": "text/event-stream"])!))
        }
    }
}

final class InboxTests: XCTestCase {
    final class T: @unchecked Sendable {
        let server = StreamServer(), clock = FakeClock(), visible = Visible(true)
        private let lock = NSLock()
        private var who: Identity?, log: [String] = [], posted: [@Sendable () -> Void] = []
        var key = "pk_test_a", hold = false
        var subs: [InboxSubscription] = []
        private(set) var inbox: Inbox!

        init(_ who: Identity? = uid("alice", "h1")) {
            self.who = who
            inbox = Inbox(session: { [unowned self] in
                guard let id = self.identity else { return nil }
                return Inbox.Session(client: try! makeClient(self.server, "http://127.0.0.1:1", self.key), identity: id)
            }, visible: visible, clock: clock, deliver: { [unowned self] f in
                if self.hold { self.lock.lock(); self.posted.append(f); self.lock.unlock() } else { f() }
            })
        }

        var identity: Identity? {
            get { lock.lock(); defer { lock.unlock() }; return who }
            set { lock.lock(); who = newValue; lock.unlock() }
        }
        var got: [String] { lock.lock(); defer { lock.unlock() }; return log }
        func release() { hold = false; posted.forEach { $0() } }
        func listen() {
            subs.append(inbox.observe { [unowned self] c in
                self.lock.lock(); self.log.append("\(c.externalId ?? "-") \(c.unread)"); self.lock.unlock()
            })
        }
        func go(_ s: Double) async { await clock.advance(s) }
        func become(_ id: Identity?) async { identity = id; inbox.userChanged(login: id != nil); await settle() }
        func stop() { subs.forEach { $0.cancel() }; subs = [] }
    }

    private let bob = uid("bob", "h2")

    func testTellsEachCountSplitAnywhereAndStopsWithTheListener() async {
        let t = T()
        t.listen()
        await t.go(0)
        let s = t.server.streams[0]
        s.send(": connected\n\nevent: cha")
        s.send("nged\r\ndata: {\"unread\":3}\r\n\r\n: hb\n\nevent: other\ndata: {\"unread\":9}\n\nevent: changed\ndata: junk\n\n")
        s.changed(100)
        await settle()
        XCTAssertEqual(t.got, ["alice 0", "alice 3", "alice 100"])
        t.stop()
        await t.go(600)
        XCTAssertTrue(s.ended)
        XCTAssertEqual(t.server.tries, 1)
        XCTAssertEqual(t.server.calls, [])
    }

    func testOneConnectionForManyListenersAndLettingGoStops() async {
        let t = T()
        t.listen()
        var second: InboxSubscription? = t.inbox.observe { _ in }
        await t.go(0)
        t.server.streams[0].changed(2)
        await settle()
        t.listen()
        XCTAssertEqual(t.got, ["alice 0", "alice 2", "alice 2"])
        XCTAssertEqual(t.server.tries, 1)
        t.stop()
        await settle()
        XCTAssertFalse(t.server.streams[0].ended)
        _ = second
        second = nil
        await settle()
        XCTAssertTrue(t.server.streams[0].ended)
    }

    func testConnectsAgainAfterANormalEndAndBacksOffAfterShortOnes() async {
        let t = T()
        t.listen()
        await t.go(30)
        t.server.streams[0].end()
        await t.go(2.4)
        XCTAssertEqual(t.server.tries, 1)
        await t.go(0.2)
        XCTAssertEqual(t.server.tries, 2)
        for _ in 0..<60 {
            t.server.streams.forEach { $0.end() }
            await t.go(2)
        }
        XCTAssertTrue((6...10).contains(t.server.tries), "\(t.server.tries)")
        t.stop()
    }

    func testWaitsForRetryAfterAlsoWhenTheAppComesBack() async {
        let t = T()
        t.server.refuse(429, ["Retry-After": "60"])
        t.listen()
        await t.go(0)
        for _ in 0..<5 {
            t.visible.value = false
            await t.go(1)
            t.visible.value = true
            await t.go(9)
        }
        await t.go(12)
        XCTAssertEqual(t.server.tries, 1)
        await t.go(1.5) // 60 s, 0.25 and half of the spread
        XCTAssertEqual(t.server.tries, 2)
        t.stop()
    }

    func testAWildRetryAfterWaitsAnHour() async {
        let t = T()
        t.server.refuse(503, ["Retry-After": "9000000000"])
        t.listen()
        await t.go(3590)
        XCTAssertEqual(t.server.tries, 1)
        await t.go(20)
        XCTAssertEqual(t.server.tries, 2)
        t.stop()
    }

    func testARefusalIsTriedAgainAtALoginOrEveryFiveMinutes() async {
        let t = T()
        t.server.refuse(401, times: 3)
        t.listen()
        await t.go(100)
        t.visible.value = false
        await t.go(1)
        t.visible.value = true
        await t.go(1)
        XCTAssertEqual(t.server.tries, 1)
        await t.become(uid("alice", "h1"))
        XCTAssertEqual(t.server.tries, 2)
        await t.go(200)
        XCTAssertEqual(t.server.tries, 3)
        XCTAssertEqual(t.server.calls, [])
        await t.go(300)
        XCTAssertEqual(t.server.streams.count, 1)
        t.stop()
    }

    func testAReplacedStreamRestsUntilTheUserComesBack() async {
        let t = T()
        t.listen()
        await t.go(0)
        t.server.streams[0].send("event: replaced\ndata: {}\n\n")
        await t.go(200)
        XCTAssertEqual(t.server.tries, 1)
        t.visible.value = false
        await t.go(1)
        t.visible.value = true
        await t.go(10)
        XCTAssertEqual(t.server.tries, 2)
        t.stop()
    }

    func testWithoutARealtimeRoleTheCountIsReadNowAndThen() async {
        for answer in [FakeServer.Answer(status: 404), FakeServer.Answer(status: 200, headers: ["Content-Type": "text/html"])] {
            let t = T()
            t.server.unread = 4
            t.server.refuse(answer.status, answer.headers)
            t.listen()
            await t.go(0)
            XCTAssertEqual(t.got, ["alice 0", "alice 4"])
            await t.go(300)
            XCTAssertEqual(t.got.count, 3)
            XCTAssertEqual(t.server.tries, 1)
            t.stop()
        }
    }

    func testTheBackgroundLetsGoAtOnceAndTheForegroundConnectsAtOnce() async {
        let t = T()
        t.listen()
        await t.go(0)
        t.visible.value = false
        await settle()
        XCTAssertTrue(t.server.streams[0].ended)
        await t.go(900)
        XCTAssertEqual(t.server.tries, 1)
        XCTAssertEqual(t.server.calls, [])
        t.visible.value = true
        await settle()
        XCTAssertEqual(t.server.tries, 2)
        t.stop()
    }

    func testFollowsTheUserAndTellsNobodysCountToTheNext() async {
        let t = T(nil)
        t.listen()
        await t.go(0)
        XCTAssertEqual(t.server.tries, 0)
        await t.become(uid("alice", "h1"))
        t.server.streams[0].changed(7)
        await settle()
        await t.become(bob)
        XCTAssertTrue(t.server.streams[0].ended)
        XCTAssertEqual(t.server.streams[1].who, "bob")
        await t.become(nil)
        XCTAssertTrue(t.server.streams[1].ended)
        XCTAssertEqual(t.got, ["- 0", "alice 0", "alice 7", "bob 0", "- 0"])
        t.stop()
    }

    func testAUserWhoLeftWithNobodyListeningLeavesNoCount() async {
        let t = T()
        t.listen()
        await t.go(0)
        t.server.streams[0].changed(7)
        await settle()
        t.stop()
        t.identity = bob // not told
        t.listen()
        XCTAssertEqual(t.got.last, "bob 0")
        t.stop()
    }

    func testAnEventAfterTheUserLeftIsDropped() async {
        let t = T()
        t.listen()
        await t.go(0)
        t.identity = bob // not told yet
        t.server.streams[0].changed(5)
        await settle()
        XCTAssertEqual(t.got, ["alice 0"])
        t.stop()
    }

    func testAnotherEnvironmentsUserWithTheSameIdIsAnotherUser() async {
        let t = T()
        t.listen()
        await t.go(0)
        t.server.streams[0].changed(7)
        await settle()
        t.key = "pk_test_b"
        await t.become(uid("alice", "h1"))
        XCTAssertEqual(t.got, ["alice 0", "alice 7", "alice 0"])
        XCTAssertEqual(t.server.tries, 2)
        t.stop()
    }

    func testAFreshHashConnectsAgainAndTellsNobody() async {
        let t = T()
        t.listen()
        await t.go(0)
        await t.become(uid("alice", "h9"))
        XCTAssertEqual(t.got, ["alice 0"])
        XCTAssertEqual(t.server.tries, 2)
        XCTAssertTrue(t.server.streams[0].ended)
        t.stop()
    }

    func testAChangeThatWaitedForTheMainThreadIsDroppedWhenTheUserOrTheListenerLeft() async {
        let t = T()
        t.listen()
        await t.go(0)
        t.hold = true
        t.server.streams[0].changed(5)
        await settle()
        await t.become(nil)
        t.release()
        XCTAssertEqual(t.got, ["alice 0", "- 0"])
        await t.become(bob)
        t.hold = true
        t.server.streams[1].changed(5)
        await settle()
        t.stop()
        t.release()
        XCTAssertEqual(t.got.last, "bob 0")
    }

    func testAnEarlierListenerThatSignsOutOrCancelsKeepsTheOldUsersChangeFromLaterOnes() async {
        let t = T()
        t.subs.append(t.inbox.observe { c in
            if c.unread == 7 { t.identity = nil; t.inbox.userChanged() } else if c.unread == 8 { t.subs[1].cancel() }
        })
        t.listen()
        await t.go(0)
        t.server.streams[0].changed(8)
        await settle()
        XCTAssertEqual(t.got, ["alice 0"])
        t.listen()
        t.server.streams[0].changed(7)
        await settle()
        XCTAssertEqual(t.got, ["alice 0", "alice 8", "- 0"])
        t.stop()
    }

    @MainActor
    func testAnAnswerThatWaitedForABusyMainThreadIsNotTheNextUsers() async {
        let t = T()
        let call = Task { @MainActor in try await t.inbox.list() }
        await Task.yield()
        usleep(200_000) // the answer arrives while the main thread is busy
        t.identity = bob
        do { _ = try await call.value; XCTFail("answered") } catch { XCTAssertEqual(error as? RezifyError, .userChanged) }
    }

    @MainActor
    func testCallsNeedAUserAndDropAnAnswerThatComesAfterTheyChanged() async throws {
        let t = T()
        t.listen()
        t.server.during = { t.identity = self.bob }
        do { _ = try await t.inbox.list(); XCTFail("answered") } catch { XCTAssertEqual(error as? RezifyError, .userChanged); XCTAssertFalse((error as! RezifyError).isRetryable) }
        t.identity = uid("alice", "h1")
        t.server.unread = 5
        do { try await t.inbox.archive("a"); XCTFail("answered") } catch { XCTAssertEqual(error as? RezifyError, .userChanged); XCTAssertFalse((error as! RezifyError).isRetryable) }
        XCTAssertEqual(t.got, ["alice 0"])
        t.identity = nil
        do { _ = try await t.inbox.unread(); XCTFail("answered") } catch { XCTAssertEqual(error as? RezifyError, .notStarted) }
        do { _ = try await t.inbox.list(pageSize: 51); XCTFail("accepted") } catch RezifyError.invalidArgument {}
        t.stop()
    }

    @MainActor
    func testChangesGoInGroupsOf50AndAreTold() async throws {
        let t = T()
        t.listen()
        await t.go(0)
        t.server.unread = 6
        let ids = (0..<120).map { "id\($0)" }
        let n = try await t.inbox.markRead(ids + ["id0"])
        XCTAssertEqual(n, 6)
        XCTAssertEqual(t.server.calls, ["inbox:update 50", "inbox:update 50", "inbox:update 20"])
        XCTAssertEqual(t.got, ["alice 0", "alice 6"])
        do { try await t.inbox.archive([]); XCTFail("accepted") } catch RezifyError.invalidArgument {}
        t.server.during = { t.identity = self.bob } // the rest is not sent as the next user
        do { try await t.inbox.markRead(ids); XCTFail("answered") } catch {}
        XCTAssertEqual(t.server.calls.count, 4)
        t.stop()
    }

    func testSpeaksTheServersJSON() async throws {
        let s = FakeServer(), c = try makeClient(s), me = uid("alice", "a1")
        s.answer(.init(body: """
        {"items":[{"notificationId":"n1","title":"T","createdAt":"2025-11-30T10:00:00.123456Z","read":true,"data":{"k":"v"}}],"nextPageToken":"p","unread":2}
        """))
        let p = try await c.listInbox(me, .archived, pageSize: 5, pageToken: "a+b/=")
        XCTAssertEqual(p, InboxPage(items: [InboxItem(notificationId: "n1", title: "T", body: "", imageUrl: "", data: ["k": "v"], category: "",
                                                      createdAt: "2025-11-30T10:00:00.123456Z", read: true, archived: false)], nextPageToken: "p", unread: 2))
        XCTAssertEqual(p.items[0].createdDate.timeIntervalSince1970, 1764496800.123456, accuracy: 0.001)
        XCTAssertEqual(InboxItem.parseTime("soon").timeIntervalSince1970, 0)
        XCTAssertEqual(InboxItem.parseTime("2025-11-30T10:00:00Z").timeIntervalSince1970, 1764496800)
        s.answer(.init(body: "{\"unread\":1}"))
        let n = try await c.updateInbox(me, ["n1"], .unarchive)
        XCTAssertEqual(n, 1)
        XCTAssertEqual(s.requests[1].body["action"] as? String, "INBOX_ACTION_UNARCHIVE")
        _ = try await c.markAllInboxRead(me, before: "2025-11-30T10:00:00.123456Z")
        XCTAssertEqual(s.requests[2].body["before"] as? String, "2025-11-30T10:00:00.123456Z")
        XCTAssertEqual(s.requests.map(\.path), ["/v1/client/inbox", "/v1/client/inbox:update", "/v1/client/inbox:readAll"])
    }

    func testStreamRefusalsAndAnEndlessLine() async throws {
        let s = FakeServer(), c = try makeClient(s), me = uid("alice", "a1b2c3")
        s.answer(.init(status: 429, body: "{\"message\":\"slow\"}", headers: ["Retry-After": "30"]))
        do { try await c.inboxStream(me) { _, _ in }; XCTFail("accepted") } catch {
            XCTAssertEqual(error as? RezifyError, .server(status: 429, message: "slow", retryAfterSeconds: 30))
        }
        XCTAssertEqual(s.requests[0].hash, "a1b2c3")
        s.answer(.init(body: String(repeating: "x", count: 70_000), headers: ["Content-Type": "text/event-stream"]))
        do { try await c.inboxStream(me) { _, _ in }; XCTFail("accepted") } catch { XCTAssertTrue((error as? RezifyError)?.isRetryable == true) }
        s.answer(.init(unreachable: true))
        do { try await c.inboxStream(me) { _, _ in }; XCTFail("accepted") } catch { XCTAssertEqual((error as? RezifyError)?.isRetryable, true) }
    }
}
