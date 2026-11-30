package io.github.rezifylabs.rezify

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.suspendCancellableCoroutine
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.net.HttpURLConnection
import java.net.URL
import java.net.URLEncoder
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException

/** A logged-in user: the external id and the hash the app's backend computed for it. */
data class Identity(val externalId: String, val hash: String) {
    init {
        require(externalId.isNotEmpty() && externalId.length <= 255) { "externalId must be 1 to 255 characters" }
        require(hash.isNotEmpty()) { "hash is required" }
        // Both travel in HTTP headers. The message must not name the hash.
        require((externalId + hash).none { it.code < 0x20 || it.code == 0x7F }) { "externalId and hash must not hold control characters (a line break, say)" }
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
    /** The server sends something on a stream every 25 s. */
    private val silenceMs: Int = 60_000,
) : InboxApi {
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

    override fun listInbox(who: Identity, view: InboxView, pageSize: Int, pageToken: String): InboxPage {
        val token = if (pageToken.isEmpty()) "" else "&pageToken=" + URLEncoder.encode(pageToken, "UTF-8")
        val which = if (view == InboxView.INBOX) "" else "&view=INBOX_VIEW_$view"
        val o = call("GET", "/v1/client/inbox?pageSize=$pageSize$which$token", who, null)
        val list = o.optJSONArray("items") ?: JSONArray()
        val items = (0 until list.length()).map {
            val i = list.getJSONObject(it)
            val d = i.optJSONObject("data") ?: JSONObject()
            InboxItem(
                notificationId = i.optString("notificationId"),
                title = i.optString("title"),
                body = i.optString("body"),
                imageUrl = i.optString("imageUrl"),
                data = d.keys().asSequence().associateWith { k -> d.optString(k) },
                category = i.optString("category"),
                createdAt = i.optString("createdAt"),
                read = i.optBoolean("read"),
                archived = i.optBoolean("archived"),
            )
        }
        return InboxPage(items, o.optString("nextPageToken"), o.optInt("unread"))
    }

    override fun updateInbox(who: Identity, notificationIds: List<String>, action: InboxAction): Int {
        val body = JSONObject().put("notificationIds", JSONArray(notificationIds)).put("action", "INBOX_ACTION_$action")
        return call("POST", "/v1/client/inbox:update", who, body).optInt("unread")
    }

    override fun markAllInboxRead(who: Identity, before: String): Int =
        call("POST", "/v1/client/inbox:readAll", who, JSONObject().put("before", before)).optInt("unread")

    /** Blocks an IO thread while the stream lasts; a cancel closes the connection under it. */
    override suspend fun inboxStream(who: Identity, onEvent: (event: String, data: String) -> Unit) =
        suspendCancellableCoroutine { k ->
            // Not the caller's thread, and not a coroutine: the read cannot be interrupted.
            Dispatchers.IO.dispatch(k.context) {
                if (!k.isActive) return@dispatch
                val conn = try {
                    open("GET", "/v1/client/inbox/stream", who)
                } catch (e: Exception) {
                    k.resumeWithException(e as? RezifyException ?: RezifyException(0, "could not reach Rezify"))
                    return@dispatch
                }
                k.invokeOnCancellation { Dispatchers.IO.dispatch(k.context) { conn.disconnect() } }
                val end = runCatching { readStream(conn, { k.isActive }, onEvent) }
                conn.disconnect()
                end.fold({ k.resume(Unit) }, {
                    k.resumeWithException(it as? RezifyException ?: RezifyException(0, "the stream failed", cause = it))
                })
            }
        }

    // A disconnect while it connects does nothing, so [active] is asked on every line too.
    private fun readStream(conn: HttpURLConnection, active: () -> Boolean, onEvent: (String, String) -> Unit) {
        conn.readTimeout = silenceMs
        conn.setRequestProperty("Accept", "text/event-stream")
        conn.setRequestProperty("Accept-Encoding", "identity") // compression would hold events back
        conn.setRequestProperty("Cache-Control", "no-store")
        val status = conn.responseCode
        if (!active()) return
        if (status !in 200..299) throw refused(conn, status)
        // A page from a proxy or a captive portal is not a stream, whatever its status.
        if (conn.contentType?.startsWith("text/event-stream") != true) throw RezifyException(404, "no event stream here")
        var event = ""
        val line = StringBuilder()
        conn.inputStream.bufferedReader(Charsets.UTF_8).use { r ->
            while (true) {
                val c = r.read()
                if (c < 0) return
                if (c != '\n'.code) {
                    if (line.length >= MAX_LINE) throw RezifyException(0, "not an event stream")
                    line.append(c.toChar())
                    continue
                }
                val l = line.toString().removeSuffix("\r")
                line.setLength(0)
                if (!active()) return
                when {
                    l.isEmpty() -> event = ""
                    l.startsWith("event:") -> event = l.substring(6).trim()
                    l.startsWith("data:") -> {
                        onEvent(event, l.substring(5).trim())
                        if (event == "replaced") return
                    }
                }
            }
        }
    }

    private fun open(method: String, path: String, identity: Identity?): HttpURLConnection {
        val conn = URL(base + path).openConnection() as HttpURLConnection
        try {
            prepare(conn, method, identity)
        } catch (_: IllegalArgumentException) {
            // A character a header cannot carry; the cause names the value, the hash too.
            throw RezifyException(400, "the user's id or hash cannot be sent")
        }
        return conn
    }

    private fun prepare(conn: HttpURLConnection, method: String, identity: Identity?) {
        conn.requestMethod = method
        conn.connectTimeout = timeoutMs
        conn.readTimeout = timeoutMs
        conn.useCaches = false
        conn.instanceFollowRedirects = false // a redirect would resend the hash elsewhere
        conn.setRequestProperty("User-Agent", userAgent)
        conn.setRequestProperty("X-Rezify-App-Key", appKey)
        identity?.let {
            conn.setRequestProperty("X-Rezify-Subscriber-Id", it.externalId)
            conn.setRequestProperty("X-Rezify-Subscriber-Hash", it.hash)
        }
    }

    private fun refused(conn: HttpURLConnection, status: Int): RezifyException {
        val text = conn.errorStream?.bufferedReader(Charsets.UTF_8)?.use { it.readText() }.orEmpty()
        val msg = runCatching { JSONObject(text).optString("message") }.getOrNull().orEmpty()
        val retry = conn.getHeaderField("Retry-After")?.trim()?.toLongOrNull()
        return RezifyException(status, msg.ifEmpty { "Rezify answered $status" }.take(300), retry)
    }

    private fun call(method: String, path: String, identity: Identity?, body: JSONObject?): JSONObject {
        val conn = try {
            open(method, path, identity)
        } catch (e: IOException) {
            throw RezifyException(0, "could not reach Rezify", cause = e)
        }
        try {
            conn.setRequestProperty("Accept", "application/json")
            if (body != null) {
                val bytes = body.toString().toByteArray(Charsets.UTF_8)
                conn.doOutput = true
                conn.setRequestProperty("Content-Type", "application/json")
                conn.setFixedLengthStreamingMode(bytes.size)
                conn.outputStream.use { it.write(bytes) }
            }
            val status = conn.responseCode
            if (status !in 200..299) throw refused(conn, status)
            val text = conn.inputStream?.bufferedReader(Charsets.UTF_8)?.use { it.readText() }.orEmpty()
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

    private companion object { const val MAX_LINE = 65_536 }
}
