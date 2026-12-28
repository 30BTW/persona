package persona.core.contracts.api

import kotlinx.serialization.KSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.descriptors.PrimitiveKind
import kotlinx.serialization.descriptors.PrimitiveSerialDescriptor
import kotlinx.serialization.descriptors.SerialDescriptor
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder
import persona.core.contracts.generated.MemoryDreamOperationID
import persona.core.contracts.generated.MemoryDreamRun
import persona.core.contracts.generated.MemoryDreamSource

/**
 * Wire contracts for `GET /api/v1/assistant/memory/dreams/proposals` and the approve / reject decisions
 * (`schema/wire/memory-dream-proposals.schema.json`). Closed enum values decode to [Unknown] with the raw
 * string when a newer hub sends one this client does not know, and encode back unchanged.
 */

/** Stable identifier for a pending or decided memory organization proposal. */
@Serializable
@JvmInline
value class MemoryDreamProposalID(val raw: String) {
    override fun toString(): String = raw
}

/** Stable identifier for an anonymized fact or polarity regression case. */
@Serializable
@JvmInline
value class MemoryDreamRegressionID(val raw: String) {
    override fun toString(): String = raw
}

/** Deterministic 4-way classification of an owner edit diff before learning. */
@Serializable(with = MemoryDreamDiffClassSerializer::class)
sealed interface MemoryDreamDiffClass {
    val raw: String

    data object FactOrPolarityFix : MemoryDreamDiffClass { override val raw: String = "fact_or_polarity_fix" }
    data object ActionBoundary : MemoryDreamDiffClass { override val raw: String = "action_boundary" }
    data object NewInfoAdded : MemoryDreamDiffClass { override val raw: String = "new_info_added" }
    data object StableTonePreference : MemoryDreamDiffClass { override val raw: String = "stable_tone_preference" }

    /** A value this app does not know, kept as it came. */
    data class Unknown(override val raw: String) : MemoryDreamDiffClass

    companion object {
        val ALL: List<MemoryDreamDiffClass> = listOf(
            FactOrPolarityFix, ActionBoundary, NewInfoAdded, StableTonePreference,
        )

        fun of(raw: String): MemoryDreamDiffClass = when (raw) {
            "fact_or_polarity_fix" -> FactOrPolarityFix
            "action_boundary" -> ActionBoundary
            "new_info_added" -> NewInfoAdded
            "stable_tone_preference" -> StableTonePreference
            else -> Unknown(raw)
        }
    }
}

object MemoryDreamDiffClassSerializer : KSerializer<MemoryDreamDiffClass> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.MemoryDreamDiffClass", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): MemoryDreamDiffClass = MemoryDreamDiffClass.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: MemoryDreamDiffClass) = encoder.encodeString(value.raw)
}

/** Whether a proposal applies to a chat or person's writing style or to a global outbound action boundary. */
@Serializable(with = MemoryDreamProposalScopeSerializer::class)
sealed interface MemoryDreamProposalScope {
    val raw: String

    data object EntityStyle : MemoryDreamProposalScope { override val raw: String = "entity_style" }
    data object GlobalBoundary : MemoryDreamProposalScope { override val raw: String = "global_boundary" }

    /** A value this app does not know, kept as it came. */
    data class Unknown(override val raw: String) : MemoryDreamProposalScope

    companion object {
        val ALL: List<MemoryDreamProposalScope> = listOf(EntityStyle, GlobalBoundary)

        fun of(raw: String): MemoryDreamProposalScope = when (raw) {
            "entity_style" -> EntityStyle
            "global_boundary" -> GlobalBoundary
            else -> Unknown(raw)
        }
    }
}

object MemoryDreamProposalScopeSerializer : KSerializer<MemoryDreamProposalScope> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.MemoryDreamProposalScope", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): MemoryDreamProposalScope = MemoryDreamProposalScope.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: MemoryDreamProposalScope) = encoder.encodeString(value.raw)
}

