import XCTest
@testable import Rezify

final class EngineTests: XCTestCase {
    private final class Naps: @unchecked Sendable {
        private let lock = NSLock()
        private var v: [Double] = []
        func add(_ d: Double) { lock.lock(); v.append(d); lock.unlock() }
        var all: [Double] { lock.lock(); defer { lock.unlock() }; return v }
    }

    private func make(_ s: FakeServer, delays: [Double] = [1, 2], naps: Naps = Naps(), held: Naps = Naps()) throws -> (Registration, Engine) {
        let reg = Registration(MemoryStore())
        return (reg, Engine(registration: reg, client: try makeClient(s), delays: delays, sleep: { naps.add($0) }, onHeld: { held.add(1) }))
    }

    func testRetriesUntilItSucceeds() async throws {
        let s = FakeServer(), naps = Naps()
        let (reg, e) = try make(s, naps: naps)
        reg.setToken("tok")
        s.status(503)
        s.answer(.init(status: 429, headers: ["Retry-After": "9"]))
        for _ in 0..<3 { s.status(503) }
        s.answer(.init(status: 429, headers: ["Retry-After": "999999"]))
        await e.sync()
        await e.idle()
        XCTAssertEqual(naps.all, [1, 9, 2, 2, 2, 3600])
        XCTAssertFalse(reg.isPending)
    }

    func testSyncReturnsWhileARetryIsWaiting() async throws {
        let s = FakeServer()
        let reg = Registration(MemoryStore())
        let e = Engine(registration: reg, client: try makeClient(s), delays: [60])
        reg.setToken("tok")
        s.status(503)
        let began = Date()
        await e.sync()
        XCTAssertLessThan(Date().timeIntervalSince(began), 10)
        XCTAssertTrue(reg.isPending)
        await e.sync()
        XCTAssertFalse(reg.isPending)
    }

    func testSyncReturnsWhileTheServersWaitRuns() async throws {
        let s = FakeServer()
        let reg = Registration(MemoryStore())
        let e = Engine(registration: reg, client: try makeClient(s))
        reg.setToken("tok")
        s.answer(.init(status: 429, headers: ["Retry-After": "600"]))
        let began = Date()
        await e.sync()
        await e.sync()
        XCTAssertLessThan(Date().timeIntervalSince(began), 10)
        XCTAssertEqual(s.requests.count, 1, "the wait is kept")
    }

    func testAPermanentRefusalIsNotRetried() async throws {
        let s = FakeServer(), naps = Naps()
        let (reg, e) = try make(s, naps: naps)
        reg.setToken("tok")
        s.status(400)
        await e.sync()
        await e.idle()
        XCTAssertEqual(s.requests.count, 1)
        XCTAssertEqual(naps.all, [])
    }

    func testAChangeDuringASyncIsSentByTheSameRun() async throws {
        let s = FakeServer()
        let (reg, e) = try make(s)
        reg.setToken("tok")
        reg.login(uid("alice", "h"))
        s.onRequest = { r in
            if r.user == "alice", r.path == "/v1/client/devices" {
                reg.logout()
                Task { await e.sync() }
                try? await Task.sleep(nanoseconds: 50_000_000)
            }
        }
        await e.sync()
        XCTAssertEqual(s.requests.map(\.path), ["/v1/client/devices", "/v1/client/devices:deactivate", "/v1/client/devices"])
        XCTAssertFalse(reg.isPending)
    }

    func testSyncsNeverOverlap() async throws {
        let s = FakeServer(), open = Naps(), worst = Naps()
        let (reg, e) = try make(s)
        s.onRequest = { _ in
            open.add(1)
            worst.add(open.all.reduce(0, +))
            try? await Task.sleep(nanoseconds: 5_000_000)
            open.add(-1)
        }
        await withTaskGroup(of: Void.self) { g in
            for i in 0..<20 {
                g.addTask {
                    reg.setToken("tok\(i)")
                    await e.sync()
                }
            }
        }
        XCTAssertEqual(worst.all.max(), 1)
        XCTAssertFalse(reg.isPending)
    }

    // The app may be killed between the refusal and leaving APNs, so every sync says it again.
    func testEverySyncOfAHeldDeviceTellsTheApp() async throws {
        let s = FakeServer(), held = Naps()
        let (reg, e) = try make(s, held: held)
        reg.setToken("tok")
        reg.login(uid("alice", "h"))
        await e.sync()
        XCTAssertEqual(held.all.count, 0)
        reg.logout()
        s.status(401)
        await e.sync()
        await e.sync()
        XCTAssertEqual(held.all.count, 2)
    }

    func testALogoutOfAUserWhoseLoginWasRefusedIsHeldAgain() async throws {
        let s = FakeServer(), held = Naps()
        let (reg, e) = try make(s, held: held)
        reg.setToken("tok")
        reg.login(uid("alice", "h"))
        await e.sync()
        reg.logout()
        s.status(401)
        await e.sync()
        reg.login(uid("bob", "h"))
        reg.setToken("tok")
        reg.logout()
        await e.sync()
        XCTAssertEqual(held.all.count, 2)
        XCTAssertEqual(s.requests.count, 2)
    }
}
