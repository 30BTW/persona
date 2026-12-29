package persona.spacepro.voice

import android.annotation.SuppressLint
import android.content.Context
import android.media.AudioAttributes
import android.media.AudioFocusRequest
import android.media.AudioFormat
import android.media.AudioManager
import android.media.AudioRecord
import android.media.AudioRecordingConfiguration
import android.media.MediaRecorder
import java.util.concurrent.Executor
import java.util.concurrent.atomic.AtomicBoolean

/** Microphone sources selected by the active capture scenario. */
enum class MicAudioSource {
    VOICE_RECOGNITION,
    VOICE_COMMUNICATION,
}

/** Why capture must remain off instead of falling back to another source. */
enum class MicBlockReason {
    USER_MUTED,
    OFF_HEAD,
    MEETING_ACTIVE,
    MAC_MEETING_ACTIVE,
    WINDOW_NOT_VISIBLE,
    PHASE0_STREAM_INTERRUPTED,
    CLIENT_SILENCED,
}

/** Non-blocking warnings that the UI should show without pretending status is known. */
enum class MicNotice {
    MAC_MEETING_STATUS_UNKNOWN,
}

/**
 * Inputs for one capture decision.
 *
 * A null [macMeetingActive] means that the Mac has not reported its meeting state. It produces a
 * warning, not a false "not in a meeting" value. [otherVoipCapture] covers concurrent capture even
 * when the headset does not know whether the other side is technically streaming.
 */
data class MicSituation(
    val windowVisible: Boolean = true,
    val streaming: Boolean = false,
    val otherVoipCapture: Boolean = false,
    val userMuted: Boolean = false,
    val offHead: Boolean = false,
    val meetingActive: Boolean = false,
    val macMeetingActive: Boolean? = null,
    val hotwordEnabled: Boolean = false,
    val phase0StreamInterrupted: Boolean = false,
    val clientSilenced: Boolean = false,
) {
    val concurrentCapture: Boolean
        get() = streaming || otherVoipCapture
}

/**
 * A complete capture policy. A null [source] and [captureAllowed] = false mean "do not start".
 * Streaming deliberately has no VOICE_COMMUNICATION fallback: that source can interrupt the Mac.
 */
data class MicPlan(
    val source: MicAudioSource?,
    val privacySensitive: Boolean,
    val hardwareAec: Boolean,
    val bargeInSupported: Boolean,
    val blockReason: MicBlockReason? = null,
    val notice: MicNotice? = null,
) {
    val captureAllowed: Boolean get() = source != null

    companion object {
        internal fun blocked(reason: MicBlockReason): MicPlan = MicPlan(
            source = null,
            privacySensitive = false,
            hardwareAec = false,
            bargeInSupported = false,
            blockReason = reason,
        )
    }
}

/** Result of checking a real PCM frame or the system recording-configuration callback. */
data class MicFrameDecision(
    val stopCapture: Boolean,
    val showListening: Boolean,
    val reason: MicBlockReason? = null,
)

/**
 * Deterministic microphone policy and circuit breakers.
 *
 * Silence is never inferred from RMS. The only silence fuse input is the platform's
 * `AudioRecordingConfiguration.isClientSilenced()` value. Once reported, capture stays blocked
 * until the user explicitly retries; there is no automatic reconnect loop.
 *
 * The Phase 0 streaming fuse is similarly sticky: one observed Mac audio interruption disables
 * headset capture while streaming until the validation flow explicitly clears it.
 */
class MicPlanScheduler {
    private val lock = Any()

    @Volatile
    private var silenceFuseTripped = false

    @Volatile
    private var streamingFuseTripped = false

    private var audibleFrameObserved = false

