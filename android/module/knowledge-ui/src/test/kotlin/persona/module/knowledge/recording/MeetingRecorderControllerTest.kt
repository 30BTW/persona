package persona.module.knowledge.recording

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import persona.core.moduleapi.AudioBroker
import persona.core.moduleapi.AudioUse
import java.io.File

@OptIn(ExperimentalCoroutinesApi::class)
class MeetingRecorderControllerTest {
    @get:Rule val temp = TemporaryFolder()

    @Test fun fullRecordingLifecycleAcquiresAudioFocusRotatesSegmentsAndStopsCleanly() = runTest {
        var nowMs = 1_765_800_000_000L
        val storage = RecordingStorage(temp.newFolder("ctrl-lifecycle"), nowMillis = { nowMs })
        val capture = FakeCaptureEngine()
        val broker = AudioBroker.withoutSystem()
        val repo = FakeRecordingRepository()
        var serviceStarted = 0
        var serviceStopped = 0

        val controller = MeetingRecorderController(
            storage = storage,
            captureEngine = capture,
            scope = backgroundScope,
            repositoryProvider = { repo },
            audioFocusProvider = { broker },
            nowMillis = { nowMs },
            uuidProvider = { "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" },
            startServiceCallback = { serviceStarted += 1 },
            stopServiceCallback = { serviceStopped += 1 },
        )

        assertTrue(controller.startRecording(languageTag = "en-US", defaultTitleFormat = { "Meeting · $it" }))
        assertEquals(MeetingRecordingPhase.Recording, controller.state.value.phase)
        assertEquals(1, serviceStarted)
        assertEquals("knowledge-ui" to AudioUse.Recording, broker.held)

        // Emit segment 0 and add a bookmark
        nowMs += 30_000L
        capture.emitSegment(index = 0, startSeconds = 0.0, durationSeconds = 30.0)
        controller.addBookmark("Action")
        assertEquals(1, controller.state.value.finalizedSegmentCount)
        assertEquals(1, controller.state.value.bookmarkCount)

        // Stop recording -> finalizes tail segment 1, releases AudioBroker, stops service, uploads
        nowMs += 12_000L
        capture.tailOnStop = LocalRecordingSegment(
            index = 1,
            startSeconds = 30.0,
            durationSeconds = 12.0,
            aacFileName = "seg-0001.m4a",
            pcmFileName = "seg-0001.pcm",
            finalized = true,
            sizeBytes = 6400L,
        )
        File(storage.recordingDir("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), "seg-0001.pcm").writeBytes(ByteArray(6400))
        controller.stopRecording()
        runCurrent()

        assertEquals(MeetingRecordingPhase.Completed, controller.state.value.phase)
        assertEquals("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", controller.state.value.completedRecordingId)
        assertEquals(1, serviceStopped)
        assertNull(broker.held)
        assertTrue(controller.state.value.completedSynced)
        assertTrue(repo.putCalls.any { it.second.complete })
        assertEquals(listOf(0.0, 30.0), repo.audioCalls.map { it.second })
    }

    @Test fun audioFocusCollisionRefusesStartAndPreemptionStopsCleanly() = runTest {
        val storage = RecordingStorage(temp.newFolder("ctrl-focus"))
        val capture = FakeCaptureEngine()
        val broker = AudioBroker.withoutSystem()
        val controller = MeetingRecorderController(
            storage = storage,
            captureEngine = capture,
            scope = backgroundScope,
            repositoryProvider = { null },
            audioFocusProvider = { broker },
        )

        // Voice conversation (higher priority than Recording) already holds audio focus
        val voiceGrant = broker.request("voice", AudioUse.Conversation) {}
        assertNotNull(voiceGrant)
        assertFalse(controller.startRecording())
        assertEquals(MeetingRecordingPhase.Idle, controller.state.value.phase)
        assertEquals(MeetingRecordingAlert.AudioFocusBusy, controller.state.value.alert)
        assertFalse(capture.started)

        // Release voice chat -> now meeting recording can start
        voiceGrant!!.release()
        assertTrue(controller.startRecording())
        assertEquals(MeetingRecordingPhase.Recording, controller.state.value.phase)

        // Incoming higher-priority Call preempts recording -> cleanly stops & surfaces AudioFocusLost
        val callGrant = broker.request("call", AudioUse.Call) {}
        assertNotNull(callGrant)
        assertEquals(MeetingRecordingPhase.Completed, controller.state.value.phase)
        assertEquals(MeetingRecordingAlert.AudioFocusLost, controller.state.value.alert)
        callGrant!!.release()
    }

    @Test fun moduleOffRefusesStartWithoutOpeningMicrophone() = runTest {
        val storage = RecordingStorage(temp.newFolder("ctrl-modoff"))
        val capture = FakeCaptureEngine()
        val controller = MeetingRecorderController(
            storage = storage,
            captureEngine = capture,
            scope = backgroundScope,
            repositoryProvider = { null },
            audioFocusProvider = { null },
        )

        assertFalse(controller.startRecording(recordingModuleEnabled = false))
        assertEquals(MeetingRecordingPhase.Idle, controller.state.value.phase)
        assertEquals(MeetingRecordingAlert.ModuleOff, controller.state.value.alert)
        assertFalse(capture.started)
    }
}

private class FakeCaptureEngine : AudioCaptureEngine {
    var started = false
    var tailOnStop: LocalRecordingSegment? = null
    private var outputDir: File? = null
    private var onSeg: ((LocalRecordingSegment) -> Unit)? = null

    override fun start(
        recordingId: String,
        outputDir: File,
        segmentDurationSeconds: () -> Int,
        onLevel: (Float) -> Unit,
        onSegmentFinalized: (LocalRecordingSegment) -> Unit,
        onError: (Throwable) -> Unit,
    ): Boolean {
        started = true
        this.outputDir = outputDir
        this.onSeg = onSegmentFinalized
        return true
    }

    fun emitSegment(index: Int, startSeconds: Double, durationSeconds: Double) {
        val dir = requireNotNull(outputDir)
        val aac = "seg-%04d.m4a".format(index)
        val pcm = "seg-%04d.pcm".format(index)
        File(dir, aac).writeBytes(byteArrayOf(1, 2, 3, 4))
        File(dir, pcm).writeBytes(ByteArray(3200) { 1 })
        onSeg?.invoke(
            LocalRecordingSegment(
                index = index,
                startSeconds = startSeconds,
                durationSeconds = durationSeconds,
                aacFileName = aac,
                pcmFileName = pcm,
                finalized = true,
                sizeBytes = 4L,
            ),
        )
    }

    override fun stop(): LocalRecordingSegment? = tailOnStop
}
