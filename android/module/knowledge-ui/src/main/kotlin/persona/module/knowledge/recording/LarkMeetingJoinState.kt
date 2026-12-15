package persona.module.knowledge.recording

import persona.core.contracts.JsonCodec
import persona.core.contracts.api.RecordingNowWire
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.generated.LarkMeetingJoinAction
import persona.core.contracts.generated.LarkMeetingJoinError
import persona.core.contracts.generated.LarkMeetingJoinErrorCode
import persona.core.contracts.generated.LarkMeetingJoinReason
import persona.core.contracts.generated.LarkMeetingJoinRequest
import persona.core.contracts.generated.LarkJoinRecordingID
import persona.core.contracts.generated.LarkUpcomingMeeting
import java.net.URI
import java.time.Instant
import java.time.OffsetDateTime

/** Maximum meeting password length accepted by the hub (`LarkMeetingJoinRequest`). */
internal const val LARK_PASSWORD_MAX = 64

/** How often a waiting join is polled while visible (`docs/protocol/protocol.md` "Polling"). */
internal const val LARK_WAITING_POLL_MILLIS = 15_000L

/** How often `upcoming` is polled while waiting for calendar authorization. */
internal const val LARK_GRANT_POLL_MILLIS = 5_000L

/** Upper bound for polling `upcoming` after starting calendar authorization. */
internal const val LARK_GRANT_WAIT_MILLIS = 10 * 60_000L

/** How often `GET /api/v1/recordings?now=1` is polled while the Meetings tab is visible. */
internal const val RECORDINGS_ELSEWHERE_POLL_MILLIS = 30_000L

private val LARK_LINK_REGEX = Regex("""/j/(\d{9})(?!\d)""")
private val DIGITS_SEPARATORS_REGEX = Regex("""^[\d\s-]*$""")
private val IN_TEXT_NUMBER_REGEX = Regex("""(?<!\d)(\d{3})[ -]?(\d{3})[ -]?(\d{3})(?!\d)""")

/**
 * Extracts the 9-digit meeting number from typed digits (with optional spaces/dashes) or a pasted meeting link
 * ending in `/j/<9 digits>`. Returns null if [text] is not a valid 9-digit number or link.
 */
internal fun meetingDigits(text: String): String? {
    val link = LARK_LINK_REGEX.find(text)
    if (link != null) return link.groupValues[1]
    if (!DIGITS_SEPARATORS_REGEX.matches(text)) return null
    val digits = text.filter { it.isDigit() }
    return digits.takeIf { it.length == 9 }
}

/** Formats digits in groups of three (`123456789` → `123 456 789`). */
internal fun groupMeetingDigits(digits: String): String =
    digits.chunked(3).joinToString(" ")

/**
 * Formats what the owner typed or pasted into the meeting number field:
 * - A meeting link (`/j/<9 digits>`) or a single 9-digit number inside a pasted invite becomes grouped digits.
 * - Typed digits (with spaces/dashes) are grouped in threes as they come.
 * - Anything else is kept verbatim so the field can indicate that it is not a valid meeting number.
 */
internal fun formatMeetingNumberInput(text: String): String {
    val link = LARK_LINK_REGEX.find(text)
    if (link != null) return groupMeetingDigits(link.groupValues[1])
    if (DIGITS_SEPARATORS_REGEX.matches(text)) {
        val digits = text.filter { it.isDigit() }
        return if (digits.isEmpty()) "" else groupMeetingDigits(digits)
    }
    val matches = IN_TEXT_NUMBER_REGEX.findAll(text).toList()
    if (matches.size == 1) {
        val m = matches[0]
        return groupMeetingDigits(m.groupValues[1] + m.groupValues[2] + m.groupValues[3])
    }
    return text
}

/** Validates an external Feishu / developer console URL before opening it in-app. */
internal fun safeExternalWebUrl(raw: String?): String? {
    val trimmed = raw?.trim().orEmpty()
    if (trimmed.isEmpty()) return null
    val parsed = try {
        URI(trimmed)
    } catch (_: Exception) {
        return null
    }
    val scheme = parsed.scheme?.lowercase()
    if (scheme != "http" && scheme != "https") return null
    if (parsed.host.isNullOrBlank() || parsed.userInfo != null) return null
    return trimmed
}

/** Parses an RFC 3339 timestamp safely without throwing. */
internal fun parseLarkInstant(raw: String?): Instant? {
    val trimmed = raw?.trim().orEmpty()
    if (trimmed.isEmpty()) return null
    return try {
        OffsetDateTime.parse(trimmed).toInstant()
    } catch (_: Exception) {
        null
    }
}

/** Decodes a hub refusal on any of the four Feishu meeting routes into a typed [LarkMeetingJoinError]. */
internal fun parseLarkMeetingJoinError(error: Throwable): LarkMeetingJoinError? {
    val coded = hubCodedFailure(error) ?: return null
    val rawBody = coded.rawBody?.trim().orEmpty()
    if (rawBody.isNotEmpty()) {
        val decoded = try {
            JsonCodec.decodeFromString(LarkMeetingJoinError.serializer(), rawBody)
        } catch (_: Exception) {
            null
        }
        if (decoded != null && (decoded.code !is LarkMeetingJoinErrorCode.Unknown || decoded.code.raw.isNotEmpty() || decoded.error.isNotBlank())) {
            val normalizedCode = when {
                decoded.code !is LarkMeetingJoinErrorCode.Unknown || decoded.code.raw.isNotEmpty() -> decoded.code
                coded.status == 403 -> LarkMeetingJoinErrorCode.Forbidden
                else -> decoded.code
            }
            return decoded.copy(code = normalizedCode)
        }
    }
    val code = when {
        !coded.code.isNullOrBlank() -> LarkMeetingJoinErrorCode.of(coded.code!!)
        coded.status == 403 -> LarkMeetingJoinErrorCode.Forbidden
        else -> return null
    }
    val rawMessage = (coded as? Throwable)?.message?.trim().orEmpty()
    val errorText = if (rawMessage.startsWith("HTTP ")) "" else rawMessage
    return LarkMeetingJoinError(error = errorText, code = code)
}

