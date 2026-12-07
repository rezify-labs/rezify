package io.github.rezifylabs.rezify

import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test

private class MapKV : KeyValue {
    val m = mutableMapOf<String, String>()
    override fun get(key: String) = m[key]
    override fun put(values: Map<String, String?>) = values.forEach { (k, v) -> if (v == null) m.remove(k) else m[k] = v }
    override fun getOrPut(key: String, make: () -> String) = m.getOrPut(key, make)
}

class RegistrationTest {
    private lateinit var server: MockWebServer
    private lateinit var client: RezifyClient
    private lateinit var kv: MapKV
    private lateinit var reg: Registration
    private var clock = 1_000_000_000_000L

    @Before fun start() {
        server = MockWebServer().apply { start() }
        client = RezifyClient(server.url("/").toString(), "pk_test_abc")
        kv = MapKV()
        reg = Registration(kv) { clock }
        reg.setAppVersion("1.0")
    }

    @After fun stop() = server.shutdown()

    private fun ok() = server.enqueue(MockResponse().setBody("{}"))
    private fun sync() = reg.sync(client, "Google")
    private fun next(): RecordedRequest = server.takeRequest()
    private fun RecordedRequest.user() = getHeader("X-Rezify-Subscriber-Id")

    @Test fun nothingIsSentWithoutAToken() {
        reg.login(Identity("alice", "h"))
        assertFalse(reg.pending())
        sync()
        assertEquals(0, server.requestCount)
    }

    @Test fun anonymousThenLoginThenNothingNew() {
        reg.setToken("tok")
        ok(); sync()
        assertNull(next().user())

        reg.login(Identity("alice", "ha"))
        assertTrue(reg.pending())
        ok(); sync()
        val r = next()
        assertEquals("/v1/client/devices", r.path)
        assertEquals("alice", r.user())

        sync() // already known: no call
        assertEquals(2, server.requestCount)
        assertFalse(reg.pending())
    }

    // The server prunes anonymous devices it has not seen for 180 days, so an unchanged
    // install registers again after 30.
    @Test fun registersAgainAfterThirtyDays() {
        reg.setToken("tok")
        ok(); sync(); next()
        clock += Registration.REFRESH_MS - 1
        assertFalse(reg.pending())
        sync()
        assertEquals(1, server.requestCount)
        clock += 2
        assertTrue(reg.pending())
        ok(); sync()
        assertEquals("/v1/client/devices", next().path)
        assertFalse(reg.pending())
        // State from an SDK that did not record when: refreshed once.
        kv.m.remove(Registration.K_SENT_AT)
        assertTrue(reg.pending())
    }

    @Test fun logoutDeactivatesAsTheUserThenRegistersAnonymously() {
        reg.setToken("tok")
        reg.login(Identity("alice", "ha"))
        ok(); sync(); next()

        reg.logout()
        assertNull(reg.identity)
        ok(); ok(); sync()
        val d = next()
        assertEquals("/v1/client/devices:deactivate", d.path)
        assertEquals("alice", d.user())
        assertEquals("ha", d.getHeader("X-Rezify-Subscriber-Hash"))
        assertEquals("tok", JSONObject(d.body.readUtf8()).getString("token"))
        val r = next()
        assertEquals("/v1/client/devices", r.path)
        assertNull(r.user())
        assertFalse(reg.pending())
    }

    // Alice is registered, Bob logs in and out before the sync runs: the server still holds
    // the device for Alice, so it is Alice's identity that deactivates it.
    @Test fun logoutUsesTheIdentityTheServerLastSaw() {
        reg.setToken("tok")
        reg.login(Identity("alice", "ha"))
        ok(); sync(); next()
        reg.login(Identity("bob", "hb"))
        reg.logout()
        ok(); ok(); sync()
        assertEquals("alice", next().user())
        assertNull(next().user())
    }

