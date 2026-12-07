import XCTest
@testable import Rezify

final class RegistrationTests: XCTestCase {
    private var server: FakeServer!
    private var client: Client!
    private var kv: MemoryStore!
    private var reg: Registration!

    override func setUpWithError() throws {
        server = FakeServer()
        client = try makeClient(server)
        kv = MemoryStore()
        reg = Registration(kv)
        reg.setAppVersion("1.0")
    }

    private func sync() async throws { try await reg.sync(client) }

    private func assertRetryable(_ body: () async throws -> Void) async {
        do {
            try await body()
            XCTFail("expected a retryable failure")
        } catch {
            XCTAssertEqual((error as? RezifyError)?.isRetryable, true)
        }
    }

    private func registered(_ id: String = "alice", _ hash: String = "ha") async throws {
        reg.setToken("tok")
        reg.login(uid(id, hash))
        try await sync()
    }

    // The server prunes anonymous devices it has not seen for 180 days, so an unchanged
    // install registers again after 30.
    func testRegistersAgainAfterThirtyDays() async throws {
        final class Clock: @unchecked Sendable { var t = Date(timeIntervalSince1970: 1_000_000_000) }
        let clock = Clock()
        reg = Registration(kv, now: { clock.t })
        reg.setAppVersion("1.0")
        reg.setToken("tok")
        try await sync()
        clock.t += Registration.refresh - 1
        XCTAssertFalse(reg.isPending)
        try await sync()
        XCTAssertEqual(server.requests.count, 1)
        clock.t += 2
        XCTAssertTrue(reg.isPending)
        try await sync()
        XCTAssertEqual(server.requests.count, 2)
        XCTAssertFalse(reg.isPending)
    }

    func testNothingIsSentWithoutAToken() async throws {
        reg.login(uid("alice", "h"))
        XCTAssertFalse(reg.isPending)
        try await sync()
        XCTAssertTrue(server.requests.isEmpty)
    }

    func testAnonymousThenLoginThenNothingNew() async throws {
        reg.setToken("tok")
        try await sync()
        XCTAssertNil(server.requests[0].user)
        reg.login(uid("alice", "ha"))
        XCTAssertTrue(reg.isPending)
        try await sync()
        XCTAssertEqual(server.requests[1].path, "/v1/client/devices")
        XCTAssertEqual(server.requests[1].user, "alice")
        try await sync()
        XCTAssertEqual(server.requests.count, 2)
        XCTAssertFalse(reg.isPending)
    }

    func testLogoutDeactivatesAsTheUserThenRegistersAnonymously() async throws {
        try await registered()
        reg.logout()
        XCTAssertNil(reg.identity)
        try await sync()
        let d = server.requests[1], r = server.requests[2]
        XCTAssertEqual(d.path, "/v1/client/devices:deactivate")
        XCTAssertEqual(d.user, "alice")
        XCTAssertEqual(d.hash, "ha")
        XCTAssertEqual(d.body["token"] as? String, "tok")
        XCTAssertEqual(r.path, "/v1/client/devices")
        XCTAssertNil(r.user)
        XCTAssertFalse(reg.isPending)
    }

    func testLogoutUsesTheIdentityTheServerLastSaw() async throws {
        try await registered()
        reg.logout()
        reg.login(uid("bob", "hb"))
        reg.logout()
        try await sync()
        XCTAssertEqual(server.requests[1].user, "alice")
        XCTAssertNil(server.requests[2].user)
        XCTAssertFalse(reg.isPending)
    }

    func testLogoutDuringAnInFlightSyncStillFreesTheDevice() async throws {
        reg.setToken("tok")
        reg.login(uid("alice", "ha"))
        server.onRequest = { [reg] s in if s.user == "alice", s.path == "/v1/client/devices" { reg!.logout() } }
        try await sync()
        XCTAssertTrue(reg.isPending, "the logout is still pending")
        try await sync()
        XCTAssertEqual(server.requests[1].path, "/v1/client/devices:deactivate")
        XCTAssertEqual(server.requests[1].user, "alice")
        XCTAssertNil(server.requests[2].user)
        XCTAssertFalse(reg.isPending)
    }

