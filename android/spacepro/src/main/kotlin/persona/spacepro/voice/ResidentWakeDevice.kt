package persona.spacepro.voice

import android.Manifest
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.PackageManager
import android.media.AudioManager
import android.media.AudioRecordingConfiguration
import android.os.Handler
import android.os.Looper
import androidx.core.content.ContextCompat
import java.io.File
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import persona.core.hub.HubDictationConfig
import persona.spacepro.voice.greeting.HubGreetingSynthesizer
import persona.spacepro.voice.greeting.WakeGreetingCache
import persona.spacepro.voice.greeting.WakeGreetingPlayer
import persona.spacepro.voice.greeting.WakeGreetingSource
import persona.spacepro.voice.greeting.WakeVoicePreferences
import persona.spacepro.voice.kws.ChineseWakePhraseCompiler
import persona.spacepro.voice.kws.SherpaOnnxWakeWordSpotter
import persona.spacepro.voice.kws.WakeWordAudioLoop
import persona.spacepro.voice.kws.WakeWordLoop

/** What one wake loop reports. All but [canListen] may arrive on the capture thread or a platform thread. */
internal class WakeWordLoopEvents(
    val canListen: () -> Boolean,
    val onWake: () -> Unit,
    val onSilenced: () -> Unit,
    val onError: (String) -> Unit,
    val onListeningChanged: (Boolean) -> Unit,
)

/** Whether the headset's microphone may be used for unattended listening right now. */
internal interface WakeMicrophone {
    fun isPermitted(): Boolean

    /** False while the microphone is muted, in a call, or recorded by another app. */
    fun isFree(ownSessionId: Int?): Boolean

    /** Reports that one of the above may have changed. Registered once, for the life of the process. */
    fun watch(onChanged: () -> Unit)
}

/** Everything hands-free wake needs from the headset; JVM tests supply their own parts. */
internal class ResidentWakeDevice(
    val preferences: WakeVoicePreferences,
    val microphone: WakeMicrophone,
    val greeting: WakeGreetingPlayer,
    val greetingSource: WakeGreetingSource,
    compiler: () -> ChineseWakePhraseCompiler,
    /** Loads the engine with these compiled keywords, or with the bundled ones for null. Throws when it cannot. */
    val createLoop: suspend (keywordsText: String?, events: WakeWordLoopEvents) -> WakeWordLoop,
) {
    val compiler: ChineseWakePhraseCompiler by lazy(compiler)
}

/** Greeting clips of whichever hub is connected now; without one the player speaks with the headset's own voice. */
internal class ConnectedHubGreetingSource(
    private val hub: () -> HubDictationConfig?,
    private val synthesizerFor: (HubDictationConfig) -> HubGreetingSynthesizer,
) : WakeGreetingSource {
    private var current: Pair<HubDictationConfig, HubGreetingSynthesizer>? = null

    private fun synthesizer(): HubGreetingSynthesizer? {
        val config = hub() ?: return null
        return synchronized(this) {
            current?.takeIf { it.first == config }?.second
                ?: synthesizerFor(config).also { current = config to it }
        }
    }

    override fun findCached(text: String): File? = synthesizer()?.findCached(text)

    override fun invalidate(file: File) {
        synthesizer()?.invalidate(file)
    }

    override fun prefetch(text: String) {
        synthesizer()?.prefetch(text)
    }
}

internal fun androidResidentWakeDevice(
    context: Context,
    scope: CoroutineScope,
    bargeIn: BargeInController,
    hub: () -> HubDictationConfig?,
    fallbackCue: () -> Unit,
): ResidentWakeDevice {
    val app = context.applicationContext
    val cache = WakeGreetingCache(app)
    val source = ConnectedHubGreetingSource(hub) { config ->
        HubGreetingSynthesizer(config.hubBaseUrl, config.bearerToken, config.httpClient, cache, scope)
    }
    return ResidentWakeDevice(
        preferences = WakeVoicePreferences(app),
        microphone = AndroidWakeMicrophone(app),
        greeting = WakeGreetingPlayer(app, scope, source, bargeIn, fallbackCue),
        greetingSource = source,
        compiler = {
            val tokens = "${SherpaOnnxWakeWordSpotter.MODEL_ASSET_DIR}/tokens.txt" // i18n-ignore: asset path
            ChineseWakePhraseCompiler(app.assets.open(tokens).bufferedReader().use { it.readText() })
        },
        createLoop = { keywordsText, events ->
            withContext(Dispatchers.IO) {
                val keywords = keywordsText?.let { SherpaOnnxWakeWordSpotter.writeCustomKeywordsFile(app, it).absolutePath }
                WakeWordAudioLoop(
                    spotter = SherpaOnnxWakeWordSpotter.fromAssets(app, keywords),
                    canListen = events.canListen,
                    onWakeDetected = { events.onWake() },
                    onSilenced = events.onSilenced,
                    onError = events.onError,
                    onListeningChanged = events.onListeningChanged,
                )
            }
        },
    )
}

private class AndroidWakeMicrophone(private val context: Context) : WakeMicrophone {
    private val manager = context.getSystemService(AudioManager::class.java)

    override fun isPermitted(): Boolean =
        ContextCompat.checkSelfPermission(context, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED

    override fun isFree(ownSessionId: Int?): Boolean = runCatching {
        // PICO OS keeps system room-capture and wake services in activeRecordingConfigurations continuously while
        // still sharing the mic with VOICE_RECOGNITION (isClientSilenced == false). Only hard-block on system mute
        // or active call mode; real exclusive grabs surface via AudioRecord.isClientSilenced.
        !manager.isMicrophoneMute && !MicSituationProbe.isCallMode(manager.mode)
    }.getOrDefault(false)

    override fun watch(onChanged: () -> Unit) {
        val main = Handler(Looper.getMainLooper())
        manager.registerAudioRecordingCallback(
            object : AudioManager.AudioRecordingCallback() {
                override fun onRecordingConfigChanged(configs: MutableList<AudioRecordingConfiguration>) = onChanged()
            },
            main,
        )
        manager.addOnModeChangedListener({ command -> val _ = main.post(command) }) { onChanged() }
        val _ = ContextCompat.registerReceiver(
            context,
            object : BroadcastReceiver() {
                override fun onReceive(context: Context, intent: Intent) = onChanged()
            },
            IntentFilter(AudioManager.ACTION_MICROPHONE_MUTE_CHANGED),
            ContextCompat.RECEIVER_NOT_EXPORTED,
        )
    }
}
