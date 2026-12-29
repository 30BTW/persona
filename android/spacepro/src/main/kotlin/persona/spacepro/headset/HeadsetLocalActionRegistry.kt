package persona.spacepro.headset

import kotlinx.coroutines.CancellationException
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.api.PhoneToolResult
import persona.core.contracts.api.PhoneToolSpec

internal enum class HeadsetAppTarget(
    val id: String,
    val displayName: String,
    private val aliases: List<String>,
) {
    Feishu("feishu", "Feishu", listOf("飞书", "feishu")), // i18n-ignore: on-device app alias matched on headset
    Persona("persona", "Persona", listOf("persona")),
    Browser("browser", "Browser", listOf("浏览器", "browser")), // i18n-ignore: on-device app alias matched on headset
    Settings("settings", "Settings", listOf("设置", "系统设置", "settings")), // i18n-ignore: on-device app alias matched on headset
    Clock("clock", "Clock", listOf("时钟", "clock")), // i18n-ignore: on-device app alias matched on headset
    Photos("photos", "Photos", listOf("相册", "图库", "照片", "photos", "gallery")), // i18n-ignore: on-device app alias matched on headset
    Calendar("calendar", "Calendar", listOf("日历", "calendar")), // i18n-ignore: on-device app alias matched on headset
    Music("music", "Music", listOf("音乐", "music")), // i18n-ignore: on-device app alias matched on headset
    ;

    companion object {
        fun fromAlias(raw: String): HeadsetAppTarget? {
            val key = raw.trim().lowercase()
            if (key.isEmpty()) return null
            return entries.firstOrNull { target ->
                target.id == key || target.aliases.any { alias -> alias.lowercase() == key }
            }
        }
    }
}

internal enum class HeadsetMediaAction(val wire: String, val displayName: String) {
    Play("play", "play"),
    Pause("pause", "pause"),
    Toggle("toggle", "toggle playback"),
    Next("next", "next track"),
    Previous("previous", "previous track"),
    Stop("stop", "stop playback"),
    Status("status", "playback status"),
    ;

    companion object {
        fun fromWire(value: String): HeadsetMediaAction? =
            entries.firstOrNull { it.wire == value.trim().lowercase() }
    }
}

internal enum class HeadsetSettingsSection(val wire: String, val displayName: String) {
    Wifi("wifi", "Wi-Fi settings"),
    Bluetooth("bluetooth", "Bluetooth settings"),
    Display("display", "display settings"),
    Sound("sound", "sound settings"),
    Seethrough("seethrough", "see-through settings"),
    Boundary("boundary", "boundary settings"),
    Ipd("ipd", "IPD settings"),
    General("general", "system settings"),
    ;

    companion object {
        fun fromWire(value: String): HeadsetSettingsSection? =
            entries.firstOrNull { it.wire == value.trim().lowercase() }
    }
}

internal enum class HeadsetPhoneTool(val wireName: String) {
    Status("phone_headset_status"),
    VolumeSet("phone_headset_volume_set"),
    BrightnessSet("phone_headset_brightness_set"),
    AppOpen("phone_headset_app_open"),
    MediaControl("phone_headset_media_control"),
    TimerStart("phone_headset_timer_start"),
    ScreenshotLatest("phone_headset_screenshot_latest"),
    SettingsOpen("phone_headset_settings_open"),
    ;

    companion object {
        const val PREFIX: String = "phone_headset_"

        fun fromWire(name: String): HeadsetPhoneTool? = entries.firstOrNull { it.wireName == name }
    }
}

/**
 * Independent switches for the headset tools. Everything starts off: the master switch and every per-tool switch
 * must be on before a tool is announced to the hub or allowed to run.
 */
internal data class HeadsetToolSwitches(
    val masterEnabled: Boolean = false,
    val enabledTools: Set<HeadsetPhoneTool> = emptySet(),
) {
    fun isEnabled(tool: HeadsetPhoneTool): Boolean = masterEnabled && tool in enabledTools

    fun withMaster(enabled: Boolean): HeadsetToolSwitches = copy(masterEnabled = enabled)

    fun withTool(tool: HeadsetPhoneTool, enabled: Boolean): HeadsetToolSwitches =
        copy(enabledTools = if (enabled) enabledTools + tool else enabledTools - tool)
}

internal data class HeadsetStatusSnapshot(
    val batteryPercent: Int? = null,
    val charging: Boolean? = null,
    val mediaVolumePercent: Int? = null,
    val brightnessPercent: Int? = null,
    val networkType: String? = null,
)

