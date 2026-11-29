package io.github.rezifylabs.rezify

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import com.google.firebase.messaging.FirebaseMessagingService
import com.google.firebase.messaging.RemoteMessage

/**
 * Registers new FCM tokens and shows notifications that arrive while the app is in the
 * foreground (in the background the system tray shows them itself). Apps with their own
 * FirebaseMessagingService call [Rezify.onNewToken] and [Notifications.show] instead.
 */
open class RezifyMessagingService : FirebaseMessagingService() {
    override fun onNewToken(token: String) = Rezify.onNewToken(this, token)

    override fun onMessageReceived(message: RemoteMessage) {
        val n = message.notification ?: return
        Notifications.show(this, n.title, n.body, message.data)
    }
}

object Notifications {
    const val CHANNEL = "rezify_default"

    internal fun ensureChannel(context: Context) {
        if (Build.VERSION.SDK_INT < 26) return
        val nm = context.getSystemService(NotificationManager::class.java) ?: return
        if (nm.getNotificationChannel(CHANNEL) == null) {
            nm.createNotificationChannel(NotificationChannel(CHANNEL, "Notifications", NotificationManager.IMPORTANCE_DEFAULT))
        }
    }

    /** Shows a notification whose tap opens the app with the push data, so the open is reported. */
    @JvmStatic
    fun show(context: Context, title: String?, body: String?, data: Map<String, String>) {
        if (Build.VERSION.SDK_INT >= 33 &&
            ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
        ) return
        ensureChannel(context)
        val launch = context.packageManager.getLaunchIntentForPackage(context.packageName) ?: return
        data.forEach { (k, v) -> launch.putExtra(k, v) }
        val nid = Registration.notificationId(data)
        // One id per notification for both, so an older tap never opens with newer extras.
        val id = nid?.hashCode() ?: System.currentTimeMillis().toInt()
        val tap = PendingIntent.getActivity(
            context, id, launch,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val n = NotificationCompat.Builder(context, CHANNEL)
            .setSmallIcon(context.applicationInfo.icon)
            .setContentTitle(title)
            .setContentText(body)
            .setAutoCancel(true)
            .setContentIntent(tap)
            .build()
        NotificationManagerCompat.from(context).notify(id, n)
    }
}