/** Decision lifecycle status of a memory organization proposal. */
@Serializable(with = MemoryDreamProposalStatusSerializer::class)
sealed interface MemoryDreamProposalStatus {
    val raw: String

    data object Pending : MemoryDreamProposalStatus { override val raw: String = "pending" }
    data object Approved : MemoryDreamProposalStatus { override val raw: String = "approved" }
    data object Rejected : MemoryDreamProposalStatus { override val raw: String = "rejected" }

    /** A value this app does not know, kept as it came. */
    data class Unknown(override val raw: String) : MemoryDreamProposalStatus

    companion object {
        val ALL: List<MemoryDreamProposalStatus> = listOf(Pending, Approved, Rejected)

        fun of(raw: String): MemoryDreamProposalStatus = when (raw) {
            "pending" -> Pending
            "approved" -> Approved
            "rejected" -> Rejected
            else -> Unknown(raw)
        }
    }
}

object MemoryDreamProposalStatusSerializer : KSerializer<MemoryDreamProposalStatus> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.MemoryDreamProposalStatus", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): MemoryDreamProposalStatus = MemoryDreamProposalStatus.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: MemoryDreamProposalStatus) = encoder.encodeString(value.raw)
}

/** Target entity bucket for a memory organization proposal. */
@Serializable(with = MemoryDreamProposalEntityKindSerializer::class)
sealed interface MemoryDreamProposalEntityKind {
    val raw: String

    data object Chats : MemoryDreamProposalEntityKind { override val raw: String = "chats" }
    data object People : MemoryDreamProposalEntityKind { override val raw: String = "people" }
    data object Global : MemoryDreamProposalEntityKind { override val raw: String = "global" }

    /** A value this app does not know, kept as it came. */
    data class Unknown(override val raw: String) : MemoryDreamProposalEntityKind

    companion object {
        val ALL: List<MemoryDreamProposalEntityKind> = listOf(Chats, People, Global)

        fun of(raw: String): MemoryDreamProposalEntityKind = when (raw) {
            "chats" -> Chats
            "people" -> People
            "global" -> Global
            else -> Unknown(raw)
        }
    }
}

object MemoryDreamProposalEntityKindSerializer : KSerializer<MemoryDreamProposalEntityKind> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.MemoryDreamProposalEntityKind", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): MemoryDreamProposalEntityKind =
        MemoryDreamProposalEntityKind.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: MemoryDreamProposalEntityKind) = encoder.encodeString(value.raw)
}

/** Detected language partition for a proposal or regression case. */
@Serializable(with = MemoryDreamProposalLangSerializer::class)
sealed interface MemoryDreamProposalLang {
    val raw: String

    data object Zh : MemoryDreamProposalLang { override val raw: String = "zh" }
    data object En : MemoryDreamProposalLang { override val raw: String = "en" }

    /** A value this app does not know, kept as it came. */
    data class Unknown(override val raw: String) : MemoryDreamProposalLang

    companion object {
        val ALL: List<MemoryDreamProposalLang> = listOf(Zh, En)

        fun of(raw: String): MemoryDreamProposalLang = when (raw) {
            "zh" -> Zh
            "en" -> En
            else -> Unknown(raw)
        }
    }
}

object MemoryDreamProposalLangSerializer : KSerializer<MemoryDreamProposalLang> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.MemoryDreamProposalLang", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): MemoryDreamProposalLang = MemoryDreamProposalLang.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: MemoryDreamProposalLang) = encoder.encodeString(value.raw)
}

/** Normalized global action-boundary category used for deduplication. */
@Serializable(with = MemoryDreamBoundaryPatternSerializer::class)
sealed interface MemoryDreamBoundaryPattern {
    val raw: String

    data object UnpromptedCommitment : MemoryDreamBoundaryPattern { override val raw: String = "unprompted_commitment" }
    data object PiggybackedAsk : MemoryDreamBoundaryPattern { override val raw: String = "piggybacked_ask" }
    data object OversteppedAction : MemoryDreamBoundaryPattern { override val raw: String = "overstepped_action" }

