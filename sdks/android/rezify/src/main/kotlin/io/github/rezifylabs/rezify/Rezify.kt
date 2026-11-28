package io.github.rezifylabs.rezify

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.app.Application
import android.content.Context
import android.content.Intent
import android.content.SharedPreferences
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import androidx.core.content.ContextCompat
import androidx.core.content.edit
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import com.google.firebase.messaging.FirebaseMessaging
import kotlinx.coroutines.Dispatchers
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

    private class State(val app: Context, val client: RezifyClient, val registration: Registration)

    /**
     * [appKey] is the environment's public key (pk_live_... or pk_test_...); [baseUrl] is
     * your Rezify server, such as "https://push.example.com".
     */
    @JvmStatic
    fun init(context: Context, appKey: String, baseUrl: String) {
        val app = context.applicationContext
        val registration = Registration(Prefs(app.getSharedPreferences(PREFS, Context.MODE_PRIVATE)))
        registration.setAppVersion(appVersion(app))
        state = State(app, RezifyClient(baseUrl, appKey), registration)
        (app as? Application)?.registerActivityLifecycleCallbacks(OpenTracker)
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
        scheduleSync(s.app)
    }

    /** The device stops receiving this user's pushes and stays reachable anonymously. */
    @JvmStatic
    fun logout() {
        val s = require()
        s.registration.logout()
        scheduleSync(s.app)
    }

    /** For apps with their own FirebaseMessagingService: pass each new token here. */
    @JvmStatic
    fun onNewToken(token: String) {
        val s = state ?: return
        if (token.isEmpty()) return
        s.registration.setToken(token)
        scheduleSync(s.app)
    }

    /** For apps that route notification taps themselves: pass the intent that opened the app. */
    @JvmStatic
    fun handleOpen(intent: Intent?) {
        val s = state ?: return
        // Read only our key: another app can start the launcher with extras that fail to unparcel.
        val raw = runCatching { intent?.getStringExtra("rezify_nid") }.getOrNull() ?: return
        val nid = Registration.notificationId(mapOf("rezify_nid" to raw)) ?: return
        if (!s.registration.firstOpen(nid)) return
        val req = OneTimeWorkRequestBuilder<OpenWorker>()
            .setInputData(workDataOf(OpenWorker.NID to nid))
            .setConstraints(online)
            .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 30, TimeUnit.SECONDS)
            .build()
        WorkManager.getInstance(s.app).enqueueUniqueWork("rezify.open.$nid", ExistingWorkPolicy.KEEP, req)
    }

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
        state?.registration ?: Registration(Prefs(context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)))

    internal fun client(): RezifyClient? = state?.client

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

    private const val PREFS = "rezify"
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

internal class Prefs(private val sp: SharedPreferences) : KeyValue {
    override fun get(key: String): String? = sp.getString(key, null)
    override fun put(values: Map<String, String?>) = sp.edit(commit = true) {
        values.forEach { (k, v) -> if (v == null) remove(k) else putString(k, v) }
    }
}

internal class SyncWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
    override suspend fun doWork(): Result = withContext(Dispatchers.IO) {
        val client = Rezify.client() ?: return@withContext Result.retry() // init not run yet in this process
        try {
            Rezify.registration(applicationContext).sync(client, Build.MANUFACTURER)
            Result.success()
        } catch (e: RezifyException) {
            if (e.retryable && runAttemptCount < MAX_ATTEMPTS) Result.retry() else Result.failure()
        }
    }

    private companion object { const val MAX_ATTEMPTS = 20 }
}

internal class OpenWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
    override suspend fun doWork(): Result = withContext(Dispatchers.IO) {
        val nid = inputData.getString(NID) ?: return@withContext Result.failure()
        val client = Rezify.client() ?: return@withContext Result.retry()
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
