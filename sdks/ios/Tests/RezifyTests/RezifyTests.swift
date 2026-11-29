import XCTest
@testable import Rezify

final class RezifyTests: XCTestCase {
    override func tearDown() { Rezify.reset() }

    private func state(_ s: FakeServer) throws -> Rezify.State {
        let c = try makeClient(s), reg = Registration(MemoryStore())
        return .init(appKey: "pk_test_abc", baseURL: URL(string: "http://127.0.0.1:1")!, client: c, registration: reg, engine: Engine(registration: reg, client: c))
    }

    func testCallsBeforeStartThrow() async {
        XCTAssertThrowsError(try Rezify.login("a", hash: "h")) { XCTAssertEqual($0 as? RezifyError, .notStarted) }
        XCTAssertThrowsError(try Rezify.logout())
        do { _ = try await Rezify.getPreferences(); XCTFail("expected notStarted") } catch { XCTAssertEqual(error as? RezifyError, .notStarted) }
    }

    func testPreferencesNeedALogin() async throws {
        Rezify.install(try state(FakeServer()))
        do { _ = try await Rezify.getPreferences(); XCTFail("expected notLoggedIn") } catch { XCTAssertEqual(error as? RezifyError, .notLoggedIn) }
    }

    // Flutter and React Native start the SDK after iOS has delivered the token and the tap.
    func testTokenAndTapBeforeStartAreKept() throws {
        Rezify.setDeviceToken(Data([0x0a, 0xff, 0x00]))
        XCTAssertTrue(Rezify.handleOpen(["rezify_nid": nid1]))
        XCTAssertFalse(Rezify.handleOpen(["other": "x"]))
        let st = try state(FakeServer())
        Rezify.install(st)
        XCTAssertEqual(st.registration.token, "0aff00")
        XCTAssertTrue(st.registration.hasQueuedOpens)
    }

    func testEachAppKeyHasItsOwnState() {
        let d = URL(fileURLWithPath: "/x")
        XCTAssertNotEqual(Rezify.stateURL(in: d, appKey: "pk_live_a"), Rezify.stateURL(in: d, appKey: "pk_test_a"))
        XCTAssertEqual(Rezify.stateURL(in: d, appKey: "pk_live_a"), Rezify.stateURL(in: d, appKey: "pk_live_a"))
    }

    func testStartingAgainWithOtherSettingsIsRefused() throws {
        let url = URL(string: "http://127.0.0.1:1")!
        XCTAssertFalse(try Rezify.alreadyStarted(appKey: "pk_test_abc", baseURL: url))
        Rezify.install(try state(FakeServer()))
        XCTAssertTrue(try Rezify.alreadyStarted(appKey: "pk_test_abc", baseURL: url))
        XCTAssertThrowsError(try Rezify.alreadyStarted(appKey: "pk_test_other", baseURL: url))
        XCTAssertThrowsError(try Rezify.alreadyStarted(appKey: "pk_test_abc", baseURL: URL(string: "http://127.0.0.1:2")!))
    }
}
