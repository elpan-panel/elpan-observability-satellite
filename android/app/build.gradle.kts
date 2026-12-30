import java.io.File
import java.util.Properties

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

// The satellite's version (build.sh passes the Go core's) names the APK.
val satelliteVersion = (findProperty("satelliteVersion") as String?) ?: "0.1.0-dev"
val satelliteVersionCode = ((findProperty("satelliteVersionCode") as String?) ?: "1").toInt()

// Release signing, when android/signing/ holds the key (gitignored, never
// committed; README.md): release.jks, and release.properties with
// storePassword, keyPassword and keyAlias.
val signingDir = rootProject.file("signing")
val signingProps = Properties().apply {
    val f = File(signingDir, "release.properties")
    if (f.exists()) f.inputStream().use { load(it) }
}

android {
    namespace = "id.elpan.satellite"
    compileSdk = 35
    buildToolsVersion = "35.0.0"

    defaultConfig {
        applicationId = "id.elpan.satellite"
        minSdk = 26
        targetSdk = 34
        versionCode = satelliteVersionCode
        versionName = satelliteVersion
    }
    buildFeatures {
        buildConfig = true
    }
    signingConfigs {
        if (File(signingDir, "release.jks").exists() && signingProps.getProperty("storePassword") != null) {
            create("release") {
                storeFile = File(signingDir, "release.jks")
                storePassword = signingProps.getProperty("storePassword")
                keyAlias = signingProps.getProperty("keyAlias") ?: "elpan-satellite"
                keyPassword = signingProps.getProperty("keyPassword")
            }
        }
    }
    buildTypes {
        release {
            // No R8: gomobile's generated classes are reached through JNI by
            // name, and shrinking would need keep rules for all of them.
            isMinifyEnabled = false
            signingConfigs.findByName("release")?.let { signingConfig = it }
        }
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions {
        jvmTarget = "17"
    }
}

dependencies {
    // The Go core, bound by gomobile (build.sh): id.elpan.satellite.mobile.Mobile
    implementation(files("libs/satellite.aar"))
    implementation("androidx.work:work-runtime:2.9.1")
}
