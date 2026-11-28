package io.github.rezifylabs.rezify

import android.annotation.SuppressLint
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.PowerManager
import android.provider.Settings

/**
 * What to show the user so the phone's battery saver stops killing push: the settings
 * screen to open and a short explanation. Null when nothing is needed.
 */
data class BatteryGuidance(val intent: Intent, val title: String, val steps: String)

internal object Oem {
    /** A vendor's own auto-start or battery screen, tried before the system one. */
    data class Screen(val pkg: String, val cls: String)

    data class Advice(val title: String, val steps: String, val screens: List<Screen>)

    fun advice(manufacturer: String): Advice? = when (manufacturer.lowercase().trim()) {
        "xiaomi", "redmi", "poco" -> Advice(
            "Allow autostart",
            "Turn on Autostart for this app, then set Battery saver to No restrictions.",
            listOf(Screen("com.miui.securitycenter", "com.miui.permcenter.autostart.AutoStartManagementActivity")),
        )
        "oppo", "realme", "oneplus" -> Advice(
            "Allow background activity",
            "Allow this app to run in the background and to auto-launch.",
            listOf(
                Screen("com.coloros.safecenter", "com.coloros.safecenter.permission.startup.StartupAppListActivity"),
                Screen("com.oplus.safecenter", "com.oplus.safecenter.startupapp.StartupAppListActivity"),
            ),
        )
        "vivo", "iqoo" -> Advice(
            "Allow background power use",
            "Allow high background power consumption and auto-start for this app.",
            listOf(Screen("com.vivo.permissionmanager", "com.vivo.permissionmanager.activity.BgStartUpManagerActivity")),
        )
        "huawei", "honor" -> Advice(
            "Manage app launch manually",
            "In App launch, switch this app to Manage manually and allow all three options.",
            listOf(Screen("com.huawei.systemmanager", "com.huawei.systemmanager.startupmgr.ui.StartupNormalAppListActivity")),
        )
        "samsung" -> Advice(
            "Never put this app to sleep",
            "In Battery, set this app to Unrestricted, and keep it out of Sleeping apps.",
            emptyList(),
        )
        else -> null
    }

    const val GENERIC_TITLE = "Turn off battery optimisation"
    const val GENERIC_STEPS = "Allow this app to ignore battery optimisation, so notifications arrive on time."
}

internal object Battery {
    fun guidance(context: Context, manufacturer: String = Build.MANUFACTURER): BatteryGuidance? {
        val pm = context.getSystemService(Context.POWER_SERVICE) as PowerManager
        val exempt = pm.isIgnoringBatteryOptimizations(context.packageName)
        val advice = Oem.advice(manufacturer)
        // Vendor savers kill apps even when Android's own optimisation is off.
        if (exempt && advice == null) return null
        val pmgr = context.packageManager
        advice?.screens?.forEach { s ->
            val i = Intent().setComponent(ComponentName(s.pkg, s.cls)).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            if (i.resolveActivity(pmgr) != null) return BatteryGuidance(i, advice.title, advice.steps)
        }
        val intent = if (!exempt) optOutIntent(context) else appDetails(context)
        return BatteryGuidance(intent, advice?.title ?: Oem.GENERIC_TITLE, advice?.steps ?: Oem.GENERIC_STEPS)
    }

    // Opens the system's list rather than asking directly, which Play allows only for some apps.
    @SuppressLint("BatteryLife")
    private fun optOutIntent(context: Context): Intent {
        val list = Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        return if (list.resolveActivity(context.packageManager) != null) list else appDetails(context)
    }

    private fun appDetails(context: Context) =
        Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.fromParts("package", context.packageName, null))
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
}
