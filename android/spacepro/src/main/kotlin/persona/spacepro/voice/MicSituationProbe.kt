package persona.spacepro.voice

import android.content.Context
import android.media.AudioManager
import persona.spacepro.R

/**
 * Reads whether something else on the headset is already using the microphone, before Persona starts recording.
 *
 * Android reports neither "a Mac is being streamed" nor who owns a foreign recording, so any foreign recording or an
 * active call mode counts as concurrent use. That errs towards the shared, non-private source, which can only cost
 * Persona its echo cancellation and never mutes the other side.
 */
internal object MicSituationProbe {
    /** [ownSessionId] is Persona's wake-word recorder, which may still be closing and is never someone else's use. */
    fun concurrentCapture(context: Context, ownSessionId: Int? = null): Boolean = runCatching {
        val manager = context.getSystemService(Context.AUDIO_SERVICE) as? AudioManager
            ?: return@runCatching false
        val sessions = manager.activeRecordingConfigurations.map { it.clientAudioSessionId }
        concurrentCapture(manager.mode, foreignRecordings(sessions, ownSessionId))
    }.getOrDefault(true)

    fun foreignRecordings(sessions: List<Int>, ownSessionId: Int?): Int = sessions.count { it != ownSessionId }

    /**
     * The same count for wake listening itself. If the platform hides session ids, one recording must still be the wake
     * recorder; counting it as foreign would make listening stop and restart itself forever.
     */
    fun foreignToWake(sessions: List<Int>, ownSessionId: Int?): Int = when (ownSessionId) {
        null, in sessions -> foreignRecordings(sessions, ownSessionId)
        else -> (sessions.size - 1).coerceAtLeast(0)
    }

    /** Pure decision shared with JVM tests. */
    fun concurrentCapture(audioMode: Int, activeRecordings: Int): Boolean =
        activeRecordings > 0 || isCallMode(audioMode)

    /** True while the headset is in a voice call or VoIP communication session. */
    fun isCallMode(audioMode: Int): Boolean =
        audioMode == AudioManager.MODE_IN_COMMUNICATION ||
            audioMode == AudioManager.MODE_IN_CALL
}

/** Every code for a capture that was refused or cut off by [MicPlanScheduler] starts with this. */
internal const val MIC_BLOCKED_PREFIX = "mic_blocked_"

/**
 * Error code when cloud dictation is not configured and the headset's on-device speech recognizer failed to start or
 * returned an error without results (for example the PICO Qualcomm recognition service crashing on start).
 */
internal const val DEVICE_RECOGNIZER_UNAVAILABLE = "device_recognizer_unavailable"

/** Error code for a refused capture; [voiceErrorTextRes] maps each one to its own sentence. */
internal fun micBlockErrorCode(reason: MicBlockReason?): String = when (reason) {
    MicBlockReason.USER_MUTED -> "mic_blocked_user_muted"
    MicBlockReason.OFF_HEAD -> "mic_blocked_off_head"
    MicBlockReason.MEETING_ACTIVE, MicBlockReason.MAC_MEETING_ACTIVE -> "mic_blocked_meeting"
    MicBlockReason.WINDOW_NOT_VISIBLE -> "mic_blocked_window_hidden"
    MicBlockReason.PHASE0_STREAM_INTERRUPTED -> "mic_blocked_streaming"
    MicBlockReason.CLIENT_SILENCED -> "mic_blocked_occupied"
    null -> "audio_record_init_failed"
}

/** The sentence for a voice engine error code, shared by the voice orb and the command bar. */
internal fun voiceErrorTextRes(code: String?): Int = when (code) {
    "record_audio_permission_required" -> R.string.spacepro_voice_error_permission_required
    "record_audio_permission_denied" -> R.string.spacepro_voice_error_permission_denied
    "audio_record_init_failed" -> R.string.spacepro_voice_error_mic_init
    "audio_record_failed" -> R.string.spacepro_voice_error_mic_read
    "mic_blocked_user_muted" -> R.string.spacepro_voice_error_muted
    "mic_blocked_off_head" -> R.string.spacepro_voice_error_off_head
    "mic_blocked_meeting" -> R.string.spacepro_voice_error_meeting
    "mic_blocked_window_hidden" -> R.string.spacepro_voice_error_window_hidden
    "mic_blocked_streaming" -> R.string.spacepro_voice_error_streaming
    "mic_blocked_occupied" -> R.string.spacepro_voice_error_occupied
    DEVICE_RECOGNIZER_UNAVAILABLE -> R.string.spacepro_voice_error_device_recognizer_unavailable
    else -> R.string.spacepro_voice_error_generic
}
