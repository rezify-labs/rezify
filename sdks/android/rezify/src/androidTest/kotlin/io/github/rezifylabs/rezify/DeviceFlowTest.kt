package io.github.rezifylabs.rezify

import android.content.Intent
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import androidx.work.WorkInfo
import androidx.work.WorkManager
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assume.assumeTrue
import org.junit.Test
import org.junit.runner.RunWith
import java.util.UUID

/**
 * The SDK on a real Android runtime (WorkManager, SharedPreferences, the open intent)
 * against dev/up.sh on the host. sdks/android/emulator-test.sh passes the arguments.
 */
@RunWith(AndroidJUnit4::class)
class DeviceFlowTest {
    private val args = InstrumentationRegistry.getArguments()
    private val ctx = InstrumentationRegistry.getInstrumentation().targetContext

    private fun waitFor(what: String, check: () -> Boolean) {
        val until = System.currentTimeMillis() + 60_000
        while (!check()) {
            if (System.currentTimeMillis() > until) throw AssertionError("timed out waiting for $what")
            Thread.sleep(250)
        }
    }

    /** A screen on, a live item and its count on the main thread, and none of it in the background. */
    private fun inboxLive(user: String) {
        val inst = InstrumentationRegistry.getInstrumentation()
        assertFalse(Visibility.visible.value)
        val got = java.util.Collections.synchronizedList(mutableListOf<InboxChange>())
        val sub = Rezify.inbox.onChange {
            check(android.os.Looper.myLooper() == android.os.Looper.getMainLooper())
            got += it
        }
        val screen = inst.startActivitySync(Intent(ctx, android.app.Activity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        waitFor("the app on screen") { Visibility.visible.value }
        waitFor("the first count") { got.any { it == InboxChange(0, user) } }
        Thread.sleep(2_000) // the stream is open
        send(user)
        waitFor("a live change") { got.any { it == InboxChange(1, user) } }
        runBlocking {
            val item = Rezify.inbox.list().items.single()
            assertEquals("Emulator", item.title)
            assertTrue(Math.abs(System.currentTimeMillis() - item.createdDate.time) < 300_000)
            assertEquals(0, Rezify.inbox.markAllRead(item))
            assertEquals(0, Rezify.inbox.archive(item.notificationId))
            assertEquals(item.notificationId, Rezify.inbox.list(InboxView.ARCHIVED).items.single().notificationId)
        }
        waitFor("the count after reading") { got.last() == InboxChange(0, user) }
        inst.runOnMainSync { screen.finish() }
        waitFor("the app off screen") { !Visibility.visible.value }
        sub.close()
    }

    /** Android's HttpURLConnection, not the JVM's: a cancelled stream must free its socket. */
    @Test fun aCancelledStreamClosesItsConnection() {
        val server = java.net.ServerSocket(0, 1, java.net.InetAddress.getByName("127.0.0.1"))
        val client = RezifyClient("http://127.0.0.1:${server.localPort}", "pk_test_x")
        runBlocking {
            val job = launch(kotlinx.coroutines.Dispatchers.Default) { client.inboxStream(Identity("a", "b")) { _, _ -> } }
            val s = server.accept()
            s.soTimeout = 5_000
            val input = s.getInputStream()
            while (true) { // the request's head
                val line = buildString { var c = input.read(); while (c != '\n'.code) { append(c.toChar()); c = input.read() } }
                if (line.isBlank()) break
            }
            s.getOutputStream().write("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n4\r\n: x\n\r\n".toByteArray())
            s.getOutputStream().flush()
            kotlinx.coroutines.delay(500)
            job.cancel()
            job.join()
            assertEquals("the connection is closed", -1, runCatching { input.read() }.getOrElse { if (it is java.net.SocketTimeoutException) throw it else -1 })
        }
    }

    /** As the app's backend does. */
    private fun send(user: String) {
        val url = java.net.URL("${args.getString("baseUrl") ?: "http://10.0.2.2:8080"}/v1/environments/${args.getString("env")}/notifications")
        val conn = url.openConnection() as java.net.HttpURLConnection
        conn.requestMethod = "POST"
        conn.doOutput = true
        conn.setRequestProperty("Authorization", "Bearer ${args.getString("serviceKey")}")
        conn.setRequestProperty("Content-Type", "application/json")
        val body = """{"audience":{"subscribers":{"externalIds":["$user"]}},"content":{"title":"Emulator"},"lane":"LANE_TRANSACTIONAL","inbox":true}"""
        conn.outputStream.use { it.write(body.toByteArray()) }
        assertEquals(200, conn.responseCode)
    }

    @Test fun registerLoginOpenLogout() {
        val key = args.getString("appKey").orEmpty()
        val user = args.getString("user").orEmpty()
        val hash = args.getString("hash").orEmpty()
        assumeTrue("run through emulator-test.sh", key.isNotEmpty() && user.isNotEmpty() && hash.isNotEmpty())
        java.io.File(androidx.core.content.ContextCompat.getNoBackupFilesDir(ctx), "rezify-state.json").delete()

        Rezify.init(ctx, key, args.getString("baseUrl") ?: "http://10.0.2.2:8080")
        val reg = Rezify.registration(ctx)
        assertTrue("state is kept outside backups", java.io.File(androidx.core.content.ContextCompat.getNoBackupFilesDir(ctx), "rezify-state.json").exists())
        val token = "emu-" + UUID.randomUUID()
        Rezify.onNewToken(token)
        waitFor("anonymous registration") { reg.get(Registration.K_SENT_TOKEN) == token }

        Rezify.login(user, hash)
        waitFor("verified registration") { reg.get(Registration.K_SENT_ID) == user }

        inboxLive(user)

        val nid = args.getString("nid") ?: UUID.randomUUID().toString()
        Rezify.handleOpen(Intent().putExtra("rezify_nid", nid))
        // Each call returns a new snapshot; a stored future would never change.
        fun open() = WorkManager.getInstance(ctx).getWorkInfosForUniqueWork("rezify.open.$nid").get()
        waitFor("open report") { open().any { it.state == WorkInfo.State.SUCCEEDED } }
        Rezify.handleOpen(Intent().putExtra("rezify_nid", nid))
        assertEquals("the same open is queued once", 1, open().size)

        Rezify.logout()
        waitFor("logout") { reg.get(Registration.K_SENT_ID) == null && !reg.pending() }
        assertFalse(reg.pending())
    }
}
