package persona.spacepro.voice.kws

import android.annotation.SuppressLint
import android.media.AudioFormat
import android.media.AudioManager
import android.media.AudioRecord
import android.media.AudioRecordingConfiguration
import android.media.MediaRecorder
import java.util.concurrent.Executor

/** The lifecycle the resident assistant drives; [WakeWordAudioLoop] is the one that really records. */
internal interface WakeWordLoop {
    /** The audio session being recorded now, so Persona does not mistake its own wake recorder for another app. */
    val audioSessionId: Int?

    /** Starts an explicit capture attempt. Returns false when paused, silenced or not allowed. */
    fun start(): Boolean

    /** Adds an active-capture lease and stops the wake recorder while it is held. */
    fun pauseForActiveCapture()

    /** Releases one active-capture lease and resumes only if this loop was listening before. */
    fun resumeAfterActiveCapture()

    /** Stops capture without closing the spotter. A later [start] is an explicit new attempt. */
    fun stop()

    /** Clears the sticky silence fuse and tries once more. */
    fun retryAfterSilence(): Boolean

    /** Stops the thread and releases both the recorder and the spotter. */
    fun close()
}

/** One microphone recording. An interface so the capture loop itself runs in JVM tests. */
internal interface WakeRecorder {
    val audioSessionId: Int
    val isRecording: Boolean

    /** Really starts recording; false when the platform refused. [onSilenced] may run on a platform thread. */
    fun start(onSilenced: () -> Unit): Boolean

    /** Blocks for up to one buffer. Zero or a negative code once the recording was stopped. */
    fun read(buffer: ShortArray): Int

    fun stop()

    fun release()
}

/**
 * Owns the 16 kHz mono PCM capture thread for wake-word detection.
 *
 * Call [start] only while the headset is visible and microphone capture is allowed. Pause/resume
 * are counted leases so active dictation/PTT cannot be resumed by an overlapping caller. The
 * platform's `isClientSilenced` flag for this recorder's own audio session is a sticky circuit
 * breaker: it stops capture and calls [onSilenced] once, with no automatic reconnect.
 *
 * [onWakeDetected] runs on the capture thread. [onSilenced] and [onError] may run on the platform
 * recording-callback thread; integrations should post UI work to the main thread.
 */
internal class WakeWordAudioLoop(
    private val spotter: WakeWordSpotter,
    private val canListen: () -> Boolean,
    private val onWakeDetected: (WakeWordHit) -> Unit,
    private val onSilenced: () -> Unit,
    private val onError: (String) -> Unit,
    private val onListeningChanged: (Boolean) -> Unit = {},
    private val openRecorder: () -> WakeRecorder? = { AndroidWakeRecorder.open() },
) : WakeWordLoop {
    private val lock = Any()
    private val stateMachine = WakeWordCaptureStateMachine()

    @Volatile
    private var recorder: WakeRecorder? = null
    private var captureThread: Thread? = null

    val state: WakeWordCaptureState get() = stateMachine.state
    val isListening: Boolean get() = stateMachine.isListening
    override val audioSessionId: Int? get() = recorder?.audioSessionId

    override fun start(): Boolean {
        synchronized(lock) {
            if (!stateMachine.start(canListen())) return false
        }
        launchCapture()
        return true
    }

    override fun pauseForActiveCapture() {
        val shouldStop = synchronized(lock) { stateMachine.pauseForActiveCapture() }
        if (shouldStop) {
            spotter.reset()
            recorder?.stop()
        }
    }

    override fun resumeAfterActiveCapture() {
        val shouldLaunch = synchronized(lock) { stateMachine.resumeAfterActiveCapture(canListen()) }
        if (shouldLaunch) launchCapture()
    }

    override fun stop() {
        synchronized(lock) { stateMachine.stop() }
        spotter.reset()
        recorder?.stop()
    }

    override fun retryAfterSilence(): Boolean {
        val shouldLaunch = synchronized(lock) { stateMachine.retryAfterSilence(canListen()) }
        if (shouldLaunch) launchCapture()
        return shouldLaunch
    }

    override fun close() {
        synchronized(lock) { stateMachine.close() }
        recorder?.stop()
        spotter.close()
    }

    /** At most one capture thread exists; one that is still finishing relaunches by itself when it is wanted again. */
    private fun launchCapture() {
        synchronized(lock) {
            if (captureThread != null) return
            captureThread = Thread(::captureLoop, "persona-kws-audio").also(Thread::start)
        }
    }

    private fun captureLoop() {
        var current: WakeRecorder? = null
        var listeningAnnounced = false
        try {
            if (!stateMachine.isListening) return
            val opened = openRecorder()
            if (opened == null) {
                reportError("AudioRecord initialization failed")
                return
            }
            current = opened
            recorder = opened
            // A recorder that was created but not started delivers nothing, and reading it only returns errors.
            if (!opened.start { onClientSilenced(opened) }) {
                if (stateMachine.isListening) reportError("AudioRecord did not start recording")
                return
            }
            if (!stateMachine.isListening) return

            listeningAnnounced = true
            onListeningChanged(true)
            val buffer = ShortArray(READ_SAMPLES)
            while (stateMachine.isListening) {
                if (!canListen()) {
                    val _ = synchronized(lock) { stateMachine.onCanListenChanged(false) }
                    break
                }

                val read = opened.read(buffer)
                if (read > 0) {
                    val hit = spotter.feedPcm16(buffer, read)
                    if (hit != null && stateMachine.isListening) onWakeDetected(hit)
                } else if (!opened.isRecording) {
                    // Stopped by a pause. A resume may already want a new recorder, which the end of this loop opens.
                    break
                } else if (read < 0) {
                    if (stateMachine.isListening) reportError("AudioRecord.read failed with code $read")
                    return
                }
            }
        } catch (error: Throwable) {
            if (stateMachine.isListening) {
                reportError("Wake capture failed: ${error.message ?: error.javaClass.simpleName}")
            }
        } finally {
            current?.stop()
            current?.release()
            recorder = null
            // Reported before another thread can start, so a late "stopped" never hides a newer "listening".
            if (listeningAnnounced) onListeningChanged(false)
            synchronized(lock) { captureThread = null }
            // A quick stop/start or pause/resume can mark LISTENING before this old recorder exits.
            if (stateMachine.isListening) launchCapture()
        }
    }

    private fun onClientSilenced(silenced: WakeRecorder) {
        if (!synchronized(lock) { stateMachine.onClientSilenced() }) return
        silenced.stop()
        onSilenced()
    }

    private fun reportError(message: String) {
        if (synchronized(lock) { stateMachine.onCaptureError() }) onError(message)
    }

    private companion object {
        const val READ_SAMPLES = 1_600 // 100 ms of PCM-16 mono
    }
}

