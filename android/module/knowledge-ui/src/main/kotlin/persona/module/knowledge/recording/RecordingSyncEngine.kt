package persona.module.knowledge.recording

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.KnowledgeRepository
import persona.core.contracts.api.RecordingUploadRequest
import java.io.IOException
import java.time.Instant

internal data class RecordingSyncSnapshot(
    val status: RecordingSyncStatus = RecordingSyncStatus.Idle,
    val pauseReason: RecordingSyncPauseReason? = null,
    val uploadingId: String? = null,
    val audioRetentionDays: Int = 14,
    val textRetentionDays: Int = 0,
    val pendingDeleteCount: Int = 0,
)

/**
 * Durable synchronization and sequential audio segment upload queue for phone meeting recordings
 * (`docs/apple/recording.md` "Synchronization", `docs/assistant/meeting-minutes.md` "Phase 5: hub transcription").
 *
 * - Uploads recording metadata via `PUT /api/v1/recordings/{id}` (`kind = "meeting"`, `transcription = "hub"`).
 * - Uploads each finalized audio segment sequentially via `PUT /api/v1/recordings/{id}/audio?at=<seconds>`.
 * - Re-uploads final `PUT /api/v1/recordings/{id}` with `complete = true` once recording ends.
 * - Handles `410 recording_deleted` tombstones by discarding the pending upload and removing the local copy.
 * - Pauses automatic retries (without dropping local files) on `kb_disabled`, `kb_read_only`, auth errors (401/403),
 *   or unsupported route (404 / UnsupportedOperationException); resumes on foreground return or manual retry.
 * - Transient errors (`503 assistant_offline` / `kb_unavailable`, 5xx, 429, IOException) retry with exponential
 *   backoff starting at 5 s up to 10 min.
 */