    /** A value this app does not know, kept as it came. */
    data class Unknown(override val raw: String) : MemoryDreamBoundaryPattern

    companion object {
        val ALL: List<MemoryDreamBoundaryPattern> = listOf(UnpromptedCommitment, PiggybackedAsk, OversteppedAction)

        fun of(raw: String): MemoryDreamBoundaryPattern = when (raw) {
            "unprompted_commitment" -> UnpromptedCommitment
            "piggybacked_ask" -> PiggybackedAsk
            "overstepped_action" -> OversteppedAction
            else -> Unknown(raw)
        }
    }
}

object MemoryDreamBoundaryPatternSerializer : KSerializer<MemoryDreamBoundaryPattern> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.MemoryDreamBoundaryPattern", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): MemoryDreamBoundaryPattern =
        MemoryDreamBoundaryPattern.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: MemoryDreamBoundaryPattern) = encoder.encodeString(value.raw)
}

/** Entry point that originated the edited send recorded in the anonymized regression pool. */
@Serializable(with = MemoryDreamRegressionOriginKindSerializer::class)
sealed interface MemoryDreamRegressionOriginKind {
    val raw: String

    data object Main : MemoryDreamRegressionOriginKind { override val raw: String = "main" }
    data object Leader : MemoryDreamRegressionOriginKind { override val raw: String = "leader" }
    data object InboxAgent : MemoryDreamRegressionOriginKind { override val raw: String = "inbox_agent" }
    data object Desktop : MemoryDreamRegressionOriginKind { override val raw: String = "desktop" }
    data object Api : MemoryDreamRegressionOriginKind { override val raw: String = "api" }
    data object UnknownValue : MemoryDreamRegressionOriginKind { override val raw: String = "unknown" }

    /** A value this app does not know, kept as it came. */
    data class Unknown(override val raw: String) : MemoryDreamRegressionOriginKind

    companion object {
        val ALL: List<MemoryDreamRegressionOriginKind> = listOf(Main, Leader, InboxAgent, Desktop, Api, UnknownValue)

        fun of(raw: String): MemoryDreamRegressionOriginKind = when (raw) {
            "main" -> Main
            "leader" -> Leader
            "inbox_agent" -> InboxAgent
            "desktop" -> Desktop
            "api" -> Api
            "unknown" -> UnknownValue
            else -> Unknown(raw)
        }
    }
}

object MemoryDreamRegressionOriginKindSerializer : KSerializer<MemoryDreamRegressionOriginKind> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.MemoryDreamRegressionOriginKind", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): MemoryDreamRegressionOriginKind =
        MemoryDreamRegressionOriginKind.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: MemoryDreamRegressionOriginKind) = encoder.encodeString(value.raw)
}

/** Optional owner-selected edit reason recorded on a regression case. */
@Serializable(with = MemoryDreamRegressionEditReasonSerializer::class)
sealed interface MemoryDreamRegressionEditReason {
    val raw: String

    data object TooLong : MemoryDreamRegressionEditReason { override val raw: String = "too_long" }
    data object Tone : MemoryDreamRegressionEditReason { override val raw: String = "tone" }
    data object FactError : MemoryDreamRegressionEditReason { override val raw: String = "fact_error" }
    data object Overstepped : MemoryDreamRegressionEditReason { override val raw: String = "overstepped" }
    data object Other : MemoryDreamRegressionEditReason { override val raw: String = "other" }

    /** A value this app does not know, kept as it came. */
    data class Unknown(override val raw: String) : MemoryDreamRegressionEditReason

    companion object {
        val ALL: List<MemoryDreamRegressionEditReason> = listOf(TooLong, Tone, FactError, Overstepped, Other)

        fun of(raw: String): MemoryDreamRegressionEditReason = when (raw) {
            "too_long" -> TooLong
            "tone" -> Tone
            "fact_error" -> FactError
            "overstepped" -> Overstepped
            "other" -> Other
            else -> Unknown(raw)
        }
    }
}

