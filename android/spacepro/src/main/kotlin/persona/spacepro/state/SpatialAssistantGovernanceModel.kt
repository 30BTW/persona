package persona.spacepro.state

import kotlinx.coroutines.flow.update
import persona.core.contracts.AgentCommunicationScope
import persona.core.contracts.MessageAuthorization
import persona.core.contracts.OutboundApprovalStatus
import persona.core.contracts.OutboundMessagesState
import persona.core.contracts.OutboundMessagesUnsupportedException
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.StandingAuthorization
import persona.core.contracts.StandingAuthorizationList
import persona.core.contracts.api.AgentSkill
import persona.core.contracts.api.AlwaysGrant
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.AssistantSkills
import persona.core.contracts.api.ConversationCategories
import persona.core.contracts.api.ExtensionTrust
import persona.core.contracts.api.GovernanceUnsupportedException
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.TaskTrustKind
import persona.core.domain.ShareRedact
import persona.core.contracts.api.hubCodedFailure
import persona.core.hub.HubError
import persona.core.hub.HubFailure

enum class SpatialAssistantGovernanceTab {
    TrustGrants,
    OutboundAndExtensions,
    Skills,
}

enum class SpatialAssistantGovernanceNoticeKind {
    AlwaysGrantRevoked,
    AlwaysGrantRevokedRestartRequired,
    StandingRevoked,
    TaskTrustRevoked,
    OutboundApprovalPending,
    OutboundApprovalApproved,
    OutboundApprovalDeclined,
    OutboundApprovalExpired,
    OutboundUnchanged,
    ConversationCategoriesSaved,
    ExtensionTrustSaved,
}

enum class SpatialAssistantGovernanceErrorKind {
    Unsupported,
    Forbidden,
    Conflict,
    Refused,
    InvalidInput,
    NoActiveConversation,
    Offline,
    Failed,
}

enum class SpatialSkillsFilter {
    All,
    User,
    Plugin,
    Builtin,
}

enum class SpatialOutboundDisplayKind {
    Forbidden,
    ErrorRetry,
    UnverifiedRetry,
    Unsupported,
    Loaded,
}

enum class SpatialSkillSourceKind {
    User,
    Plugin,
    Builtin,
}

/**
 * Versioned extension trust row carrying the server's `revision` token (`extension_trust_routes.go`).
 */
data class SpatialExtensionTrustItem(
    val extension: String = "",
    val trust: String = ExtensionTrust.THIRD_PARTY,
    val categories: List<String> = emptyList(),
    val revision: String? = null,
) {
    val owner: Boolean get() = trust == ExtensionTrust.OWNER
}

/**
 * Full response from `GET /api/v1/assistant/extension-trust` including optimistic-concurrency
 * `default_revision` (for newly configured extensions) and `supports_grant_patch`.
 */
data class SpatialExtensionTrustSnapshot(
    val items: List<SpatialExtensionTrustItem> = emptyList(),
    val defaultRevision: String? = null,
    val supportsGrantPatch: Boolean = false,
    val managerId: String? = null,
)

/** Live installation fingerprint returned by non-kept `GET /api/v1/extensions/{id}/-/`. */
data class SpatialLiveExtensionIdentity(
    val id: String,
    val version: String? = null,
    val source: String? = null,
    val market: String? = null,
    val name: String? = null,
    val kind: String? = null,
    val description: String? = null,
    val attached: Boolean = false,
    val attachedVersion: String? = null,
    val origin: String? = null,
    val revision: String? = null,
    val publisher: String? = null,
    val homepage: String? = null,
    val permissionsSignature: List<String>? = null,
) {
    /**
     * R37-P1-1 / R40-P1-4: Compares stable installation identity fields from live `GET /api/v1/extensions/{id}/-/`
     * against the originally confirmed [SpatialExtensionInstallFingerprint], rejecting same-version replacements
     * (attach/detach, source/market swaps, name/kind/description changes, disappearing fields, OR any drift from the
     * prompt-time verified [SpatialExtensionInstallFingerprint.liveIdentity] including publisher/origin/homepage/revision/permissions!).
     */
    fun matchesInstallFingerprint(expected: SpatialExtensionInstallFingerprint): Boolean {
        val boundLive = expected.liveIdentity
        if (boundLive != null && this != boundLive) return false
        val liveVer = version?.trim()?.takeIf(String::isNotEmpty)
        val liveSrc = source?.trim()?.takeIf(String::isNotEmpty)
        val liveMkt = market?.trim()?.takeIf(String::isNotEmpty)
        val liveName = name?.trim().orEmpty()
        val liveKind = kind?.trim()?.takeIf(String::isNotEmpty)
        val liveDesc = description?.trim()?.takeIf(String::isNotEmpty)
        val liveAttachedSig = if (attached) {
            "attached:${attachedVersion?.trim().orEmpty()}"
        } else {
            null
        }
        if (expected.version != liveVer) return false
        if (expected.source != liveSrc) return false
        if (expected.market != liveMkt) return false
        if (expected.attached != liveAttachedSig) return false
        if (expected.kind != null && liveKind != expected.kind) return false
        if (expected.description != null && liveDesc != expected.description) return false
        if (expected.name.isNotEmpty() || liveName.isNotEmpty()) {
            if (expected.name != liveName) return false
        }
        return true
    }
}

/** Installation fingerprint derived from `HubExtension` + optional live identity to detect same-ID replacements during Owner confirmation (R36-P1-1 / R37-P1-1 / R40-P1-4). */
data class SpatialExtensionInstallFingerprint(
    val version: String? = null,
    val source: String? = null,
    val market: String? = null,
    val name: String = "",
    val kind: String? = null,
    val description: String? = null,
    val manager: String? = null,
    val attached: String? = null,
    val liveIdentity: SpatialLiveExtensionIdentity? = null,
) {
    companion object {
        fun from(ext: HubExtension): SpatialExtensionInstallFingerprint {
            val attachedSig = ext.attached?.let { obj ->
                val attachedVer = (obj["version"] as? kotlinx.serialization.json.JsonPrimitive)
                    ?.takeIf { it.isString }
                    ?.content
                    ?.trim()
                    .orEmpty()
                "attached:$attachedVer"
            }
            return SpatialExtensionInstallFingerprint(
                version = ext.version?.trim()?.takeIf(String::isNotEmpty),
                source = ext.source?.trim()?.takeIf(String::isNotEmpty),
                market = ext.market?.trim()?.takeIf(String::isNotEmpty),
                name = ext.name.trim(),
                kind = ext.kind.trim().takeIf(String::isNotEmpty),
                description = ext.description?.trim()?.takeIf(String::isNotEmpty),
                manager = SpatialAssistantGovernanceModel.normalizeManager(ext.manager),
                attached = attachedSig,
            )
        }
    }
}

/**
 * Immutable Owner-promotion confirmation target bound to the exact owner, installation fingerprint,
 * prompt-time live package identity (`GET /api/v1/extensions/{id}/-/`), configured/unconfigured state,
 * and trust revision observed on the initial tap (R36-P1-1 / R40-P1-4).
 */
data class SpatialOwnerConfirmationTarget(
    val extensionId: String,
    val owner: String?,
    val configured: Boolean,
    val trustRevision: String?,
    val installFingerprint: SpatialExtensionInstallFingerprint? = null,
    val confirmedLiveIdentity: SpatialLiveExtensionIdentity? = null,
)

/** HTTP 409 `extension_trust_moved` carrying the latest authoritative server row when available. */
class SpatialExtensionTrustMovedException(
    val current: SpatialExtensionTrustItem?,
    detail: String? = null,
) : Exception(detail ?: "extension_trust_moved")

data class SpatialSkillInspectFile(
    val path: String = "",
    val sizeBytes: Long = 0L,
)

/**
 * Read-only response from `GET /api/v1/assistant/capabilities/inspect?kind=skill&name=...`.
 */
data class SpatialSkillInspection(
    val name: String = "",
    val source: String? = null,
    val machineId: String? = null,
    val status: String = "ready",
    val statusText: String? = null,
    val totalBytes: Long = 0L,
    val files: List<SpatialSkillInspectFile> = emptyList(),
    val activeFile: String = "SKILL.md",
    val content: String = "",
    val contentBytes: Long = 0L,
    val truncated: Boolean = false,
)

/** Live status of the hub's default manager from non-kept `GET /api/v1/managers` (R32-P1-2 / R38-P2-12). */
internal data class SpatialDefaultManagerStatus(
    val id: String?,
    val online: Boolean = true,
    val segmentsByManager: Map<String, Boolean> = emptyMap(),
)

/** Internal control-flow exception raised when final pre-enqueue atomic validation rejects dispatch (R32-P1-1). */
internal class SpatialDispatchAbortedException : Exception("mutation dispatch aborted before enqueue")

/**
 * SpacePro wire client for Wave 44 endpoints requiring fields not yet exposed on `AssistantManagement`:
 * - Versioned `GET`/`PUT`/`PATCH /api/v1/assistant/extension-trust` (always default manager)
 * - `GET /api/v1/assistant/capabilities/inspect?kind=skill` (manager-scoped)
 */
internal interface SpatialGovernanceWireClient {
    suspend fun defaultManagerId(): String? = null

    suspend fun defaultManagerStatus(): SpatialDefaultManagerStatus =
        SpatialDefaultManagerStatus(id = defaultManagerId(), online = true)

    suspend fun alwaysGrants(manager: String?, sessionId: String): List<AlwaysGrant>

    suspend fun taskTrust(manager: String?): List<TaskTrustKind>

    suspend fun outboundMessages(manager: String?): OutboundMessagesState

    suspend fun setAgentCommunication(manager: String?, enabled: Boolean): persona.core.contracts.OutboundApprovalResult

    suspend fun setAgentCommunicationAtomic(
        manager: String?,
        enabled: Boolean,
        beforeEnqueueLocked: () -> Boolean,
    ): persona.core.contracts.OutboundApprovalResult {
        if (!beforeEnqueueLocked()) throw SpatialDispatchAbortedException()
        return setAgentCommunication(manager, enabled)
    }

    suspend fun extensionTrustSnapshot(): SpatialExtensionTrustSnapshot?

    suspend fun extensionTrustSnapshotFor(pinnedManagerId: String?): SpatialExtensionTrustSnapshot? =
        extensionTrustSnapshot()

    /**
     * R34-P1-2: Verifies current installation membership via non-kept `GET /api/v1/extensions/{id}/-/` pinned to
     * [manager] before privilege-expanding extension-trust writes so a remotely uninstalled extension cannot be granted.
     */
    suspend fun isExtensionInstalledLive(manager: String?, extensionId: String): Boolean = true

