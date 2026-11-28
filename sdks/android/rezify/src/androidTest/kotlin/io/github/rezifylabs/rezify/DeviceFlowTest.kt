package io.github.rezifylabs.rezify

import android.content.Intent
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import androidx.work.WorkInfo
import androidx.work.WorkManager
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
