package persona.module.knowledge.recording

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import persona.core.contracts.HubScope
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.KnowledgeDetail
import persona.core.contracts.api.KnowledgeHit
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.KnowledgeList
import persona.core.contracts.api.KnowledgeRepository
import persona.core.contracts.api.RecordingAudioPutResponse
import persona.core.contracts.api.RecordingPutResponse
import persona.core.contracts.api.RecordingRemoteState
import persona.core.contracts.api.RecordingSyncStateResponse
import persona.core.contracts.api.RecordingUploadRequest
import java.io.File
import java.io.IOException
import java.time.Instant

@OptIn(ExperimentalCoroutinesApi::class)
class RecordingStorageAndSyncTest {
    @get:Rule val temp = TemporaryFolder()

    @Test fun recoverInterruptedKeepsFinalizedSegmentsDropsUnfinishedTailAndDoesNotRestart() {
        var clockMs = 1_765_800_000_000L
        val storage = RecordingStorage(temp.newFolder("recordings"), nowMillis = { clockMs })
        val id = "11111111-1111-4111-8111-111111111111"
        val dir = storage.recordingDir(id)

        // Finalized segment 0
        File(dir, "seg-0000.m4a").writeBytes(byteArrayOf(1, 2, 3, 4))
        File(dir, "seg-0000.pcm").writeBytes(ByteArray(3200))
        // Unfinished tail segment 1 (not finalized) + orphaned .tmp file
        File(dir, "seg-0001.m4a").writeBytes(byteArrayOf(9, 9))
        File(dir, "seg-0001.pcm.tmp").writeBytes(byteArrayOf(7, 7, 7))

        storage.save(
            LocalRecordingRecord(
                id = id,
                title = "Standup",
                startedAtIso = "2026-12-15T09:00:00Z",
                durationSeconds = 45.0,
                revision = 100L,
                active = true,
                complete = false,
                segments = listOf(
                    LocalRecordingSegment(0, 0.0, 30.0, "seg-0000.m4a", "seg-0000.pcm", finalized = true, sizeBytes = 4L),
                    LocalRecordingSegment(1, 30.0, 15.0, "seg-0001.m4a", "seg-0001.pcm", finalized = false, sizeBytes = 2L),
                ),
            ),
        )

        clockMs += 5_000L
        val recovered = storage.recoverInterrupted()
        assertEquals(1, recovered.size)
        val rec = storage.read(id)!!
        assertFalse(rec.active)
        assertTrue(rec.complete)
        assertTrue(rec.recovered)
        assertEquals(1, rec.segments.size)
        assertEquals(30.0, rec.durationSeconds, 0.01)
        assertNotNull(rec.endedAtIso)
        assertTrue(rec.revision > 100L)
        assertTrue(File(dir, "seg-0000.m4a").exists())
        assertTrue(File(dir, "seg-0000.pcm").exists())
        assertFalse(File(dir, "seg-0001.m4a").exists())
        assertFalse(File(dir, "seg-0001.pcm.tmp").exists())
    }

    @Test fun pruneExpiredRespectsAudioDaysZeroForeverAndSkipsActiveRecording() {
        val storage = RecordingStorage(temp.newFolder("recordings-prune"))
        val oldId = "22222222-2222-4222-8222-222222222222"
        val activeOldId = "33333333-3333-4333-8333-333333333333"
        storage.save(LocalRecordingRecord(id = oldId, startedAtIso = "2026-11-01T09:00:00Z", active = false, complete = true))
        storage.save(LocalRecordingRecord(id = activeOldId, startedAtIso = "2026-11-01T09:00:00Z", active = true, complete = false))

        val now = Instant.parse("2026-12-15T09:00:00Z")
        // 0 means forever -> deletes nothing
        assertTrue(storage.pruneExpired(0, now).isEmpty())
        assertNotNull(storage.read(oldId))
        // 14 days -> deletes inactive old recording, leaves active one intact
        assertEquals(listOf(oldId), storage.pruneExpired(14, now))
        assertNull(storage.read(oldId))
        assertNotNull(storage.read(activeOldId))
    }

