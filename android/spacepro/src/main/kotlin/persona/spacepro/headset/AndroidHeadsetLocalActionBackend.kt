package persona.spacepro.headset

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.media.AudioManager
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.BatteryManager
import android.os.SystemClock
import android.provider.AlarmClock
import android.provider.Settings
import android.view.KeyEvent
import kotlin.math.roundToInt
import kotlinx.coroutines.delay

/**
 * Runs the headset's local actions with what an ordinary app may do, without asking for further permissions.
 *
 * What this cannot do throws, and what it cannot read back returns null: the registry then reports "failed" or "not
 * confirmed" instead of success. Changing the brightness (`WRITE_SETTINGS`), reading screenshots (media access), starting
 * timers (`SET_ALARM`) and switching to streaming (no public entry) are therefore not in [SUPPORTED_TOOLS].
 */
internal class AndroidHeadsetLocalActionBackend(context: Context) : HeadsetLocalActionBackend {
    private val app = context.applicationContext
    private val audio get() = app.getSystemService(Context.AUDIO_SERVICE) as? AudioManager

    /** The last percentage asked for and the volume step it became; most percentages have no step of their own. */
    @Volatile
    private var requestedVolume: Pair<Int, Int>? = null

    override suspend fun readStatus(): HeadsetStatusSnapshot {
        val battery = app.getSystemService(BatteryManager::class.java)
        return HeadsetStatusSnapshot(
            batteryPercent = battery?.getIntProperty(BatteryManager.BATTERY_PROPERTY_CAPACITY)?.takeIf { it in 0..100 },
            charging = battery?.isCharging,
            mediaVolumePercent = readMediaVolume(),
            brightnessPercent = readBrightness(),
            networkType = readNetworkType(),
        )
    }

    override suspend fun setMediaVolume(percent: Int) {
        val manager = audio ?: throw UnsupportedOperationException("no audio service")
        val step = HeadsetVolumeScale.stepFor(percent, manager.getStreamMaxVolume(AudioManager.STREAM_MUSIC))
        manager.setStreamVolume(AudioManager.STREAM_MUSIC, step, 0)
        requestedVolume = percent to step
    }

    override suspend fun readMediaVolume(): Int? {
        val manager = audio ?: return null
        val max = manager.getStreamMaxVolume(AudioManager.STREAM_MUSIC)
        val step = manager.getStreamVolume(AudioManager.STREAM_MUSIC)
        return HeadsetVolumeScale.percentFor(step, max, requestedVolume)
    }

    override suspend fun setBrightness(percent: Int): Unit =
        throw UnsupportedOperationException("changing the brightness needs a system permission Persona does not request")

    override suspend fun readBrightness(): Int? = runCatching {
        val raw = Settings.System.getInt(app.contentResolver, Settings.System.SCREEN_BRIGHTNESS)
        (raw * 100f / MAX_BRIGHTNESS).roundToInt().coerceIn(0, 100)
    }.getOrNull()

    override suspend fun launchApp(target: HeadsetAppTarget) = start(
        when (target) {
            HeadsetAppTarget.Feishu -> Intent(Intent.ACTION_MAIN)
                .addCategory(Intent.CATEGORY_LAUNCHER).setPackage(FEISHU_PACKAGE)
            HeadsetAppTarget.Persona -> app.packageManager.getLaunchIntentForPackage(app.packageName)
                ?: throw UnsupportedOperationException("no launch entry")
            HeadsetAppTarget.Browser -> Intent.makeMainSelectorActivity(Intent.ACTION_MAIN, Intent.CATEGORY_APP_BROWSER)
            HeadsetAppTarget.Settings -> Intent(Settings.ACTION_SETTINGS)
            HeadsetAppTarget.Clock -> Intent(AlarmClock.ACTION_SHOW_ALARMS)
            HeadsetAppTarget.Photos -> Intent.makeMainSelectorActivity(Intent.ACTION_MAIN, Intent.CATEGORY_APP_GALLERY)
            HeadsetAppTarget.Calendar -> Intent.makeMainSelectorActivity(Intent.ACTION_MAIN, Intent.CATEGORY_APP_CALENDAR)
            HeadsetAppTarget.Music -> Intent.makeMainSelectorActivity(Intent.ACTION_MAIN, Intent.CATEGORY_APP_MUSIC)
        },
    )

    /** Android does not tell an ordinary app which other app is in front. */
    override suspend fun readForegroundApp(): HeadsetAppTarget? = null

    override suspend fun launchStreaming(): Unit =
        throw UnsupportedOperationException("the headset offers no public way to switch to streaming")

    override suspend fun readStreamingActive(): Boolean? = null

