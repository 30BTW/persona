package persona.module.knowledge.recording

import android.annotation.SuppressLint
import android.media.AudioFormat
import android.media.AudioRecord
import android.media.MediaCodec
import android.media.MediaCodecInfo
import android.media.MediaFormat
import android.media.MediaMuxer
import android.media.MediaRecorder
import java.io.BufferedOutputStream
import java.io.File
import java.io.FileOutputStream
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.util.Locale
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference
import kotlin.math.sqrt

/**
 * Pure abstraction for segmented 16 kHz mono audio capture, allowing JVM tests to drive deterministic
 * segment rotation and level telemetry without hardware microphone access.
 */
internal interface AudioCaptureEngine {
    fun start(
        recordingId: String,
        outputDir: File,
        segmentDurationSeconds: () -> Int,
        onLevel: (Float) -> Unit,
        onSegmentFinalized: (LocalRecordingSegment) -> Unit,
        onError: (Throwable) -> Unit,
    ): Boolean

    fun stop(): LocalRecordingSegment?
}

/**
 * Android 16 kHz mono segmented recorder (`docs/apple/recording.md`):
 * - Captures 16 kHz mono PCM16 via [AudioRecord] so the microphone survives screen lock inside
 *   [MeetingRecordingService] (`FOREGROUND_SERVICE_MICROPHONE`).
 * - Writes each finalized segment atomically as 16 kHz mono 32 kbps AAC (`.m4a` via [MediaCodec] + [MediaMuxer],
 *   falling back cleanly if the device codec is unavailable) alongside a `.pcm` chunk used by
 *   [RecordingSyncEngine] for `PUT /api/v1/recordings/{id}/audio?at=`.
 * - Rotates segments every 30 s in the foreground and 60 s in the background.
 */
internal class AndroidSegmentedAudioRecorder : AudioCaptureEngine {
    private val running = AtomicBoolean(false)
    private val captureThread = AtomicReference<Thread?>(null)
    private val lastFinalized = AtomicReference<LocalRecordingSegment?>(null)

    @SuppressLint("MissingPermission")
    override fun start(
        recordingId: String,
        outputDir: File,
        segmentDurationSeconds: () -> Int,
        onLevel: (Float) -> Unit,
        onSegmentFinalized: (LocalRecordingSegment) -> Unit,
        onError: (Throwable) -> Unit,
    ): Boolean {
        if (!running.compareAndSet(false, true)) return false
        lastFinalized.set(null)

        val minBuf = AudioRecord.getMinBufferSize(
            SAMPLE_RATE_HZ,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT,
        )
        if (minBuf <= 0) {
            running.set(false)
            return false
        }
        val bufferSize = maxOf(minBuf * 2, READ_CHUNK_BYTES * 4)
        val recorder = try {
            AudioRecord(
                MediaRecorder.AudioSource.VOICE_RECOGNITION,
                SAMPLE_RATE_HZ,
                AudioFormat.CHANNEL_IN_MONO,
                AudioFormat.ENCODING_PCM_16BIT,
                bufferSize,
            )
        } catch (t: Throwable) {
            running.set(false)
            onError(t)
            return false
        }
        if (recorder.state != AudioRecord.STATE_INITIALIZED) {
            recorder.release()
            running.set(false)
            return false
        }

        val thread = Thread({
            captureLoop(recorder, outputDir, segmentDurationSeconds, onLevel, onSegmentFinalized, onError)
        }, "persona-meeting-recorder-$recordingId")
        captureThread.set(thread)
        thread.start()
        return true
    }

    override fun stop(): LocalRecordingSegment? {
        running.set(false)
        val thread = captureThread.getAndSet(null)
        if (thread != null && thread !== Thread.currentThread()) {
            try { thread.join(STOP_JOIN_TIMEOUT_MS) } catch (_: Throwable) {}
        }
        return lastFinalized.get()
    }

