package io.github.rezifylabs.sample

import android.app.Application
import io.github.rezifylabs.rezify.Rezify

class SampleApp : Application() {
    override fun onCreate() {
        super.onCreate()
        Rezify.init(this, BuildConfig.REZIFY_APP_KEY, BuildConfig.REZIFY_BASE_URL)
    }
}