    @Test fun syncEngineUploadsMetadataAudioSegmentsSequentiallyAndFinalComplete() = runTest {
        val storage = RecordingStorage(temp.newFolder("sync-happy"))
        val id = "44444444-4444-4444-8444-444444444444"
        val dir = storage.recordingDir(id)
        File(dir, "seg-0000.m4a").writeBytes(byteArrayOf(1, 2, 3, 4))
        File(dir, "seg-0000.pcm").writeBytes(ByteArray(6400) { 1 })
        File(dir, "seg-0001.m4a").writeBytes(byteArrayOf(5, 6, 7, 8))
        File(dir, "seg-0001.pcm").writeBytes(ByteArray(6400) { 2 })

        storage.save(
            LocalRecordingRecord(
                id = id,
                title = "Design Review",
                startedAtIso = "2026-12-15T10:00:00Z",
                endedAtIso = "2026-12-15T10:01:00Z",
                durationSeconds = 60.0,
                revision = 500L,
                transcriptionMode = "hub",
                active = false,
                complete = true,
                segments = listOf(
                    LocalRecordingSegment(0, 0.0, 30.0, "seg-0000.m4a", "seg-0000.pcm", finalized = true),
                    LocalRecordingSegment(1, 30.0, 30.0, "seg-0001.m4a", "seg-0001.pcm", finalized = true),
                ),
            ),
        )

        val repo = FakeRecordingRepository()
        val engine = RecordingSyncEngine(
            storage = storage,
            scope = backgroundScope,
            repositoryProvider = { repo },
        )

        assertTrue(engine.syncOnce(forceReconcile = true))
        // 1) Initial PUT complete=false (since audio segments pending), 2) PUT audio at 0.0, 3) PUT audio at 30.0, 4) Final PUT complete=true
        assertEquals(2, repo.putCalls.size)
        assertFalse(repo.putCalls[0].second.complete)
        assertTrue(repo.putCalls[1].second.complete)
        assertEquals(listOf(0.0, 30.0), repo.audioCalls.map { it.second })

        val updated = storage.read(id)!!
        assertTrue(updated.segments.all { it.audioUploaded })
        // Local PCM scratch deleted after hub acknowledgment, AAC kept locally
        assertFalse(File(dir, "seg-0000.pcm").exists())
        assertTrue(File(dir, "seg-0000.m4a").exists())
        assertEquals(RecordingSyncStatus.Synced, engine.snapshot.value.status)
    }

    @Test fun syncEngineHandles410TombstoneAndKbDisabledReadOnlyPause() = runTest {
        val storage = RecordingStorage(temp.newFolder("sync-errors"))
        val goneId = "55555555-5555-4555-8555-555555555555"
        val keptId = "66666666-6666-4666-8666-666666666666"
        storage.save(LocalRecordingRecord(id = goneId, startedAtIso = "2026-12-15T10:10:00Z", active = false, complete = true, revision = 10L))
        storage.save(LocalRecordingRecord(id = keptId, startedAtIso = "2026-12-15T10:05:00Z", active = false, complete = true, revision = 20L))

        val repo = FakeRecordingRepository().apply {
            putErrorForId[goneId] = codedFailure(410, "recording_deleted")
            putErrorForId[keptId] = codedFailure(503, "kb_disabled")
        }
        val engine = RecordingSyncEngine(
            storage = storage,
            scope = backgroundScope,
            repositoryProvider = { repo },
        )

        assertFalse(engine.syncOnce(forceReconcile = true))
        // 410 tombstone deletes goneId locally
        assertNull(storage.read(goneId))
        // kb_disabled pauses automatic retry without deleting keptId
        assertNotNull(storage.read(keptId))
        assertEquals(RecordingSyncStatus.Paused, engine.snapshot.value.status)
        assertEquals(RecordingSyncPauseReason.KbDisabled, engine.snapshot.value.pauseReason)

        // kb_read_only also pauses
        repo.putErrorForId[keptId] = codedFailure(403, "kb_read_only")
        assertFalse(engine.syncOnce(forceReconcile = false))
        assertEquals(RecordingSyncPauseReason.KbReadOnly, engine.snapshot.value.pauseReason)
        assertNotNull(storage.read(keptId))
    }

