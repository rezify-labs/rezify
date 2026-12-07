import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
import XCTest
@testable import Rezify

/// Runs the SDK against a real Rezify; skipped unless live-test.sh sets REZIFY_LIVE_*.
/// The hash comes from the script, as it would from the app's backend.
final class LiveServerTests: XCTestCase {
    /// As the app's backend does.
    private func sendToInbox(_ url: String, _ user: String, _ env: String, _ key: String) async throws {
        var r = URLRequest(url: URL(string: "\(url)/v1/environments/\(env)/notifications")!)
        r.httpMethod = "POST"
        r.setValue("Bearer \(key)", forHTTPHeaderField: "Authorization")
        r.setValue("application/json", forHTTPHeaderField: "Content-Type")
        r.httpBody = Data(#"{"audience":{"subscribers":{"externalIds":["\#(user)"]}},"content":{"title":"Live test"},"lane":"LANE_TRANSACTIONAL","inbox":true}"#.utf8)
        let (_, answer) = try await URLSessionTransport().send(r)
        XCTAssertEqual(answer.statusCode, 200)
    }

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

        // The inbox: calls, and a stream that tells the count.
        for view in InboxView.allCases {
            let page = try await client.listInbox(me, view, pageSize: 50, pageToken: "")
            XCTAssertEqual(page, InboxPage(items: [], nextPageToken: "", unread: 0))
        }
        for action in InboxAction.allCases { _ = try await client.updateInbox(me, [nid1], action) }
        let visible = Visible(true)
        let inbox = Inbox(session: { Inbox.Session(client: client, identity: me) }, visible: visible, deliver: { $0() })
        let counts = AsyncStream<Int>.makeStream()
        let sub = inbox.observe { counts.continuation.yield($0.unread) }
        try await Task.sleep(nanoseconds: 1_500_000_000)
        try await sendToInbox(url, user, env["REZIFY_LIVE_ENV"] ?? "", env["REZIFY_LIVE_SERVICE_KEY"] ?? "")
        let limit = Task { try await Task.sleep(nanoseconds: 15_000_000_000); counts.continuation.finish() }
        var live = false
        for await n in counts.stream where n == 1 { live = true; break }
        limit.cancel()
        XCTAssertTrue(live, "no live count")
        let items = try await inbox.list().items
        XCTAssertEqual(items.map(\.title), ["Live test"])
        let left = try await inbox.markAllRead(items[0])
        XCTAssertEqual(left, 0)
        sub.cancel()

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