    /**
     * R35-P1-1: Returns the live installed package identity from non-kept `GET /api/v1/extensions/{id}/-/`,
     * or `null` when the extension is not installed (HTTP 404).
     */
    suspend fun liveExtensionIdentity(manager: String?, extensionId: String): SpatialLiveExtensionIdentity? =
        if (isExtensionInstalledLive(manager, extensionId)) SpatialLiveExtensionIdentity(id = extensionId) else null

    suspend fun replaceExtensionTrust(
        manager: String?,
        extensionId: String,
        trust: String,
        categories: List<String>,
        expectedRevision: String?,
    ): SpatialExtensionTrustItem

    suspend fun replaceExtensionTrustAtomic(
        manager: String?,
        extensionId: String,
        trust: String,
        categories: List<String>,
        expectedRevision: String?,
        beforeEnqueueLocked: () -> Boolean,
    ): SpatialExtensionTrustItem {
        if (!beforeEnqueueLocked()) throw SpatialDispatchAbortedException()
        return replaceExtensionTrust(manager, extensionId, trust, categories, expectedRevision)
    }

    suspend fun patchExtensionGrant(
        manager: String?,
        extensionId: String,
        category: String,
        grant: Boolean,
    ): SpatialExtensionTrustItem

    suspend fun patchExtensionGrantAtomic(
        manager: String?,
        extensionId: String,
        category: String,
        grant: Boolean,
        beforeEnqueueLocked: () -> Boolean,
    ): SpatialExtensionTrustItem {
        if (!beforeEnqueueLocked()) throw SpatialDispatchAbortedException()
        return patchExtensionGrant(manager, extensionId, category, grant)
    }

    suspend fun skills(manager: String?): AssistantSkills

    /**
     * Live validated standing authorizations read (`GET /api/v1/assistant/standing-authorizations`).
     * Returns null when the adapter does not override the default `AssistantManagement` path.
     */
    suspend fun standingAuthorizations(manager: String?): StandingAuthorizationList? = null

    suspend fun inspectSkill(
        manager: String?,
        machineId: String?,
        skillName: String,
        file: String,
    ): SpatialSkillInspection
}

/** Originating scope snapshot carried by UI callbacks so delayed taps across manager/default changes fail safely. */
data class SpatialGovernanceScopeToken(
    val manager: String?,
    val pinnedManager: String?,
    val sessionKey: SessionKey?,
)

/**
 * Wave 44 state slice hosted under Settings › Connection:
 * - Trust Grants: active conversation Always-Allow grants, Standing Authorizations, Task-Start Trust kinds
 * - Outbound Messages, Conversation Sensitive Categories, and Versioned Extension Trust (`forManager(null)`)
 * - Assistant Machine Skills catalog with search, source filtering (User / Plugin / Built-in), and SKILL.md inspection
 */
data class SpatialAssistantGovernanceState(
    val hubGeneration: Long = 0L,
    val loadedManager: String? = null,
    val loadedPinnedManager: String? = null,
    val loadedPinnedManagerEpoch: Long = 0L,
    val loadedSessionKey: SessionKey? = null,
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val busy: Boolean = false,
    // Always-allow grants for active assistant conversation
    val alwaysGrants: List<AlwaysGrant> = emptyList(),
    val alwaysGrantsSupported: Boolean = true,
    val alwaysGrantsForbidden: Boolean = false,
    val alwaysGrantsError: SpatialAssistantGovernanceErrorKind? = null,
    val alwaysGrantRestartRequired: Boolean = false,
    val alwaysGrantResetUnverified: Boolean = false,
    val alwaysGrantResetBannerHash: String? = null,
    val alwaysGrantResetRetryHash: String? = null,
    val unverifiedAlwaysGrantHashes: Set<String> = emptySet(),
    val conversationScopeContradicted: Boolean = false,
    // Standing authorizations
    val standingList: StandingAuthorizationList = StandingAuthorizationList(),
    val standingSupported: Boolean = true,
    val standingForbidden: Boolean = false,
    val standingError: SpatialAssistantGovernanceErrorKind? = null,
    val unverifiedStandingIds: Set<String> = emptySet(),
    // Task-start trust kinds
    val taskTrust: List<TaskTrustKind> = emptyList(),
    val taskTrustSupported: Boolean = true,
    val taskTrustForbidden: Boolean = false,
    val taskTrustError: SpatialAssistantGovernanceErrorKind? = null,
    val unverifiedTaskTrustKeys: Set<String> = emptySet(),
    // Outbound message settings + pending approval card tracking
    val outbound: OutboundMessagesState? = null,
    val outboundSupported: Boolean = true,
    val outboundForbidden: Boolean = false,
    val outboundError: SpatialAssistantGovernanceErrorKind? = null,
    val outboundApprovalStatus: OutboundApprovalStatus? = null,
    val outboundPolling: Boolean = false,
    val outboundStateUnverified: Boolean = false,
    // Conversation sensitive-information categories
    val conversationCategories: ConversationCategories? = null,
    val conversationCategoriesSupported: Boolean = true,
    val conversationCategoriesForbidden: Boolean = false,
    val conversationCategoriesError: SpatialAssistantGovernanceErrorKind? = null,
    // Extension trust (scoped to concrete default manager discovered from GET /api/v1/managers)
    val extensionTrustManagerId: String? = null,
    val extensionTrustOwnerEpoch: Long = 0L,
    val extensionTrusts: List<SpatialExtensionTrustItem> = emptyList(),
    val extensionTrustDefaultRevision: String? = null,
    val extensionTrustSupportsGrantPatch: Boolean = false,
    val extensionTrustSupported: Boolean = true,
    val extensionTrustForbidden: Boolean = false,
    val extensionTrustSnapshotIncomplete: Boolean = false,
    val extensionTrustOwnerChecked: Boolean = false,
    val extensionTrustCheckedDefaultManagerId: String? = null,
    val extensionTrustCheckedOwnerEpoch: Long = 0L,
    val extensionTrustError: SpatialAssistantGovernanceErrorKind? = null,
    val locallyUninstalledExtensionIds: Set<String> = emptySet(),
    val pendingOwnerConfirmation: SpatialOwnerConfirmationTarget? = null,
    val ownerConfirmationLoading: Boolean = false,
    // Assistant machine skills catalog & detail inspection
    val skills: AssistantSkills? = null,
    val skillsSupported: Boolean = true,
    val skillsForbidden: Boolean = false,
    val skillsUnavailableReason: String? = null,
    val skillsError: SpatialAssistantGovernanceErrorKind? = null,
    val skillsFilter: SpatialSkillsFilter = SpatialSkillsFilter.All,
    val skillsQuery: String = "",
    val selectedSkillName: String? = null,
    val selectedSkillSource: String? = null,
    val selectedSkillFile: String = SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY,
    val skillInspection: SpatialSkillInspection? = null,
    val skillInspectionLocallyTruncated: Boolean = false,
    val skillInspectionLoading: Boolean = false,
    val skillInspectionError: SpatialAssistantGovernanceErrorKind? = null,
    val skillInspectionErrorDetail: String? = null,
    // Feedback
    val feedbackKind: SpatialAssistantGovernanceNoticeKind? = null,
    val feedbackErrorKind: SpatialAssistantGovernanceErrorKind? = null,
    val feedbackDetail: String? = null,
    val feedbackNonce: Long = 0L,
)

/**
 * Generation-scoped, globally monotonic default-manager discovery record shared between
 * [SpatialAssistantGovernanceCoordinator] and [SpatialAssistantModelsCoordinator] under `hubStorageLock` (P1-2).
 */
