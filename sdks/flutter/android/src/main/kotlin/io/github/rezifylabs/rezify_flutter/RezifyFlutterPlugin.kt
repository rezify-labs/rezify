package io.github.rezifylabs.rezify_flutter

import android.Manifest
import android.app.Activity
import android.app.NotificationManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import io.flutter.embedding.engine.plugins.FlutterPlugin
import io.flutter.embedding.engine.plugins.activity.ActivityAware
import io.flutter.embedding.engine.plugins.activity.ActivityPluginBinding
import io.flutter.plugin.common.EventChannel
import io.flutter.plugin.common.MethodCall
import io.flutter.plugin.common.MethodChannel
import io.flutter.plugin.common.PluginRegistry
import io.github.rezifylabs.rezify.InboxItem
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

/** Hands the Dart calls to the Android SDK, which does the work. */
class RezifyFlutterPlugin :
    FlutterPlugin,
    MethodChannel.MethodCallHandler,
    ActivityAware,
    PluginRegistry.NewIntentListener,
    PluginRegistry.RequestPermissionsResultListener {

    private lateinit var channel: MethodChannel
    private lateinit var inboxEvents: EventChannel
    private var inboxSub: AutoCloseable? = null
    private lateinit var context: Context
    private var scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)
    private var binding: ActivityPluginBinding? = null
    private val permission = mutableListOf<MethodChannel.Result>()
    private var started = false

    override fun onAttachedToEngine(b: FlutterPlugin.FlutterPluginBinding) {
        context = b.applicationContext
        scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)
        channel = MethodChannel(b.binaryMessenger, "io.github.rezifylabs/rezify")
        channel.setMethodCallHandler(this)
        inboxEvents = EventChannel(b.binaryMessenger, "io.github.rezifylabs/rezify/inbox")
        inboxEvents.setStreamHandler(object : EventChannel.StreamHandler {
            override fun onListen(arguments: Any?, sink: EventChannel.EventSink) {
                inboxSub?.close()
                inboxSub = Rezify.inbox.onChange { sink.success(mapOf("unread" to it.unread, "externalId" to it.externalId)) }
            }

            override fun onCancel(arguments: Any?) = stopInbox()
        })
    }

    override fun onDetachedFromEngine(b: FlutterPlugin.FlutterPluginBinding) {
        channel.setMethodCallHandler(null)
        inboxEvents.setStreamHandler(null)
        stopInbox()
        scope.cancel()
    }

    private fun stopInbox() {
        inboxSub?.close()
        inboxSub = null
    }

    private fun itemMap(i: InboxItem) = mapOf(
        "notificationId" to i.notificationId, "title" to i.title, "body" to i.body, "imageUrl" to i.imageUrl, "data" to i.data,
        "category" to i.category, "createdAt" to i.createdAt, "read" to i.read, "archived" to i.archived,
    )

    override fun onMethodCall(call: MethodCall, result: MethodChannel.Result) {
        when (call.method) {
            "start" -> answer(result) {
                Rezify.init(context, call.argument<String>("appKey").orEmpty(), call.argument<String>("baseUrl").orEmpty())
                started = true
            }
            "login" -> answer(result) {
                Rezify.login(call.argument<String>("externalId").orEmpty(), call.argument<String>("hash").orEmpty())
            }
            "logout" -> answer(result) { Rezify.logout() }
            "getPreferences" -> answer(result) {
                val p = Rezify.getPreferences()
                mapOf(
                    "preferences" to p.preferences.map { mapOf("category" to it.category, "enabled" to it.enabled) },
                    "quietHours" to p.quietHours?.let {
                        mapOf("startMinute" to it.startMinute, "endMinute" to it.endMinute, "timezone" to it.timezone)
                    },
                )
            }
            "setPreferences" -> answer(result) {
                val list = call.argument<List<Map<String, Any>>>("preferences").orEmpty()
                val quiet = call.argument<Map<String, Any>>("quietHours")
                Rezify.setPreferences(
                    list.map { Preference(it["category"] as String, it["enabled"] as Boolean) },
                    quiet?.let {
                        QuietHours((it["startMinute"] as Number).toInt(), (it["endMinute"] as Number).toInt(), it["timezone"] as String)
                    },
                    call.argument<Boolean>("clearQuietHours") ?: false,
                )
            }
            "inboxList" -> answer(result) {
                val p = Rezify.inbox.list(
                    InboxView.valueOf(call.argument<String>("view").orEmpty().uppercase()),
                    call.argument<Int>("pageSize") ?: 20,
                    call.argument<String>("pageToken").orEmpty(),
                )
                mapOf("items" to p.items.map(::itemMap), "nextPageToken" to p.nextPageToken, "unread" to p.unread)
            }
            "inboxUpdate" -> answer(result) {
                val ids = call.argument<List<String>>("ids").orEmpty().toTypedArray()
                when (val action = call.argument<String>("action")) {
                    "read" -> Rezify.inbox.markRead(*ids)
                    "unread" -> Rezify.inbox.markUnread(*ids)
                    "archive" -> Rezify.inbox.archive(*ids)
                    "unarchive" -> Rezify.inbox.unarchive(*ids)
                    else -> throw IllegalArgumentException("unknown action $action")
                }
            }
            "inboxReadAll" -> answer(result) { Rezify.inbox.markAllRead(call.argument<String>("before").orEmpty()) }
            "requestPermission" -> requestPermission(result)
            "batteryGuidance" -> answer(result) {
                Rezify.batteryGuidance(context)?.let { mapOf("title" to it.title, "steps" to it.steps) }
            }
            "openBatterySettings" -> answer(result) {
                val intent = Rezify.batteryGuidance(context)?.intent
                val from: Context = binding?.activity ?: context
                if (from !is Activity) intent?.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                intent != null && runCatching { from.startActivity(intent) }.isSuccess
            }
            else -> result.notImplemented()
        }
    }

    private fun answer(result: MethodChannel.Result, block: suspend () -> Any?) {
        scope.launch {
            try {
                val v = block()
                result.success(if (v == Unit) null else v)
            } catch (e: CancellationException) {
                throw e // the engine is gone
            } catch (e: RezifyException) {
                result.error(
                    "server", e.message,
                    mapOf("status" to e.status, "retryable" to e.retryable, "retryAfterSeconds" to e.retryAfterSeconds),
                )
            } catch (e: UserChangedException) {
                result.error("user_changed", e.message, null)
            } catch (e: IllegalStateException) {
                result.error(if (started) "not_logged_in" else "not_started", e.message, null)
            } catch (e: Exception) {
                result.error("invalid_argument", e.message, null)
            }
        }
    }

    private fun enabled() = Build.VERSION.SDK_INT < 24 ||
        context.getSystemService(NotificationManager::class.java).areNotificationsEnabled()

    private fun requestPermission(result: MethodChannel.Result) {
        val activity = binding?.activity
        if (Build.VERSION.SDK_INT < 33 || activity == null ||
            context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED
        ) {
            result.success(enabled())
            return
        }
        permission += result
        if (permission.size == 1) Rezify.requestPermission(activity, REQUEST) // one dialog answers all
    }

    private fun answerPermission() {
        val waiting = permission.toList()
        permission.clear()
        waiting.forEach { it.success(enabled()) }
    }

    override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<out String>, grantResults: IntArray): Boolean {
        if (requestCode != REQUEST) return false
        answerPermission()
        return true
    }

    override fun onNewIntent(intent: Intent): Boolean {
        Rezify.handleOpen(intent) // kept until start
        return false // other plugins may want it too
    }

    override fun onAttachedToActivity(b: ActivityPluginBinding) {
        binding = b
        b.addOnNewIntentListener(this)
        b.addRequestPermissionsResultListener(this)
        Rezify.handleOpen(b.activity.intent) // the launch intent; kept until start
    }

    override fun onDetachedFromActivity() {
        binding?.removeOnNewIntentListener(this)
        binding?.removeRequestPermissionsResultListener(this)
        binding = null
        answerPermission()
    }

    override fun onReattachedToActivityForConfigChanges(b: ActivityPluginBinding) = onAttachedToActivity(b)
    override fun onDetachedFromActivityForConfigChanges() = onDetachedFromActivity()

    private companion object { const val REQUEST = 4101 }
}