    func testLogoutWhenNeverRegisteredOnlyRegistersAnonymously() async throws {
        reg.login(uid("alice", "ha"))
        reg.logout()
        reg.setToken("tok")
        try await sync()
        XCTAssertEqual(server.requests.count, 1)
        XCTAssertNil(server.requests[0].user)
    }

    func testNewTokenOrAppVersionReRegisters() async throws {
        reg.setToken("tok")
        try await sync()
        reg.setToken("tok2")
        try await sync()
        XCTAssertEqual(server.requests[1].body["token"] as? String, "tok2")
        reg.setAppVersion("1.1")
        try await sync()
        XCTAssertEqual(server.requests[2].body["appVersion"] as? String, "1.1")
    }

    func testRetryableFailureKeepsTheWorkPending() async throws {
        reg.setToken("tok")
        server.status(503)
        await assertRetryable { try await self.sync() }
        XCTAssertTrue(reg.isPending)
        try await sync()
        XCTAssertFalse(reg.isPending)
    }

    // APNs may hand the same token back after unregistering, and the server would still push
    // the old user's notifications to it, so an anonymous device never registers it.
    func testRefusedDeactivationHoldsTheDeviceUntilALogin() async throws {
        try await registered()
        reg.logout()
        server.status(401)
        try await sync()
        XCTAssertEqual(server.requests.count, 2, "no anonymous registration of the old token")
        XCTAssertTrue(reg.isHeld)
        XCTAssertNil(reg.token)

        reg.setToken("tok") // the same token, delivered late
        XCTAssertTrue(reg.isHeld)
        XCTAssertFalse(reg.isPending)
        try await sync()
        XCTAssertEqual(server.requests.count, 2)

        reg.login(uid("bob", "hb"))
        XCTAssertFalse(reg.isHeld)
        try await sync()
        XCTAssertEqual(server.requests[2].user, "bob")

        // Bob's registration moved the token, so his logout works as usual.
        reg.logout()
        XCTAssertFalse(reg.isHeld)
        try await sync()
        XCTAssertEqual(server.requests[3].user, "bob")
        XCTAssertEqual(server.requests[3].path, "/v1/client/devices:deactivate")
        XCTAssertNil(server.requests[4].user)
        XCTAssertFalse(reg.isPending)
    }

    func testALoginAndLogoutBeforeTheSyncStaysHeld() async throws {
        try await registered()
        reg.logout()
        server.status(401)
        try await sync()
        reg.login(uid("bob", "hb"))
        reg.setToken("tok")
        reg.logout()
        XCTAssertTrue(reg.isHeld)
        try await sync()
        XCTAssertEqual(server.requests.count, 2)
    }

    func testADifferentTokenEndsTheHold() async throws {
        try await registered()
        reg.logout()
        server.status(401)
        try await sync()
        reg.setToken("tok2")
        XCTAssertFalse(reg.isHeld)
        try await sync()
        XCTAssertEqual(server.requests[2].body["token"] as? String, "tok2")
        XCTAssertNil(server.requests[2].user)
        XCTAssertFalse(reg.isPending)
    }

    func testReLoginWithARotatedHashIsUsedForLogout() async throws {
        try await registered("alice", "old")
        reg.login(uid("alice", "new"))
        XCTAssertFalse(reg.isPending)
        reg.logout()
        try await sync()
        XCTAssertEqual(server.requests[1].hash, "new")
    }

    func testARotatedHashDuringAnInFlightSyncIsUsedForLogout() async throws {
        reg.setToken("tok")
        reg.login(uid("alice", "old"))
        server.onRequest = { [reg] s in if s.hash == "old" { reg!.login(uid("alice", "new")) } }
        try await sync()
        reg.logout()
        try await sync()
        XCTAssertEqual(server.requests[1].hash, "new")
    }

