package persona.feature.chat

import android.annotation.SuppressLint
import android.media.AudioFormat
import android.media.AudioRecord
import android.media.MediaRecorder
import kotlin.concurrent.thread
import persona.core.contracts.api.HubDictation
import persona.core.moduleapi.AudioBroker
import persona.core.moduleapi.AudioGrant
import persona.core.moduleapi.AudioUse

/** The microphone for dictation the hub transcribes; the phone's recognizer opens its own. */
internal interface DictationMicrophone {
    /**
     * Records until [stop]. [onAudio] gets PCM16 little-endian at [HubDictation.SAMPLE_RATE], in order; then [onEnd] is
     * called once, the microphone released, with whether it broke. Both on a thread of the microphone's own.
     */
    fun start(onAudio: (ByteArray) -> Unit, onEnd: (broken: Boolean) -> Unit)
    fun stop()
}

internal class PhoneMicrophone(private val audio: AudioBroker?) : DictationMicrophone {
    @Volatile private var stopped = false

    override fun start(onAudio: (ByteArray) -> Unit, onEnd: (broken: Boolean) -> Unit) {
        // Music and videos pause while the microphone is on, as they do for the phone's recognizer.
        val grant = audio?.forDictation()
        val _ = thread(name = "dictation-microphone") {
            val worked = runCatching { record(onAudio) }.getOrDefault(false)
            grant?.release()
            onEnd(!worked)
        }
    }

    override fun stop() { stopped = true }

    /** False when the microphone could not be opened or stopped by itself. The session asked for the permission first. */
    @SuppressLint("MissingPermission")
    private fun record(onAudio: (ByteArray) -> Unit): Boolean {
        val smallest = AudioRecord.getMinBufferSize(HubDictation.SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT)
        if (smallest <= 0) return false
        val recorder = AudioRecord(MediaRecorder.AudioSource.VOICE_RECOGNITION, HubDictation.SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT, maxOf(smallest, HubDictation.SAMPLE_RATE * 2))
        try {
            if (recorder.state != AudioRecord.STATE_INITIALIZED) return false
            recorder.startRecording()
            if (recorder.recordingState != AudioRecord.RECORDSTATE_RECORDING) return false
            // Android records in the phone's own byte order, little-endian on every ABI. A short read ends a stop within 50 ms.
            val buffer = ByteArray(HubDictation.SAMPLE_RATE * 2 / 20)
            while (!stopped) {
                val read = recorder.read(buffer, 0, buffer.size)
                if (read < 0) return false
                if (read > 0) onAudio(buffer.copyOf(read))
            }
            return true
        } finally {
            val _ = runCatching { recorder.stop() }
            recorder.release()
        }
    }
}

/**
 * The audio while someone dictates, unless a call, a voice conversation or a meeting recording has it. An equal use
 * takes the audio from the one before it, and dictating a line must not end a meeting's recording. They share the
 * microphone then, as they do with the phone's recognizer.
 */
internal fun AudioBroker.forDictation(): AudioGrant? {
    val taken = held?.let { (owner, use) -> owner != DictationOwner && use.outranks(AudioUse.Playback) } == true
    return if (taken) null else request(DictationOwner, AudioUse.Recording, onLost = {})
}

private const val DictationOwner = "dictation"