internal class SpatialDefaultManagerDiscovery(
    private val state: kotlinx.coroutines.flow.MutableStateFlow<SpatialUiState>? = null,
) {
    private var hubGen: Long = -1L
    private var seq: Long = 0L
    private var lastRecordedSeq: Long = 0L
    private var ownerEstablishedSeq: Long = 0L
    private var invalidatedAtSeq: Long = 0L
    // R49-P1-1: Monotonic sequence of the latest ownership invalidation, 403 denial, or owner change in `hubGen`;
    // concurrent same-epoch probes (`discoverySeq > lastBarrierSeq`) agree cleanly, while pre-invalidation probes fail!
    private var lastBarrierSeq: Long = 0L
    private var observed: Boolean = false
    private var managerId: String? = null
    // R42-P2-1: Separate positive multi-manager/concrete-manager capability from temporary discovery invalidation
    // (or legacy 404 null observations) so first-hello invalidation NEVER breaks legacy single-manager Market fallback!
    private var observedConcreteManagerHubGen: Long = -1L
    // R35-P2-4: Shared monotonic live-observation clock coordinating Parity and Governance manager-online probes!
    private var liveObsHubGen: Long = -1L
    private var liveObsSeq: Long = 0L
    private var lastConfirmedLiveObsSeq: Long = 0L
    // R59-P2-2: Shared owner-scoped positive extension presence observations across Extensions and Market coordinators
    // so user-initiated detail loads supersede older ambiguous-member absence probes!
    private var extObsHubGen: Long = -1L
    private val latestPositiveExtObsSeq = HashMap<Pair<String?, String>, Long>()
    // R59-P2-1: Synchronous under-lock observers notified when a non-uninstall install/upgrade completes on an owner
    // so open pack disable/dependent cascade consent invalidates immediately even without an intervening reload!
    private val nonUninstallExtensionMutationObservers = java.util.concurrent.CopyOnWriteArrayList<(Long, String?, String) -> Unit>()
    // R60-P1-1 / R61-P1-1: Synchronous under-lock observers notified whenever a fresh extension detail publishes
    // canonical identity & declared pack members `(hubGen, owner, requestedId, canonicalId, declaredPackMemberIds)`
    // so open destructive pack-uninstall prompts invalidate immediately on canonical rename OR pack declaration drift!
    private val extensionDetailPackDeclarationObservers = java.util.concurrent.CopyOnWriteArrayList<(Long, String?, String, String, Set<String>) -> Unit>()
    // R60-P2-10: Shared bounded non-uninstall completion timestamps across Market and Governance so older delayed WS
    // uninstalls cannot independently trigger Governance tombstones or parity/trust eviction!
    private var extOrderHubGen: Long = -1L
    private val latestNonUninstallTimestampByExt = LinkedHashMap<Pair<String?, String>, java.time.Instant>()
    // R38-P2-12: Per-manager live `assistant_segments` capability from `GET /api/v1/managers` (`managers.go:122`),
    // updated monotonically so default-manager handovers without WS reconnect reflect the new manager's capability!
    private var segmentsHubGen: Long = -1L
    private var lastSegmentsSeq: Long = 0L
    private val segmentsSupportByManager = HashMap<String, Boolean>()
    // R44-P1-2: Synchronous under-lock observers notified immediately when ANY coordinator observes a concrete
    // manager (e.g. Parity / Governance / Models), so in-flight legacy Market/Extensions writes cancel atomically!
    private val concreteManagerObservers = java.util.concurrent.CopyOnWriteArrayList<(Long, String) -> Unit>()
    // R50-P2-10: Synchronous under-lock observers notified whenever default-manager ownership becomes observed
    // (concrete OR legacy-null) so deferred post-invalidation clear-guard rechecks fire even after long disconnects!
    private val ownershipObservedObservers = java.util.concurrent.CopyOnWriteArrayList<(Long, String?) -> Unit>()

    fun addConcreteManagerObserver(observer: (Long, String) -> Unit) {
        concreteManagerObservers.add(observer)
    }

    fun addOwnershipObservedObserver(observer: (Long, String?) -> Unit) {
        ownershipObservedObservers.add(observer)
    }

    fun addNonUninstallExtensionMutationObserver(observer: (Long, String?, String) -> Unit) {
        nonUninstallExtensionMutationObservers.add(observer)
    }

    fun addExtensionDetailPackDeclarationObserver(observer: (Long, String?, String, String, Set<String>) -> Unit) {
        extensionDetailPackDeclarationObservers.add(observer)
    }

    fun notifyExtensionDetailPackDeclarationLocked(
        currentHubGen: Long,
        owner: String?,
        requestedExtensionId: String,
        canonicalExtensionId: String,
        declaredPackMemberIds: Set<String>,
    ) {
        val cleanReq = requestedExtensionId.trim()
        val cleanCanon = canonicalExtensionId.trim().ifBlank { cleanReq }
        if (cleanReq.isEmpty() && cleanCanon.isEmpty()) return
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        for (observer in extensionDetailPackDeclarationObservers) {
            observer(currentHubGen, normOwner, cleanReq.ifBlank { cleanCanon }, cleanCanon, declaredPackMemberIds)
        }
    }

    fun recordNonUninstallTimestampLocked(
        currentHubGen: Long,
        owner: String?,
        extensionId: String,
        timestamp: java.time.Instant,
    ) {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return
        if (extOrderHubGen != currentHubGen) {
            extOrderHubGen = currentHubGen
            latestNonUninstallTimestampByExt.clear()
        }
        val key = SpatialAssistantGovernanceModel.normalizeManager(owner) to cleanId
        val prev = latestNonUninstallTimestampByExt[key]
        if (prev == null || timestamp.isAfter(prev)) {
            latestNonUninstallTimestampByExt.remove(key)
            latestNonUninstallTimestampByExt[key] = timestamp
            while (latestNonUninstallTimestampByExt.size > 128) {
                val oldest = latestNonUninstallTimestampByExt.keys.firstOrNull() ?: break
                latestNonUninstallTimestampByExt.remove(oldest)
            }
        }
    }

    fun isUninstallTimestampSupersededLocked(
        currentHubGen: Long,
        owner: String?,
        extensionId: String,
        opTimestamp: java.time.Instant?,
        exactOwnerOnly: Boolean = false,
    ): Boolean {
        if (opTimestamp == null || extOrderHubGen != currentHubGen) return false
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return false
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val exact = latestNonUninstallTimestampByExt[normOwner to cleanId]
        if (exact != null && opTimestamp.isBefore(exact)) return true
        // R62-P2-6: Omitted manager (`null`) only aliases the built-in `"assistant"` manager — NEVER wildcard-match
        // arbitrary concrete managers (e.g. `mgr-a`) even on cold start before manager discovery or stamped parity rows!
        if (!exactOwnerOnly) {
            val aliasOwner = when (normOwner) {
                null -> persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER
                persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER -> null
                else -> return false
            }
            val aliasTs = latestNonUninstallTimestampByExt[aliasOwner to cleanId]
            if (aliasTs != null && opTimestamp.isBefore(aliasTs)) return true
        }
        return false
    }

    fun recordNonUninstallExtensionMutationLocked(
        currentHubGen: Long,
        owner: String?,
        extensionId: String,
    ) {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        for (observer in nonUninstallExtensionMutationObservers) {
            observer(currentHubGen, normOwner, cleanId)
        }
    }

    fun recordPositiveExtensionObservationLocked(
        currentHubGen: Long,
        owner: String?,
        extensionId: String,
        obsSeq: Long,
    ) {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty() || obsSeq <= 0L) return
        if (extObsHubGen != currentHubGen) {
            extObsHubGen = currentHubGen
            latestPositiveExtObsSeq.clear()
        }
        if (liveObsHubGen != currentHubGen) {
            liveObsHubGen = currentHubGen
            liveObsSeq = obsSeq
            lastConfirmedLiveObsSeq = 0L
        } else if (obsSeq > liveObsSeq) {
            liveObsSeq = obsSeq
        }
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val exactKey = normOwner to cleanId
        latestPositiveExtObsSeq[exactKey] = maxOf(latestPositiveExtObsSeq[exactKey] ?: 0L, obsSeq)
        if (normOwner == null) {
            latestPositiveExtObsSeq[null to cleanId] = maxOf(latestPositiveExtObsSeq[null to cleanId] ?: 0L, obsSeq)
        }
    }

    fun hasNewerPositiveExtensionObservationLocked(
        currentHubGen: Long,
        owner: String?,
        extensionId: String,
        sinceObsSeq: Long,
        allowOwnerlessForOwner: Boolean = false,
    ): Boolean {
        if (extObsHubGen != currentHubGen) return false
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return false
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val exact = latestPositiveExtObsSeq[normOwner to cleanId] ?: 0L
        if (exact > sinceObsSeq) return true
        if (normOwner == null || allowOwnerlessForOwner) {
            val ownerless = latestPositiveExtObsSeq[null to cleanId] ?: 0L
            if (ownerless > sinceObsSeq) return true
        }
        if (normOwner == null) {
            return latestPositiveExtObsSeq.any { (k, seq) -> k.second == cleanId && seq > sinceObsSeq }
        }
        return false
    }

    private fun notifyConcreteManagerObservedLocked(currentHubGen: Long, managerId: String) {
        for (observer in concreteManagerObservers) {
            observer(currentHubGen, managerId)
        }
    }

    private fun notifyOwnershipObservedLocked(currentHubGen: Long, managerId: String?) {
        for (observer in ownershipObservedObservers) {
            observer(currentHubGen, managerId)
        }
    }

    fun recordManagerSegmentsLocked(
        currentHubGen: Long,
        discoverySeq: Long,
        segmentsByManager: Map<String, Boolean>,
    ) {
        if (segmentsByManager.isEmpty()) return
        if (hubGen == currentHubGen && invalidatedAtSeq > 0L && discoverySeq < invalidatedAtSeq) return
        val firstManager = segmentsByManager.keys.first()
        observedConcreteManagerHubGen = currentHubGen
        if (segmentsHubGen != currentHubGen) {
            segmentsHubGen = currentHubGen
            lastSegmentsSeq = discoverySeq
            segmentsSupportByManager.clear()
            segmentsSupportByManager.putAll(segmentsByManager)
            notifyConcreteManagerObservedLocked(currentHubGen, firstManager)
            return
        }
        if (discoverySeq < lastSegmentsSeq) {
            notifyConcreteManagerObservedLocked(currentHubGen, firstManager)
            return
        }
        lastSegmentsSeq = discoverySeq
        segmentsSupportByManager.clear()
        segmentsSupportByManager.putAll(segmentsByManager)
        notifyConcreteManagerObservedLocked(currentHubGen, firstManager)
    }

    fun managerSegmentsSupportLocked(currentHubGen: Long, managerId: String?): Boolean? {
        if (segmentsHubGen != currentHubGen || managerId.isNullOrBlank()) return null
        return segmentsSupportByManager[managerId]
    }

    fun nextLiveObservationSeqLocked(currentHubGen: Long): Long {
        if (liveObsHubGen != currentHubGen) {
            liveObsHubGen = currentHubGen
            liveObsSeq = 0L
            lastConfirmedLiveObsSeq = 0L
        }
        liveObsSeq++
        return liveObsSeq
    }

    fun recordLiveManagersConfirmedLocked(currentHubGen: Long, obsSeq: Long) {
        if (obsSeq <= 0L) return
        if (liveObsHubGen != currentHubGen) {
            liveObsHubGen = currentHubGen
            liveObsSeq = obsSeq
            lastConfirmedLiveObsSeq = obsSeq
            return
        }
        if (obsSeq > liveObsSeq) liveObsSeq = obsSeq
        if (obsSeq > lastConfirmedLiveObsSeq) lastConfirmedLiveObsSeq = obsSeq
    }

    fun hasNewerLiveManagersConfirmationLocked(currentHubGen: Long, obsSeq: Long): Boolean =
        obsSeq > 0L && liveObsHubGen == currentHubGen && lastConfirmedLiveObsSeq > obsSeq

    fun clearLocked() {
        hubGen = -1L
        seq++
        lastRecordedSeq = seq
        ownerEstablishedSeq = seq
        invalidatedAtSeq = 0L
        lastBarrierSeq = 0L
        observed = false
        managerId = null
        observedConcreteManagerHubGen = -1L
        liveObsHubGen = -1L
        extObsHubGen = -1L
        latestPositiveExtObsSeq.clear()
        extOrderHubGen = -1L
        latestNonUninstallTimestampByExt.clear()
        liveObsSeq = 0L
        lastConfirmedLiveObsSeq = 0L
        segmentsHubGen = -1L
        lastSegmentsSeq = 0L
        segmentsSupportByManager.clear()
        // P2-5: Use atomic state.update so concurrent UI writers outside hubStorageLock are never clobbered!
        state?.update { cur ->
            if (cur.observedDefaultManagerGen != -1L ||
                cur.observedDefaultManagerId != null ||
                cur.observedDefaultManagerEpoch != 0L
            ) {
                cur.copy(
                    observedDefaultManagerGen = -1L,
                    observedDefaultManagerId = null,
                    observedDefaultManagerEpoch = 0L,
                )
            } else {
                cur
            }
        }
    }

    fun nextSeqLocked(): Long {
        seq++
        return seq
    }

    /**
     * R21-P1-7: Marks default-manager ownership unresolved (e.g. on `ManagersEvent`, reconnect, or reopening
     * governance), rejecting any older in-flight discovery (`discoverySeq < invalidatedAtSeq`) and blocking
     * default-manager / extension-trust writes until a fresh `GET /api/v1/managers` completes.
     */
    fun invalidateOwnershipLocked(currentHubGen: Long) {
        if (hubGen != currentHubGen) {
            hubGen = currentHubGen
            managerId = null
        }
        seq++
        invalidatedAtSeq = seq
        lastBarrierSeq = seq
        lastRecordedSeq = seq
        ownerEstablishedSeq = seq
        observed = false
        segmentsHubGen = currentHubGen
        lastSegmentsSeq = maxOf(lastSegmentsSeq, seq)
        segmentsSupportByManager.clear()
        publishLocked(currentHubGen, null, ownerEstablishedSeq)
    }

    fun isOwnershipInvalidatedLocked(currentHubGen: Long): Boolean =
        hubGen == currentHubGen && !observed && invalidatedAtSeq > 0L

    fun invalidatedAtSeqLocked(currentHubGen: Long): Long =
        if (hubGen == currentHubGen) invalidatedAtSeq else 0L

    /**
     * R23-P1-2: Commits an authoritative `/managers` 403 denial immediately at [discoverySeq] so cancelling sibling
     * refresh requests never leaves stale trust writable, without marking [discoverySeq] itself as superseded or
     * churning `observedDefaultManagerEpoch` on repeated denials.
     */
    fun markDiscoveryForbiddenLocked(currentHubGen: Long, discoverySeq: Long): Boolean {
        if (hubGen == currentHubGen && discoverySeq < lastRecordedSeq) return false
        val stateChanged = hubGen != currentHubGen || observed || managerId != null
        hubGen = currentHubGen
        lastRecordedSeq = discoverySeq
        if (stateChanged) {
            ownerEstablishedSeq = discoverySeq
        }
        invalidatedAtSeq = discoverySeq
        lastBarrierSeq = discoverySeq
        observed = false
        managerId = null
        observedConcreteManagerHubGen = -1L
        segmentsHubGen = currentHubGen
        lastSegmentsSeq = maxOf(lastSegmentsSeq, discoverySeq)
        segmentsSupportByManager.clear()
        if (stateChanged) {
            publishLocked(currentHubGen, null, ownerEstablishedSeq)
        }
        return true
    }

    fun hasObservedConcreteManagerLocked(currentHubGen: Long): Boolean =
        observedConcreteManagerHubGen == currentHubGen

    /** Returns true when accepted (monotonic [discoverySeq] for [currentHubGen]); false when superseded. */
    fun recordLocked(currentHubGen: Long, discoverySeq: Long, discoveredManagerId: String?): Boolean {
        val normDiscovered = SpatialAssistantGovernanceModel.normalizeManager(discoveredManagerId)
        if (normDiscovered != null) {
            observedConcreteManagerHubGen = currentHubGen
        }
        if (hubGen != currentHubGen) {
            hubGen = currentHubGen
            lastRecordedSeq = discoverySeq
            ownerEstablishedSeq = discoverySeq
            invalidatedAtSeq = 0L
            lastBarrierSeq = 0L
            observed = true
            managerId = discoveredManagerId
            publishLocked(currentHubGen, discoveredManagerId, ownerEstablishedSeq)
            if (normDiscovered != null) {
                notifyConcreteManagerObservedLocked(currentHubGen, normDiscovered)
            }
            notifyOwnershipObservedLocked(currentHubGen, normDiscovered)
            return true
        }
        if (discoverySeq < lastRecordedSeq) {
            if (normDiscovered != null) {
                notifyConcreteManagerObservedLocked(currentHubGen, normDiscovered)
            }
            return false
        }
        if (!observed || managerId != discoveredManagerId) {
            if (observed && managerId != discoveredManagerId) {
                lastBarrierSeq = maxOf(lastBarrierSeq, discoverySeq)
            }
            ownerEstablishedSeq = discoverySeq
        }
        lastRecordedSeq = discoverySeq
        invalidatedAtSeq = 0L
        observed = true
        managerId = discoveredManagerId
        publishLocked(currentHubGen, discoveredManagerId, ownerEstablishedSeq)
        if (normDiscovered != null) {
            notifyConcreteManagerObservedLocked(currentHubGen, normDiscovered)
        }
        notifyOwnershipObservedLocked(currentHubGen, normDiscovered)
        return true
    }

    /**
     * R49-P1-1: Records [discoveredManagerId] at [discoverySeq], OR confirms a concurrent same-epoch observation
     * (`discoverySeq > lastBarrierSeq` with identical owner and zero intervening invalidation/concrete upgrade).
     * Rejects any probe started before an ownership invalidation, 403 denial, or manager change!
     */
    fun recordOrConfirmSameEpochLocked(
        currentHubGen: Long,
        discoverySeq: Long,
        discoveredManagerId: String?,
    ): Boolean {
        if (recordLocked(currentHubGen, discoverySeq, discoveredManagerId)) return true
        val normDiscovered = SpatialAssistantGovernanceModel.normalizeManager(discoveredManagerId)
        return hubGen == currentHubGen &&
            !isOwnershipInvalidatedLocked(currentHubGen) &&
            observed &&
            managerId == discoveredManagerId &&
            discoverySeq > lastBarrierSeq &&
            (normDiscovered != null || !hasObservedConcreteManagerLocked(currentHubGen))
    }

    /**
     * Returns true when [discoveredManagerId] matches the current observed default manager AND
     * [discoverySeq] is at or after the sequence that established this owner (blocking stale pre-B A
     * snapshots after an A -> B -> A transition while allowing same-owner concurrent observations).
     */
    fun matchesCurrentOwnerEpochLocked(
        currentHubGen: Long,
        discoverySeq: Long,
        discoveredManagerId: String?,
    ): Boolean =
        if (isOwnershipInvalidatedLocked(currentHubGen)) {
            false
        } else if (!hasObservedLocked(currentHubGen)) {
            true
        } else {
            managerId == discoveredManagerId && discoverySeq >= ownerEstablishedSeq
        }

    fun ownerEstablishedSeqLocked(currentHubGen: Long): Long =
        if (hasObservedLocked(currentHubGen)) ownerEstablishedSeq else 0L

    private fun publishLocked(currentHubGen: Long, discoveredManagerId: String?, ownerEpoch: Long) {
        state?.update { cur ->
            if (cur.observedDefaultManagerGen != currentHubGen ||
                cur.observedDefaultManagerId != discoveredManagerId ||
                cur.observedDefaultManagerEpoch != ownerEpoch
            ) {
                cur.copy(
                    observedDefaultManagerGen = currentHubGen,
                    observedDefaultManagerId = discoveredManagerId,
                    observedDefaultManagerEpoch = ownerEpoch,
                )
            } else {
                cur
            }
        }
    }

    fun hasObservedLocked(currentHubGen: Long): Boolean =
        observed && hubGen == currentHubGen

    fun observedManagerLocked(currentHubGen: Long): String? =
        if (observed && hubGen == currentHubGen) managerId else null
}

