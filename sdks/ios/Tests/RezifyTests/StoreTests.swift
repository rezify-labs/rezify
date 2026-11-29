import XCTest
@testable import Rezify

final class StoreTests: XCTestCase {
    private var url: URL!

    override func setUp() { url = FileManager.default.temporaryDirectory.appendingPathComponent("rz-\(UUID().uuidString)/Rezify/state.json") }
    override func tearDown() { try? FileManager.default.removeItem(at: url.deletingLastPathComponent().deletingLastPathComponent()) }

    func testSurvivesARestart() {
        FileStore(url: url).update { $0["a"] = "1" }
        XCTAssertEqual(FileStore(url: url).snapshot(), ["a": "1"])
        XCTAssertTrue(FileStore(url: url).isReady)
    }

    func testADamagedFileStartsOver() throws {
        FileStore(url: url).update { $0["a"] = "1" }
        try Data("{oops".utf8).write(to: url)
        let s = FileStore(url: url)
        XCTAssertEqual(s.snapshot(), [:])
        s.update { $0["b"] = "2" }
        XCTAssertEqual(FileStore(url: url).snapshot(), ["b": "2"])
    }

    // After a restart the file is unreadable until the first unlock; a push can launch the app
    // before that. Nothing on disk may be lost, and changes made meanwhile must be kept.
    func testALockedFileIsNotOverwritten() {
        FileStore(url: url).update { $0["user"] = "alice"; $0["old"] = "x" }
        var locked = true
        let s = FileStore(url: url) { u in
            if locked { throw CocoaError(.fileReadNoPermission) }
            return try Data(contentsOf: u)
        }
        XCTAssertFalse(s.isReady)
        s.update { $0["token"] = "t1" }
        s.update { $0["token"] = "t2" }
        XCTAssertEqual(s.snapshot(), ["token": "t2"])
        XCTAssertEqual(FileStore(url: url).snapshot(), ["user": "alice", "old": "x"])
        locked = false
        XCTAssertTrue(s.isReady)
        XCTAssertEqual(FileStore(url: url).snapshot(), ["user": "alice", "old": "x", "token": "t2"])
    }

    func testALockedLogoutIsKept() {
        FileStore(url: url).update { $0["identity.id"] = "alice"; $0["identity.hash"] = "h"; $0["installation.id"] = "disk" }
        var locked = true
        let s = FileStore(url: url) { u in
            if locked { throw CocoaError(.fileReadNoPermission) }
            return try Data(contentsOf: u)
        }
        let reg = Registration(s)
        reg.logout()
        reg.queueOpen(nid1)
        _ = reg.installationId
        locked = false
        XCTAssertNil(reg.identity)
        XCTAssertTrue(reg.hasQueuedOpens)
        XCTAssertEqual(reg.installationId, "disk", "the id on disk wins over one made while locked")
    }
}
