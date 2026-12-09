import groovy.json.JsonSlurper
import java.util.Properties
import javax.inject.Inject
import org.gradle.process.ExecOperations
import org.gradle.work.DisableCachingByDefault

plugins {
    id("persona.android.library")
}

val vtWorkspace = rootProject.layout.projectDirectory.dir("../native/terminal-vt")
val nativeInputs = fileTree(vtWorkspace) {
    include("upstream.json", "c/**", "jni/**", "patches/**")
    include("scripts/build-android.sh", "scripts/common.sh", "scripts/build_support.py", "scripts/android-package-report.py")
}
val upstream = JsonSlurper().parseText(providers.fileContents(vtWorkspace.file("upstream.json")).asText.get()) as Map<*, *>
val androidPin = upstream["android"] as Map<*, *>
val pinnedNdkVersion = androidPin["version"] as String
val nativeApi = androidPin["api"] as Number
val sdkPath = providers.environmentVariable("ANDROID_HOME")
    .orElse(providers.environmentVariable("ANDROID_SDK_ROOT"))
    .orElse(providers.gradleProperty("sdk.dir"))
    .orElse(providers.fileContents(rootProject.layout.projectDirectory.file("local.properties")).asText.map { contents ->
        Properties().apply { load(contents.reader()) }.getProperty("sdk.dir")
    })
val hostOs = org.gradle.internal.os.OperatingSystem.current()
val ndkHost = when {
    hostOs.isMacOsX -> "darwin-x86_64"
    hostOs.isLinux -> "linux-x86_64"
    else -> error("Unsupported Android NDK host: ${hostOs.name}")
}
val resolvedNdk = layout.dir(providers.environmentVariable("ANDROID_NDK_HOME")
    .orElse(providers.environmentVariable("ANDROID_NDK_ROOT"))
    .orElse(sdkPath.map { "$it/ndk/$pinnedNdkVersion" })
    .map(::File))
val ndkTools = "toolchains/llvm/prebuilt/$ndkHost"
val ndkInputs = fileTree(resolvedNdk) {
    include("source.properties")
    include(
        "$ndkTools/bin/aarch64-linux-android${nativeApi}-clang", "$ndkTools/bin/x86_64-linux-android${nativeApi}-clang",
        "$ndkTools/bin/clang", "$ndkTools/bin/clang-??", "$ndkTools/bin/lld", "$ndkTools/bin/ld.lld",
        "$ndkTools/bin/llvm-readelf", "$ndkTools/bin/llvm-readobj", "$ndkTools/bin/llvm-strip", "$ndkTools/bin/llvm-objcopy",
        "$ndkTools/lib/clang/*/include/**", "$ndkTools/lib/clang/*/lib/linux/libclang_rt.builtins-aarch64-android.a",
        "$ndkTools/lib/clang/*/lib/linux/libclang_rt.builtins-x86_64-android.a",
        "$ndkTools/sysroot/usr/include/**", "$ndkTools/sysroot/usr/lib/aarch64-linux-android/**",
        "$ndkTools/sysroot/usr/lib/x86_64-linux-android/**",
    )
}
val allAbis = listOf("arm64-v8a", "x86_64")
val debugAbis = providers.gradleProperty("persona.abis").orNull?.let { value ->
    value.split(',').map(String::trim).filter(String::isNotEmpty).distinct().also { abis ->
        require(abis.isNotEmpty() && abis.all(allAbis::contains)) {
            "persona.abis must list one or more of ${allAbis.joinToString(", ")}, separated by commas (got '$value')"
        }
    }
} ?: allAbis

@DisableCachingByDefault(because = "Unstripped ELF debug information records checkout paths")
abstract class BuildAndroidTerminalVt @Inject constructor(private val execOperations: ExecOperations) : DefaultTask() {
    @get:InputFiles @get:PathSensitive(PathSensitivity.RELATIVE)
    abstract val sources: ConfigurableFileCollection

    @get:InputFiles @get:PathSensitive(PathSensitivity.RELATIVE)
    abstract val ndkToolchain: ConfigurableFileCollection