    func testFailedAnonymousRegistrationAfterLogoutIsRetried() async throws {
        try await registered()
        reg.logout()
        server.ok()
        server.status(503)
        await assertRetryable { try await self.sync() }
        XCTAssertTrue(reg.isPending)
        try await sync()
        XCTAssertEqual(server.requests[3].path, "/v1/client/devices")
        XCTAssertNil(server.requests[3].user)
        XCTAssertFalse(reg.isPending)
    }

    // The server may have committed a registration whose answer never came.
    func testALogoutAfterALostAnswerStillFreesTheDevice() async throws {
        reg.setToken("tok")
        reg.login(uid("alice", "ha"))
        server.answer(.init(unreachable: true))
        await assertRetryable { try await self.sync() }
        reg.logout()
        try await sync()
        XCTAssertEqual(server.requests[1].path, "/v1/client/devices:deactivate")
        XCTAssertEqual(server.requests[1].user, "alice")
        XCTAssertNil(server.requests[2].user)
        XCTAssertFalse(reg.isPending)
    }

    func testALostLoginAfterAnAnonymousStartStillFreesTheDevice() async throws {
        reg.setToken("tok")
        try await sync()
        reg.login(uid("bob", "hb"))
        server.answer(.init(unreachable: true))
        await assertRetryable { try await self.sync() }
        reg.logout()
        try await sync()
        XCTAssertEqual(server.requests[2].path, "/v1/client/devices:deactivate")
        XCTAssertEqual(server.requests[2].user, "bob")
        XCTAssertNil(server.requests[3].user)
        XCTAssertFalse(reg.isPending)
    }

    func testALostLogoutThenTheSameUserRegistersAgain() async throws {
        try await registered()
        reg.logout()
        server.answer(.init(unreachable: true))
        await assertRetryable { try await self.sync() }
        reg.login(uid("alice", "ha"))
        try await sync()
        XCTAssertEqual(server.requests.count, 3)
        XCTAssertEqual(server.requests[2].path, "/v1/client/devices")
        XCTAssertEqual(server.requests[2].user, "alice")
        XCTAssertFalse(reg.isPending)
    }

    func testARefusedLoginOwnsNothing() async throws {
        reg.setToken("tok")
        try await sync()
        reg.login(uid("bob", "wrong"))
        server.status(401)
        try await sync()
        reg.logout()
        try await sync()
        XCTAssertEqual(server.requests.map(\.path), Array(repeating: "/v1/client/devices", count: 3))
        XCTAssertNil(server.requests[2].user)
        XCTAssertFalse(reg.isHeld)
        XCTAssertEqual(reg.token, "tok")
    }

    // The first answer was lost, so the refusal of the second says nothing about the first.
    func testARefusalAfterALostAnswerKeepsTheOwner() async throws {
        reg.setToken("tok")
        reg.login(uid("bob", "hb"))
        server.answer(.init(unreachable: true))
        await assertRetryable { try await self.sync() }
        server.status(401)
        try await sync()
        reg.logout()
        try await sync()
        XCTAssertEqual(server.requests[2].path, "/v1/client/devices:deactivate")
        XCTAssertEqual(server.requests[2].user, "bob")
    }

    func testAUserSwitchFreesThePreviousUsersDeviceFirst() async throws {
        try await registered()
        reg.logout()
        reg.login(uid("bob", "wrong"))
        server.ok()
        server.status(401)
        try await sync()
        XCTAssertEqual(server.requests[1].path, "/v1/client/devices:deactivate")
        XCTAssertEqual(server.requests[1].user, "alice")
        XCTAssertEqual(server.requests[2].user, "bob")
        XCTAssertFalse(reg.isHeld, "Alice's device is already free")
    }