    fun plan(situation: MicSituation): MicPlan = synchronized(lock) {
        when {
            situation.userMuted -> MicPlan.blocked(MicBlockReason.USER_MUTED)
            situation.offHead -> MicPlan.blocked(MicBlockReason.OFF_HEAD)
            situation.meetingActive -> MicPlan.blocked(MicBlockReason.MEETING_ACTIVE)
            situation.macMeetingActive == true -> MicPlan.blocked(MicBlockReason.MAC_MEETING_ACTIVE)
            situation.concurrentCapture &&
                (situation.phase0StreamInterrupted || streamingFuseTripped) ->
                MicPlan.blocked(MicBlockReason.PHASE0_STREAM_INTERRUPTED)
            situation.clientSilenced || silenceFuseTripped ->
                MicPlan.blocked(MicBlockReason.CLIENT_SILENCED)
            !situation.windowVisible -> {
                if (situation.hotwordEnabled && !situation.concurrentCapture) {
                    MicPlan(
                        source = MicAudioSource.VOICE_RECOGNITION,
                        privacySensitive = true,
                        hardwareAec = false,
                        bargeInSupported = false,
                    )
                } else {
                    MicPlan.blocked(MicBlockReason.WINDOW_NOT_VISIBLE)
                }
            }
            situation.concurrentCapture -> MicPlan(
                source = MicAudioSource.VOICE_RECOGNITION,
                privacySensitive = false,
                hardwareAec = false,
                bargeInSupported = false,
                notice = if (situation.macMeetingActive == null) {
                    MicNotice.MAC_MEETING_STATUS_UNKNOWN
                } else {
                    null
                },
            )
            else -> MicPlan(
                source = MicAudioSource.VOICE_COMMUNICATION,
                privacySensitive = true,
                hardwareAec = true,
                bargeInSupported = true,
            )
        }
    }

    /** Resets only the per-attempt "first audible frame" latch, not either safety fuse. */
    fun beginCaptureAttempt() = synchronized(lock) {
        audibleFrameObserved = false
    }

    fun endCaptureAttempt() = synchronized(lock) {
        audibleFrameObserved = false
    }

    fun onClientSilenced(): MicFrameDecision = synchronized(lock) {
        silenceFuseTripped = true
        audibleFrameObserved = false
        MicFrameDecision(
            stopCapture = true,
            showListening = false,
            reason = MicBlockReason.CLIENT_SILENCED,
        )
    }

    /**
     * Called for each real PCM frame. [audible] controls only the listening indicator; it can
     * never clear or trigger the client-silenced fuse. [clientSilenced] comes directly from the
     * system callback/configuration, not from a volume threshold.
     */
    fun onPcmFrame(clientSilenced: Boolean, audible: Boolean): MicFrameDecision = synchronized(lock) {
        if (clientSilenced || silenceFuseTripped) {
            silenceFuseTripped = true
            audibleFrameObserved = false
            return@synchronized MicFrameDecision(
                stopCapture = true,
                showListening = false,
                reason = MicBlockReason.CLIENT_SILENCED,
            )
        }
        if (audible) audibleFrameObserved = true
        MicFrameDecision(
            stopCapture = false,
            showListening = audibleFrameObserved,
        )
    }

    /** Explicit user retry after the microphone-occupied explanation has been shown. */
    fun clearSilenceFuse() = synchronized(lock) {
        silenceFuseTripped = false
        audibleFrameObserved = false
    }

    /** One observed streaming interruption is enough to stop this mode for the session. */
    fun reportStreamingInterruption() = synchronized(lock) {
        streamingFuseTripped = true
    }

    /** Called only after a later Phase 0 validation explicitly re-enables streaming capture. */
    fun clearStreamingInterruptionFuse() = synchronized(lock) {
        streamingFuseTripped = false
    }

    val isSilenceFuseTripped: Boolean get() = silenceFuseTripped
    val isStreamingFuseTripped: Boolean get() = streamingFuseTripped
}

/** Small focus bridge that lets the existing engine keep its own token and lifecycle. */
interface MicDuckingFocusBridge {
    fun requestDuckingFocus(onFocusLost: () -> Unit): Any?
    fun abandonFocus(token: Any)
}

/** Requests transient ducking focus instead of exclusive voice focus. */
class AndroidMicDuckingFocusBridge(context: Context) : MicDuckingFocusBridge {
    private val appContext = context.applicationContext ?: context

