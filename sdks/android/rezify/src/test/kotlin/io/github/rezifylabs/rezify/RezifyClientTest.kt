package io.github.rezifylabs.rezify

import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test

class RezifyClientTest {
    private lateinit var server: MockWebServer
    private lateinit var client: RezifyClient
    private val alice = Identity("alice", "a1b2c3")

    @Before fun start() {
        server = MockWebServer().apply { start() }
        client = RezifyClient(server.url("/").toString(), "pk_test_abc")
    }

    @After fun stop() = server.shutdown()

    @Test fun registerSendsKeyIdentityAndBody() {
        server.enqueue(MockResponse().setBody("{}"))
        client.registerDevice(alice, "tok-1", "1.2.3", "Xiaomi", "inst-1")
        val r = server.takeRequest()
        assertEquals("POST", r.method)
        assertEquals("/v1/client/devices", r.path)
        assertEquals("pk_test_abc", r.getHeader("X-Rezify-App-Key"))
        assertEquals("alice", r.getHeader("X-Rezify-Subscriber-Id"))
        assertEquals("a1b2c3", r.getHeader("X-Rezify-Subscriber-Hash"))
        val b = JSONObject(r.body.readUtf8())
        assertEquals("PLATFORM_ANDROID", b.getString("platform"))
        assertEquals("PROVIDER_FCM", b.getString("provider"))
        assertEquals("tok-1", b.getString("token"))
        assertEquals("1.2.3", b.getString("appVersion"))
        assertEquals("Xiaomi", b.getString("manufacturer"))
        assertEquals("inst-1", b.getString("installationId"))
    }

    @Test fun anonymousCallsSendNoSubscriberHeaders() {
        server.enqueue(MockResponse().setBody("{}"))
        client.reportOpened("tok-1", "01930000-0000-7000-8000-000000000000")
        val r = server.takeRequest()
        assertEquals("/v1/client/opens", r.path)
        assertNull(r.getHeader("X-Rezify-Subscriber-Id"))
        assertNull(r.getHeader("X-Rezify-Subscriber-Hash"))
        val b = JSONObject(r.body.readUtf8())
        assertEquals("01930000-0000-7000-8000-000000000000", b.getString("notificationId"))
        assertEquals("PROVIDER_FCM", b.getString("provider"))
    }

    @Test fun preferencesRoundTrip() {
        server.enqueue(MockResponse().setBody(
            """{"preferences":[{"category":"marketing","channel":"CHANNEL_PUSH","enabled":false}],
               "quietHours":{"startMinute":1320,"endMinute":420,"timezone":"Asia/Dhaka"}}""",
        ))
        val p = client.getPreferences(alice)
        assertEquals(listOf(Preference("marketing", false)), p.preferences)
        assertEquals(QuietHours(1320, 420, "Asia/Dhaka"), p.quietHours)
        assertEquals("GET", server.takeRequest().method)

        server.enqueue(MockResponse().setBody("{}"))
        client.setPreferences(alice, listOf(Preference("news", true)), null, clearQuietHours = true)
        val r = server.takeRequest()
        assertEquals("PUT", r.method)
        val b = JSONObject(r.body.readUtf8())
        assertEquals("CHANNEL_PUSH", b.getJSONArray("preferences").getJSONObject(0).getString("channel"))
        assertTrue(b.getBoolean("clearQuietHours"))
        assertFalse(b.has("quietHours"))
    }

    @Test fun errorsCarryStatusMessageAndRetryAfter() {
        server.enqueue(MockResponse().setResponseCode(429).setHeader("Retry-After", "7").setBody("""{"code":"resource_exhausted","message":"too many requests"}"""))
        val e = expectFailure { client.reportOpened("t", "01930000-0000-7000-8000-000000000000") }
        assertEquals(429, e.status)
        assertEquals(7L, e.retryAfterSeconds)
        assertEquals("too many requests", e.message)
        assertTrue(e.retryable)

        server.enqueue(MockResponse().setResponseCode(401).setBody("""{"code":"unauthenticated","message":"invalid credentials"}"""))
        assertFalse(expectFailure { client.getPreferences(alice) }.retryable)

        server.enqueue(MockResponse().setResponseCode(503).setBody("not json"))
        val e5 = expectFailure { client.deactivateDevice(alice, "t") }
        assertEquals("Rezify answered 503", e5.message)
        assertTrue(e5.retryable)
    }

    @Test fun unreachableServerIsRetryable() {
        server.shutdown()
        val e = expectFailure { client.registerDevice(null, "t", "", "", "i") }
        assertEquals(0, e.status)
        assertTrue(e.retryable)
    }

    @Test fun redirectsAreNotFollowed() {
        server.enqueue(MockResponse().setResponseCode(307).setHeader("Location", "http://elsewhere.invalid/"))
        assertEquals(307, expectFailure { client.getPreferences(alice) }.status)
        assertEquals(1, server.requestCount)
    }

    @Test fun aNonJsonSuccessIsRetryable() {
        server.enqueue(MockResponse().setBody("<html>sign in to the wifi</html>"))
        val e = expectFailure { client.getPreferences(alice) }
        assertEquals(0, e.status)
        assertTrue(e.retryable)
    }

    @Test fun badSettingsAreRefusedEarly() {
        try {
            RezifyClient("http://push.example.com", "pk_live_abc")
            fail("a production key over plain http")
        } catch (_: IllegalArgumentException) {
        }
        RezifyClient("https://push.example.com", "pk_live_abc")
        for (key in listOf("rzf_live_secret", "")) {
            try {
                RezifyClient(server.url("/").toString(), key)
                fail("accepted app key $key")
            } catch (_: IllegalArgumentException) {
            }
        }
        try {
            QuietHours(60, 60)
            fail("accepted equal start and end")
        } catch (_: IllegalArgumentException) {
        }
    }

    @Test fun identityToStringHidesTheHash() {
        assertFalse(alice.toString().contains("a1b2c3"))
    }

    private fun expectFailure(block: () -> Unit): RezifyException {
        try {
            block()
        } catch (e: RezifyException) {
            return e
        }
        fail("expected RezifyException")
        throw AssertionError()
    }
}