    // The user logs out while the sync that registers them is on the wire: the next sync
    // must still free the device, or it would stay with that user.
    @Test fun logoutDuringAnInFlightSyncStillFreesTheDevice() {
        reg.setToken("tok")
        reg.login(Identity("alice", "ha"))
        server.dispatcher = object : okhttp3.mockwebserver.Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                if (request.path == "/v1/client/devices" && request.user() == "alice") reg.logout()
                return MockResponse().setBody("{}")
            }
        }
        sync()
        assertEquals("alice", next().user())
        assertTrue("the logout is still pending", reg.pending())
        sync()
        val d = next()
        assertEquals("/v1/client/devices:deactivate", d.path)
        assertEquals("alice", d.user())
        assertNull(next().user())
        assertFalse(reg.pending())
    }

    @Test fun logoutWhenNeverRegisteredOnlyRegistersAnonymously() {
        reg.login(Identity("alice", "ha"))
        reg.logout()
        reg.setToken("tok")
        ok(); sync()
        val r = next()
        assertEquals("/v1/client/devices", r.path)
        assertNull(r.user())
        assertEquals(1, server.requestCount)
    }

    @Test fun newTokenOrAppVersionReRegisters() {
        reg.setToken("tok")
        ok(); sync(); next()
        reg.setToken("tok2")
        ok(); sync()
        assertEquals("tok2", JSONObject(next().body.readUtf8()).getString("token"))
        reg.setAppVersion("1.1")
        ok(); sync()
        assertEquals("1.1", JSONObject(next().body.readUtf8()).getString("appVersion"))
    }

    @Test fun retryableFailureKeepsTheWorkPending() {
        reg.setToken("tok")
        server.enqueue(MockResponse().setResponseCode(503))
        try {
            sync()
            fail("expected a retryable failure")
        } catch (e: RezifyException) {
            assertTrue(e.retryable)
        }
        assertTrue(reg.pending())
        ok(); sync()
        assertFalse(reg.pending())
    }

    // An anonymous registration would not free a device the server still gives to Alice
    // (the server answers 200 and changes nothing), so a refused deactivation retires the
    // token: the worker deletes it at FCM and the new token is registered anonymously.
    @Test fun refusedDeactivationRetiresTheToken() {
        reg.setToken("tok")
        reg.login(Identity("alice", "ha"))
        ok(); sync(); next()
        reg.logout()
        server.enqueue(MockResponse().setResponseCode(401))
        sync()
        assertEquals("/v1/client/devices:deactivate", next().path)
        assertEquals("no anonymous registration of the old token", 2, server.requestCount)
        assertTrue(reg.rotateToken)
        assertNull(reg.token)
        reg.setToken("tok") // the old token arriving late is ignored
        assertTrue(reg.rotateToken)
        reg.setToken("tok2")
        assertFalse(reg.rotateToken)
        ok(); sync()
        val r = next()
        assertEquals("tok2", JSONObject(r.body.readUtf8()).getString("token"))
        assertNull(r.user())
        assertFalse(reg.pending())
    }

    // U1 logs out offline, U2 logs in offline, then U2 logs out: the server only ever saw
    // U1, so the one sync deactivates as U1. Nothing pending is lost.
    @Test fun offlineLogoutLoginLogoutDeactivatesTheUserTheServerSaw() {
        reg.setToken("tok")
        reg.login(Identity("u1", "h1"))
        ok(); sync(); next()
        reg.logout()
        reg.login(Identity("u2", "h2"))
        reg.logout()
        ok(); ok(); sync()
        val d = next()
        assertEquals("/v1/client/devices:deactivate", d.path)
        assertEquals("u1", d.user())
        assertNull(next().user())
        assertFalse(reg.pending())
    }

    @Test fun reLoginWithARotatedHashIsUsedForLogout() {
        reg.setToken("tok")
        reg.login(Identity("alice", "old"))
        ok(); sync(); next()
        reg.login(Identity("alice", "new")) // nothing to send, but logout needs the new hash
        assertFalse(reg.pending())
        reg.logout()
        ok(); ok(); sync()
        assertEquals("new", next().getHeader("X-Rezify-Subscriber-Hash"))
    }

    @Test fun failedAnonymousRegistrationAfterLogoutIsRetried() {
        reg.setToken("tok")
        reg.login(Identity("alice", "ha"))
        ok(); sync(); next()
        reg.logout()
        ok()
        server.enqueue(MockResponse().setResponseCode(503))
        try {
            sync()
            fail("expected a retryable failure")
        } catch (e: RezifyException) {
            assertTrue(e.retryable)
        }
        next(); next()
        assertTrue(reg.pending())
        ok(); sync()
        val r = next()
        assertEquals("/v1/client/devices", r.path)
        assertNull(r.user())
        assertFalse(reg.pending())
    }

    // A worker or a token can start the process before init (Flutter, React Native).
    @Test fun serverIsRememberedAndAnotherEnvironmentStartsClean() {
        assertNull(reg.server)
        reg.setServer("pk_test_abc", "https://a.example.com")
        assertEquals("pk_test_abc" to "https://a.example.com", Registration(kv).server)
        reg.setToken("tok")
        reg.login(Identity("alice", "ha"))
        ok(); sync(); next()
        reg.setServer("pk_test_abc", "https://b.example.com")
        assertFalse("the same environment, moved", reg.pending())
        assertEquals("alice", reg.identity?.externalId)
        reg.setServer("pk_live_abc", "https://b.example.com")
        assertTrue("another environment", reg.pending())
        assertNull("its hash is another one", reg.identity)
        ok(); sync()
        assertEquals("/v1/client/devices", next().path)
    }

    @Test fun aMovedServerKeepsThePendingLogout() {
        reg.setServer("pk_test_abc", "https://a.example.com")
        reg.setToken("tok")
        reg.login(Identity("alice", "ha"))
        ok(); sync(); next()
        reg.logout()
        reg.setServer("pk_test_abc", "https://a.example.com/")
        ok(); ok(); sync()
        assertEquals("/v1/client/devices:deactivate", next().path)
    }

    // The server may have committed a registration whose answer never came.
    @Test fun aLogoutAfterALostAnswerStillFreesTheDevice() {
        reg.setToken("tok")
        reg.login(Identity("alice", "ha"))
        server.enqueue(MockResponse().setResponseCode(503))
        assertThrows(RezifyException::class.java) { sync() }
        next()
        reg.logout()
        ok(); ok(); sync()
        val d = next()
        assertEquals("/v1/client/devices:deactivate", d.path)
        assertEquals("alice", d.user())
        assertNull(next().user())
        assertFalse(reg.pending())
    }

    @Test fun aLostLoginAfterAnAnonymousStartStillFreesTheDevice() {
        reg.setToken("tok")
        ok(); sync(); next()
        reg.login(Identity("bob", "hb"))
        server.enqueue(MockResponse().setResponseCode(503))
        assertThrows(RezifyException::class.java) { sync() }
        next()
        reg.logout()
        assertTrue(reg.pending())
        ok(); ok(); sync()
        val d = next()
        assertEquals("/v1/client/devices:deactivate", d.path)
        assertEquals("bob", d.user())
        assertNull(next().user())
        assertFalse(reg.pending())
    }

    @Test fun aLostLogoutThenTheSameUserRegistersAgain() {
        reg.setToken("tok")
        reg.login(Identity("alice", "ha"))
        ok(); sync(); next()
        reg.logout()
        server.enqueue(MockResponse().setResponseCode(503))
        assertThrows(RezifyException::class.java) { sync() }
        next()
        reg.login(Identity("alice", "ha"))
        assertTrue(reg.pending())
        ok(); sync()
        val r = next()
        assertEquals("/v1/client/devices", r.path)
        assertEquals("alice", r.user())
        assertFalse(reg.pending())
    }

    @Test fun aRefusedLoginOwnsNothing() {
        reg.setToken("tok")
        ok(); sync(); next()
        reg.login(Identity("bob", "wrong"))
        server.enqueue(MockResponse().setResponseCode(401))
        sync(); next()
        reg.logout()
        ok(); sync()
        val r = next()
        assertEquals("/v1/client/devices", r.path)
        assertNull(r.user())
        assertFalse(reg.rotateToken)
        assertEquals("tok", reg.token)
    }

    // The first answer was lost, so the refusal of the second says nothing about the first.
    @Test fun aRefusalAfterALostAnswerKeepsTheOwner() {
        reg.setToken("tok")
        reg.login(Identity("bob", "hb"))
        server.enqueue(MockResponse().setResponseCode(503))
        assertThrows(RezifyException::class.java) { sync() }
        next()
        server.enqueue(MockResponse().setResponseCode(401))
        sync(); next()
        reg.logout()
        ok(); ok(); sync()
        val d = next()
        assertEquals("/v1/client/devices:deactivate", d.path)
        assertEquals("bob", d.user())
    }

    @Test fun aUserSwitchFreesThePreviousUsersDeviceFirst() {
        reg.setToken("tok")
        reg.login(Identity("alice", "ha"))
        ok(); sync(); next()
        reg.logout()
        reg.login(Identity("bob", "wrong"))
        ok()
        server.enqueue(MockResponse().setResponseCode(401))
        sync()
        val d = next()
        assertEquals("/v1/client/devices:deactivate", d.path)
        assertEquals("alice", d.user())
        assertEquals("bob", next().user())
    }

    @Test fun aRefusedSwitchRetiresTheToken() {
        reg.setToken("tok")
        reg.login(Identity("alice", "ha"))
        ok(); sync(); next()
        reg.login(Identity("bob", "hb"))
        server.enqueue(MockResponse().setResponseCode(401))
        sync(); next()
        assertTrue(reg.rotateToken)
        assertNull(reg.token)
        reg.setToken("tok2")
        ok(); sync()
        val r = next()
        assertEquals("bob", r.user())
        assertEquals("tok2", JSONObject(r.body.readUtf8()).getString("token"))
        assertFalse(reg.pending())
    }

    @Test fun stateFromBeforeTheOwnerWasRecordedStillLogsOut() {
        kv.put(mapOf("token" to "tok", "sent.token" to "tok", "sent.id" to "alice", "sent.hash" to "ha", "sent.version" to "1.0"))
        ok(); ok(); sync()
        assertEquals("alice", next().user())
        assertNull(next().user())
    }

    // An install from before the server was remembered does not register again.
    @Test fun rememberingTheServerForTheFirstTimeChangesNothing() {
        reg.setToken("tok")
        ok(); sync(); next()
        reg.setServer("pk_test_abc", "https://a.example.com")
        assertFalse(reg.pending())
    }

    @Test fun installationIdIsStable() {
        val id = reg.installationId
        assertNotNull(id)
        assertEquals(id, Registration(kv).installationId)
    }

    @Test fun opensAreReportedOncePerNotification() {
        val nid = "01930000-0000-7000-8000-000000000000"
        assertTrue(reg.firstOpen(nid))
        assertFalse(reg.firstOpen(nid))
        repeat(Registration.MAX_OPENS) { reg.firstOpen("01930000-0000-7000-9000-%012d".format(it)) }
        assertTrue("the oldest open is forgotten after ${Registration.MAX_OPENS}", reg.firstOpen(nid))
    }

    @Test fun onlyWellFormedNotificationIdsCount() {
        assertEquals("01930000-0000-7000-8000-000000000000", Registration.notificationId(mapOf("rezify_nid" to "01930000-0000-7000-8000-000000000000")))
        assertNull(Registration.notificationId(mapOf("rezify_nid" to "../../x")))
        assertNull(Registration.notificationId(mapOf("other" to "01930000-0000-7000-8000-000000000000")))
    }

    @Test fun oemAdviceCoversTheBigKillers() {
        for (m in listOf("Xiaomi", "redmi", "OPPO", "realme", "OnePlus", "vivo", "HUAWEI", "HONOR", "samsung")) {
            assertNotNull(m, Oem.advice(m))
        }
        assertNull(Oem.advice("Google"))
    }
}