/**
 * Pure Kotlin validation, server-aligned category normalization, sanitization, error classification,
 * and resource-backed Demo seeding for Wave 44.
 */
object SpatialAssistantGovernanceModel {
    const val UNSPECIFIED_TRUST_OWNER: String = "\u0000"
    const val DEFAULT_EXTENSION_TRUST_REVISION: String = "unset"

    /**
     * R61-P2-8 / R75-P2-3: Canonical operation ordering timestamp normalization shared across Market and Governance.
     * Uninstall ordering checks `startedAt -> fallbackStartedAt -> endedAt -> updatedAt`;
     * non-uninstall completion watermarks check `endedAt -> updatedAt -> startedAt -> fallbackStartedAt`.
     */
    fun parseOperationOrderInstant(
        operation: persona.core.contracts.api.ExtensionOperation,
        fallbackStartedAt: String? = null,
        preferCompletionTime: Boolean = false,
    ): java.time.Instant? {
        val candidates = if (preferCompletionTime) {
            listOf(operation.endedAt, operation.updatedAt, operation.startedAt, fallbackStartedAt)
        } else {
            listOf(operation.startedAt, fallbackStartedAt, operation.endedAt, operation.updatedAt)
        }
        return candidates.firstNotNullOfOrNull { raw ->
            val clean = raw?.trim().orEmpty()
            if (clean.isEmpty()) null else runCatching { java.time.Instant.parse(clean) }.getOrNull()
        }
    }

    /**
     * Returns true when a server-returned extension trust row represents an absent/unconfigured baseline
     * (`server/internal/db/extension_trust.go`: `DefaultExtensionTrustRevision = "unset"`).
     */
    fun isUnsetExtensionTrustRow(
        item: SpatialExtensionTrustItem,
        defaultRevision: String?,
    ): Boolean {
        val rev = item.revision?.trim().orEmpty()
        if (rev.isEmpty()) return false
        return rev == DEFAULT_EXTENSION_TRUST_REVISION ||
            (!defaultRevision.isNullOrBlank() && rev == defaultRevision.trim())
    }

    /**
     * Normalizes skill source labels across catalog (`"plugin"`) and capability-inspection (`"extension"`)
     * wire vocabularies (`server/internal/assistantskills/inspect.go:21-29`).
     */
    fun normalizeSkillSource(raw: String?): String? {
        val clean = raw?.trim()?.lowercase()?.takeIf(String::isNotEmpty) ?: return null
        return when (clean) {
            "plugin", "extension" -> "plugin"
            "builtin", "built-in" -> "builtin"
            "user" -> "user"
            else -> clean
        }
    }
    const val UNSPECIFIED_MACHINE_ID: String = "\u0000__UNSPECIFIED_MACHINE__"
    const val MAX_EXTENSION_ID_BYTES: Int = 200
    const val SKILL_INSPECT_ENTRY: String = "SKILL.md"
    const val SKILL_INSPECT_REFS_PREFIX: String = "references/"
    private const val SKILL_INSPECT_MAX_DEPTH: Int = 8
    private const val MAX_DETAIL_CHARS: Int = 180
    const val MAX_SKILL_CONTENT_CHARS: Int = 64_000

    /** UI presentation order for the closed set of info-access categories (`server/internal/assistant/track_registry.go:61-70`). */
    val DISPLAY_INFO_CATEGORIES: List<String> = listOf(
        "health",
        "finance",
        "relationships",
        "emotion",
        "legal_id",
    )

    /** Joins localized category labels in canonical display order for Owner-promotion disclosures (R18-P2-3). */
    fun formatOwnerDisclosureCategories(
        labelForCategory: (String) -> String,
        separator: String,
    ): String = DISPLAY_INFO_CATEGORIES.joinToString(separator) { labelForCategory(it) }

    /**
     * Reconciles an open Owner-promotion confirmation target against live trust rows and installed extensions:
     * clears confirmation when the snapshot is incomplete, the extension is already Owner, or it disappeared.
     */
    fun reconcileConfirmingOwnerExtension(
        confirmingExtensionId: String?,
        extensionTrusts: List<SpatialExtensionTrustItem>,
        installedExtensionIds: Set<String>,
        snapshotIncomplete: Boolean,
        locallyUninstalledExtensionIds: Set<String> = emptySet(),
        extensionsAuthoritative: Boolean = true,
    ): String? {
        val target = confirmingExtensionId ?: return null
        if (target in locallyUninstalledExtensionIds) return null
        val inTrusts = extensionTrusts.any { it.extension == target }
        val alreadyOwner = extensionTrusts.any { it.extension == target && it.owner }
        val stillPresent = inTrusts || (extensionsAuthoritative && target in installedExtensionIds)
        return if (snapshotIncomplete || alreadyOwner || !stillPresent) null else target
    }

