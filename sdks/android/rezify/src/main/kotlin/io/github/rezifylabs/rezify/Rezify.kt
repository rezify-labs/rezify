package io.github.rezifylabs.rezify

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.app.Application
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import androidx.core.content.ContextCompat
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import com.google.android.gms.tasks.Tasks
import com.google.firebase.messaging.FirebaseMessaging
import org.json.JSONObject
import java.io.File
import java.io.IOException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.withContext
import java.util.concurrent.TimeUnit

/**
 * The Rezify Android SDK. Call [init] once in `Application.onCreate`, [login] when the user
 * signs in (with the hash from your backend), and [logout] when they sign out.
 */
object Rezify {
    // Holds only the application context, which lives as long as the process.
    @SuppressLint("StaticFieldLeak")
    @Volatile private var state: State? = null

    private class State(val app: Context, val appKey: String, val client: RezifyClient, val registration: Registration)

    /**
     * [appKey] is the environment's public key (pk_live_... or pk_test_...); [baseUrl] is
     * your Rezify server, such as "https://push.example.com".
     */
    @JvmStatic
    fun init(context: Context, appKey: String, baseUrl: String) {
        val app = context.applicationContext
        val client = RezifyClient(baseUrl, appKey)
        val registration = Registration(FileStore.at(app))
        registration.setServer(appKey, baseUrl)
        registration.setAppVersion(appVersion(app))
        val started = State(app, appKey, client, registration)
        state = started
        inbox.userChanged()
        flushEarly(started)
        (app as? Application)?.let {
            it.unregisterActivityLifecycleCallbacks(OpenTracker) // init again: one tracker
            it.registerActivityLifecycleCallbacks(OpenTracker)
        }
        Notifications.ensureChannel(app)
        runCatching {
            FirebaseMessaging.getInstance().token.addOnSuccessListener { if (!it.isNullOrEmpty()) onNewToken(it) }
        }
        scheduleSync(app)
    }

    /** Ties this device to [externalId]. [hash] is hex(HMAC-SHA256(secret, externalId)) from your backend. */
    @JvmStatic
    fun login(externalId: String, hash: String) {
        val s = require()
        s.registration.login(Identity(externalId, hash))
        inbox.userChanged(login = true)
        scheduleSync(s.app)
    }

    /** The device stops receiving this user's pushes and stays reachable anonymously. */
    @JvmStatic
    fun logout() {
        val s = require()
        s.registration.logout()
        inbox.userChanged()
        scheduleSync(s.app)
    }

    /** For apps with their own FirebaseMessagingService: pass each new token here. */
    @JvmStatic
    fun onNewToken(token: String) {
        val s = state ?: return
        onNewToken(s.app, token)
    }

    /** A new token can start the process before init: kept for the server of the last init. */
    internal fun onNewToken(context: Context, token: String) {
        if (token.isEmpty()) return
        val reg = registration(context)
        reg.setToken(token)
        if (reg.server != null) scheduleSync(context.applicationContext)
    }

    /** For apps that route notification taps themselves: pass the intent that opened the app. */
    @JvmStatic
    fun handleOpen(intent: Intent?) {
        // Read only our key: another app can start the launcher with extras that fail to unparcel.
        val raw = runCatching { intent?.getStringExtra("rezify_nid") }.getOrNull() ?: return
        val nid = Registration.notificationId(mapOf("rezify_nid" to raw)) ?: return
        val s = state ?: return keepEarly(nid)
        if (!s.registration.firstOpen(nid)) return
        enqueueOpen(s, nid)
    }

    // A tap can arrive before init in Flutter and React Native; init reports it.
    private val early = LinkedHashSet<String>()

    private fun keepEarly(nid: String) = synchronized(early) {
        if (early.size < 20) early.add(nid)
        Unit
    }

    private fun flushEarly(s: State) {
        val nids = synchronized(early) { early.toList().also { early.clear() } }
        nids.filter { s.registration.firstOpen(it) }.forEach { enqueueOpen(s, it) }
    }

