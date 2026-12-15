package persona.module.knowledge.recording

import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.service.quicksettings.TileService
import androidx.core.content.ContextCompat
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.api.KnowledgeConnection
import persona.core.contracts.api.KnowledgeRepository
import persona.core.contracts.api.RecordingBookmarkWire
import persona.core.moduleapi.AudioFocus
import persona.core.moduleapi.AudioGrant
import persona.core.moduleapi.AudioUse
import java.io.File
import java.time.Instant
import java.time.OffsetDateTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Coordinates external start requests from the Quick Settings Tile or dynamic Launcher Shortcut
 * so [persona.module.knowledge.KnowledgeScreen] checks microphone permission and begins recording
 * in the foreground without touching `:app`.
 */
internal object MeetingRecordIntentBus {
    private val _pendingStart = MutableStateFlow(false)
    val pendingStart: StateFlow<Boolean> = _pendingStart.asStateFlow()

    fun requestStart() {
        _pendingStart.value = true
    }

    fun consumeStart(): Boolean {
        val current = _pendingStart.value
        if (current) _pendingStart.value = false
        return current
    }
}

/**
 * Pure, testable controller for phone meeting recording lifecycle:
 * - Acquires [AudioUse.Recording] through the core [AudioFocus] broker (cooperating with voice chat & calls).
 * - Persists segments in [RecordingStorage] (`filesDir/recordings/`, never cache).
 * - Recovers finalized segments after abnormal exit without auto-restarting the microphone.
 * - Drives [RecordingSyncEngine] for `PUT /api/v1/recordings/{id}`, sequential `PUT /api/v1/recordings/{id}/audio?at=`,
 *   final `complete = true` submission, reconciliation, and retries.
 */
