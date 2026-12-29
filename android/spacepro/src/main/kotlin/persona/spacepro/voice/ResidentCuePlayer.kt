package persona.spacepro.voice

import android.media.AudioManager
import android.media.ToneGenerator
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

/**
 * Plays the short confirmation cues with the system tone generator, so the app carries no audio files for them.
 * Playback is reported to [bargeIn] as gesture-only: a cue is shorter than the time a spoken interruption needs.
 */
internal class ResidentCuePlayer(
    private val scope: CoroutineScope,
    private val bargeIn: BargeInController,
) {
    private val generator: ToneGenerator? by lazy {
        runCatching { ToneGenerator(AudioManager.STREAM_MUSIC, VOLUME_PERCENT) }.getOrNull()
    }

    private val cache = VoiceCueCache<Int>(
        loader = { TONES[it.id] },
        sink = object : VoiceCueSink<Int> {
            override fun play(cue: VoiceCueSpec, handle: Int): Boolean =
                generator?.startTone(handle, DURATION_MS) ?: false

            override fun stop() {
                generator?.stopTone()
            }
        },
    ).also { cache ->
        val _ = cache.preload(TONES.keys.map { VoiceCueSpec(it) })
    }

    fun play(cue: VoiceCueSpec) {
        val result = cache.play(cue)
        if (!result.accepted) return
        val _ = bargeIn.startPlayback(result.generation, streaming = false, hardwareAecAvailable = false)
        val _ = scope.launch {
            delay(DURATION_MS.toLong())
            cache.onPlaybackFinished(result.generation)
            bargeIn.onPlaybackFinished(result.generation)
        }
    }

    fun stop() = cache.stopPlayback()

    private companion object {
        const val VOLUME_PERCENT = 40
        const val DURATION_MS = 150
        val TONES = mapOf(
            VoiceCues.LOCAL_CONFIRM.id to ToneGenerator.TONE_PROP_ACK,
            VoiceCues.HUB_CONFIRM.id to ToneGenerator.TONE_PROP_BEEP2,
            VoiceCues.UNDO_AVAILABLE.id to ToneGenerator.TONE_PROP_BEEP,
            VoiceCues.CANCEL.id to ToneGenerator.TONE_PROP_NACK,
            VoiceCues.MICROPHONE_OCCUPIED.id to ToneGenerator.TONE_PROP_NACK,
        )
    }
}