    override suspend fun mediaControl(action: HeadsetMediaAction) {
        val manager = audio ?: throw UnsupportedOperationException("no audio service")
        val key = when (action) {
            HeadsetMediaAction.Play -> KeyEvent.KEYCODE_MEDIA_PLAY
            HeadsetMediaAction.Pause -> KeyEvent.KEYCODE_MEDIA_PAUSE
            HeadsetMediaAction.Toggle -> KeyEvent.KEYCODE_MEDIA_PLAY_PAUSE
            HeadsetMediaAction.Next -> KeyEvent.KEYCODE_MEDIA_NEXT
            HeadsetMediaAction.Previous -> KeyEvent.KEYCODE_MEDIA_PREVIOUS
            HeadsetMediaAction.Stop -> KeyEvent.KEYCODE_MEDIA_STOP
            HeadsetMediaAction.Status -> return
        }
        val now = SystemClock.uptimeMillis()
        manager.dispatchMediaKeyEvent(KeyEvent(now, now, KeyEvent.ACTION_DOWN, key, 0))
        manager.dispatchMediaKeyEvent(KeyEvent(now, now, KeyEvent.ACTION_UP, key, 0))
        // The player reacts on its own time; reading at once would report the state before the key.
        delay(MEDIA_SETTLE_MS)
    }

    override suspend fun readPlaybackState(): String? =
        audio?.let { if (it.isMusicActive) "playing" else "paused" }

    override suspend fun startTimer(durationSeconds: Long, label: String?): String =
        throw UnsupportedOperationException("starting a timer needs a permission Persona does not request")

    override suspend fun readActiveTimerEndsAtMs(): Long? = null

    override suspend fun readLatestScreenshot(): HeadsetScreenshot =
        throw UnsupportedOperationException("reading screenshots needs a permission Persona does not request")

    override suspend fun openSettings(section: HeadsetSettingsSection) = start(
        Intent(
            when (section) {
                HeadsetSettingsSection.Wifi -> Settings.ACTION_WIFI_SETTINGS
                HeadsetSettingsSection.Bluetooth -> Settings.ACTION_BLUETOOTH_SETTINGS
                HeadsetSettingsSection.Display -> Settings.ACTION_DISPLAY_SETTINGS
                HeadsetSettingsSection.Sound -> Settings.ACTION_SOUND_SETTINGS
                HeadsetSettingsSection.General -> Settings.ACTION_SETTINGS
                HeadsetSettingsSection.Seethrough, HeadsetSettingsSection.Boundary, HeadsetSettingsSection.Ipd ->
                    throw UnsupportedOperationException("the headset offers no public entry for ${section.displayName}")
            },
        ),
    )

    override suspend fun readOpenSettingsSection(): HeadsetSettingsSection? = null

    private fun readNetworkType(): String? {
        val manager = app.getSystemService(ConnectivityManager::class.java) ?: return null
        val capabilities = manager.getNetworkCapabilities(manager.activeNetwork ?: return null) ?: return null
        return when {
            capabilities.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) -> "Wi-Fi"
            capabilities.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET) -> "Ethernet"
            capabilities.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR) -> "Cellular"
            capabilities.hasTransport(NetworkCapabilities.TRANSPORT_VPN) -> "VPN"
            else -> null
        }
    }

    private fun start(intent: Intent) {
        try {
            app.startActivity(intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        } catch (missing: ActivityNotFoundException) {
            throw UnsupportedOperationException("the headset has no app for this", missing)
        }
    }

    companion object {
        /** The tools that can really act on this device; only these may be switched on and announced to the hub. */
        val SUPPORTED_TOOLS: Set<HeadsetPhoneTool> = setOf(
            HeadsetPhoneTool.Status,
            HeadsetPhoneTool.VolumeSet,
            HeadsetPhoneTool.AppOpen,
            HeadsetPhoneTool.MediaControl,
            HeadsetPhoneTool.SettingsOpen,
        )
        private const val FEISHU_PACKAGE = "com.ss.android.lark"
        private const val MAX_BRIGHTNESS = 255f
        private const val MEDIA_SETTLE_MS = 300L
    }
}

/** Converts between percentages and the headset's coarse volume steps. */
internal object HeadsetVolumeScale {
    fun stepFor(percent: Int, max: Int): Int = (percent.coerceIn(0, 100) * max / 100f).roundToInt().coerceIn(0, max)

    /** Reads [step] back as the percentage that was asked for while the device still sits on that request's step. */
    fun percentFor(step: Int, max: Int, requested: Pair<Int, Int>?): Int? = when {
        max <= 0 -> null
        requested != null && requested.second == step -> requested.first
        else -> (step * 100f / max).roundToInt()
    }
}