    /**
     * R36-P1-1: Reconciles an open Owner-promotion confirmation bound to exact owner, installation fingerprint,
     * configured/unconfigured state, and trust revision. Any drift (including same-ID replacement installation or
     * trust-row revision change) invalidates the confirmation so the user must re-confirm the replacement explicitly!
     */
    fun reconcileConfirmingOwnerTarget(
        confirming: SpatialOwnerConfirmationTarget?,
        currentOwner: String?,
        extensionTrusts: List<SpatialExtensionTrustItem>,
        installedExtensions: List<HubExtension>,
        defaultRevision: String?,
        snapshotIncomplete: Boolean,
        locallyUninstalledExtensionIds: Set<String> = emptySet(),
        extensionsAuthoritative: Boolean = true,
    ): SpatialOwnerConfirmationTarget? {
        val target = confirming ?: return null
        if (snapshotIncomplete) return null
        if (target.owner != currentOwner) return null
        if (target.extensionId in locallyUninstalledExtensionIds) return null
        val matchingInstalled = installedExtensions.firstOrNull { ext ->
            ext.id == target.extensionId &&
                (ext.manager.isNullOrBlank() || (currentOwner != null && normalizeManager(ext.manager) == currentOwner))
        }
        // R37-P1-1: Require affirmative authoritative installed-extension membership AND non-null matching
        // installation fingerprint for BOTH configured and unconfigured Owner promotions!
        if (!extensionsAuthoritative) return null
        val installed = matchingInstalled ?: return null
        val expectedFp = target.installFingerprint ?: return null
        if (SpatialExtensionInstallFingerprint.from(installed) != expectedFp.copy(liveIdentity = null)) return null
        val trustRow = extensionTrusts.firstOrNull { it.extension == target.extensionId }
        return if (target.configured) {
            if (trustRow == null || trustRow.owner) return null
            if (trustRow.revision?.takeIf(String::isNotBlank) != target.trustRevision?.takeIf(String::isNotBlank)) {
                return null
            }
            target
        } else {
            if (trustRow != null) return null
            if (defaultRevision?.takeIf(String::isNotBlank) != target.trustRevision?.takeIf(String::isNotBlank)) {
                return null
            }
            target
        }
    }

    /** Server canonical lexicographical serialization order (`infotagcap/helpers.go:Normalize`). */
    val CANONICAL_INFO_CATEGORIES: List<String> = DISPLAY_INFO_CATEGORIES.sorted()

    private val CANONICAL_CATEGORY_SET: Set<String> = CANONICAL_INFO_CATEGORIES.toSet()

    /** Exact server regex for always-allow grant hashes (`server/internal/assistant/always.go:50-54`). */
    private val ALWAYS_GRANT_HASH_REGEX = Regex("^[0-9a-f]{64}$")

    private val REDACT_URL_OPTIONS = ShareRedact.Options(preservePairingLinks = false)

    // R32-P2-12 / R33-P2-8 / R35-P2-16: Redact PEM private keys, single-line and multiline closed quoted secret
    // fields (without letting an unclosed quote swallow a subsequent `key:`/`key=` line), unterminated quoted secret
    // values, and full-line Cookie/Set-Cookie headers (including values with `]` or unmatched apostrophes).
    private const val SECRET_KEY_PATTERN =
        """authorization|proxy-authorization|cookie|set-cookie|x-api-key|api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|session[_-]?token|client[_-]?secret|password|passwd|secret|token|private[_-]?key|sig|signature|x-amz-signature|x-amz-security-token|x-amz-credential|x-goog-signature|x-goog-credential"""

    private val REDACT_PEM_BLOCK_REGEX = Regex(
        pattern = """(?is)-----BEGIN [A-Z0-9 _-]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 _-]*PRIVATE KEY-----|$)""",
    )

    private val REDACT_SINGLE_LINE_DOUBLE_QUOTED_SECRET_REGEX = Regex(
        pattern = """(?i)((?:["']?(?:$SECRET_KEY_PATTERN)["']?)\s*[:=]\s*)\x22(?:\\.|[^\x22\\\r\n])*\x22""",
    )

    private val REDACT_SINGLE_LINE_SINGLE_QUOTED_SECRET_REGEX = Regex(
        pattern = """(?i)((?:["']?(?:$SECRET_KEY_PATTERN)["']?)\s*[:=]\s*)'(?:''|\\.|[^'\\\r\n])*'""",
    )

    private val REDACT_MULTILINE_DOUBLE_QUOTED_SECRET_REGEX = Regex(
        pattern = """(?i)((?:["']?(?:$SECRET_KEY_PATTERN)["']?)\s*[:=]\s*)\x22(?:\\.|(?!\r?\n\s*["']?[A-Za-z0-9_.-]+["']?\s*[:=])[^\x22\\])*\x22""",
    )

    private val REDACT_MULTILINE_SINGLE_QUOTED_SECRET_REGEX = Regex(
        pattern = """(?i)((?:["']?(?:$SECRET_KEY_PATTERN)["']?)\s*[:=]\s*)'(?:''|\\.|(?!\r?\n\s*["']?[A-Za-z0-9_.-]+["']?\s*[:=])[^'\\])*'""",
    )

    // R35-P2-16 / R36-P2-14: Mask ONLY genuinely unterminated/truncated quoted secret values running to end-of-line
    // (`(?m)$`), never matching the opening portion of an already closed or already masked `"..."` / `'...'` scalar!
    private val REDACT_UNTERMINATED_DOUBLE_QUOTED_SECRET_REGEX = Regex(
        pattern = """(?im)((?:["']?(?:$SECRET_KEY_PATTERN)["']?)\s*[:=]\s*)\x22(?:\\.|[^\x22\\\r\n])*\\?$""",
    )

    private val REDACT_UNTERMINATED_SINGLE_QUOTED_SECRET_REGEX = Regex(
        pattern = """(?im)((?:["']?(?:$SECRET_KEY_PATTERN)["']?)\s*[:=]\s*)'(?:''|\\.|[^'\\\r\n])*\\?$""",
    )

    // R34-P2-11 / R35-P2-16 / R37-P2-23: Restrict full-line Cookie/Set-Cookie masking strictly to actual HTTP
    // header lines, and redact embedded Cookie/Set-Cookie tokens inside closed quoted strings WITHOUT consuming
    // closing quotes, sibling JSON fields, or closing braces!
    private val REDACT_COOKIE_HEADER_LINE_REGEX = Regex(
        pattern = """(?i)^([ \t]*(?:[<>][ \t]*)?)(cookie|set-cookie)\s*:\s*(?!\x22\[redacted\]\x22|'\[redacted\]').+$""",
    )

    private val REDACT_EMBEDDED_COOKIE_IN_QUOTE_REGEX = Regex(
        pattern = """(?i)(?<![A-Za-z0-9_-])(cookie|set-cookie)\s*[:=]\s*.*$""",
    )

    private val REDACT_UNQUOTED_COOKIE_REGEX = Regex(
        pattern = """(?i)(?<![\x22'A-Za-z0-9_-])(cookie|set-cookie)\s*[:=]\s*(?!\x22\[redacted\]\x22|'\[redacted\]').*$""",
    )

    private val REDACT_AUTH_REGEX = Regex(
        pattern = """(?i)(?:(?:authorization|proxy-authorization|x-api-key)\s*[:=]\s*(?:(?:bearer|basic|token)\s+)?[^\s,;'"}\]\r\n]+|(?:bearer|basic)\s+[a-z0-9._~+/=-]+|(?:access[_-]?token|refresh[_-]?token|id[_-]?token|session[_-]?token|api[_-]?key|client[_-]?secret|password|passwd|secret|private[_-]?key|token|sig|signature|x-amz-signature|x-amz-security-token|x-amz-credential|x-goog-signature|x-goog-credential)\s*[:=]\s*[^\s&;,"'}\]\r\n]+)""",
    )

    private fun redactCookieHeadersPreservingQuotes(text: String): String {
        if (!text.contains("cookie", ignoreCase = true)) return text
        val out = StringBuilder(text.length)
        var lineStart = 0
        val len = text.length
        while (lineStart <= len) {
            var lineEnd = lineStart
            while (lineEnd < len && text[lineEnd] != '\n' && text[lineEnd] != '\r') {
                lineEnd++
            }
            val line = text.substring(lineStart, lineEnd)
            out.append(redactCookieLinePreservingQuotes(line))
            if (lineEnd >= len) break
            if (text[lineEnd] == '\r' && lineEnd + 1 < len && text[lineEnd + 1] == '\n') {
                out.append("\r\n")
                lineStart = lineEnd + 2
            } else {
                out.append(text[lineEnd])
                lineStart = lineEnd + 1
            }
        }
        return out.toString()
    }

    private fun redactCookieLinePreservingQuotes(line: String): String {
        if (!line.contains("cookie", ignoreCase = true)) return line
        val headerMatch = REDACT_COOKIE_HEADER_LINE_REGEX.matchEntire(line)
        if (headerMatch != null) {
            return headerMatch.groupValues[1] + "[redacted]"
        }
        val out = StringBuilder(line.length)
        var i = 0
        val n = line.length
        var plainStart = 0
        while (i < n) {
            val ch = line[i]
            if (ch == '"' || ch == '\'') {
                var j = i + 1
                var escaped = false
                var closed = false
                while (j < n) {
                    val c = line[j]
                    if (escaped) {
                        escaped = false
                    } else if (c == '\\') {
                        escaped = true
                    } else if (c == ch) {
                        if (ch == '\'' && j + 1 < n && line[j + 1] == '\'') {
                            j += 2
                            continue
                        }
                        closed = true
                        break
                    }
                    j++
                }
                if (closed) {
                    if (plainStart < i) {
                        val plainSeg = line.substring(plainStart, i)
                        val cookieHit = REDACT_UNQUOTED_COOKIE_REGEX.find(plainSeg)
                        if (cookieHit != null) {
                            // R38-P2-15: An unquoted Cookie/Set-Cookie header starting before a quote (e.g.
                            // `Cookie: sid="DEMO1"; session=DEMO2`) owns the rest of the line including quoted values!
                            out.append(plainSeg.substring(0, cookieHit.range.first)).append("[redacted]")
                            return out.toString()
                        }
                        out.append(plainSeg)
                    }
                    val inner = line.substring(i + 1, j)
                    val maskedInner = if (inner.contains("cookie", ignoreCase = true)) {
                        inner.replace(REDACT_EMBEDDED_COOKIE_IN_QUOTE_REGEX, "[redacted]")
                    } else {
                        inner
                    }
                    out.append(ch).append(maskedInner).append(ch)
                    i = j + 1
                    plainStart = i
                    continue
                }
            }
            i++
        }
        if (plainStart < n) {
            out.append(line.substring(plainStart, n).replace(REDACT_UNQUOTED_COOKIE_REGEX, "[redacted]"))
        }
        return out.toString()
    }