/** The shared, non-exclusive recognition source; every call is safe after [release]. */
private class AndroidWakeRecorder(
    private val record: AudioRecord,
    private val callbackExecutor: Executor = Executor { command -> command.run() },
) : WakeRecorder {
    private var callback: AudioManager.AudioRecordingCallback? = null

    override val audioSessionId: Int = record.audioSessionId
    override val isRecording: Boolean get() = record.recordingState == AudioRecord.RECORDSTATE_RECORDING

    @SuppressLint("MissingPermission")
    override fun start(onSilenced: () -> Unit): Boolean {
        val silenceCallback = object : AudioManager.AudioRecordingCallback() {
            override fun onRecordingConfigChanged(configs: MutableList<AudioRecordingConfiguration>) {
                if (configs.any(::isOwnSilenced)) onSilenced()
            }
        }
        callback = silenceCallback
        val _ = runCatching { record.registerAudioRecordingCallback(callbackExecutor, silenceCallback) }
        val _ = runCatching { record.startRecording() }
        if (!isRecording) return false
        if (runCatching { record.activeRecordingConfiguration }.getOrNull()?.let(::isOwnSilenced) == true) onSilenced()
        return true
    }

    override fun read(buffer: ShortArray): Int = record.read(buffer, 0, buffer.size)

    override fun stop() {
        val _ = runCatching { record.stop() }
    }

    override fun release() {
        callback?.let { registered ->
            val _ = runCatching { record.unregisterAudioRecordingCallback(registered) }
        }
        val _ = runCatching { record.release() }
    }

    private fun isOwnSilenced(configuration: AudioRecordingConfiguration): Boolean =
        configuration.clientAudioSessionId == audioSessionId && configuration.isClientSilenced

    companion object {
        private const val SAMPLE_RATE_HZ = 16_000
        private const val BUFFER_BYTES = 1_600 * 2 * 2

        @SuppressLint("MissingPermission")
        fun open(): WakeRecorder? {
            val minBufferBytes = AudioRecord.getMinBufferSize(
                SAMPLE_RATE_HZ,
                AudioFormat.CHANNEL_IN_MONO,
                AudioFormat.ENCODING_PCM_16BIT,
            )
            if (minBufferBytes <= 0) return null
            val format = AudioFormat.Builder()
                .setSampleRate(SAMPLE_RATE_HZ)
                .setChannelMask(AudioFormat.CHANNEL_IN_MONO)
                .setEncoding(AudioFormat.ENCODING_PCM_16BIT)
                .build()
            val record = runCatching {
                AudioRecord.Builder()
                    .setAudioSource(MediaRecorder.AudioSource.VOICE_RECOGNITION)
                    .setAudioFormat(format)
                    .setBufferSizeInBytes(maxOf(minBufferBytes * 2, BUFFER_BYTES))
                    .build()
            }.getOrNull() ?: return null
            if (record.state != AudioRecord.STATE_INITIALIZED) {
                record.release()
                return null
            }
            return AndroidWakeRecorder(record)
        }
    }
}
