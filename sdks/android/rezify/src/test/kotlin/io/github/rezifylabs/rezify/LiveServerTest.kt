package io.github.rezifylabs.rezify

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assume.assumeTrue
import org.junit.Test
import java.util.UUID
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec

/**
 * Runs the SDK against a real Rezify (dev/up.sh), so the requests it builds are the ones
 * the server accepts. Skipped unless these are set (development environment):
 *   REZIFY_LIVE_URL=http://127.0.0.1:8080 REZIFY_LIVE_APP_KEY=pk_test_... REZIFY_LIVE_IDV_SECRET=rzf_idv_...
 * sdks/android/live-test.sh sets them from the dev stack.
 */
class LiveServerTest {
    private val url = System.getenv("REZIFY_LIVE_URL").orEmpty()
    private val key = System.getenv("REZIFY_LIVE_APP_KEY").orEmpty()
    private val secret = System.getenv("REZIFY_LIVE_IDV_SECRET").orEmpty()

    private fun sign(id: String): String {
        val mac = Mac.getInstance("HmacSHA256").apply { init(SecretKeySpec(secret.toByteArray(), "HmacSHA256")) }
        return mac.doFinal(id.toByteArray()).joinToString("") { "%02x".format(it) }
    }

    private fun uuidV7(): String {
        val ms = System.currentTimeMillis()
        val r = UUID.randomUUID()
        val msb = (ms shl 16) or 0x7000L or (r.mostSignificantBits and 0x0FFFL)
        val lsb = (r.leastSignificantBits and 0x3FFFFFFFFFFFFFFFL) or Long.MIN_VALUE
        return UUID(msb, lsb).toString()
    }

    @Test fun theServerAcceptsWhatTheSdkSends() {
        assumeTrue("set REZIFY_LIVE_URL, REZIFY_LIVE_APP_KEY and REZIFY_LIVE_IDV_SECRET", url.isNotEmpty() && key.isNotEmpty() && secret.isNotEmpty())
        val client = RezifyClient(url, key)
        val user = "sdk-live-" + UUID.randomUUID()
        val token = "fake-fcm-" + UUID.randomUUID()
        val me = Identity(user, sign(user))

        // Anonymous, then logged in, through the same state machine the app uses.
        val kv = object : KeyValue {
            val m = mutableMapOf<String, String>()
            override fun get(key: String) = m[key]
            override fun put(values: Map<String, String?>) = values.forEach { (k, v) -> if (v == null) m.remove(k) else m[k] = v }
            override fun getOrPut(key: String, make: () -> String) = m.getOrPut(key, make)
        }
        val reg = Registration(kv).apply { setAppVersion("0.1.0-live"); setToken(token) }
        reg.sync(client, "Google")
        reg.login(me)
        reg.sync(client, "Google")
        assertFalse(reg.pending())

        client.setPreferences(me, listOf(Preference("marketing", false)), QuietHours(1320, 420, "Asia/Dhaka"), clearQuietHours = false)
        val got = client.getPreferences(me)
        assertEquals(listOf(Preference("marketing", false)), got.preferences)
        assertEquals(QuietHours(1320, 420, "Asia/Dhaka"), got.quietHours)
        client.setPreferences(me, emptyList(), null, clearQuietHours = true)
        assertEquals(null, client.getPreferences(me).quietHours)

        // The answer is {} whether or not an open was recorded.
        client.reportOpened(token, uuidV7())

        reg.logout()
        reg.sync(client, "Google")
        assertFalse(reg.pending())

        val wrong = try {
            client.getPreferences(Identity(user, sign("someone-else")))
            null
        } catch (e: RezifyException) {
            e
        }
        assertEquals(401, wrong?.status)
        assertFalse(wrong!!.retryable)
    }
}
