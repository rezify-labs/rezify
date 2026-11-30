package io.github.rezifylabs.rezify

import android.app.Activity
import android.app.Application
import android.content.ContentProvider
import android.content.ContentValues
import android.database.Cursor
import android.net.Uri
import android.os.Bundle
import kotlinx.coroutines.flow.MutableStateFlow

/** Whether the app has an activity on screen. */
internal object Visibility : Application.ActivityLifecycleCallbacks {
    val visible = MutableStateFlow(false)
    private var started = 0

    override fun onActivityStarted(activity: Activity) { visible.value = ++started > 0 }
    override fun onActivityStopped(activity: Activity) { visible.value = --started > 0 }
    override fun onActivityCreated(activity: Activity, savedInstanceState: Bundle?) = Unit
    override fun onActivityResumed(activity: Activity) = Unit
    override fun onActivityPaused(activity: Activity) = Unit
    override fun onActivitySaveInstanceState(activity: Activity, outState: Bundle) = Unit
    override fun onActivityDestroyed(activity: Activity) = Unit
}

/**
 * Counts activities from the start of the process: Flutter and React Native call init when
 * their activity is already on screen. Holds no data.
 */
internal class VisibilityProvider : ContentProvider() {
    override fun onCreate(): Boolean {
        (context?.applicationContext as? Application)?.registerActivityLifecycleCallbacks(Visibility)
        return true
    }

    override fun query(uri: Uri, projection: Array<out String>?, selection: String?, args: Array<out String>?, order: String?): Cursor? = null
    override fun getType(uri: Uri): String? = null
    override fun insert(uri: Uri, values: ContentValues?): Uri? = null
    override fun delete(uri: Uri, selection: String?, args: Array<out String>?) = 0
    override fun update(uri: Uri, values: ContentValues?, selection: String?, args: Array<out String>?) = 0
}