internal class MeetingRecorderController(
    private val storage: RecordingStorage,
    private val captureEngine: AudioCaptureEngine,
    private val scope: CoroutineScope,
    private val repositoryProvider: () -> KnowledgeRepository?,
    private val audioFocusProvider: () -> AudioFocus?,
    private val nowMillis: () -> Long = System::currentTimeMillis,
    private val uuidProvider: () -> String = { UUID.randomUUID().toString().lowercase(Locale.US) },
    private val onStateChanged: (MeetingRecordingUiState) -> Unit = {},
    private val onRecordingCompletedSynced: () -> Unit = {},
    private val startServiceCallback: () -> Unit = {},
    private val stopServiceCallback: () -> Unit = {},
) {
    private val _state = MutableStateFlow(MeetingRecordingUiState())
    val state: StateFlow<MeetingRecordingUiState> = _state.asStateFlow()

    val syncEngine = RecordingSyncEngine(
        storage = storage,
        scope = scope,
        repositoryProvider = repositoryProvider,
        onHubRequestedStop = { id ->
            if (_state.value.activeRecordingId == id && _state.value.isRecording) {
                stopRecording()
            }
        },
        onRecordsChanged = { refreshFromStorage() },
        nowMillis = nowMillis,
    )

    private val recoveredOnce = AtomicBoolean(false)
    private val inForeground = AtomicBoolean(true)
    private var audioGrant: AudioGrant? = null
    private var activeStartedAtMs: Long = 0L
    private var timerJob: Job? = null

    init {
        scope.launch {
            syncEngine.snapshot.collect { snap ->
                _state.update { current ->
                    val completedSynced = current.completedRecordingId?.let { isFullySynced(it) } ?: current.completedSynced
                    current.copy(
                        syncStatus = snap.status,
                        pauseReason = snap.pauseReason,
                        completedSynced = completedSynced,
                    )
                }
                notifyState()
            }
        }
    }

    /** Runs once per process: recovers interrupted recordings (keeping finalized segments, never restarting mic). */
    fun initializeAndRecover() {
        if (recoveredOnce.compareAndSet(false, true)) {
            val recovered = storage.recoverInterrupted()
            refreshFromStorage()
            if (recovered.isNotEmpty()) {
                syncEngine.scheduleSync(manual = false)
            }
        } else {
            refreshFromStorage()
        }
    }

    fun setAppForeground(foreground: Boolean) {
        val wasForeground = inForeground.getAndSet(foreground)
        if (foreground && !wasForeground) {
            syncEngine.onForeground()
        }
    }

    fun reportPermissionDenied() {
        _state.update { it.copy(alert = MeetingRecordingAlert.PermissionDenied) }
        notifyState()
    }

    fun reportModuleOff() {
        _state.update { it.copy(alert = MeetingRecordingAlert.ModuleOff) }
        notifyState()
    }

    fun dismissAlert() {
        _state.update { it.copy(alert = null) }
        notifyState()
    }

    fun dismissCompleted() {
        _state.update { current ->
            if (current.phase == MeetingRecordingPhase.Completed) {
                current.copy(phase = MeetingRecordingPhase.Idle, completedRecordingId = null)
            } else {
                current
            }
        }
        notifyState()
    }

    /**
     * Starts a new phone meeting recording (`kind = "meeting"`, hub transcription baseline).
     * Shows immediate local feedback (Super Rule 5) before network registration finishes.
     */
    fun startRecording(
        languageTag: String = Locale.getDefault().toLanguageTag().ifBlank { "en-US" },
        defaultTitleFormat: (String) -> String = { "Meeting · $it" },
        recordingModuleEnabled: Boolean = true,
    ): Boolean {
        if (_state.value.isRecording) return true
        if (!recordingModuleEnabled) {
            reportModuleOff()
            return false
        }

        val grant = audioFocusProvider()?.request(
            owner = "knowledge-ui",
            use = AudioUse.Recording,
            onLost = {
                // Higher-priority call or voice conversation claimed audio focus: cleanly finalize and keep recorded segments.
                if (_state.value.isRecording) {
                    stopRecording(alertAfterStop = MeetingRecordingAlert.AudioFocusLost)
                }
            },
        )
        if (audioFocusProvider() != null && grant == null) {
            _state.update { it.copy(alert = MeetingRecordingAlert.AudioFocusBusy) }
            notifyState()
            return false
        }

        val id = uuidProvider()
        val nowMs = nowMillis()
        val startedInstant = Instant.ofEpochMilli(nowMs)
        val startedAtIso = OffsetDateTime.ofInstant(startedInstant, ZoneId.systemDefault()).toString()
        val shortTime = DateTimeFormatter.ofPattern("HH:mm", Locale.getDefault())
            .format(startedInstant.atZone(ZoneId.systemDefault()))
        val title = defaultTitleFormat(shortTime)
        val record = LocalRecordingRecord(
            id = id,
            title = title,
            kind = "meeting",
            language = languageTag,
            startedAtIso = startedAtIso,
            durationSeconds = 0.0,
            revision = nowMs,
            transcriptionMode = "hub",
            active = true,
            complete = false,
        )
        storage.save(record)
        val outputDir = storage.recordingDir(id)

        val started = captureEngine.start(
            recordingId = id,
            outputDir = outputDir,
            segmentDurationSeconds = {
                if (inForeground.get()) AndroidSegmentedAudioRecorder.FOREGROUND_SEGMENT_SECONDS
                else AndroidSegmentedAudioRecorder.BACKGROUND_SEGMENT_SECONDS
            },
            onLevel = { level ->
                _state.update { current ->
                    if (current.activeRecordingId == id && current.phase == MeetingRecordingPhase.Recording) {
                        current.copy(inputLevel = level)
                    } else current
                }
            },
            onSegmentFinalized = { segment ->
                onSegmentFinalized(id, segment)
            },
            onError = {
                if (_state.value.activeRecordingId == id && _state.value.isRecording) {
                    stopRecording(alertAfterStop = MeetingRecordingAlert.CaptureFailed)
                }
            },
        )

        if (!started) {
            grant?.release()
            storage.deleteRecording(id)
            _state.update { it.copy(alert = MeetingRecordingAlert.CaptureFailed) }
            notifyState()
            return false
        }

        audioGrant = grant
        activeStartedAtMs = nowMs
        _state.update { current ->
            current.copy(
                phase = MeetingRecordingPhase.Recording,
                activeRecordingId = id,
                title = title,
                startedAtIso = startedAtIso,
                elapsedSeconds = 0L,
                inputLevel = 0f,
                bookmarkCount = 0,
                finalizedSegmentCount = 0,
                uploadedSegmentCount = 0,
                syncStatus = RecordingSyncStatus.Starting,
                pauseReason = null,
                completedRecordingId = null,
                alert = null,
            )
        }
        notifyState()
        startServiceCallback()
        startTimer(id)
        syncEngine.scheduleSync(manual = true)
        return true
    }

    /** Records a timestamp bookmark at the current recording offset. */
    fun addBookmark(label: String = "") {
        val current = _state.value
        val id = current.activeRecordingId ?: return
        if (current.phase != MeetingRecordingPhase.Recording) return
        val atSeconds = ((nowMillis() - activeStartedAtMs).coerceAtLeast(0L)) / 1000.0
        val updated = storage.update(id) { rec ->
            rec.copy(
                bookmarks = rec.bookmarks + RecordingBookmarkWire(at = atSeconds, label = label),
                revision = maxOf(rec.revision + 1L, nowMillis()),
            )
        } ?: return
        _state.update { it.copy(bookmarkCount = updated.bookmarks.size) }
        notifyState()
        syncEngine.scheduleSync(manual = false)
    }

    /**
     * Stops the active recording, finalizes the open audio segment, marks `complete = true`,
     * releases [AudioFocus], stops the foreground service, and schedules final hub upload.
     */
    fun stopRecording(alertAfterStop: MeetingRecordingAlert? = null) {
        val current = _state.value
        val id = current.activeRecordingId ?: return
        if (!current.isRecording) return

        timerJob?.cancel()
        timerJob = null
        _state.update { it.copy(phase = MeetingRecordingPhase.Finalizing, inputLevel = 0f) }
        notifyState()

        val tailSegment = captureEngine.stop()
        audioGrant?.release()
        audioGrant = null
        stopServiceCallback()

        val nowMs = nowMillis()
        val elapsedSec = ((nowMs - activeStartedAtMs).coerceAtLeast(0L)) / 1000.0
        val finalized = storage.update(id) { rec ->
            val segments = if (tailSegment != null && rec.segments.none { it.index == tailSegment.index }) {
                rec.segments + tailSegment
            } else {
                rec.segments
            }
            val segmentsDuration = segments.filter { it.finalized }.sumOf { it.durationSeconds }
            val duration = maxOf(segmentsDuration, elapsedSec)
            rec.copy(
                active = false,
                complete = true,
                durationSeconds = duration,
                endedAtIso = RecordingStorage.computeEndedAtIso(rec.startedAtIso, duration, nowMs),
                revision = maxOf(rec.revision + 1L, nowMs),
                segments = segments,
            )
        }

        val finalDurationSec = (finalized?.durationSeconds?.toLong() ?: current.elapsedSeconds).coerceAtLeast(1L)
        val displayTitle = finalized?.hubName?.takeIf { it.isNotBlank() } ?: finalized?.title ?: current.title
        _state.update { stateNow ->
            stateNow.copy(
                phase = MeetingRecordingPhase.Completed,
                activeRecordingId = null,
                inputLevel = 0f,
                finalizedSegmentCount = finalized?.finalizedSegments?.size ?: stateNow.finalizedSegmentCount,
                uploadedSegmentCount = finalized?.uploadedSegmentCount ?: stateNow.uploadedSegmentCount,
                completedRecordingId = id,
                completedTitle = displayTitle,
                completedDurationSeconds = finalDurationSec,
                completedSynced = isFullySynced(id),
                alert = alertAfterStop,
                localPending = pendingLocalRecords(),
            )
        }
        notifyState()
        syncEngine.scheduleSync(manual = true)
    }

    fun retrySync() {
        syncEngine.scheduleSync(manual = true)
    }

    fun deleteLocalRecording(id: String) {
        if (_state.value.activeRecordingId == id) return
        syncEngine.deleteLocalAndRemote(id)
        if (_state.value.completedRecordingId == id) {
            dismissCompleted()
        } else {
            refreshFromStorage()
        }
    }

    private fun onSegmentFinalized(recordingId: String, segment: LocalRecordingSegment) {
        val nowMs = nowMillis()
        val updated = storage.update(recordingId) { rec ->
            if (rec.segments.any { it.index == segment.index }) return@update rec
            val nextSegments = rec.segments + segment
            val segDuration = nextSegments.filter { it.finalized }.sumOf { it.durationSeconds }
            rec.copy(
                durationSeconds = maxOf(rec.durationSeconds, segDuration),
                revision = maxOf(rec.revision + 1L, nowMs),
                segments = nextSegments,
            )
        } ?: return

        _state.update { current ->
            if (current.activeRecordingId == recordingId) {
                current.copy(
                    finalizedSegmentCount = updated.finalizedSegments.size,
                    uploadedSegmentCount = updated.uploadedSegmentCount,
                )
            } else current
        }
        notifyState()
        syncEngine.scheduleSync(manual = false)
    }

    private fun startTimer(recordingId: String) {
        timerJob?.cancel()
        timerJob = scope.launch {
            while (true) {
                delay(1_000L)
                val current = _state.value
                if (current.activeRecordingId != recordingId || current.phase != MeetingRecordingPhase.Recording) break
                val elapsed = ((nowMillis() - activeStartedAtMs).coerceAtLeast(0L)) / 1000L
                _state.update { it.copy(elapsedSeconds = elapsed) }
                notifyState()
            }
        }
    }

    private fun refreshFromStorage() {
        val current = _state.value
        val activeRec = current.activeRecordingId?.let { storage.read(it) }
        val completedId = current.completedRecordingId
        val completedRec = completedId?.let { storage.read(it) }
        val wasCompletedSynced = current.completedSynced
        val nowCompletedSynced = completedId?.let { isFullySynced(it) } ?: false

        _state.update { stateNow ->
            stateNow.copy(
                title = activeRec?.hubName?.takeIf { it.isNotBlank() } ?: activeRec?.title ?: stateNow.title,
                finalizedSegmentCount = activeRec?.finalizedSegments?.size ?: stateNow.finalizedSegmentCount,
                uploadedSegmentCount = activeRec?.uploadedSegmentCount ?: stateNow.uploadedSegmentCount,
                completedTitle = completedRec?.hubName?.takeIf { it.isNotBlank() } ?: completedRec?.title ?: stateNow.completedTitle,
                completedSynced = nowCompletedSynced,
                localPending = pendingLocalRecords(),
            )
        }
        notifyState()
        if (!wasCompletedSynced && nowCompletedSynced) {
            onRecordingCompletedSynced()
        }
    }

    private fun isFullySynced(id: String): Boolean {
        val rec = storage.read(id) ?: return false
        val store = storage.readSyncState()
        val revSynced = (store.syncedRevisions[id] ?: -1L) >= rec.revision
        val audioDone = rec.transcriptionMode != "hub" || rec.pendingAudioSegments.isEmpty()
        return rec.complete && revSynced && audioDone
    }

    private fun pendingLocalRecords(): List<LocalRecordingRecord> {
        val store = storage.readSyncState()
        return storage.listRecordings().filter { rec ->
            !rec.active && ((store.syncedRevisions[rec.id] ?: -1L) < rec.revision ||
                (rec.transcriptionMode == "hub" && rec.pendingAudioSegments.isNotEmpty()) ||
                rec.recovered)
        }
    }

    private fun notifyState() {
        onStateChanged(_state.value)
    }
}