    @get:Input abstract val abis: ListProperty<String>
    @get:Input abstract val host: Property<String>
    @get:Input abstract val jobs: Property<String>
    @get:Internal abstract val workspace: DirectoryProperty
    @get:Internal abstract val ndk: DirectoryProperty
    @get:OutputDirectory abstract val jniDirectory: DirectoryProperty
    @get:OutputDirectory abstract val symbolsDirectory: DirectoryProperty
    @get:OutputDirectory abstract val reportsDirectory: DirectoryProperty

    @TaskAction fun build() {
        val ndkRoot = requireNotNull(ndk.orNull) {
            "Set ANDROID_HOME or ANDROID_NDK_HOME to build the Persona Terminal VT Android libraries"
        }
        execOperations.exec {
            workingDir = workspace.get().asFile
            environment("ANDROID_NDK_HOME", ndkRoot.asFile.absolutePath)
            environment("PERSONA_ANDROID_ABIS", abis.get().joinToString(" "))
            environment("PERSONA_TERMINAL_VT_JOBS", jobs.get())
            // The native script strips the package and verifies both copies with llvm-readelf before publishing either.
            commandLine(
                "bash", "scripts/build-android.sh", jniDirectory.get().asFile.absolutePath,
                symbolsDirectory.get().asFile.absolutePath, reportsDirectory.get().asFile.absolutePath,
            )
        }
    }
}

tasks.withType<BuildAndroidTerminalVt>().configureEach {
    sources.from(nativeInputs)
    ndkToolchain.from(ndkInputs)
    host.set("$ndkHost/${providers.systemProperty("os.arch").get()}")
    workspace.set(vtWorkspace)
    ndk.set(resolvedNdk)
    jobs.set(providers.environmentVariable("PERSONA_TERMINAL_VT_JOBS").orElse("2"))
}

val nativeBuilds = listOf("debug", "release").associateWith { buildType ->
    tasks.register<BuildAndroidTerminalVt>("buildAndroid${buildType.replaceFirstChar(Char::uppercaseChar)}TerminalVt") {
        description = "Builds and verifies the JNI libraries for the $buildType Android Terminal VT package."
        abis.set(if (buildType == "release") allAbis else debugAbis)
        jniDirectory.set(layout.buildDirectory.dir("native/jni/$buildType"))
        symbolsDirectory.set(layout.buildDirectory.dir("native/symbols/$buildType"))
        reportsDirectory.set(layout.buildDirectory.dir("reports/native/$buildType"))
    }
}

@CacheableTask
abstract class PackageTerminalVtNotices : DefaultTask() {
    @get:InputFile @get:PathSensitive(PathSensitivity.NONE)
    abstract val notices: RegularFileProperty
    @get:OutputDirectory abstract val assets: DirectoryProperty

    @TaskAction fun copy() {
        val packagedNotices = assets.get().file("notices/persona-terminal-vt/THIRD_PARTY_NOTICES.md").asFile
        notices.get().asFile.copyTo(packagedNotices, overwrite = true)
    }
}

val packageTerminalVtNotices = tasks.register<PackageTerminalVtNotices>("packageTerminalVtNotices") {
    notices.set(vtWorkspace.file("THIRD_PARTY_NOTICES.md"))
    assets.set(layout.buildDirectory.dir("generated/terminalVtNotices"))
}

android {
    namespace = "persona.core.terminalvt.android"
    ndkVersion = pinnedNdkVersion
    defaultConfig {
        consumerProguardFiles("consumer-rules.pro")
    }
    packaging {
        jniLibs { useLegacyPackaging = false }
    }
}

androidComponents {
    onVariants { variant ->
        val nativeBuild = nativeBuilds.getValue(checkNotNull(variant.buildType))
        variant.sources.jniLibs?.addGeneratedSourceDirectory(nativeBuild) { it.jniDirectory }
        variant.sources.assets?.addGeneratedSourceDirectory(packageTerminalVtNotices) { it.assets }
    }
}

dependencies {
    api(project(":core:terminal-vt"))
    testImplementation(libs.junit)
}
