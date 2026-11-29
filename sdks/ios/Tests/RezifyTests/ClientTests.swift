import XCTest
@testable import Rezify

final class ClientTests: XCTestCase {
    private let alice = uid("alice", "a1b2c3")

    private func failure(_ body: () async throws -> Void) async -> RezifyError? {
        do { try await body(); XCTFail("expected RezifyError"); return nil } catch { return error as? RezifyError }
    }

    func testRegisterSendsKeyIdentityAndBody() async throws {
        let s = FakeServer(), c = try makeClient(s, "http://127.0.0.1:1/")
        try await c.registerDevice(alice, token: "t1", appVersion: String(repeating: "v", count: 80), installationId: "i1")
        let r = s.requests[0]
        XCTAssertEqual(r.method, "POST")
        XCTAssertEqual(r.path, "/v1/client/devices")
        XCTAssertEqual(r.headers["X-Rezify-App-Key"], "pk_test_abc")
        XCTAssertEqual(r.user, "alice")
        XCTAssertEqual(r.hash, "a1b2c3")
        XCTAssertEqual(r.body["platform"] as? String, "PLATFORM_IOS")
        XCTAssertEqual(r.body["provider"] as? String, "PROVIDER_APNS")
        XCTAssertEqual(r.body["token"] as? String, "t1")
        XCTAssertEqual((r.body["appVersion"] as? String)?.count, 64)
        XCTAssertEqual(r.body["installationId"] as? String, "i1")
    }

    func testAnonymousCallsSendNoSubscriberHeaders() async throws {
        let s = FakeServer(), c = try makeClient(s)
        try await c.reportOpened(token: "t", notificationId: nid1)
        XCTAssertEqual(s.requests[0].path, "/v1/client/opens")
        XCTAssertNil(s.requests[0].user)
        XCTAssertNil(s.requests[0].hash)
    }

    func testPreferencesRoundTrip() async throws {
        let s = FakeServer(), c = try makeClient(s)
        s.answer(.init(body: #"{"preferences":[{"category":"marketing","channel":"CHANNEL_PUSH"},{"category":"news","enabled":true}],"quietHours":{"startMinute":1320,"timezone":"Asia/Dhaka"}}"#))
        let p = try await c.getPreferences(alice)
        XCTAssertEqual(p.preferences, [Preference(category: "marketing", enabled: false), Preference(category: "news", enabled: true)])
        XCTAssertEqual(p.quietHours, QuietHours(startMinute: 1320, endMinute: 0, timezone: "Asia/Dhaka"))
        XCTAssertEqual(s.requests[0].method, "GET")
        try await c.setPreferences(alice, [Preference(category: "news", enabled: true)], quietHours: nil, clearQuietHours: true)
        let r = s.requests[1]
        XCTAssertEqual(r.method, "PUT")
        XCTAssertEqual(((r.body["preferences"] as? [[String: Any]])?[0])?["channel"] as? String, "CHANNEL_PUSH")
        XCTAssertEqual(r.body["clearQuietHours"] as? Bool, true)
        XCTAssertNil(r.body["quietHours"])
    }

    func testBadQuietHoursAreRefusedBeforeSending() async throws {
        let s = FakeServer(), c = try makeClient(s)
        let e = await failure { try await c.setPreferences(self.alice, [], quietHours: QuietHours(startMinute: 60, endMinute: 60), clearQuietHours: false) }
        XCTAssertNotNil(e)
        XCTAssertTrue(s.requests.isEmpty)
    }

    func testErrorsCarryStatusMessageAndRetryAfter() async throws {
        let s = FakeServer(), c = try makeClient(s)
        s.answer(.init(status: 429, body: #"{"message":"too many requests"}"#, headers: ["Retry-After": "7"]),
                 .init(status: 401, body: #"{"message":"invalid credentials"}"#), .init(status: 503, body: "nope"),
                 .init(status: 307), .init(body: "<html>wifi</html>"), .init(unreachable: true))
        func next() async -> RezifyError? { await failure { _ = try await c.getPreferences(self.alice) } }
        let limited = await next()
        XCTAssertEqual(limited, .server(status: 429, message: "too many requests", retryAfterSeconds: 7))
        XCTAssertEqual(limited?.isRetryable, true)
        let refused = await next(); XCTAssertEqual(refused?.isRetryable, false)
        let down = await next(); XCTAssertEqual(down, .server(status: 503, message: "Rezify answered 503", retryAfterSeconds: nil))
        let redirect = await next(); XCTAssertEqual(redirect?.isRetryable, false)
        let portal = await next(); XCTAssertEqual(portal?.isRetryable, true)
        let offline = await next(); XCTAssertEqual(offline, .server(status: 0, message: "could not reach Rezify", retryAfterSeconds: nil))
    }

    func testBadSettingsAreRefusedEarly() throws {
        let s = FakeServer()
        XCTAssertNoThrow(try makeClient(s, "https://push.example.com", "pk_live_a"))
        for (url, key) in [("http://push.example.com", "pk_live_a"), ("https://push.example.com", "rzf_live_secret"),
                           ("https://push.example.com", ""), ("ftp://push.example.com", "pk_test_a"),
                           ("https://push.example.com?x=1", "pk_live_a"), ("push.example.com", "pk_test_a")] {
            XCTAssertThrowsError(try makeClient(s, url, key), "\(url) \(key)")
        }
    }

    func testIdentityHidesTheHashAndRefusesHeaderInjection() {
        XCTAssertFalse("\(alice) \(String(reflecting: alice))".contains("a1b2c3"))
        var dumped = ""
        dump(alice, to: &dumped)
        XCTAssertFalse(dumped.contains("a1b2c3"))
        for (id, h) in [("", "h"), (String(repeating: "a", count: 256), "h"), ("a\r\nX: y", "h"), ("a", ""), ("a", "h\n")] {
            XCTAssertThrowsError(try Identity(externalId: id, hash: h))
        }
    }
}