internal data class HeadsetScreenshot(
    val id: String,
    val capturedAtMs: Long,
    val path: String? = null,
)

internal interface HeadsetLocalActionBackend {
    suspend fun readStatus(): HeadsetStatusSnapshot
    suspend fun setMediaVolume(percent: Int)
    suspend fun readMediaVolume(): Int?
    suspend fun setBrightness(percent: Int)
    suspend fun readBrightness(): Int?
    suspend fun launchApp(target: HeadsetAppTarget)
    suspend fun readForegroundApp(): HeadsetAppTarget?
    suspend fun launchStreaming()
    suspend fun readStreamingActive(): Boolean?
    suspend fun mediaControl(action: HeadsetMediaAction)
    suspend fun readPlaybackState(): String?
    suspend fun startTimer(durationSeconds: Long, label: String?): String?
    suspend fun readActiveTimerEndsAtMs(): Long?
    suspend fun readLatestScreenshot(): HeadsetScreenshot?
    suspend fun openSettings(section: HeadsetSettingsSection)
    suspend fun readOpenSettingsSection(): HeadsetSettingsSection?
}

internal data class HeadsetActionResult(
    val speech: String,
    val verified: Boolean,
    val isError: Boolean = false,
    /** The value read back from the device after the action, for the on-screen confirmation in the user's language. */
    val readback: String? = null,
) {
    fun toPhoneToolResult(): PhoneToolResult = PhoneToolResult.text(speech, isError)
}

internal object HeadsetPhoneToolCatalog {
    private fun string(description: String, values: List<String> = emptyList()) = buildJsonObject {
        put("type", "string")
        put("description", description)
        if (values.isNotEmpty()) put("enum", JsonArray(values.map(::JsonPrimitive)))
    }

    private fun integer(description: String, minimum: Int, maximum: Int) = buildJsonObject {
        put("type", "integer")
        put("description", description)
        put("minimum", minimum)
        put("maximum", maximum)
    }

    private fun spec(
        tool: HeadsetPhoneTool,
        description: String,
        properties: Map<String, JsonObject> = emptyMap(),
        required: List<String> = emptyList(),
    ) = PhoneToolSpec(tool.wireName, description, buildJsonObject {
        put("type", "object")
        put("additionalProperties", false)
        if (properties.isNotEmpty()) put("properties", JsonObject(properties))
        if (required.isNotEmpty()) put("required", JsonArray(required.map(::JsonPrimitive)))
    })

    val specs: Map<HeadsetPhoneTool, PhoneToolSpec> = linkedMapOf(
        HeadsetPhoneTool.Status to spec(
            HeadsetPhoneTool.Status,
            "Describe the person's headset: battery percentage and charging state, media volume, screen brightness " +
                "and current network type. Cheap and safe to call when you need context about the headset.",
        ),
        HeadsetPhoneTool.VolumeSet to spec(
            HeadsetPhoneTool.VolumeSet,
            "Set media volume on the person's headset. Returns the level read back from the headset.",
            mapOf("percent" to integer("Desired media volume percentage.", 0, 100)),
            listOf("percent"),
        ),
        HeadsetPhoneTool.BrightnessSet to spec(
            HeadsetPhoneTool.BrightnessSet,
            "Set display brightness on the person's headset. Returns the level read back when the headset exposes it.",
            mapOf("percent" to integer("Desired brightness percentage.", 0, 100)),
            listOf("percent"),
        ),
        HeadsetPhoneTool.AppOpen to spec(
            HeadsetPhoneTool.AppOpen,
            "Open an app on the person's headset. Returns the foreground app read back from the headset.",
            mapOf(
                "app" to string(
                    "App to open on the headset.",
                    HeadsetAppTarget.entries.map { it.id },
                ),
            ),
            listOf("app"),
        ),
        HeadsetPhoneTool.MediaControl to spec(
            HeadsetPhoneTool.MediaControl,
            "Control media playback on the person's headset. Returns the player state read back when available.",
            mapOf(
                "action" to string(
                    "Playback action to perform.",
                    HeadsetMediaAction.entries.map { it.wire },
                ),
            ),
            listOf("action"),
        ),
        HeadsetPhoneTool.TimerStart to spec(
            HeadsetPhoneTool.TimerStart,
            "Start a countdown timer on the person's headset. The person is reminded on their paired devices when it " +
                "ends, so they can take the headset off.",
            mapOf(
                "duration_seconds" to integer("Timer length in seconds.", 1, 86_400),
                "label" to string("Optional short label for the timer."),
            ),
            listOf("duration_seconds"),
        ),
        HeadsetPhoneTool.ScreenshotLatest to spec(
            HeadsetPhoneTool.ScreenshotLatest,
            "Return the most recent screenshot on the person's headset. Screenshots are taken with the system button " +
                "combination; this only reads the newest one.",
        ),
        HeadsetPhoneTool.SettingsOpen to spec(
            HeadsetPhoneTool.SettingsOpen,
            "Open a system settings page on the person's headset. Opening a page does not change the setting.",
            mapOf(
                "section" to string(
                    "Settings page to open.",
                    HeadsetSettingsSection.entries.map { it.wire },
                ),
            ),
            listOf("section"),
        ),
    )

