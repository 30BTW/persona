package persona.spacepro.voice

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

enum class BargeInMode {
    IDLE,
    LISTENING,
    SPEECH_PENDING,
    GESTURE_ONLY,
    INTERRUPTED,
}

enum class BargeInTrigger {
    VOICE,
    GESTURE,
}

data class BargeInEvent(
    val playbackGeneration: Long,
    val trigger: BargeInTrigger,
    val atMs: Long,
)

/**
 * Voice barge-in for non-streaming playback with a working hardware AEC.
 *
 * The host supplies [voiceDetected] using a threshold calibrated for the selected microphone
 * source. This state machine requires 300 ms of continuous voice after a separate 300 ms playback
 * guard. Streaming, or a session without verified AEC, degrades to gesture-only and never counts
 * voice frames as an interruption.
 *
 * The listener is invoked exactly once per playback generation; the host should clear local
 * playback and cancel Hub/TTS work from that callback.
 */
class BargeInController(
    private val clock: () -> Long = { System.nanoTime() / NANOS_PER_MILLI },
    private val onInterrupt: (BargeInEvent) -> Unit = {},
) {
    private val lock = Any()
    private val _state = MutableStateFlow(BargeInMode.IDLE)
    val state: StateFlow<BargeInMode> = _state.asStateFlow()

    private var playbackGeneration = 0L
    private var playbackStartedAtMs = 0L
    private var speechStartedAtMs: Long? = null
    private var interrupted = false

    fun startPlayback(
        generation: Long,
        streaming: Boolean,
        hardwareAecAvailable: Boolean = true,
        startedAtMs: Long = clock(),
    ): BargeInMode = synchronized(lock) {
        playbackGeneration = generation
        playbackStartedAtMs = startedAtMs
        speechStartedAtMs = null
        interrupted = false
        val mode = if (streaming || !hardwareAecAvailable) {
            BargeInMode.GESTURE_ONLY
        } else {
            BargeInMode.LISTENING
        }
        _state.value = mode
        mode
    }

    fun onPlaybackFinished(generation: Long) = synchronized(lock) {
        if (generation != playbackGeneration || interrupted) return@synchronized
        resetLocked()
    }

    fun stopPlayback() = synchronized(lock) {
        resetLocked()
    }

    /** Returns a non-null event only on the frame that completes the 300 ms hold. */
    fun onVoiceFrame(
        voiceDetected: Boolean,
        nowMs: Long = clock(),
    ): BargeInEvent? {
        var event: BargeInEvent? = null
        synchronized(lock) {
            val mode = _state.value
            if (mode == BargeInMode.IDLE ||
                mode == BargeInMode.GESTURE_ONLY ||
                mode == BargeInMode.INTERRUPTED
            ) {
                return null
            }
            if (nowMs - playbackStartedAtMs < PLAYBACK_GUARD_MS) {
                speechStartedAtMs = null
                _state.value = BargeInMode.LISTENING
                return null
            }
            if (!voiceDetected) {
                speechStartedAtMs = null
                _state.value = BargeInMode.LISTENING
                return null
            }

            val speechStart = speechStartedAtMs ?: nowMs.also { speechStartedAtMs = it }
            if (nowMs - speechStart < CONTINUOUS_VOICE_MS) {
                _state.value = BargeInMode.SPEECH_PENDING
                return null
            }

            interrupted = true
            _state.value = BargeInMode.INTERRUPTED
            event = BargeInEvent(
                playbackGeneration = playbackGeneration,
                trigger = BargeInTrigger.VOICE,
                atMs = nowMs,
            )
        }
        event?.let(onInterrupt)
        return event
    }

    /** Pinch, tap, or another explicit gesture works in every playback mode. */
    fun onGestureInterrupt(nowMs: Long = clock()): BargeInEvent? {
        var event: BargeInEvent? = null
        synchronized(lock) {
            if (_state.value == BargeInMode.IDLE || interrupted) return null
            interrupted = true
            _state.value = BargeInMode.INTERRUPTED
            event = BargeInEvent(
                playbackGeneration = playbackGeneration,
                trigger = BargeInTrigger.GESTURE,
                atMs = nowMs,
            )
        }
        event?.let(onInterrupt)
        return event
    }

    fun currentPlaybackGeneration(): Long = synchronized(lock) { playbackGeneration }

    private fun resetLocked() {
        playbackGeneration = 0L
        playbackStartedAtMs = 0L
        speechStartedAtMs = null
        interrupted = false
        _state.value = BargeInMode.IDLE
    }

    private companion object {
        const val CONTINUOUS_VOICE_MS = 300L
        const val PLAYBACK_GUARD_MS = 300L
        const val NANOS_PER_MILLI = 1_000_000L
    }
}