    fun redactCredentials(raw: String): String {
        if (raw.isEmpty()) return raw
        val urlsMasked = ShareRedact.redactPlainText(raw, REDACT_URL_OPTIONS)
        val hubStripped = ShareRedact.stripHubCredentialsInText(urlsMasked, REDACT_URL_OPTIONS)
        val pemMasked = hubStripped.replace(REDACT_PEM_BLOCK_REGEX, "[redacted]")
        val slDqMasked = pemMasked.replace(REDACT_SINGLE_LINE_DOUBLE_QUOTED_SECRET_REGEX, "$1\"[redacted]\"")
        val slSqMasked = slDqMasked.replace(REDACT_SINGLE_LINE_SINGLE_QUOTED_SECRET_REGEX, "$1'[redacted]'")
        val mlDqMasked = slSqMasked.replace(REDACT_MULTILINE_DOUBLE_QUOTED_SECRET_REGEX, "$1\"[redacted]\"")
        val mlSqMasked = mlDqMasked.replace(REDACT_MULTILINE_SINGLE_QUOTED_SECRET_REGEX, "$1'[redacted]'")
        val uqDqMasked = mlSqMasked.replace(REDACT_UNTERMINATED_DOUBLE_QUOTED_SECRET_REGEX, "$1\"[redacted]\"")
        val uqSqMasked = uqDqMasked.replace(REDACT_UNTERMINATED_SINGLE_QUOTED_SECRET_REGEX, "$1'[redacted]'")
        val cookieMasked = redactCookieHeadersPreservingQuotes(uqSqMasked)
        return cookieMasked.replace(REDACT_AUTH_REGEX, "[redacted]")
    }

    private val CONTROL_AND_BIDI_INLINE_REGEX = Regex("[\\u0000-\\u001F\\u007F-\\u009F\\u061C\\u200E\\u200F\\u202A-\\u202E\\u2066-\\u2069]")
    private val CONTROL_AND_BIDI_MULTILINE_REGEX = Regex("[\\u0000-\\u0008\\u000B\\u000C\\u000E-\\u001F\\u007F-\\u009F\\u061C\\u200E\\u200F\\u202A-\\u202E\\u2066-\\u2069]")

    /**
     * Preserves explicit manager IDs (including `"assistant"`) because hubs may designate another manager as
     * default (`server/internal/hub/ownership.go`). Only blank/null values resolve to the hub's default manager.
     */
    fun normalizeManager(raw: String?): String? =
        raw?.trim()?.takeIf(String::isNotEmpty)

    /** Validates always-allow grant hash strictly against server's exact 64-lowercase-hex SHA-256 requirement (no whitespace). */
    fun isValidAlwaysGrantHash(raw: String): Boolean =
        ALWAYS_GRANT_HASH_REGEX.matches(raw)

    /** Path-segment safety guard for single-segment DELETE/PUT ids (prevents path/query injection). */
    fun normalizePathSegmentId(raw: String, maxBytes: Int = MAX_EXTENSION_ID_BYTES): String? {
        val trimmed = raw.trim()
        if (trimmed.isEmpty() || trimmed == "." || trimmed == "..") return null
        if (trimmed.toByteArray(Charsets.UTF_8).size > maxBytes) return null
        if (trimmed.any { it == '/' || it == '\\' || it == '?' || it == '#' || it.code < 0x20 || it.code == 0x7F }) {
            return null
        }
        return trimmed
    }

    /**
     * Matches `server/internal/assistant/infotagcap/helpers.go:Normalize`:
     * trims & lowercases every entry, rejects blank or unknown values, deduplicates, and sorts lexicographically.
     */
    fun normalizeCategories(categories: List<String>): List<String>? {
        val normalized = mutableSetOf<String>()
        for (rawCat in categories) {
            val cleanCat = rawCat.trim().lowercase()
            if (cleanCat.isEmpty() || cleanCat !in CANONICAL_CATEGORY_SET) return null
            normalized += cleanCat
        }
        return normalized.sorted()
    }

    /** Validates and canonicalizes an extension trust write payload against server `extensionTrustSet` rules. */
    fun validateExtensionTrust(
        extensionId: String,
        trust: String,
        categories: List<String>,
        revision: String? = null,
    ): SpatialExtensionTrustItem? {
        val cleanId = normalizePathSegmentId(extensionId, MAX_EXTENSION_ID_BYTES) ?: return null
        val cleanTrust = trust.trim()
        if (cleanTrust != ExtensionTrust.OWNER && cleanTrust != ExtensionTrust.THIRD_PARTY) return null
        val orderedCats = normalizeCategories(categories) ?: return null
        return SpatialExtensionTrustItem(
            extension = cleanId,
            trust = cleanTrust,
            categories = orderedCats,
            revision = revision,
        )
    }

    /** Matches `server/internal/assistantwire/capability_inspect.go:ValidSkillInspectFile`. */
    fun isValidSkillInspectFile(file: String): Boolean {
        if (file == SKILL_INSPECT_ENTRY) return true
        if (!file.startsWith(SKILL_INSPECT_REFS_PREFIX)) return false
        val rel = file.removePrefix(SKILL_INSPECT_REFS_PREFIX)
        if (rel.isEmpty()) return false
        if (file.any { it == '\\' || it == ':' || it.code < 0x20 || it.code == 0x7F }) return false
        val parts = rel.split('/')
        if (parts.size > SKILL_INSPECT_MAX_DEPTH) return false
        return parts.all { part ->
            part.isNotEmpty() && !part.startsWith('.') && part != ".."
        }
    }

    fun skillSourceKind(skill: AgentSkill): SpatialSkillSourceKind {
        if (skill.builtin) return SpatialSkillSourceKind.Builtin
        return when (normalizeSkillSource(skill.source)) {
            "builtin" -> SpatialSkillSourceKind.Builtin
            "plugin" -> SpatialSkillSourceKind.Plugin
            else -> SpatialSkillSourceKind.User
        }
    }

    fun visibleSkills(
        skills: List<AgentSkill>,
        filter: SpatialSkillsFilter,
        query: String = "",
    ): List<AgentSkill> {
        val q = query.trim().lowercase()
        val byFilter = when (filter) {
            SpatialSkillsFilter.All -> skills
            SpatialSkillsFilter.User -> skills.filter { skillSourceKind(it) == SpatialSkillSourceKind.User }
            SpatialSkillsFilter.Plugin -> skills.filter { skillSourceKind(it) == SpatialSkillSourceKind.Plugin }
            SpatialSkillsFilter.Builtin -> skills.filter { skillSourceKind(it) == SpatialSkillSourceKind.Builtin }
        }
        val byQuery = if (q.isEmpty()) {
            byFilter
        } else {
            byFilter.filter { skill ->
                skill.name.lowercase().contains(q) ||
                    skill.description.orEmpty().lowercase().contains(q)
            }
        }
        return byQuery.sortedWith(
            compareBy<AgentSkill>(
                {
                    when (skillSourceKind(it)) {
                        SpatialSkillSourceKind.User -> 0
                        SpatialSkillSourceKind.Plugin -> 1
                        SpatialSkillSourceKind.Builtin -> 2
                    }
                },
                { it.name.lowercase() },
            ),
        )
    }

    fun totalTrustGrantCount(state: SpatialAssistantGovernanceState): Int =
        state.alwaysGrants.size + state.standingList.authorizations.size + state.taskTrust.size

    fun sanitizeDetail(raw: String?): String? {
        // R38-P2-15: Strip non-newline control/bidi chars and run credential redaction BEFORE collapsing newlines
        // so multiline HTTP `Cookie:` / `Set-Cookie:` header lines redact completely including quoted values!
        val cleaned = raw
            ?.replace(CONTROL_AND_BIDI_MULTILINE_REGEX, " ")
            ?.let(::redactCredentials)
            ?.replace(CONTROL_AND_BIDI_INLINE_REGEX, " ")
            ?.replace(Regex("\\s+"), " ")
            ?.trim()
            ?.take(MAX_DETAIL_CHARS)
            ?.trim()
        return cleaned?.takeIf(String::isNotEmpty)
    }

    /**
     * R24-P2-6 / R25-P2-4 / R25-P2-5 / R25-P2-7 / R38-P2-15: Sanitizes expandable governance details (standing targets,
     * directories, actions, conditions, recipients, quotes, Always-Allow tool names, Task Trust targets, and
     * skill reference file display labels) WITHOUT silently truncating valid text so distinct targets stay
     * distinguishable regardless of length.
     */
    fun sanitizeUnboundedDetail(raw: String?): String? {
        val cleaned = raw
            ?.replace(CONTROL_AND_BIDI_MULTILINE_REGEX, " ")
            ?.let(::redactCredentials)
            ?.replace(CONTROL_AND_BIDI_INLINE_REGEX, " ")
            ?.replace(Regex("\\s+"), " ")
            ?.trim()
        return cleaned?.takeIf(String::isNotEmpty)
    }

    /**
     * R26-P2-5 / R26-P2-6 / R38-P2-15: Strips control/bidi overrides and redacts auth tokens WITHOUT collapsing runs of spaces
     * or truncating length so whitespace-sensitive directory paths, tool commands, skill names, and skill reference
     * paths stay strictly distinguishable!
     */
    fun sanitizeExactTarget(raw: String?): String? {
        if (raw.isNullOrEmpty()) return null
        val redacted = redactCredentials(raw.replace(CONTROL_AND_BIDI_MULTILINE_REGEX, " "))
        val cleaned = redacted.replace(CONTROL_AND_BIDI_INLINE_REGEX, " ")
        return cleaned.takeIf { it.isNotBlank() }
    }

    /**
     * R25-P2-4 / R26-P2-4: Returns true when a standing authorization card has overflowing headline, quote, OR scope
     * text (via either character heuristic or live text layout overflow) requiring an expand/collapse control.
     */
    fun needsStandingDetailExpansion(
        headline: String,
        quote: String?,
        scopeText: String,
        visualOverflow: Boolean = false,
    ): Boolean = visualOverflow || scopeText.length > 110 || headline.length > 48 || (quote != null && quote.length > 90)