internal class RecordingSyncEngine(
    private val storage: RecordingStorage,
    private val scope: CoroutineScope,
    private val repositoryProvider: () -> KnowledgeRepository?,
    private val onHubRequestedStop: (String) -> Unit = {},
    private val onRecordsChanged: () -> Unit = {},
    private val nowMillis: () -> Long = System::currentTimeMillis,
    private val baseBackoffMillis: Long = 5_000L,
    private val maxBackoffMillis: Long = 600_000L,
    private val reconcileIntervalMillis: Long = 600_000L,
) {
    private val _snapshot = MutableStateFlow(initialSnapshot())
    val snapshot: StateFlow<RecordingSyncSnapshot> = _snapshot.asStateFlow()

    private var worker: Job? = null
    private var rerunRequested = false
    private var failures = 0
    private var lastReconcileAtMs: Long? = null
    private var automaticRetryPaused = false

    private fun initialSnapshot(): RecordingSyncSnapshot {
        val state = storage.readSyncState()
        return RecordingSyncSnapshot(
            audioRetentionDays = state.effectiveAudioDays,
            textRetentionDays = state.effectiveTextDays,
            pendingDeleteCount = state.pendingDeletes.size,
        )
    }

    /** Schedules a sync pass (coalesced). Clears backoff if a new segment or stop arrived. */
    fun scheduleSync(manual: Boolean = false) {
        if (manual) {
            automaticRetryPaused = false
            failures = 0
            _snapshot.update { it.copy(pauseReason = null) }
        }
        if (automaticRetryPaused && !manual) return
        if (worker?.isActive == true) {
            rerunRequested = true
            return
        }
        worker = scope.launch {
            runLoop(forceReconcile = manual)
        }
    }

    /** Called when app returns to foreground: clears pause/backoff and reconciles if interval elapsed. */
    fun onForeground() {
        automaticRetryPaused = false
        failures = 0
        val elapsed = lastReconcileAtMs?.let { nowMillis() - it } ?: Long.MAX_VALUE
        val shouldReconcile = elapsed >= reconcileIntervalMillis
        if (worker?.isActive == true) {
            rerunRequested = true
            return
        }
        worker = scope.launch {
            runLoop(forceReconcile = shouldReconcile)
        }
    }

    /** Deletes a local recording and queues `DELETE /api/v1/recordings/{id}` if it was ever synced. */
    fun deleteLocalAndRemote(id: String) {
        val store = storage.readSyncState()
        val wasSynced = id in store.syncedRevisions
        storage.deleteRecording(id)
        val next = store.copy(
            syncedRevisions = store.syncedRevisions - id,
            rejectedRevisions = store.rejectedRevisions - id,
            pendingDeletes = if (wasSynced) store.pendingDeletes + id else store.pendingDeletes,
        )
        storage.saveSyncState(next)
        _snapshot.update { it.copy(pendingDeleteCount = next.pendingDeletes.size) }
        onRecordsChanged()
        if (wasSynced) scheduleSync(manual = true)
    }

    /** Executes one immediate synchronization pass synchronously (useful for unit tests and finalization). */
    suspend fun syncOnce(forceReconcile: Boolean = false): Boolean {
        val repository = repositoryProvider() ?: run {
            _snapshot.update { it.copy(status = RecordingSyncStatus.WaitingRetry, uploadingId = null) }
            return false
        }

        // 1. Flush pending deletes first (per docs/apple/recording.md: 404 keeps pending).
        if (!flushPendingDeletes(repository)) return false

        // 2. Reconcile if due or requested.
        val now = nowMillis()
        val needsReconcile = forceReconcile || lastReconcileAtMs == null || (now - (lastReconcileAtMs ?: 0L) >= reconcileIntervalMillis)
        if (needsReconcile) {
            if (!reconcile(repository)) return false
            lastReconcileAtMs = nowMillis()
        }

        // 3. Upload active and completed unsynced recordings & finalized audio segments.
        val records = storage.listRecordings()
        var hadTransientFailure = false
        var sawHubUnavailable = false

        for (record in records) {
            val outcome = syncRecord(repository, record)
            when (outcome) {
                SyncRecordResult.Done -> Unit
                SyncRecordResult.HubUnavailable -> sawHubUnavailable = true
                SyncRecordResult.TransientFailure -> {
                    hadTransientFailure = true
                    break
                }
                SyncRecordResult.Paused -> return false
            }
        }

        val currentStore = storage.readSyncState()
        if (currentStore.daysKnown) {
            val pruned = storage.pruneExpired(currentStore.effectiveAudioDays, Instant.ofEpochMilli(nowMillis()))
            if (pruned.isNotEmpty()) onRecordsChanged()
        }

        val remainingPending = storage.listRecordings().any { needsUpload(it, storage.readSyncState()) }
        val finalStatus = when {
            automaticRetryPaused -> RecordingSyncStatus.Paused
            hadTransientFailure -> RecordingSyncStatus.WaitingRetry
            sawHubUnavailable -> RecordingSyncStatus.HubTranscriptionUnavailable
            remainingPending -> RecordingSyncStatus.WaitingRetry
            else -> RecordingSyncStatus.Synced
        }
        _snapshot.update {
            it.copy(
                status = finalStatus,
                uploadingId = null,
                audioRetentionDays = currentStore.effectiveAudioDays,
                textRetentionDays = currentStore.effectiveTextDays,
                pendingDeleteCount = currentStore.pendingDeletes.size,
            )
        }
        onRecordsChanged()
        return !hadTransientFailure && !automaticRetryPaused
    }

    private suspend fun runLoop(forceReconcile: Boolean) {
        var reconcileNext = forceReconcile
        while (true) {
            rerunRequested = false
            val ok = syncOnce(forceReconcile = reconcileNext)
            reconcileNext = false
            if (ok) {
                failures = 0
                if (!rerunRequested) break
                continue
            }
            if (automaticRetryPaused || repositoryProvider() == null) break
            failures += 1
            val backoff = computeBackoffMillis(failures)
            _snapshot.update { it.copy(status = RecordingSyncStatus.WaitingRetry, uploadingId = null) }
            delay(backoff)
            // After backoff wait, loop runs again unless paused or cancelled.
        }
    }

    internal fun computeBackoffMillis(attempt: Int): Long {
        val shift = (attempt - 1).coerceIn(0, 10)
        return (baseBackoffMillis shl shift).coerceAtMost(maxBackoffMillis)
    }

    private suspend fun flushPendingDeletes(repository: KnowledgeRepository): Boolean {
        val store = storage.readSyncState()
        if (store.pendingDeletes.isEmpty()) return true
        var updated = store
        for (id in store.pendingDeletes.toList()) {
            try {
                repository.deleteRecording(id)
                updated = updated.copy(pendingDeletes = updated.pendingDeletes - id)
                storage.saveSyncState(updated)
                _snapshot.update { it.copy(pendingDeleteCount = updated.pendingDeletes.size) }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                val failure = error as? HubCodedFailure
                if (failure?.status == 404) {
                    // Per docs/apple/recording.md: DELETE 404 does not confirm deletion; keep pending.
                    continue
                }
                val pause = classifyPause(error)
                if (pause != null) {
                    enterPause(pause)
                    return false
                }
                return false
            }
        }
        return true
    }

    private suspend fun reconcile(repository: KnowledgeRepository): Boolean {
        val remote = try {
            repository.recordingStates()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            val pause = classifyPause(error)
            if (pause != null) {
                enterPause(pause)
            }
            return false
        }

        val currentStore = storage.readSyncState()
        val deletedSet = remote.deleted.map { it.lowercase() }.toSet()
        var synced = currentStore.syncedRevisions.toMutableMap()
        var rejected = currentStore.rejectedRevisions.toMutableMap()

        // Remove any recording tombstoned on the hub (deleted elsewhere).
        for (local in storage.listRecordings()) {
            if (local.id.lowercase() in deletedSet) {
                storage.deleteRecording(local.id)
                synced.remove(local.id)
                rejected.remove(local.id)
            }
        }

        // Apply remote hubName without bumping revision; note remote synced revisions.
        for (entry in remote.recordings) {
            val id = entry.id
            val existingSynced = synced[id] ?: 0L
            if (entry.revision > existingSynced) {
                synced[id] = entry.revision
            }
            val local = storage.read(id)
            if (local != null && !entry.name.isNullOrBlank() && entry.name != local.hubName) {
                storage.save(local.copy(hubName = entry.name))
            }
        }

        val nextStore = currentStore.copy(
            syncedRevisions = synced,
            rejectedRevisions = rejected,
            days = remote.days,
            audioDays = remote.audioDays,
            textDays = remote.textDays,
            daysKnown = true,
        )
        storage.saveSyncState(nextStore)
        _snapshot.update {
            it.copy(
                audioRetentionDays = nextStore.effectiveAudioDays,
                textRetentionDays = nextStore.effectiveTextDays,
            )
        }
        return true
    }

    private enum class SyncRecordResult {
        Done,
        HubUnavailable,
        TransientFailure,
        Paused,
    }

    private suspend fun syncRecord(repository: KnowledgeRepository, initialRecord: LocalRecordingRecord): SyncRecordResult {
        var record = initialRecord
        val store = storage.readSyncState()
        if (!needsUpload(record, store)) return SyncRecordResult.Done

        _snapshot.update { it.copy(status = RecordingSyncStatus.Uploading, uploadingId = record.id) }

        val needsInitialPut = (store.syncedRevisions[record.id] ?: 0L) < record.revision &&
            (!record.complete || record.pendingAudioSegments.isEmpty())

        // Always register the recording on the hub first before uploading audio segments.
        val neverRegistered = record.id !in store.syncedRevisions
        if (neverRegistered || needsInitialPut) {
            val putOutcome = uploadMetadata(repository, record, completeOverride = if (record.pendingAudioSegments.isNotEmpty()) false else record.complete)
            when (putOutcome) {
                is PutOutcome.Updated -> {
                    record = putOutcome.record
                    if (putOutcome.hubStopped && record.active) {
                        onHubRequestedStop(record.id)
                    }
                    if (putOutcome.hubTranscriptionUnavailable) {
                        return SyncRecordResult.HubUnavailable
                    }
                }
                PutOutcome.Tombstoned -> return SyncRecordResult.Done
                PutOutcome.Rejected -> return SyncRecordResult.Done
                PutOutcome.Paused -> return SyncRecordResult.Paused
                PutOutcome.Transient -> return SyncRecordResult.TransientFailure
            }
        }

        // Sequentially upload finalized audio segments when hub transcription is active.
        if (record.transcriptionMode == "hub") {
            val pendingSegments = record.pendingAudioSegments.sortedBy { it.index }
            for (seg in pendingSegments) {
                val pcmName = seg.pcmFileName ?: continue
                val pcmFile = storage.segmentFile(record.id, pcmName)
                if (!pcmFile.exists() || pcmFile.length() == 0L) {
                    record = markSegmentUploaded(record.id, seg.index) ?: record
                    continue
                }
                val bytes = try {
                    pcmFile.readBytes()
                } catch (_: IOException) {
                    return SyncRecordResult.TransientFailure
                }
                if (bytes.isEmpty() || bytes.size % 2 != 0) {
                    record = markSegmentUploaded(record.id, seg.index) ?: record
                    continue
                }
                try {
                    repository.putRecordingAudio(record.id, seg.startSeconds, bytes)
                    storage.deletePcmAfterUpload(record.id, pcmName)
                    record = markSegmentUploaded(record.id, seg.index) ?: record
                    onRecordsChanged()
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (error: Exception) {
                    val failure = error as? HubCodedFailure
                    when {
                        failure?.status == 410 || failure?.code == "recording_deleted" -> {
                            handleTombstone(record.id)
                            return SyncRecordResult.Done
                        }
                        failure?.status == 409 && failure.code in setOf("not_hub", "transcription_final", "transcript_expired", "recording_stopped") -> {
                            // Hub is not accepting further audio chunks for this recording; stop retrying audio upload.
                            record = storage.update(record.id) { current ->
                                current.copy(
                                    transcriptionMode = if (failure.code == "not_hub") "device" else current.transcriptionMode,
                                    segments = current.segments.map { it.copy(audioUploaded = true) },
                                )
                            } ?: record
                            storage.deletePcmAfterUpload(record.id, pcmName)
                            if (failure.code == "recording_stopped" && record.active) {
                                onHubRequestedStop(record.id)
                            }
                            break
                        }
                        else -> {
                            val pause = classifyPause(error)
                            if (pause != null) {
                                enterPause(pause)
                                return SyncRecordResult.Paused
                            }
                            return SyncRecordResult.TransientFailure
                        }
                    }
                }
            }
        }

        // Once all pending audio segments have been uploaded and recording is complete, send final complete=true PUT.
        val refreshed = storage.read(record.id) ?: return SyncRecordResult.Done
        val currentStore = storage.readSyncState()
        val needsFinalCompletePut = refreshed.complete &&
            refreshed.pendingAudioSegments.isEmpty() &&
            (currentStore.syncedRevisions[refreshed.id] ?: 0L) < refreshed.revision
        if (needsFinalCompletePut) {
            return when (val putOutcome = uploadMetadata(repository, refreshed, completeOverride = true)) {
                is PutOutcome.Updated -> {
                    if (putOutcome.hubStopped && refreshed.active) onHubRequestedStop(refreshed.id)
                    if (putOutcome.hubTranscriptionUnavailable) SyncRecordResult.HubUnavailable else SyncRecordResult.Done
                }
                PutOutcome.Tombstoned, PutOutcome.Rejected -> SyncRecordResult.Done
                PutOutcome.Paused -> SyncRecordResult.Paused
                PutOutcome.Transient -> SyncRecordResult.TransientFailure
            }
        }

        return SyncRecordResult.Done
    }

    private sealed interface PutOutcome {
        data class Updated(
            val record: LocalRecordingRecord,
            val hubStopped: Boolean,
            val hubTranscriptionUnavailable: Boolean,
        ) : PutOutcome
        data object Tombstoned : PutOutcome
        data object Rejected : PutOutcome
        data object Paused : PutOutcome
        data object Transient : PutOutcome
    }

    private suspend fun uploadMetadata(
        repository: KnowledgeRepository,
        record: LocalRecordingRecord,
        completeOverride: Boolean,
    ): PutOutcome {
        val request = RecordingUploadRequest(
            revision = record.revision,
            startedAt = record.startedAtIso,
            endedAt = if (completeOverride) record.endedAtIso else null,
            duration = record.durationSeconds,
            language = record.language,
            device = "phone",
            title = record.title,
            kind = record.kind,
            bookmarks = record.bookmarks,
            segments = emptyList(),
            complete = completeOverride,
            transcription = record.transcriptionMode,
        )
        return try {
            val response = repository.putRecording(record.id, request)
            val settledMode = response.transcription?.takeIf { it.isNotBlank() } ?: "device"
            val updated = storage.update(record.id) { current ->
                current.copy(
                    transcriptionMode = settledMode,
                    hubName = response.name?.takeIf { it.isNotBlank() } ?: current.hubName,
                )
            } ?: record.copy(transcriptionMode = settledMode)

            val currentStore = storage.readSyncState()
            if (completeOverride == record.complete || !record.complete) {
                storage.saveSyncState(
                    currentStore.copy(
                        syncedRevisions = currentStore.syncedRevisions + (record.id to maxOf(record.revision, response.revision)),
                        rejectedRevisions = currentStore.rejectedRevisions - record.id,
                    ),
                )
            } else {
                // Initial registration before complete audio chunks finish; keep revision unsynced so final complete=true PUT runs.
                storage.saveSyncState(
                    currentStore.copy(
                        syncedRevisions = currentStore.syncedRevisions + (record.id to 0L),
                    ),
                )
            }
            PutOutcome.Updated(
                record = updated,
                hubStopped = response.stop,
                hubTranscriptionUnavailable = response.transcriptionProblem == "unavailable" || (record.transcriptionMode == "hub" && settledMode != "hub"),
            )
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            val failure = error as? HubCodedFailure
            when {
                failure?.status == 410 || failure?.code == "recording_deleted" -> {
                    handleTombstone(record.id)
                    PutOutcome.Tombstoned
                }
                failure?.status == 400 -> {
                    val currentStore = storage.readSyncState()
                    storage.saveSyncState(
                        currentStore.copy(rejectedRevisions = currentStore.rejectedRevisions + (record.id to record.revision)),
                    )
                    PutOutcome.Rejected
                }
                else -> {
                    val pause = classifyPause(error)
                    if (pause != null) {
                        enterPause(pause)
                        PutOutcome.Paused
                    } else {
                        PutOutcome.Transient
                    }
                }
            }
        }
    }

    private fun markSegmentUploaded(recordingId: String, segmentIndex: Int): LocalRecordingRecord? =
        storage.update(recordingId) { current ->
            current.copy(
                segments = current.segments.map { seg ->
                    if (seg.index == segmentIndex) seg.copy(audioUploaded = true, pcmFileName = null) else seg
                },
            )
        }

    private fun handleTombstone(recordingId: String) {
        storage.deleteRecording(recordingId)
        val currentStore = storage.readSyncState()
        storage.saveSyncState(
            currentStore.copy(
                syncedRevisions = currentStore.syncedRevisions - recordingId,
                rejectedRevisions = currentStore.rejectedRevisions - recordingId,
                pendingDeletes = currentStore.pendingDeletes - recordingId,
            ),
        )
        onRecordsChanged()
    }

    private fun needsUpload(record: LocalRecordingRecord, store: RecordingSyncStoreState): Boolean {
        if (store.rejectedRevisions[record.id] == record.revision) return false
        val syncedRev = store.syncedRevisions[record.id] ?: -1L
        val hasPendingAudio = record.transcriptionMode == "hub" && record.pendingAudioSegments.isNotEmpty()
        return syncedRev < record.revision || hasPendingAudio
    }

    private fun classifyPause(error: Exception): RecordingSyncPauseReason? {
        if (error is UnsupportedOperationException) return RecordingSyncPauseReason.UnsupportedRoute
        val failure = error as? HubCodedFailure ?: return null
        return when {
            failure.code == "kb_disabled" -> RecordingSyncPauseReason.KbDisabled
            failure.code == "kb_read_only" -> RecordingSyncPauseReason.KbReadOnly
            failure.status == 401 || (failure.status == 403 && failure.code != "kb_read_only") -> RecordingSyncPauseReason.AuthRequired
            failure.status == 404 && failure.code == null -> RecordingSyncPauseReason.UnsupportedRoute
            else -> null
        }
    }

    private fun enterPause(reason: RecordingSyncPauseReason) {
        automaticRetryPaused = true
        _snapshot.update { it.copy(status = RecordingSyncStatus.Paused, pauseReason = reason, uploadingId = null) }
    }
}