    func testARefusedSwitchAndARefusedLoginHoldTheDevice() async throws {
        try await registered()
        reg.logout()
        reg.login(uid("bob", "wrong"))
        server.status(401)
        server.status(401)
        try await sync()
        XCTAssertEqual(server.requests.map(\.user), ["alice", "alice", "bob"])
        XCTAssertTrue(reg.isHeld, "the server still gives the token to Alice")
        try await sync()
        XCTAssertEqual(server.requests.count, 3)
        reg.login(uid("bob", "right"))
        XCTAssertFalse(reg.isHeld)
        try await sync()
        XCTAssertEqual(server.requests[3].hash, "right")
        XCTAssertFalse(reg.isPending)
    }

    func testALoginDuringARefusedLogoutKeepsItsToken() async throws {
        try await registered()
        reg.logout()
        server.status(401)
        server.onRequest = { [reg] s in if s.path.hasSuffix(":deactivate") { reg!.login(uid("bob", "hb")) } }
        try await sync()
        XCTAssertEqual(reg.token, "tok")
        XCTAssertEqual(server.requests.last?.user, "bob")
        XCTAssertFalse(reg.isPending)
    }

    func testANewTokenDuringARefusedLogoutIsRegistered() async throws {
        try await registered()
        reg.logout()
        server.status(401)
        server.onRequest = { [reg] s in if s.path.hasSuffix(":deactivate") { reg!.setToken("tok2") } }
        try await sync()
        XCTAssertEqual(server.requests.last?.body["token"] as? String, "tok2")
        XCTAssertFalse(reg.isPending)
        XCTAssertFalse(reg.isHeld)
    }

    func testInstallationIdIsStable() {
        XCTAssertEqual(reg.installationId, Registration(kv).installationId)
    }

    func testNothingIsSentWhileTheStateIsLocked() async throws {
        reg.setToken("tok")
        reg.queueOpen(nid1)
        kv.isReady = false
        try await sync()
        try await reg.flushOpens(client)
        XCTAssertTrue(server.requests.isEmpty)
    }

    func testOpensAreReportedOncePerNotification() async throws {
        XCTAssertTrue(reg.queueOpen(nid1))
        XCTAssertFalse(reg.queueOpen(nid1.uppercased()))
        try await reg.flushOpens(client)
        XCTAssertTrue(server.requests.isEmpty, "an open waits for the token")
        reg.setToken("tok")
        server.status(503)
        await assertRetryable { try await self.reg.flushOpens(self.client) }
        XCTAssertTrue(reg.hasQueuedOpens)
        try await reg.flushOpens(client)
        XCTAssertFalse(reg.hasQueuedOpens)
        XCTAssertEqual(server.requests.count, 2)
        XCTAssertEqual(server.requests[1].body["notificationId"] as? String, nid1)
        XCTAssertFalse(reg.queueOpen(nid1), "still remembered after it was sent")
    }

    func testARefusedOpenIsDroppedAndDoesNotBlockTheNext() async throws {
        reg.setToken("tok")
        reg.queueOpen(nid1)
        reg.queueOpen(nid2)
        server.status(400)
        try await reg.flushOpens(client)
        XCTAssertEqual(server.requests.map { $0.body["notificationId"] as? String }, [nid1, nid2])
        XCTAssertFalse(reg.hasQueuedOpens)
    }

    func testOpenListsAreBounded() {
        for i in 0..<120 { reg.queueOpen(String(format: "01930000-0000-7000-9000-%012d", i)) }
        let m = kv.snapshot()
        XCTAssertEqual(m["opens.recent"]?.split(separator: ",").count, Registration.maxOpens)
        XCTAssertEqual(m["opens.queue"]?.split(separator: ",").count, Registration.maxQueuedOpens)
    }

    func testOnlyWellFormedNotificationIdsCount() {
        XCTAssertEqual(Registration.notificationId(["rezify_nid": nid1]), nid1)
        XCTAssertNil(Registration.notificationId(["rezify_nid": "../../x"]))
        XCTAssertNil(Registration.notificationId(["rezify_nid": 7]))
        XCTAssertNil(Registration.notificationId(["other": nid1]))
    }
}