    @Test fun syncEngineReconcilesHubDeletesUpdatesHubNameAndRetriesDeletes() = runTest {
        val storage = RecordingStorage(temp.newFolder("sync-reconcile"))
        val deletedElsewhere = "77777777-7777-4777-8777-777777777777"
        val renamedOnHub = "88888888-8888-4888-8888-888888888888"
        storage.save(LocalRecordingRecord(id = deletedElsewhere, startedAtIso = "2026-12-15T09:00:00Z", active = false, complete = true, revision = 10L))
        storage.save(LocalRecordingRecord(id = renamedOnHub, startedAtIso = "2026-12-15T09:30:00Z", active = false, complete = true, revision = 15L))

        val repo = FakeRecordingRepository().apply {
            reconcileResponse = RecordingSyncStateResponse(
                days = 30,
                audioDays = 21,
                textDays = 0,
                recordings = listOf(
                    RecordingRemoteState(
                        id = renamedOnHub,
                        revision = 15L,
                        complete = true,
                        startedAt = "2026-12-15T09:30:00Z",
                        name = "Q4 Planning",
                        nameSource = "model",
                    ),
                ),
                deleted = listOf(deletedElsewhere),
            )
        }
        val engine = RecordingSyncEngine(
            storage = storage,
            scope = backgroundScope,
            repositoryProvider = { repo },
        )

        assertTrue(engine.syncOnce(forceReconcile = true))
        assertNull(storage.read(deletedElsewhere))
        val updated = storage.read(renamedOnHub)!!
        assertEquals("Q4 Planning", updated.hubName)
        assertEquals(15L, updated.revision) // hubName update must never bump revision
        assertEquals(21, engine.snapshot.value.audioRetentionDays)
        assertEquals(0, engine.snapshot.value.textRetentionDays)

        // Backoff doubles up to max
        assertEquals(5_000L, engine.computeBackoffMillis(1))
        assertEquals(10_000L, engine.computeBackoffMillis(2))
        assertEquals(20_000L, engine.computeBackoffMillis(3))
        assertEquals(600_000L, engine.computeBackoffMillis(10))
    }

    private fun codedFailure(statusCode: Int, errorCode: String): IOException =
        object : IOException("HTTP $statusCode $errorCode"), HubCodedFailure {
            override val status: Int = statusCode
            override val code: String = errorCode
        }
}

internal class FakeRecordingRepository : KnowledgeRepository {
    override val scope = HubScope("test", "gen-1")
    val putCalls = mutableListOf<Pair<String, RecordingUploadRequest>>()
    val audioCalls = mutableListOf<Triple<String, Double, ByteArray>>()
    val deleteCalls = mutableListOf<String>()
    val putErrorForId = mutableMapOf<String, Exception>()
    var putTranscriptionMode: String = "hub"
    var hubStopNext: Boolean = false
    var reconcileResponse = RecordingSyncStateResponse()

    override suspend fun list(kind: KnowledgeKind, tag: String?) = KnowledgeList()
    override suspend fun detail(kind: KnowledgeKind, id: String) = KnowledgeDetail(kind.wire, id, "data/$id")
    override suspend fun search(query: String): List<KnowledgeHit> = emptyList()

    override suspend fun putRecording(id: String, upload: RecordingUploadRequest): RecordingPutResponse {
        putErrorForId[id]?.let { throw it }
        putCalls += id to upload
        return RecordingPutResponse(
            id = id,
            revision = upload.revision,
            status = "stored",
            transcription = putTranscriptionMode,
            stop = hubStopNext,
        )
    }

    override suspend fun putRecordingAudio(id: String, atSeconds: Double, pcm16Bytes: ByteArray): RecordingAudioPutResponse {
        audioCalls += Triple(id, atSeconds, pcm16Bytes)
        return RecordingAudioPutResponse(gaps = emptyList())
    }

    override suspend fun recordingStates(): RecordingSyncStateResponse = reconcileResponse

    override suspend fun deleteRecording(id: String): Boolean {
        deleteCalls += id
        return true
    }
}