    private fun enqueueOpen(s: State, nid: String) {
        val req = OneTimeWorkRequestBuilder<OpenWorker>()
            .setInputData(workDataOf(OpenWorker.NID to nid))
            .setConstraints(online)
            .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 30, TimeUnit.SECONDS)
            .build()
        WorkManager.getInstance(s.app).enqueueUniqueWork("rezify.open.$nid", ExistingWorkPolicy.KEEP, req)
    }

    /** The signed-in user's in-app inbox. */
    @JvmStatic
    val inbox: Inbox = Inbox(
        session = { state?.let { s -> s.registration.identity?.let { Inbox.Session(s.client, s.appKey, it) } } },
        visible = Visibility.visible,
        scope = CoroutineScope(SupervisorJob() + Dispatchers.Default),
        deliver = { f -> Handler(Looper.getMainLooper()).post(f) },
    )

    /** The logged-in user's preferences. Throws [RezifyException], or IllegalStateException before [login]. */
    suspend fun getPreferences(): Preferences = withContext(Dispatchers.IO) {
        val s = require()
        s.client.getPreferences(s.registration.identity ?: throw notLoggedIn())
    }

    /** Sets opt-outs and quiet hours for the logged-in user. Throws [RezifyException]. */
    suspend fun setPreferences(
        preferences: List<Preference>,
        quietHours: QuietHours? = null,
        clearQuietHours: Boolean = false,
    ) = withContext(Dispatchers.IO) {
        val s = require()
        s.client.setPreferences(s.registration.identity ?: throw notLoggedIn(), preferences, quietHours, clearQuietHours)
    }

    /** Asks for the notification permission on Android 13 and later; does nothing below. */
    @JvmStatic
    fun requestPermission(activity: Activity, requestCode: Int = 4101) {
        if (Build.VERSION.SDK_INT < 33) return
        if (ContextCompat.checkSelfPermission(activity, Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED) return
        activity.requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), requestCode)
    }

    /** The settings screen and advice that keep this phone's battery saver from killing push, or null. */
    @JvmStatic
    fun batteryGuidance(context: Context): BatteryGuidance? = Battery.guidance(context.applicationContext)

    internal fun registration(context: Context): Registration =
        state?.registration ?: Registration(FileStore.at(context))

    internal fun client(context: Context): RezifyClient? = state?.client
        ?: registration(context).server?.let { (key, url) -> runCatching { RezifyClient(url, key) }.getOrNull() }

    private fun require() = state ?: throw IllegalStateException("call Rezify.init first")

    private fun notLoggedIn() = IllegalStateException("call Rezify.login first")

    private val online = Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build()

    private fun scheduleSync(context: Context) {
        val req = OneTimeWorkRequestBuilder<SyncWorker>()
            .setConstraints(online)
            .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 30, TimeUnit.SECONDS)
            .build()
        // APPEND_OR_REPLACE: a change during a running sync is sent by the next run.
        WorkManager.getInstance(context).enqueueUniqueWork(SYNC_WORK, ExistingWorkPolicy.APPEND_OR_REPLACE, req)
    }

    @Suppress("DEPRECATION")
    private fun appVersion(context: Context): String = runCatching {
        context.packageManager.getPackageInfo(context.packageName, 0).versionName.orEmpty()
    }.getOrDefault("")

    private const val SYNC_WORK = "rezify.sync"

    private object OpenTracker : Application.ActivityLifecycleCallbacks {
        override fun onActivityCreated(activity: Activity, savedInstanceState: Bundle?) {
            if (savedInstanceState == null) handleOpen(activity.intent)
        }
        override fun onActivityStarted(activity: Activity) = Unit
        override fun onActivityResumed(activity: Activity) = Unit
        override fun onActivityPaused(activity: Activity) = Unit
        override fun onActivityStopped(activity: Activity) = Unit
        override fun onActivitySaveInstanceState(activity: Activity, outState: Bundle) = Unit
        override fun onActivityDestroyed(activity: Activity) = Unit
    }
}

