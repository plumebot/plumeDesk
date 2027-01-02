import java.util.Properties

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

val appVersionName = (project.findProperty("versionName") as String?) ?: "0.1.11"
val appVersionCode = ((project.findProperty("versionCode") as String?)?.toIntOrNull()) ?: 12
val requireReleaseSigning = (project.findProperty("requireReleaseSigning") as String?)?.toBoolean() ?: false

val keystoreProps = Properties().apply {
    val f = rootProject.file("keystore.properties")
    if (f.exists()) {
        f.inputStream().use { load(it) }
    }
}

fun resolveSigningValue(envKey: String, propKey: String): String? {
    val envVal = System.getenv(envKey)?.takeIf { it.isNotBlank() }
    if (envVal != null) return envVal
    return keystoreProps.getProperty(propKey)?.takeIf { it.isNotBlank() }
}

android {
    namespace = "io.plumebot.plumedesk"
    compileSdk = 35

    defaultConfig {
        applicationId = "io.plumebot.plumedesk"
        minSdk = 26
        targetSdk = 35
        versionCode = appVersionCode
        versionName = appVersionName
    }

    buildFeatures {
        buildConfig = true
    }

    val rawKsPath = resolveSigningValue("ANDROID_KEYSTORE_PATH", "storeFile")
    val ksFile = rawKsPath?.let { p ->
        val candidate = file(p)
        if (candidate.exists()) candidate else rootProject.file(p)
    }
    val ksPass = resolveSigningValue("ANDROID_KEYSTORE_PASSWORD", "storePassword")
    val keyAlias = resolveSigningValue("ANDROID_KEY_ALIAS", "keyAlias")
    val keyPass = resolveSigningValue("ANDROID_KEY_PASSWORD", "keyPassword")
    val hasReleaseKey = ksFile != null && ksFile.exists() && !ksPass.isNullOrBlank() && !keyAlias.isNullOrBlank()

    signingConfigs {
        if (hasReleaseKey) {
            create("release") {
                storeFile = ksFile!!
                storePassword = ksPass
                this.keyAlias = keyAlias
                keyPassword = keyPass?.takeIf { it.isNotBlank() } ?: ksPass
            }
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            signingConfig = if (hasReleaseKey) {
                signingConfigs.getByName("release")
            } else if (requireReleaseSigning) {
                throw GradleException("Release keystore is required when -PrequireReleaseSigning=true is specified.")
            } else {
                logger.warn("WARNING: Release keystore not configured; falling back to debug signing. Overwrite updates will fail across different build environments.")
                signingConfigs.getByName("debug")
            }
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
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
    implementation("androidx.core:core-ktx:1.15.0")
    implementation("androidx.appcompat:appcompat:1.7.0")
    implementation("androidx.activity:activity-ktx:1.9.3")
    implementation("androidx.webkit:webkit:1.12.1")
}
