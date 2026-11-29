import XCTest
@testable import Rezify

/// Runs the SDK against a real Rezify; skipped unless live-test.sh sets REZIFY_LIVE_*.
/// The hash comes from the script, as it would from the app's backend.
final class LiveServerTests: XCTestCase {
    func testTheServerAcceptsWhatTheSdkSends() async throws {
        let env = ProcessInfo.processInfo.environment
        guard let url = env["REZIFY_LIVE_URL"], let key = env["REZIFY_LIVE_APP_KEY"],
              let user = env["REZIFY_LIVE_USER"], let hash = env["REZIFY_LIVE_HASH"] else { throw XCTSkip("run live-test.sh") }
        let client = try Client(baseURL: URL(string: url)!, appKey: key, transport: URLSessionTransport())
        let reg = Registration(MemoryStore()), me = uid(user, hash)
        reg.setAppVersion("0.1.0-live")
        let token = (0..<32).map { _ in String(format: "%02x", UInt8.random(in: 0...255)) }.joined()
        reg.setToken(token)
        try await reg.sync(client)
        XCTAssertFalse(reg.isPending)
        reg.login(me)
        try await reg.sync(client)
        XCTAssertFalse(reg.isPending)

        let quiet = QuietHours(startMinute: 1320, endMinute: 0, timezone: "Asia/Dhaka")
        try await client.setPreferences(me, [Preference(category: "marketing", enabled: false)], quietHours: quiet, clearQuietHours: false)
        let got = try await client.getPreferences(me)
        XCTAssertEqual(got.preferences, [Preference(category: "marketing", enabled: false)])
        XCTAssertEqual(got.quietHours, quiet)
        try await client.setPreferences(me, [], quietHours: nil, clearQuietHours: true)
        let cleared = try await client.getPreferences(me)
        XCTAssertNil(cleared.quietHours)

        reg.queueOpen(nid1)
        try await reg.flushOpens(client)
        XCTAssertFalse(reg.hasQueuedOpens)

        reg.logout()
        try await reg.sync(client)
        XCTAssertFalse(reg.isPending)
        XCTAssertFalse(reg.isHeld)

        do {
            _ = try await client.getPreferences(uid(user, String(repeating: "0", count: 64)))
            XCTFail("a wrong hash was accepted")
        } catch RezifyError.server(let status, _, _) { XCTAssertEqual(status, 401) }
    }
}
