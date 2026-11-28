package io.github.rezifylabs.sample

import android.app.Activity
import android.os.Build
import android.os.Bundle
import android.text.InputType
import android.view.WindowInsets
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.TextView
import io.github.rezifylabs.rezify.Rezify
import io.github.rezifylabs.rezify.RezifyException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.MainScope
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch

/** Log in with an id and the hash your backend computed, then send yourself a push. */
class MainActivity : Activity() {
    private val scope: CoroutineScope = MainScope()

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val pad = (16 * resources.displayMetrics.density).toInt()
        val status = TextView(this)
        val id = EditText(this).apply { hint = "external id"; isSingleLine = true }
        val hash = EditText(this).apply {
            hint = "hash from your backend"; isSingleLine = true
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
        }
        fun button(label: String, action: () -> Unit) = Button(this).apply { text = label; setOnClickListener { action() } }
        setContentView(LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(pad, pad, pad, pad)
            // Target SDK 35 draws edge to edge: keep the fields below the status and action bars.
            setOnApplyWindowInsetsListener { v, insets ->
                val top = if (Build.VERSION.SDK_INT >= 30) {
                    insets.getInsets(WindowInsets.Type.systemBars() or WindowInsets.Type.displayCutout()).top
                } else {
                    @Suppress("DEPRECATION") insets.systemWindowInsetTop
                }
                v.setPadding(pad, pad + top, pad, pad)
                insets
            }
            addView(id)
            addView(hash)
            addView(button("Log in") { Rezify.login(id.text.toString(), hash.text.toString()); status.text = "login queued" })
            addView(button("Log out") { Rezify.logout(); status.text = "logout queued" })
            addView(button("Allow notifications") { Rezify.requestPermission(this@MainActivity) })
            addView(button("Battery advice") {
                val g = Rezify.batteryGuidance(this@MainActivity)
                if (g == null) status.text = "nothing needed" else { status.text = "${g.title}: ${g.steps}"; startActivity(g.intent) }
            })
            addView(button("Show preferences") {
                scope.launch(Dispatchers.Main) {
                    status.text = try { Rezify.getPreferences().toString() } catch (e: RezifyException) { "error ${e.status}: ${e.message}" }
                }
            })
            addView(status)
        })
    }

    override fun onDestroy() {
        scope.cancel()
        super.onDestroy()
    }
}
