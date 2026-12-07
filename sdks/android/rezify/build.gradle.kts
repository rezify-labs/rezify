plugins {
    id("com.android.library")
    id("org.jetbrains.kotlin.android")
    `maven-publish`
    signing
}

group = "io.github.rezify-labs"
version = "0.1.0"

android {
    namespace = "io.github.rezifylabs.rezify"
    compileSdk = 35
    defaultConfig {
        minSdk = 23
        consumerProguardFiles("consumer-rules.pro")
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
        buildConfigField("String", "SDK_VERSION", "\"$version\"")
    }
    buildFeatures { buildConfig = true }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    publishing { singleVariant("release") { withSourcesJar(); withJavadocJar() } }
    testOptions { unitTests.isReturnDefaultValues = true }
    lint {
        warningsAsErrors = true
        abortOnError = true
        // New versions (dependencies, AGP, target API) appear all the time and depend on the
        // machine's SDK; pins move by review, not by lint.
        disable += setOf("GradleDependency", "NewerVersionAvailable", "AndroidGradlePluginVersion", "OldTargetApi")
    }
}

kotlin { jvmToolchain(17) }

dependencies {
    implementation("com.google.firebase:firebase-messaging:24.1.0")
    implementation("androidx.work:work-runtime-ktx:2.9.1")
    implementation("androidx.core:core-ktx:1.13.1")

    testImplementation("junit:junit:4.13.2")
    testImplementation("com.squareup.okhttp3:mockwebserver:4.12.0")
    testImplementation("org.json:json:20240303") // Android's org.json is a stub in JVM tests
    testImplementation("org.jetbrains.kotlinx:kotlinx-coroutines-test:1.8.1")

    androidTestImplementation("androidx.test:runner:1.6.2")
    androidTestImplementation("androidx.test.ext:junit:1.2.1")
    androidTestImplementation("androidx.work:work-testing:2.9.1")
}

// Published to Maven Central as io.github.rezify-labs:rezify-android. A release is staged
// into build/staging-deploy, signed with the local gpg key, then uploaded as one bundle
// (docs/operations/publishing-sdks.md):
//   ./gradlew :rezify:publishReleasePublicationToStagingRepository -Psign
afterEvaluate {
    publishing {
        publications.create<MavenPublication>("release") {
            artifactId = "rezify-android"
            from(components["release"])
            pom {
                name = "Rezify Android SDK"
                description = "Push notifications with a self-hosted Rezify server."
                url = "https://github.com/rezify-labs/rezify"
                licenses {
                    license {
                        name = "Apache-2.0"
                        url = "https://www.apache.org/licenses/LICENSE-2.0.txt"
                    }
                }
                developers {
                    developer {
                        id = "mdarifahammedreza"
                        name = "Md Arif Ahammed Reza"
                        url = "https://github.com/mdarifahammedreza"
                    }
                }
                scm {
                    url = "https://github.com/rezify-labs/rezify"
                    connection = "scm:git:https://github.com/rezify-labs/rezify.git"
                    developerConnection = "scm:git:ssh://git@github.com/rezify-labs/rezify.git"
                }
            }
        }
        repositories { maven { name = "staging"; url = uri(layout.buildDirectory.dir("staging-deploy")) } }
    }
    // Signed only when asked, so local builds and CI need no key.
    if (providers.gradleProperty("sign").isPresent) {
        signing {
            useGpgCmd()
            sign(publishing.publications["release"])
        }
    }
}
