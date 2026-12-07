package io.github.rezifylabs.rezify

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.SocketPolicy
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

class InboxClientTest {
    private lateinit var server: MockWebServer
    private lateinit var client: RezifyClient
    private val alice = Identity("alice", "a1b2c3")

    @Before fun start() {
        server = MockWebServer().apply { start() }
        client = RezifyClient(server.url("/").toString(), "pk_test_abc", silenceMs = 500)
    }

    @After fun stop() = server.shutdown()

    private fun stream(body: String) = MockResponse().setHeader("Content-Type", "text/event-stream").setChunkedBody(body, 7)

    private fun read(): Pair<List<Pair<String, String>>, RezifyException?> = runBlocking {
        val got = mutableListOf<Pair<String, String>>()
        val e = try {
            withTimeout(5_000) { client.inboxStream(alice) { n, d -> got += n to d } }
            null
        } catch (e: RezifyException) {
            e
        }
        got to e
    }

    @Test fun listsAPage() {
        server.enqueue(MockResponse().setBody(
            """{"items":[{"notificationId":"n1","title":"T","createdAt":"2026-11-30T10:00:00.123456Z","read":true,"data":{"k":"v"}},{"notificationId":"n2"}],
               "nextPageToken":"p","unread":2}""",
        ))
        val p = client.listInbox(alice, InboxView.ARCHIVED, 5, "a+b/=")
        assertEquals(InboxPage(listOf(
            InboxItem("n1", "T", "", "", mapOf("k" to "v"), "", "2026-11-30T10:00:00.123456Z", read = true, archived = false),
            InboxItem("n2", "", "", "", emptyMap(), "", "", read = false, archived = false),
        ), "p", 2), p)
        val r = server.takeRequest()
        assertEquals("/v1/client/inbox?pageSize=5&view=INBOX_VIEW_ARCHIVED&pageToken=a%2Bb%2F%3D", r.path)
        assertEquals("alice", r.getHeader("X-Rezify-Subscriber-Id"))
        server.enqueue(MockResponse().setBody("{}"))
        assertEquals(InboxPage(emptyList(), "", 0), client.listInbox(alice, InboxView.INBOX, 20, ""))
    }

    @Test fun changesItems() {
        server.enqueue(MockResponse().setBody("""{"unread":3}"""))
        assertEquals(3, client.updateInbox(alice, listOf("n1", "n2"), InboxAction.UNARCHIVE))
        var r = server.takeRequest()
        assertEquals("POST /v1/client/inbox:update", "${r.method} ${r.path}")
        val b = JSONObject(r.body.readUtf8())
        assertEquals("INBOX_ACTION_UNARCHIVE", b.getString("action"))
        assertEquals(2, b.getJSONArray("notificationIds").length())
        server.enqueue(MockResponse().setBody("{}"))
        assertEquals(0, client.markAllInboxRead(alice, "2026-11-30T10:00:00.123456Z"))
        r = server.takeRequest()
        assertEquals("/v1/client/inbox:readAll", r.path)
        assertEquals("2026-11-30T10:00:00.123456Z", JSONObject(r.body.readUtf8()).getString("before"))
    }

    @Test fun readsEventsSplitAnywhere() {
        server.enqueue(stream(": connected\n\nevent: changed\r\ndata: {\"unread\":3}\r\n\r\n: hb\n\nevent: changed\ndata: {\"unread\":100}\n\ndata: {\"unread\":9}\n\n"))
        val (got, e) = read()
        assertNull(e)
        assertEquals(listOf("changed" to "{\"unread\":3}", "changed" to "{\"unread\":100}", "" to "{\"unread\":9}"), got)
        val r = server.takeRequest()
        assertEquals("GET /v1/client/inbox/stream", "${r.method} ${r.path}")
        assertEquals("a1b2c3", r.getHeader("X-Rezify-Subscriber-Hash"))
        assertEquals("text/event-stream", r.getHeader("Accept"))
    }

    @Test fun stopsAtReplaced() {
        server.enqueue(stream("event: replaced\ndata: {}\n\nevent: changed\ndata: {\"unread\":1}\n\n"))
        assertEquals(listOf("replaced" to "{}") to null, read())
    }

    @Test fun refusals() {
        server.enqueue(MockResponse().setResponseCode(429).setHeader("Retry-After", "30").setBody("""{"message":"slow"}"""))
        assertEquals(429 to 30L, read().second!!.let { it.status to it.retryAfterSeconds })
        server.enqueue(MockResponse().setResponseCode(401).setBody("""{"message":"identity verification failed"}"""))
        val e = read().second!!
        assertFalse(e.retryable || alice.hash in e.toString())
        server.enqueue(MockResponse().setHeader("Content-Type", "text/html").setBody("<html>"))
        assertEquals(404, read().second!!.status)
        server.enqueue(MockResponse().setResponseCode(302).setHeader("Location", "/elsewhere"))
        assertEquals(302, read().second!!.status) // not followed: it would resend the hash
        assertEquals(4, server.requestCount)
    }

    @Test fun anEndlessLineAndASilentServerFail() {
        server.enqueue(stream("x".repeat(70_000)))
        assertEquals(0, read().second!!.status)
        server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE))
        assertTrue(read().second!!.retryable)
    }

    @Test fun whatAHeaderCannotCarryIsRefusedWithoutTheHash() {
        for (make in listOf({ Identity("alice", "secrethash\n") }, { Identity("a\u0000", "secrethash") }, { Identity("a\u007f", "secrethash") })) {
            val e = runCatching(make).exceptionOrNull()
            assertTrue(e is IllegalArgumentException)
            assertFalse("secrethash" in e.toString())
        }
    }

    @Test fun streamsCancelledWhileConnectingLeaveNoThread() = runBlocking<Unit> {
        val beats = java.net.ServerSocket(0, 400, java.net.InetAddress.getByName("127.0.0.1"))
        val accepts = kotlin.concurrent.thread(isDaemon = true) {
            while (!beats.isClosed) {
                val s = runCatching { beats.accept() }.getOrNull() ?: break
                kotlin.concurrent.thread(isDaemon = true) {
                    runCatching {
                        s.getInputStream().read(ByteArray(4096))
                        s.getOutputStream().write("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n".toByteArray())
                        while (true) {
                            s.getOutputStream().write("6\r\n: hb\n\n\r\n".toByteArray())
                            Thread.sleep(100)
                        }
                    }
                }
            }
        }
        val c = RezifyClient("http://127.0.0.1:${beats.localPort}", "pk_test_abc")
        repeat(300) { n ->
            val job = launch(Dispatchers.Default) { runCatching { c.inboxStream(alice) { _, _ -> } } }
            val until = System.nanoTime() + n * 5_000L // 0 to 1.5 ms: before, while and after it connects
            while (System.nanoTime() < until) Thread.onSpinWait()
            job.cancelAndJoin()
        }
        try {
            withTimeout(5_000) {
                while (Thread.getAllStackTraces().values.any { t -> t.any { f -> f.methodName.startsWith("readStream") } }) kotlinx.coroutines.delay(50)
            }
        } finally {
            beats.close()
            accepts.join()
        }
    }

    @Test fun aCancelReturnsAtOnce() = runBlocking {
        server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE))
        val job = launch(Dispatchers.Default) { client.inboxStream(alice) { _, _ -> } }
        server.takeRequest()
        withTimeout(300) { job.cancelAndJoin() }
        assertTrue(job.isCancelled)
    }
}