/** True when a refusal means this hub or device cannot offer the Feishu meeting option. */
internal fun LarkMeetingJoinErrorCode.hidesLarkOption(): Boolean =
    this == LarkMeetingJoinErrorCode.Forbidden || this == LarkMeetingJoinErrorCode.LarkMeetingJoinOff

/**
 * Resolves the next action offered on a failed join:
 * obeys the hub's explicit [action] when present, and falls back to [reason] only when [action] is omitted on wire.
 */
internal fun resolveJoinFailureAction(
    action: LarkMeetingJoinAction?,
    reason: LarkMeetingJoinReason?,
): LarkMeetingJoinAction = when (action) {
    LarkMeetingJoinAction.Password -> LarkMeetingJoinAction.Password
    LarkMeetingJoinAction.EnablePermissions -> LarkMeetingJoinAction.EnablePermissions
    LarkMeetingJoinAction.None,
    is LarkMeetingJoinAction.Unknown,
    -> LarkMeetingJoinAction.None
    null -> when (reason) {
        LarkMeetingJoinReason.PasswordRequired,
        LarkMeetingJoinReason.PasswordWrong,
        -> LarkMeetingJoinAction.Password
        LarkMeetingJoinReason.NoPermission -> LarkMeetingJoinAction.EnablePermissions
        else -> LarkMeetingJoinAction.None
    }
}

/** Where a meeting recording's audio comes from on the Meetings screen. */
internal enum class MeetingSourceChoice {
    ThisDevice,
    FeishuMeeting,
}

/** State of the owner's upcoming Feishu calendar list in the picker. */
internal sealed interface LarkCalendarState {
    data object Loading : LarkCalendarState
    data object Failed : LarkCalendarState
    data object Unavailable : LarkCalendarState
    data class NeedsGrant(
        val grantPending: Boolean = false,
        val grantLink: String? = null,
        val askingGrant: Boolean = false,
        val openedGrant: Boolean = false,
        val grantError: Boolean = false,
    ) : LarkCalendarState

    data class Ready(
        val events: List<LarkUpcomingMeeting> = emptyList(),
    ) : LarkCalendarState
}

/**
 * The owner's current choice in the Feishu meeting picker.
 * [password] is strictly in-memory and never persisted to disk or saved instance state.
 */
internal data class LarkMeetingPick(
    val number: String = "",
    val event: LarkUpcomingMeeting? = null,
    val password: String = "",
    val passwordExpanded: Boolean = false,
    val numberRefused: Boolean = false,
    val numberErrorMessage: String? = null,
) {
    val isReady: Boolean get() = event != null || meetingDigits(number) != null
}

internal enum class LarkJoinPhase {
    Joining,
    Waiting,
    Joined,
    Failed,
}

internal enum class LarkJoinFailureNote {
    Off,
    Forbidden,
    Request,
}

internal data class LarkPermissionsOutcome(
    val ok: Boolean,
    val words: String = "",
    val link: String? = null,
    val isApplyLink: Boolean = false,
)

/**
 * Active Feishu meeting join card state shown in place of the idle entry card.
 * [request] never stores the meeting password.
 */
internal data class LarkJoinCardState(
    val phase: LarkJoinPhase,
    val request: LarkMeetingJoinRequest,
    val title: String = "",
    val recordingId: LarkJoinRecordingID? = null,
    val message: String = "",
    val retryable: Boolean = false,
    val action: LarkMeetingJoinAction = LarkMeetingJoinAction.None,
    val giveUpAt: String? = null,
    val cancelling: Boolean = false,
    val cancelError: Boolean = false,
    val note: LarkJoinFailureNote? = null,
    val enablingPermissions: Boolean = false,
    val permissionsOutcome: LarkPermissionsOutcome? = null,
    val permissionsError: Boolean = false,
)

internal data class LarkMeetingUiState(
    val sourceChoice: MeetingSourceChoice = MeetingSourceChoice.ThisDevice,
    val hiddenByHub: Boolean = false,
    val calendar: LarkCalendarState = LarkCalendarState.Loading,
    val calendarLoadedOnce: Boolean = false,
    val pick: LarkMeetingPick = LarkMeetingPick(),
    val join: LarkJoinCardState? = null,
    val elsewhere: List<RecordingNowWire> = emptyList(),
    val stoppingElsewhereIds: Set<String> = emptySet(),
    val elsewhereStopError: Boolean = false,
) {
    fun isLarkAvailable(featureEnabled: Boolean): Boolean = featureEnabled && !hiddenByHub
    fun isLarkSelected(featureEnabled: Boolean): Boolean =
        isLarkAvailable(featureEnabled) && sourceChoice == MeetingSourceChoice.FeishuMeeting
}
