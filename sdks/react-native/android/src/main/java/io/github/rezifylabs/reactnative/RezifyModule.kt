package io.github.rezifylabs.reactnative

import android.app.Activity
import android.app.NotificationManager
import android.content.Context
import android.content.Intent
import android.os.Build
import com.facebook.react.bridge.ActivityEventListener
import com.facebook.react.bridge.Arguments
import com.facebook.react.bridge.Promise
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.bridge.ReadableArray
import com.facebook.react.bridge.ReadableMap
import io.github.rezifylabs.rezify.InboxView
import io.github.rezifylabs.rezify.Preference
import io.github.rezifylabs.rezify.QuietHours
import io.github.rezifylabs.rezify.Rezify
import io.github.rezifylabs.rezify.RezifyException
import io.github.rezifylabs.rezify.UserChangedException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch

/** Hands the JavaScript calls to the Android SDK, which does the work. */
class RezifyModule(private val context: ReactApplicationContext) : NativeRezifySpec(context), ActivityEventListener {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)
    @Volatile private var started = false
    private var inboxSub: AutoCloseable? = null

    init {
        context.addActivityEventListener(this)
    }

    override fun getName() = NAME

    override fun invalidate() {
        context.removeActivityEventListener(this)
        inboxUnlisten()
        scope.cancel()
        super.invalidate()
    }

    override fun start(appKey: String, baseUrl: String, promise: Promise) = answer(promise) {
        Rezify.init(context.applicationContext, appKey, baseUrl)
        started = true
        // The activity was created before JavaScript ran, so the SDK missed its launch intent.
        Rezify.handleOpen(context.currentActivity?.intent)
        null
    }

    override fun login(externalId: String, hash: String, promise: Promise) = answer(promise) {
        Rezify.login(externalId, hash)
        null
    }

    override fun logout(promise: Promise) = answer(promise) {
        Rezify.logout()
        null
    }

    // JavaScript asks for the permission first (PermissionsAndroid).
    override fun requestPermission(promise: Promise) = answer(promise) {
        Build.VERSION.SDK_INT < 24 || context.getSystemService(NotificationManager::class.java).areNotificationsEnabled()
    }

    override fun getPreferences(promise: Promise) = answer(promise) {
        val p = Rezify.getPreferences()
        Arguments.createMap().apply {
            putArray("preferences", Arguments.createArray().apply {
                p.preferences.forEach {
                    pushMap(Arguments.createMap().apply {
                        putString("category", it.category)
                        putBoolean("enabled", it.enabled)
                    })
                }
            })
            p.quietHours?.let {
                putMap("quietHours", Arguments.createMap().apply {
                    putInt("startMinute", it.startMinute)
                    putInt("endMinute", it.endMinute)
                    putString("timezone", it.timezone)
                })
            }
        }
    }

    override fun setPreferences(preferences: ReadableArray, quietHours: ReadableMap?, clearQuietHours: Boolean, promise: Promise) =
        answer(promise) {
            val list = (0 until preferences.size()).map {
                val p = requireNotNull(preferences.getMap(it)) { "a preference is an object" }
                Preference(p.getString("category").orEmpty(), p.getBoolean("enabled"))
            }
            val quiet = quietHours?.let {
                QuietHours(it.getInt("startMinute"), it.getInt("endMinute"), it.getString("timezone").orEmpty())
            }
            Rezify.setPreferences(list, quiet, clearQuietHours)
            null
        }

    override fun batteryGuidance(promise: Promise) = answer(promise) {
        Rezify.batteryGuidance(context)?.let {
            Arguments.createMap().apply {
                putString("title", it.title)
                putString("steps", it.steps)
            }
        }
    }

    override fun openBatterySettings(promise: Promise) = answer(promise) {
        val intent = Rezify.batteryGuidance(context)?.intent
        val from: Context = context.currentActivity ?: context
        if (from !is Activity) intent?.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        intent != null && runCatching { from.startActivity(intent) }.isSuccess
    }

    override fun inboxList(view: String, pageSize: Double, pageToken: String, promise: Promise) = answer(promise) {
        val p = Rezify.inbox.list(InboxView.valueOf(view.uppercase()), pageSize.toInt(), pageToken)
        Arguments.createMap().apply {
            putArray("items", Arguments.createArray().apply {
                p.items.forEach { i ->
                    pushMap(Arguments.createMap().apply {
                        putString("notificationId", i.notificationId)
                        putString("title", i.title)
                        putString("body", i.body)
                        putString("imageUrl", i.imageUrl)
                        putMap("data", Arguments.createMap().apply { i.data.forEach { (k, v) -> putString(k, v) } })
                        putString("category", i.category)
                        putString("createdAt", i.createdAt)
                        putBoolean("read", i.read)
                        putBoolean("archived", i.archived)
                    })
                }
            })
            putString("nextPageToken", p.nextPageToken)
            putInt("unread", p.unread)
        }
    }

    override fun inboxUpdate(ids: ReadableArray, action: String, promise: Promise) = answer(promise) {
        val all = (0 until ids.size()).map { ids.getString(it).orEmpty() }.toTypedArray()
        when (action) {
            "read" -> Rezify.inbox.markRead(*all)
            "unread" -> Rezify.inbox.markUnread(*all)
            "archive" -> Rezify.inbox.archive(*all)
            "unarchive" -> Rezify.inbox.unarchive(*all)
            else -> throw IllegalArgumentException("unknown action $action")
        }
    }

    override fun inboxReadAll(before: String, promise: Promise) = answer(promise) { Rezify.inbox.markAllRead(before) }

    @Synchronized override fun inboxListen() {
        inboxSub?.close()
        inboxSub = Rezify.inbox.onChange {
            emitOnInboxChange(Arguments.createMap().apply {
                putInt("unread", it.unread)
                putString("externalId", it.externalId)
            })
        }
    }

    @Synchronized override fun inboxUnlisten() {
        inboxSub?.close()
        inboxSub = null
    }

    override fun onNewIntent(intent: Intent) {
        Rezify.handleOpen(intent) // kept until start
    }

    override fun onActivityResult(activity: Activity, requestCode: Int, resultCode: Int, data: Intent?) = Unit

    private fun answer(promise: Promise, block: suspend () -> Any?) {
        scope.launch {
            try {
                promise.resolve(block())
            } catch (e: CancellationException) {
                throw e // the module is gone
            } catch (e: RezifyException) {
                promise.reject("server", e.message, Arguments.createMap().apply {
                    putInt("status", e.status)
                    putBoolean("retryable", e.retryable)
                    e.retryAfterSeconds?.let { putDouble("retryAfterSeconds", it.toDouble()) }
                })
            } catch (e: UserChangedException) {
                promise.reject("user_changed", e.message)
            } catch (e: IllegalStateException) {
                promise.reject(if (started) "not_logged_in" else "not_started", e.message)
            } catch (e: Exception) {
                promise.reject("invalid_argument", e.message)
            }
        }
    }

    companion object { const val NAME = "Rezify" }
}
