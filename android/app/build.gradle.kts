import java.io.File
import java.util.Properties
import org.gradle.api.artifacts.component.ModuleComponentIdentifier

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

// The licenses of what the app is made of, for the app's licenses screen
// (LicensesActivity): the Go modules in the core (build.sh lists them) and
// the libraries on the app's runtime classpath, with the texts of
// third_party/. A module or library whose license is not known here fails
// the build: add its text (Go) or its group below (all are Apache-2.0).
abstract class LicenseTexts : DefaultTask() {
    @get:InputFile abstract val goModules: RegularFileProperty
    @get:Input abstract val libraries: ListProperty<String>
    @get:InputDirectory abstract val thirdParty: DirectoryProperty
    @get:InputFile abstract val apache: RegularFileProperty
    @get:InputFiles abstract val goTexts: ConfigurableFileCollection
    @get:OutputDirectory abstract val output: DirectoryProperty

    private val rule = "\n" + "-".repeat(40) + "\n\n"

    @TaskAction
    fun write() {
        // Go: the same text once, under the names of all it covers
        val byText = linkedMapOf<String, MutableList<String>>()
        for (line in goModules.get().asFile.readLines().filter { it.isNotBlank() }) {
            val (module, version) = line.split(" ")
            val texts = if (module == "go") goTexts.files.toList() else {
                val dir = listOf("licenses", "android").map { thirdParty.dir("$it/$module").get().asFile }
                    .firstOrNull { File(it, "LICENSE").exists() }
                    ?: throw GradleException("no license text of $module: add third_party/licenses/$module/LICENSE")
                listOf("LICENSE", "PATENTS").map { File(dir, it) }.filter { it.exists() }
            }
            val name = if (module == "go") "The Go standard library ${version.removePrefix("go")}" else "$module $version"
            byText.getOrPut(texts.joinToString("\n") { it.readText().trim() + "\n" }) { mutableListOf() }.add(name)
        }

        // the libraries: all under the Apache License, with the NOTICE of those that have one
        val holders = linkedMapOf(
            Regex("androidx\\..*") to "The Android Open Source Project",
            Regex("com\\.google\\.guava:listenablefuture") to "The Guava Authors",
            Regex("org\\.jetbrains(\\.kotlinx?)?:.*") to "JetBrains s.r.o. and contributors",
        )
        val byHolder = linkedMapOf<String, MutableList<String>>()
        for (library in libraries.get()) {
            val holder = holders.entries.firstOrNull { it.key.matches(library.substringBeforeLast(":")) }?.value
                ?: throw GradleException("no license known for $library: see LicenseTexts in app/build.gradle.kts")
            byHolder.getOrPut(holder) { mutableListOf() }.add(library)
        }
        val notices = libraries.get().map { it.substringBefore(":") }.distinct()
            .map { thirdParty.file("android/$it/NOTICE").get().asFile }.filter { it.exists() }

        val out = StringBuilder("This app is free software under the Apache License 2.0. It contains the following software of others.\n")
        for ((text, names) in byText) out.append(rule).append(names.joinToString("\n")).append("\n\n").append(text)
        out.append(rule).append("Under the Apache License 2.0, as this app itself:\n")
        for ((holder, names) in byHolder) out.append("\nCopyright $holder:\n").append(names.joinToString("\n")).append("\n")
        for (n in notices) out.append("\n").append(n.readText().trimEnd()).append("\n")
        out.append("\n").append(apache.get().asFile.readText().trim('\n')).append("\n")
        output.file("licenses.txt").get().asFile.writeText(out.toString())
    }
}

androidComponents {
    onVariants { variant ->
        val name = variant.name.replaceFirstChar { it.uppercase() }
        val task = tasks.register<LicenseTexts>("licenseTexts$name") {
            goModules.set(layout.projectDirectory.file("libs/go-modules.txt"))
            goTexts.from(layout.projectDirectory.file("libs/go/LICENSE"), layout.projectDirectory.file("libs/go/PATENTS"))
            thirdParty.set(rootProject.layout.projectDirectory.dir("../third_party"))
            apache.set(rootProject.layout.projectDirectory.file("../LICENSE"))
            val runtime = variant.runtimeConfiguration
            libraries.set(provider {
                runtime.incoming.resolutionResult.allComponents
                    .mapNotNull { (it.id as? ModuleComponentIdentifier)?.displayName }
                    .filterNot { it.substringBeforeLast(":").endsWith("-bom") } // only versions, no code
                    .distinct().sorted()
            })
        }
        variant.sources.assets?.addGeneratedSourceDirectory(task, LicenseTexts::output)
    }
}

dependencies {
    // The Go core, bound by gomobile (build.sh): id.elpan.satellite.mobile.Mobile
    implementation(files("libs/satellite.aar"))
    implementation("androidx.work:work-runtime:2.9.1")
}