/**
 * Process-scoped Android runtime holder inside `:module:knowledge-ui` connecting [MeetingRecorderController]
 * to [MeetingRecordingService], [MeetingRecordTileService], and the active [KnowledgeConnection] / [AudioFocus].
 */
internal object MeetingRecorderRuntime {
    private val lock = Any()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)

    @Volatile private var appContext: Context? = null
    @Volatile private var knowledgeConnection: KnowledgeConnection? = null
    @Volatile private var moduleAudioFocus: AudioFocus? = null
    @Volatile private var controllerInstance: MeetingRecorderController? = null
    @Volatile private var connectionObserverJob: Job? = null

    fun controller(context: Context): MeetingRecorderController = synchronized(lock) {
        val app = context.applicationContext
        appContext = app
        controllerInstance ?: MeetingRecorderController(
            storage = RecordingStorage(File(app.filesDir, "recordings")),
            captureEngine = AndroidSegmentedAudioRecorder(),
            scope = scope,
            repositoryProvider = { knowledgeConnection?.current?.value },
            audioFocusProvider = { moduleAudioFocus },
            onStateChanged = { state ->
                updateQuickSettingsTile(app)
                if (state.isRecording) {
                    MeetingRecordingService.updateNotification(app, state)
                }
            },
            onRecordingCompletedSynced = {
                persona.module.knowledge.KnowledgeEdits.changed()
            },
            startServiceCallback = {
                val intent = Intent(app, MeetingRecordingService::class.java).apply {
                    action = MeetingRecordingService.ACTION_START
                }
                try { ContextCompat.startForegroundService(app, intent) } catch (_: Throwable) {}
            },
            stopServiceCallback = {
                val intent = Intent(app, MeetingRecordingService::class.java).apply {
                    action = MeetingRecordingService.ACTION_STOP_SERVICE
                }
                try { app.startService(intent) } catch (_: Throwable) {}
            },
        ).also { created ->
            controllerInstance = created
            created.initializeAndRecover()
        }
    }

    fun currentStateOrIdle(): MeetingRecordingUiState = controllerInstance?.state?.value ?: MeetingRecordingUiState()

    fun bind(context: Context, connection: KnowledgeConnection, audioFocus: AudioFocus) {
        val ctrl = controller(context)
        val connectionChanged = synchronized(lock) {
            moduleAudioFocus = audioFocus
            val changed = knowledgeConnection !== connection
            knowledgeConnection = connection
            changed
        }
        if (connectionChanged) {
            connectionObserverJob?.cancel()
            connectionObserverJob = scope.launch {
                connection.current.collect { repo ->
                    if (repo != null) ctrl.syncEngine.scheduleSync(manual = false)
                }
            }
        }
    }

    fun updateQuickSettingsTile(context: Context) {
        try {
            TileService.requestListeningState(
                context.applicationContext,
                ComponentName(context.applicationContext, MeetingRecordTileService::class.java),
            )
        } catch (_: Throwable) {}
    }
}