/**
 * The SDK's state (token, installation id, the user's hash) as one JSON file in
 * noBackupFilesDir: it belongs to this phone, and Auto Backup must not restore it onto
 * another. One instance per process, so the app and its workers share a lock.
 */
internal class FileStore private constructor(private val file: File) : KeyValue {
    private var cache: MutableMap<String, String>? = null

    @Synchronized override fun get(key: String): String? = load()[key]

    @Synchronized override fun put(values: Map<String, String?>) {
        val m = load()
        values.forEach { (k, v) -> if (v == null) m.remove(k) else m[k] = v }
        val tmp = File(file.parentFile, file.name + ".tmp")
        tmp.writeText(JSONObject(m as Map<*, *>).toString())
        if (!tmp.renameTo(file)) throw IOException("could not save Rezify state")
    }

    @Synchronized override fun getOrPut(key: String, make: () -> String): String =
        load()[key] ?: make().also { put(mapOf(key to it)) }

    private fun load(): MutableMap<String, String> = cache ?: run {
        val m = mutableMapOf<String, String>()
        runCatching {
            if (file.exists()) {
                val o = JSONObject(file.readText())
                o.keys().forEach { k -> m[k] = o.getString(k) }
            }
        } // an unreadable file starts over: the next sync registers again
        m
    }.also { cache = it }

    companion object {
        private val stores = mutableMapOf<String, FileStore>()

        @Synchronized fun at(context: Context): FileStore {
            val f = File(ContextCompat.getNoBackupFilesDir(context.applicationContext), "rezify-state.json")
            return stores.getOrPut(f.absolutePath) { FileStore(f) }
        }
    }
}

internal class SyncWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
    override suspend fun doWork(): Result = withContext(Dispatchers.IO) {
        val client = Rezify.client(applicationContext) ?: return@withContext Result.retry() // init not run yet in this process
        val reg = Rezify.registration(applicationContext)
        try {
            reg.sync(client, Build.MANUFACTURER)
            if (reg.rotateToken && !rotate(reg)) {
                // Kept for the next init when FCM stays unavailable.
                return@withContext if (runAttemptCount < MAX_ATTEMPTS) Result.retry() else Result.failure()
            }
            Result.success()
        } catch (e: RezifyException) {
            if (e.retryable && runAttemptCount < MAX_ATTEMPTS) Result.retry() else Result.failure()
        }
    }

    // Deletes the retired token at FCM, which kills it, and registers its replacement.
    private fun rotate(reg: Registration): Boolean = runCatching {
        val fcm = FirebaseMessaging.getInstance()
        Tasks.await(fcm.deleteToken(), 30, TimeUnit.SECONDS)
        val fresh = Tasks.await(fcm.token, 30, TimeUnit.SECONDS)
        if (fresh.isNullOrEmpty()) return false
        reg.setToken(fresh)
        reg.sync(Rezify.client(applicationContext) ?: return false, Build.MANUFACTURER)
        true
    }.getOrElse { if (it is RezifyException && !it.retryable) true else false }

    private companion object { const val MAX_ATTEMPTS = 20 }
}

internal class OpenWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
    override suspend fun doWork(): Result = withContext(Dispatchers.IO) {
        val nid = inputData.getString(NID) ?: return@withContext Result.failure()
        val client = Rezify.client(applicationContext) ?: return@withContext Result.retry()
        val token = Rezify.registration(applicationContext).token ?: return@withContext Result.failure()
        try {
            client.reportOpened(token, nid)
            Result.success()
        } catch (e: RezifyException) {
            if (e.retryable && runAttemptCount < 5) Result.retry() else Result.failure()
        }
    }

    companion object { const val NID = "nid" }
}
