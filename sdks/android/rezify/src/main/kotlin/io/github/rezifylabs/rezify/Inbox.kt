package io.github.rezifylabs.rezify

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.Date
import kotlin.coroutines.coroutineContext
import kotlin.random.Random

/** One notification in a user's inbox. Titles and bodies are plain text. */
data class InboxItem(
    val notificationId: String,
    val title: String,
    val body: String,
    /** "" when there is none. */
    val imageUrl: String,
    /** The notification's data, as the push carried it. */
    val data: Map<String, String>,
    /** The workflow's category; "" for a notification sent without one. */
    val category: String,
    /** When the notification was accepted, as RFC 3339 in UTC. */
    val createdAt: String,
    val read: Boolean,
    val archived: Boolean,
) {
    val createdDate: Date get() = parseTime(createdAt)
}

/** [INBOX]: not archived. [UNREAD]: not archived and not read. */
enum class InboxView { INBOX, UNREAD, ARCHIVED }

/** [unread] is 0 to 99, then 100, meaning "99+". [nextPageToken] is "" on the last page. */
data class InboxPage(val items: List<InboxItem>, val nextPageToken: String, val unread: Int)

/**
 * The inbox or its user changed: read the first page again to show it. [unread] is 0 to 99,
 * then 100, meaning "99+". [externalId] is null when nobody is signed in; when it changes,
 * drop the items of the user before.
 */
data class InboxChange(val unread: Int, val externalId: String?)

/** The user changed before the answer came: it was for the one before. Not worth a retry. */
class UserChangedException internal constructor() : IllegalStateException("the user changed")

internal enum class InboxAction { READ, UNREAD, ARCHIVE, UNARCHIVE }

internal interface InboxApi {
    fun listInbox(who: Identity, view: InboxView, pageSize: Int, pageToken: String): InboxPage
    fun updateInbox(who: Identity, notificationIds: List<String>, action: InboxAction): Int
    fun markAllInboxRead(who: Identity, before: String): Int

    /** Reads one stream until it ends: every event's name and data go to [onEvent]. */
    suspend fun inboxStream(who: Identity, onEvent: (event: String, data: String) -> Unit)
}

/** How the live connection behaves. */
internal data class InboxTiming(
    /** After the server ends a stream: spread, so phones do not return together. */
    val reconnectMs: Long = 5_000,
    val backoffMs: Long = 1_000,
    val maxBackoffMs: Long = 60_000,
    /** A connection that lasted less counts as a failure, however it ended. */
    val stableMs: Long = 30_000,
    /** A stream may drop an event; the count is read again this often. */
    val pollMs: Long = 300_000,
    /** An app in the background keeps its connection this long. */
    val hiddenMs: Long = 30_000,
)

/**
 * The signed-in user's in-app inbox. Every call needs [Rezify.login] first and throws
 * [RezifyException], [UserChangedException] when the user changed before the answer came, or
 * another IllegalStateException when nobody is signed in.
 *
 * ```kotlin
 * val page = Rezify.inbox.list()
 * val sub = Rezify.inbox.onChange { badge(it.unread) }   // live until sub.close()
 * ```
 */