    private fun captureLoop(
        recorder: AudioRecord,
        outputDir: File,
        segmentDurationSeconds: () -> Int,
        onLevel: (Float) -> Unit,
        onSegmentFinalized: (LocalRecordingSegment) -> Unit,
        onError: (Throwable) -> Unit,
    ) {
        val readBuf = ByteArray(READ_CHUNK_BYTES)
        var segmentIndex = 0
        var totalSamples = 0L
        var writer: ActiveSegmentWriter? = null
        var smoothedLevel = 0f

        try {
            recorder.startRecording()
            while (running.get()) {
                val read = recorder.read(readBuf, 0, readBuf.size)
                if (read <= 0) {
                    if (read < 0) break
                    continue
                }
                val evenBytes = read - (read % 2)
                if (evenBytes <= 0) continue

                if (writer == null) {
                    val startSec = totalSamples.toDouble() / SAMPLE_RATE_HZ.toDouble()
                    writer = ActiveSegmentWriter(outputDir, segmentIndex, startSec)
                }
                writer.writePcm(readBuf, evenBytes)
                totalSamples += (evenBytes / 2).toLong()

                val rms = computeRmsLevel(readBuf, evenBytes)
                smoothedLevel = smoothedLevel * 0.72f + rms * 0.28f
                onLevel(smoothedLevel)

                val limitSamples = segmentDurationSeconds().coerceIn(MIN_SEGMENT_SECONDS, MAX_SEGMENT_SECONDS).toLong() * SAMPLE_RATE_HZ
                if (writer.samplesWritten >= limitSamples) {
                    val finalized = writer.finish()
                    writer = null
                    segmentIndex += 1
                    if (finalized != null) {
                        lastFinalized.set(finalized)
                        onSegmentFinalized(finalized)
                    }
                }
            }
        } catch (t: Throwable) {
            onError(t)
        } finally {
            try { recorder.stop() } catch (_: Throwable) {}
            try { recorder.release() } catch (_: Throwable) {}
            val tail = writer?.finish()
            if (tail != null) {
                lastFinalized.set(tail)
                onSegmentFinalized(tail)
            }
            onLevel(0f)
            running.set(false)
        }
    }

    companion object {
        const val SAMPLE_RATE_HZ = 16_000
        const val AAC_BIT_RATE = 32_000
        const val FOREGROUND_SEGMENT_SECONDS = 30
        const val BACKGROUND_SEGMENT_SECONDS = 60
        private const val MIN_SEGMENT_SECONDS = 5
        private const val MAX_SEGMENT_SECONDS = 120
        private const val READ_CHUNK_BYTES = 3_200 // 100 ms of 16 kHz mono PCM16
        private const val STOP_JOIN_TIMEOUT_MS = 4_000L

        internal fun computeRmsLevel(pcmBytes: ByteArray, length: Int): Float {
            val samples = length / 2
            if (samples <= 0) return 0f
            val bb = ByteBuffer.wrap(pcmBytes, 0, samples * 2).order(ByteOrder.LITTLE_ENDIAN)
            var sumSq = 0.0
            for (i in 0 until samples) {
                val s = bb.short.toDouble() / 32768.0
                sumSq += s * s
            }
            val rms = sqrt(sumSq / samples.toDouble())
            // Map typical speech RMS (0.01..0.35) cleanly into 0..1 visual meter range.
            return (rms * 3.2).toFloat().coerceIn(0f, 1f)
        }
    }
}

/**
 * Writes one segment to `.pcm.tmp` (for hub upload) and encodes 16 kHz mono 32 kbps AAC to `.m4a.tmp`
 * on finalization before atomically renaming both files.
 */
