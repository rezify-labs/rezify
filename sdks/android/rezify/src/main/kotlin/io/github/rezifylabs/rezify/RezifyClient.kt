package io.github.rezifylabs.rezify

import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.net.HttpURLConnection
import java.net.URL

/** A logged-in user: the external id and the hash the app's backend computed for it. */
data class Identity(val externalId: String, val hash: String) {
    init {
        require(externalId.isNotEmpty() && externalId.length <= 255) { "externalId must be 1 to 255 characters" }
        require(hash.isNotEmpty()) { "hash is required" }
    }

    // The hash proves the identity; keep it out of logs and crash reports.
    override fun toString() = "Identity(externalId=$externalId)"
}

/** One opt-out or opt-in for a workflow category on the push channel. */
data class Preference(val category: String, val enabled: Boolean)

/** Bulk notifications wait outside this window, in [timezone] (an IANA name such as "Asia/Dhaka"). */
data class QuietHours(val startMinute: Int, val endMinute: Int, val timezone: String = "") {
    init {
        require(startMinute in 0..1439 && endMinute in 0..1439 && startMinute != endMinute) {
            "quiet hours are minutes after midnight, 0 to 1439, and start must differ from end"
        }
    }
}

data class Preferences(val preferences: List<Preference>, val quietHours: QuietHours?)

/**
 * A failed Rezify call. [status] is the HTTP status, 0 when the server was not reached.
 * [retryAfterSeconds] is set when the server asked the app to slow down.
 */
class RezifyException(
    val status: Int,
    message: String,
    val retryAfterSeconds: Long? = null,
    cause: Throwable? = null,
) : Exception(message, cause) {
    /** Worth retrying later: no network, a server error or a rate limit. */
    val retryable: Boolean get() = status == 0 || status == 429 || status >= 500
}

/** The client API (spec 9.4): the app key names the environment, the identity is optional. */
internal class RezifyClient(
    baseUrl: String,
    private val appKey: String,
    private val userAgent: String = "rezify-android/${BuildConfig.SDK_VERSION}",
    private val timeoutMs: Int = 15_000,
) {
    private val base = baseUrl.trimEnd('/')

    init {
        require(appKey.startsWith("pk_live_") || appKey.startsWith("pk_test_")) {
            "appKey must be the environment's public key (pk_live_... or pk_test_...)"
        }
        require(base.startsWith("https://") || (base.startsWith("http://") && appKey.startsWith("pk_test_"))) {
            "baseUrl must be https (plain http only with a development pk_test_ key)"
        }
    }

    fun registerDevice(
        identity: Identity?,
        token: String,
        appVersion: String,
        manufacturer: String,
        installationId: String,
    ) {
        val body = JSONObject()
            .put("platform", "PLATFORM_ANDROID")
            .put("provider", "PROVIDER_FCM")
            .put("token", token)
            .put("appVersion", appVersion.take(64))
            .put("manufacturer", manufacturer.take(64))
            .put("installationId", installationId)
        call("POST", "/v1/client/devices", identity, body)
    }

    fun deactivateDevice(identity: Identity?, token: String) {
        call("POST", "/v1/client/devices:deactivate", identity, JSONObject().put("provider", "PROVIDER_FCM").put("token", token))
    }

    fun reportOpened(token: String, notificationId: String) {
        val body = JSONObject().put("notificationId", notificationId).put("provider", "PROVIDER_FCM").put("token", token)
        call("POST", "/v1/client/opens", null, body)
    }

    fun getPreferences(identity: Identity): Preferences {
        val o = call("GET", "/v1/client/preferences", identity, null)
        val list = o.optJSONArray("preferences") ?: JSONArray()
        val prefs = (0 until list.length()).map {
            val p = list.getJSONObject(it)
            Preference(p.optString("category"), p.optBoolean("enabled"))
        }
        val qh = o.optJSONObject("quietHours")?.let {
            QuietHours(it.optInt("startMinute"), it.optInt("endMinute"), it.optString("timezone"))
        }
        return Preferences(prefs, qh)
    }

    fun setPreferences(identity: Identity, preferences: List<Preference>, quietHours: QuietHours?, clearQuietHours: Boolean) {
        val list = JSONArray()
        preferences.forEach {
            list.put(JSONObject().put("category", it.category).put("channel", "CHANNEL_PUSH").put("enabled", it.enabled))
        }
        val body = JSONObject().put("preferences", list)
        quietHours?.let {
            body.put("quietHours", JSONObject().put("startMinute", it.startMinute).put("endMinute", it.endMinute).put("timezone", it.timezone))
        }
        if (clearQuietHours) body.put("clearQuietHours", true)
        call("PUT", "/v1/client/preferences", identity, body)
    }

    private fun call(method: String, path: String, identity: Identity?, body: JSONObject?): JSONObject {
        val conn = try {
            URL(base + path).openConnection() as HttpURLConnection
        } catch (e: IOException) {
            throw RezifyException(0, "could not reach Rezify", cause = e)
        }
        try {
            conn.requestMethod = method
            conn.connectTimeout = timeoutMs
            conn.readTimeout = timeoutMs
            conn.instanceFollowRedirects = false // a redirect would resend the hash elsewhere
            conn.setRequestProperty("Accept", "application/json")
            conn.setRequestProperty("User-Agent", userAgent)
            conn.setRequestProperty("X-Rezify-App-Key", appKey)
            identity?.let {
                conn.setRequestProperty("X-Rezify-Subscriber-Id", it.externalId)
                conn.setRequestProperty("X-Rezify-Subscriber-Hash", it.hash)
            }
            if (body != null) {
                val bytes = body.toString().toByteArray(Charsets.UTF_8)
                conn.doOutput = true
                conn.setRequestProperty("Content-Type", "application/json")
                conn.setFixedLengthStreamingMode(bytes.size)
                conn.outputStream.use { it.write(bytes) }
            }
            val status = conn.responseCode
            val text = (if (status in 200..299) conn.inputStream else conn.errorStream)
                ?.bufferedReader(Charsets.UTF_8)?.use { it.readText() }.orEmpty()
            if (status !in 200..299) {
                val msg = runCatching { JSONObject(text).optString("message") }.getOrNull().orEmpty()
                val retry = conn.getHeaderField("Retry-After")?.trim()?.toLongOrNull()
                throw RezifyException(status, msg.ifEmpty { "Rezify answered $status" }.take(300), retry)
            }
            return if (text.isBlank()) JSONObject() else JSONObject(text)
        } catch (e: org.json.JSONException) {
            // A 2xx that is not JSON is something in the way (a captive portal, say).
            throw RezifyException(0, "unexpected answer from the server", cause = e)
        } catch (e: IOException) {
            throw RezifyException(0, "could not reach Rezify", cause = e)
        } finally {
            conn.disconnect()
        }
    }
}