class Inbox internal constructor(
    private val session: () -> Session?,
    private val visible: StateFlow<Boolean>,
    private val scope: CoroutineScope,
    private val deliver: (() -> Unit) -> Unit,
    private val timing: InboxTiming = InboxTiming(),
    private val now: () -> Long = { System.nanoTime() / 1_000_000 },
    private val random: () -> Double = { Random.nextDouble() },
    private val io: kotlin.coroutines.CoroutineContext = Dispatchers.IO,
) {
    /** Who is signed in, and where. */
    internal class Session(val api: InboxApi, val appKey: String, val identity: Identity) {
        fun sameUser(o: Session?) = o != null && appKey == o.appKey && identity.externalId == o.identity.externalId
        fun same(o: Session?) = sameUser(o) && identity.hash == o!!.identity.hash && api === o.api
    }

    private val lock = Any()
    private val listeners = LinkedHashSet<(InboxChange) -> Unit>()
    private var current: Session? = null
    private var last = 0
    private var live: Job? = null
    private var wake: Channel<Unit>? = null

    /** A page of the inbox, newest first. [pageSize] is 1 to 50. */
    suspend fun list(view: InboxView = InboxView.INBOX, pageSize: Int = 20, pageToken: String = ""): InboxPage {
        require(pageSize in 1..MAX_IDS) { "pageSize must be 1 to $MAX_IDS" }
        return asUser { api.listInbox(identity, view, pageSize, pageToken) }
    }

    /** The unread count: 0 to 99, then 100, meaning "99+". */
    suspend fun unread(): Int = list(pageSize = 1).unread

    /** These return the unread count after the change. */
    suspend fun markRead(vararg notificationIds: String): Int = update(notificationIds, InboxAction.READ)
    suspend fun markUnread(vararg notificationIds: String): Int = update(notificationIds, InboxAction.UNREAD)

    /** Archiving also marks read. */
    suspend fun archive(vararg notificationIds: String): Int = update(notificationIds, InboxAction.ARCHIVE)
    suspend fun unarchive(vararg notificationIds: String): Int = update(notificationIds, InboxAction.UNARCHIVE)

    /**
     * Marks everything up to [newest] read: the newest item the user has seen, so a
     * notification that arrives meanwhile stays unread.
     */
    suspend fun markAllRead(newest: InboxItem): Int = markAllRead(newest.createdAt)

    /** [before] is the `createdAt` of the newest item the user has seen. */
    suspend fun markAllRead(before: String): Int = changed { api.markAllInboxRead(identity, before) }

    /**
     * Calls [listener] on the main thread, first with what is known, then whenever the inbox
     * or the user changes (also from the user's other devices), until the result is closed.
     * Uses one connection while the app is in the foreground and a user is signed in.
     */
    fun onChange(listener: (InboxChange) -> Unit): AutoCloseable {
        userChanged()
        val l: (InboxChange) -> Unit = { listener(it) } // the same function twice is two listeners
        synchronized(lock) {
            listeners += l
            if (listeners.size == 1) restart()
            tell(listOf(l), last, current)
        }
        return AutoCloseable {
            synchronized(lock) { if (listeners.remove(l) && listeners.isEmpty()) halt() }
        }
    }

    /** After init, login and logout; a [login] also wakes a refused connection. */
    internal fun userChanged(login: Boolean = false) {
        synchronized(lock) {
            val s = session()
            val before = current
            if (s == null && before == null) return
            if (s != null && s.same(before)) {
                if (login) wake?.trySend(Unit)
                return
            }
            current = s
            if (listeners.isNotEmpty()) restart()
            if (s == null || !s.sameUser(before)) {
                last = 0
                tell(listeners.toList(), 0, s)
            }
        }
    }

    private fun restart() {
        halt()
        val s = current ?: return
        val w = Channel<Unit>(Channel.CONFLATED)
        wake = w
        live = scope.launch { live(s, w) }
    }

    private fun halt() {
        live?.cancel()
        live = null
        wake = null
    }

    private suspend fun update(ids: Array<out String>, action: InboxAction): Int {
        val all = ids.distinct()
        require(all.isNotEmpty()) { "no notification ids" }
        return changed {
            var unread = 0
            for (part in all.chunked(MAX_IDS)) {
                if (!isCurrent(this)) throw UserChangedException()
                unread = api.updateInbox(identity, part, action)
            }
            unread
        }
    }

    /** A call that answers with the new count. */
    private suspend fun changed(call: Session.() -> Int): Int {
        val s = signedIn()
        val unread = asUser(s, call)
        emit(s, unread)
        return unread
    }

    private fun signedIn() = session() ?: throw IllegalStateException("call Rezify.login first")

    private suspend fun <T> asUser(call: Session.() -> T): T = asUser(signedIn(), call)

    /** Runs a call as [s]; its answer is dropped if the user changes meanwhile. */
    private suspend fun <T> asUser(s: Session, call: Session.() -> T): T {
        val out = withContext(io) { s.call() }
        if (!isCurrent(s)) throw UserChangedException()
        return out
    }

    private fun isCurrent(s: Session) = s.sameUser(session())

    private fun emit(s: Session, unread: Int) = synchronized(lock) {
        if (!isCurrent(s) || !s.sameUser(current)) return
        last = unread
        tell(listeners.toList(), unread, s)
    }

    private fun tell(to: List<(InboxChange) -> Unit>, unread: Int, of: Session?) {
        if (to.isEmpty()) return
        val c = InboxChange(unread, of?.identity?.externalId)
        deliver {
            // The user may have changed while this waited for the main thread.
            // An earlier listener may also sign them out or close a later one.
            for (l in to) {
                val still = synchronized(lock) { l in listeners && if (of == null) current == null else of.sameUser(current) }
                if (still) l(c)
            }
        }
    }

    private suspend fun refresh(s: Session) {
        try {
            emit(s, asUser(s) { api.listInbox(identity, InboxView.INBOX, 1, "").unread })
        } catch (e: CancellationException) {
            throw e
        } catch (_: Exception) {
            // The next event or poll repairs it.
        }
    }

    private enum class Rest { NONE, REPLACED, NO_STREAM, REFUSED }

    /** Keeps a connection while the app is in the foreground. */
    private suspend fun live(s: Session, wake: Channel<Unit>): Unit = coroutineScope {
        var rest = Rest.NONE
        launch {
            while (true) {
                delay(timing.pollMs)
                if (!visible.value) continue
                if (rest == Rest.REFUSED) wake.trySend(Unit) else refresh(s) // a refusal may be the network's doing
            }
        }
        var failures = 0
        var wait = 0L
        while (isActive) {
            when (rest) {
                // A newer stream took its place, or there is no realtime role: until the user comes back.
                Rest.REPLACED, Rest.NO_STREAM -> {
                    visible.first { !it }
                    visible.first { it }
                }
                // A wrong hash, say: until a login, or the next poll.
                Rest.REFUSED -> {
                    while (wake.tryReceive().isSuccess) Unit // a login from before the refusal
                    wake.receive()
                    wait = 0
                }
                Rest.NONE -> Unit
            }
            rest = Rest.NONE
            if (wait > 0) delay(wait) // also when the app came back meanwhile
            visible.first { it }
            val opened = now()
            var hidden = false
            var failed = false
            var retryAfter = 0L
            try {
                hidden = !connect(s) { rest = Rest.REPLACED }
                failed = !hidden && rest == Rest.NONE && now() - opened < timing.stableMs
            } catch (e: RezifyException) {
                failed = true
                retryAfter = (e.retryAfterSeconds ?: 0).coerceIn(0, 3600) * 1000
                if (!e.retryable) rest = if (e.status == 404) Rest.NO_STREAM else Rest.REFUSED
            }
            if (now() - opened >= timing.stableMs) failures = 0
            wait = when {
                failed -> {
                    val back = minOf(timing.maxBackoffMs, timing.backoffMs shl minOf(failures++, 16))
                    // Many lose a server at once, and are told the same Retry-After.
                    val spread = if (retryAfter > 0 || failures == 1) timing.reconnectMs else 0
                    maxOf(retryAfter, back / 2) + (random() * (back / 2 + spread)).toLong()
                }
                hidden -> 0
                else -> (random() * timing.reconnectMs).toLong()
            }
            if (rest == Rest.NO_STREAM) refresh(s)
        }
    }

    /** One stream, until it ends (true) or the app has been in the background for a while (false). */
    private suspend fun connect(s: Session, replaced: () -> Unit): Boolean = coroutineScope {
        val stream = async {
            s.api.inboxStream(s.identity) { event, data ->
                when (event) {
                    "changed" -> unreadOf(data)?.let { emit(s, it) }
                    "replaced" -> replaced()
                }
            }
            true
        }
        val background = launch {
            visible.collectLatest {
                if (!it) {
                    delay(timing.hiddenMs)
                    stream.cancel()
                }
            }
        }
        try {
            stream.await()
        } catch (e: CancellationException) {
            coroutineContext[Job]?.let { if (!it.isActive) throw e }
            false
        } finally {
            background.cancel()
        }
    }

    private companion object {
        const val MAX_IDS = 50

        fun unreadOf(data: String): Int? = runCatching { org.json.JSONObject(data).getInt("unread") }.getOrNull()
    }
}

/** RFC 3339 in UTC, with any fraction; the epoch for what is not a time. */
internal fun parseTime(s: String): Date {
    val m = Regex("^(\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2})(?:\\.(\\d{1,9}))?Z$").find(s) ?: return Date(0)
    val f = java.text.SimpleDateFormat("yyyy-MM-dd'T'HH:mm:ss", java.util.Locale.US).apply { timeZone = java.util.TimeZone.getTimeZone("UTC") }
    val ms = m.groupValues[2].padEnd(3, '0').take(3).toLong()
    return Date((f.parse(m.groupValues[1])?.time ?: 0) + ms)
}