object MemoryDreamRegressionEditReasonSerializer : KSerializer<MemoryDreamRegressionEditReason> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.MemoryDreamRegressionEditReason", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): MemoryDreamRegressionEditReason =
        MemoryDreamRegressionEditReason.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: MemoryDreamRegressionEditReason) = encoder.encodeString(value.raw)
}

/** Whether the latest preference change has verified original-message quotes. */
@Serializable(with = MemoryDreamPreferenceEvidenceStatusSerializer::class)
sealed interface MemoryDreamPreferenceEvidenceStatus {
    val raw: String

    data object Verified : MemoryDreamPreferenceEvidenceStatus { override val raw: String = "verified" }
    data object Unavailable : MemoryDreamPreferenceEvidenceStatus { override val raw: String = "unavailable" }

    /** A value this app does not know, kept as it came. */
    data class Unknown(override val raw: String) : MemoryDreamPreferenceEvidenceStatus

    companion object {
        val ALL: List<MemoryDreamPreferenceEvidenceStatus> = listOf(Verified, Unavailable)

        fun of(raw: String): MemoryDreamPreferenceEvidenceStatus = when (raw) {
            "verified" -> Verified
            "unavailable" -> Unavailable
            else -> Unknown(raw)
        }
    }
}

object MemoryDreamPreferenceEvidenceStatusSerializer : KSerializer<MemoryDreamPreferenceEvidenceStatus> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.MemoryDreamPreferenceEvidenceStatus", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): MemoryDreamPreferenceEvidenceStatus =
        MemoryDreamPreferenceEvidenceStatus.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: MemoryDreamPreferenceEvidenceStatus) = encoder.encodeString(value.raw)
}

/** Current approval readiness derived from the proposal's recorded replay report. */
@Serializable(with = MemoryDreamRegressionGateStatusSerializer::class)
sealed interface MemoryDreamRegressionGateStatus {
    val raw: String

    data object Missing : MemoryDreamRegressionGateStatus { override val raw: String = "missing" }
    data object Stale : MemoryDreamRegressionGateStatus { override val raw: String = "stale" }
    data object Unverified : MemoryDreamRegressionGateStatus { override val raw: String = "unverified" }
    data object Failed : MemoryDreamRegressionGateStatus { override val raw: String = "failed" }
    data object Ready : MemoryDreamRegressionGateStatus { override val raw: String = "ready" }

    /** A value this app does not know, kept as it came. */
    data class Unknown(override val raw: String) : MemoryDreamRegressionGateStatus

    companion object {
        val ALL: List<MemoryDreamRegressionGateStatus> = listOf(Missing, Stale, Unverified, Failed, Ready)

        fun of(raw: String): MemoryDreamRegressionGateStatus = when (raw) {
            "missing" -> Missing
            "stale" -> Stale
            "unverified" -> Unverified
            "failed" -> Failed
            "ready" -> Ready
            else -> Unknown(raw)
        }
    }
}

object MemoryDreamRegressionGateStatusSerializer : KSerializer<MemoryDreamRegressionGateStatus> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.MemoryDreamRegressionGateStatus", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): MemoryDreamRegressionGateStatus =
        MemoryDreamRegressionGateStatus.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: MemoryDreamRegressionGateStatus) = encoder.encodeString(value.raw)
}

/** One anonymized before-to-after example pair demonstrating a preferred edit. */
@Serializable
data class MemoryDreamFewShotPair(
    val before: String = "",
    val after: String = "",
)

/** Original-message evidence status for the most recent preference run while source evidence is enabled. */
@Serializable
data class MemoryDreamPreferenceEvidenceSummary(
    val status: MemoryDreamPreferenceEvidenceStatus = MemoryDreamPreferenceEvidenceStatus.Unknown(""),
    @SerialName("run_id") val runId: MemoryDreamOperationID? = null,
    @SerialName("source_message_count") val sourceMessageCount: Int = 0,
)