    override fun requestDuckingFocus(onFocusLost: () -> Unit): Any? {
        val manager = appContext.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return null
        val attributes = AudioAttributes.Builder()
            .setUsage(AudioAttributes.USAGE_VOICE_COMMUNICATION)
            .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
            .build()
        val request = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK)
            .setAudioAttributes(attributes)
            .setAcceptsDelayedFocusGain(false)
            .setWillPauseWhenDucked(false)
            .setOnAudioFocusChangeListener { change ->
                if (change == AudioManager.AUDIOFOCUS_LOSS ||
                    change == AudioManager.AUDIOFOCUS_LOSS_TRANSIENT
                ) {
                    onFocusLost()
                }
            }
            .build()
        val result = runCatching { manager.requestAudioFocus(request) }
            .getOrDefault(AudioManager.AUDIOFOCUS_REQUEST_FAILED)
        return if (result == AudioManager.AUDIOFOCUS_REQUEST_GRANTED) request else null
    }

    override fun abandonFocus(token: Any) {
        val manager = appContext.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return
        val request = token as? AudioFocusRequest ?: return
        val _ = runCatching { manager.abandonAudioFocusRequest(request) }
    }
}

/** Builds only the selected source. In particular, streaming never falls back to VOICE_COMMUNICATION. */
object AndroidMicCaptureFactory {
    @SuppressLint("MissingPermission")
    fun createAudioRecord(
        plan: MicPlan,
        bufferBytes: Int,
        sampleRateHz: Int = 16_000,
    ): AudioRecord? {
        val source = plan.source ?: return null
        if (bufferBytes <= 0) return null
        return runCatching {
            val format = AudioFormat.Builder()
                .setSampleRate(sampleRateHz)
                .setChannelMask(AudioFormat.CHANNEL_IN_MONO)
                .setEncoding(AudioFormat.ENCODING_PCM_16BIT)
                .build()
            val record = AudioRecord.Builder()
                .setAudioSource(source.androidAudioSource)
                .setAudioFormat(format)
                .setBufferSizeInBytes(bufferBytes)
                .setPrivacySensitive(plan.privacySensitive)
                .build()
            if (record.state == AudioRecord.STATE_INITIALIZED) {
                record
            } else {
                record.release()
                null
            }
        }.getOrNull()
    }
}

private val MicAudioSource.androidAudioSource: Int
    get() = when (this) {
        MicAudioSource.VOICE_RECOGNITION -> MediaRecorder.AudioSource.VOICE_RECOGNITION
        MicAudioSource.VOICE_COMMUNICATION -> MediaRecorder.AudioSource.VOICE_COMMUNICATION
    }

/**
 * Observes the platform's real silence flag for this recorder's audio session. Matching by
 * client session prevents another app's silenced configuration from stopping this capture.
 */
class AndroidMicSilenceMonitor(
    private val record: AudioRecord,
    private val scheduler: MicPlanScheduler,
    private val executor: Executor = Executor { command -> command.run() },
    private val onStopRequested: (MicFrameDecision) -> Unit = {},
) : AudioManager.AudioRecordingCallback() {
    private val active = AtomicBoolean(false)
    private val stopNotified = AtomicBoolean(false)

    fun start() {
        if (!active.compareAndSet(false, true)) return
        stopNotified.set(false)
        val _ = runCatching { record.registerAudioRecordingCallback(executor, this) }
        runCatching { record.activeRecordingConfiguration }.getOrNull()?.let(::checkConfiguration)
    }

    fun stop() {
        if (!active.compareAndSet(true, false)) return
        val _ = runCatching { record.unregisterAudioRecordingCallback(this) }
    }

    override fun onRecordingConfigChanged(configs: MutableList<AudioRecordingConfiguration>) {
        if (!active.get()) return
        configs.firstOrNull { it.clientAudioSessionId == record.audioSessionId }
            ?.let(::checkConfiguration)
    }

    private fun checkConfiguration(configuration: AudioRecordingConfiguration) {
        if (!active.get() || !configuration.isClientSilenced) return
        if (!stopNotified.compareAndSet(false, true)) return
        val decision = scheduler.onClientSilenced()
        onStopRequested(decision)
    }
}
