@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)

package persona.core.contracts.api

import kotlinx.serialization.EncodeDefault
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * Wire contracts for phone meeting recording sync and segmented hub audio upload
 * (`docs/protocol/protocol.md` "Recording sync", `docs/assistant/meeting-minutes.md` "Field contract" & "Phase 5: hub transcription").
 *
 * Headless core contract: no Android or Compose imports.
 */

@Serializable
data class RecordingBookmarkWire(
    val at: Double,
    val label: String = "",
)

@Serializable
data class RecordingSegmentWire(
    val start: Double,
    val end: Double,
    val text: String,
    val echo: Boolean? = null,
)

@Serializable
data class RecordingCalendarHintWire(
    val title: String? = null,
    val attendees: List<String>? = null,
    val location: String? = null,
)

@Serializable
data class RecordingRoomUploadWire(
    val attendance: String,
)

/**
 * Full-state body for `PUT /api/v1/recordings/{id}`.
 * Each upload replaces the recording's stored state when [revision] is monotonically increasing.
 */
@Serializable
data class RecordingUploadRequest(
    val revision: Long,
    @SerialName("started_at") val startedAt: String,
    @SerialName("ended_at") val endedAt: String? = null,
    val duration: Double,
    val language: String,
    @EncodeDefault(EncodeDefault.Mode.ALWAYS) val device: String = "phone",
    @EncodeDefault(EncodeDefault.Mode.ALWAYS) val title: String = "",
    @EncodeDefault(EncodeDefault.Mode.ALWAYS) val kind: String = "meeting",
    @EncodeDefault(EncodeDefault.Mode.ALWAYS) val bookmarks: List<RecordingBookmarkWire> = emptyList(),
    @EncodeDefault(EncodeDefault.Mode.ALWAYS) val segments: List<RecordingSegmentWire> = emptyList(),
    @EncodeDefault(EncodeDefault.Mode.ALWAYS) val complete: Boolean = false,
    val calendar: RecordingCalendarHintWire? = null,
    val room: RecordingRoomUploadWire? = null,
    @SerialName("private") val privateMark: Boolean? = null,
    val transcription: String? = null,
)

/**
 * Authoritative response from `PUT /api/v1/recordings/{id}`.
 * `status` is `"stored"`, `"stale"`, or `"expired"`.
 * `transcription` is `"hub"` or `"device"` on managers supporting `meeting_transcription`; null on older managers.
 */
@Serializable
data class RecordingPutResponse(
    val id: String = "",
    val revision: Long = 0,
    val status: String = "",
    val attendance: String? = null,
    @SerialName("attendance_problem") val attendanceProblem: String? = null,
    val name: String? = null,
    @SerialName("name_source") val nameSource: String? = null,
    val transcription: String? = null,
    @SerialName("transcription_problem") val transcriptionProblem: String? = null,
    val stop: Boolean = false,
)

/** Response from `PUT /api/v1/recordings/{id}/audio?at=<seconds>`: remaining missing `[from, to]` second spans. */
@Serializable
data class RecordingAudioPutResponse(
    val gaps: List<List<Double>> = emptyList(),
)

/** Request body for `POST /api/v1/recordings/{id}/segments` (incremental segment append). */
@Serializable
data class RecordingSegmentsAppendRequest(
    val base: Long,
    val revision: Long,
    val from: Int,
    val segments: List<RecordingSegmentWire>,
    val duration: Double? = null,
    @SerialName("ended_at") val endedAt: String? = null,
    @EncodeDefault(EncodeDefault.Mode.ALWAYS) val complete: Boolean = false,
)

/** Response from `POST /api/v1/recordings/{id}/segments`. */
@Serializable
data class RecordingSegmentsAppendResponse(
    val id: String = "",
    val revision: Long = 0,
    val next: Int = 0,
    val status: String = "",
)

/** One stored recording entry returned by `GET /api/v1/recordings` reconciliation. */
@Serializable
data class RecordingRemoteState(
    val id: String = "",
    val revision: Long = 0,
    val complete: Boolean = false,
    @SerialName("started_at") val startedAt: String = "",
    @SerialName("minutes_state") val minutesState: String? = null,
    @SerialName("trimmed_at") val trimmedAt: String? = null,
    val name: String? = null,
    @SerialName("name_source") val nameSource: String? = null,
    val kind: String? = null,
    val space: String? = null,
)

/** Reconciliation snapshot returned by `GET /api/v1/recordings`. */
@Serializable
data class RecordingSyncStateResponse(
    val days: Int = 14,
    @SerialName("audio_days") val audioDays: Int? = null,
    @SerialName("text_days") val textDays: Int? = null,
    val recordings: List<RecordingRemoteState> = emptyList(),
    val deleted: List<String> = emptyList(),
) {
    /** Exact audio retention window in days (`0` means forever), falling back to legacy [days]. */
    val effectiveAudioDays: Int get() = audioDays ?: days

    /** Exact transcript text retention window in days (`0` means forever), falling back to legacy [days]. */
    val effectiveTextDays: Int get() = textDays ?: days
}

/** Response from `DELETE /api/v1/recordings/{id}`. */
@Serializable
data class RecordingDeleteResponse(
    val deleted: Boolean = false,
)

/** Response from `POST /api/v1/recordings/{id}/stop` (`"stopping"` or `"ended"`). */
@Serializable
data class RecordingStopResponse(
    val state: String = "",
)