/** Body-free replay summary and current gate decision for one style proposal. */
@Serializable
data class MemoryDreamRegressionSummary(
    val status: MemoryDreamRegressionGateStatus = MemoryDreamRegressionGateStatus.Unknown(""),
    val pass: Int = 0,
    val fail: Int = 0,
    val unverified: Int = 0,
    val executable: Int = 0,
    @SerialName("hard_block") val hardBlock: Int = 0,
    @SerialName("required_executable") val requiredExecutable: Int = 0,
)

/** A human-confirmed proposal generated from classified owner edits. */
@Serializable
data class MemoryDreamProposal(
    val id: MemoryDreamProposalID = MemoryDreamProposalID(""),
    val scope: MemoryDreamProposalScope = MemoryDreamProposalScope.Unknown(""),
    val status: MemoryDreamProposalStatus = MemoryDreamProposalStatus.Unknown(""),
    @SerialName("entity_key") val entityKey: String = "",
    @SerialName("entity_label") val entityLabel: String = "",
    @SerialName("entity_kind") val entityKind: MemoryDreamProposalEntityKind = MemoryDreamProposalEntityKind.Unknown(""),
    val lang: MemoryDreamProposalLang = MemoryDreamProposalLang.Unknown(""),
    @SerialName("boundary_pattern") val boundaryPattern: MemoryDreamBoundaryPattern? = null,
    val before: String? = null,
    val after: String = "",
    val pairs: List<MemoryDreamFewShotPair> = emptyList(),
    val summary: String = "",
    val sources: List<MemoryDreamSource>? = null,
    @SerialName("sent_ids") val sentIds: List<Long>? = null,
    @SerialName("created_at") val createdAt: String = "",
    @SerialName("decided_at") val decidedAt: String? = null,
    @SerialName("applied_run_id") val appliedRunId: MemoryDreamOperationID? = null,
    /** Present only while the style regression gate is enabled and this is an entity style proposal. */
    val regression: MemoryDreamRegressionSummary? = null,
)

/** An anonymized fact or polarity correction stored for offline regression checks. */
@Serializable
data class MemoryDreamRegressionCase(
    val id: MemoryDreamRegressionID = MemoryDreamRegressionID(""),
    val lang: MemoryDreamProposalLang = MemoryDreamProposalLang.Unknown(""),
    @SerialName("origin_kind") val originKind: MemoryDreamRegressionOriginKind = MemoryDreamRegressionOriginKind.Unknown(""),
    @SerialName("edit_reason") val editReason: MemoryDreamRegressionEditReason? = null,
    @SerialName("hard_block_codes") val hardBlockCodes: List<String>? = null,
    @SerialName("before_masked") val beforeMasked: String = "",
    @SerialName("after_masked") val afterMasked: String = "",
    @SerialName("recorded_at") val recordedAt: String = "",
)

/** Owner-only response listing pending proposals and the anonymized fact-regression pool count. */
@Serializable
data class MemoryDreamProposalsResponse(
    val proposals: List<MemoryDreamProposal> = emptyList(),
    @SerialName("regression_count") val regressionCount: Int = 0,
    @SerialName("preference_evidence") val preferenceEvidence: MemoryDreamPreferenceEvidenceSummary? = null,
)

/** Response returned after approving or rejecting a memory organization proposal. */
@Serializable
data class MemoryDreamProposalDecisionResponse(
    val proposal: MemoryDreamProposal = MemoryDreamProposal(),
    @SerialName("applied_run") val appliedRun: MemoryDreamRun? = null,
)

/** Thrown when a proposal decision lost a race with another edit, replay gate or decision (409). */
class MemoryDreamProposalConflictException(
    val code: String? = null,
    message: String = "Memory suggestion changed",
) : Exception(message)

/** Thrown when the style replay gate refused the approval (422). */
class MemoryDreamProposalDeniedException(
    message: String = "Memory suggestion blocked by replay check",
) : Exception(message)

/** Thrown when this device may not decide memory suggestions (403). */
class MemoryDreamProposalForbiddenException(
    message: String = "Read-only access",
) : Exception(message)