private class ActiveSegmentWriter(
    private val outputDir: File,
    private val index: Int,
    private val startSeconds: Double,
) {
    private val baseName = String.format(Locale.US, "seg-%04d", index)
    private val pcmTmp = File(outputDir, "$baseName.pcm.tmp")
    private val pcmFinal = File(outputDir, "$baseName.pcm")
    private val aacTmp = File(outputDir, "$baseName.m4a.tmp")
    private val aacFinal = File(outputDir, "$baseName.m4a")
    private val pcmOut = BufferedOutputStream(FileOutputStream(pcmTmp))
    var samplesWritten: Long = 0L
        private set

    fun writePcm(data: ByteArray, length: Int) {
        pcmOut.write(data, 0, length)
        samplesWritten += (length / 2).toLong()
    }

    fun finish(): LocalRecordingSegment? {
        try { pcmOut.flush() } catch (_: Throwable) {}
        try { pcmOut.close() } catch (_: Throwable) {}
        if (samplesWritten <= 0L) {
            pcmTmp.delete()
            aacTmp.delete()
            return null
        }

        if (!pcmTmp.renameTo(pcmFinal)) {
            pcmTmp.copyTo(pcmFinal, overwrite = true)
            pcmTmp.delete()
        }

        val encodedAac = encodePcmToAacM4a(pcmFinal, aacTmp)
        if (encodedAac && aacTmp.exists() && aacTmp.length() > 0L) {
            if (!aacTmp.renameTo(aacFinal)) {
                aacTmp.copyTo(aacFinal, overwrite = true)
                aacTmp.delete()
            }
        } else {
            aacTmp.delete()
        }

        val durationSeconds = samplesWritten.toDouble() / AndroidSegmentedAudioRecorder.SAMPLE_RATE_HZ.toDouble()
        val aacName = if (aacFinal.exists() && aacFinal.length() > 0L) aacFinal.name else pcmFinal.name
        val sizeBytes = if (aacFinal.exists() && aacFinal.length() > 0L) aacFinal.length() else pcmFinal.length()
        return LocalRecordingSegment(
            index = index,
            startSeconds = startSeconds,
            durationSeconds = durationSeconds,
            aacFileName = aacName,
            pcmFileName = pcmFinal.name,
            finalized = true,
            audioUploaded = false,
            sizeBytes = sizeBytes,
        )
    }

    private fun encodePcmToAacM4a(pcmFile: File, targetM4a: File): Boolean {
        var codec: MediaCodec? = null
        var muxer: MediaMuxer? = null
        var muxerStarted = false
        return try {
            val format = MediaFormat.createAudioFormat(
                MediaFormat.MIMETYPE_AUDIO_AAC,
                AndroidSegmentedAudioRecorder.SAMPLE_RATE_HZ,
                1,
            ).apply {
                setInteger(MediaFormat.KEY_AAC_PROFILE, MediaCodecInfo.CodecProfileLevel.AACObjectLC)
                setInteger(MediaFormat.KEY_BIT_RATE, AndroidSegmentedAudioRecorder.AAC_BIT_RATE)
                setInteger(MediaFormat.KEY_MAX_INPUT_SIZE, 16_384)
            }
            codec = MediaCodec.createEncoderByType(MediaFormat.MIMETYPE_AUDIO_AAC)
            codec.configure(format, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE)
            codec.start()

            muxer = MediaMuxer(targetM4a.absolutePath, MediaMuxer.OutputFormat.MUXER_OUTPUT_MPEG_4)
            var trackIndex = -1
            val bufferInfo = MediaCodec.BufferInfo()
            var inputDone = false
            var outputDone = false
            var ptsSamples = 0L
            val chunk = ByteArray(4_096)

            pcmFile.inputStream().use { input ->
                while (!outputDone) {
                    if (!inputDone) {
                        val inIdx = codec.dequeueInputBuffer(CODEC_TIMEOUT_US)
                        if (inIdx >= 0) {
                            val inBuf = codec.getInputBuffer(inIdx)!!
                            inBuf.clear()
                            val read = input.read(chunk, 0, minOf(chunk.size, inBuf.capacity()))
                            if (read <= 0) {
                                codec.queueInputBuffer(inIdx, 0, 0, ptsUs(ptsSamples), MediaCodec.BUFFER_FLAG_END_OF_STREAM)
                                inputDone = true
                            } else {
                                inBuf.put(chunk, 0, read)
                                codec.queueInputBuffer(inIdx, 0, read, ptsUs(ptsSamples), 0)
                                ptsSamples += (read / 2).toLong()
                            }
                        }
                    }
                    val outIdx = codec.dequeueOutputBuffer(bufferInfo, CODEC_TIMEOUT_US)
                    when {
                        outIdx == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED -> {
                            trackIndex = muxer.addTrack(codec.outputFormat)
                            muxer.start()
                            muxerStarted = true
                        }
                        outIdx >= 0 -> {
                            val outBuf = codec.getOutputBuffer(outIdx)
                            val isConfig = (bufferInfo.flags and MediaCodec.BUFFER_FLAG_CODEC_CONFIG) != 0
                            if (!isConfig && bufferInfo.size > 0 && muxerStarted && outBuf != null) {
                                outBuf.position(bufferInfo.offset)
                                outBuf.limit(bufferInfo.offset + bufferInfo.size)
                                muxer.writeSampleData(trackIndex, outBuf, bufferInfo)
                            }
                            codec.releaseOutputBuffer(outIdx, false)
                            if ((bufferInfo.flags and MediaCodec.BUFFER_FLAG_END_OF_STREAM) != 0) {
                                outputDone = true
                            }
                        }
                    }
                }
            }
            muxerStarted
        } catch (_: Throwable) {
            false
        } finally {
            try { codec?.stop() } catch (_: Throwable) {}
            try { codec?.release() } catch (_: Throwable) {}
            if (muxerStarted) try { muxer?.stop() } catch (_: Throwable) {}
            try { muxer?.release() } catch (_: Throwable) {}
        }
    }

    private fun ptsUs(samples: Long): Long = (samples * 1_000_000L) / AndroidSegmentedAudioRecorder.SAMPLE_RATE_HZ.toLong()

    companion object {
        private const val CODEC_TIMEOUT_US = 10_000L
    }
}