    /**
     * R28-P2-10: Classifies the Outbound Messages card display mode so a pending unverified reconciliation
     * (`outbound == null && outboundStateUnverified == true`) renders a retry/sync state instead of Unsupported.
     */
    fun resolveOutboundDisplayKind(govState: SpatialAssistantGovernanceState): SpatialOutboundDisplayKind = when {
        govState.outboundForbidden -> SpatialOutboundDisplayKind.Forbidden
        govState.outboundError != null && govState.outbound == null -> SpatialOutboundDisplayKind.ErrorRetry
        govState.outboundStateUnverified && govState.outbound == null -> SpatialOutboundDisplayKind.UnverifiedRetry
        !govState.outboundSupported || govState.outbound == null -> SpatialOutboundDisplayKind.Unsupported
        else -> SpatialOutboundDisplayKind.Loaded
    }

    /** R26-P2-4 / R27-P2-5: Builds standing card headline preserving exact whitespace in directories/folders/targets. */
    fun formatStandingHeadline(
        grant: StandingAuthorization,
        allChatsLabel: String,
    ): String {
        val msg = grant.messages
        val cleanMsgChannel = msg?.let { sanitizeExactTarget(it.channel) }
        val rawMsgTarget = msg?.target?.takeUnless { it == "agent_communication" }
        val cleanMsgTarget = msg?.let {
            sanitizeExactTarget(rawMsgTarget)
                ?: if (it.delegation != null) null else allChatsLabel
        }
        return when {
            msg != null -> {
                listOfNotNull(cleanMsgChannel, cleanMsgTarget).joinToString(" · ").ifBlank {
                    sanitizeExactTarget(grant.id) ?: ""
                }
            }
            grant.directory.isNotBlank() -> {
                val folder = sanitizeExactTarget(grant.folderName)
                val machine = sanitizeExactTarget(grant.machineId)
                listOfNotNull(folder, machine).joinToString(" · ").ifBlank {
                    sanitizeExactTarget(grant.id) ?: ""
                }
            }
            else -> sanitizeExactTarget(grant.id) ?: ""
        }
    }

    /**
     * R24-P2-6 / R26-P2-4 / R27-P2-5: Builds full untruncated, whitespace-preserving standing scope details so
     * distinct paths like `/work/a b` vs `/work/a  b` remain strictly distinguishable in card details & confirmations.
     */
    fun formatStandingScopeParts(
        grant: StandingAuthorization,
        allChatsLabel: String,
        identityUserLabel: String,
        identityBotLabel: String,
        allowGroupsLabel: String,
        allowEveryoneLabel: String,
        formatComputer: (String) -> String,
        formatIdentity: (String) -> String,
        formatScenario: (String) -> String,
        formatDelegated: (String) -> String,
        formatTask: (String) -> String,
        formatRecipients: (String) -> String,
        formatExpires: (String) -> String,
    ): List<String> {
        val msg = grant.messages
        val cleanMsgChannel = msg?.let { sanitizeExactTarget(it.channel) }
        val rawMsgTarget = msg?.target?.takeUnless { it == "agent_communication" }
        val cleanMsgTarget = msg?.let {
            sanitizeExactTarget(rawMsgTarget)
                ?: if (it.delegation != null) null else allChatsLabel
        }
        return buildList {
            if (msg == null) {
                sanitizeExactTarget(grant.machineId)?.let { add(formatComputer(it)) }
                sanitizeExactTarget(grant.directory)?.let { add(it) }
            } else {
                listOfNotNull(cleanMsgChannel, cleanMsgTarget).joinToString(" · ")
                    .takeIf(String::isNotBlank)
                    ?.let { add(it) }
                val idLabel = if (msg.identity == "user") identityUserLabel else identityBotLabel
                add(formatIdentity(idLabel))
                sanitizeUnboundedDetail(msg.scenario)?.let { add(formatScenario(it)) }
                val del = msg.delegation
                if (del != null) {
                    val delSession = listOfNotNull(
                        sanitizeExactTarget(del.machineId),
                        sanitizeExactTarget(del.sessionId),
                    ).joinToString(":")
                    if (delSession.isNotEmpty()) {
                        add(formatDelegated(delSession))
                    }
                    sanitizeExactTarget(del.todoId)?.let { add(formatTask(it)) }
                    val safeRecipients = del.recipients.mapNotNull(::sanitizeExactTarget)
                    if (safeRecipients.isNotEmpty()) {
                        add(formatRecipients(safeRecipients.joinToString(", ")))
                    }
                    sanitizeUnboundedDetail(del.topic)?.let { add(it) }
                    sanitizeUnboundedDetail(del.expiresAt)?.let { add(formatExpires(it)) }
                    if (del.allowGroups) add(allowGroupsLabel)
                    if (del.allowEveryone) add(allowEveryoneLabel)
                }
            }
            if (grant.actions.isNotEmpty()) {
                grant.actions.mapNotNull(::sanitizeExactTarget)
                    .takeIf { it.isNotEmpty() }
                    ?.joinToString(", ")
                    ?.let { add(it) }
            }
            if (grant.conditions.isNotEmpty()) {
                grant.conditions.mapNotNull(::sanitizeExactTarget)
                    .takeIf { it.isNotEmpty() }
                    ?.joinToString(", ")
                    ?.let { add(it) }
            }
        }
    }

    /** R26-P2-4: Builds full untruncated standing confirmation target text (headline, scope, quote, and distinct ID). */
    fun formatStandingConfirmDetail(
        headline: String,
        quote: String?,
        scopeText: String,
        grantId: String,
    ): String {
        val safeId = sanitizeExactTarget(grantId)
        return buildList {
            if (headline.isNotBlank()) add(headline)
            if (scopeText.isNotBlank() && scopeText != headline) add(scopeText)
            if (!quote.isNullOrBlank() && quote != headline && quote != scopeText) add(quote)
            if (!safeId.isNullOrBlank() && safeId != headline) add(safeId)
        }.joinToString("\n")
    }

    /**
     * R26-P2-5: Returns `(primaryTarget, distinctKeyHash)` for an Always-Allow grant, always surfacing `keyHash`
     * whenever `toolName` is present so two grants sharing the same tool name & timestamp remain distinguishable!
     */
    fun formatAlwaysGrantIdentity(grant: AlwaysGrant): Pair<String, String?> {
        val tool = sanitizeExactTarget(grant.toolName)
        val hash = sanitizeExactTarget(grant.keyHash)
        return if (tool != null) {
            tool to hash?.takeIf { it != tool }
        } else {
            (hash ?: "") to null
        }
    }

    /** R26-P2-5: Full untruncated Always-Allow revocation confirmation target including exact tool name, hash & conversation. */
    fun formatAlwaysGrantConfirmDetail(
        grant: AlwaysGrant,
        conversationTarget: String? = null,
    ): String {
        val (primary, distinctHash) = formatAlwaysGrantIdentity(grant)
        return listOfNotNull(
            conversationTarget?.takeIf(String::isNotBlank),
            primary.takeIf(String::isNotBlank),
            distinctHash,
        ).joinToString("\n")
    }

    /**
     * R29-P2-13: Builds a visible, untruncated conversation identity label for conversation-scoped grant and
     * sensitive-category controls so fallback selection can never mutate an unintended chat silently.
     */
    fun formatConversationScopeLabel(
        session: Session?,
        loadedSessionKey: SessionKey?,
    ): String? {
        val key = loadedSessionKey ?: session?.key ?: return null
        val safeTitle = sanitizeUnboundedDetail(session?.title)
        val safeId = sanitizeExactTarget(key.sessionId)
        val safeMachine = sanitizeExactTarget(key.machineId)
        val idPart = listOfNotNull(safeMachine, safeId).joinToString(":").takeIf(String::isNotBlank)
        return when {
            safeTitle != null && idPart != null && safeTitle != safeId && safeTitle != idPart -> "$safeTitle ($idPart)"
            idPart != null -> idPart
            else -> safeTitle
        }
    }

    /**
     * R26-P2-5: Returns `(primaryLabel, distinctKey)` for Task Trust preserving exact whitespace in `machine`/`cwd`
     * and exposing `item.key` whenever distinct so visually similar directories are never ambiguous!
     */
    fun formatTaskTrustIdentity(item: TaskTrustKind): Pair<String, String?> {
        val machine = sanitizeExactTarget(item.machine)
        val cwd = sanitizeExactTarget(item.cwd)
        val key = sanitizeExactTarget(item.key)
        val joined = listOfNotNull(machine, cwd).joinToString(" · ").takeIf(String::isNotBlank)
        return if (joined != null) {
            joined to key?.takeIf { it != joined }
        } else {
            (key ?: "") to null
        }
    }

    /** R26-P2-5: Full untruncated Task Trust confirmation target preserving whitespace and distinct key. */
    fun formatTaskTrustConfirmDetail(item: TaskTrustKind): String {
        val (primary, distinctKey) = formatTaskTrustIdentity(item)
        return listOfNotNull(primary.takeIf(String::isNotBlank), distinctKey).joinToString("\n")
    }

    /**
     * R22-P2-7: Sanitizes extension IDs without truncating valid IDs up to [MAX_EXTENSION_ID_BYTES] (200 chars),
     * preventing two valid ASCII IDs sharing a 180-char prefix from collapsing ambiguously in Owner confirmations.
     */
    fun sanitizeExtensionId(raw: String?): String? {
        val cleaned = raw
            ?.replace(CONTROL_AND_BIDI_INLINE_REGEX, " ")
            ?.replace(Regex("\\s+"), " ")
            ?.let(::redactCredentials)
            ?.trim()
            ?.take(MAX_EXTENSION_ID_BYTES)
            ?.trim()
        return cleaned?.takeIf(String::isNotEmpty)
    }

    /**
     * R23-P2-6: Splits unconfigured extension presentation into optional distinct display title (ellipsizable)
     * and full non-truncated unique ID (always rendered unwrapped with zero ellipsis!).
     */
    fun formatUnconfiguredExtensionLabels(name: String?, id: String?): Pair<String?, String> {
        val safeId = sanitizeExtensionId(id) ?: ""
        val safeName = sanitizeDetail(name)
        val distinctTitle = safeName?.takeIf { it != safeId }
        return distinctTitle to safeId
    }

    fun sanitizeMultilineContent(raw: String?, maxChars: Int = MAX_SKILL_CONTENT_CHARS): String {
        if (raw.isNullOrEmpty()) return ""
        val normalizedNewlines = raw.replace("\r\n", "\n").replace('\r', '\n')
        return redactCredentials(normalizedNewlines.replace(CONTROL_AND_BIDI_MULTILINE_REGEX, " "))
            .take(maxChars)
            .trimEnd()
    }