    fun specFor(tool: HeadsetPhoneTool): PhoneToolSpec = specs.getValue(tool)
}

/**
 * Executes retractable headset local actions (from the local command matcher or the `phone_headset_*` tools through
 * the hub) and always reads the device value back before replying. When the read-back fails the reply says
 * "requested", never "set/done".
 */
internal class HeadsetLocalActionRegistry(
    private val backend: HeadsetLocalActionBackend,
) {
    val allSpecs: List<PhoneToolSpec> get() = HeadsetPhoneToolCatalog.specs.values.toList()

    fun specFor(tool: HeadsetPhoneTool): PhoneToolSpec = HeadsetPhoneToolCatalog.specFor(tool)

    fun specsFor(switches: HeadsetToolSwitches): List<PhoneToolSpec> =
        HeadsetPhoneTool.entries.filter(switches::isEnabled).map(HeadsetPhoneToolCatalog::specFor)

    suspend fun executeLocal(command: HeadsetLocalCommand): HeadsetActionResult = runActions {
        when (command) {
            is HeadsetLocalCommand.SetVolume -> applyVolume(command.percent)
            is HeadsetLocalCommand.AdjustVolume -> adjustVolume(command.deltaPercent)
            is HeadsetLocalCommand.SetBrightness -> applyBrightness(command.percent)
            is HeadsetLocalCommand.AdjustBrightness -> adjustBrightness(command.deltaPercent)
            HeadsetLocalCommand.QueryBattery -> queryBattery()
            HeadsetLocalCommand.QueryNetwork -> queryNetwork()
            is HeadsetLocalCommand.OpenApp -> openApp(command.target)
            HeadsetLocalCommand.SwitchStreaming -> switchStreaming()
            is HeadsetLocalCommand.MediaControl -> mediaControl(command.action)
        }
    }

    suspend fun executeTool(tool: HeadsetPhoneTool, args: JsonObject): HeadsetActionResult = runActions {
        when (tool) {
            HeadsetPhoneTool.Status -> statusAction()
            HeadsetPhoneTool.VolumeSet -> {
                val percent = args.intArg("percent", 0, 100)
                    ?: return@runActions invalid("percent must be an integer from 0 to 100.")
                applyVolume(percent)
            }
            HeadsetPhoneTool.BrightnessSet -> {
                val percent = args.intArg("percent", 0, 100)
                    ?: return@runActions invalid("percent must be an integer from 0 to 100.")
                applyBrightness(percent)
            }
            HeadsetPhoneTool.AppOpen -> {
                val target = args.stringArg("app")?.let(HeadsetAppTarget::fromAlias)
                    ?: return@runActions invalid(
                        "app must be one of ${HeadsetAppTarget.entries.joinToString(", ") { it.id }}.",
                    )
                openApp(target)
            }
            HeadsetPhoneTool.MediaControl -> {
                val action = args.stringArg("action")?.let(HeadsetMediaAction::fromWire)
                    ?: return@runActions invalid(
                        "action must be one of ${HeadsetMediaAction.entries.joinToString(", ") { it.wire }}.",
                    )
                mediaControl(action)
            }
            HeadsetPhoneTool.TimerStart -> {
                val duration = args.intArg("duration_seconds", 1, 86_400)
                    ?: return@runActions invalid("duration_seconds must be an integer from 1 to 86400.")
                val rawLabel = args["label"]
                val label = when {
                    rawLabel == null || rawLabel == JsonNull -> null
                    else -> args.stringArg("label")
                        ?: return@runActions invalid("label must be a string.")
                }
                startTimer(duration.toLong(), label)
            }
            HeadsetPhoneTool.ScreenshotLatest -> latestScreenshot()
            HeadsetPhoneTool.SettingsOpen -> {
                val section = args.stringArg("section")?.let(HeadsetSettingsSection::fromWire)
                    ?: return@runActions invalid(
                        "section must be one of ${HeadsetSettingsSection.entries.joinToString(", ") { it.wire }}.",
                    )
                openSettings(section)
            }
        }
    }

    private suspend fun applyVolume(percent: Int): HeadsetActionResult {
        val target = percent.coerceIn(0, 100)
        backend.setMediaVolume(target)
        val actual = backend.readMediaVolume()
        return when {
            actual == null -> HeadsetActionResult(
                speech = "Requested volume $target%; could not read back the current level.",
                verified = false,
            )
            actual == target -> HeadsetActionResult("Volume set to $actual%.", verified = true, readback = "$actual%")
            else -> HeadsetActionResult(
                speech = "Requested volume $target%; current level reads $actual%.",
                verified = false,
            )
        }
    }

    private suspend fun adjustVolume(deltaPercent: Int): HeadsetActionResult {
        val current = backend.readMediaVolume() ?: return HeadsetActionResult(
            speech = "Could not read the current volume; no change was made.",
            verified = false,
            isError = true,
        )
        return applyVolume((current + deltaPercent).coerceIn(0, 100))
    }

    private suspend fun applyBrightness(percent: Int): HeadsetActionResult {
        val target = percent.coerceIn(0, 100)
        backend.setBrightness(target)
        val actual = backend.readBrightness()
        return when {
            actual == null -> HeadsetActionResult(
                speech = "Requested brightness $target%; could not read back the current level.",
                verified = false,
            )
            actual == target -> HeadsetActionResult("Brightness set to $actual%.", verified = true, readback = "$actual%")
            else -> HeadsetActionResult(
                speech = "Requested brightness $target%; current level reads $actual%.",
                verified = false,
            )
        }
    }

    private suspend fun adjustBrightness(deltaPercent: Int): HeadsetActionResult {
        val current = backend.readBrightness() ?: return HeadsetActionResult(
            speech = "Could not read the current brightness; no change was made.",
            verified = false,
            isError = true,
        )
        return applyBrightness((current + deltaPercent).coerceIn(0, 100))
    }

    private suspend fun queryBattery(): HeadsetActionResult {
        val status = backend.readStatus()
        val battery = status.batteryPercent
            ?: return HeadsetActionResult("Could not read the headset battery level.", verified = false, isError = true)
        val charging = when (status.charging) {
            true -> ", charging"
            false -> ", not charging"
            null -> ""
        }
        return HeadsetActionResult("Battery is $battery%$charging.", verified = true, readback = "$battery%")
    }

    private suspend fun queryNetwork(): HeadsetActionResult {
        val status = backend.readStatus()
        val network = status.networkType?.takeIf(String::isNotBlank)
            ?: return HeadsetActionResult("Could not read the current network type.", verified = false, isError = true)
        return HeadsetActionResult("Network is $network.", verified = true, readback = network)
    }

    private suspend fun openApp(target: HeadsetAppTarget): HeadsetActionResult {
        backend.launchApp(target)
        return when (val foreground = backend.readForegroundApp()) {
            target -> HeadsetActionResult("Opened ${target.displayName}.", verified = true)
            null -> HeadsetActionResult(
                speech = "Requested opening ${target.displayName}; could not verify it is in the foreground.",
                verified = false,
            )
            else -> HeadsetActionResult(
                speech = "Requested opening ${target.displayName}; foreground app reads ${foreground.displayName}.",
                verified = false,
            )
        }
    }

    private suspend fun switchStreaming(): HeadsetActionResult {
        backend.launchStreaming()
        return when (backend.readStreamingActive()) {
            true -> HeadsetActionResult("Switched to streaming.", verified = true)
            null -> HeadsetActionResult(
                speech = "Requested switching to streaming; could not verify the connection.",
                verified = false,
            )
            false -> HeadsetActionResult(
                speech = "Requested switching to streaming; streaming is not active yet.",
                verified = false,
            )
        }
    }

    private suspend fun mediaControl(action: HeadsetMediaAction): HeadsetActionResult {
        if (action == HeadsetMediaAction.Status) {
            val state = backend.readPlaybackState()
                ?: return HeadsetActionResult("Could not read the player state.", verified = false, isError = true)
            return HeadsetActionResult("Player state is $state.", verified = true)
        }
        backend.mediaControl(action)
        val state = backend.readPlaybackState()
            ?: return HeadsetActionResult(
                speech = "Requested ${action.displayName}; could not read back the player state.",
                verified = false,
            )
        return when (action) {
            HeadsetMediaAction.Play ->
                if (state == "playing") {
                    HeadsetActionResult("Playback is playing.", verified = true)
                } else {
                    HeadsetActionResult("Requested play; player state reads $state.", verified = false)
                }
            HeadsetMediaAction.Pause ->
                if (state == "paused" || state == "stopped" || state == "idle") {
                    HeadsetActionResult("Playback is $state.", verified = true)
                } else {
                    HeadsetActionResult("Requested pause; player state reads $state.", verified = false)
                }
            else -> HeadsetActionResult("Player state is $state after ${action.displayName}.", verified = true)
        }
    }

    private suspend fun startTimer(durationSeconds: Long, label: String?): HeadsetActionResult {
        val timerId = backend.startTimer(durationSeconds, label)
            ?: return HeadsetActionResult("Could not start the timer.", verified = false, isError = true)
        val endAt = backend.readActiveTimerEndsAtMs()
        return if (endAt != null) {
            HeadsetActionResult(
                speech = "Timer started for $durationSeconds seconds (id $timerId); active timer ends at $endAt.",
                verified = true,
            )
        } else {
            HeadsetActionResult(
                speech = "Timer start requested for $durationSeconds seconds; could not verify the active timer.",
                verified = false,
            )
        }
    }

    private suspend fun latestScreenshot(): HeadsetActionResult {
        val shot = backend.readLatestScreenshot()
            ?: return HeadsetActionResult("No recent screenshot was found.", verified = false, isError = true)
        val path = shot.path?.let { ", path $it" }.orEmpty()
        return HeadsetActionResult(
            speech = "Latest screenshot found: ${shot.id} (captured at ${shot.capturedAtMs} ms$path).",
            verified = true,
        )
    }

    private suspend fun openSettings(section: HeadsetSettingsSection): HeadsetActionResult {
        backend.openSettings(section)
        return when (val current = backend.readOpenSettingsSection()) {
            section -> HeadsetActionResult("Opened ${section.displayName}.", verified = true)
            null -> HeadsetActionResult(
                speech = "Requested ${section.displayName}; could not verify it opened.",
                verified = false,
            )
            else -> HeadsetActionResult(
                speech = "Requested ${section.displayName}; current screen reads ${current.displayName}.",
                verified = false,
            )
        }
    }

    private suspend fun statusAction(): HeadsetActionResult {
        val snapshot = backend.readStatus()
        val battery = when (val percent = snapshot.batteryPercent) {
            null -> "battery unavailable"
            else -> {
                val charging = when (snapshot.charging) {
                    true -> ", charging"
                    false -> ", not charging"
                    null -> ""
                }
                "battery $percent%$charging"
            }
        }
        val volume = snapshot.mediaVolumePercent?.let { "media volume $it%" } ?: "media volume unavailable"
        val brightness = snapshot.brightnessPercent?.let { "brightness $it%" } ?: "brightness unavailable"
        val network = snapshot.networkType?.takeIf(String::isNotBlank)?.let { "network $it" }
            ?: "network unavailable"
        return HeadsetActionResult(
            speech = "Headset status: $battery, $volume, $brightness, $network.",
            verified = true,
        )
    }

    private fun invalid(message: String): HeadsetActionResult =
        HeadsetActionResult("Invalid argument: $message", verified = false, isError = true)

    private suspend fun runActions(block: suspend () -> HeadsetActionResult): HeadsetActionResult = try {
        block()
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (failure: Exception) {
        HeadsetActionResult(
            speech = "Action failed: ${failure.message ?: failure.javaClass.simpleName}",
            verified = false,
            isError = true,
        )
    }

    private fun JsonObject.intArg(key: String, minimum: Int, maximum: Int): Int? {
        val raw = this[key] ?: return null
        if (raw == JsonNull) return null
        val primitive = raw as? JsonPrimitive ?: return null
        if (primitive.isString) return null
        val value = primitive.content.toIntOrNull()
            ?: primitive.content.toDoubleOrNull()?.takeIf { it % 1.0 == 0.0 }?.toInt()
            ?: return null
        return value.coerceIn(minimum, maximum)
    }

    private fun JsonObject.stringArg(key: String): String? {
        val raw = this[key] ?: return null
        if (raw == JsonNull) return null
        val primitive = raw as? JsonPrimitive ?: return null
        if (!primitive.isString) return null
        return primitive.content.trim().takeIf(String::isNotEmpty)
    }
}
