package persona.module.knowledge.recording

import kotlinx.serialization.Serializable
import persona.core.contracts.api.RecordingBookmarkWire

/**
 * Local durable state and UI presentation models for Android phone meeting recording (#4051).
 */

@Serializable
internal data class LocalRecordingSegment(
    val index: Int,
    val startSeconds: Double,
    val durationSeconds: Double,
    val aacFileName: String,
    val pcmFileName: String? = null,
    val finalized: Boolean = false,
    val audioUploaded: Boolean = false,
    val sizeBytes: Long = 0L,
)

@Serializable
internal data class LocalRecordingRecord(
    val id: String,
    val title: String = "",
    val kind: String = "meeting",
    val language: String = "zh-CN",
    val startedAtIso: String,
    val endedAtIso: String? = null,
    val durationSeconds: Double = 0.0,
    val revision: Long = 1L,
    /** `"hub"` requested at start; may settle to `"device"` if the hub refuses hub transcription. */
    val transcriptionMode: String = "hub",
    val active: Boolean = true,
    val complete: Boolean = false,
    val recovered: Boolean = false,
    val hubName: String? = null,
    val bookmarks: List<RecordingBookmarkWire> = emptyList(),
    val segments: List<LocalRecordingSegment> = emptyList(),
) {
    val finalizedSegments: List<LocalRecordingSegment> get() = segments.filter { it.finalized }
    val uploadedSegmentCount: Int get() = segments.count { it.finalized && it.audioUploaded }
    val pendingAudioSegments: List<LocalRecordingSegment>
        get() = segments.filter { it.finalized && !it.audioUploaded && !it.pcmFileName.isNullOrBlank() }
}

@Serializable
internal data class RecordingSyncStoreState(
    val syncedRevisions: Map<String, Long> = emptyMap(),
    val rejectedRevisions: Map<String, Long> = emptyMap(),
    val pendingDeletes: Set<String> = emptySet(),
    val days: Int = 14,
    val audioDays: Int? = null,
    val textDays: Int? = null,
    val daysKnown: Boolean = false,
) {
    val effectiveAudioDays: Int get() = audioDays ?: days
    val effectiveTextDays: Int get() = textDays ?: days
}

internal enum class RecordingSyncPauseReason {
    KbDisabled,
    KbReadOnly,
    AuthRequired,
    UnsupportedRoute,
}

internal enum class RecordingSyncStatus {
    Idle,
    Starting,
    Uploading,
    Synced,
    WaitingRetry,
    HubTranscriptionUnavailable,
    Paused,
    Failed,
}

internal enum class MeetingRecordingPhase {
    Idle,
    Recording,
    Finalizing,
    Completed,
}

internal enum class MeetingRecordingAlert {
    PermissionDenied,
    AudioFocusBusy,
    AudioFocusLost,
    CaptureFailed,
    ModuleOff,
}

internal data class MeetingRecordingUiState(
    val phase: MeetingRecordingPhase = MeetingRecordingPhase.Idle,
    val activeRecordingId: String? = null,
    val title: String = "",
    val startedAtIso: String? = null,
    val elapsedSeconds: Long = 0L,
    val inputLevel: Float = 0f,
    val bookmarkCount: Int = 0,
    val finalizedSegmentCount: Int = 0,
    val uploadedSegmentCount: Int = 0,
    val syncStatus: RecordingSyncStatus = RecordingSyncStatus.Idle,
    val pauseReason: RecordingSyncPauseReason? = null,
    val completedRecordingId: String? = null,
    val completedTitle: String = "",
    val completedDurationSeconds: Long = 0L,
    val completedSynced: Boolean = false,
    val alert: MeetingRecordingAlert? = null,
    val localPending: List<LocalRecordingRecord> = emptyList(),
) {
    val isRecording: Boolean get() = phase == MeetingRecordingPhase.Recording || phase == MeetingRecordingPhase.Finalizing
}

internal fun formatElapsedClock(totalSeconds: Long): String {
    val safe = totalSeconds.coerceAtLeast(0L)
    val hours = safe / 3600L
    val minutes = (safe % 3600L) / 60L
    val seconds = safe % 60L
    return if (hours > 0L) "%d:%02d:%02d".format(java.util.Locale.US, hours, minutes, seconds)
    else "%02d:%02d".format(java.util.Locale.US, minutes, seconds)
}
