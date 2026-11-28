plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

// The owner's Firebase config stays out of git; without it the sample still builds.
if (file("google-services.json").exists()) apply(plugin = "com.google.gms.google-services")

android {
    namespace = "io.github.rezifylabs.sample"
    compileSdk = 35
    defaultConfig {
        // Must match the package in google-services.json when you test with real pushes.
        applicationId = (project.findProperty("rezify.sample.applicationId") as String?) ?: "io.github.rezifylabs.sample"
        minSdk = 23
        targetSdk = 35
        versionCode = 1
        versionName = "0.1.0"
        buildConfigField("String", "REZIFY_APP_KEY", "\"${project.findProperty("rezify.appKey") ?: "pk_test_replace_me"}\"")
        buildConfigField("String", "REZIFY_BASE_URL", "\"${project.findProperty("rezify.baseUrl") ?: "http://10.0.2.2:8080"}\"")
    }
    buildFeatures { buildConfig = true }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    lint {
        warningsAsErrors = true
        abortOnError = true
        disable += setOf("GradleDependency", "NewerVersionAvailable", "AndroidGradlePluginVersion", "OldTargetApi", "SetTextI18n", "HardcodedText")
    }
}

kotlin { jvmToolchain(17) }

dependencies {
    implementation(project(":rezify"))
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.8.1")
}