    fun sanitizeMultilineContentTracked(raw: String?, maxChars: Int = MAX_SKILL_CONTENT_CHARS): Pair<String, Boolean> {
        if (raw.isNullOrEmpty()) return "" to false
        val normalizedNewlines = raw.replace("\r\n", "\n").replace('\r', '\n')
        val sanitized = redactCredentials(normalizedNewlines.replace(CONTROL_AND_BIDI_MULTILINE_REGEX, " "))
        val truncated = sanitized.length > maxChars
        return sanitized.take(maxChars).trimEnd() to truncated
    }

    fun isNoManagerError(error: Throwable): Boolean {
        val code = (error as? HubFailure)?.code ?: hubCodedFailure(error)?.code
        return code.equals("no_manager", ignoreCase = true)
    }

    fun httpStatusOf(error: Throwable): Int? =
        (error as? HubFailure)?.status ?: hubCodedFailure(error)?.status

    fun classifyError(error: Throwable): Pair<SpatialAssistantGovernanceErrorKind, String?> = when (error) {
        is SpatialExtensionTrustMovedException ->
            SpatialAssistantGovernanceErrorKind.Conflict to sanitizeDetail(error.message)
        is OutboundMessagesUnsupportedException,
        is GovernanceUnsupportedException,
        is UnsupportedOperationException,
        -> SpatialAssistantGovernanceErrorKind.Unsupported to null
        is AssistantRefused -> SpatialAssistantGovernanceErrorKind.Refused to sanitizeDetail(error.message)
        is HubFailure -> when {
            error.kind in setOf(
                HubError.NoNetwork,
                HubError.Unreachable,
                HubError.ConnectionRefused,
                HubError.Timeout,
                HubError.Transport,
            ) -> SpatialAssistantGovernanceErrorKind.Offline to sanitizeDetail(error.detail ?: error.message)
            error.status == 403 -> SpatialAssistantGovernanceErrorKind.Forbidden to sanitizeDetail(error.detail ?: error.message)
            error.status == 409 -> SpatialAssistantGovernanceErrorKind.Conflict to sanitizeDetail(error.detail ?: error.message)
            error.status == 404 && error.code.equals("no_manager", ignoreCase = true) ->
                SpatialAssistantGovernanceErrorKind.Failed to sanitizeDetail(error.detail ?: error.message)
            error.status == 404 || error.status == 405 || error.status == 501 ->
                SpatialAssistantGovernanceErrorKind.Unsupported to null
            error.status == 400 -> SpatialAssistantGovernanceErrorKind.Refused to sanitizeDetail(error.detail ?: error.message)
            else -> SpatialAssistantGovernanceErrorKind.Failed to sanitizeDetail(error.detail ?: error.message)
        }
        else -> {
            val coded = hubCodedFailure(error)
            when {
                coded?.status == 403 -> SpatialAssistantGovernanceErrorKind.Forbidden to sanitizeDetail(error.message)
                coded?.status == 409 -> SpatialAssistantGovernanceErrorKind.Conflict to sanitizeDetail(error.message)
                coded?.status == 404 && coded.code.equals("no_manager", ignoreCase = true) ->
                    SpatialAssistantGovernanceErrorKind.Failed to sanitizeDetail(error.message)
                coded?.status in setOf(404, 405, 501) -> SpatialAssistantGovernanceErrorKind.Unsupported to null
                coded?.status == 400 -> SpatialAssistantGovernanceErrorKind.Refused to sanitizeDetail(error.message)
                else -> SpatialAssistantGovernanceErrorKind.Failed to sanitizeDetail(error.message)
            }
        }
    }

    /** Resource-backed Demo copy (keeps Kotlin source 100% English). */
    data class DemoCopy(
        val standing1Quote: String = "Allow running unit tests and formatting inside the SpacePro repository.",
        val standing2Quote: String = "Allow delegated release status updates to the Spatial UX channel.",
        val standing2Topic: String = "Space Pro weekly release notes",
        val skill1Desc: String = "Run PICO Space Pro build, visual QA, and store preflight checks.",
        val skill2Desc: String = "Plugin workflow for drafting structured release notes and share docs.",
        val skill3Desc: String = "Built-in repository inspection and structured diff analysis.",
        val demoSkillBodyFmt: String = "# %1\$s\n\nUse this skill to verify builds, inspect diffs, and run structured checks cleanly.\n\n## Steps\n1. Validate scope and preconditions before mutating state.\n2. Run deterministic unit tests and lint checks.\n3. Report concise results with exact file references.",
        val demoSkillRefFmt: String = "# Reference: %1\$s\n\n- Keep output concise and verifiable.\n- Never leak secrets or credentials in summaries.",
    )

    const val DEMO_ALWAYS_HASH_1: String =
        "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    const val DEMO_ALWAYS_HASH_2: String =
        "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

    fun demoAlwaysGrantsForSession(sessionKey: SessionKey?, isPrimary: Boolean): List<AlwaysGrant> {
        if (sessionKey == null) return emptyList()
        return if (isPrimary) {
            listOf(
                AlwaysGrant(
                    keyHash = DEMO_ALWAYS_HASH_1,
                    toolName = "Bash(git status)",
                    createdAt = "2026-12-20T21:15:00Z",
                ),
                AlwaysGrant(
                    keyHash = DEMO_ALWAYS_HASH_2,
                    toolName = "Bash(./gradlew :spacepro:testDebugUnitTest)",
                    createdAt = "2026-12-20T22:05:00Z",
                ),
            )
        } else {
            listOf(
                AlwaysGrant(
                    keyHash = DEMO_ALWAYS_HASH_1,
                    toolName = "Bash(git status)",
                    createdAt = "2026-12-20T21:15:00Z",
                ),
            )
        }
    }

    fun demoSkillInspection(
        skillName: String,
        file: String,
        copy: DemoCopy = DemoCopy(),
    ): SpatialSkillInspection {
        val cleanFile = if (isValidSkillInspectFile(file)) file else SKILL_INSPECT_ENTRY
        val body = if (cleanFile == SKILL_INSPECT_ENTRY) {
            copy.demoSkillBodyFmt.replace("%1\$s", skillName).replace("%s", skillName)
        } else {
            copy.demoSkillRefFmt.replace("%1\$s", cleanFile).replace("%s", cleanFile)
        }
        val bytes = body.toByteArray(Charsets.UTF_8).size.toLong()
        return SpatialSkillInspection(
            name = skillName,
            source = if (skillName == "repo-inspector") "builtin" else if (skillName == "share-docs") "plugin" else "user",
            status = "ready",
            statusText = null,
            totalBytes = bytes + 128L,
            files = listOf(
                SpatialSkillInspectFile(path = SKILL_INSPECT_ENTRY, sizeBytes = bytes),
                SpatialSkillInspectFile(path = "references/checklist.md", sizeBytes = 128L),
            ),
            activeFile = cleanFile,
            content = body,
            contentBytes = bytes,
            truncated = false,
        )
    }

    fun demoInitialState(
        hubGeneration: Long,
        activeSession: Session?,
        copy: DemoCopy = DemoCopy(),
    ): SpatialAssistantGovernanceState {
        val machineId = activeSession?.machineId?.takeIf(String::isNotBlank) ?: "studio-mac"
        val sessionId = activeSession?.sessionId?.takeIf(String::isNotBlank) ?: "demo-main"
        val normMgr = normalizeManager(activeSession?.manager)
        return SpatialAssistantGovernanceState(
            hubGeneration = hubGeneration,
            loadedManager = normMgr,
            loadedPinnedManager = normMgr,
            loadedSessionKey = activeSession?.key,
            loaded = true,
            alwaysGrants = demoAlwaysGrantsForSession(activeSession?.key, isPrimary = true),
            alwaysGrantsSupported = true,
            standingList = StandingAuthorizationList(
                revision = 3L,
                authorizations = listOf(
                    StandingAuthorization(
                        id = "sa-spacepro-repo",
                        machineId = machineId,
                        directory = "~/Projects/nwverse/repos/persona",
                        actions = listOf("read", "test"),
                        conditions = listOf("branch=feat/*"),
                        quote = copy.standing1Quote,
                        source = "conversation",
                        grantedAt = "2026-12-19T09:00:00Z",
                        reversible = true,
                    ),
                    StandingAuthorization(
                        id = "sa-release-notify",
                        machineId = machineId,
                        actions = listOf("send"),
                        quote = copy.standing2Quote,
                        source = "settings",
                        grantedAt = "2026-12-20T14:30:00Z",
                        reversible = true,
                        messages = MessageAuthorization(
                            channel = "feishu",
                            target = "Spatial UX",
                            scenario = "release_update",
                            identity = "bot",
                            delegation = AgentCommunicationScope(
                                machineId = machineId,
                                sessionId = sessionId,
                                recipients = listOf("Spatial UX"),
                                topic = copy.standing2Topic,
                                expiresAt = "2026-12-28T00:00:00Z",
                            ),
                        ),
                    ),
                ),
            ),
            standingSupported = true,
            taskTrust = listOf(
                TaskTrustKind(
                    key = "studio-mac::~/Projects/nwverse::readonly",
                    machine = "Mac Studio",
                    cwd = "~/Projects/nwverse",
                    readonly = true,
                ),
            ),
            taskTrustSupported = true,
            outbound = OutboundMessagesState(
                identity = "bot",
                privacy = "confirm_new",
                agentCommunication = false,
                approvalId = null,
            ),
            outboundSupported = true,
            conversationCategories = ConversationCategories(
                categories = listOf("finance", "health"),
                floor = listOf("health"),
                removed = listOf("emotion"),
            ),
            conversationCategoriesSupported = true,
            extensionTrusts = listOf(
                SpatialExtensionTrustItem(
                    extension = "calendar-sync",
                    trust = ExtensionTrust.OWNER,
                    categories = listOf("health", "relationships"),
                    revision = "demo-rev-1",
                ),
                SpatialExtensionTrustItem(
                    extension = "web-clipper",
                    trust = ExtensionTrust.THIRD_PARTY,
                    categories = emptyList(),
                    revision = "demo-rev-2",
                ),
            ),
            extensionTrustDefaultRevision = "demo-rev-0",
            extensionTrustSupportsGrantPatch = true,
            extensionTrustSupported = true,
            extensionTrustOwnerChecked = true,
            skills = AssistantSkills(
                machineId = machineId,
                machine = "Mac Studio",
                skills = listOf(
                    AgentSkill(
                        name = "spacepro-release",
                        description = copy.skill1Desc,
                        source = "user",
                    ),
                    AgentSkill(
                        name = "share-docs",
                        description = copy.skill2Desc,
                        source = "plugin",
                    ),
                    AgentSkill(
                        name = "repo-inspector",
                        description = copy.skill3Desc,
                        source = "builtin",
                    ),
                ),
            ),
            skillsSupported = true,
        )
    }
}
