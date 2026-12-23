package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.longOrNull
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import persona.core.contracts.JsonCodec
import persona.core.contracts.OutboundApprovalResult
import persona.core.contracts.OutboundApprovalStatus
import persona.core.contracts.OutboundMessagesState
import persona.core.contracts.OutboundMessagesUnsupportedException
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.StandingAuthorization
import persona.core.contracts.StandingAuthorizationList
import persona.core.contracts.api.AlwaysGrant
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.AssistantSkills
import persona.core.contracts.api.ConversationCategories
import persona.core.contracts.api.ExtensionTrust
import persona.core.contracts.api.GovernanceUnsupportedException
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.TaskTrustKind
import persona.core.contracts.decodeOutboundApprovalResult
import persona.core.contracts.decodeOutboundMessagesState
import persona.core.contracts.decodeStandingAuthorizations
import persona.core.demo.DemoHub
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.ManagerHeader
import persona.core.hub.OkHttpHubConnection
import java.io.IOException
import java.util.concurrent.TimeUnit

/**
 * Coordinates Wave 44 native Assistant Governance, Trust Grants, Outbound Messages,
 * Conversation Sensitive Categories, Versioned Extension Trust, and Assistant Skills Inspection.
 *
 * Routing & Concurrency Invariants:
 * - Manager-scoped routes (`alwaysGrants`, `standingAuthorizations`, `taskTrust`, `outboundMessages`,
 *   `conversationCategories`, `skills`, `capabilities/inspect`) bind `activeManager` verbatim (preserving
 *   explicit `"assistant"` manager IDs; only null/blank targets the hub default manager).
 * - Extension Trust (`GET`/`PUT`/`PATCH /api/v1/assistant/extension-trust`) ALWAYS targets the default manager
 *   (omits `X-Persona-Manager`) and carries `expected_revision` (or atomic `PATCH` for single-category grants).
 * - Per-scope write epochs (`managerWriteEpochs`, `sessionWriteEpochs`, `defaultWriteEpoch`) and consumed
 *   approval ID tracking ensure stale refreshes never revert completed mutations, approvals, or cross-manager
 *   returns, while active + loaded scope fences prevent cross-manager or cross-conversation feedback leakage.
 */
internal class SpatialAssistantGovernanceCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val defaultManagerDiscovery: SpatialDefaultManagerDiscovery = SpatialDefaultManagerDiscovery(),
    private val onInvalidateExtensionsAuthorityLocked: () -> Unit = {},
    private val currentExtensionsAuthorityGenLocked: () -> Long = { 0L },
    private val onRequestParityRefresh: (Long) -> Unit = {},
    private val demoSkillCopyProvider: () -> SpatialAssistantGovernanceModel.DemoCopy = {
        SpatialAssistantGovernanceModel.DemoCopy()
    },
) {
    @Volatile
    internal var assistantManagementOverride: AssistantManagement? = null

    @Volatile
    internal var wireClientOverride: SpatialGovernanceWireClient? = null

    private var refreshJob: Job? = null
    private var mutationJob: Job? = null
    private var approvalPollJob: Job? = null
    private var skillDetailJob: Job? = null
    private var ownerConfirmJob: Job? = null

    private var refreshSeq: Long = 0L
    private var lastCommittedExtOwnerSeq: Long = 0L
    private var invalidatedExtOwnerBySeq: Long = 0L
    private var needsExtTrustReconcile: Boolean = false
    private var extensionTrustSnapshotVersion: Long = 0L
    // R27-P1-2: Separate authoritative server extension-trust snapshot/denial ordering from local row
    // invalidation (onExtensionUninstalled) so uninstalling unrelated extension B never suppresses A's direct 403!
    private var extensionTrustAuthoritativeVersion: Long = 0L
    private var mutationSeq: Long = 0L
    private var approvalPollSeq: Long = 0L
    private var skillDetailSeq: Long = 0L
    private var ownerConfirmSeq: Long = 0L
    private var pendingSkillReInspect: Triple<String, String, String?>? = null

    // Per-scope monotonic write epochs and the epochs reflected in the currently displayed snapshot (P1-1 / P1-3 / P2-1 / P2-3 / R28-P2-5)
    private val managerWriteEpochs = HashMap<String?, Long>()
    private val sessionWriteEpochs = HashMap<Pair<String?, SessionKey>, Long>()
    private val extensionTrustWriteEpochs = HashMap<String?, Long>()
    private val extensionTrustWriteEpochsById = HashMap<Pair<String?, String>, Long>()
    private val skillsVerifyEpochs = HashMap<String?, Long>()
    // R41-P2-8: Track the skillDetailSeq that most recently bumped skillsVerifyEpochs per concrete manager so
    // an older inspection finishing mid-refresh (detailSeq <= refresh.startSkillDetailSeq) NEVER suppresses
    // refresh-driven body reinspection!
    private val skillsVerifyCommittedDetailSeq = HashMap<String?, Long>()
    // R23-P1-5 / R24-P1-3 / R24-P1-4 / R28-P1-1 / R29-P1-5: Monotonic per-concrete-manager standing & outbound snapshot/denial
    // versions plus causal fetch-start sequences so older refreshes committing out of order never supersede newer reconciliations!
    private val standingSnapshotVersions = HashMap<String?, Long>()
    private val standingDeniedVersions = HashMap<String?, Long>()
    private val standingDeniedAsForbidden = HashMap<String?, Boolean>()
    private var standingFetchStartSeq: Long = 0L
    private val standingCommittedFetchStartSeq = HashMap<String?, Long>()
    // R32-P2-2: Monotonic committed standing authorization revision per concrete manager so an older revision
    // returned by a later-started GET never rolls back a newer committed reconciliation!
    private val standingCommittedRevision = HashMap<String?, Long>()
    private val outboundSnapshotVersions = HashMap<String?, Long>()
    private val outboundDeniedAsForbidden = HashMap<String?, Boolean>()
    private var outboundFetchStartSeq: Long = 0L
    private val outboundCommittedFetchStartSeq = HashMap<String?, Long>()
    // R25-P2-3 / R26-P1-5 / R28-P2-5 / R30-P1-6 / R32-P2-3: Independent per-section snapshot versions & causal fetch-start seqs!
    private val alwaysSnapshotVersions = HashMap<Pair<String?, SessionKey>, Long>()
    private var alwaysFetchStartSeq: Long = 0L
    private val alwaysCommittedFetchStartSeq = HashMap<Pair<String?, SessionKey>, Long>()
    // R43-P1-1: Track completed same-scope AlwaysGrants GET observations IMMEDIATELY on wire completion (even while
    // sibling refresh sections like Skills/Standing are still in flight) so an older preflight can NEVER delete a
    // replacement grant G2 that the client has already received!
    private data class ObservedAlwaysGrantsSnapshot(
        val fetchStartSeq: Long,
        val observedAtSnapVersion: Long,
        val grants: List<AlwaysGrant>,
    )
    private val latestObservedAlwaysGrants = HashMap<Pair<String?, SessionKey>, ObservedAlwaysGrantsSnapshot>()
    private val taskTrustSnapshotVersions = HashMap<String?, Long>()
    private var taskTrustFetchStartSeq: Long = 0L
    private val taskTrustCommittedFetchStartSeq = HashMap<String?, Long>()
    private var extTrustFetchStartSeq: Long = 0L
    private val extTrustCommittedFetchStartSeq = HashMap<String?, Long>()
    private val convCategorySnapshotVersions = HashMap<Pair<String?, SessionKey>, Long>()
    private var convCatFetchStartSeq: Long = 0L
    private val convCatCommittedFetchStartSeq = HashMap<Pair<String?, SessionKey>, Long>()
    private val skillsSnapshotVersions = HashMap<String?, Long>()
    private var skillsFetchStartSeq: Long = 0L
    private val skillsCommittedFetchStartSeq = HashMap<String?, Long>()
    private var loadedManagerEpoch: Long = 0L
    private var loadedSessionEpoch: Long = 0L

    // Remember consumed approval IDs per (manager, approvalId) so stale refreshes never resurrect them (P2-2)
    private val consumedApprovalIds = LinkedHashSet<Pair<String?, String>>()

    // R18-P1-2 / R22-P1-6: Retain restart-required always-grant revocations per (hubGen, effectiveManager, sessionKey)
    // so reopening Governance (same-owner rediscovery) or switching explicit/default views never loses unacknowledged warnings!
    private data class RestartWarningScope(
        val hubGen: Long,
        val effectiveManager: String?,
        val sessionKey: SessionKey,
    )

    private val activeRestartWarnings = LinkedHashSet<RestartWarningScope>()
    private val undeliveredRestartWarnings = LinkedHashSet<RestartWarningScope>()
    private data class PendingAlwaysReset(
        val keyHash: String,
        val originalGrant: AlwaysGrant?,
        val blockedByReplacement: Boolean = false,
    )

    // R32-P1-3 / R33-P1-4: Retain per-hash session-scoped ambiguous Always-Allow DELETE failures along with the
    // originating grant identity so replacement grants with a newer createdAt can NEVER be silently deleted by Retry Reset,
    // multiple ambiguous deletions in the same session do not overwrite each other, and resolving one hash preserves others!
    private val unverifiedAlwaysResetsByScope = LinkedHashMap<RestartWarningScope, LinkedHashMap<String, PendingAlwaysReset>>()

    // R32-P2-5: Retain rows whose server-side revocation succeeded under a rotated epoch without local eviction
    // so if follow-up reconciliation fails, those rows remain non-interactive until authoritative Loaded clears them!
    private val unverifiedRevokedAlwaysGrants = HashMap<Pair<String?, SessionKey>, MutableSet<String>>()
    private val unverifiedRevokedStandingIds = HashMap<String?, MutableSet<String>>()
    private val unverifiedRevokedTaskTrustKeys = HashMap<String?, MutableSet<String>>()

    // R19-P2-1 / R21-P2-1 / R22-P1-6: Retain unresolved outbound approval reconciliation per concrete effectiveManager
    // across manager switches and same-owner rediscovery until an authoritative SectionResult.Loaded outbound read (or clearLocked) clears it!
    private val unverifiedOutboundManagers = LinkedHashSet<String?>()

    // R22-P1-2 / R24-P2-4 / R32-P1-2 / R36-P2-3: Track locally uninstalled extensions scoped strictly by
    // (owner, extensionId) with monotonic parity-fetch sequence and live manager online confirmation so negative
    // probes or uninstalls on manager A never evict or block manager B!
    private val locallyUninstalledExtensions = HashSet<Pair<String?, String>>()
    private var parityExtensionsSyncSeq: Long = 0L
    private var parityExtensionsCommitSeq: Long = 0L
    private val uninstalledAtParitySeq = HashMap<Pair<String?, String>, Long>()
    private val ownerOnlineByManager = HashMap<String?, Boolean>()
    private var lastLiveConfirmedManagers: Set<String>? = null
    private var extensionOpEventSeq: Long = 0L

    // R21-P2-13 / R28-P2-5: Retain (effectiveManager, SessionKey) scopes whose conversation category mutation failed
    // ambiguously until an authoritative Loaded category read or clean mutation response confirms state!
    private val unverifiedConvCategorySessions = HashSet<Pair<String?, SessionKey>>()

    private enum class GovernanceSection {
        AlwaysGrants,
        Standing,
        TaskTrust,
        Outbound,
        ConversationCategories,
        Skills,
    }

    private var inFlightRefreshManager: String? = null
    private var inFlightRefreshSessionKey: SessionKey? = null
    private var inFlightRefreshDiscoverySeq: Long = 0L
    private var inFlightRefreshManagerEpoch: Long = 0L
    private var inFlightRefreshSessionEpoch: Long = 0L
    private var inFlightRefreshMachineOwner: Pair<Boolean, String?>? = null
    private var inFlightRefreshConversationContradicted: Boolean = false
    private var inFlightRefreshExtOpSeq: Long = 0L
    private var hasInFlightRefresh: Boolean = false

    private val demoAlwaysGrantsBySession = LinkedHashMap<SessionKey, List<AlwaysGrant>>()
    private val demoCategoriesBySession = LinkedHashMap<SessionKey, ConversationCategories>()
    private var demoPrimarySessionKey: SessionKey? = null

    private enum class DirectDenialSection {
        AlwaysGrants,
        Standing,
        TaskTrust,
        Outbound,
        ConversationCategories,
        ExtensionTrust,
    }

    private class AtomicDispatchGate(
        private val lock: Any,
        initial: RequestContext,
        private val validateAndReserveLocked: () -> RequestContext?,
    ) {
        private var committed: RequestContext = initial
        private var invoked: Boolean = false

        fun beforeEnqueueLocked(): Boolean = synchronized(lock) {
            if (invoked) return@synchronized false
            invoked = true
            val next = validateAndReserveLocked() ?: return@synchronized false
            committed = next
            true
        }

        fun committedContext(): RequestContext = synchronized(lock) { committed }
    }

    private data class RequestContext(
        val hubGen: Long,
        val seq: Long,
        val discoverySeq: Long = 0L,
        val scope: CoroutineScope,
        val demoMode: Boolean,
        val manager: String?,
        val effectiveManager: String? = manager,
        val activeSession: Session?,
        val managerApi: AssistantManagement?,
        val defaultApi: AssistantManagement?,
        val wireClient: SpatialGovernanceWireClient?,
        val machineId: String? = null,
        val expectedSkillSource: String? = null,
        val extensionTrustManagerId: String? = null,
        val startPinnedManagerEpoch: Long = 0L,
        val startExtOwnerEpoch: Long = 0L,
        val startExtAuthorityGen: Long = 0L,
        val startExtOpEventSeq: Long = 0L,
        val startParityExtensionsSyncSeq: Long = 0L,
        val startParityExtensionsCommitSeq: Long = 0L,
        val startExtSnapshotVersion: Long = 0L,
        val startExtAuthoritativeVersion: Long = 0L,
        val startAlwaysSnapshotVersion: Long = 0L,
        val startStandingSnapshotVersion: Long = 0L,
        val startTaskTrustSnapshotVersion: Long = 0L,
        val startOutboundSnapshotVersion: Long = 0L,
        val startConvCatSnapshotVersion: Long = 0L,
        val dispatchSeq: Long = 0L,
        val dispatchGate: AtomicDispatchGate? = null,
        val startGovState: SpatialAssistantGovernanceState? = null,
        val startMgrEpochs: Map<String?, Long> = emptyMap(),
        val startSessionEpochs: Map<Pair<String?, SessionKey>, Long> = emptyMap(),
        val startExtTrustEpochs: Map<String?, Long> = emptyMap(),
        val startExtTrustIdEpochs: Map<Pair<String?, String>, Long> = emptyMap(),
        val startSkillsEpochs: Map<String?, Long> = emptyMap(),
        val startStandingSnapshotVersions: Map<String?, Long> = emptyMap(),
        val startStandingDeniedVersions: Map<String?, Long> = emptyMap(),
        val startOutboundSnapshotVersions: Map<String?, Long> = emptyMap(),
        val startConvCatSnapshotVersions: Map<Pair<String?, SessionKey>, Long> = emptyMap(),
        val startSkillDetailSeq: Long = 0L,
    )

    private sealed interface SectionResult<out T> {
        data class Loaded<T>(val value: T) : SectionResult<T>
        data object Unsupported : SectionResult<Nothing>
        data object Forbidden : SectionResult<Nothing>
        data class Refused(val reason: String?) : SectionResult<Nothing>
        data class Failed(val error: Throwable) : SectionResult<Nothing>
    }

    fun clearLocked() {
        refreshSeq++
        lastCommittedExtOwnerSeq = 0L
        invalidatedExtOwnerBySeq = 0L
        needsExtTrustReconcile = false
        extensionTrustSnapshotVersion = 0L
        extensionTrustAuthoritativeVersion = 0L
        defaultManagerDiscovery.clearLocked()
        mutationSeq++
        approvalPollSeq++
        skillDetailSeq++
        ownerConfirmSeq++
        pendingSkillReInspect = null
        managerWriteEpochs.clear()
        sessionWriteEpochs.clear()
        extensionTrustWriteEpochs.clear()
        extensionTrustWriteEpochsById.clear()
        skillsVerifyEpochs.clear()
        skillsVerifyCommittedDetailSeq.clear()
        standingSnapshotVersions.clear()
        standingDeniedVersions.clear()
        standingDeniedAsForbidden.clear()
        standingFetchStartSeq = 0L
        standingCommittedFetchStartSeq.clear()
        standingCommittedRevision.clear()
        outboundSnapshotVersions.clear()
        outboundDeniedAsForbidden.clear()
        outboundFetchStartSeq = 0L
        outboundCommittedFetchStartSeq.clear()
        alwaysSnapshotVersions.clear()
        alwaysFetchStartSeq = 0L
        alwaysCommittedFetchStartSeq.clear()
        latestObservedAlwaysGrants.clear()
        taskTrustSnapshotVersions.clear()
        taskTrustFetchStartSeq = 0L
        taskTrustCommittedFetchStartSeq.clear()
        extTrustFetchStartSeq = 0L
        extTrustCommittedFetchStartSeq.clear()
        convCategorySnapshotVersions.clear()
        convCatFetchStartSeq = 0L
        convCatCommittedFetchStartSeq.clear()
        skillsSnapshotVersions.clear()
        skillsFetchStartSeq = 0L
        skillsCommittedFetchStartSeq.clear()
        loadedManagerEpoch = 0L
        loadedSessionEpoch = 0L
        consumedApprovalIds.clear()
        activeRestartWarnings.clear()
        undeliveredRestartWarnings.clear()
        unverifiedAlwaysResetsByScope.clear()
        unverifiedRevokedAlwaysGrants.clear()
        unverifiedRevokedStandingIds.clear()
        unverifiedRevokedTaskTrustKeys.clear()
        unverifiedOutboundManagers.clear()
        locallyUninstalledExtensions.clear()
        parityExtensionsSyncSeq = 0L
        parityExtensionsCommitSeq = 0L
        uninstalledAtParitySeq.clear()
        ownerOnlineByManager.clear()
        lastLiveConfirmedManagers = null
        extensionOpEventSeq = 0L
        unverifiedConvCategorySessions.clear()
        hasInFlightRefresh = false
        inFlightRefreshManager = null
        inFlightRefreshSessionKey = null
        inFlightRefreshDiscoverySeq = 0L
        inFlightRefreshManagerEpoch = 0L
        inFlightRefreshSessionEpoch = 0L
        inFlightRefreshMachineOwner = null
        inFlightRefreshConversationContradicted = false
        inFlightRefreshExtOpSeq = 0L
        refreshJob?.cancel()
        mutationJob?.cancel()
        approvalPollJob?.cancel()
        skillDetailJob?.cancel()
        ownerConfirmJob?.cancel()
        refreshJob = null
        mutationJob = null
        approvalPollJob = null
        skillDetailJob = null
        ownerConfirmJob = null
        demoAlwaysGrantsBySession.clear()
        demoCategoriesBySession.clear()
        demoPrimarySessionKey = null
    }

    /**
     * Dismisses transient feedback banners ONLY (never erasing retained restart-required warnings,
     * which require explicit scope-fenced acknowledgement via [acknowledgeAlwaysGrantRestartWarning]!).
     */
    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            state.update { cur ->
                cur.copy(
                    assistantGovernance = cur.assistantGovernance.copy(
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
        }
    }

    /**
     * Explicitly acknowledges and clears an active displayed restart-required revocation warning strictly
     * for its originating loaded conversation scope (R19-P1-2 / R34-P2-4). Never clears unrelated pending resets!
     */
    fun acknowledgeAlwaysGrantRestartWarning(
        expectedScope: SpatialGovernanceScopeToken?,
        expectedHubGen: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            val gov = st.assistantGovernance
            val activeSession = st.activeAssistantSession ?: return
            val activeMgr = SpatialAssistantGovernanceModel.normalizeManager(activeSession.manager)
            if (!gov.loaded ||
                !gov.alwaysGrantRestartRequired ||
                gov.loadedManager != activeMgr ||
                gov.loadedSessionKey != activeSession.key ||
                !matchesExpectedScopeLocked(st, expectedScope) ||
                isObsoleteDefaultManagerLocked(st)
            ) {
                return
            }
            val keyScope = RestartWarningScope(
                hubGen = currentGenLocked(),
                effectiveManager = gov.loadedPinnedManager,
                sessionKey = activeSession.key,
            )
            activeRestartWarnings.remove(keyScope)
            undeliveredRestartWarnings.remove(keyScope)
            state.update { cur ->
                val prevGov = cur.assistantGovernance
                val clearRestartNotice = prevGov.feedbackKind == SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevokedRestartRequired
                cur.copy(
                    assistantGovernance = prevGov.copy(
                        alwaysGrantRestartRequired = false,
                        feedbackKind = if (clearRestartNotice) null else prevGov.feedbackKind,
                        feedbackDetail = if (clearRestartNotice) null else prevGov.feedbackDetail,
                    ),
                )
            }
        }
    }

    /**
     * R34-P2-4: Explicitly dismisses a single pending Always-Allow reset-unverified warning for its originating loaded
     * conversation scope without destroying unrelated pending reset hashes or restart-required warnings!
     */
    fun acknowledgeAlwaysGrantResetWarning(
        keyHash: String? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedHubGen: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            val gov = st.assistantGovernance
            val activeSession = st.activeAssistantSession ?: return
            val activeMgr = SpatialAssistantGovernanceModel.normalizeManager(activeSession.manager)
            if (!gov.loaded ||
                !gov.alwaysGrantResetUnverified ||
                gov.loadedManager != activeMgr ||
                gov.loadedSessionKey != activeSession.key ||
                !matchesExpectedScopeLocked(st, expectedScope) ||
                isObsoleteDefaultManagerLocked(st)
            ) {
                return
            }
            val keyScope = RestartWarningScope(
                hubGen = currentGenLocked(),
                effectiveManager = gov.loadedPinnedManager,
                sessionKey = activeSession.key,
            )
            val pendingMap = unverifiedAlwaysResetsByScope[keyScope]
            if (pendingMap != null) {
                // R35-P2-5: Require an exact match for a supplied keyHash (a delayed duplicate Close(A) after A was
                // already dismissed MUST be a no-op and NEVER fall back to dismissing an unrelated pending reset B!).
                val targetHash = if (keyHash != null) {
                    keyHash.takeIf { it in pendingMap }
                } else {
                    gov.alwaysGrantResetBannerHash?.takeIf { it in pendingMap }
                }
                if (targetHash != null) {
                    pendingMap.remove(targetHash)
                }
                if (pendingMap.isEmpty()) {
                    unverifiedAlwaysResetsByScope.remove(keyScope)
                }
            }
            state.update { cur ->
                val prevGov = cur.assistantGovernance
                val grantsVerified = prevGov.alwaysGrantsError == null &&
                    prevGov.alwaysGrantsSupported &&
                    !prevGov.alwaysGrantsForbidden
                val (nextResetUnv, nextBannerHash, nextResetHash) = projectAlwaysResetStateLocked(
                    scope = keyScope,
                    displayedGrants = prevGov.alwaysGrants,
                    grantsVerified = grantsVerified,
                )
                cur.copy(
                    assistantGovernance = prevGov.copy(
                        alwaysGrantResetUnverified = nextResetUnv,
                        alwaysGrantResetBannerHash = nextBannerHash,
                        alwaysGrantResetRetryHash = nextResetHash,
                    ),
                )
            }
        }
    }

    fun selectSkillsFilter(filter: SpatialSkillsFilter, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            state.update { cur ->
                cur.copy(assistantGovernance = cur.assistantGovernance.copy(skillsFilter = filter))
            }
        }
    }

    fun setSkillsQuery(query: String, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            state.update { cur ->
                cur.copy(assistantGovernance = cur.assistantGovernance.copy(skillsQuery = query.take(120)))
            }
        }
    }

    fun closeSkillDetail(
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedMachineId: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_MACHINE_ID,
    ) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            val gov = st.assistantGovernance
            val activeSession = st.activeAssistantSession
            val activeMgr = SpatialAssistantGovernanceModel.normalizeManager(activeSession?.manager)
            val currentMachineId = gov.skills?.machineId?.takeIf(String::isNotBlank)
            if (expectedScope != null && (
                    !gov.loaded ||
                        gov.loadedManager != activeMgr ||
                        gov.loadedSessionKey != activeSession?.key ||
                        !matchesExpectedScopeLocked(st, expectedScope)
                    )
            ) {
                return
            }
            if (isObsoleteDefaultManagerLocked(st)) {
                return
            }
            if (expectedMachineId != SpatialAssistantGovernanceModel.UNSPECIFIED_MACHINE_ID &&
                currentMachineId != expectedMachineId
            ) {
                return
            }
            cancelSkillDetailLocked()
            pendingSkillReInspect = null
            state.update { cur ->
                cur.copy(
                    assistantGovernance = cur.assistantGovernance.copy(
                        selectedSkillName = null,
                        selectedSkillSource = null,
                        selectedSkillFile = SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY,
                        skillInspection = null,
                        skillInspectionLocallyTruncated = false,
                        skillInspectionLoading = false,
                        skillInspectionError = null,
                        skillInspectionErrorDetail = null,
                    ),
                )
            }
        }
    }

    private fun normalizeTombstoneOwner(owner: String?): String? =
        SpatialAssistantGovernanceModel.normalizeManager(owner)

    private fun isLocallyUninstalledLocked(owner: String?, extensionId: String): Boolean =
        (normalizeTombstoneOwner(owner) to extensionId) in locallyUninstalledExtensions

    private fun projectedLocallyUninstalledIdsLocked(owner: String?): Set<String> {
        val normOwner = normalizeTombstoneOwner(owner)
        return locallyUninstalledExtensions.mapNotNullTo(LinkedHashSet()) { (tOwner, id) ->
            if (tOwner == normOwner) id else null
        }
    }

    /**
     * R21-P1-6 / R22-P1-2 / R36-P2-3: Immediately evicts a locally uninstalled extension scoped strictly to its
     * owning manager so delayed negative probes for manager A never evict manager B's trust rows or tombstones!
     */
    fun onExtensionUninstalled(
        extensionId: String,
        expectedHubGen: Long? = null,
        expectedOwner: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER,
        expectedOwnerEpoch: Long? = null,
        expectedExtAuthorityGen: Long? = null,
        expectedExtOpSeq: Long? = null,
        expectedParitySyncSeq: Long? = null,
        expectedParityCommitSeq: Long? = null,
    ) {
        val cleanId = SpatialAssistantGovernanceModel.normalizePathSegmentId(extensionId) ?: return
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val curGov = state.value.assistantGovernance
            val currentDisplayedOwner = normalizeTombstoneOwner(curGov.extensionTrustManagerId)
            val targetOwner = if (expectedOwner == SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER) {
                currentDisplayedOwner
            } else {
                normalizeTombstoneOwner(expectedOwner)
            }
            // R37-P2-6 / R38-P2-5: Fence negative live-installation probes strictly by owner epoch, extensions authority
            // gen, extension-operation sequence, parity fetch seq, AND parity commit seq so an obsolete negative probe
            // after A->B->A or a newer positive parity listing commit can NEVER tombstone or evict a restored extension!
            val hasProbeObservationFence = expectedOwnerEpoch != null ||
                expectedExtAuthorityGen != null ||
                expectedExtOpSeq != null ||
                expectedParitySyncSeq != null ||
                expectedParityCommitSeq != null
            if (hasProbeObservationFence) {
                val observationFresh = currentDisplayedOwner == targetOwner &&
                    (expectedOwnerEpoch == null || curGov.extensionTrustOwnerEpoch == expectedOwnerEpoch) &&
                    (expectedExtAuthorityGen == null || currentExtensionsAuthorityGenLocked() == expectedExtAuthorityGen) &&
                    (expectedExtOpSeq == null || extensionOpEventSeq == expectedExtOpSeq) &&
                    (expectedParitySyncSeq == null || parityExtensionsSyncSeq == expectedParitySyncSeq) &&
                    (expectedParityCommitSeq == null || parityExtensionsCommitSeq == expectedParityCommitSeq)
                if (!observationFresh) return
            }
            val matchesDisplayedOwner = currentDisplayedOwner == targetOwner &&
                (expectedOwnerEpoch == null || curGov.extensionTrustOwnerEpoch == expectedOwnerEpoch)
            bumpExtensionTrustEpochLocked(targetOwner, cleanId)
            parityExtensionsSyncSeq++
            val tombstoneKey = targetOwner to cleanId
            locallyUninstalledExtensions.add(tombstoneKey)
            uninstalledAtParitySeq[tombstoneKey] = parityExtensionsSyncSeq
            if (matchesDisplayedOwner) {
                extensionTrustSnapshotVersion++
                needsExtTrustReconcile = true
                cancelOwnerConfirmationLocked()
                state.update { cur ->
                    val prev = cur.assistantGovernance
                    cur.copy(
                        assistantGovernance = prev.copy(
                            extensionTrusts = prev.extensionTrusts.filterNot { it.extension == cleanId },
                            locallyUninstalledExtensionIds = projectedLocallyUninstalledIdsLocked(prev.extensionTrustManagerId),
                            pendingOwnerConfirmation = null,
                            ownerConfirmationLoading = false,
                        ),
                    )
                }
            }
        }
    }

    /**
     * R34-P1-2 / R35-P2-1 / R35-P2-2 / R36-P2-5 / R36-P2-6: Classifies `extension_operation` pushes strictly by
     * concrete manager BEFORE invalidating extension authority, evicts trust only on `uninstall` + `succeeded`,
     * and returns `true` when a relevant terminal operation requires an authoritative trust reconciliation refresh.
     */
    fun onExtensionOperationEvent(
        operation: persona.core.contracts.api.ExtensionOperation,
        manager: String?,
        expectedHubGen: Long? = null,
        uninstallSuperseded: Boolean = false,
    ): Boolean {
        val cleanId = operation.extension.takeIf(String::isNotBlank)
            ?.let { SpatialAssistantGovernanceModel.normalizePathSegmentId(it) }
        // R35-P2-2: Only a terminal `succeeded` uninstall actually removed the extension and forgot its trust;
        // running/failed/canceled operations invalidate authority for reconciliation WITHOUT evicting configured trust!
        val isUninstallSucceeded = operation.kind.equals("uninstall", ignoreCase = true) &&
            operation.state.equals(persona.core.contracts.api.ExtensionOperation.Succeeded, ignoreCase = true)
        val isNonUninstallSucceeded = !operation.kind.equals("uninstall", ignoreCase = true) &&
            operation.state.equals(persona.core.contracts.api.ExtensionOperation.Succeeded, ignoreCase = true)
        val isTerminalOperation = !operation.active && operation.state.isNotBlank()
        // R61-P2-8: Share canonical timestamp normalization across Market and Governance!
        val opOrderInstant = SpatialAssistantGovernanceModel.parseOperationOrderInstant(
            operation = operation,
            preferCompletionTime = false,
        )
        val nonUninstallCompletionInstant = if (isNonUninstallSucceeded) {
            SpatialAssistantGovernanceModel.parseOperationOrderInstant(
                operation = operation,
                preferCompletionTime = true,
            )
        } else {
            null
        }
        return synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return false
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired ||
                st.workspaceMode == WorkspaceMode.Demo ||
                activeDemoHubLocked() != null
            ) {
                return false
            }
            val hubGen = currentGenLocked()
            // R35-P2-1 / R36-P2-5: Per `ServerEvent.kt:451-455` and `server/internal/hub/bus_broadcast.go:339-345`, an
            // omitted `manager` on ExtensionOperationEvent denotes built-in `"assistant"`, NEVER a wildcard. Classify
            // strictly against the known trust/default owner BEFORE invalidating extensions authority!
            val normEvtMgr = SpatialAssistantGovernanceModel.normalizeManager(manager) ?: BUILTIN_ASSISTANT_MANAGER_ID
            val knownOwner = normalizeTombstoneOwner(st.assistantGovernance.extensionTrustManagerId)
                ?: normalizeTombstoneOwner(defaultManagerDiscovery.observedManagerLocked(hubGen))
            val affectsOwner = if (knownOwner == null) {
                !defaultManagerDiscovery.hasObservedLocked(hubGen) || normEvtMgr == BUILTIN_ASSISTANT_MANAGER_ID
            } else {
                normEvtMgr == knownOwner
            }
            // R60-P2-10 / R61-P2-8: Share non-uninstall completion timestamps & uninstall supersession ordering between
            // Market and Governance so older delayed uninstalls never create tombstones or evict replacement rows!
            if (isNonUninstallSucceeded && cleanId != null && nonUninstallCompletionInstant != null) {
                defaultManagerDiscovery.recordNonUninstallTimestampLocked(hubGen, normEvtMgr, cleanId, nonUninstallCompletionInstant)
                if (manager.isNullOrBlank()) {
                    defaultManagerDiscovery.recordNonUninstallTimestampLocked(hubGen, null, cleanId, nonUninstallCompletionInstant)
                }
            }
            val sharedTimestampSuperseded = isUninstallSucceeded && cleanId != null && (
                defaultManagerDiscovery.isUninstallTimestampSupersededLocked(hubGen, normEvtMgr, cleanId, opOrderInstant) ||
                    (manager.isNullOrBlank() && defaultManagerDiscovery.isUninstallTimestampSupersededLocked(hubGen, null, cleanId, opOrderInstant, exactOwnerOnly = true))
                )
            if (isUninstallSucceeded && (uninstallSuperseded || sharedTimestampSuperseded)) {
                return false
            }
            if (affectsOwner) {
                extensionOpEventSeq++
                lastLiveConfirmedManagers = null
                onInvalidateExtensionsAuthorityLocked()
                needsExtTrustReconcile = true
                cancelOwnerConfirmationLocked()
            }
            if (isUninstallSucceeded && cleanId != null && affectsOwner) {
                val tombstoneOwner = normalizeTombstoneOwner(st.assistantGovernance.extensionTrustManagerId) ?: normEvtMgr
                val tombstoneKey = tombstoneOwner to cleanId
                locallyUninstalledExtensions.add(tombstoneKey)
                uninstalledAtParitySeq[tombstoneKey] = parityExtensionsSyncSeq
                extensionTrustSnapshotVersion++
                bumpExtensionTrustEpochLocked(tombstoneOwner, cleanId)
                state.update { cur ->
                    val prev = cur.assistantGovernance
                    cur.copy(
                        hubParity = cur.hubParity.copy(
                            extensions = cur.hubParity.extensions.filterNot { ext ->
                                ext.id == cleanId &&
                                    (SpatialAssistantGovernanceModel.normalizeManager(ext.manager) ?: BUILTIN_ASSISTANT_MANAGER_ID) == normEvtMgr
                            },
                            extensionsAuthoritative = false,
                        ),
                        assistantGovernance = prev.copy(
                            extensionTrusts = prev.extensionTrusts.filterNot { it.extension == cleanId },
                            locallyUninstalledExtensionIds = projectedLocallyUninstalledIdsLocked(prev.extensionTrustManagerId),
                            pendingOwnerConfirmation = null,
                            ownerConfirmationLoading = false,
                        ),
                    )
                }
            } else if (affectsOwner) {
                state.update { cur ->
                    val prev = cur.assistantGovernance
                    val clearConfirm = prev.pendingOwnerConfirmation != null || prev.ownerConfirmationLoading
                    if (cur.hubParity.extensionsAuthoritative || clearConfirm) {
                        cur.copy(
                            hubParity = if (cur.hubParity.extensionsAuthoritative) {
                                cur.hubParity.copy(extensionsAuthoritative = false)
                            } else {
                                cur.hubParity
                            },
                            assistantGovernance = if (clearConfirm) {
                                prev.copy(pendingOwnerConfirmation = null, ownerConfirmationLoading = false)
                            } else {
                                prev
                            },
                        )
                    } else {
                        cur
                    }
                }
            }
            affectsOwner && isTerminalOperation && (
                st.assistantGovernance.loaded ||
                    st.assistantGovernance.extensionTrustOwnerChecked ||
                    hasInFlightRefresh
                )
        }
    }

    /**
     * R36-P2-6 / R37-P2-8: Schedules a coalesced authoritative governance refresh after relevant terminal extension
     * operations (including during an active first load!) so `needsExtTrustReconcile` clears and removed pack-member
     * trust rows disappear without requiring a manual refresh tap.
     */
    fun refreshForExtensionOperation(expectedHubGen: Long? = null) {
        val shouldRefresh = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired ||
                st.workspaceMode == WorkspaceMode.Demo ||
                activeDemoHubLocked() != null
            ) {
                return
            }
            val gov = st.assistantGovernance
            if (!needsExtTrustReconcile || (!gov.loaded && !gov.extensionTrustOwnerChecked && !hasInFlightRefresh)) {
                return@synchronized false
            }
            val alreadyFreshInFlight = hasInFlightRefresh && inFlightRefreshExtOpSeq >= extensionOpEventSeq
            !alreadyFreshInFlight
        }
        if (shouldRefresh) {
            refresh(expectedHubGen = expectedHubGen, preserveFeedback = true)
        }
    }

    /** Clears local uninstall tracking when an extension is freshly installed or upgraded (R22-P1-2 / R36-P2-3). */
    fun onExtensionInstalledOrUpdated(
        extensionId: String,
        expectedHubGen: Long? = null,
        expectedOwner: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER,
    ) {
        val cleanId = SpatialAssistantGovernanceModel.normalizePathSegmentId(extensionId) ?: return
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val hubGen = currentGenLocked()
            val curOwner = normalizeTombstoneOwner(state.value.assistantGovernance.extensionTrustManagerId)
                ?: normalizeTombstoneOwner(defaultManagerDiscovery.observedManagerLocked(hubGen))
            val targetOwner = if (expectedOwner == SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER) {
                curOwner
            } else {
                normalizeTombstoneOwner(expectedOwner)
            }
            val key = targetOwner to cleanId
            uninstalledAtParitySeq.remove(key)
            if (locallyUninstalledExtensions.remove(key)) {
                state.update { cur ->
                    val prev = cur.assistantGovernance
                    cur.copy(
                        assistantGovernance = prev.copy(
                            locallyUninstalledExtensionIds = projectedLocallyUninstalledIdsLocked(prev.extensionTrustManagerId),
                        ),
                    )
                }
            }
        }
    }

    /**
     * R24-P2-4: Captures the monotonic sequence before an authoritative extensions parity GET starts under [hubStorageLock],
     * fencing tombstones created by uninstalls that happen AFTER the fetch began.
     */
    fun beginAuthoritativeExtensionsParityFetchLocked(expectedHubGen: Long? = null): Long {
        if (!matchesGenLocked(expectedHubGen)) return parityExtensionsSyncSeq
        parityExtensionsSyncSeq++
        return parityExtensionsSyncSeq
    }

    /**
     * R24-P2-4 / R32-P1-2 / R36-P2-3: Clears uninstall tombstones ONLY for (owner, extensionId) entries that a live,
     * owner-specific parity fetch started AFTER the uninstall confirms are installed again on THAT online manager.
     * Caller MUST hold [hubStorageLock].
     */
    fun onAuthoritativeInstalledExtensionsSyncedLocked(
        installedExtensions: List<HubExtension>,
        fetchStartSeq: Long,
        expectedHubGen: Long? = null,
        liveConfirmedManagers: Set<String>? = null,
        liveObsSeq: Long = 0L,
    ) {
        if (!matchesGenLocked(expectedHubGen)) return
        if (liveConfirmedManagers != null) {
            // R38-P2-5: Advance parityExtensionsCommitSeq on every positive live parity commit so delayed negative
            // probes started while this parity fetch was already in flight cannot overwrite the fresher positive listing!
            parityExtensionsCommitSeq++
            defaultManagerDiscovery.recordLiveManagersConfirmedLocked(currentGenLocked(), liveObsSeq)
            lastLiveConfirmedManagers = liveConfirmedManagers
            val trackedKeys = ownerOnlineByManager.keys.filterNotNull()
            trackedKeys.forEach { mgr -> ownerOnlineByManager[mgr] = mgr in liveConfirmedManagers }
            liveConfirmedManagers.forEach { mgr -> ownerOnlineByManager[mgr] = true }
        } else {
            lastLiveConfirmedManagers = null
            onInvalidateExtensionsAuthorityLocked()
        }
        if (locallyUninstalledExtensions.isEmpty() || installedExtensions.isEmpty()) return
        val restored = locallyUninstalledExtensions.filter { key ->
            val (owner, id) = key
            (uninstalledAtParitySeq[key] ?: 0L) <= fetchStartSeq &&
                installedExtensions.any { ext ->
                    ext.id == id &&
                        matchesExtensionOwnerLocked(ext.manager, owner) &&
                        isExtensionManagerLiveConfirmedLocked(ext.manager, owner, liveConfirmedManagers)
                }
        }
        if (restored.isEmpty()) return
        restored.forEach { key ->
            locallyUninstalledExtensions.remove(key)
            uninstalledAtParitySeq.remove(key)
        }
        state.update { cur ->
            val prev = cur.assistantGovernance
            cur.copy(
                assistantGovernance = prev.copy(
                    locallyUninstalledExtensionIds = projectedLocallyUninstalledIdsLocked(prev.extensionTrustManagerId),
                ),
            )
        }
    }

    /**
     * R24-P1-1: Evicts cached extension trust immediately when a peer coordinator (e.g. Models) observes an
     * authoritative `/managers` 403 and invalidates shared discovery under [hubStorageLock].
     */
    fun onExternalDiscoveryForbiddenLocked(expectedHubGen: Long) {
        if (currentGenLocked() != expectedHubGen || state.value.workspaceMode == WorkspaceMode.Unpaired) return
        lastCommittedExtOwnerSeq = maxOf(lastCommittedExtOwnerSeq, refreshSeq)
        extensionTrustSnapshotVersion++
        extensionTrustAuthoritativeVersion++
        invalidatedExtOwnerBySeq = maxOf(invalidatedExtOwnerBySeq, refreshSeq, 1L)
        needsExtTrustReconcile = true
        cancelOwnerConfirmationLocked()
        state.update { cur ->
            val prev = cur.assistantGovernance
            cur.copy(
                assistantGovernance = prev.copy(
                    extensionTrustManagerId = null,
                    extensionTrustOwnerEpoch = 0L,
                    extensionTrusts = emptyList(),
                    extensionTrustDefaultRevision = null,
                    extensionTrustSupportsGrantPatch = false,
                    extensionTrustSupported = true,
                    extensionTrustForbidden = true,
                    extensionTrustSnapshotIncomplete = false,
                    extensionTrustOwnerChecked = false,
                    extensionTrustCheckedDefaultManagerId = null,
                    extensionTrustCheckedOwnerEpoch = 0L,
                    extensionTrustError = null,
                    pendingOwnerConfirmation = null,
                    ownerConfirmationLoading = false,
                ),
            )
        }
    }

    /**
     * R21-P1-7: Marks default-manager ownership unresolved on hub `ManagersEvent` or reconnect so extension-trust
     * and default-assistant writes are immediately blocked until a fresh `GET /api/v1/managers` completes.
     */
    fun onManagersRosterInvalidated(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired ||
                st.workspaceMode == WorkspaceMode.Demo ||
                activeDemoHubLocked() != null
            ) {
                return
            }
            val hubGen = currentGenLocked()
            defaultManagerDiscovery.invalidateOwnershipLocked(hubGen)
            ownerOnlineByManager.clear()
            lastLiveConfirmedManagers = null
            onInvalidateExtensionsAuthorityLocked()
            needsExtTrustReconcile = true
            loadedManagerEpoch = -1L
            cancelOwnerConfirmationLocked()
            state.update { cur ->
                val prev = cur.assistantGovernance
                cur.copy(
                    assistantGovernance = prev.copy(
                        extensionTrustOwnerChecked = false,
                        extensionTrustCheckedDefaultManagerId = null,
                        extensionTrustCheckedOwnerEpoch = 0L,
                        pendingOwnerConfirmation = null,
                        ownerConfirmationLoading = false,
                    ),
                )
            }
        }
    }

    /**
     * R21-P1-7: Revalidates default-manager ownership whenever the Governance section is reopened,
     * ensuring remote default changes on another device cannot be overwritten by stale local owner promotions.
     */
    fun onSectionReopened(expectedHubGen: Long? = null) {
        val shouldRefresh = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            if (demoMode) {
                !st.assistantGovernance.loaded
            } else {
                val hubGen = currentGenLocked()
                defaultManagerDiscovery.invalidateOwnershipLocked(hubGen)
                needsExtTrustReconcile = true
                loadedManagerEpoch = -1L
                cancelOwnerConfirmationLocked()
                state.update { cur ->
                    val prev = cur.assistantGovernance
                    cur.copy(
                        assistantGovernance = prev.copy(
                            extensionTrustOwnerChecked = false,
                            extensionTrustCheckedDefaultManagerId = null,
                            extensionTrustCheckedOwnerEpoch = 0L,
                            pendingOwnerConfirmation = null,
                            ownerConfirmationLoading = false,
                        ),
                    )
                }
                true
            }
        }
        if (shouldRefresh) {
            refresh(expectedHubGen = expectedHubGen)
        }
    }

    /**
     * Reconciles expanded governance state whenever the active assistant manager or conversation changes,
     * including A->B->A bounces where a suspended B refresh must be cancelled immediately when returning to A.
     */
    fun syncScope(expectedHubGen: Long? = null) {
        val shouldRefresh = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            val gov = st.assistantGovernance
            val activeSession = st.activeAssistantSession
            val activeManager = SpatialAssistantGovernanceModel.normalizeManager(activeSession?.manager)
            val epochManagerKey = if (gov.loadedManager == activeManager) gov.loadedPinnedManager else activeManager
            val activeMgrEpoch = managerWriteEpochs[epochManagerKey] ?: 0L
            val activeSessEpoch = activeSession?.key?.let { sessionWriteEpochs[epochManagerKey to it] ?: 0L } ?: 0L
            val hubGen = currentGenLocked()
            val sharedDefault = defaultManagerDiscovery.observedManagerLocked(hubGen)
            val sharedEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
            val extOwnerUnchecked = isObsoleteExtensionTrustOwnerLocked(st) &&
                (!gov.extensionTrustOwnerChecked ||
                    gov.extensionTrustCheckedDefaultManagerId != sharedDefault ||
                    gov.extensionTrustCheckedOwnerEpoch != sharedEpoch)
            val isDemoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            val effectiveMgrForScope = activeManager ?: gov.loadedPinnedManager ?: sharedDefault
            val isDefaultForScope = isEffectiveManagerDefaultLocked(hubGen, activeManager, effectiveMgrForScope)
            val curMachineOwner = sessionMachineOwnerSnapshot(st, activeSession)
            val curConversationContradicted = !isDemoMode &&
                activeSession != null &&
                !isSessionMachineAllowedForManager(
                    st = st,
                    machineId = activeSession.machineId,
                    effectiveManager = effectiveMgrForScope,
                    isDefaultManager = isDefaultForScope,
                )
            // R43-P2-13 / R44-P2-8: Returning to a cached scope (e.g. rapid A -> B -> A while B has not published)
            // whose selected skill inspection was cleared offscreen without content or an error — OR stranded with
            // skillInspectionLoading=true and no live detail job/pending reinspect — must trigger reload!
            val skillInspectionIdleWithoutJob = !gov.skillInspectionLoading ||
                (skillDetailJob?.isActive != true && pendingSkillReInspect == null)
            val strandedSkillInspection = gov.selectedSkillName != null &&
                gov.skillInspection == null &&
                skillInspectionIdleWithoutJob &&
                gov.skillInspectionError == null &&
                gov.skillsSupported &&
                !gov.skillsForbidden &&
                gov.skillsUnavailableReason == null
            val needsLoad = !gov.loaded ||
                gov.loadedManager != activeManager ||
                gov.loadedSessionKey != activeSession?.key ||
                gov.conversationScopeContradicted != curConversationContradicted ||
                loadedManagerEpoch != activeMgrEpoch ||
                loadedSessionEpoch != activeSessEpoch ||
                invalidatedExtOwnerBySeq != 0L ||
                needsExtTrustReconcile ||
                isObsoleteDefaultManagerLocked(st) ||
                extOwnerUnchecked ||
                strandedSkillInspection
            if (needsLoad) {
                // R23-P1-2 / R36-P2-8: Do not cancel an already in-flight refresh for the exact same (manager, session,
                // machine ownership) triggered solely by its own early `/managers` 403 state publication, while
                // immediately replacing any in-flight refresh whose session machine ownership or contradiction changed!
                val sameInFlightStillFresh = hasInFlightRefresh &&
                    inFlightRefreshManager == activeManager &&
                    inFlightRefreshSessionKey == activeSession?.key &&
                    inFlightRefreshDiscoverySeq >= defaultManagerDiscovery.invalidatedAtSeqLocked(hubGen) &&
                    inFlightRefreshDiscoverySeq >= sharedEpoch &&
                    inFlightRefreshManagerEpoch == activeMgrEpoch &&
                    inFlightRefreshSessionEpoch == activeSessEpoch &&
                    inFlightRefreshMachineOwner == curMachineOwner &&
                    inFlightRefreshConversationContradicted == curConversationContradicted &&
                    inFlightRefreshExtOpSeq >= extensionOpEventSeq
                !sameInFlightStillFresh
            } else {
                // R18-P1-2 / R22-P1-6 / R32-P1-3 / R32-P2-5: Deliver any retained restart-required or reset-unverified
                // warnings and unverified revocation markers if returning to an already-loaded conversation!
                val currentRestartScope = activeSession?.key?.let { key ->
                    RestartWarningScope(
                        hubGen = hubGen,
                        effectiveManager = gov.loadedPinnedManager,
                        sessionKey = key,
                    )
                }
                val grantsVerifiedNow = gov.alwaysGrantsError == null &&
                    gov.alwaysGrantsSupported &&
                    !gov.alwaysGrantsForbidden
                val (resetUnverifiedNow, bannerHashNow, retryHashNow) = projectAlwaysResetStateLocked(
                    scope = currentRestartScope,
                    displayedGrants = gov.alwaysGrants,
                    grantsVerified = grantsVerifiedNow,
                )
                val unverifiedAlwaysNow = activeSession?.key?.let { key ->
                    unverifiedRevokedAlwaysGrants[gov.loadedPinnedManager to key]?.toSet()
                }.orEmpty()
                val unverifiedStandingNow = unverifiedRevokedStandingIds[gov.loadedPinnedManager]?.toSet().orEmpty()
                val unverifiedTaskNow = unverifiedRevokedTaskTrustKeys[gov.loadedPinnedManager]?.toSet().orEmpty()
                if (currentRestartScope != null && undeliveredRestartWarnings.remove(currentRestartScope)) {
                    state.update { cur ->
                        val prevGov = cur.assistantGovernance
                        cur.copy(
                            assistantGovernance = prevGov.copy(
                                alwaysGrantRestartRequired = true,
                                alwaysGrantResetUnverified = resetUnverifiedNow,
                                alwaysGrantResetBannerHash = bannerHashNow,
                                alwaysGrantResetRetryHash = retryHashNow,
                                unverifiedAlwaysGrantHashes = unverifiedAlwaysNow,
                                unverifiedStandingIds = unverifiedStandingNow,
                                unverifiedTaskTrustKeys = unverifiedTaskNow,
                                feedbackKind = SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevokedRestartRequired,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = prevGov.feedbackNonce + 1L,
                            ),
                        )
                    }
                } else {
                    val hasWarning = currentRestartScope != null && currentRestartScope in activeRestartWarnings
                    if (hasWarning != gov.alwaysGrantRestartRequired ||
                        resetUnverifiedNow != gov.alwaysGrantResetUnverified ||
                        bannerHashNow != gov.alwaysGrantResetBannerHash ||
                        retryHashNow != gov.alwaysGrantResetRetryHash ||
                        unverifiedAlwaysNow != gov.unverifiedAlwaysGrantHashes ||
                        unverifiedStandingNow != gov.unverifiedStandingIds ||
                        unverifiedTaskNow != gov.unverifiedTaskTrustKeys
                    ) {
                        state.update { cur ->
                            cur.copy(
                                assistantGovernance = cur.assistantGovernance.copy(
                                    alwaysGrantRestartRequired = hasWarning,
                                    alwaysGrantResetUnverified = resetUnverifiedNow,
                                    alwaysGrantResetBannerHash = bannerHashNow,
                                    alwaysGrantResetRetryHash = retryHashNow,
                                    unverifiedAlwaysGrantHashes = unverifiedAlwaysNow,
                                    unverifiedStandingIds = unverifiedStandingNow,
                                    unverifiedTaskTrustKeys = unverifiedTaskNow,
                                ),
                            )
                        }
                    }
                }
                if (hasInFlightRefresh && (
                        inFlightRefreshManager != activeManager ||
                            inFlightRefreshSessionKey != activeSession?.key
                        )
                ) {
                    refreshSeq++
                    hasInFlightRefresh = false
                    inFlightRefreshManager = null
                    inFlightRefreshSessionKey = null
                    refreshJob?.cancel()
                    refreshJob = null
                    if (gov.loading) {
                        state.update { cur ->
                            cur.copy(assistantGovernance = cur.assistantGovernance.copy(loading = false))
                        }
                    }
                }
                false
            }
        }
        if (shouldRefresh) {
            refresh(expectedHubGen = expectedHubGen)
        }
    }

    fun refresh(
        expectedHubGen: Long? = null,
        preserveFeedback: Boolean = false,
    ) {
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            val scope = activeScopeLocked() ?: defaultScope
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantGovernanceModel.normalizeManager(activeSession?.manager)
            val managerApi = if (demoMode) null else resolveApiLocked(hubGen, manager)
            val defaultApi = if (demoMode) null else resolveApiLocked(hubGen, null)
            val wireClient = if (demoMode) null else resolveWireClientLocked(hubGen, managerApi, defaultApi)
            refreshSeq++
            val seq = refreshSeq
            val discoverySeq = defaultManagerDiscovery.nextSeqLocked()
            refreshJob?.cancel()
            hasInFlightRefresh = true
            inFlightRefreshManager = manager
            inFlightRefreshSessionKey = activeSession?.key
            inFlightRefreshDiscoverySeq = discoverySeq
            val startMgrEps = managerWriteEpochs.toMap()
            val startSessEps = sessionWriteEpochs.toMap()
            val initMgrKey = if (st.assistantGovernance.loadedManager == manager) st.assistantGovernance.loadedPinnedManager else manager
            inFlightRefreshManagerEpoch = managerWriteEpochs[initMgrKey] ?: 0L
            inFlightRefreshSessionEpoch = activeSession?.key?.let { sessionWriteEpochs[initMgrKey to it] ?: 0L } ?: 0L
            inFlightRefreshMachineOwner = sessionMachineOwnerSnapshot(st, activeSession)
            val initEffectiveMgr = manager ?: st.assistantGovernance.loadedPinnedManager ?: defaultManagerDiscovery.observedManagerLocked(hubGen)
            inFlightRefreshConversationContradicted = !demoMode &&
                activeSession != null &&
                !isSessionMachineAllowedForManager(
                    st = st,
                    machineId = activeSession.machineId,
                    effectiveManager = initEffectiveMgr,
                    isDefaultManager = isEffectiveManagerDefaultLocked(hubGen, manager, initEffectiveMgr),
                )
            inFlightRefreshExtOpSeq = extensionOpEventSeq
            val startExtAuthVer = extensionTrustAuthoritativeVersion
            val startExtEpochs = extensionTrustWriteEpochs.toMap()
            val startExtIdEpochs = extensionTrustWriteEpochsById.toMap()
            val startSkillsEps = skillsVerifyEpochs.toMap()
            val startStandingSnapVers = standingSnapshotVersions.toMap()
            val startStandingDeniedVers = standingDeniedVersions.toMap()
            val startOutboundSnapVers = outboundSnapshotVersions.toMap()
            val startConvCatSnapVers = convCategorySnapshotVersions.toMap()
            state.update { cur ->
                cur.copy(
                    assistantGovernance = cur.assistantGovernance.copy(
                        hubGeneration = hubGen,
                        loading = true,
                        feedbackKind = if (preserveFeedback) cur.assistantGovernance.feedbackKind else null,
                        feedbackErrorKind = if (preserveFeedback) cur.assistantGovernance.feedbackErrorKind else null,
                        feedbackDetail = if (preserveFeedback) cur.assistantGovernance.feedbackDetail else null,
                    ),
                )
            }
            RequestContext(
                hubGen = hubGen,
                seq = seq,
                discoverySeq = discoverySeq,
                scope = scope,
                demoMode = demoMode,
                manager = manager,
                effectiveManager = manager,
                activeSession = activeSession,
                managerApi = managerApi,
                defaultApi = defaultApi,
                wireClient = wireClient,
                startExtAuthoritativeVersion = startExtAuthVer,
                startMgrEpochs = startMgrEps,
                startSessionEpochs = startSessEps,
                startExtTrustEpochs = startExtEpochs,
                startExtTrustIdEpochs = startExtIdEpochs,
                startSkillsEpochs = startSkillsEps,
                startStandingSnapshotVersions = startStandingSnapVers,
                startStandingDeniedVersions = startStandingDeniedVers,
                startOutboundSnapshotVersions = startOutboundSnapVers,
                startConvCatSnapshotVersions = startConvCatSnapVers,
                startSkillDetailSeq = skillDetailSeq,
            )
        }

        val job = ctx.scope.launch {
            if (ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    val curActive = state.value.activeAssistantSession
                    val curManager = SpatialAssistantGovernanceModel.normalizeManager(curActive?.manager)
                    if (curManager != ctx.manager || curActive?.key != ctx.activeSession?.key) {
                        clearRefreshLoadingLocked()
                        return@synchronized
                    }
                    val targetKey = ctx.activeSession?.key
                    val prev = state.value.assistantGovernance
                    if (demoPrimarySessionKey == null && prev.loadedSessionKey != null) {
                        demoPrimarySessionKey = prev.loadedSessionKey
                        demoAlwaysGrantsBySession.putIfAbsent(prev.loadedSessionKey, prev.alwaysGrants)
                        prev.conversationCategories?.let { demoCategoriesBySession.putIfAbsent(prev.loadedSessionKey, it) }
                    }
                    val nextGrants = if (targetKey == null) {
                        emptyList()
                    } else {
                        demoAlwaysGrantsBySession.getOrPut(targetKey) {
                            if (targetKey == prev.loadedSessionKey) {
                                prev.alwaysGrants
                            } else {
                                SpatialAssistantGovernanceModel.demoAlwaysGrantsForSession(
                                    sessionKey = targetKey,
                                    isPrimary = targetKey == demoPrimarySessionKey,
                                )
                            }
                        }
                    }
                    val nextCats = if (targetKey == null) {
                        null
                    } else {
                        demoCategoriesBySession.getOrPut(targetKey) {
                            if (targetKey == prev.loadedSessionKey && prev.conversationCategories != null) {
                                prev.conversationCategories
                            } else {
                                ConversationCategories(
                                    categories = listOf("health"),
                                    floor = listOf("health"),
                                    removed = emptyList(),
                                )
                            }
                        }
                    }
                    val managerChanged = prev.loadedManager != ctx.manager
                    if (managerChanged) cancelSkillDetailLocked()
                    hasInFlightRefresh = false
                    needsExtTrustReconcile = false
                    loadedManagerEpoch = managerWriteEpochs[ctx.manager] ?: 0L
                    loadedSessionEpoch = targetKey?.let { sessionWriteEpochs[ctx.manager to it] ?: 0L } ?: 0L
                    val demoRestartScope = targetKey?.let {
                        RestartWarningScope(ctx.hubGen, ctx.manager, it)
                    }
                    val demoHasRestartWarning = demoRestartScope != null && demoRestartScope in activeRestartWarnings
                    val demoDeliverRestartWarning = demoRestartScope != null && undeliveredRestartWarnings.remove(demoRestartScope)
                    state.update { cur ->
                        val g = cur.assistantGovernance
                        cur.copy(
                            assistantGovernance = g.copy(
                                hubGeneration = ctx.hubGen,
                                loadedManager = ctx.manager,
                                loadedPinnedManager = ctx.manager,
                                loadedSessionKey = targetKey,
                                loaded = true,
                                loading = false,
                                alwaysGrants = nextGrants,
                                alwaysGrantsError = null,
                                alwaysGrantRestartRequired = demoHasRestartWarning,
                                conversationScopeContradicted = false,
                                outboundStateUnverified = false,
                                conversationCategories = nextCats,
                                feedbackKind = if (demoDeliverRestartWarning) SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevokedRestartRequired else g.feedbackKind,
                                feedbackErrorKind = if (demoDeliverRestartWarning) null else g.feedbackErrorKind,
                                feedbackDetail = if (demoDeliverRestartWarning) null else g.feedbackDetail,
                                feedbackNonce = if (demoDeliverRestartWarning) g.feedbackNonce + 1L else g.feedbackNonce,
                                conversationCategoriesError = null,
                                selectedSkillName = if (managerChanged) null else g.selectedSkillName,
                                selectedSkillSource = if (managerChanged) null else g.selectedSkillSource,
                                selectedSkillFile = if (managerChanged) SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY else g.selectedSkillFile,
                                skillInspection = if (managerChanged) null else g.skillInspection,
                                skillInspectionLocallyTruncated = if (managerChanged) false else g.skillInspectionLocallyTruncated,
                                skillInspectionLoading = if (managerChanged) false else g.skillInspectionLoading,
                                skillInspectionError = if (managerChanged) null else g.skillInspectionError,
                                skillInspectionErrorDetail = if (managerChanged) null else g.skillInspectionErrorDetail,
                            ),
                        )
                    }
                }
                return@launch
            }

            val managerApi = ctx.managerApi
            val wireClient = ctx.wireClient
            if (managerApi == null || wireClient == null) {
                finishRefreshError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null, preserveFeedback)
                return@launch
            }

            try {
                // P1-3: When activeSession is null (ctx.manager == null), resolve and pin the concrete default
                // manager ID up front so subsequent manager-scoped revocations can never drift onto another manager
                // if the hub's default manager changes!
                val resolvedDefaultForNull: String?
                val effectiveManager: String?
                val effectiveManagerApi: AssistantManagement
                val startMgrEpoch: Long
                val startSessEpoch: Long
                val startSkillsEpoch: Long
                var selfExtOwnerAuthVer: Long? = null
                if (ctx.manager == null) {
                    val statusObsSeq = synchronized(hubStorageLock) {
                        defaultManagerDiscovery.nextLiveObservationSeqLocked(ctx.hubGen)
                    }
                    val status = try {
                        wireClient.defaultManagerStatus()
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (e: Throwable) {
                        // R23-P1-2: Commit authoritative /managers 403 immediately even on default-manager refresh!
                        if (SpatialAssistantGovernanceModel.httpStatusOf(e) == 403) {
                            commitDiscoveryForbiddenLocked(ctx)
                        }
                        throw e
                    }
                    resolvedDefaultForNull = status.id
                    // R38-P2-12: Record live per-manager `assistant_segments` flags monotonically!
                    if (status.segmentsByManager.isNotEmpty()) {
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == ctx.hubGen) {
                                defaultManagerDiscovery.recordManagerSegmentsLocked(
                                    currentHubGen = ctx.hubGen,
                                    discoverySeq = ctx.discoverySeq,
                                    segmentsByManager = status.segmentsByManager,
                                )
                            }
                        }
                    }
                    // R34-P2-3 / R35-P2-4: Update ownerOnlineByManager / authority ONLY inside commitDiscoveredExtOwnerLocked
                    // AFTER discovery-order & shared live-observation-order verification!
                    commitDiscoveredExtOwnerLocked(
                        ctx = ctx,
                        discoveredOwner = resolvedDefaultForNull,
                        defaultOnline = status.online,
                        liveObsSeq = statusObsSeq,
                    )?.let { selfExtOwnerAuthVer = it }
                    effectiveManager = resolvedDefaultForNull
                    effectiveManagerApi = synchronized(hubStorageLock) {
                        if (effectiveManager != null) {
                            resolveApiLocked(ctx.hubGen, effectiveManager) ?: managerApi
                        } else {
                            managerApi
                        }
                    }
                } else {
                    resolvedDefaultForNull = null
                    effectiveManager = ctx.manager
                    effectiveManagerApi = managerApi
                }
                startMgrEpoch = ctx.startMgrEpochs[effectiveManager] ?: 0L
                startSessEpoch = ctx.activeSession?.key?.let { ctx.startSessionEpochs[effectiveManager to it] ?: 0L } ?: 0L
                startSkillsEpoch = ctx.startSkillsEpochs[effectiveManager] ?: 0L
                // R34-P2-6 / R36-P2-7: Do NOT send conversation-specific reads (alwaysGrants / conversationCategories) to a
                // manager contradicted by the active conversation's machine ownership, using the SAME concrete default-owner
                // determination across refresh, syncScope, dispatch, and UI!
                val sessionMachineContradictsManager = ctx.activeSession != null && !synchronized(hubStorageLock) {
                    val isDefaultNow = isEffectiveManagerDefaultLocked(ctx.hubGen, ctx.manager, effectiveManager)
                    val contradicted = !isSessionMachineAllowedForManager(
                        st = state.value,
                        machineId = ctx.activeSession.machineId,
                        effectiveManager = effectiveManager,
                        isDefaultManager = isDefaultNow,
                    )
                    if (isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) {
                        inFlightRefreshMachineOwner = sessionMachineOwnerSnapshot(state.value, ctx.activeSession)
                        inFlightRefreshConversationContradicted = contradicted
                    }
                    !contradicted
                }

                var selfSkillsVerifyEpoch: Long? = null
                var selfSkillsSnapVersion: Long? = null
                var selfAlwaysSnapVersion: Long? = null
                var selfTaskTrustSnapVersion: Long? = null
                var selfStandingSnapVersion: Long? = null
                var selfOutboundSnapVersion: Long? = null
                var selfConvCatSnapVersion: Long? = null
                var standingStartSnapVerLocal = 0L
                var standingStartDeniedVerLocal = 0L
                var standingFetchStartSeqLocal = 0L
                var alwaysStartSnapVerLocal = 0L
                var alwaysFetchStartSeqLocal = 0L
                var taskTrustStartSnapVerLocal = 0L
                var taskTrustFetchStartSeqLocal = 0L
                var outboundStartSnapVerLocal = 0L
                var outboundFetchStartSeqLocal = 0L
                var convCatStartSnapVerLocal = 0L
                var convCatFetchStartSeqLocal = 0L
                var skillsStartSnapVerLocal = 0L
                var skillsFetchStartSeqLocal = 0L
                val bundle = coroutineScope {
                    val alwaysDeferred = async {
                        val key = ctx.activeSession?.key
                        if (key == null || sessionMachineContradictsManager) {
                            null
                        } else {
                            // P2-1 / R21-P1-1 / R30-P1-6 / R31-P2-5: Capture snapshot version & causal fetch-start seq right before wire dispatch!
                            val (alwaysStartSnap, alwaysSeq) = synchronized(hubStorageLock) {
                                (alwaysSnapshotVersions[effectiveManager to key] ?: 0L) to nextAlwaysFetchStartSeqLocked()
                            }
                            alwaysStartSnapVerLocal = alwaysStartSnap
                            alwaysFetchStartSeqLocal = alwaysSeq
                            fetchSection { wireClient.alwaysGrants(effectiveManager, key.sessionId) }.also { res ->
                                if (res is SectionResult.Loaded) {
                                    recordImmediateAlwaysGrantsObservation(
                                        ctx = ctx,
                                        effectiveManager = effectiveManager,
                                        key = key,
                                        alwaysStartSnapVer = alwaysStartSnap,
                                        alwaysFetchStartSeq = alwaysSeq,
                                        grants = res.value,
                                    )
                                }
                                selfAlwaysSnapVersion = commitImmediateSectionRestrictionIfNeeded(
                                    ctx = ctx,
                                    effectiveManager = effectiveManager,
                                    section = GovernanceSection.AlwaysGrants,
                                    result = res,
                                    alwaysStartSnapVer = alwaysStartSnap,
                                    alwaysFetchStartSeq = alwaysSeq,
                                )
                            }
                        }
                    }
                    val standingDeferred = async {
                        // R29-P1-5 / R31-P2-4: Capture standing snapshot/denial versions & causal fetch-start seq right before wire dispatch!
                        val (standStartSnap, standStartDenied, standFetchSeq) = synchronized(hubStorageLock) {
                            Triple(
                                standingSnapshotVersions[effectiveManager] ?: 0L,
                                standingDeniedVersions[effectiveManager] ?: 0L,
                                nextStandingFetchStartSeqLocked(),
                            )
                        }
                        standingStartSnapVerLocal = standStartSnap
                        standingStartDeniedVerLocal = standStartDenied
                        standingFetchStartSeqLocal = standFetchSeq
                        fetchSection {
                            val useLiveWireStanding = assistantManagementOverride == null ||
                                assistantManagementOverride is HttpAssistantManagement
                            val validatedStanding = if (useLiveWireStanding) {
                                wireClient.standingAuthorizations(effectiveManager)
                            } else {
                                null
                            }
                            validatedStanding ?: effectiveManagerApi.standingAuthorizations()
                        }.also { res ->
                            selfStandingSnapVersion = commitImmediateSectionRestrictionIfNeeded(
                                ctx = ctx,
                                effectiveManager = effectiveManager,
                                section = GovernanceSection.Standing,
                                result = res,
                                standingStartSnapVer = standStartSnap,
                                standingFetchStartSeq = standFetchSeq,
                            )
                        }
                    }
                    val taskTrustDeferred = async {
                        // P2-2 / R21-P1-1 / R30-P1-6 / R31-P2-5: Capture snapshot version & causal fetch-start seq right before wire dispatch!
                        val (taskStartSnap, taskSeq) = synchronized(hubStorageLock) {
                            (taskTrustSnapshotVersions[effectiveManager] ?: 0L) to nextTaskTrustFetchStartSeqLocked()
                        }
                        taskTrustStartSnapVerLocal = taskStartSnap
                        taskTrustFetchStartSeqLocal = taskSeq
                        fetchSection { wireClient.taskTrust(effectiveManager) }.also { res ->
                            selfTaskTrustSnapVersion = commitImmediateSectionRestrictionIfNeeded(
                                ctx = ctx,
                                effectiveManager = effectiveManager,
                                section = GovernanceSection.TaskTrust,
                                result = res,
                                taskTrustStartSnapVer = taskStartSnap,
                                taskTrustFetchStartSeq = taskSeq,
                            )
                        }
                    }
                    val outboundDeferred = async {
                        // P2-2 / R21-P1-1 / R24-P1-4 / R28-P1-1 / R29-P1-1: Capture BOTH outbound snapshot version and
                        // causal fetch-start seq inside this child immediately before wire dispatch!
                        val (outStartSnap, fetchStartSeq) = synchronized(hubStorageLock) {
                            (outboundSnapshotVersions[effectiveManager] ?: 0L) to nextOutboundFetchStartSeqLocked()
                        }
                        outboundStartSnapVerLocal = outStartSnap
                        outboundFetchStartSeqLocal = fetchStartSeq
                        fetchSection { wireClient.outboundMessages(effectiveManager) }.also { res ->
                            selfOutboundSnapVersion = commitImmediateSectionRestrictionIfNeeded(
                                ctx = ctx,
                                effectiveManager = effectiveManager,
                                section = GovernanceSection.Outbound,
                                result = res,
                                outboundStartSnapVer = outStartSnap,
                                outboundFetchStartSeq = fetchStartSeq,
                            )
                        }
                    }
                    val convCatsDeferred = async {
                        val key = ctx.activeSession?.key
                        if (key == null || sessionMachineContradictsManager) {
                            null
                        } else {
                            // R31-P1-2 / R31-P2-5: Capture category snapshot version & causal fetch-start seq right before wire dispatch!
                            val (catStartSnap, catFetchSeq) = synchronized(hubStorageLock) {
                                (convCategorySnapshotVersions[effectiveManager to key] ?: 0L) to nextConvCatFetchStartSeqLocked()
                            }
                            convCatStartSnapVerLocal = catStartSnap
                            convCatFetchStartSeqLocal = catFetchSeq
                            fetchSection {
                                if ((assistantManagementOverride == null || assistantManagementOverride is HttpAssistantManagement) &&
                                    wireClient is OkHttpSpatialGovernanceWireClient
                                ) {
                                    wireClient.conversationCategories(effectiveManager, key.sessionId)
                                } else {
                                    effectiveManagerApi.conversationCategories(key)
                                }
                            }.also { res ->
                                selfConvCatSnapVersion = commitImmediateSectionRestrictionIfNeeded(
                                    ctx = ctx,
                                    effectiveManager = effectiveManager,
                                    section = GovernanceSection.ConversationCategories,
                                    result = res,
                                    convCatStartSnapVer = catStartSnap,
                                    convCatFetchStartSeq = catFetchSeq,
                                )
                            }
                        }
                    }
                    val extensionTrustDeferred = async {
                        val rawFetch = if (ctx.manager == null) {
                            val (extFetchSeq, startExtOpSeq) = synchronized(hubStorageLock) {
                                nextExtTrustFetchStartSeqLocked() to extensionOpEventSeq
                            }
                            ExtTrustFetch(
                                discoveredOwner = resolvedDefaultForNull,
                                ownerResolved = true,
                                result = fetchSection { wireClient.extensionTrustSnapshotFor(resolvedDefaultForNull) },
                                fetchStartSeq = extFetchSeq,
                                startExtOpEventSeq = startExtOpSeq,
                            )
                        } else {
                            val extStatusObsSeq = synchronized(hubStorageLock) {
                                defaultManagerDiscovery.nextLiveObservationSeqLocked(ctx.hubGen)
                            }
                            when (val ownerRes = fetchSection { wireClient.defaultManagerStatus() }) {
                                is SectionResult.Loaded -> {
                                    val st = ownerRes.value
                                    // R38-P2-12: Record live per-manager `assistant_segments` flags monotonically!
                                    if (st.segmentsByManager.isNotEmpty()) {
                                        synchronized(hubStorageLock) {
                                            if (currentGenLocked() == ctx.hubGen) {
                                                defaultManagerDiscovery.recordManagerSegmentsLocked(
                                                    currentHubGen = ctx.hubGen,
                                                    discoverySeq = ctx.discoverySeq,
                                                    segmentsByManager = st.segmentsByManager,
                                                )
                                            }
                                        }
                                    }
                                    // R34-P2-3 / R35-P2-4: Commit online status strictly after discovery & shared observation ordering!
                                    commitDiscoveredExtOwnerLocked(
                                        ctx = ctx,
                                        discoveredOwner = st.id,
                                        defaultOnline = st.online,
                                        liveObsSeq = extStatusObsSeq,
                                    )?.let { selfExtOwnerAuthVer = it }
                                    val (extFetchSeq, startExtOpSeq) = synchronized(hubStorageLock) {
                                        nextExtTrustFetchStartSeqLocked() to extensionOpEventSeq
                                    }
                                    ExtTrustFetch(
                                        discoveredOwner = st.id,
                                        ownerResolved = true,
                                        result = fetchSection { wireClient.extensionTrustSnapshotFor(st.id) },
                                        fetchStartSeq = extFetchSeq,
                                        startExtOpEventSeq = startExtOpSeq,
                                    )
                                }
                                SectionResult.Unsupported -> {
                                    commitDiscoveredExtOwnerLocked(
                                        ctx = ctx,
                                        discoveredOwner = null,
                                        defaultOnline = false,
                                        liveObsSeq = extStatusObsSeq,
                                    )?.let { selfExtOwnerAuthVer = it }
                                    val (extFetchSeq, startExtOpSeq) = synchronized(hubStorageLock) {
                                        nextExtTrustFetchStartSeqLocked() to extensionOpEventSeq
                                    }
                                    ExtTrustFetch(
                                        discoveredOwner = null,
                                        ownerResolved = true,
                                        result = fetchSection { wireClient.extensionTrustSnapshotFor(null) },
                                        fetchStartSeq = extFetchSeq,
                                        startExtOpEventSeq = startExtOpSeq,
                                    )
                                }
                                SectionResult.Forbidden -> {
                                    // R23-P1-2: Commit authoritative /managers 403 immediately so cancelling sibling
                                    // requests never leaves stale trust writable!
                                    val committedForb = commitDiscoveryForbiddenLocked(ctx)
                                    val curOpSeq = synchronized(hubStorageLock) { extensionOpEventSeq }
                                    ExtTrustFetch(
                                        discoveredOwner = null,
                                        ownerResolved = false,
                                        result = SectionResult.Forbidden,
                                        discoveryAccepted = committedForb,
                                        committedEarly = committedForb,
                                        startExtOpEventSeq = curOpSeq,
                                    )
                                }
                                is SectionResult.Refused -> {
                                    val curOpSeq = synchronized(hubStorageLock) { extensionOpEventSeq }
                                    ExtTrustFetch(null, false, ownerRes, startExtOpEventSeq = curOpSeq)
                                }
                                is SectionResult.Failed -> {
                                    val curOpSeq = synchronized(hubStorageLock) { extensionOpEventSeq }
                                    ExtTrustFetch(null, false, ownerRes, startExtOpEventSeq = curOpSeq)
                                }
                            }
                        }
                        // P1-1 / P2-1 / R28-P2-6: Commit discovered default extension-trust owner/snapshot under
                        // hubGen + monotonic sequence + authoritative-version fence so stale null/Unsupported never overwrites direct 403!
                        val (accepted, committedEarly) = if (rawFetch.ownerResolved) {
                            commitDiscoveredExtSnapshotLocked(
                                ctx = ctx,
                                extFetch = rawFetch,
                                expectedExtAuthVer = selfExtOwnerAuthVer ?: ctx.startExtAuthoritativeVersion,
                            )
                        } else {
                            rawFetch.discoveryAccepted to rawFetch.committedEarly
                        }
                        rawFetch.copy(discoveryAccepted = accepted, committedEarly = committedEarly)
                    }
                    val skillsDeferred = async {
                        // P2-1 / R21-P1-1 / R23-P1-1 / R32-P2-3: Capture causal snapshot version & fetch-start seq right before
                        // dispatch so a cancelled older skills 403/Unsupported can NEVER erase a newer accessible skills catalog!
                        val (skillsStartSnap, skillsSeq) = synchronized(hubStorageLock) {
                            (skillsSnapshotVersions[effectiveManager] ?: 0L) to nextSkillsFetchStartSeqLocked()
                        }
                        skillsStartSnapVerLocal = skillsStartSnap
                        skillsFetchStartSeqLocal = skillsSeq
                        fetchSection { wireClient.skills(effectiveManager) }.also { res ->
                            val committedEpoch = commitImmediateSectionRestrictionIfNeeded(
                                ctx = ctx,
                                effectiveManager = effectiveManager,
                                section = GovernanceSection.Skills,
                                result = res,
                                skillsStartSnapVer = skillsStartSnap,
                                skillsFetchStartSeq = skillsSeq,
                            )
                            if (committedEpoch != null) {
                                selfSkillsVerifyEpoch = committedEpoch
                                selfSkillsSnapVersion = synchronized(hubStorageLock) {
                                    skillsSnapshotVersions[effectiveManager] ?: 0L
                                }
                            }
                        }
                    }
                    RefreshBundle(
                        alwaysGrants = alwaysDeferred.await(),
                        standing = standingDeferred.await(),
                        taskTrust = taskTrustDeferred.await(),
                        outbound = outboundDeferred.await(),
                        conversationCategories = convCatsDeferred.await(),
                        extensionTrust = extensionTrustDeferred.await(),
                        skills = skillsDeferred.await(),
                    )
                }

                var needsFollowUpRefresh = false
                var reInspectAfterRefresh: Triple<String, String, String?>? = null
                var reInspectReservedSeq: Long? = null
                synchronized(hubStorageLock) {
                    if (!isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    hasInFlightRefresh = false
                    // P1-1 / P1-3: Fence against A->B->A bounce where active session moved before this refresh finished.
                    // Still adopt any newly discovered hub default extension-trust owner before returning so returning
                    // to the original conversation never leaves the old owner's cached grants writable!
                    val curActiveSession = state.value.activeAssistantSession
                    val curActiveManager = SpatialAssistantGovernanceModel.normalizeManager(curActiveSession?.manager)
                    val extFetch = bundle.extensionTrust
                    val loadedExtSnap = (extFetch.result as? SectionResult.Loaded)?.value
                    // P2-4: Key write-epoch check on discoveredOwner even for Loaded(null) so an older 404/405
                    // never clears a newer same-owner write!
                    val snapExtOwner = loadedExtSnap?.managerId ?: extFetch.discoveredOwner
                    val snapExtOwnerMutated = extFetch.ownerResolved &&
                        (extensionTrustWriteEpochs[snapExtOwner] ?: 0L) != (ctx.startExtTrustEpochs[snapExtOwner] ?: 0L)
                    // P2-1 / P2-2: Check shared default discovery AND owner-epoch acceptance BEFORE early-exit
                    // session-mismatch publication so an older A snapshot after A -> B -> A can never publish!
                    val sharedObserved = defaultManagerDiscovery.hasObservedLocked(ctx.hubGen)
                    val sharedInvalidated = defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
                    val sharedDefault = defaultManagerDiscovery.observedManagerLocked(ctx.hubGen)
                    val sharedEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
                    // R22-P1-7: Distinguish superseded discovery (a NEW invalidation happened after this refresh started)
                    // from failed discovery (this refresh's own /managers call returned 403/503/malformed) so persistent
                    // discovery failures never cause an unbounded refresh loop!
                    val discoverySupersededByInvalidation = sharedInvalidated &&
                        defaultManagerDiscovery.invalidatedAtSeqLocked(ctx.hubGen) > ctx.discoverySeq
                    val extMatchesShared = !discoverySupersededByInvalidation &&
                        extFetch.discoveryAccepted && (
                        (!extFetch.ownerResolved && (!sharedObserved || sharedEpoch <= ctx.discoverySeq)) || (
                            extFetch.ownerResolved && !sharedInvalidated && (
                                !sharedObserved || (
                                    defaultManagerDiscovery.matchesCurrentOwnerEpochLocked(
                                        ctx.hubGen,
                                        ctx.discoverySeq,
                                        extFetch.discoveredOwner,
                                    )
                                )
                            )
                        )
                    )
                    val defaultMatchesShared = ctx.manager != null || (
                        !sharedInvalidated && (
                            !sharedObserved ||
                                defaultManagerDiscovery.matchesCurrentOwnerEpochLocked(
                                    ctx.hubGen,
                                    ctx.discoverySeq,
                                    effectiveManager,
                                )
                            )
                        )
                    // R31-P2-4: Compare committed fetch-start sequence for Standing in refresh while retaining denial fence!
                    val expectedStandingSnapVer = selfStandingSnapVersion ?: standingStartSnapVerLocal
                    val standingSnapRawAdvanced = (standingSnapshotVersions[effectiveManager] ?: 0L) != expectedStandingSnapVer
                    val standingNewerCommitted = standingFetchStartSeqLocal <= 0L ||
                        (standingCommittedFetchStartSeq[effectiveManager] ?: 0L) > standingFetchStartSeqLocal
                    val standingDeniedSinceStart = selfStandingSnapVersion == null &&
                        (standingDeniedVersions[effectiveManager] ?: 0L) != standingStartDeniedVerLocal
                    val standingSnapAdvancedSinceStart = standingSnapRawAdvanced &&
                        (standingNewerCommitted || standingDeniedSinceStart)
                    val expectedOutboundSnapVer = selfOutboundSnapVersion ?: outboundStartSnapVerLocal
                    val outboundSnapAdvancedSinceStart = (outboundSnapshotVersions[effectiveManager] ?: 0L) != expectedOutboundSnapVer
                    // R31-P1-2 / R31-P2-5: Causal fetch-start supersession for AlwaysGrants, TaskTrust, and ConversationCategories!
                    val expectedAlwaysSnapVer = selfAlwaysSnapVersion ?: alwaysStartSnapVerLocal
                    val alwaysSnapRawAdvanced = ctx.activeSession?.key?.let { k ->
                        (alwaysSnapshotVersions[effectiveManager to k] ?: 0L) != expectedAlwaysSnapVer
                    } == true
                    val alwaysNewerCommitted = ctx.activeSession?.key?.let { k ->
                        alwaysFetchStartSeqLocal <= 0L ||
                            (alwaysCommittedFetchStartSeq[effectiveManager to k] ?: 0L) > alwaysFetchStartSeqLocal
                    } == true
                    val alwaysSnapAdvancedSinceStart = alwaysSnapRawAdvanced && alwaysNewerCommitted
                    val expectedTaskTrustSnapVer = selfTaskTrustSnapVersion ?: taskTrustStartSnapVerLocal
                    val taskTrustSnapRawAdvanced = (taskTrustSnapshotVersions[effectiveManager] ?: 0L) != expectedTaskTrustSnapVer
                    val taskTrustNewerCommitted = taskTrustFetchStartSeqLocal <= 0L ||
                        (taskTrustCommittedFetchStartSeq[effectiveManager] ?: 0L) > taskTrustFetchStartSeqLocal
                    val taskTrustSnapAdvancedSinceStart = taskTrustSnapRawAdvanced && taskTrustNewerCommitted
                    val expectedConvCatSnapVer = selfConvCatSnapVersion ?: convCatStartSnapVerLocal
                    val convCatSnapRawAdvanced = ctx.activeSession?.key?.let { k ->
                        (convCategorySnapshotVersions[effectiveManager to k] ?: 0L) != expectedConvCatSnapVer
                    } == true
                    val convCatNewerCommitted = ctx.activeSession?.key?.let { k ->
                        convCatFetchStartSeqLocal <= 0L ||
                            (convCatCommittedFetchStartSeq[effectiveManager to k] ?: 0L) > convCatFetchStartSeqLocal
                    } == true
                    val convCatSnapAdvancedSinceStart = convCatSnapRawAdvanced && convCatNewerCommitted
                    // R32-P2-3: Causal fetch-start supersession for Skills!
                    val expectedSkillsSnapVer = selfSkillsSnapVersion ?: skillsStartSnapVerLocal
                    val skillsSnapRawAdvanced = (skillsSnapshotVersions[effectiveManager] ?: 0L) != expectedSkillsSnapVer
                    val skillsNewerCommitted = skillsFetchStartSeqLocal <= 0L ||
                        (skillsCommittedFetchStartSeq[effectiveManager] ?: 0L) > skillsFetchStartSeqLocal
                    val skillsSnapAdvancedSinceStart = skillsSnapRawAdvanced && skillsNewerCommitted
                    val expectedExtAuthVer = selfExtOwnerAuthVer ?: ctx.startExtAuthoritativeVersion
                    val extAuthAdvancedSinceStart = !extFetch.committedEarly && extensionTrustAuthoritativeVersion != expectedExtAuthVer
                    val nextPinnedEpoch = if (ctx.manager == null) sharedEpoch else 0L
                    if (curActiveManager != ctx.manager || curActiveSession?.key != ctx.activeSession?.key) {
                        // P2-4 / R22-P1-4 / R26-P1-4 / R27-P2-3: Match manager-wide restrictions by concrete manager identity and
                        // respect standing/outbound/category snapshot ordering so older refresh 403s never erase newer state!
                        val prevLoaded = state.value.assistantGovernance
                        val cachedConcreteMatches = matchesCachedConcreteManagerLocked(
                            cur = state.value,
                            reqManager = ctx.manager,
                            effectiveManager = effectiveManager,
                            reqPinnedEpoch = nextPinnedEpoch,
                        )
                        if (cachedConcreteMatches) {
                            loadedManagerEpoch = -1L
                            if (prevLoaded.loadedSessionKey == ctx.activeSession?.key) {
                                loadedSessionEpoch = -1L
                            }
                            if (defaultMatchesShared) {
                                applyDefinitiveSectionRestrictionsLocked(
                                    bundle = bundle,
                                    effectiveManager = effectiveManager,
                                    sameSession = prevLoaded.loadedSessionKey == ctx.activeSession?.key,
                                    sessionKey = ctx.activeSession?.key,
                                    alwaysSuperseded = alwaysSnapAdvancedSinceStart,
                                    standingSuperseded = standingSnapAdvancedSinceStart,
                                    taskTrustSuperseded = taskTrustSnapAdvancedSinceStart,
                                    outboundSuperseded = outboundSnapAdvancedSinceStart,
                                    convCatsSuperseded = convCatSnapAdvancedSinceStart,
                                    skillsSuperseded = skillsSnapAdvancedSinceStart,
                                    standingFetchStartSeq = standingFetchStartSeqLocal,
                                    outboundFetchStartSeq = outboundFetchStartSeqLocal,
                                    alwaysFetchStartSeq = alwaysFetchStartSeqLocal,
                                    taskTrustFetchStartSeq = taskTrustFetchStartSeqLocal,
                                    convCatFetchStartSeq = convCatFetchStartSeqLocal,
                                    skillsFetchStartSeq = skillsFetchStartSeqLocal,
                                )
                            }
                        }
                        if (extMatchesShared) {
                            val isDefinitiveRestriction = extFetch.result is SectionResult.Forbidden ||
                                extFetch.result is SectionResult.Unsupported ||
                                (extFetch.result is SectionResult.Loaded && loadedExtSnap == null)
                            applyDiscoveredExtTrustOwnerLocked(
                                extFetch = extFetch,
                                loadedExtSnap = loadedExtSnap,
                                snapExtOwnerMutated = snapExtOwnerMutated,
                                ownerEpoch = sharedEpoch,
                                forceForSameOwner = isDefinitiveRestriction && !extFetch.committedEarly && !extAuthAdvancedSinceStart,
                            )
                        }
                        clearRefreshLoadingLocked()
                        return@synchronized
                    }
                    if (!defaultMatchesShared || !extMatchesShared) {
                        // P2-2: Discarding the entire refresh bundle must invalidate BOTH epochs so a partial
                        // failure on the follow-up refresh never suppresses retries on any section!
                        loadedManagerEpoch = -1L
                        loadedSessionEpoch = -1L
                        // R20-P1-1 / R21-P1-1 / R22-P1-4 / R26-P1-4 / R27-P2-3: Commit definitive restrictions respecting snapshot ordering!
                        val prevLoaded = state.value.assistantGovernance
                        if (defaultMatchesShared &&
                            matchesCachedConcreteManagerLocked(state.value, ctx.manager, effectiveManager, nextPinnedEpoch)
                        ) {
                            applyDefinitiveSectionRestrictionsLocked(
                                bundle = bundle,
                                effectiveManager = effectiveManager,
                                sameSession = prevLoaded.loadedSessionKey == ctx.activeSession?.key,
                                sessionKey = ctx.activeSession?.key,
                                alwaysSuperseded = alwaysSnapAdvancedSinceStart,
                                standingSuperseded = standingSnapAdvancedSinceStart,
                                taskTrustSuperseded = taskTrustSnapAdvancedSinceStart,
                                outboundSuperseded = outboundSnapAdvancedSinceStart,
                                convCatsSuperseded = convCatSnapAdvancedSinceStart,
                                skillsSuperseded = skillsSnapAdvancedSinceStart,
                                standingFetchStartSeq = standingFetchStartSeqLocal,
                                outboundFetchStartSeq = outboundFetchStartSeqLocal,
                                alwaysFetchStartSeq = alwaysFetchStartSeqLocal,
                                taskTrustFetchStartSeq = taskTrustFetchStartSeqLocal,
                                convCatFetchStartSeq = convCatFetchStartSeqLocal,
                                skillsFetchStartSeq = skillsFetchStartSeqLocal,
                            )
                        }
                        needsExtTrustReconcile = true
                        needsFollowUpRefresh = true
                        return@synchronized
                    }
                    // P1-1 / P1-3 / P2-2 / P2-3 / P2-4 / R28-P2-5: Any overlapping manager, session, or extension-trust mutation
                    // during a refresh discards the whole bundle, so invalidate BOTH loaded epochs and schedule a
                    // clean follow-up refresh!
                    val currentMgrEpoch = managerWriteEpochs[effectiveManager] ?: 0L
                    val currentSessEpoch = ctx.activeSession?.key?.let { sessionWriteEpochs[effectiveManager to it] ?: 0L } ?: 0L
                    val currentSkillsEpoch = skillsVerifyEpochs[effectiveManager] ?: 0L
                    val expectedSkillsEpoch = selfSkillsVerifyEpoch ?: startSkillsEpoch
                    val managerMutatedSinceStart = currentMgrEpoch != startMgrEpoch
                    val sessionMutatedSinceStart = currentSessEpoch != startSessEpoch
                    // R23-P1-1 / R33-P2-2: Only treat a concurrent skillsVerifyEpoch bump as superseding this refresh
                    // when the committed verification started AFTER this refresh's skills fetch sequence (not an older
                    // verification that finished while this newer refresh was already in flight)!
                    val skillsUpdatedSinceStart = currentSkillsEpoch != expectedSkillsEpoch && (
                        skillsFetchStartSeqLocal <= 0L ||
                            (skillsCommittedFetchStartSeq[effectiveManager] ?: 0L) > skillsFetchStartSeqLocal
                        )

                    val prevBefore = state.value.assistantGovernance
                    val effectiveManagerChangedBefore =
                        prevBefore.loadedManager != ctx.manager ||
                            prevBefore.loadedPinnedManager != effectiveManager ||
                            prevBefore.loadedPinnedManagerEpoch != nextPinnedEpoch
                    if (managerMutatedSinceStart ||
                        sessionMutatedSinceStart ||
                        (effectiveManagerChangedBefore && skillsUpdatedSinceStart) ||
                        snapExtOwnerMutated
                    ) {
                        loadedManagerEpoch = -1L
                        loadedSessionEpoch = -1L
                        if (snapExtOwnerMutated) needsExtTrustReconcile = true
                        if (extMatchesShared) {
                            val isDefinitiveRestriction = extFetch.result is SectionResult.Forbidden ||
                                extFetch.result is SectionResult.Unsupported ||
                                (extFetch.result is SectionResult.Loaded && loadedExtSnap == null)
                            applyDiscoveredExtTrustOwnerLocked(
                                extFetch = extFetch,
                                loadedExtSnap = loadedExtSnap,
                                snapExtOwnerMutated = snapExtOwnerMutated,
                                ownerEpoch = sharedEpoch,
                                forceForSameOwner = isDefinitiveRestriction && !extFetch.committedEarly && !extAuthAdvancedSinceStart,
                            )
                        }
                        // R19-P1-1 / R22-P1-4 / R26-P1-4 / R27-P2-3: Preserve unsuperseded definitive restrictions across ALL sections!
                        if (matchesCachedConcreteManagerLocked(state.value, ctx.manager, effectiveManager, nextPinnedEpoch)) {
                            val sameSessionBefore = prevBefore.loadedSessionKey == ctx.activeSession?.key
                            applyDefinitiveSectionRestrictionsLocked(
                                bundle = bundle,
                                effectiveManager = effectiveManager,
                                sameSession = sameSessionBefore,
                                sessionKey = ctx.activeSession?.key,
                                alwaysSuperseded = alwaysSnapAdvancedSinceStart,
                                standingSuperseded = standingSnapAdvancedSinceStart,
                                taskTrustSuperseded = taskTrustSnapAdvancedSinceStart,
                                outboundSuperseded = outboundSnapAdvancedSinceStart,
                                convCatsSuperseded = convCatSnapAdvancedSinceStart,
                                skillsSuperseded = skillsSnapAdvancedSinceStart,
                                standingFetchStartSeq = standingFetchStartSeqLocal,
                                outboundFetchStartSeq = outboundFetchStartSeqLocal,
                                alwaysFetchStartSeq = alwaysFetchStartSeqLocal,
                                taskTrustFetchStartSeq = taskTrustFetchStartSeqLocal,
                                convCatFetchStartSeq = convCatFetchStartSeqLocal,
                                skillsFetchStartSeq = skillsFetchStartSeqLocal,
                            )
                        }
                        needsFollowUpRefresh = true
                        return@synchronized
                    }

                    val initialPendingSkillReInspect = pendingSkillReInspect
                    val initialSkillDetailSeq = skillDetailSeq
                    var finalShouldCancelSkillDetail = false
                    var finalPendingSkillReInspect = initialPendingSkillReInspect
                    var finalReInspectAfterRefresh: Triple<String, String, String?>? = null

                    state.update { cur ->
                        val prev = cur.assistantGovernance
                        // P2-2: Treat a pinned-manager owner-epoch change (A -> B -> A) as a manager change so
                        // failed sections never retain stale pre-B cached data under the new epoch!
                        val managerChanged = prev.loadedManager != ctx.manager ||
                            prev.loadedPinnedManager != effectiveManager ||
                            prev.loadedPinnedManagerEpoch != nextPinnedEpoch
                        val sessionChanged = prev.loadedSessionKey != ctx.activeSession?.key
                        // R36-P2-7 / R36-P2-8: Revalidate machine ownership at commit time (after any concurrent
                        // roster update OR extFetch default-manager discovery!). If the session was contradicted at
                        // fetch start (reads skipped) but is NOW valid, do NOT commit a stale Conflict and schedule
                        // immediate recovery refresh; if it became contradicted in flight, project Conflict immediately!
                        val curSessionMachineContradicts = ctx.activeSession != null && !isSessionMachineAllowedForManager(
                            st = cur,
                            machineId = ctx.activeSession.machineId,
                            effectiveManager = effectiveManager,
                            isDefaultManager = isEffectiveManagerDefaultLocked(ctx.hubGen, ctx.manager, effectiveManager),
                        )
                        val sessionRecoveredFromContradiction = sessionMachineContradictsManager && !curSessionMachineContradicts
                        if (sessionRecoveredFromContradiction) {
                            needsFollowUpRefresh = true
                        }
                        val effectiveSessionContradicted = curSessionMachineContradicts

                        // P2-3: Only count real network calls (never synthetic no-session nulls) toward definitive load.
                        val networkResults = listOfNotNull(
                            bundle.alwaysGrants,
                            bundle.standing,
                            bundle.taskTrust,
                            bundle.outbound,
                            bundle.conversationCategories,
                            extFetch.result,
                            bundle.skills,
                        )
                        val anyNetworkDefinitive = networkResults.any { it !is SectionResult.Failed }
                        val standingIsRestrictionPre = bundle.standing is SectionResult.Forbidden ||
                            bundle.standing is SectionResult.Unsupported
                        val standingSupersededByActiveDenialPre = standingSnapAdvancedSinceStart &&
                            effectiveManager in standingDeniedAsForbidden
                        val standingSupersededByNewerSnapPre = standingSnapAdvancedSinceStart ||
                            (!standingIsRestrictionPre && managerMutatedSinceStart)
                        val standingPreserveSameMgrPre = !standingSupersededByActiveDenialPre &&
                            standingSupersededByNewerSnapPre &&
                            prev.loadedPinnedManager == effectiveManager
                        val standingSupersededCrossMgrPre = !standingSupersededByActiveDenialPre &&
                            standingSupersededByNewerSnapPre &&
                            prev.loadedPinnedManager != effectiveManager
                        // R36-P2-2: A standing snapshot rejected as older than standingCommittedRevision MUST NOT
                        // count as definitive so loadedManagerEpoch=-1L is never overwritten back to startMgrEpoch!
                        val standingRejectedStaleRev = !standingSupersededByActiveDenialPre &&
                            !standingPreserveSameMgrPre &&
                            !standingSupersededCrossMgrPre &&
                            (bundle.standing as? SectionResult.Loaded)?.let { loaded ->
                                val committedRev = standingCommittedRevision[effectiveManager]
                                committedRev != null && loaded.value.revision < committedRev
                            } == true
                        val allManagerSectionsDefinitive =
                            bundle.standing !is SectionResult.Failed &&
                                !standingRejectedStaleRev &&
                                !standingSupersededCrossMgrPre &&
                                !standingSupersededByActiveDenialPre &&
                                bundle.taskTrust !is SectionResult.Failed &&
                                bundle.outbound !is SectionResult.Failed &&
                                bundle.skills !is SectionResult.Failed
                        val allSessionSectionsDefinitive =
                            !effectiveSessionContradicted &&
                                !sessionRecoveredFromContradiction &&
                                (bundle.alwaysGrants == null || bundle.alwaysGrants !is SectionResult.Failed) &&
                                (bundle.conversationCategories == null || bundle.conversationCategories !is SectionResult.Failed)

                        // P2-1 / R19-P1-1 / R31-P2-5 / R36-P2-8: Session-scoped sections respect causal supersession
                        // and revalidated machine ownership at commit time!
                        val (nextAlways, nextAlwaysSupported, nextAlwaysForbidden, nextAlwaysError) =
                            if (effectiveSessionContradicted) {
                                // R35-P2-7: Skipped conversation reads under contradictory machine ownership MUST NOT
                                // present an authoritative empty list!
                                Quad(emptyList(), true, false, SpatialAssistantGovernanceErrorKind.Conflict)
                            } else if (sessionRecoveredFromContradiction) {
                                // R36-P2-8: Roster corrected while refresh was in flight; preserve non-conflict state
                                // while the follow-up refresh fetches live grants cleanly!
                                Quad(
                                    if (sessionChanged || managerChanged) emptyList() else prev.alwaysGrants,
                                    if (sessionChanged || managerChanged) true else prev.alwaysGrantsSupported,
                                    if (sessionChanged || managerChanged) false else prev.alwaysGrantsForbidden,
                                    null,
                                )
                            } else if (!managerChanged && !sessionChanged && (
                                    alwaysSnapAdvancedSinceStart || (
                                        sessionMutatedSinceStart &&
                                            bundle.alwaysGrants !is SectionResult.Forbidden &&
                                            bundle.alwaysGrants !is SectionResult.Unsupported
                                        )
                                    )
                            ) {
                                Quad(prev.alwaysGrants, prev.alwaysGrantsSupported, prev.alwaysGrantsForbidden, prev.alwaysGrantsError)
                            } else {
                                when (val r = bundle.alwaysGrants) {
                                    null -> Quad(emptyList(), true, false, null)
                                    is SectionResult.Loaded -> {
                                        ctx.activeSession?.key?.let {
                                            bumpAlwaysSnapshotVersionLocked(effectiveManager, it)
                                            recordAlwaysCommittedSeqLocked(effectiveManager, it, alwaysFetchStartSeqLocal)
                                            unverifiedRevokedAlwaysGrants.remove(effectiveManager to it)
                                            // R34-P1-3: Latch any observed replacement grant permanently on this
                                            // pending reset so a subsequent failed reload can never re-enable retry!
                                            recordObservedAlwaysGrantsForResetLocked(
                                                RestartWarningScope(ctx.hubGen, effectiveManager, it),
                                                r.value,
                                            )
                                        }
                                        Quad(r.value, true, false, null)
                                    }
                                    SectionResult.Unsupported -> {
                                        ctx.activeSession?.key?.let {
                                            bumpAlwaysSnapshotVersionLocked(effectiveManager, it)
                                            recordAlwaysCommittedSeqLocked(effectiveManager, it, alwaysFetchStartSeqLocal)
                                            unverifiedRevokedAlwaysGrants.remove(effectiveManager to it)
                                        }
                                        Quad(emptyList(), false, false, null)
                                    }
                                    SectionResult.Forbidden -> {
                                        ctx.activeSession?.key?.let {
                                            bumpAlwaysSnapshotVersionLocked(effectiveManager, it)
                                            recordAlwaysCommittedSeqLocked(effectiveManager, it, alwaysFetchStartSeqLocal)
                                            unverifiedRevokedAlwaysGrants.remove(effectiveManager to it)
                                        }
                                        Quad(emptyList(), true, true, null)
                                    }
                                    is SectionResult.Refused -> Quad(
                                        if (sessionChanged || managerChanged) emptyList() else prev.alwaysGrants,
                                        true,
                                        false,
                                        SpatialAssistantGovernanceErrorKind.Refused,
                                    )
                                    is SectionResult.Failed -> Quad(
                                        if (sessionChanged || managerChanged) emptyList() else prev.alwaysGrants,
                                        if (sessionChanged || managerChanged) true else prev.alwaysGrantsSupported,
                                        if (sessionChanged || managerChanged) false else prev.alwaysGrantsForbidden,
                                        SpatialAssistantGovernanceModel.classifyError(r.error).first,
                                    )
                                }
                            }

                        val standingIsRestriction = bundle.standing is SectionResult.Forbidden ||
                            bundle.standing is SectionResult.Unsupported
                        // R24-P1-3 / R25-P1-2 / R27-P2-3: Apply standingSnapshotVersions ordering to BOTH positive AND
                        // restrictive refresh results independently of manager aliases and owner-epoch rotations!
                        val standingSupersededByActiveDenial = standingSnapAdvancedSinceStart &&
                            effectiveManager in standingDeniedAsForbidden
                        val standingSupersededByNewerSnap = standingSnapAdvancedSinceStart ||
                            (!standingIsRestriction && managerMutatedSinceStart)
                        val standingPreserveSameMgr = !standingSupersededByActiveDenial &&
                            standingSupersededByNewerSnap &&
                            prev.loadedPinnedManager == effectiveManager
                        val standingSupersededCrossMgr = !standingSupersededByActiveDenial &&
                            standingSupersededByNewerSnap &&
                            prev.loadedPinnedManager != effectiveManager
                        val (nextStanding, nextStandingSupported, nextStandingForbidden, nextStandingError) =
                            if (standingSupersededByActiveDenial) {
                                loadedManagerEpoch = -1L
                                val deniedForb = standingDeniedAsForbidden[effectiveManager] == true
                                Quad(StandingAuthorizationList(), deniedForb, deniedForb, null)
                            } else if (standingPreserveSameMgr) {
                                if (managerChanged) loadedManagerEpoch = -1L
                                Quad(prev.standingList, prev.standingSupported, prev.standingForbidden, prev.standingError)
                            } else if (standingSupersededCrossMgr) {
                                loadedManagerEpoch = -1L
                                needsFollowUpRefresh = true
                                Quad(StandingAuthorizationList(), true, false, SpatialAssistantGovernanceErrorKind.Conflict)
                            } else {
                                when (val r = bundle.standing) {
                                    is SectionResult.Loaded -> {
                                        // R32-P2-2 / R37-P2-5: Never roll back standing authorizations to an older revision than
                                        // already authoritatively committed for this concrete manager, and ALWAYS surface an
                                        // explicit Conflict/retry state until a valid snapshot >= committedRev arrives!
                                        val committedRev = standingCommittedRevision[effectiveManager]
                                        if (committedRev != null && r.value.revision < committedRev) {
                                            loadedManagerEpoch = -1L
                                            if (prev.loadedPinnedManager == effectiveManager) {
                                                Quad(
                                                    prev.standingList,
                                                    prev.standingSupported,
                                                    prev.standingForbidden,
                                                    SpatialAssistantGovernanceErrorKind.Conflict,
                                                )
                                            } else {
                                                needsFollowUpRefresh = true
                                                Quad(
                                                    StandingAuthorizationList(),
                                                    true,
                                                    false,
                                                    SpatialAssistantGovernanceErrorKind.Conflict,
                                                )
                                            }
                                        } else {
                                            bumpStandingSnapshotVersionLocked(effectiveManager)
                                            recordStandingCommittedSeqLocked(effectiveManager, standingFetchStartSeqLocal)
                                            recordStandingCommittedRevisionLocked(effectiveManager, r.value.revision)
                                            standingDeniedAsForbidden.remove(effectiveManager)
                                            unverifiedRevokedStandingIds.remove(effectiveManager)
                                            Quad(r.value, true, false, null)
                                        }
                                    }
                                    SectionResult.Unsupported -> {
                                        bumpStandingSnapshotVersionLocked(effectiveManager)
                                        recordStandingCommittedSeqLocked(effectiveManager, standingFetchStartSeqLocal)
                                        bumpStandingDeniedVersionLocked(effectiveManager)
                                        standingDeniedAsForbidden[effectiveManager] = false
                                        unverifiedRevokedStandingIds.remove(effectiveManager)
                                        Quad(StandingAuthorizationList(), false, false, null)
                                    }
                                    SectionResult.Forbidden -> {
                                        bumpStandingSnapshotVersionLocked(effectiveManager)
                                        recordStandingCommittedSeqLocked(effectiveManager, standingFetchStartSeqLocal)
                                        bumpStandingDeniedVersionLocked(effectiveManager)
                                        standingDeniedAsForbidden[effectiveManager] = true
                                        unverifiedRevokedStandingIds.remove(effectiveManager)
                                        Quad(StandingAuthorizationList(), true, true, null)
                                    }
                                    is SectionResult.Refused -> Quad(
                                        if (managerChanged) StandingAuthorizationList() else prev.standingList,
                                        true,
                                        false,
                                        SpatialAssistantGovernanceErrorKind.Refused,
                                    )
                                    is SectionResult.Failed -> Quad(
                                        if (managerChanged) StandingAuthorizationList() else prev.standingList,
                                        if (managerChanged) true else prev.standingSupported,
                                        if (managerChanged) false else prev.standingForbidden,
                                        SpatialAssistantGovernanceModel.classifyError(r.error).first,
                                    )
                                }
                            }

                        val (nextTaskTrust, nextTaskTrustSupported, nextTaskTrustForbidden, nextTaskTrustError) =
                            if (!managerChanged && (
                                    taskTrustSnapAdvancedSinceStart || (
                                        managerMutatedSinceStart &&
                                            bundle.taskTrust !is SectionResult.Forbidden &&
                                            bundle.taskTrust !is SectionResult.Unsupported
                                        )
                                    )
                            ) {
                                Quad(prev.taskTrust, prev.taskTrustSupported, prev.taskTrustForbidden, prev.taskTrustError)
                            } else {
                                when (val r = bundle.taskTrust) {
                                    is SectionResult.Loaded -> {
                                        bumpTaskTrustSnapshotVersionLocked(effectiveManager)
                                        recordTaskTrustCommittedSeqLocked(effectiveManager, taskTrustFetchStartSeqLocal)
                                        unverifiedRevokedTaskTrustKeys.remove(effectiveManager)
                                        Quad(r.value, true, false, null)
                                    }
                                    SectionResult.Unsupported -> {
                                        bumpTaskTrustSnapshotVersionLocked(effectiveManager)
                                        recordTaskTrustCommittedSeqLocked(effectiveManager, taskTrustFetchStartSeqLocal)
                                        unverifiedRevokedTaskTrustKeys.remove(effectiveManager)
                                        Quad(emptyList(), false, false, null)
                                    }
                                    SectionResult.Forbidden -> {
                                        bumpTaskTrustSnapshotVersionLocked(effectiveManager)
                                        recordTaskTrustCommittedSeqLocked(effectiveManager, taskTrustFetchStartSeqLocal)
                                        unverifiedRevokedTaskTrustKeys.remove(effectiveManager)
                                        Quad(emptyList(), true, true, null)
                                    }
                                    is SectionResult.Refused -> Quad(
                                        if (managerChanged) emptyList() else prev.taskTrust,
                                        true,
                                        false,
                                        SpatialAssistantGovernanceErrorKind.Refused,
                                    )
                                    is SectionResult.Failed -> Quad(
                                        if (managerChanged) emptyList() else prev.taskTrust,
                                        if (managerChanged) true else prev.taskTrustSupported,
                                        if (managerChanged) false else prev.taskTrustForbidden,
                                        SpatialAssistantGovernanceModel.classifyError(r.error).first,
                                    )
                                }
                            }

                        // R26-P1-4: Apply outboundSnapshotVersions ordering to BOTH positive AND restrictive refresh results!
                        val outboundRestricted = bundle.outbound is SectionResult.Forbidden ||
                            bundle.outbound is SectionResult.Unsupported
                        val outboundSupersededByActiveDenial = outboundSnapAdvancedSinceStart &&
                            effectiveManager in outboundDeniedAsForbidden
                        val outboundSupersededByNewerSnap = outboundSnapAdvancedSinceStart ||
                            (!outboundRestricted && managerMutatedSinceStart)
                        val outboundPreserveSameMgr = !outboundSupersededByActiveDenial &&
                            outboundSupersededByNewerSnap &&
                            prev.loadedPinnedManager == effectiveManager
                        val outboundSupersededCrossMgr = !outboundSupersededByActiveDenial &&
                            outboundSupersededByNewerSnap &&
                            prev.loadedPinnedManager != effectiveManager
                        val outboundEffectiveRestricted = outboundRestricted && !outboundSupersededByNewerSnap
                        val (nextOutboundRaw, nextOutboundSupported, nextOutboundForbidden, nextOutboundError) =
                            if (outboundSupersededByActiveDenial) {
                                loadedManagerEpoch = -1L
                                val deniedForb = outboundDeniedAsForbidden[effectiveManager] == true
                                Quad(null, deniedForb, deniedForb, null)
                            } else if (outboundPreserveSameMgr) {
                                if (managerChanged) loadedManagerEpoch = -1L
                                Quad(prev.outbound, prev.outboundSupported, prev.outboundForbidden, prev.outboundError)
                            } else if (outboundSupersededCrossMgr) {
                                loadedManagerEpoch = -1L
                                needsFollowUpRefresh = true
                                Quad(null, true, false, null)
                            } else {
                                when (val r = bundle.outbound) {
                                    is SectionResult.Loaded -> {
                                        bumpOutboundSnapshotVersionLocked(effectiveManager)
                                        recordOutboundCommittedSeqLocked(effectiveManager, outboundFetchStartSeqLocal)
                                        outboundDeniedAsForbidden.remove(effectiveManager)
                                        Quad(r.value, true, false, null)
                                    }
                                    SectionResult.Unsupported -> {
                                        bumpOutboundSnapshotVersionLocked(effectiveManager)
                                        recordOutboundCommittedSeqLocked(effectiveManager, outboundFetchStartSeqLocal)
                                        outboundDeniedAsForbidden[effectiveManager] = false
                                        Quad(null, false, false, null)
                                    }
                                    SectionResult.Forbidden -> {
                                        bumpOutboundSnapshotVersionLocked(effectiveManager)
                                        recordOutboundCommittedSeqLocked(effectiveManager, outboundFetchStartSeqLocal)
                                        outboundDeniedAsForbidden[effectiveManager] = true
                                        Quad(null, true, true, null)
                                    }
                                    is SectionResult.Refused -> Quad(
                                        if (managerChanged || effectiveManager in unverifiedOutboundManagers) null else prev.outbound,
                                        true,
                                        false,
                                        SpatialAssistantGovernanceErrorKind.Refused,
                                    )
                                    is SectionResult.Failed -> Quad(
                                        if (managerChanged || effectiveManager in unverifiedOutboundManagers) null else prev.outbound,
                                        if (managerChanged) true else prev.outboundSupported,
                                        if (managerChanged) false else prev.outboundForbidden,
                                        SpatialAssistantGovernanceModel.classifyError(r.error).first,
                                    )
                                }
                            }

                        // P2-2 / P2-5: Never let a stale refresh resurrect a consumed approval ID as Pending.
                        val nextOutbound = stripConsumedApprovalIdLocked(nextOutboundRaw, effectiveManager)
                        val nextOutboundStatus = when {
                            outboundEffectiveRestricted || outboundSupersededByActiveDenial || outboundSupersededCrossMgr -> null
                            outboundPreserveSameMgr -> prev.outboundApprovalStatus
                            nextOutbound?.approvalId.isNullOrBlank() -> null
                            prev.outbound?.approvalId != nextOutbound.approvalId -> OutboundApprovalStatus.Pending
                            else -> prev.outboundApprovalStatus ?: OutboundApprovalStatus.Pending
                        }

                        // R19-P2-1 / R20-P2-1 / R22-P1-6 / R24-P1-4 / R26-P1-4: Consult concrete-manager unverifiedOutboundManagers and clear it
                        // ONLY on an unsuperseded authoritative SectionResult.Loaded outbound read!
                        val nextOutboundUnverified = when {
                            bundle.outbound is SectionResult.Loaded && !outboundSupersededByNewerSnap -> {
                                unverifiedOutboundManagers.remove(effectiveManager)
                                false
                            }
                            outboundPreserveSameMgr -> prev.outboundStateUnverified
                            outboundEffectiveRestricted || outboundSupersededByActiveDenial || outboundSupersededCrossMgr ->
                                effectiveManager in unverifiedOutboundManagers
                            managerMutatedSinceStart && !managerChanged ->
                                prev.outboundStateUnverified || (effectiveManager in unverifiedOutboundManagers)
                            else -> effectiveManager in unverifiedOutboundManagers || (!managerChanged && prev.outboundStateUnverified)
                        }

                        val convCatsUnverified = ctx.activeSession?.key?.let {
                            (effectiveManager to it) in unverifiedConvCategorySessions
                        } == true
                        val (nextConvCats, nextConvCatsSupported, nextConvCatsForbidden, nextConvCatsError) =
                            if (effectiveSessionContradicted) {
                                // R35-P2-7: Never retain stale categories or clear conflict error when machine ownership
                                // contradicts the active manager and conversation category reads were skipped!
                                Quad(null, true, false, SpatialAssistantGovernanceErrorKind.Conflict)
                            } else if (sessionRecoveredFromContradiction) {
                                Quad(
                                    if (sessionChanged || managerChanged) null else prev.conversationCategories,
                                    if (sessionChanged || managerChanged) true else prev.conversationCategoriesSupported,
                                    if (sessionChanged || managerChanged) false else prev.conversationCategoriesForbidden,
                                    null,
                                )
                            } else if (!managerChanged && !sessionChanged && (
                                    convCatSnapAdvancedSinceStart || (
                                        sessionMutatedSinceStart &&
                                            bundle.conversationCategories !is SectionResult.Forbidden &&
                                            bundle.conversationCategories !is SectionResult.Unsupported
                                        )
                                    )
                            ) {
                                Quad(
                                    if (convCatsUnverified) null else prev.conversationCategories,
                                    prev.conversationCategoriesSupported,
                                    prev.conversationCategoriesForbidden,
                                    if (convCatsUnverified) {
                                        prev.conversationCategoriesError ?: SpatialAssistantGovernanceErrorKind.Failed
                                    } else {
                                        prev.conversationCategoriesError
                                    },
                                )
                            } else {
                                when (val r = bundle.conversationCategories) {
                                    null -> Quad(
                                        null,
                                        true,
                                        false,
                                        if (effectiveSessionContradicted) SpatialAssistantGovernanceErrorKind.Conflict else null,
                                    )
                                    is SectionResult.Loaded -> {
                                        ctx.activeSession?.key?.let { k ->
                                            unverifiedConvCategorySessions.remove(effectiveManager to k)
                                            bumpConvCategorySnapshotVersionLocked(effectiveManager, k)
                                            recordConvCatCommittedSeqLocked(effectiveManager, k, convCatFetchStartSeqLocal)
                                        }
                                        Quad(r.value, true, false, null)
                                    }
                                    SectionResult.Unsupported -> {
                                        ctx.activeSession?.key?.let { k ->
                                            bumpConvCategorySnapshotVersionLocked(effectiveManager, k)
                                            recordConvCatCommittedSeqLocked(effectiveManager, k, convCatFetchStartSeqLocal)
                                        }
                                        Quad(null, false, false, null)
                                    }
                                    SectionResult.Forbidden -> {
                                        ctx.activeSession?.key?.let { k ->
                                            bumpConvCategorySnapshotVersionLocked(effectiveManager, k)
                                            recordConvCatCommittedSeqLocked(effectiveManager, k, convCatFetchStartSeqLocal)
                                        }
                                        Quad(null, true, true, null)
                                    }
                                    is SectionResult.Refused -> Quad(
                                        if (sessionChanged || managerChanged || convCatsUnverified) null else prev.conversationCategories,
                                        true,
                                        false,
                                        SpatialAssistantGovernanceErrorKind.Refused,
                                    )
                                    is SectionResult.Failed -> Quad(
                                        if (sessionChanged || managerChanged || convCatsUnverified) null else prev.conversationCategories,
                                        if (sessionChanged || managerChanged) true else prev.conversationCategoriesSupported,
                                        if (sessionChanged || managerChanged) false else prev.conversationCategoriesForbidden,
                                        SpatialAssistantGovernanceModel.classifyError(r.error).first,
                                    )
                                }
                            }

                        // P1-1 / P2-1 / R22-P1-7: Never preserve previous owner's trust items when discovery proved
                        // default owner moved OR when /managers discovery failed while ownership was invalidated/unchecked!
                        val extDiscoveryFailed = !extFetch.ownerResolved
                        val extDiscoveryFailedWhileUnchecked = extDiscoveryFailed &&
                            (sharedInvalidated || !prev.extensionTrustOwnerChecked)
                        val extOwnerChanged = extFetch.ownerResolved && (
                            extFetch.discoveredOwner != prev.extensionTrustManagerId ||
                                prev.extensionTrustOwnerEpoch != sharedEpoch
                            )
                        val prevExtOwnerMutated =
                            (extensionTrustWriteEpochs[prev.extensionTrustManagerId] ?: 0L) !=
                                (ctx.startExtTrustEpochs[prev.extensionTrustManagerId] ?: 0L)
                        // R18-P1-1 / R28-P2-6: Never suppress definitive Forbidden / Unsupported / Loaded(null) access restrictions
                        // behind a concurrent row write epoch, EXCEPT when a newer authoritative snapshot/denial (e.g. direct PUT/PATCH 403)
                        // already superseded this refresh on the same owner/epoch!
                        val preservePrevExtTrust = !extDiscoveryFailedWhileUnchecked && !extOwnerChanged && (
                            extAuthAdvancedSinceStart || when (val r = extFetch.result) {
                                is SectionResult.Loaded -> {
                                    val snap = r.value
                                    snap != null &&
                                        prev.extensionTrustManagerId == (snap.managerId ?: extFetch.discoveredOwner) &&
                                        snapExtOwnerMutated
                                }
                                SectionResult.Forbidden, SectionResult.Unsupported -> false
                                else -> prevExtOwnerMutated
                            }
                            )
                        val nextExtManagerId: String?
                        val nextExtOwnerEpoch: Long
                        val nextExtItems: List<SpatialExtensionTrustItem>
                        val nextExtDefaultRev: String?
                        val nextExtSupportsPatch: Boolean
                        val nextExtSupported: Boolean
                        val nextExtForbidden: Boolean
                        val nextExtIncomplete: Boolean
                        val nextExtOwnerChecked: Boolean
                        val nextExtCheckedOwner: String?
                        val nextExtCheckedEpoch: Long
                        val nextExtError: SpatialAssistantGovernanceErrorKind?
                        if (preservePrevExtTrust) {
                            nextExtManagerId = prev.extensionTrustManagerId
                            nextExtOwnerEpoch = prev.extensionTrustOwnerEpoch
                            nextExtItems = prev.extensionTrusts
                            nextExtDefaultRev = prev.extensionTrustDefaultRevision
                            nextExtSupportsPatch = prev.extensionTrustSupportsGrantPatch
                            nextExtSupported = prev.extensionTrustSupported
                            nextExtForbidden = prev.extensionTrustForbidden
                            nextExtIncomplete = prev.extensionTrustSnapshotIncomplete
                            nextExtOwnerChecked = prev.extensionTrustOwnerChecked
                            nextExtCheckedOwner = prev.extensionTrustCheckedDefaultManagerId
                            nextExtCheckedEpoch = prev.extensionTrustCheckedOwnerEpoch
                            nextExtError = prev.extensionTrustError
                        } else {
                            // R37-P2-8 / R38-P1-2: Fence completed trust GETs against extension-operation events that
                            // arrived after the trust GET started so a pre-operation GET NEVER clears `needsExtTrustReconcile`,
                            // while NEVER spinning in an unbounded refresh loop when `/managers` discovery itself failed!
                            val extOpAdvancedSinceFetch = extFetch.ownerResolved &&
                                extensionOpEventSeq != extFetch.startExtOpEventSeq
                            if (extOpAdvancedSinceFetch) {
                                needsExtTrustReconcile = true
                                needsFollowUpRefresh = true
                            }
                            when (val r = extFetch.result) {
                                is SectionResult.Loaded -> {
                                    val snap = r.value
                                    if (!extFetch.committedEarly) {
                                        extensionTrustSnapshotVersion++
                                        extensionTrustAuthoritativeVersion++
                                        recordExtTrustCommittedSeqLocked(snap?.managerId ?: extFetch.discoveredOwner, extFetch.fetchStartSeq)
                                    }
                                    if (!snapExtOwnerMutated && !extOpAdvancedSinceFetch) {
                                        invalidatedExtOwnerBySeq = 0L
                                        needsExtTrustReconcile = false
                                    }
                                    nextExtIncomplete = extOpAdvancedSinceFetch || (snap == null && snapExtOwnerMutated)
                                    if (snap == null) {
                                        nextExtManagerId = if (extFetch.ownerResolved) extFetch.discoveredOwner else null
                                        nextExtOwnerEpoch = if (extFetch.ownerResolved) sharedEpoch else 0L
                                        nextExtItems = emptyList()
                                        nextExtDefaultRev = null
                                        nextExtSupportsPatch = false
                                        nextExtSupported = false
                                        nextExtForbidden = false
                                        nextExtError = null
                                    } else {
                                        nextExtManagerId = snap.managerId
                                        nextExtOwnerEpoch = sharedEpoch
                                        nextExtItems = snap.items.filterNot {
                                            SpatialAssistantGovernanceModel.isUnsetExtensionTrustRow(it, snap.defaultRevision)
                                        }
                                        nextExtDefaultRev = snap.defaultRevision
                                        nextExtSupportsPatch = snap.supportsGrantPatch
                                        nextExtSupported = true
                                        nextExtForbidden = false
                                        nextExtError = null
                                    }
                                    nextExtOwnerChecked = extFetch.ownerResolved || sharedObserved
                                    nextExtCheckedOwner = if (extFetch.ownerResolved) {
                                        nextExtManagerId
                                    } else if (sharedObserved) {
                                        sharedDefault
                                    } else {
                                        null
                                    }
                                    nextExtCheckedEpoch = if (nextExtOwnerChecked) sharedEpoch else 0L
                                }
                                SectionResult.Unsupported -> {
                                    if (!extFetch.committedEarly) {
                                        extensionTrustSnapshotVersion++
                                        extensionTrustAuthoritativeVersion++
                                        recordExtTrustCommittedSeqLocked(extFetch.discoveredOwner, extFetch.fetchStartSeq)
                                    }
                                    if (!snapExtOwnerMutated && !extOpAdvancedSinceFetch) {
                                        invalidatedExtOwnerBySeq = 0L
                                        needsExtTrustReconcile = false
                                    }
                                    nextExtManagerId = if (extFetch.ownerResolved) extFetch.discoveredOwner else null
                                    nextExtOwnerEpoch = if (extFetch.ownerResolved) sharedEpoch else 0L
                                    nextExtItems = emptyList()
                                    nextExtDefaultRev = null
                                    nextExtSupportsPatch = false
                                    nextExtSupported = false
                                    nextExtForbidden = false
                                    nextExtIncomplete = snapExtOwnerMutated || extOpAdvancedSinceFetch
                                    nextExtOwnerChecked = extFetch.ownerResolved || sharedObserved
                                    nextExtCheckedOwner = if (extFetch.ownerResolved) {
                                        nextExtManagerId
                                    } else if (sharedObserved) {
                                        sharedDefault
                                    } else {
                                        null
                                    }
                                    nextExtCheckedEpoch = if (nextExtOwnerChecked) sharedEpoch else 0L
                                    nextExtError = null
                                }
                                SectionResult.Forbidden -> {
                                    if (!extFetch.committedEarly) {
                                        extensionTrustSnapshotVersion++
                                        extensionTrustAuthoritativeVersion++
                                        recordExtTrustCommittedSeqLocked(extFetch.discoveredOwner, extFetch.fetchStartSeq)
                                    }
                                    if (extFetch.ownerResolved && !snapExtOwnerMutated && !extOpAdvancedSinceFetch) {
                                        invalidatedExtOwnerBySeq = 0L
                                        needsExtTrustReconcile = false
                                    } else if (extDiscoveryFailed || extOpAdvancedSinceFetch) {
                                        needsExtTrustReconcile = true
                                    }
                                    nextExtManagerId = if (extFetch.ownerResolved) {
                                        extFetch.discoveredOwner
                                    } else if (extDiscoveryFailedWhileUnchecked) {
                                        null
                                    } else {
                                        prev.extensionTrustManagerId
                                    }
                                    nextExtOwnerEpoch = if (extFetch.ownerResolved) {
                                        sharedEpoch
                                    } else if (extDiscoveryFailedWhileUnchecked) {
                                        0L
                                    } else {
                                        prev.extensionTrustOwnerEpoch
                                    }
                                    nextExtItems = emptyList()
                                    nextExtDefaultRev = null
                                    nextExtSupportsPatch = false
                                    nextExtSupported = true
                                    nextExtForbidden = true
                                    nextExtIncomplete = snapExtOwnerMutated
                                    nextExtOwnerChecked = !extDiscoveryFailed && (extFetch.ownerResolved || sharedObserved)
                                    nextExtCheckedOwner = if (extDiscoveryFailed) {
                                        null
                                    } else if (extFetch.ownerResolved) {
                                        nextExtManagerId
                                    } else if (sharedObserved) {
                                        sharedDefault
                                    } else {
                                        null
                                    }
                                    nextExtCheckedEpoch = if (nextExtOwnerChecked) sharedEpoch else 0L
                                    nextExtError = null
                                }
                                is SectionResult.Refused -> {
                                    val clearExtCache = extOwnerChanged || extDiscoveryFailedWhileUnchecked
                                    if (extDiscoveryFailedWhileUnchecked) needsExtTrustReconcile = true
                                    nextExtManagerId = if (clearExtCache) extFetch.discoveredOwner else prev.extensionTrustManagerId
                                    nextExtOwnerEpoch = if (clearExtCache) (if (extFetch.ownerResolved) sharedEpoch else 0L) else prev.extensionTrustOwnerEpoch
                                    nextExtItems = if (clearExtCache) emptyList() else prev.extensionTrusts
                                    nextExtDefaultRev = if (clearExtCache) null else prev.extensionTrustDefaultRevision
                                    nextExtSupportsPatch = if (clearExtCache) false else prev.extensionTrustSupportsGrantPatch
                                    nextExtSupported = true
                                    nextExtForbidden = false
                                    nextExtIncomplete = if (clearExtCache) false else prev.extensionTrustSnapshotIncomplete
                                    nextExtOwnerChecked = if (clearExtCache) false else prev.extensionTrustOwnerChecked
                                    nextExtCheckedOwner = if (clearExtCache) null else prev.extensionTrustCheckedDefaultManagerId
                                    nextExtCheckedEpoch = if (clearExtCache) 0L else prev.extensionTrustCheckedOwnerEpoch
                                    nextExtError = SpatialAssistantGovernanceErrorKind.Refused
                                }
                                is SectionResult.Failed -> {
                                    val clearExtCache = extOwnerChanged || extDiscoveryFailedWhileUnchecked
                                    if (extDiscoveryFailedWhileUnchecked) needsExtTrustReconcile = true
                                    nextExtManagerId = if (clearExtCache) extFetch.discoveredOwner else prev.extensionTrustManagerId
                                    nextExtOwnerEpoch = if (clearExtCache) (if (extFetch.ownerResolved) sharedEpoch else 0L) else prev.extensionTrustOwnerEpoch
                                    nextExtItems = if (clearExtCache) emptyList() else prev.extensionTrusts
                                    nextExtDefaultRev = if (clearExtCache) null else prev.extensionTrustDefaultRevision
                                    nextExtSupportsPatch = if (clearExtCache) false else prev.extensionTrustSupportsGrantPatch
                                    nextExtSupported = if (clearExtCache) true else prev.extensionTrustSupported
                                    nextExtForbidden = if (clearExtCache) false else prev.extensionTrustForbidden
                                    nextExtIncomplete = if (clearExtCache) false else prev.extensionTrustSnapshotIncomplete
                                    nextExtOwnerChecked = if (clearExtCache) false else prev.extensionTrustOwnerChecked
                                    nextExtCheckedOwner = if (clearExtCache) null else prev.extensionTrustCheckedDefaultManagerId
                                    nextExtCheckedEpoch = if (clearExtCache) 0L else prev.extensionTrustCheckedOwnerEpoch
                                    nextExtError = SpatialAssistantGovernanceModel.classifyError(r.error).first
                                }
                            }
                        }

                        // P2-3 / R19-P1-1 / R32-P2-3: Enforce causal fetch-start ordering for skills AND preserve fresher
                        // skills verified by loadSkillDetail EXCEPT unsuperseded definitive Forbidden / Unsupported!
                        val (nextSkills, nextSkillsSupported, nextSkillsForbidden, nextSkillsReason, nextSkillsError) =
                            if (!managerChanged && (
                                    skillsSnapAdvancedSinceStart || (
                                        skillsUpdatedSinceStart &&
                                            bundle.skills !is SectionResult.Forbidden &&
                                            bundle.skills !is SectionResult.Unsupported
                                        )
                                    )
                            ) {
                                Quint(
                                    prev.skills,
                                    prev.skillsSupported,
                                    prev.skillsForbidden,
                                    prev.skillsUnavailableReason,
                                    prev.skillsError,
                                )
                            } else {
                                when (val r = bundle.skills) {
                                    is SectionResult.Loaded -> {
                                        bumpSkillsSnapshotVersionLocked(effectiveManager)
                                        recordSkillsCommittedSeqLocked(effectiveManager, skillsFetchStartSeqLocal)
                                        Quint(r.value, true, false, null, null)
                                    }
                                    SectionResult.Unsupported -> {
                                        bumpSkillsSnapshotVersionLocked(effectiveManager)
                                        recordSkillsCommittedSeqLocked(effectiveManager, skillsFetchStartSeqLocal)
                                        Quint(null, false, false, null, null)
                                    }
                                    SectionResult.Forbidden -> {
                                        bumpSkillsSnapshotVersionLocked(effectiveManager)
                                        recordSkillsCommittedSeqLocked(effectiveManager, skillsFetchStartSeqLocal)
                                        Quint(null, true, true, null, null)
                                    }
                                    is SectionResult.Refused -> {
                                        bumpSkillsSnapshotVersionLocked(effectiveManager)
                                        recordSkillsCommittedSeqLocked(effectiveManager, skillsFetchStartSeqLocal)
                                        Quint(null, true, false, r.reason, null)
                                    }
                                    is SectionResult.Failed -> Quint(
                                        if (managerChanged) null else prev.skills,
                                        if (managerChanged) true else prev.skillsSupported,
                                        if (managerChanged) false else prev.skillsForbidden,
                                        if (managerChanged) null else prev.skillsUnavailableReason,
                                        SpatialAssistantGovernanceModel.classifyError(r.error).first,
                                    )
                                }
                            }

                        // P2-1 / P2-3 / P2-11 / R39-P2-6: Invalidate skill inspection if manager, computer machineId,
                        // skill presence, canonical skill source, OR refreshed catalog/description changed!
                        val selectedSkillAfter = prev.selectedSkillName?.let { selName ->
                            nextSkills?.skills?.firstOrNull { it.name == selName }
                        }
                        val selectedSkillBefore = prev.selectedSkillName?.let { selName ->
                            prev.skills?.skills?.firstOrNull { it.name == selName }
                        }
                        val afterNormSource = SpatialAssistantGovernanceModel.normalizeSkillSource(selectedSkillAfter?.source)
                        val beforeNormSource = SpatialAssistantGovernanceModel.normalizeSkillSource(selectedSkillBefore?.source)
                        val prevSelectedNorm = SpatialAssistantGovernanceModel.normalizeSkillSource(prev.selectedSkillSource)
                        val prevInspNorm = SpatialAssistantGovernanceModel.normalizeSkillSource(prev.skillInspection?.source)
                        val selectedSkillChanged = prev.selectedSkillName != null && (
                            selectedSkillAfter == null ||
                                (prevSelectedNorm != null && afterNormSource != null && afterNormSource != prevSelectedNorm) ||
                                (beforeNormSource != null && afterNormSource != null && afterNormSource != beforeNormSource) ||
                                (prevInspNorm != null && afterNormSource != null && afterNormSource != prevInspNorm)
                            )
                        val skillScopeChanged = managerChanged ||
                            prev.skills?.machineId != nextSkills?.machineId ||
                            selectedSkillChanged
                        val selectedSkillDescChanged = selectedSkillAfter != null &&
                            selectedSkillBefore != null &&
                            selectedSkillAfter.description != selectedSkillBefore.description
                        val prevSelectedSkillName = prev.selectedSkillName
                        val hadPendingOrInFlightInspection = (prev.skillInspectionLoading && initialSkillDetailSeq <= ctx.startSkillDetailSeq) ||
                            initialPendingSkillReInspect != null
                        // R41-P2-8: Go's /api/v1/skills carries no body revision; only suppress body reinspection
                        // when a NEWER inspection started AFTER this refresh began (`detailSeq > startSkillDetailSeq`)!
                        val verifiedByNewerInspection = skillsUpdatedSinceStart &&
                            (skillsVerifyCommittedDetailSeq[effectiveManager] ?: 0L) > ctx.startSkillDetailSeq
                        // R41-P2-9 / R42-P2-16: Include `prev.skillInspectionError != null` AND idle empty selected
                        // skills (`!prev.skillInspectionLoading`, e.g. interrupted by a manager switch A -> B -> A)
                        // so a subsequent Refresh automatically reloads the open skill!
                        val shouldReloadInspectedSkill = !skillScopeChanged &&
                            !verifiedByNewerInspection &&
                            (bundle.skills is SectionResult.Loaded || (skillsUpdatedSinceStart && nextSkills != null)) &&
                            prevSelectedSkillName != null &&
                            (prev.skillInspection != null ||
                                prev.skillInspectionError != null ||
                                !prev.skillInspectionLoading ||
                                selectedSkillDescChanged ||
                                hadPendingOrInFlightInspection)
                        // R42-P2-17: Compute all skill-reinspection side-effects purely from immutable pre-CAS snapshots
                        // (`initialPendingSkillReInspect`, `initialSkillDetailSeq`) so a StateFlow CAS retry NEVER
                        // consumes `pendingSkillReInspect` and drops `deferredInspectFailError`!
                        var deferredInspectFailError: Pair<SpatialAssistantGovernanceErrorKind, String?>? = null
                        if (skillScopeChanged) {
                            finalShouldCancelSkillDetail = true
                            finalPendingSkillReInspect = null
                            finalReInspectAfterRefresh = null
                        } else if (shouldReloadInspectedSkill) {
                            finalShouldCancelSkillDetail = true
                            val target = Triple(
                                prevSelectedSkillName,
                                prev.selectedSkillFile,
                                nextSkills?.machineId?.takeIf(String::isNotBlank),
                            )
                            if (needsFollowUpRefresh) {
                                // R40-P2-8: Preserve the deferred re-inspection target across follow-up refreshes so
                                // the follow-up refresh always executes or cleanly fails it instead of stranding loading!
                                finalPendingSkillReInspect = target
                                finalReInspectAfterRefresh = null
                            } else {
                                finalPendingSkillReInspect = null
                                finalReInspectAfterRefresh = target
                            }
                        } else if (!needsFollowUpRefresh && (
                                initialPendingSkillReInspect != null ||
                                    (!skillScopeChanged &&
                                        prevSelectedSkillName != null &&
                                        prev.skillInspection == null &&
                                        prev.skillInspectionError == null &&
                                        nextSkills != null &&
                                        bundle.skills !is SectionResult.Loaded &&
                                        skillDetailJob?.isActive != true)
                                )
                        ) {
                            // R40-P2-8 / R41-P2-9 / R42-P2-17 / R44-P2-9: Follow-up or stranded-skill recovery refresh
                            // completed without a Loaded skills catalog while retaining a cached catalog; clear loading
                            // AND surface a retryable skillInspectionError so the inspection panel never stays blank!
                            finalShouldCancelSkillDetail = false
                            finalPendingSkillReInspect = null
                            finalReInspectAfterRefresh = null
                            deferredInspectFailError = when (val sr = bundle.skills) {
                                is SectionResult.Failed -> SpatialAssistantGovernanceModel.classifyError(sr.error)
                                SectionResult.Forbidden -> SpatialAssistantGovernanceErrorKind.Forbidden to null
                                SectionResult.Unsupported -> SpatialAssistantGovernanceErrorKind.Unsupported to null
                                is SectionResult.Refused -> SpatialAssistantGovernanceErrorKind.Refused to sr.reason
                                is SectionResult.Loaded -> SpatialAssistantGovernanceErrorKind.Failed to null
                            }
                        } else {
                            finalShouldCancelSkillDetail = false
                            finalPendingSkillReInspect = initialPendingSkillReInspect
                            finalReInspectAfterRefresh = null
                        }
                        val nextSkillInspectionLoading = when {
                            skillScopeChanged -> false
                            shouldReloadInspectedSkill -> true
                            !needsFollowUpRefresh && prev.skillInspectionLoading && skillDetailJob == null -> false
                            else -> prev.skillInspectionLoading
                        }
                        val nextPendingOwnerConfirm = if (extOwnerChanged || managerChanged || sessionChanged || nextExtIncomplete) {
                            cancelOwnerConfirmationLocked()
                            null
                        } else if (prev.ownerConfirmationLoading) {
                            prev.pendingOwnerConfirmation
                        } else {
                            SpatialAssistantGovernanceModel.reconcileConfirmingOwnerTarget(
                                confirming = prev.pendingOwnerConfirmation,
                                currentOwner = nextExtManagerId,
                                extensionTrusts = nextExtItems,
                                installedExtensions = cur.hubParity.extensions,
                                defaultRevision = nextExtDefaultRev,
                                snapshotIncomplete = nextExtIncomplete,
                                locallyUninstalledExtensionIds = projectedLocallyUninstalledIdsLocked(nextExtManagerId),
                                extensionsAuthoritative = cur.hubParity.extensionsAuthoritative,
                            )
                        }
                        val nextOwnerConfirmLoading = nextPendingOwnerConfirm != null && prev.ownerConfirmationLoading

                        val firstError = listOfNotNull(
                            bundle.standing.takeUnless { managerMutatedSinceStart && !managerChanged },
                            bundle.taskTrust.takeUnless { managerMutatedSinceStart && !managerChanged },
                            bundle.outbound.takeUnless { managerMutatedSinceStart && !managerChanged },
                            bundle.conversationCategories?.takeUnless { sessionMutatedSinceStart && !managerChanged && !sessionChanged },
                            extFetch.result.takeUnless { preservePrevExtTrust },
                            bundle.alwaysGrants?.takeUnless { sessionMutatedSinceStart && !managerChanged && !sessionChanged },
                            bundle.skills.takeUnless { skillsUpdatedSinceStart && !managerChanged },
                        ).filterIsInstance<SectionResult.Failed>().firstOrNull()?.error
                        val classified = firstError?.let(SpatialAssistantGovernanceModel::classifyError)

                        val shouldKeepFeedback = preserveFeedback ||
                            managerMutatedSinceStart ||
                            sessionMutatedSinceStart ||
                            preservePrevExtTrust ||
                            (!extOwnerChanged && prevExtOwnerMutated)

                        // P2-1 / R16-P2-2 / R35-P2-7: Only advance loadedManagerEpoch / loadedSessionEpoch when ALL
                        // sections in that scope resolved definitively; otherwise mark the scope epoch stale (-1L)
                        // even on same-scope refreshes so syncScope always retries transiently failed sections!
                        if (anyNetworkDefinitive) {
                            if (allManagerSectionsDefinitive) {
                                if (managerChanged || !managerMutatedSinceStart) {
                                    loadedManagerEpoch = startMgrEpoch
                                }
                            } else {
                                loadedManagerEpoch = -1L
                            }
                            if (allSessionSectionsDefinitive) {
                                if (sessionChanged || managerChanged || !sessionMutatedSinceStart) {
                                    loadedSessionEpoch = startSessEpoch
                                }
                            } else {
                                loadedSessionEpoch = -1L
                            }
                        }

                        // R18-P1-2 / R22-P1-6: Check retained restart-required revocation warnings strictly for concrete owner + session!
                        val activeRestartScope = ctx.activeSession?.key?.let { key ->
                            RestartWarningScope(
                                hubGen = ctx.hubGen,
                                effectiveManager = effectiveManager,
                                sessionKey = key,
                            )
                        }
                        val hasActiveRestartWarning = activeRestartScope != null && activeRestartScope in activeRestartWarnings
                        val deliverRestartWarning = anyNetworkDefinitive &&
                            activeRestartScope != null &&
                            undeliveredRestartWarnings.remove(activeRestartScope)
                        val nextAlwaysVerified = nextAlwaysError == null &&
                            nextAlwaysSupported &&
                            !nextAlwaysForbidden &&
                            !effectiveSessionContradicted &&
                            !sessionRecoveredFromContradiction
                        val (activeResetUnverified, activeResetBannerHash, activeResetRetryHash) = projectAlwaysResetStateLocked(
                            scope = activeRestartScope,
                            displayedGrants = nextAlways,
                            grantsVerified = nextAlwaysVerified,
                        )
                        val nextUnverifiedAlways = ctx.activeSession?.key?.let { key ->
                            unverifiedRevokedAlwaysGrants[effectiveManager to key]?.toSet()
                        }.orEmpty()
                        val nextUnverifiedStanding = unverifiedRevokedStandingIds[effectiveManager]?.toSet().orEmpty()
                        val nextUnverifiedTask = unverifiedRevokedTaskTrustKeys[effectiveManager]?.toSet().orEmpty()
                        val forceAggregateLoadError = !anyNetworkDefinitive && !deliverRestartWarning
                        val aggErrorKind = prev.feedbackErrorKind
                            ?: classified?.first
                            ?: SpatialAssistantGovernanceErrorKind.Failed
                        val aggErrorDetail = if (prev.feedbackErrorKind != null) prev.feedbackDetail else classified?.second
                        val aggErrorChanged = aggErrorKind != prev.feedbackErrorKind ||
                            aggErrorDetail != prev.feedbackDetail ||
                            prev.feedbackKind != null

                        cur.copy(
                            assistantGovernance = prev.copy(
                                hubGeneration = ctx.hubGen,
                                loadedManager = if (anyNetworkDefinitive || !prev.loaded) ctx.manager else prev.loadedManager,
                                loadedPinnedManager = if (anyNetworkDefinitive || !prev.loaded) effectiveManager else prev.loadedPinnedManager,
                                loadedPinnedManagerEpoch = if (anyNetworkDefinitive || !prev.loaded) {
                                    if (ctx.manager == null) sharedEpoch else 0L
                                } else {
                                    prev.loadedPinnedManagerEpoch
                                },
                                loadedSessionKey = if (anyNetworkDefinitive || !prev.loaded) ctx.activeSession?.key else prev.loadedSessionKey,
                                loaded = anyNetworkDefinitive,
                                loading = false,
                                alwaysGrants = nextAlways,
                                alwaysGrantsSupported = nextAlwaysSupported,
                                alwaysGrantsForbidden = nextAlwaysForbidden,
                                alwaysGrantsError = nextAlwaysError,
                                alwaysGrantRestartRequired = hasActiveRestartWarning,
                                alwaysGrantResetUnverified = activeResetUnverified,
                                alwaysGrantResetBannerHash = activeResetBannerHash,
                                alwaysGrantResetRetryHash = activeResetRetryHash,
                                unverifiedAlwaysGrantHashes = nextUnverifiedAlways,
                                conversationScopeContradicted = effectiveSessionContradicted,
                                standingList = nextStanding,
                                standingSupported = nextStandingSupported,
                                standingForbidden = nextStandingForbidden,
                                standingError = nextStandingError,
                                unverifiedStandingIds = nextUnverifiedStanding,
                                taskTrust = nextTaskTrust,
                                taskTrustSupported = nextTaskTrustSupported,
                                taskTrustForbidden = nextTaskTrustForbidden,
                                taskTrustError = nextTaskTrustError,
                                unverifiedTaskTrustKeys = nextUnverifiedTask,
                                outbound = nextOutbound,
                                outboundSupported = nextOutboundSupported,
                                outboundForbidden = nextOutboundForbidden,
                                outboundError = nextOutboundError,
                                outboundApprovalStatus = nextOutboundStatus,
                                outboundStateUnverified = nextOutboundUnverified,
                                conversationCategories = nextConvCats,
                                conversationCategoriesSupported = nextConvCatsSupported,
                                conversationCategoriesForbidden = nextConvCatsForbidden,
                                conversationCategoriesError = nextConvCatsError,
                                extensionTrustManagerId = nextExtManagerId,
                                extensionTrustOwnerEpoch = nextExtOwnerEpoch,
                                extensionTrusts = nextExtItems,
                                extensionTrustDefaultRevision = nextExtDefaultRev,
                                extensionTrustSupportsGrantPatch = nextExtSupportsPatch,
                                extensionTrustSupported = nextExtSupported,
                                extensionTrustForbidden = nextExtForbidden,
                                extensionTrustSnapshotIncomplete = nextExtIncomplete,
                                extensionTrustOwnerChecked = nextExtOwnerChecked,
                                extensionTrustCheckedDefaultManagerId = nextExtCheckedOwner,
                                extensionTrustCheckedOwnerEpoch = nextExtCheckedEpoch,
                                extensionTrustError = nextExtError,
                                locallyUninstalledExtensionIds = projectedLocallyUninstalledIdsLocked(nextExtManagerId),
                                pendingOwnerConfirmation = nextPendingOwnerConfirm,
                                ownerConfirmationLoading = nextOwnerConfirmLoading,
                                skills = nextSkills,
                                skillsSupported = nextSkillsSupported,
                                skillsForbidden = nextSkillsForbidden,
                                skillsUnavailableReason = nextSkillsReason,
                                skillsError = nextSkillsError,
                                selectedSkillName = if (skillScopeChanged) null else prev.selectedSkillName,
                                selectedSkillSource = if (skillScopeChanged) null else prev.selectedSkillSource,
                                selectedSkillFile = if (skillScopeChanged) SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY else prev.selectedSkillFile,
                                skillInspection = if (skillScopeChanged || shouldReloadInspectedSkill) null else prev.skillInspection,
                                skillInspectionLocallyTruncated = if (skillScopeChanged || shouldReloadInspectedSkill) false else prev.skillInspectionLocallyTruncated,
                                skillInspectionLoading = nextSkillInspectionLoading,
                                skillInspectionError = when {
                                    skillScopeChanged || shouldReloadInspectedSkill -> null
                                    deferredInspectFailError != null -> deferredInspectFailError.first
                                    else -> prev.skillInspectionError
                                },
                                skillInspectionErrorDetail = when {
                                    skillScopeChanged || shouldReloadInspectedSkill -> null
                                    deferredInspectFailError != null -> deferredInspectFailError.second
                                    else -> prev.skillInspectionErrorDetail
                                },
                                feedbackKind = when {
                                    deliverRestartWarning -> SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevokedRestartRequired
                                    forceAggregateLoadError -> null
                                    shouldKeepFeedback -> prev.feedbackKind
                                    else -> null
                                },
                                feedbackErrorKind = when {
                                    deliverRestartWarning -> null
                                    forceAggregateLoadError -> aggErrorKind
                                    shouldKeepFeedback -> prev.feedbackErrorKind
                                    else -> classified?.first
                                },
                                feedbackDetail = when {
                                    deliverRestartWarning -> null
                                    forceAggregateLoadError -> aggErrorDetail
                                    shouldKeepFeedback -> prev.feedbackDetail
                                    else -> classified?.second
                                },
                                feedbackNonce = if (deliverRestartWarning ||
                                    (forceAggregateLoadError && aggErrorChanged) ||
                                    (!shouldKeepFeedback && classified != null)
                                ) {
                                    prev.feedbackNonce + 1L
                                } else {
                                    prev.feedbackNonce
                                },
                            ),
                        )
                    }
                    // R42-P2-17 / R42-P2-18: Commit coordinator skill-inspection fields ONCE after CAS completes,
                    // reserving `reInspectReservedSeq` so a user Close or new skill selection after lock release
                    // cancels the deferred reinspection instead of being overwritten!
                    if (finalShouldCancelSkillDetail) {
                        cancelSkillDetailLocked()
                    }
                    pendingSkillReInspect = finalPendingSkillReInspect
                    reInspectAfterRefresh = finalReInspectAfterRefresh
                    reInspectReservedSeq = if (finalReInspectAfterRefresh != null) skillDetailSeq else null
                }
                if (needsFollowUpRefresh) {
                    refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
                } else {
                    reInspectAfterRefresh?.let { (reName, reFile, reMachineId) ->
                        loadSkillDetail(
                            skillName = reName,
                            file = reFile,
                            expectedHubGen = ctx.hubGen,
                            expectedMachineId = reMachineId ?: SpatialAssistantGovernanceModel.UNSPECIFIED_MACHINE_ID,
                            expectedSkillDetailSeq = reInspectReservedSeq,
                        )
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (kind, detail) = SpatialAssistantGovernanceModel.classifyError(e)
                finishRefreshError(ctx, kind, detail, preserveFeedback)
            }
        }

        synchronized(hubStorageLock) {
            if (isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) {
                refreshJob = job
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (refreshJob === job) {
                    refreshJob = null
                    hasInFlightRefresh = false
                    val strandedPendingInspect = pendingSkillReInspect != null && skillDetailJob == null
                    if (strandedPendingInspect) pendingSkillReInspect = null
                    if (isCurrentRefreshLocked(ctx.hubGen, ctx.seq) &&
                        (state.value.assistantGovernance.loading || strandedPendingInspect)
                    ) {
                        state.update { cur ->
                            cur.copy(
                                assistantGovernance = cur.assistantGovernance.copy(
                                    loading = false,
                                    skillInspectionLoading = if (strandedPendingInspect) false else cur.assistantGovernance.skillInspectionLoading,
                                ),
                            )
                        }
                    }
                }
            }
        }
    }

    fun revokeAlwaysGrant(
        keyHash: String,
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedGrant: AlwaysGrant? = null,
    ) {
        // P3-1: Do NOT trim before checking exact 64-lowercase-hex server format.
        if (!SpatialAssistantGovernanceModel.isValidAlwaysGrantHash(keyHash)) {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            sessionScoped = true,
            directDenialSection = DirectDenialSection.AlwaysGrants,
            precondition = { st, activeManager, activeSession ->
                val liveRow = st.assistantGovernance.alwaysGrants.firstOrNull { it.keyHash == keyHash }
                when {
                    activeSession == null -> SpatialAssistantGovernanceErrorKind.NoActiveConversation
                    !st.assistantGovernance.loaded ||
                        st.assistantGovernance.loadedManager != activeManager ||
                        st.assistantGovernance.loadedSessionKey != activeSession.key ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    st.assistantGovernance.alwaysGrantsForbidden -> SpatialAssistantGovernanceErrorKind.Forbidden
                    !st.assistantGovernance.alwaysGrantsSupported -> SpatialAssistantGovernanceErrorKind.Unsupported
                    // R30-P2-3 / R32-P2-5 / R35-P1-2: Reject ordinary revoke while grants are unverified/errored, or
                    // if the exact rendered grant disappeared, was replaced, or awaits reconciliation!
                    st.assistantGovernance.alwaysGrantsError != null ||
                        keyHash in st.assistantGovernance.unverifiedAlwaysGrantHashes ||
                        liveRow == null ||
                        (expectedGrant != null && liveRow != expectedGrant) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    else -> null
                }
            },
            atomicWireDispatch = true,
            preDispatchCheckLocked = { cur, ctx ->
                val expectedTarget = expectedGrant ?: ctx.startGovState?.alwaysGrants?.firstOrNull { it.keyHash == keyHash }
                val liveRow = cur.assistantGovernance.alwaysGrants.firstOrNull { it.keyHash == keyHash }
                val key = ctx.activeSession?.key
                val currentSnap = key?.let { alwaysSnapshotVersions[ctx.effectiveManager to it] ?: 0L } ?: 0L
                val latestObs = key?.let { latestObservedAlwaysGrants[ctx.effectiveManager to it] }
                    ?.takeIf { it.observedAtSnapVersion == currentSnap }
                val obsMatches = latestObs == null ||
                    latestObs.grants.firstOrNull { it.keyHash == keyHash } == expectedTarget
                cur.assistantGovernance.alwaysGrantsError == null &&
                    keyHash !in cur.assistantGovernance.unverifiedAlwaysGrantHashes &&
                    liveRow != null &&
                    liveRow == expectedTarget &&
                    obsMatches
            },
        ) { ctx ->
            val key = ctx.activeSession?.key ?: run {
                finishError(ctx, SpatialAssistantGovernanceErrorKind.NoActiveConversation, null, sessionScoped = true)
                return@launchMutation
            }
            val gate = ctx.dispatchGate
            val restartRequired = if (ctx.demoMode) {
                false
            } else {
                val wire = ctx.wireClient
                // R41-P2-7 / R42-P2-13 / R42-P2-14 / R43-P1-1: Verify live grant identity immediately before DELETE
                // using causal fetch-start ordering AND consulting any completed same-scope AlwaysGrants GET
                // observation (even while sibling refresh sections are still pending)!
                val expectedTarget = expectedGrant
                    ?: ctx.startGovState?.alwaysGrants?.firstOrNull { it.keyHash == keyHash }
                val (preflightStartSnap, preflightFetchSeq) = synchronized(hubStorageLock) {
                    (alwaysSnapshotVersions[ctx.effectiveManager to key] ?: 0L) to nextAlwaysFetchStartSeqLocked()
                }
                val freshGrants = try {
                    if (wire != null) {
                        wire.alwaysGrants(ctx.effectiveManager, key.sessionId)
                    } else {
                        val api = ctx.managerApi ?: run {
                            finishError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null, sessionScoped = true)
                            return@launchMutation
                        }
                        api.alwaysGrants(key)
                            ?: throw GovernanceUnsupportedException("always grants unavailable")
                    }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (e: Throwable) {
                    val (errKind, errDetail) = SpatialAssistantGovernanceModel.classifyError(e)
                    finishError(
                        ctx = ctx,
                        kind = errKind,
                        detail = errDetail,
                        sessionScoped = true,
                        directDenialSection = DirectDenialSection.AlwaysGrants,
                        directDenialDispatchSeq = preflightFetchSeq,
                    )
                    return@launchMutation
                }
                val grantChangedOrMissing = synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@launchMutation
                    val curSnap = alwaysSnapshotVersions[ctx.effectiveManager to key] ?: 0L
                    val latestObs = latestObservedAlwaysGrants[ctx.effectiveManager to key]
                        ?.takeIf { it.observedAtSnapVersion == curSnap }
                    val observedContradicts = latestObs != null &&
                        latestObs.grants.firstOrNull { it.keyHash == keyHash } != expectedTarget
                    val liveGrant = freshGrants.firstOrNull { it.keyHash == keyHash }
                    val liveGrantDrifted = liveGrant == null || (expectedTarget != null && liveGrant != expectedTarget)
                    val drifted = liveGrantDrifted || observedContradicts
                    val snapAdvanced = curSnap != preflightStartSnap
                    val newerCommitted = (alwaysCommittedFetchStartSeq[ctx.effectiveManager to key] ?: 0L) > preflightFetchSeq
                    val newerObserved = latestObs != null && latestObs.fetchStartSeq > preflightFetchSeq
                    val preflightFresh = (!snapAdvanced || !newerCommitted) && !newerObserved
                    if (liveGrantDrifted && preflightFresh) {
                        val cur = state.value
                        if (matchesSessionAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, key, ctx.startPinnedManagerEpoch)) {
                            val scope = RestartWarningScope(ctx.hubGen, ctx.effectiveManager, key)
                            recordObservedAlwaysGrantsForResetLocked(scope, freshGrants)
                            bumpAlwaysSnapshotVersionLocked(ctx.effectiveManager, key)
                            recordAlwaysCommittedSeqLocked(ctx.effectiveManager, key, preflightFetchSeq)
                            val (nextResetUnverified, nextResetBannerHash, nextResetRetryHash) = projectAlwaysResetStateLocked(
                                scope = scope,
                                displayedGrants = freshGrants,
                                grantsVerified = true,
                            )
                            state.update { s ->
                                s.copy(
                                    assistantGovernance = s.assistantGovernance.copy(
                                        alwaysGrants = freshGrants,
                                        alwaysGrantsError = null,
                                        alwaysGrantResetUnverified = nextResetUnverified,
                                        alwaysGrantResetBannerHash = nextResetBannerHash,
                                        alwaysGrantResetRetryHash = nextResetRetryHash,
                                    ),
                                )
                            }
                        }
                    }
                    drifted
                }
                if (grantChangedOrMissing) {
                    finishError(ctx, SpatialAssistantGovernanceErrorKind.Conflict, null, sessionScoped = true)
                    return@launchMutation
                }
                try {
                    if (assistantManagementOverride == null && wire is OkHttpSpatialGovernanceWireClient && gate != null) {
                        wire.revokeAlwaysGrantAtomic(
                            manager = ctx.effectiveManager,
                            sessionId = key.sessionId,
                            keyHash = keyHash,
                            beforeEnqueueLocked = gate::beforeEnqueueLocked,
                        )
                    } else {
                        val api = ctx.managerApi ?: run {
                            finishError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null, sessionScoped = true)
                            return@launchMutation
                        }
                        if (gate != null && !gate.beforeEnqueueLocked()) throw SpatialDispatchAbortedException()
                        api.revokeAlwaysGrant(key, keyHash)
                    }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (aborted: SpatialDispatchAbortedException) {
                    throw aborted
                } catch (e: Throwable) {
                    // R32-P1-3 / R33-P1-4: Server deletes persistent permission BEFORE calling assistant.permissions.reset
                    // (`server/internal/assistant/always.go:55-77`). On ambiguous Offline/Failed failure (including
                    // malformed DELETE acks), retain the originating grant identity with a session-scoped reset warning!
                    val committedCtx = gate?.committedContext() ?: ctx
                    val (errKind, errDetail) = SpatialAssistantGovernanceModel.classifyError(e)
                    if (errKind == SpatialAssistantGovernanceErrorKind.Offline ||
                        errKind == SpatialAssistantGovernanceErrorKind.Failed
                    ) {
                        val originalGrant = expectedGrant
                            ?: committedCtx.startGovState?.alwaysGrants?.firstOrNull { it.keyHash == keyHash }
                        handleAmbiguousAlwaysGrantRevokeFailure(
                            ctx = committedCtx,
                            sessionKey = key,
                            keyHash = keyHash,
                            originalGrant = originalGrant,
                            kind = errKind,
                            detail = errDetail,
                        )
                        return@launchMutation
                    }
                    throw e
                }
            }
            val committedCtx = gate?.committedContext() ?: ctx
            val notice = if (restartRequired) {
                SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevokedRestartRequired
            } else {
                SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevoked
            }
            val capturedAlwaysGrant = expectedGrant ?: committedCtx.startGovState?.alwaysGrants?.firstOrNull { it.keyHash == keyHash }
            val revokeScope = RestartWarningScope(
                hubGen = committedCtx.hubGen,
                effectiveManager = committedCtx.effectiveManager,
                sessionKey = key,
            )
            applyMutationAndFinish(
                ctx = committedCtx,
                notice = notice,
                sessionScoped = true,
                revokedAlwaysGrant = capturedAlwaysGrant,
                resolvedAlwaysReset = revokeScope to keyHash,
                restartWarningScope = if (restartRequired) revokeScope else null,
            ) { gov ->
                // R29-P1-9: Only evict the exact captured AlwaysGrant instance (matching keyHash + createdAt + toolName)
                // so a newly reissued grant with a newer createdAt can NEVER be silently hidden!
                val remaining = gov.alwaysGrants.filterNot { row ->
                    if (capturedAlwaysGrant != null) row == capturedAlwaysGrant else row.keyHash == keyHash
                }
                if (committedCtx.demoMode) {
                    demoAlwaysGrantsBySession[key] = remaining
                }
                val (nextResetUnverified, nextResetBannerHash, nextResetRetryHash) = projectAlwaysResetStateLocked(
                    scope = revokeScope,
                    displayedGrants = remaining,
                    grantsVerified = gov.alwaysGrantsError == null && gov.alwaysGrantsSupported && !gov.alwaysGrantsForbidden,
                )
                gov.copy(
                    alwaysGrants = remaining,
                    alwaysGrantRestartRequired = gov.alwaysGrantRestartRequired || restartRequired,
                    alwaysGrantResetUnverified = nextResetUnverified,
                    alwaysGrantResetBannerHash = nextResetBannerHash,
                    alwaysGrantResetRetryHash = nextResetRetryHash,
                )
            }
        }
    }

    /**
     * R32-P1-3 / R33-P1-4: Idempotently retries `DELETE /api/v1/assistant/conversations/{id}/always/{hash}` after an
     * ambiguous failure so the server re-runs `assistant.permissions.reset` even when the persistent row is already gone,
     * while rejecting any retry if a replacement grant with the same hash and a newer identity is currently displayed!
     */
    fun retryAlwaysGrantPermissionReset(
        keyHash: String,
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
    ) {
        if (!SpatialAssistantGovernanceModel.isValidAlwaysGrantHash(keyHash)) {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        var capturedOriginalGrant: AlwaysGrant? = null
        launchMutation(
            expectedHubGen = expectedHubGen,
            sessionScoped = true,
            directDenialSection = DirectDenialSection.AlwaysGrants,
            atomicWireDispatch = true,
            precondition = { st, activeManager, activeSession ->
                val scope = activeSession?.key?.let {
                    RestartWarningScope(currentGenLocked(), st.assistantGovernance.loadedPinnedManager, it)
                }
                val pending = scope?.let { unverifiedAlwaysResetsByScope[it]?.get(keyHash) }
                when {
                    activeSession == null -> SpatialAssistantGovernanceErrorKind.NoActiveConversation
                    !st.assistantGovernance.loaded ||
                        st.assistantGovernance.loadedManager != activeManager ||
                        st.assistantGovernance.loadedSessionKey != activeSession.key ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    st.assistantGovernance.alwaysGrantsForbidden -> SpatialAssistantGovernanceErrorKind.Forbidden
                    !st.assistantGovernance.alwaysGrantsSupported -> SpatialAssistantGovernanceErrorKind.Unsupported
                    // R34-P1-3: Require a successfully verified grant snapshot (alwaysGrantsError == null) and no
                    // observed or displayed replacement grant before permitting destructive Retry Reset!
                    st.assistantGovernance.alwaysGrantsError != null ||
                        !st.assistantGovernance.alwaysGrantResetUnverified ||
                        pending == null ||
                        isAlwaysResetBlockedByReplacementLocked(pending, st.assistantGovernance.alwaysGrants) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    else -> {
                        capturedOriginalGrant = pending.originalGrant
                        null
                    }
                }
            },
            preDispatchCheckLocked = { cur, ctx ->
                val key = ctx.activeSession?.key
                val scope = key?.let { RestartWarningScope(ctx.hubGen, ctx.effectiveManager, it) }
                val pending = scope?.let { unverifiedAlwaysResetsByScope[it]?.get(keyHash) }
                val currentSnap = key?.let { alwaysSnapshotVersions[ctx.effectiveManager to it] ?: 0L } ?: 0L
                val latestObs = key?.let { latestObservedAlwaysGrants[ctx.effectiveManager to it] }
                    ?.takeIf { it.observedAtSnapVersion == currentSnap }
                val obsBlocked = pending != null && latestObs != null &&
                    isAlwaysResetBlockedByReplacementLocked(pending, latestObs.grants)
                val allowed = cur.assistantGovernance.alwaysGrantsError == null &&
                    cur.assistantGovernance.alwaysGrantsSupported &&
                    !cur.assistantGovernance.alwaysGrantsForbidden &&
                    cur.assistantGovernance.alwaysGrantResetUnverified &&
                    pending != null &&
                    !isAlwaysResetBlockedByReplacementLocked(pending, cur.assistantGovernance.alwaysGrants) &&
                    !obsBlocked
                if (allowed) {
                    capturedOriginalGrant = pending.originalGrant
                }
                allowed
            },
        ) { ctx ->
            val key = ctx.activeSession?.key ?: run {
                finishError(ctx, SpatialAssistantGovernanceErrorKind.NoActiveConversation, null, sessionScoped = true)
                return@launchMutation
            }
            val gate = ctx.dispatchGate
            val restartRequired = if (ctx.demoMode) {
                false
            } else {
                val wire = ctx.wireClient
                // R40-P2-6 / R42-P2-13 / R42-P2-14 / R43-P1-1: Fetch fresh live grants with causal ordering immediately
                // before DELETE and consult completed same-scope AlwaysGrants GET observations!
                val (preflightStartSnap, preflightFetchSeq) = synchronized(hubStorageLock) {
                    (alwaysSnapshotVersions[ctx.effectiveManager to key] ?: 0L) to nextAlwaysFetchStartSeqLocked()
                }
                val freshGrants = try {
                    if (wire != null) {
                        wire.alwaysGrants(ctx.effectiveManager, key.sessionId)
                    } else {
                        val api = ctx.managerApi ?: run {
                            finishError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null, sessionScoped = true)
                            return@launchMutation
                        }
                        api.alwaysGrants(key)
                            ?: throw GovernanceUnsupportedException("always grants unavailable")
                    }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (e: Throwable) {
                    val (errKind, errDetail) = SpatialAssistantGovernanceModel.classifyError(e)
                    finishError(
                        ctx = ctx,
                        kind = errKind,
                        detail = errDetail,
                        sessionScoped = true,
                        directDenialSection = DirectDenialSection.AlwaysGrants,
                        directDenialDispatchSeq = preflightFetchSeq,
                    )
                    return@launchMutation
                }
                val blockedByLiveReplacement = synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@launchMutation
                    val scope = RestartWarningScope(ctx.hubGen, ctx.effectiveManager, key)
                    val curSnap = alwaysSnapshotVersions[ctx.effectiveManager to key] ?: 0L
                    val latestObs = latestObservedAlwaysGrants[ctx.effectiveManager to key]
                        ?.takeIf { it.observedAtSnapVersion == curSnap }
                    val snapAdvanced = curSnap != preflightStartSnap
                    val newerCommitted = (alwaysCommittedFetchStartSeq[ctx.effectiveManager to key] ?: 0L) > preflightFetchSeq
                    val newerObserved = latestObs != null && latestObs.fetchStartSeq > preflightFetchSeq
                    val preflightFresh = (!snapAdvanced || !newerCommitted) && !newerObserved
                    if (preflightFresh) {
                        recordObservedAlwaysGrantsForResetLocked(scope, freshGrants)
                    }
                    val pendingNow = unverifiedAlwaysResetsByScope[scope]?.get(keyHash)
                    val freshBlocked = pendingNow == null || isAlwaysResetBlockedByReplacementLocked(pendingNow, freshGrants)
                    val obsBlocked = pendingNow != null && latestObs != null &&
                        isAlwaysResetBlockedByReplacementLocked(pendingNow, latestObs.grants)
                    val blocked = freshBlocked || obsBlocked
                    if (freshBlocked && preflightFresh) {
                        val cur = state.value
                        if (matchesSessionAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, key, ctx.startPinnedManagerEpoch)) {
                            bumpAlwaysSnapshotVersionLocked(ctx.effectiveManager, key)
                            recordAlwaysCommittedSeqLocked(ctx.effectiveManager, key, preflightFetchSeq)
                            val (nextResetUnverified, nextResetBannerHash, nextResetRetryHash) = projectAlwaysResetStateLocked(
                                scope = scope,
                                displayedGrants = freshGrants,
                                grantsVerified = true,
                            )
                            state.update { s ->
                                s.copy(
                                    assistantGovernance = s.assistantGovernance.copy(
                                        alwaysGrants = freshGrants,
                                        alwaysGrantsError = null,
                                        alwaysGrantResetUnverified = nextResetUnverified,
                                        alwaysGrantResetBannerHash = nextResetBannerHash,
                                        alwaysGrantResetRetryHash = nextResetRetryHash,
                                    ),
                                )
                            }
                        }
                    }
                    blocked
                }
                if (blockedByLiveReplacement) {
                    finishError(ctx, SpatialAssistantGovernanceErrorKind.Conflict, null, sessionScoped = true)
                    return@launchMutation
                }
                try {
                    if (assistantManagementOverride == null && wire is OkHttpSpatialGovernanceWireClient && gate != null) {
                        wire.revokeAlwaysGrantAtomic(
                            manager = ctx.effectiveManager,
                            sessionId = key.sessionId,
                            keyHash = keyHash,
                            beforeEnqueueLocked = gate::beforeEnqueueLocked,
                        )
                    } else {
                        val api = ctx.managerApi ?: run {
                            finishError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null, sessionScoped = true)
                            return@launchMutation
                        }
                        if (gate != null && !gate.beforeEnqueueLocked()) throw SpatialDispatchAbortedException()
                        api.revokeAlwaysGrant(key, keyHash)
                    }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (aborted: SpatialDispatchAbortedException) {
                    throw aborted
                } catch (e: Throwable) {
                    val committedCtx = gate?.committedContext() ?: ctx
                    val (errKind, errDetail) = SpatialAssistantGovernanceModel.classifyError(e)
                    if (errKind == SpatialAssistantGovernanceErrorKind.Offline ||
                        errKind == SpatialAssistantGovernanceErrorKind.Failed
                    ) {
                        handleAmbiguousAlwaysGrantRevokeFailure(
                            ctx = committedCtx,
                            sessionKey = key,
                            keyHash = keyHash,
                            originalGrant = capturedOriginalGrant,
                            kind = errKind,
                            detail = errDetail,
                        )
                        return@launchMutation
                    }
                    throw e
                }
            }
            val committedCtx = gate?.committedContext() ?: ctx
            val notice = if (restartRequired) {
                SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevokedRestartRequired
            } else {
                SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevoked
            }
            val retryScope = RestartWarningScope(
                hubGen = committedCtx.hubGen,
                effectiveManager = committedCtx.effectiveManager,
                sessionKey = key,
            )
            applyMutationAndFinish(
                ctx = committedCtx,
                notice = notice,
                sessionScoped = true,
                revokedAlwaysGrant = capturedOriginalGrant,
                resolvedAlwaysReset = retryScope to keyHash,
                restartWarningScope = if (restartRequired) retryScope else null,
            ) { gov ->
                val remaining = if (capturedOriginalGrant != null) {
                    gov.alwaysGrants.filterNot { row -> row == capturedOriginalGrant }
                } else {
                    gov.alwaysGrants
                }
                if (committedCtx.demoMode) {
                    demoAlwaysGrantsBySession[key] = remaining
                }
                val (nextResetUnverified, nextResetBannerHash, nextResetRetryHash) = projectAlwaysResetStateLocked(
                    scope = retryScope,
                    displayedGrants = remaining,
                    grantsVerified = gov.alwaysGrantsError == null && gov.alwaysGrantsSupported && !gov.alwaysGrantsForbidden,
                )
                gov.copy(
                    alwaysGrants = remaining,
                    alwaysGrantRestartRequired = gov.alwaysGrantRestartRequired || restartRequired,
                    alwaysGrantResetUnverified = nextResetUnverified,
                    alwaysGrantResetBannerHash = nextResetBannerHash,
                    alwaysGrantResetRetryHash = nextResetRetryHash,
                )
            }
        }
    }

    fun revokeStandingAuthorization(
        id: String,
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedStanding: StandingAuthorization? = null,
    ) {
        val cleanId = SpatialAssistantGovernanceModel.normalizePathSegmentId(id) ?: run {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            directDenialSection = DirectDenialSection.Standing,
            precondition = { st, activeManager, activeSession ->
                val liveRow = st.assistantGovernance.standingList.authorizations.firstOrNull { it.id == cleanId }
                when {
                    !st.assistantGovernance.loaded ||
                        st.assistantGovernance.loadedManager != activeManager ||
                        st.assistantGovernance.loadedSessionKey != activeSession?.key ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    st.assistantGovernance.standingForbidden -> SpatialAssistantGovernanceErrorKind.Forbidden
                    !st.assistantGovernance.standingSupported -> SpatialAssistantGovernanceErrorKind.Unsupported
                    cleanId in st.assistantGovernance.unverifiedStandingIds ||
                        liveRow == null ||
                        (expectedStanding != null && liveRow != expectedStanding) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    else -> null
                }
            },
            atomicWireDispatch = true,
            preDispatchCheckLocked = { cur, ctx ->
                val expectedTarget = expectedStanding ?: ctx.startGovState?.standingList?.authorizations?.firstOrNull { it.id == cleanId }
                val liveRow = cur.assistantGovernance.standingList.authorizations.firstOrNull { it.id == cleanId }
                cleanId !in cur.assistantGovernance.unverifiedStandingIds &&
                    liveRow != null &&
                    liveRow == expectedTarget
            },
        ) { ctx ->
            val gate = ctx.dispatchGate
            val returnedStandingRevision: Long? = if (!ctx.demoMode) {
                val wire = ctx.wireClient
                try {
                    if ((assistantManagementOverride == null || assistantManagementOverride is HttpAssistantManagement) &&
                        wire is OkHttpSpatialGovernanceWireClient &&
                        gate != null
                    ) {
                        wire.revokeStandingAuthorizationAtomic(
                            manager = ctx.effectiveManager,
                            id = cleanId,
                            beforeEnqueueLocked = gate::beforeEnqueueLocked,
                        )
                    } else {
                        val api = ctx.managerApi ?: run {
                            finishError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null)
                            return@launchMutation
                        }
                        if (gate != null && !gate.beforeEnqueueLocked()) throw SpatialDispatchAbortedException()
                        api.revokeStandingAuthorization(cleanId)
                        null
                    }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (aborted: SpatialDispatchAbortedException) {
                    throw aborted
                } catch (e: Throwable) {
                    // R34-P1-4: On ambiguous/malformed standing DELETE response, do NOT delete locally or advance
                    // standingCommittedRevision; mark the row unverified and reconcile authoritatively!
                    val committedErrCtx = gate?.committedContext() ?: ctx
                    val (errKind, errDetail) = SpatialAssistantGovernanceModel.classifyError(e)
                    if (errKind == SpatialAssistantGovernanceErrorKind.Offline ||
                        errKind == SpatialAssistantGovernanceErrorKind.Failed
                    ) {
                        handleAmbiguousStandingRevokeFailure(committedErrCtx, cleanId, errKind, errDetail)
                        return@launchMutation
                    }
                    throw e
                }
            } else {
                null
            }
            val committedCtx = gate?.committedContext() ?: ctx
            val capturedStanding = expectedStanding ?: committedCtx.startGovState?.standingList?.authorizations?.firstOrNull { it.id == cleanId }
            val startStandingRev = committedCtx.startGovState?.standingList?.revision
            // R34-P2-5 / R35-P2-6: Because a concurrent client can replace A with B in a single revision (`startRev + 1`)
            // and DELETE A then returns that unchanged `startRev + 1` revision without the list body
            // (`server/internal/assistant/standing_authorizations.go:150-185,377-390`), ALWAYS advance the committed
            // revision watermark to `max(returnedStandingRevision, startRev + 1)` while deferring local list revision
            // advancement to an authoritative follow-up refresh in live mode!
            val standingNeedsAuthoritativeReconcile = !committedCtx.demoMode
            val minPostDeleteRev = if (!committedCtx.demoMode) {
                listOfNotNull(
                    returnedStandingRevision,
                    startStandingRev?.let { it + 1L },
                ).maxOrNull()
            } else {
                null
            }
            applyMutationAndFinish(
                ctx = committedCtx,
                notice = SpatialAssistantGovernanceNoticeKind.StandingRevoked,
                standingMutated = true,
                revokedStanding = capturedStanding,
                returnedStandingRevision = minPostDeleteRev,
                standingRevisionJumped = standingNeedsAuthoritativeReconcile,
            ) { gov ->
                // R30-P1-8 / R33-P2-1 / R34-P2-5 / R35-P2-6: Only evict the exact captured StandingAuthorization row;
                // never stamp an unverified post-delete revision onto the local list before follow-up GET reconciles it!
                gov.copy(
                    standingList = gov.standingList.copy(
                        revision = if (standingNeedsAuthoritativeReconcile) {
                            gov.standingList.revision
                        } else {
                            maxOf(gov.standingList.revision, minPostDeleteRev ?: gov.standingList.revision)
                        },
                        authorizations = gov.standingList.authorizations.filterNot { row ->
                            if (capturedStanding != null) row == capturedStanding else row.id == cleanId
                        },
                    ),
                )
            }
        }
    }

    fun revokeTaskTrust(
        key: String,
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedTaskTrust: TaskTrustKind? = null,
    ) {
        val cleanKey = key.trim()
        if (cleanKey.isEmpty()) {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            directDenialSection = DirectDenialSection.TaskTrust,
            precondition = { st, activeManager, activeSession ->
                val liveRow = st.assistantGovernance.taskTrust.firstOrNull { it.key == cleanKey }
                when {
                    !st.assistantGovernance.loaded ||
                        st.assistantGovernance.loadedManager != activeManager ||
                        st.assistantGovernance.loadedSessionKey != activeSession?.key ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    st.assistantGovernance.taskTrustForbidden -> SpatialAssistantGovernanceErrorKind.Forbidden
                    !st.assistantGovernance.taskTrustSupported -> SpatialAssistantGovernanceErrorKind.Unsupported
                    cleanKey in st.assistantGovernance.unverifiedTaskTrustKeys ||
                        liveRow == null ||
                        (expectedTaskTrust != null && liveRow != expectedTaskTrust) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    else -> null
                }
            },
            atomicWireDispatch = true,
            preDispatchCheckLocked = { cur, ctx ->
                val expectedTarget = expectedTaskTrust ?: ctx.startGovState?.taskTrust?.firstOrNull { it.key == cleanKey }
                val liveRow = cur.assistantGovernance.taskTrust.firstOrNull { it.key == cleanKey }
                cleanKey !in cur.assistantGovernance.unverifiedTaskTrustKeys &&
                    liveRow != null &&
                    liveRow == expectedTarget
            },
        ) { ctx ->
            val gate = ctx.dispatchGate
            if (!ctx.demoMode) {
                val wire = ctx.wireClient
                try {
                    if ((assistantManagementOverride == null || assistantManagementOverride is HttpAssistantManagement) &&
                        wire is OkHttpSpatialGovernanceWireClient &&
                        gate != null
                    ) {
                        wire.revokeTaskTrustAtomic(
                            manager = ctx.effectiveManager,
                            key = cleanKey,
                            beforeEnqueueLocked = gate::beforeEnqueueLocked,
                        )
                    } else {
                        val api = ctx.managerApi ?: run {
                            finishError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null)
                            return@launchMutation
                        }
                        if (gate != null && !gate.beforeEnqueueLocked()) throw SpatialDispatchAbortedException()
                        api.revokeTaskTrust(cleanKey)
                    }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (aborted: SpatialDispatchAbortedException) {
                    throw aborted
                } catch (e: Throwable) {
                    val isAlreadyForgotten = SpatialAssistantGovernanceModel.httpStatusOf(e) == 404 &&
                        !SpatialAssistantGovernanceModel.isNoManagerError(e)
                    if (!isAlreadyForgotten) {
                        // R34-P1-4: On ambiguous/malformed task-trust DELETE response, keep row marked unverified
                        // and trigger authoritative reconciliation instead of reporting false success!
                        val committedErrCtx = gate?.committedContext() ?: ctx
                        val (errKind, errDetail) = SpatialAssistantGovernanceModel.classifyError(e)
                        if (errKind == SpatialAssistantGovernanceErrorKind.Offline ||
                            errKind == SpatialAssistantGovernanceErrorKind.Failed
                        ) {
                            handleAmbiguousTaskTrustRevokeFailure(committedErrCtx, cleanKey, errKind, errDetail)
                            return@launchMutation
                        }
                        throw e
                    }
                }
            }
            val committedCtx = gate?.committedContext() ?: ctx
            val capturedTaskTrust = expectedTaskTrust ?: committedCtx.startGovState?.taskTrust?.firstOrNull { it.key == cleanKey }
            applyMutationAndFinish(
                ctx = committedCtx,
                notice = SpatialAssistantGovernanceNoticeKind.TaskTrustRevoked,
                revokedTaskTrust = capturedTaskTrust,
            ) { gov ->
                // R30-P1-8: Only evict the exact captured TaskTrustKind row so a replacement row with
                // the same key and changed trust details is never silently hidden!
                gov.copy(
                    taskTrust = gov.taskTrust.filterNot { row ->
                        if (capturedTaskTrust != null) row == capturedTaskTrust else row.key == cleanKey
                    },
                )
            }
        }
    }

    fun setAgentCommunication(
        enabled: Boolean,
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            directDenialSection = DirectDenialSection.Outbound,
            atomicWireDispatch = true,
            precondition = { st, activeManager, activeSession ->
                when {
                    !st.assistantGovernance.loaded ||
                        st.assistantGovernance.loadedManager != activeManager ||
                        st.assistantGovernance.loadedSessionKey != activeSession?.key ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    st.assistantGovernance.outboundForbidden -> SpatialAssistantGovernanceErrorKind.Forbidden
                    !st.assistantGovernance.outboundSupported -> SpatialAssistantGovernanceErrorKind.Unsupported
                    st.assistantGovernance.outbound == null -> SpatialAssistantGovernanceErrorKind.Conflict
                    // R18-P2-2 / R19-P2-1 / R22-P1-6 / R37-P2-10: Block directional toggle requests while previous
                    // approval reconciliation is unverified OR the latest outbound refresh failed!
                    st.assistantGovernance.outboundError != null ||
                        st.assistantGovernance.outboundStateUnverified ||
                        (activeManager ?: st.assistantGovernance.loadedPinnedManager) in unverifiedOutboundManagers ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    else -> null
                }
            },
            preDispatchCheckLocked = { cur, ctx ->
                cur.assistantGovernance.outbound == ctx.startGovState?.outbound
            },
        ) { ctx ->
            if (ctx.demoMode) {
                val curOutbound = ctx.startGovState?.outbound ?: OutboundMessagesState()
                if (curOutbound.agentCommunication == enabled) {
                    applyMutationAndFinish(ctx, SpatialAssistantGovernanceNoticeKind.OutboundUnchanged) { gov ->
                        gov.copy(
                            outbound = (gov.outbound ?: OutboundMessagesState()).copy(
                                agentCommunication = enabled,
                                approvalId = null,
                            ),
                            outboundApprovalStatus = OutboundApprovalStatus.Unchanged,
                        )
                    }
                    return@launchMutation
                }
                applyMutationAndFinish(ctx, SpatialAssistantGovernanceNoticeKind.OutboundApprovalPending) { gov ->
                    gov.copy(
                        outbound = (gov.outbound ?: OutboundMessagesState()).copy(
                            approvalId = "demo-outbound-approval-${if (enabled) "on" else "off"}",
                        ),
                        outboundApprovalStatus = OutboundApprovalStatus.Pending,
                    )
                }
                return@launchMutation
            }
            val wire = ctx.wireClient ?: run {
                finishError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null)
                return@launchMutation
            }
            val gate = ctx.dispatchGate
            // P2-2 / R21-P1-5 / R25-P1-3 / R28-P1-1 / R31-P1-5 / R32-P1-1: Validate scope, reserve causal dispatch
            // sequence + snapshot version, and enqueue the non-suspending HTTP call atomically under ONE lock!
            val result = try {
                if (gate != null) {
                    wire.setAgentCommunicationAtomic(ctx.effectiveManager, enabled, gate::beforeEnqueueLocked)
                } else {
                    wire.setAgentCommunication(ctx.effectiveManager, enabled)
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (aborted: SpatialDispatchAbortedException) {
                throw aborted
            } catch (e: Throwable) {
                val committedErrCtx = gate?.committedContext() ?: ctx
                val directRestriction = classifyDirectOutboundRestriction(e)
                if (directRestriction != null) {
                    applyOutboundMutationRestriction(
                        ctx = committedErrCtx,
                        restriction = directRestriction,
                        resolvedApprovalId = null,
                        markUnverified = false,
                        consumeApproval = false,
                        expectedOutboundSnapVer = committedErrCtx.startOutboundSnapshotVersion,
                        reconcileFetchStartSeq = committedErrCtx.dispatchSeq,
                    )
                    return@launchMutation
                }
                // R30-P1-7: On ambiguous Offline/Failed POST outcome (timeout/5xx/transport drop after server may have
                // applied the change or created an approval), invalidate outbound state, disable directional edits,
                // preserve failure feedback, and reconcile immediately!
                val (errKind, errDetail) = SpatialAssistantGovernanceModel.classifyError(e)
                if (errKind == SpatialAssistantGovernanceErrorKind.Offline ||
                    errKind == SpatialAssistantGovernanceErrorKind.Failed
                ) {
                    handleAmbiguousOutboundPostFailure(committedErrCtx, errKind, errDetail)
                    return@launchMutation
                }
                throw e
            }
            val committedCtx = gate?.committedContext() ?: ctx
            val postStartOutboundSnapVer = committedCtx.startOutboundSnapshotVersion
            val postFetchStartSeq = committedCtx.dispatchSeq
            when (result.status) {
                OutboundApprovalStatus.Pending -> {
                    // R31-P1-4: A Pending result without a usable approvalId cannot be polled or reconciled; treat as
                    // an ambiguous POST outcome so directional edits are blocked until authoritative GET reconciles!
                    if (result.approvalId.isNullOrBlank()) {
                        handleAmbiguousOutboundPostFailure(ctx, SpatialAssistantGovernanceErrorKind.Failed, null)
                        return@launchMutation
                    }
                    // R25-P1-3 / R26-P2-1 / R30-P1-3: Determine adoption eligibility BEFORE recording a verified commit;
                    // if superseded or rotated onto the same displayed owner, mark unverified & reconcile!
                    var shouldFollowUpRefresh = false
                    synchronized(hubStorageLock) {
                        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                        val prevMgrEpoch = managerWriteEpochs[ctx.effectiveManager] ?: 0L
                        val nextMgrEpoch = bumpManagerEpochLocked(ctx.effectiveManager)
                        val outboundSuperseded =
                            (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) != postStartOutboundSnapVer
                        val prevGovSnap = state.value.assistantGovernance
                        val scopeMatches = matchesManagerAndActiveLocked(
                            state.value,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                        )
                        result.approvalId?.takeIf(String::isNotBlank)?.let {
                            consumedApprovalIds.remove(ctx.effectiveManager to it)
                        }
                        if (outboundSuperseded) {
                            loadedManagerEpoch = -1L
                            recordOutboundUnverifiedLocked(ctx.effectiveManager)
                            shouldFollowUpRefresh = true
                        } else if (!scopeMatches) {
                            loadedManagerEpoch = -1L
                            recordOutboundUnverifiedLocked(ctx.effectiveManager)
                            if (prevGovSnap.loaded && prevGovSnap.loadedPinnedManager == ctx.effectiveManager) {
                                shouldFollowUpRefresh = true
                            }
                        } else {
                            bumpOutboundSnapshotVersionLocked(ctx.effectiveManager)
                            recordOutboundCommittedSeqLocked(ctx.effectiveManager, postFetchStartSeq)
                            outboundDeniedAsForbidden.remove(ctx.effectiveManager)
                        }
                        state.update { cur ->
                            val prev = cur.assistantGovernance
                            if (outboundSuperseded) {
                                val clearDisplayed = prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outbound = if (clearDisplayed) null else prev.outbound,
                                        outboundApprovalStatus = if (clearDisplayed) null else prev.outboundApprovalStatus,
                                        outboundStateUnverified = if (clearDisplayed) true else prev.outboundStateUnverified,
                                    ),
                                )
                            } else if (!scopeMatches ||
                                !matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                            ) {
                                val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outbound = if (sameOwnerPanel) null else prev.outbound,
                                        outboundApprovalStatus = if (sameOwnerPanel) null else prev.outboundApprovalStatus,
                                        outboundStateUnverified = if (sameOwnerPanel) true else prev.outboundStateUnverified,
                                    ),
                                )
                            } else {
                                if (loadedManagerEpoch == prevMgrEpoch) loadedManagerEpoch = nextMgrEpoch
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outbound = (prev.outbound ?: OutboundMessagesState()).copy(
                                            approvalId = result.approvalId,
                                        ),
                                        outboundApprovalStatus = OutboundApprovalStatus.Pending,
                                        outboundSupported = true,
                                        outboundForbidden = false,
                                        outboundError = null,
                                        feedbackKind = SpatialAssistantGovernanceNoticeKind.OutboundApprovalPending,
                                        feedbackErrorKind = null,
                                        feedbackDetail = null,
                                        feedbackNonce = prev.feedbackNonce + 1L,
                                    ),
                                )
                            }
                        }
                    }
                    if (shouldFollowUpRefresh) {
                        // R27-P2-1: Do NOT suppress follow-up 503 failure feedback after a superseded Pending POST!
                        refresh(expectedHubGen = ctx.hubGen, preserveFeedback = false)
                    }
                }
                OutboundApprovalStatus.Unchanged -> {
                    val (startOutboundSnapVer, unchangedFetchStartSeq) = synchronized(hubStorageLock) {
                        (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) to nextOutboundFetchStartSeqLocked()
                    }
                    val reconcileRes = fetchOutboundReconciliation(wire, ctx.effectiveManager)
                    if (reconcileRes is SectionResult.Forbidden || reconcileRes is SectionResult.Unsupported) {
                        applyOutboundMutationRestriction(
                            ctx = ctx,
                            restriction = reconcileRes,
                            resolvedApprovalId = null,
                            markUnverified = false,
                            expectedOutboundSnapVer = startOutboundSnapVer,
                            reconcileFetchStartSeq = unchangedFetchStartSeq,
                        )
                        return@launchMutation
                    }
                    val refreshed = (reconcileRes as? SectionResult.Loaded)?.value
                    var shouldFollowUpRefresh = false
                    synchronized(hubStorageLock) {
                        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                        val prevMgrEpoch = managerWriteEpochs[ctx.effectiveManager] ?: 0L
                        val nextMgrEpoch = bumpManagerEpochLocked(ctx.effectiveManager)
                        val outboundSuperseded = (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) != startOutboundSnapVer
                        val prevGovSnap = state.value.assistantGovernance
                        val cleanedRefreshedSnap = stripConsumedApprovalIdLocked(refreshed, ctx.effectiveManager)
                        val displayedAlreadyMatches = cleanedRefreshedSnap != null &&
                            prevGovSnap.loaded &&
                            prevGovSnap.loadedPinnedManager == ctx.effectiveManager &&
                            prevGovSnap.outbound == cleanedRefreshedSnap
                        val canCommitPostNow = matchesManagerAndActiveLocked(
                            state.value,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                        )
                        if (outboundSuperseded && !displayedAlreadyMatches) {
                            loadedManagerEpoch = -1L
                            recordOutboundUnverifiedLocked(ctx.effectiveManager)
                            shouldFollowUpRefresh = true
                        } else if (!outboundSuperseded && !canCommitPostNow) {
                            if (refreshed != null) {
                                loadedManagerEpoch = -1L
                                recordOutboundUnverifiedLocked(ctx.effectiveManager)
                                if (prevGovSnap.loaded && prevGovSnap.loadedPinnedManager == ctx.effectiveManager) {
                                    shouldFollowUpRefresh = true
                                }
                            }
                        } else if (!outboundSuperseded && refreshed != null) {
                            bumpOutboundSnapshotVersionLocked(ctx.effectiveManager)
                            recordOutboundCommittedSeqLocked(ctx.effectiveManager, unchangedFetchStartSeq)
                            outboundDeniedAsForbidden.remove(ctx.effectiveManager)
                            unverifiedOutboundManagers.remove(ctx.effectiveManager)
                        }
                        state.update { cur ->
                            val prev = cur.assistantGovernance
                            if (outboundSuperseded) {
                                val clearDisplayed = !displayedAlreadyMatches &&
                                    prev.loaded &&
                                    prev.loadedPinnedManager == ctx.effectiveManager
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outbound = if (clearDisplayed) null else prev.outbound,
                                        outboundApprovalStatus = if (clearDisplayed) null else prev.outboundApprovalStatus,
                                        outboundStateUnverified = if (clearDisplayed) true else prev.outboundStateUnverified,
                                    ),
                                )
                            } else if (!canCommitPostNow) {
                                val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outboundStateUnverified = if (sameOwnerPanel && refreshed != null) true else prev.outboundStateUnverified,
                                    ),
                                )
                            } else {
                                if (refreshed != null && loadedManagerEpoch == prevMgrEpoch) {
                                    loadedManagerEpoch = nextMgrEpoch
                                }
                                // P2-3: Never consume an unrelated pending privacy/identity approval on an Unchanged communication toggle!
                                val cleanedRefreshed = stripConsumedApprovalIdLocked(refreshed, ctx.effectiveManager)
                                val nextOutbound = cleanedRefreshed ?: (prev.outbound ?: OutboundMessagesState()).copy(
                                    agentCommunication = enabled,
                                )
                                val nextStatus = if (!nextOutbound.approvalId.isNullOrBlank()) {
                                    OutboundApprovalStatus.Pending
                                } else {
                                    OutboundApprovalStatus.Unchanged
                                }
                                // R30-P2-2: Reset capability & error flags atomically when adopting a verified GET!
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outbound = nextOutbound,
                                        outboundApprovalStatus = nextStatus,
                                        outboundStateUnverified = if (refreshed != null) false else prev.outboundStateUnverified,
                                        outboundSupported = if (refreshed != null) true else prev.outboundSupported,
                                        outboundForbidden = if (refreshed != null) false else prev.outboundForbidden,
                                        outboundError = if (refreshed != null) null else prev.outboundError,
                                        feedbackKind = SpatialAssistantGovernanceNoticeKind.OutboundUnchanged,
                                        feedbackErrorKind = null,
                                        feedbackDetail = null,
                                        feedbackNonce = prev.feedbackNonce + 1L,
                                    ),
                                )
                            }
                        }
                    }
                    if (shouldFollowUpRefresh) {
                        refresh(expectedHubGen = ctx.hubGen, preserveFeedback = false)
                    }
                }
                OutboundApprovalStatus.Approved -> {
                    // R21-P2-12 / R22-P1-5 / R23-P1-5 / R24-P1-4 / R25-P1-4 / R28-P1-1 / R29-P1-1 / R29-P1-5:
                    // Capture snapshot version & causal fetch-start seq INSIDE each child coroutine right before dispatch!
                    val (outFetch, standingReconciled) = coroutineScope {
                        val outDef = async {
                            val (outboundStartSnapVer, outboundReconcileStartSeq) = synchronized(hubStorageLock) {
                                (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) to nextOutboundFetchStartSeqLocked()
                            }
                            val res = fetchOutboundReconciliation(wire, ctx.effectiveManager)
                            if (res is SectionResult.Forbidden || res is SectionResult.Unsupported) {
                                commitImmediateOutboundReconcileRestriction(
                                    hubGen = ctx.hubGen,
                                    manager = ctx.manager,
                                    effectiveManager = ctx.effectiveManager,
                                    startPinnedManagerEpoch = ctx.startPinnedManagerEpoch,
                                    restriction = res,
                                    expectedOutboundSnapVer = outboundStartSnapVer,
                                    reconcileFetchStartSeq = outboundReconcileStartSeq,
                                    resolvedApprovalId = result.approvalId,
                                    markUnverified = true,
                                    isCurrentCheck = { isCurrentMutationLocked(ctx.hubGen, ctx.seq) },
                                )
                            } else {
                                OutboundReconcileFetch(
                                    result = res,
                                    expectedOutboundSnapVer = outboundStartSnapVer,
                                    reconcileFetchStartSeq = outboundReconcileStartSeq,
                                )
                            }
                        }
                        val standDef = async {
                            val (standingStartEpoch, standingStartSnapVer, standingStartDeniedVer, standingReconcileStartSeq) = synchronized(hubStorageLock) {
                                Quad(
                                    managerWriteEpochs[ctx.effectiveManager] ?: 0L,
                                    standingSnapshotVersions[ctx.effectiveManager] ?: 0L,
                                    standingDeniedVersions[ctx.effectiveManager] ?: 0L,
                                    nextStandingFetchStartSeqLocked(),
                                )
                            }
                            // R37-P2-4: Route approval standing reconciliation through the strict wire decoder!
                            val res = fetchSection {
                                wire.standingAuthorizations(ctx.effectiveManager)
                                    ?: ctx.managerApi?.standingAuthorizations()
                                    ?: throw HubFailure(HubError.Unreachable, "standing authorizations transport unavailable", retryable = true)
                            }
                            commitStandingReconciliation(
                                ctx = ctx,
                                standingRes = res,
                                startMgrEpoch = standingStartEpoch,
                                startStandingSnapVer = standingStartSnapVer,
                                startStandingDeniedVer = standingStartDeniedVer,
                                standingFetchStartSeq = standingReconcileStartSeq,
                                isCurrentCheck = { isCurrentMutationLocked(ctx.hubGen, ctx.seq) },
                            )
                        }
                        outDef.await() to standDef.await()
                    }
                    val outboundStartSnapVer = outFetch.expectedOutboundSnapVer
                    val outboundReconcileStartSeq = outFetch.reconcileFetchStartSeq
                    val reconcileRes = outFetch.result
                    if (reconcileRes is SectionResult.Forbidden || reconcileRes is SectionResult.Unsupported) {
                        finishImmediateOutboundMutationRestriction(
                            ctx = ctx,
                            outFetch = outFetch,
                            restriction = reconcileRes,
                            resolvedApprovalId = result.approvalId,
                            expectedOutboundSnapVer = outboundStartSnapVer,
                            reconcileFetchStartSeq = outboundReconcileStartSeq,
                        )
                        return@launchMutation
                    }
                    val refreshed = (reconcileRes as? SectionResult.Loaded)?.value
                    if (refreshed == null) {
                        // P3-2 / P2-2 / R23-P1-7 / R24-P1-4 / R27-P1-3 / R31-P2-2: Do NOT emit Approved with a guessed toggle
                        // when reconciliation GET fails; if superseded OR same-owner rediscovery rotated epoch before reconcile
                        // started, strip consumed approval, mark unverified, and schedule authoritative reconciliation!
                        var shouldFollowUpRefresh = false
                        synchronized(hubStorageLock) {
                            if (isCurrentMutationLocked(ctx.hubGen, ctx.seq)) {
                                val outboundSuperseded = (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) != outboundStartSnapVer
                                bumpManagerEpochLocked(ctx.effectiveManager)
                                recordOutboundUnverifiedLocked(ctx.effectiveManager)
                                result.approvalId?.takeIf(String::isNotBlank)?.let { recordConsumedApprovalLocked(it, ctx.effectiveManager) }
                                val activeMatchesNow = matchesManagerAndActiveLocked(
                                    state.value,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    ctx.startPinnedManagerEpoch,
                                )
                                val prevGovSnap = state.value.assistantGovernance
                                val sameOwnerRotated = !outboundSuperseded && !activeMatchesNow &&
                                    prevGovSnap.loaded &&
                                    prevGovSnap.loadedPinnedManager == ctx.effectiveManager
                                if (outboundSuperseded || sameOwnerRotated) {
                                    loadedManagerEpoch = -1L
                                    shouldFollowUpRefresh = true
                                }
                                state.update { cur ->
                                    val prev = cur.assistantGovernance
                                    if (outboundSuperseded) {
                                        val sameMgr = prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager
                                        val stripped = if (sameMgr) stripConsumedApprovalIdLocked(prev.outbound, ctx.effectiveManager) else prev.outbound
                                        cur.copy(
                                            assistantGovernance = prev.copy(
                                                busy = false,
                                                outbound = stripped,
                                                outboundApprovalStatus = if (sameMgr && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                                outboundStateUnverified = if (sameMgr) true else prev.outboundStateUnverified,
                                            ),
                                        )
                                    } else if (matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)) {
                                        // P2-10: Never clear an unrelated pending privacy/identity approval when reconciliation fails!
                                        val (nextOutbound, nextStatus) = reconcileTerminalOutboundLocked(
                                            prev = prev.outbound,
                                            refreshed = null,
                                            resolvedApprovalId = result.approvalId,
                                            manager = ctx.effectiveManager,
                                            terminalStatus = OutboundApprovalStatus.Approved,
                                        )
                                        cur.copy(
                                            assistantGovernance = prev.copy(
                                                busy = false,
                                                outbound = nextOutbound,
                                                outboundApprovalStatus = nextStatus,
                                                outboundStateUnverified = true,
                                                feedbackKind = null,
                                                feedbackErrorKind = SpatialAssistantGovernanceErrorKind.Failed,
                                                feedbackDetail = null,
                                                feedbackNonce = prev.feedbackNonce + 1L,
                                            ),
                                        )
                                    } else if (prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager) {
                                        // R23-P1-7 / R31-P2-2: Mirror terminal-poll recovery onto same-owner rediscovered panel:
                                        // strip consumed approval ID, clear pending status if emptied, mark unverified, and refresh!
                                        val stripped = stripConsumedApprovalIdLocked(prev.outbound, ctx.effectiveManager)
                                        cur.copy(
                                            assistantGovernance = prev.copy(
                                                busy = false,
                                                outbound = stripped,
                                                outboundApprovalStatus = if (stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                                outboundStateUnverified = true,
                                            ),
                                        )
                                    } else {
                                        cur.copy(assistantGovernance = prev.copy(busy = false))
                                    }
                                }
                            }
                        }
                        if (shouldFollowUpRefresh) {
                            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = false)
                        }
                        return@launchMutation
                    }
                    // P2-6 / R19-P2-1 / R22-P1-6 / R24-P1-4 / R25-P1-4 / R27-P1-3 / R30-P1-3 / R30-P2-2:
                    // Determine adoption eligibility BEFORE recording a verified commit; mirror same-owner recovery on rotation!
                    var shouldFollowUpApproved = false
                    synchronized(hubStorageLock) {
                        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                        val prevMgrEpoch = managerWriteEpochs[ctx.effectiveManager] ?: 0L
                        val nextMgrEpoch = bumpManagerEpochLocked(ctx.effectiveManager)
                        val outboundSuperseded = (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) != outboundStartSnapVer
                        result.approvalId?.takeIf(String::isNotBlank)?.let { id ->
                            recordConsumedApprovalLocked(id, ctx.effectiveManager)
                        }
                        val prevGovSnap = state.value.assistantGovernance
                        val cleanedRefreshedSnap = stripConsumedApprovalIdLocked(refreshed, ctx.effectiveManager)
                        val displayedAlreadyMatches = cleanedRefreshedSnap != null &&
                            prevGovSnap.loaded &&
                            prevGovSnap.loadedPinnedManager == ctx.effectiveManager &&
                            prevGovSnap.outbound == cleanedRefreshedSnap &&
                            (result.approvalId.isNullOrBlank() || prevGovSnap.outbound.approvalId != result.approvalId)
                        val canCommitPostNow = matchesManagerAndActiveLocked(
                            state.value,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                        )
                        if (outboundSuperseded && !displayedAlreadyMatches) {
                            loadedManagerEpoch = -1L
                            recordOutboundUnverifiedLocked(ctx.effectiveManager)
                            shouldFollowUpApproved = true
                        } else if (!outboundSuperseded && !canCommitPostNow) {
                            loadedManagerEpoch = -1L
                            recordOutboundUnverifiedLocked(ctx.effectiveManager)
                            if (prevGovSnap.loaded && prevGovSnap.loadedPinnedManager == ctx.effectiveManager) {
                                shouldFollowUpApproved = true
                            }
                        } else if (!outboundSuperseded) {
                            bumpOutboundSnapshotVersionLocked(ctx.effectiveManager)
                            recordOutboundCommittedSeqLocked(ctx.effectiveManager, outboundReconcileStartSeq)
                            outboundDeniedAsForbidden.remove(ctx.effectiveManager)
                            unverifiedOutboundManagers.remove(ctx.effectiveManager)
                        }
                        state.update { cur ->
                            val prev = cur.assistantGovernance
                            if (outboundSuperseded) {
                                val sameMgr = !displayedAlreadyMatches &&
                                    prev.loaded &&
                                    prev.loadedPinnedManager == ctx.effectiveManager
                                val stripped = if (sameMgr) stripConsumedApprovalIdLocked(prev.outbound, ctx.effectiveManager) else prev.outbound
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outbound = stripped,
                                        outboundApprovalStatus = if (sameMgr && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                        outboundStateUnverified = if (sameMgr) true else prev.outboundStateUnverified,
                                    ),
                                )
                            } else if (!canCommitPostNow) {
                                val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager
                                val stripped = if (sameOwnerPanel) stripConsumedApprovalIdLocked(prev.outbound, ctx.effectiveManager) else prev.outbound
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outbound = stripped,
                                        outboundApprovalStatus = if (sameOwnerPanel && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                        outboundStateUnverified = if (sameOwnerPanel) true else prev.outboundStateUnverified,
                                    ),
                                )
                            } else {
                                if (standingReconciled && loadedManagerEpoch == prevMgrEpoch) {
                                    loadedManagerEpoch = nextMgrEpoch
                                }
                                val (nextOutbound, nextStatus) = reconcileTerminalOutboundLocked(
                                    prev = prev.outbound,
                                    refreshed = refreshed,
                                    resolvedApprovalId = result.approvalId,
                                    manager = ctx.effectiveManager,
                                    terminalStatus = OutboundApprovalStatus.Approved,
                                )
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outbound = nextOutbound,
                                        outboundApprovalStatus = nextStatus,
                                        outboundStateUnverified = false,
                                        outboundSupported = true,
                                        outboundForbidden = false,
                                        outboundError = null,
                                        feedbackKind = SpatialAssistantGovernanceNoticeKind.OutboundApprovalApproved,
                                        feedbackErrorKind = null,
                                        feedbackDetail = null,
                                        feedbackNonce = prev.feedbackNonce + 1L,
                                    ),
                                )
                            }
                        }
                    }
                    if (shouldFollowUpApproved) {
                        refresh(expectedHubGen = ctx.hubGen, preserveFeedback = false)
                    }
                }
                OutboundApprovalStatus.Declined -> {
                    // R30-P1-5: Capture BOTH snapshot version AND causal fetch-start seq before Declined reconciliation GET!
                    val (startOutboundSnapVer, declinedFetchStartSeq) = synchronized(hubStorageLock) {
                        (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) to nextOutboundFetchStartSeqLocked()
                    }
                    val reconcileRes = fetchOutboundReconciliation(wire, ctx.effectiveManager)
                    if (reconcileRes is SectionResult.Forbidden || reconcileRes is SectionResult.Unsupported) {
                        applyOutboundMutationRestriction(
                            ctx = ctx,
                            restriction = reconcileRes,
                            resolvedApprovalId = result.approvalId,
                            markUnverified = false,
                            expectedOutboundSnapVer = startOutboundSnapVer,
                            reconcileFetchStartSeq = declinedFetchStartSeq,
                        )
                        return@launchMutation
                    }
                    val refreshed = (reconcileRes as? SectionResult.Loaded)?.value
                    var shouldFollowUpDeclined = false
                    synchronized(hubStorageLock) {
                        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                        val prevMgrEpoch = managerWriteEpochs[ctx.effectiveManager] ?: 0L
                        val nextMgrEpoch = bumpManagerEpochLocked(ctx.effectiveManager)
                        val outboundSuperseded = (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) != startOutboundSnapVer
                        result.approvalId?.takeIf(String::isNotBlank)?.let { id ->
                            recordConsumedApprovalLocked(id, ctx.effectiveManager)
                        }
                        val prevGovSnap = state.value.assistantGovernance
                        val cleanedRefreshedSnap = stripConsumedApprovalIdLocked(refreshed, ctx.effectiveManager)
                        val displayedAlreadyMatches = cleanedRefreshedSnap != null &&
                            prevGovSnap.loaded &&
                            prevGovSnap.loadedPinnedManager == ctx.effectiveManager &&
                            prevGovSnap.outbound == cleanedRefreshedSnap &&
                            (result.approvalId.isNullOrBlank() || prevGovSnap.outbound.approvalId != result.approvalId)
                        val canCommitPostNow = matchesManagerAndActiveLocked(
                            state.value,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                        )
                        if (outboundSuperseded && !displayedAlreadyMatches) {
                            loadedManagerEpoch = -1L
                            recordOutboundUnverifiedLocked(ctx.effectiveManager)
                            shouldFollowUpDeclined = true
                        } else if (!outboundSuperseded && !canCommitPostNow) {
                            if (refreshed != null) {
                                loadedManagerEpoch = -1L
                                recordOutboundUnverifiedLocked(ctx.effectiveManager)
                                if (prevGovSnap.loaded && prevGovSnap.loadedPinnedManager == ctx.effectiveManager) {
                                    shouldFollowUpDeclined = true
                                }
                            }
                        } else if (!outboundSuperseded && refreshed != null) {
                            bumpOutboundSnapshotVersionLocked(ctx.effectiveManager)
                            recordOutboundCommittedSeqLocked(ctx.effectiveManager, declinedFetchStartSeq)
                            outboundDeniedAsForbidden.remove(ctx.effectiveManager)
                            unverifiedOutboundManagers.remove(ctx.effectiveManager)
                        }
                        state.update { cur ->
                            val prev = cur.assistantGovernance
                            if (outboundSuperseded) {
                                val sameMgr = !displayedAlreadyMatches &&
                                    prev.loaded &&
                                    prev.loadedPinnedManager == ctx.effectiveManager
                                val stripped = if (sameMgr) stripConsumedApprovalIdLocked(prev.outbound, ctx.effectiveManager) else prev.outbound
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outbound = stripped,
                                        outboundApprovalStatus = if (sameMgr && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                        outboundStateUnverified = if (sameMgr) true else prev.outboundStateUnverified,
                                    ),
                                )
                            } else if (!canCommitPostNow) {
                                val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager
                                val stripped = if (sameOwnerPanel) stripConsumedApprovalIdLocked(prev.outbound, ctx.effectiveManager) else prev.outbound
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outbound = stripped,
                                        outboundApprovalStatus = if (sameOwnerPanel && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                        outboundStateUnverified = if (sameOwnerPanel && refreshed != null) true else prev.outboundStateUnverified,
                                    ),
                                )
                            } else {
                                if (refreshed != null && loadedManagerEpoch == prevMgrEpoch) {
                                    loadedManagerEpoch = nextMgrEpoch
                                }
                                val (nextOutbound, nextStatus) = reconcileTerminalOutboundLocked(
                                    prev = prev.outbound,
                                    refreshed = refreshed,
                                    resolvedApprovalId = result.approvalId,
                                    manager = ctx.effectiveManager,
                                    terminalStatus = OutboundApprovalStatus.Declined,
                                )
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        busy = false,
                                        outbound = nextOutbound,
                                        outboundApprovalStatus = nextStatus,
                                        outboundStateUnverified = if (refreshed != null) false else prev.outboundStateUnverified,
                                        outboundSupported = if (refreshed != null) true else prev.outboundSupported,
                                        outboundForbidden = if (refreshed != null) false else prev.outboundForbidden,
                                        outboundError = if (refreshed != null) null else prev.outboundError,
                                        feedbackKind = SpatialAssistantGovernanceNoticeKind.OutboundApprovalDeclined,
                                        feedbackErrorKind = null,
                                        feedbackDetail = null,
                                        feedbackNonce = prev.feedbackNonce + 1L,
                                    ),
                                )
                            }
                        }
                    }
                    if (shouldFollowUpDeclined) {
                        refresh(expectedHubGen = ctx.hubGen, preserveFeedback = false)
                    }
                }
                OutboundApprovalStatus.Unknown -> {
                    // R31-P1-4: Unrecognized POST outcome leaves server state unresolved; invalidate cached outbound,
                    // block directional edits, preserve failure feedback, and reconcile immediately!
                    handleAmbiguousOutboundPostFailure(ctx, SpatialAssistantGovernanceErrorKind.Failed, null)
                }
                OutboundApprovalStatus.Failed -> {
                    var shouldFollowUpFailed = false
                    run {
                        val (startOutboundSnapVer, failedFetchStartSeq) = synchronized(hubStorageLock) {
                            (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) to nextOutboundFetchStartSeqLocked()
                        }
                        val reconcileRes = fetchOutboundReconciliation(wire, ctx.effectiveManager)
                        if (reconcileRes is SectionResult.Forbidden || reconcileRes is SectionResult.Unsupported) {
                            applyOutboundMutationRestriction(
                                ctx = ctx,
                                restriction = reconcileRes,
                                resolvedApprovalId = result.approvalId,
                                markUnverified = false,
                                expectedOutboundSnapVer = startOutboundSnapVer,
                                reconcileFetchStartSeq = failedFetchStartSeq,
                            )
                            return@launchMutation
                        }
                        val refreshed = (reconcileRes as? SectionResult.Loaded)?.value
                        synchronized(hubStorageLock) {
                            if (isCurrentMutationLocked(ctx.hubGen, ctx.seq)) {
                                val outboundSuperseded = (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) != startOutboundSnapVer
                                val prevMgrEpoch = managerWriteEpochs[ctx.effectiveManager] ?: 0L
                                val nextMgrEpoch = bumpManagerEpochLocked(ctx.effectiveManager)
                                result.approvalId?.takeIf(String::isNotBlank)?.let { recordConsumedApprovalLocked(it, ctx.effectiveManager) }
                                val prevGovSnap = state.value.assistantGovernance
                                val cleanedRefreshedSnap = stripConsumedApprovalIdLocked(refreshed, ctx.effectiveManager)
                                val displayedAlreadyMatches = cleanedRefreshedSnap != null &&
                                    prevGovSnap.loaded &&
                                    prevGovSnap.loadedPinnedManager == ctx.effectiveManager &&
                                    prevGovSnap.outbound == cleanedRefreshedSnap &&
                                    (result.approvalId.isNullOrBlank() || prevGovSnap.outbound.approvalId != result.approvalId)
                                val canCommitPostNow = matchesManagerAndActiveLocked(
                                    state.value,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    ctx.startPinnedManagerEpoch,
                                )
                                if (outboundSuperseded && !displayedAlreadyMatches) {
                                    loadedManagerEpoch = -1L
                                    recordOutboundUnverifiedLocked(ctx.effectiveManager)
                                    shouldFollowUpFailed = true
                                } else if (!outboundSuperseded && !canCommitPostNow) {
                                    if (refreshed != null) {
                                        loadedManagerEpoch = -1L
                                        recordOutboundUnverifiedLocked(ctx.effectiveManager)
                                        if (prevGovSnap.loaded && prevGovSnap.loadedPinnedManager == ctx.effectiveManager) {
                                            shouldFollowUpFailed = true
                                        }
                                    }
                                } else if (!outboundSuperseded && refreshed != null) {
                                    bumpOutboundSnapshotVersionLocked(ctx.effectiveManager)
                                    recordOutboundCommittedSeqLocked(ctx.effectiveManager, failedFetchStartSeq)
                                    outboundDeniedAsForbidden.remove(ctx.effectiveManager)
                                    unverifiedOutboundManagers.remove(ctx.effectiveManager)
                                }
                                state.update { cur ->
                                    val prev = cur.assistantGovernance
                                    if (outboundSuperseded) {
                                        val sameMgr = !displayedAlreadyMatches &&
                                            prev.loaded &&
                                            prev.loadedPinnedManager == ctx.effectiveManager
                                        val stripped = if (sameMgr) stripConsumedApprovalIdLocked(prev.outbound, ctx.effectiveManager) else prev.outbound
                                        cur.copy(
                                            assistantGovernance = prev.copy(
                                                outbound = stripped,
                                                outboundApprovalStatus = if (sameMgr && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                                outboundStateUnverified = if (sameMgr) true else prev.outboundStateUnverified,
                                            ),
                                        )
                                    } else if (canCommitPostNow) {
                                        if (refreshed != null && loadedManagerEpoch == prevMgrEpoch) {
                                            loadedManagerEpoch = nextMgrEpoch
                                        }
                                        val (nextOutbound, nextStatus) = reconcileTerminalOutboundLocked(
                                            prev = prev.outbound,
                                            refreshed = refreshed,
                                            resolvedApprovalId = result.approvalId,
                                            manager = ctx.effectiveManager,
                                            terminalStatus = OutboundApprovalStatus.Failed,
                                        )
                                        cur.copy(
                                            assistantGovernance = prev.copy(
                                                outbound = nextOutbound,
                                                outboundApprovalStatus = nextStatus,
                                                outboundStateUnverified = if (refreshed != null) false else prev.outboundStateUnverified,
                                                outboundSupported = if (refreshed != null) true else prev.outboundSupported,
                                                outboundForbidden = if (refreshed != null) false else prev.outboundForbidden,
                                                outboundError = if (refreshed != null) null else prev.outboundError,
                                            ),
                                        )
                                    } else {
                                        val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager
                                        val stripped = if (sameOwnerPanel) stripConsumedApprovalIdLocked(prev.outbound, ctx.effectiveManager) else prev.outbound
                                        cur.copy(
                                            assistantGovernance = prev.copy(
                                                outbound = stripped,
                                                outboundApprovalStatus = if (sameOwnerPanel && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                                outboundStateUnverified = if (sameOwnerPanel && refreshed != null) true else prev.outboundStateUnverified,
                                            ),
                                        )
                                    }
                                }
                            }
                        }
                    }
                    finishError(ctx, SpatialAssistantGovernanceErrorKind.Failed, null)
                    if (shouldFollowUpFailed) {
                        refresh(expectedHubGen = ctx.hubGen, preserveFeedback = false)
                    }
                }
            }
        }
    }

    fun checkOutboundApprovalStatus(
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
    ) {
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            if (st.assistantGovernance.outboundPolling || st.assistantGovernance.busy) return
            val approvalId = st.assistantGovernance.outbound?.approvalId?.takeIf(String::isNotBlank) ?: return
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            val scope = activeScopeLocked() ?: defaultScope
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantGovernanceModel.normalizeManager(activeSession?.manager)
            val effectiveManager = manager ?: st.assistantGovernance.loadedPinnedManager
            if (!st.assistantGovernance.loaded ||
                st.assistantGovernance.loadedManager != manager ||
                st.assistantGovernance.loadedSessionKey != activeSession?.key ||
                !matchesExpectedScopeLocked(st, expectedScope) ||
                isObsoleteDefaultManagerLocked(st)
            ) {
                emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                return
            }
            val managerApi = if (demoMode) null else resolveApiLocked(hubGen, effectiveManager)
            val wireClient = if (demoMode) null else resolveWireClientLocked(hubGen, managerApi, null)
            approvalPollSeq++
            val seq = approvalPollSeq
            approvalPollJob?.cancel()
            state.update { cur ->
                cur.copy(assistantGovernance = cur.assistantGovernance.copy(outboundPolling = true))
            }
            Pair(
                approvalId,
                RequestContext(
                    hubGen = hubGen,
                    seq = seq,
                    scope = scope,
                    demoMode = demoMode,
                    manager = manager,
                    effectiveManager = effectiveManager,
                    activeSession = activeSession,
                    managerApi = managerApi,
                    defaultApi = null,
                    wireClient = wireClient,
                    startPinnedManagerEpoch = if (manager == null) st.assistantGovernance.loadedPinnedManagerEpoch else 0L,
                ),
            )
        }
        val (approvalId, req) = ctx

        val job = req.scope.launch {
            if (req.demoMode) {
                val targetEnabled = approvalId.endsWith("-on")
                synchronized(hubStorageLock) {
                    if (!isCurrentApprovalPollLocked(req.hubGen, req.seq)) return@synchronized
                    state.update { cur ->
                        val prev = cur.assistantGovernance
                        if (!canCommitApprovalPollLocked(cur, req.manager, req.effectiveManager, approvalId, expectedPinnedEpoch = req.startPinnedManagerEpoch)) {
                            return@update cur.copy(assistantGovernance = prev.copy(outboundPolling = false))
                        }
                        val prevMgrEpoch = managerWriteEpochs[req.effectiveManager] ?: 0L
                        val nextMgrEpoch = bumpManagerEpochLocked(req.effectiveManager)
                        if (loadedManagerEpoch == prevMgrEpoch) loadedManagerEpoch = nextMgrEpoch
                        recordConsumedApprovalLocked(approvalId, req.effectiveManager)
                        cur.copy(
                            assistantGovernance = prev.copy(
                                outboundPolling = false,
                                outbound = (prev.outbound ?: OutboundMessagesState()).copy(
                                    agentCommunication = targetEnabled,
                                    approvalId = null,
                                ),
                                outboundApprovalStatus = OutboundApprovalStatus.Approved,
                                feedbackKind = SpatialAssistantGovernanceNoticeKind.OutboundApprovalApproved,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = prev.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
                return@launch
            }
            val api = req.managerApi
            val wire = req.wireClient
            if (api == null || wire == null) {
                finishApprovalPollError(req, approvalId, SpatialAssistantGovernanceErrorKind.Offline, null)
                return@launch
            }
            // R23-P1-6 / R24-P1-5 / R32-P1-1: Combine final default-ownership, epoch, approval validation, sequence
            // reservation, and (on live OkHttp) non-suspending request enqueue under ONE SINGLE atomic critical section!
            var pollStartOutboundSnapVer = 0L
            var pollFetchStartSeq = 0L
            val validateAndReservePollLocked: () -> Boolean = {
                synchronized(hubStorageLock) {
                    if (!isCurrentApprovalPollLocked(req.hubGen, req.seq)) return@synchronized false
                    val cur = state.value
                    val gov = cur.assistantGovernance
                    val ownershipValid = !isObsoleteDefaultManagerLocked(cur) &&
                        canCommitApprovalPollLocked(
                            cur,
                            req.manager,
                            req.effectiveManager,
                            approvalId,
                            requireExactId = true,
                            expectedPinnedEpoch = req.startPinnedManagerEpoch,
                        )
                    val pollErr: SpatialAssistantGovernanceErrorKind? = when {
                        gov.outboundForbidden -> SpatialAssistantGovernanceErrorKind.Forbidden
                        !gov.outboundSupported -> SpatialAssistantGovernanceErrorKind.Unsupported
                        !ownershipValid -> SpatialAssistantGovernanceErrorKind.Conflict
                        else -> null
                    }
                    if (pollErr != null) {
                        val stillViewingSameScope = SpatialAssistantGovernanceModel.normalizeManager(cur.activeAssistantSession?.manager) == req.manager &&
                            cur.activeAssistantSession?.key == req.activeSession?.key
                        state.update { s ->
                            s.copy(
                                assistantGovernance = s.assistantGovernance.copy(
                                    outboundPolling = false,
                                    feedbackKind = if (stillViewingSameScope) null else s.assistantGovernance.feedbackKind,
                                    feedbackErrorKind = if (stillViewingSameScope) pollErr else s.assistantGovernance.feedbackErrorKind,
                                    feedbackDetail = if (stillViewingSameScope) null else s.assistantGovernance.feedbackDetail,
                                    feedbackNonce = if (stillViewingSameScope) s.assistantGovernance.feedbackNonce + 1L else s.assistantGovernance.feedbackNonce,
                                ),
                            )
                        }
                        false
                    } else {
                        pollStartOutboundSnapVer = outboundSnapshotVersions[req.effectiveManager] ?: 0L
                        pollFetchStartSeq = nextOutboundFetchStartSeqLocked()
                        true
                    }
                }
            }
            try {
                val status = if (assistantManagementOverride == null && wire is OkHttpSpatialGovernanceWireClient) {
                    wire.outboundApprovalStatusAtomic(
                        manager = req.effectiveManager,
                        approvalId = approvalId,
                        beforeEnqueueLocked = validateAndReservePollLocked,
                    )
                } else {
                    if (!validateAndReservePollLocked()) return@launch
                    api.outboundApprovalStatus(approvalId)
                }
                val shouldReconcile = status in setOf(
                    OutboundApprovalStatus.Approved,
                    OutboundApprovalStatus.Declined,
                    OutboundApprovalStatus.Failed,
                    OutboundApprovalStatus.Unchanged,
                )
                // R29-P1-1 / R29-P1-5: Capture snapshot version & causal fetch-start seq INSIDE each child coroutine right before dispatch!
                val (outFetch, standingReconciled) = if (shouldReconcile) {
                    coroutineScope {
                        val outDef = async {
                            val (outboundStartSnapVer, outboundReconcileStartSeq) = synchronized(hubStorageLock) {
                                (outboundSnapshotVersions[req.effectiveManager] ?: 0L) to nextOutboundFetchStartSeqLocked()
                            }
                            val res = fetchOutboundReconciliation(wire, req.effectiveManager)
                            if (res is SectionResult.Forbidden || res is SectionResult.Unsupported) {
                                commitImmediateOutboundReconcileRestriction(
                                    hubGen = req.hubGen,
                                    manager = req.manager,
                                    effectiveManager = req.effectiveManager,
                                    startPinnedManagerEpoch = req.startPinnedManagerEpoch,
                                    restriction = res,
                                    expectedOutboundSnapVer = outboundStartSnapVer,
                                    reconcileFetchStartSeq = outboundReconcileStartSeq,
                                    resolvedApprovalId = approvalId,
                                    markUnverified = status == OutboundApprovalStatus.Approved,
                                    isCurrentCheck = { isCurrentApprovalPollLocked(req.hubGen, req.seq) },
                                )
                            } else {
                                OutboundReconcileFetch(
                                    result = res,
                                    expectedOutboundSnapVer = outboundStartSnapVer,
                                    reconcileFetchStartSeq = outboundReconcileStartSeq,
                                )
                            }
                        }
                        val standDef = async {
                            if (status == OutboundApprovalStatus.Approved) {
                                val (standingStartEpoch, standingStartSnapVer, standingStartDeniedVer, standingReconcileStartSeq) = synchronized(hubStorageLock) {
                                    Quad(
                                        managerWriteEpochs[req.effectiveManager] ?: 0L,
                                        standingSnapshotVersions[req.effectiveManager] ?: 0L,
                                        standingDeniedVersions[req.effectiveManager] ?: 0L,
                                        nextStandingFetchStartSeqLocked(),
                                    )
                                }
                                // R37-P2-4: Route poll approval standing reconciliation through the strict wire decoder!
                                val res = fetchSection {
                                    req.wireClient.standingAuthorizations(req.effectiveManager)
                                        ?: api.standingAuthorizations()
                                }
                                // R22-P1-5 / R23-P1-5 / R29-P1-5: Commit standing restrictions & loaded updates ONCE with causal fetch ordering!
                                commitStandingReconciliation(
                                    ctx = req,
                                    standingRes = res,
                                    startMgrEpoch = standingStartEpoch,
                                    startStandingSnapVer = standingStartSnapVer,
                                    startStandingDeniedVer = standingStartDeniedVer,
                                    standingFetchStartSeq = standingReconcileStartSeq,
                                    isCurrentCheck = { isCurrentApprovalPollLocked(req.hubGen, req.seq) },
                                )
                            } else {
                                true
                            }
                        }
                        outDef.await() to standDef.await()
                    }
                } else {
                    null to true
                }
                val outboundStartSnapVer = outFetch?.expectedOutboundSnapVer ?: 0L
                val outboundReconcileStartSeq = outFetch?.reconcileFetchStartSeq ?: 0L
                val reconcileRes = outFetch?.result
                if (reconcileRes is SectionResult.Forbidden || reconcileRes is SectionResult.Unsupported) {
                    finishImmediateOutboundPollRestriction(
                        req = req,
                        approvalId = approvalId,
                        outFetch = outFetch,
                        restriction = reconcileRes,
                        markUnverified = status == OutboundApprovalStatus.Approved,
                        expectedOutboundSnapVer = outboundStartSnapVer,
                        reconcileFetchStartSeq = outboundReconcileStartSeq,
                    )
                    return@launch
                }
                val refreshedOutbound = (reconcileRes as? SectionResult.Loaded)?.value
                var shouldFollowUpPollRefresh = false
                synchronized(hubStorageLock) {
                    if (!isCurrentApprovalPollLocked(req.hubGen, req.seq)) return@synchronized
                    val outboundSuperseded = shouldReconcile &&
                        (outboundSnapshotVersions[req.effectiveManager] ?: 0L) != outboundStartSnapVer
                    val prevMgrEpoch = managerWriteEpochs[req.effectiveManager] ?: 0L
                    var nextMgrEpoch = prevMgrEpoch
                    var pollDisplayedMatches = false
                    val canCommitTerminalNow = if (shouldReconcile) {
                        // R29-P1-6: Terminal reconciliation with verified refreshedOutbound can adopt the new manager-wide
                        // communication setting on the active scope even if another pending approval B replaced A!
                        if (refreshedOutbound != null) {
                            matchesManagerAndActiveLocked(state.value, req.manager, req.effectiveManager, req.startPinnedManagerEpoch)
                        } else {
                            canCommitApprovalPollLocked(
                                state.value,
                                req.manager,
                                req.effectiveManager,
                                approvalId,
                                requireExactId = false,
                                expectedPinnedEpoch = req.startPinnedManagerEpoch,
                            )
                        }
                    } else {
                        canCommitApprovalPollLocked(
                            state.value,
                            req.manager,
                            req.effectiveManager,
                            approvalId,
                            requireExactId = true,
                            expectedPinnedEpoch = req.startPinnedManagerEpoch,
                        )
                    }
                    if (shouldReconcile) {
                        nextMgrEpoch = bumpManagerEpochLocked(req.effectiveManager)
                        recordConsumedApprovalLocked(approvalId, req.effectiveManager)
                        val prevGovSnap = state.value.assistantGovernance
                        val cleanedRefreshedSnap = stripConsumedApprovalIdLocked(refreshedOutbound, req.effectiveManager)
                        pollDisplayedMatches = cleanedRefreshedSnap != null &&
                            prevGovSnap.loaded &&
                            prevGovSnap.loadedPinnedManager == req.effectiveManager &&
                            prevGovSnap.outbound == cleanedRefreshedSnap &&
                            prevGovSnap.outbound.approvalId != approvalId
                        // R19-P2-1 / R22-P1-6 / R24-P1-4 / R27-P1-3 / R29-P1-6: Never clear unverified tracking or
                        // record a terminal reconciliation committed when the UI cannot adopt refreshedOutbound!
                        if (outboundSuperseded && !pollDisplayedMatches) {
                            loadedManagerEpoch = -1L
                            recordOutboundUnverifiedLocked(req.effectiveManager)
                            shouldFollowUpPollRefresh = true
                        } else if (!outboundSuperseded && !canCommitTerminalNow) {
                            if (status == OutboundApprovalStatus.Approved || refreshedOutbound != null || shouldReconcile) {
                                loadedManagerEpoch = -1L
                                recordOutboundUnverifiedLocked(req.effectiveManager)
                                if (prevGovSnap.loaded && prevGovSnap.loadedPinnedManager == req.effectiveManager) {
                                    shouldFollowUpPollRefresh = true
                                }
                            }
                        } else if (!outboundSuperseded && refreshedOutbound == null) {
                            // R38-P2-6: ANY terminal approval status (Approved, Declined, Failed, Unchanged) whose
                            // settings reconciliation GET failed leaves the true communication state unverified!
                            recordOutboundUnverifiedLocked(req.effectiveManager)
                        } else if (!outboundSuperseded && refreshedOutbound != null) {
                            bumpOutboundSnapshotVersionLocked(req.effectiveManager)
                            recordOutboundCommittedSeqLocked(req.effectiveManager, outboundReconcileStartSeq)
                            outboundDeniedAsForbidden.remove(req.effectiveManager)
                            unverifiedOutboundManagers.remove(req.effectiveManager)
                        }
                    }
                    state.update { cur ->
                        val prev = cur.assistantGovernance
                        if (outboundSuperseded) {
                            val sameMgr = !pollDisplayedMatches &&
                                prev.loaded &&
                                prev.loadedPinnedManager == req.effectiveManager
                            val stripped = if (sameMgr) stripConsumedApprovalIdLocked(prev.outbound, req.effectiveManager) else prev.outbound
                            return@update cur.copy(
                                assistantGovernance = prev.copy(
                                    outboundPolling = false,
                                    outbound = stripped,
                                    outboundApprovalStatus = if (sameMgr && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                    outboundStateUnverified = if (sameMgr) true else prev.outboundStateUnverified,
                                ),
                            )
                        }
                        if (!canCommitTerminalNow) {
                            // R23-P1-7 / R29-P1-6: Strip consumed approval & project unverified onto same-owner panel!
                            val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == req.effectiveManager
                            val stripped = if (shouldReconcile && sameOwnerPanel) {
                                stripConsumedApprovalIdLocked(prev.outbound, req.effectiveManager)
                            } else {
                                prev.outbound
                            }
                            val projectUnverified = shouldReconcile && sameOwnerPanel &&
                                (status == OutboundApprovalStatus.Approved || refreshedOutbound != null)
                            return@update cur.copy(
                                assistantGovernance = prev.copy(
                                    outboundPolling = false,
                                    outbound = stripped,
                                    outboundApprovalStatus = if (shouldReconcile && sameOwnerPanel && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                    outboundStateUnverified = if (projectUnverified) true else prev.outboundStateUnverified,
                                ),
                            )
                        }
                        if (shouldReconcile && refreshedOutbound != null && standingReconciled && loadedManagerEpoch == prevMgrEpoch) {
                            loadedManagerEpoch = nextMgrEpoch
                        }

                        val (nextOutbound, nextStatus) = when (status) {
                            OutboundApprovalStatus.Pending, OutboundApprovalStatus.Unknown -> prev.outbound to status
                            else -> reconcileTerminalOutboundLocked(
                                prev = prev.outbound,
                                refreshed = refreshedOutbound,
                                resolvedApprovalId = approvalId,
                                manager = req.effectiveManager,
                                terminalStatus = status,
                            )
                        }
                        val approvedReconcileFailed =
                            status == OutboundApprovalStatus.Approved && refreshedOutbound == null
                        val terminalReconcileFailed = shouldReconcile && refreshedOutbound == null
                        val terminalReconcileError = if (terminalReconcileFailed) {
                            (reconcileRes as? SectionResult.Failed)
                                ?.let { SpatialAssistantGovernanceModel.classifyError(it.error).first }
                                ?: SpatialAssistantGovernanceErrorKind.Failed
                        } else {
                            null
                        }
                        val notice = when {
                            approvedReconcileFailed -> null
                            status == OutboundApprovalStatus.Approved -> SpatialAssistantGovernanceNoticeKind.OutboundApprovalApproved
                            status == OutboundApprovalStatus.Declined -> SpatialAssistantGovernanceNoticeKind.OutboundApprovalDeclined
                            status == OutboundApprovalStatus.Pending -> SpatialAssistantGovernanceNoticeKind.OutboundApprovalPending
                            status == OutboundApprovalStatus.Unchanged -> SpatialAssistantGovernanceNoticeKind.OutboundUnchanged
                            else -> null
                        }
                        val err = when {
                            approvedReconcileFailed -> SpatialAssistantGovernanceErrorKind.Failed
                            status == OutboundApprovalStatus.Failed || status == OutboundApprovalStatus.Unknown ->
                                SpatialAssistantGovernanceErrorKind.Failed
                            else -> null
                        }
                        val nextOutboundUnverified = when {
                            terminalReconcileFailed -> true
                            refreshedOutbound != null -> false
                            else -> prev.outboundStateUnverified
                        }
                        // R23-P1-5 / R30-P2-2 / R38-P2-6: Reset outbound capability & error flags atomically on verified
                        // GET, and surface unverified + outboundError whenever ANY terminal reconciliation GET fails!
                        cur.copy(
                            assistantGovernance = prev.copy(
                                outboundPolling = false,
                                outbound = nextOutbound,
                                outboundApprovalStatus = nextStatus,
                                outboundStateUnverified = nextOutboundUnverified,
                                outboundSupported = if (refreshedOutbound != null) true else prev.outboundSupported,
                                outboundForbidden = if (refreshedOutbound != null) false else prev.outboundForbidden,
                                outboundError = when {
                                    refreshedOutbound != null -> null
                                    terminalReconcileFailed -> terminalReconcileError
                                    else -> prev.outboundError
                                },
                                feedbackKind = notice,
                                feedbackErrorKind = err,
                                feedbackDetail = null,
                                feedbackNonce = if (notice != null || err != null) prev.feedbackNonce + 1L else prev.feedbackNonce,
                            ),
                        )
                    }
                }
                if (shouldFollowUpPollRefresh) {
                    refresh(expectedHubGen = req.hubGen, preserveFeedback = false)
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: SpatialDispatchAbortedException) {
                return@launch
            } catch (e: Throwable) {
                // R21-P1-5: Direct 403 or 405/501/Unsupported on approval-status GET evicts cached outbound WITHOUT consuming approvalId!
                val directPollRestriction = classifyDirectPollRestriction(e)
                if (directPollRestriction != null) {
                    applyOutboundPollRestriction(
                        req = req,
                        approvalId = approvalId,
                        restriction = directPollRestriction,
                        markUnverified = false,
                        consumeApproval = false,
                        expectedOutboundSnapVer = pollStartOutboundSnapVer,
                        reconcileFetchStartSeq = pollFetchStartSeq,
                    )
                    return@launch
                }
                val isExpired404 = SpatialAssistantGovernanceModel.httpStatusOf(e) == 404 &&
                    !SpatialAssistantGovernanceModel.isNoManagerError(e)
                if (isExpired404) {
                    val (startOutboundSnapVer, expiredFetchStartSeq) = synchronized(hubStorageLock) {
                        (outboundSnapshotVersions[req.effectiveManager] ?: 0L) to nextOutboundFetchStartSeqLocked()
                    }
                    val reconcileRes = fetchOutboundReconciliation(wire, req.effectiveManager)
                    if (reconcileRes is SectionResult.Forbidden || reconcileRes is SectionResult.Unsupported) {
                        applyOutboundPollRestriction(
                            req = req,
                            approvalId = approvalId,
                            restriction = reconcileRes,
                            markUnverified = false,
                            expectedOutboundSnapVer = startOutboundSnapVer,
                            reconcileFetchStartSeq = expiredFetchStartSeq,
                        )
                        return@launch
                    }
                    val refreshed = (reconcileRes as? SectionResult.Loaded)?.value
                    var shouldFollowUp404Refresh = false
                    synchronized(hubStorageLock) {
                        if (!isCurrentApprovalPollLocked(req.hubGen, req.seq)) return@synchronized
                        val outboundSuperseded = (outboundSnapshotVersions[req.effectiveManager] ?: 0L) != startOutboundSnapVer
                        val prevMgrEpoch = managerWriteEpochs[req.effectiveManager] ?: 0L
                        val nextMgrEpoch = bumpManagerEpochLocked(req.effectiveManager)
                        recordConsumedApprovalLocked(approvalId, req.effectiveManager)
                        val prevGovSnap = state.value.assistantGovernance
                        val cleanedRefreshedSnap = stripConsumedApprovalIdLocked(refreshed, req.effectiveManager)
                        val displayedAlreadyMatches = cleanedRefreshedSnap != null &&
                            prevGovSnap.loaded &&
                            prevGovSnap.loadedPinnedManager == req.effectiveManager &&
                            prevGovSnap.outbound == cleanedRefreshedSnap &&
                            prevGovSnap.outbound.approvalId != approvalId
                        val canCommit404Now = if (refreshed != null) {
                            matchesManagerAndActiveLocked(state.value, req.manager, req.effectiveManager, req.startPinnedManagerEpoch)
                        } else {
                            canCommitApprovalPollLocked(state.value, req.manager, req.effectiveManager, approvalId, expectedPinnedEpoch = req.startPinnedManagerEpoch)
                        }
                        if (outboundSuperseded && !displayedAlreadyMatches) {
                            loadedManagerEpoch = -1L
                            recordOutboundUnverifiedLocked(req.effectiveManager)
                            shouldFollowUp404Refresh = true
                        } else if (!outboundSuperseded && !canCommit404Now) {
                            loadedManagerEpoch = -1L
                            recordOutboundUnverifiedLocked(req.effectiveManager)
                            if (prevGovSnap.loaded && prevGovSnap.loadedPinnedManager == req.effectiveManager) {
                                shouldFollowUp404Refresh = true
                            }
                        } else if (!outboundSuperseded && refreshed == null) {
                            // R39-P2-3: Failed settings reconciliation after expired 404 approval MUST mark outbound
                            // state unverified and block writes, matching the Declined/terminal reconciliation branch!
                            recordOutboundUnverifiedLocked(req.effectiveManager)
                        } else if (!outboundSuperseded && refreshed != null) {
                            bumpOutboundSnapshotVersionLocked(req.effectiveManager)
                            recordOutboundCommittedSeqLocked(req.effectiveManager, expiredFetchStartSeq)
                            outboundDeniedAsForbidden.remove(req.effectiveManager)
                            unverifiedOutboundManagers.remove(req.effectiveManager)
                        }
                        val expiredReconcileError = if (refreshed == null) {
                            (reconcileRes as? SectionResult.Failed)
                                ?.let { SpatialAssistantGovernanceModel.classifyError(it.error).first }
                                ?: SpatialAssistantGovernanceErrorKind.Failed
                        } else {
                            null
                        }
                        state.update { cur ->
                            val prev = cur.assistantGovernance
                            if (outboundSuperseded) {
                                val sameMgr = !displayedAlreadyMatches &&
                                    prev.loaded &&
                                    prev.loadedPinnedManager == req.effectiveManager
                                val stripped = if (sameMgr) stripConsumedApprovalIdLocked(prev.outbound, req.effectiveManager) else prev.outbound
                                return@update cur.copy(
                                    assistantGovernance = prev.copy(
                                        outboundPolling = false,
                                        outbound = stripped,
                                        outboundApprovalStatus = if (sameMgr && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                        outboundStateUnverified = if (sameMgr) true else prev.outboundStateUnverified,
                                        outboundError = if (sameMgr && refreshed == null) expiredReconcileError else prev.outboundError,
                                    ),
                                )
                            }
                            if (!canCommit404Now) {
                                val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == req.effectiveManager
                                val stripped = if (sameOwnerPanel) stripConsumedApprovalIdLocked(prev.outbound, req.effectiveManager) else prev.outbound
                                return@update cur.copy(
                                    assistantGovernance = prev.copy(
                                        outboundPolling = false,
                                        outbound = stripped,
                                        outboundApprovalStatus = if (sameOwnerPanel && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                                        outboundStateUnverified = if (sameOwnerPanel) true else prev.outboundStateUnverified,
                                        outboundError = if (sameOwnerPanel && refreshed == null) expiredReconcileError else prev.outboundError,
                                    ),
                                )
                            }
                            if (refreshed != null && loadedManagerEpoch == prevMgrEpoch) {
                                loadedManagerEpoch = nextMgrEpoch
                            }
                            val (nextOutbound, nextStatus) = reconcileTerminalOutboundLocked(
                                prev = prev.outbound,
                                refreshed = refreshed,
                                resolvedApprovalId = approvalId,
                                manager = req.effectiveManager,
                                terminalStatus = null,
                            )
                            cur.copy(
                                assistantGovernance = prev.copy(
                                    outboundPolling = false,
                                    outbound = nextOutbound,
                                    outboundApprovalStatus = nextStatus,
                                    outboundStateUnverified = refreshed == null,
                                    outboundSupported = if (refreshed != null) true else prev.outboundSupported,
                                    outboundForbidden = if (refreshed != null) false else prev.outboundForbidden,
                                    outboundError = if (refreshed != null) null else expiredReconcileError,
                                    feedbackKind = SpatialAssistantGovernanceNoticeKind.OutboundApprovalExpired,
                                    feedbackErrorKind = null,
                                    feedbackDetail = null,
                                    feedbackNonce = prev.feedbackNonce + 1L,
                                ),
                            )
                        }
                    }
                    if (shouldFollowUp404Refresh) {
                        refresh(expectedHubGen = req.hubGen, preserveFeedback = false)
                    }
                } else {
                    val (kind, detail) = SpatialAssistantGovernanceModel.classifyError(e)
                    finishApprovalPollError(req, approvalId, kind, detail)
                }
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentApprovalPollLocked(req.hubGen, req.seq)) {
                approvalPollJob = job
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (approvalPollJob === job) {
                    approvalPollJob = null
                    if (isCurrentApprovalPollLocked(req.hubGen, req.seq) && state.value.assistantGovernance.outboundPolling) {
                        state.update { cur ->
                            cur.copy(assistantGovernance = cur.assistantGovernance.copy(outboundPolling = false))
                        }
                    }
                }
            }
        }
    }

    /** Adds or removes one conversation-level sensitive category (`PUT .../conversations/{id}/categories`). */
    fun changeConversationCategory(
        category: String,
        add: Boolean,
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
    ) {
        val normalized = SpatialAssistantGovernanceModel.normalizeCategories(listOf(category))
        val cleanCategory = normalized?.singleOrNull()
        if (cleanCategory == null) {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            sessionScoped = true,
            directDenialSection = DirectDenialSection.ConversationCategories,
            atomicWireDispatch = true,
            precondition = { st, activeManager, activeSession ->
                val curCats = st.assistantGovernance.conversationCategories
                when {
                    activeSession == null -> SpatialAssistantGovernanceErrorKind.NoActiveConversation
                    !st.assistantGovernance.loaded ||
                        st.assistantGovernance.loadedManager != activeManager ||
                        st.assistantGovernance.loadedSessionKey != activeSession.key ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    st.assistantGovernance.conversationCategoriesForbidden -> SpatialAssistantGovernanceErrorKind.Forbidden
                    !st.assistantGovernance.conversationCategoriesSupported -> SpatialAssistantGovernanceErrorKind.Unsupported
                    curCats == null -> SpatialAssistantGovernanceErrorKind.Conflict
                    !add && cleanCategory in curCats.floor ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    else -> null
                }
            },
            preDispatchCheckLocked = { cur, ctx ->
                cur.assistantGovernance.conversationCategories == ctx.startGovState?.conversationCategories
            },
        ) { ctx ->
            val key = ctx.activeSession?.key ?: run {
                finishError(ctx, SpatialAssistantGovernanceErrorKind.NoActiveConversation, null, sessionScoped = true)
                return@launchMutation
            }
            val gate = ctx.dispatchGate
            val catScopeKey = ctx.effectiveManager to key
            val updated = if (ctx.demoMode) {
                val cur = ctx.startGovState?.conversationCategories ?: ConversationCategories()
                val nextCats = if (add) {
                    (cur.categories + cleanCategory).distinct().sorted()
                } else {
                    (cur.categories - cleanCategory).sorted()
                }
                val nextRemoved = if (add) {
                    (cur.removed - cleanCategory).sorted()
                } else {
                    (cur.removed + cleanCategory).distinct().sorted()
                }
                ConversationCategories(
                    categories = nextCats,
                    floor = cur.floor.distinct().sorted(),
                    removed = nextRemoved,
                )
            } else {
                val wire = ctx.wireClient
                try {
                    if ((assistantManagementOverride == null || assistantManagementOverride is HttpAssistantManagement) &&
                        wire is OkHttpSpatialGovernanceWireClient &&
                        gate != null
                    ) {
                        wire.changeConversationCategoriesAtomic(
                            manager = ctx.effectiveManager,
                            sessionId = key.sessionId,
                            add = if (add) listOf(cleanCategory) else emptyList(),
                            remove = if (!add) listOf(cleanCategory) else emptyList(),
                            beforeEnqueueLocked = gate::beforeEnqueueLocked,
                        )
                    } else {
                        val api = ctx.managerApi ?: run {
                            finishError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null, sessionScoped = true)
                            return@launchMutation
                        }
                        if (gate != null && !gate.beforeEnqueueLocked()) throw SpatialDispatchAbortedException()
                        api.changeConversationCategories(
                            session = key,
                            add = if (add) listOf(cleanCategory) else emptyList(),
                            remove = if (!add) listOf(cleanCategory) else emptyList(),
                        )
                    }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (aborted: SpatialDispatchAbortedException) {
                    throw aborted
                } catch (e: Throwable) {
                    val committedErrCtx = gate?.committedContext() ?: ctx
                    val startCatSnapVerErr = committedErrCtx.startConvCatSnapshotVersion
                    val putDispatchSeqErr = committedErrCtx.dispatchSeq
                    val (errKind, errDetail) = SpatialAssistantGovernanceModel.classifyError(e)
                    // R21-P2-13 / R25-P2-3: On ambiguous post-commit failures or 403/Unsupported, invalidate cached categories
                    // UNLESS a newer authoritative category snapshot already superseded this mutation!
                    val isDefinitiveRestriction = errKind == SpatialAssistantGovernanceErrorKind.Forbidden ||
                        errKind == SpatialAssistantGovernanceErrorKind.Unsupported
                    val isAmbiguousFailure = errKind == SpatialAssistantGovernanceErrorKind.Offline ||
                        errKind == SpatialAssistantGovernanceErrorKind.Failed
                    if (isDefinitiveRestriction || isAmbiguousFailure) {
                        var shouldFollowUpRefresh = false
                        synchronized(hubStorageLock) {
                            if (isCurrentMutationLocked(committedErrCtx.hubGen, committedErrCtx.seq)) {
                                // R31-P1-2: Compare causal fetch-start ordering so an older category GET completing
                                // before PUT 403/Unsupported returns NEVER suppresses category eviction!
                                val snapAdvanced = (convCategorySnapshotVersions[catScopeKey] ?: 0L) != startCatSnapVerErr
                                val newerCommitted = putDispatchSeqErr <= 0L ||
                                    (convCatCommittedFetchStartSeq[catScopeKey] ?: 0L) > putDispatchSeqErr
                                val catSuperseded = snapAdvanced && newerCommitted
                                bumpSessionEpochLocked(committedErrCtx.effectiveManager, key)
                                if (catSuperseded && !isAmbiguousFailure) {
                                    // R29-P2-8: Preserve the newer authoritative snapshot while still reporting the
                                    // failed user action when the user is still viewing this conversation!
                                    state.update { cur ->
                                        val prev = cur.assistantGovernance
                                        val activeOrSameOwner = matchesSessionAndActiveLocked(
                                            cur,
                                            committedErrCtx.manager,
                                            committedErrCtx.effectiveManager,
                                            key,
                                            committedErrCtx.startPinnedManagerEpoch,
                                        ) || (
                                            prev.loaded &&
                                                prev.loadedPinnedManager == committedErrCtx.effectiveManager &&
                                                prev.loadedSessionKey == key &&
                                                cur.activeAssistantSession?.key == key
                                            )
                                        cur.copy(
                                            assistantGovernance = prev.copy(
                                                busy = false,
                                                feedbackKind = if (activeOrSameOwner) null else prev.feedbackKind,
                                                feedbackErrorKind = if (activeOrSameOwner) errKind else prev.feedbackErrorKind,
                                                feedbackDetail = if (activeOrSameOwner) errDetail else prev.feedbackDetail,
                                                feedbackNonce = if (activeOrSameOwner) prev.feedbackNonce + 1L else prev.feedbackNonce,
                                            ),
                                        )
                                    }
                                    return@synchronized
                                }
                                if (!catSuperseded) {
                                    bumpConvCategorySnapshotVersionLocked(committedErrCtx.effectiveManager, key)
                                    if (isDefinitiveRestriction) {
                                        recordConvCatCommittedSeqLocked(committedErrCtx.effectiveManager, key, putDispatchSeqErr)
                                    }
                                }
                                if (isAmbiguousFailure) {
                                    // R28-P2-4 / R29-P2-7: Even when an overlapping refresh advanced convCategorySnapshotVersions
                                    // OR same-owner rediscovery rotated the default epoch, an ambiguous PUT timeout/5xx may have
                                    // committed on the server! Mark unverified, evict stale categories, surface feedback, & reconcile!
                                    unverifiedConvCategorySessions.add(catScopeKey)
                                }
                                state.update { cur ->
                                    val prev = cur.assistantGovernance
                                    val cachedMatches = matchesCachedSessionLocked(
                                        cur,
                                        committedErrCtx.manager,
                                        committedErrCtx.effectiveManager,
                                        key,
                                        committedErrCtx.startPinnedManagerEpoch,
                                    )
                                    val activeMatches = matchesSessionAndActiveLocked(
                                        cur,
                                        committedErrCtx.manager,
                                        committedErrCtx.effectiveManager,
                                        key,
                                        committedErrCtx.startPinnedManagerEpoch,
                                    )
                                    val sameOwnerPanelMatches = prev.loaded &&
                                        prev.loadedPinnedManager == committedErrCtx.effectiveManager &&
                                        prev.loadedSessionKey == key
                                    val sameOwnerActiveMatches = sameOwnerPanelMatches &&
                                        cur.activeAssistantSession?.key == key
                                    val deliverFeedback = activeMatches || sameOwnerActiveMatches
                                    if (deliverFeedback && (
                                            (isAmbiguousFailure && (catSuperseded || !activeMatches)) ||
                                                (isDefinitiveRestriction && !activeMatches && sameOwnerPanelMatches)
                                            )
                                    ) {
                                        shouldFollowUpRefresh = true
                                    }
                                    if (!cachedMatches && !activeMatches && !sameOwnerPanelMatches) {
                                        cur.copy(assistantGovernance = prev.copy(busy = false))
                                    } else {
                                        loadedSessionEpoch = -1L
                                        cur.copy(
                                            assistantGovernance = prev.copy(
                                                busy = false,
                                                conversationCategories = null,
                                                conversationCategoriesSupported = if (isDefinitiveRestriction) {
                                                    errKind == SpatialAssistantGovernanceErrorKind.Forbidden
                                                } else {
                                                    prev.conversationCategoriesSupported
                                                },
                                                conversationCategoriesForbidden = if (isDefinitiveRestriction) {
                                                    errKind == SpatialAssistantGovernanceErrorKind.Forbidden
                                                } else {
                                                    prev.conversationCategoriesForbidden
                                                },
                                                // R22-P2-8 / R28-P2-4 / R29-P2-7: Preserve section error on ambiguous failure so UI shows Retry!
                                                conversationCategoriesError = if (isDefinitiveRestriction) null else errKind,
                                                feedbackKind = if (deliverFeedback) null else prev.feedbackKind,
                                                feedbackErrorKind = if (deliverFeedback) errKind else prev.feedbackErrorKind,
                                                feedbackDetail = if (deliverFeedback) errDetail else prev.feedbackDetail,
                                                feedbackNonce = if (deliverFeedback) prev.feedbackNonce + 1L else prev.feedbackNonce,
                                            ),
                                        )
                                    }
                                }
                            }
                        }
                        if (shouldFollowUpRefresh) {
                            refresh(expectedHubGen = committedErrCtx.hubGen, preserveFeedback = true)
                        }
                        return@launchMutation
                    }
                    throw e
                }
            }
            val committedCtx = gate?.committedContext() ?: ctx
            val startCatSnapVer = committedCtx.startConvCatSnapshotVersion
            val putDispatchSeq = committedCtx.dispatchSeq
            // R21-P2-13 / R25-P2-3 / R26-P2-1: Atomically check per-session category snapshot version, bump, and commit;
            // if an overlapping refresh advanced the version while PUT was in flight, schedule a fresh authoritative refresh!
            var shouldFollowUpRefresh = false
            synchronized(hubStorageLock) {
                if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                val prevMgrEpoch = managerWriteEpochs[ctx.effectiveManager] ?: 0L
                val prevSessEpoch = sessionWriteEpochs[catScopeKey] ?: 0L
                val nextMgrEpoch = bumpManagerEpochLocked(ctx.effectiveManager)
                val nextSessEpoch = bumpSessionEpochLocked(ctx.effectiveManager, key)
                val snapAdvanced = !ctx.demoMode && (convCategorySnapshotVersions[catScopeKey] ?: 0L) != startCatSnapVer
                val newerCommitted = !ctx.demoMode && (
                    putDispatchSeq <= 0L ||
                        (convCatCommittedFetchStartSeq[catScopeKey] ?: 0L) > putDispatchSeq
                    )
                val catSuperseded = snapAdvanced && newerCommitted
                if (catSuperseded) {
                    // R27-P2-1 / R28-P2-5: Mark (effectiveManager, SessionKey) categories unverified and clear stale
                    // interactive state before authoritative follow-up refresh so a follow-up 503 never keeps old categories clickable!
                    unverifiedConvCategorySessions.add(catScopeKey)
                    loadedSessionEpoch = -1L
                    shouldFollowUpRefresh = true
                    state.update { cur ->
                        val prev = cur.assistantGovernance
                        val clearDisplayed = matchesCachedSessionLocked(
                            cur,
                            ctx.manager,
                            ctx.effectiveManager,
                            key,
                            ctx.startPinnedManagerEpoch,
                        )
                        cur.copy(
                            assistantGovernance = prev.copy(
                                busy = false,
                                conversationCategories = if (clearDisplayed) null else prev.conversationCategories,
                                conversationCategoriesError = if (clearDisplayed) null else prev.conversationCategoriesError,
                            ),
                        )
                    }
                    return@synchronized
                }
                bumpConvCategorySnapshotVersionLocked(ctx.effectiveManager, key)
                recordConvCatCommittedSeqLocked(ctx.effectiveManager, key, putDispatchSeq)
                unverifiedConvCategorySessions.remove(catScopeKey)
                if (ctx.demoMode) {
                    demoCategoriesBySession[key] = updated
                }
                state.update { cur ->
                    val prev = cur.assistantGovernance
                    val activeMatches = matchesSessionAndActiveLocked(
                        cur,
                        ctx.manager,
                        ctx.effectiveManager,
                        key,
                        ctx.startPinnedManagerEpoch,
                    )
                    val cachedMatches = matchesCachedSessionLocked(
                        cur,
                        ctx.manager,
                        ctx.effectiveManager,
                        key,
                        ctx.startPinnedManagerEpoch,
                    )
                    if (activeMatches) {
                        if (loadedManagerEpoch == prevMgrEpoch) loadedManagerEpoch = nextMgrEpoch
                        if (loadedSessionEpoch == prevSessEpoch) loadedSessionEpoch = nextSessEpoch
                        cur.copy(
                            assistantGovernance = prev.copy(
                                busy = false,
                                conversationCategories = updated,
                                conversationCategoriesSupported = true,
                                conversationCategoriesForbidden = false,
                                conversationCategoriesError = null,
                                feedbackKind = SpatialAssistantGovernanceNoticeKind.ConversationCategoriesSaved,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = prev.feedbackNonce + 1L,
                            ),
                        )
                    } else if (cachedMatches) {
                        cur.copy(
                            assistantGovernance = prev.copy(
                                busy = false,
                                conversationCategories = updated,
                                conversationCategoriesSupported = true,
                                conversationCategoriesForbidden = false,
                                conversationCategoriesError = null,
                            ),
                        )
                    } else {
                        if (prev.loaded &&
                            prev.loadedPinnedManager == ctx.effectiveManager &&
                            prev.loadedSessionKey == key
                        ) {
                            loadedSessionEpoch = -1L
                            shouldFollowUpRefresh = true
                        }
                        cur.copy(assistantGovernance = prev.copy(busy = false))
                    }
                }
            }
            if (shouldFollowUpRefresh) {
                // R27-P2-1: Do NOT suppress follow-up 503 failure feedback after a superseded category PUT!
                refresh(expectedHubGen = ctx.hubGen, preserveFeedback = false)
            }
        }
    }

    /**
     * Toggles one sensitive category on an extension strictly on default manager (`forManager(null)`).
     * Uses atomic `PATCH /api/v1/assistant/extension-trust/{id}` when supported by the hub, else versioned `PUT`.
     */
    fun toggleExtensionCategory(
        extensionId: String,
        category: String,
        grant: Boolean,
        expectedOwner: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER,
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedRevision: String? = null,
        expectedInstallFingerprint: SpatialExtensionInstallFingerprint? = null,
    ) {
        val cleanId = SpatialAssistantGovernanceModel.normalizePathSegmentId(extensionId) ?: run {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        val cleanCat = SpatialAssistantGovernanceModel.normalizeCategories(listOf(category))?.singleOrNull() ?: run {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        var effectiveExpectedFp: SpatialExtensionInstallFingerprint? = expectedInstallFingerprint
        launchMutation(
            expectedHubGen = expectedHubGen,
            defaultManagerScoped = true,
            directDenialSection = DirectDenialSection.ExtensionTrust,
            atomicWireDispatch = true,
            precondition = { st, activeManager, activeSession ->
                val gov = st.assistantGovernance
                val existing = gov.extensionTrusts.firstOrNull { it.extension == cleanId }
                val liveRev = existing?.revision?.takeIf(String::isNotBlank)
                val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
                val usesAtomicPatch = !grant && gov.extensionTrustSupportsGrantPatch
                val nextCatsPreview = existing?.let { row ->
                    if (grant) (row.categories + cleanCat).distinct().sorted() else (row.categories - cleanCat).sorted()
                }.orEmpty()
                // R23-P1-4: A revisionless full PUT carrying trust=owner or any retained categories can restore
                // privileges removed by another client; only atomic PATCH or empty third-party PUT is safe without revision!
                val fullPutCanRestore = grant || existing?.owner == true || nextCatsPreview.isNotEmpty()
                if (grant && effectiveExpectedFp == null) {
                    effectiveExpectedFp = resolveInstalledExtensionFingerprintLocked(st, cleanId, gov.extensionTrustManagerId)
                }
                val grantMissingInstallEvidence = grant && !demoMode && (
                    needsExtTrustReconcile ||
                        !isExtensionCurrentlyInstalledLocked(st, cleanId, gov.extensionTrustManagerId) ||
                        effectiveExpectedFp == null ||
                        !matchesExpectedInstallFingerprintLocked(st, cleanId, gov.extensionTrustManagerId, effectiveExpectedFp!!)
                    )
                when {
                    !gov.loaded ||
                        gov.loadedManager != activeManager ||
                        gov.loadedSessionKey != activeSession?.key ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    gov.extensionTrustForbidden -> SpatialAssistantGovernanceErrorKind.Forbidden
                    !gov.extensionTrustSupported -> SpatialAssistantGovernanceErrorKind.Unsupported
                    gov.extensionTrustSnapshotIncomplete ||
                        !gov.extensionTrustOwnerChecked ||
                        (gov.extensionTrustError != null && gov.extensionTrusts.isEmpty()) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    expectedOwner != SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER &&
                        gov.extensionTrustManagerId != expectedOwner ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    isObsoleteExtensionTrustOwnerLocked(st) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    // P1-1 / R21-P1-6 / R22-P1-2 / R36-P2-3 / R38-P1-3: Reject absent rows, stale caller revisions,
                    // explicit fingerprint drift, AND locally uninstalled rows ONLY when widening (`grant=true`);
                    // category revocation (`grant=false`) against a live trust record MUST NEVER be blocked by an old uninstall marker!
                    (grant && isLocallyUninstalledLocked(gov.extensionTrustManagerId, cleanId)) ||
                        existing == null ||
                        (expectedInstallFingerprint != null && !matchesExpectedInstallFingerprintLocked(st, cleanId, gov.extensionTrustManagerId, expectedInstallFingerprint)) ||
                        (expectedRevision != null && liveRev != expectedRevision) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    // R22-P1-3 / R23-P1-4: Require authoritative revision for full PUTs that can widen or restore cached privileges!
                    !demoMode && !usesAtomicPatch && fullPutCanRestore && liveRev == null ->
                        SpatialAssistantGovernanceErrorKind.Unsupported
                    // R37-P1-1: Require affirmative authoritative installation evidence + matching fingerprint on privilege widening (`grant=true`)!
                    grantMissingInstallEvidence ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    else -> null
                }
            },
            preDispatchCheckLocked = { cur, ctx ->
                val gov = cur.assistantGovernance
                val hasRow = gov.extensionTrusts.any { it.extension == cleanId }
                if (!grant) {
                    // R38-P1-3: Category revocation operates directly on the authoritative trust record!
                    hasRow
                } else if (ctx.demoMode) {
                    hasRow && !isLocallyUninstalledLocked(gov.extensionTrustManagerId, cleanId)
                } else {
                    val fp = effectiveExpectedFp
                    hasRow &&
                        !isLocallyUninstalledLocked(gov.extensionTrustManagerId, cleanId) &&
                        !needsExtTrustReconcile &&
                        currentExtensionsAuthorityGenLocked() == ctx.startExtAuthorityGen &&
                        isExtensionCurrentlyInstalledLocked(cur, cleanId, gov.extensionTrustManagerId) &&
                        fp != null &&
                        matchesExpectedInstallFingerprintLocked(cur, cleanId, gov.extensionTrustManagerId, fp)
                }
            },
        ) { ctx ->
            // P1-2: Read ONLY the immutable snapshot captured atomically under hubStorageLock at launch time
            // so a queued coroutine can never read B's empty errored state and send an unversioned PUT to A!
            val currentState = ctx.startGovState ?: state.value.assistantGovernance
            val existing = currentState.extensionTrusts.firstOrNull { it.extension == cleanId } ?: run {
                finishError(ctx, SpatialAssistantGovernanceErrorKind.Conflict, null, defaultManagerScoped = true)
                return@launchMutation
            }
            val nextCats = if (grant) {
                (existing.categories + cleanCat).distinct().sorted()
            } else {
                (existing.categories - cleanCat).sorted()
            }
            val gate = ctx.dispatchGate
            val saved = if (ctx.demoMode) {
                SpatialExtensionTrustItem(
                    extension = cleanId,
                    trust = existing.trust,
                    categories = nextCats,
                    revision = "demo-rev-${System.nanoTime()}",
                )
            } else {
                val wire = ctx.wireClient ?: run {
                    finishError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null, defaultManagerScoped = true)
                    return@launchMutation
                }
                // R34-P1-2 / R35-P1-1 / R37-P1-1 / R37-P2-6: Before granting a new sensitive category, verify live
                // installation identity matches the confirmed installation fingerprint across all stable fields!
                if (grant) {
                    val liveId = wire.liveExtensionIdentity(ctx.extensionTrustManagerId, cleanId)
                    if (liveId == null) {
                        onExtensionUninstalled(
                            extensionId = cleanId,
                            expectedHubGen = ctx.hubGen,
                            expectedOwner = ctx.extensionTrustManagerId,
                            expectedOwnerEpoch = ctx.startExtOwnerEpoch,
                            expectedExtAuthorityGen = ctx.startExtAuthorityGen,
                            expectedExtOpSeq = ctx.startExtOpEventSeq,
                            expectedParitySyncSeq = ctx.startParityExtensionsSyncSeq,
                            expectedParityCommitSeq = ctx.startParityExtensionsCommitSeq,
                        )
                        finishError(ctx, SpatialAssistantGovernanceErrorKind.Conflict, null, defaultManagerScoped = true)
                        // R43-P2-12: Reconcile Parity & Governance immediately after a negative live probe sets
                        // needsExtTrustReconcile=true so unrelated installed extensions are never stranded!
                        if (synchronized(hubStorageLock) { currentGenLocked() == ctx.hubGen }) {
                            onRequestParityRefresh(ctx.hubGen)
                            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
                        }
                        return@launchMutation
                    }
                    val fp = effectiveExpectedFp
                    if (fp != null && !liveId.matchesInstallFingerprint(fp)) {
                        var shouldReconcileMismatch = false
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == ctx.hubGen) {
                                needsExtTrustReconcile = true
                                extensionTrustSnapshotVersion++
                                lastLiveConfirmedManagers = null
                                onInvalidateExtensionsAuthorityLocked()
                                state.update { cur ->
                                    if (cur.hubParity.extensionsAuthoritative) {
                                        cur.copy(hubParity = cur.hubParity.copy(extensionsAuthoritative = false))
                                    } else {
                                        cur
                                    }
                                }
                                shouldReconcileMismatch = true
                            }
                        }
                        finishError(ctx, SpatialAssistantGovernanceErrorKind.Conflict, null, defaultManagerScoped = true)
                        if (shouldReconcileMismatch) {
                            onRequestParityRefresh(ctx.hubGen)
                            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
                        }
                        return@launchMutation
                    }
                }
                try {
                    // R21-P1-6 / R22-P1-3 / R32-P1-1 / R35-P1-1: Widening grants (`grant == true`) MUST use existence-protected,
                    // versioned PUT with a concrete non-default row `expected_revision`; combine final scope/precondition
                    // validation, sequence reservation, and non-suspending HTTP enqueue under ONE lock!
                    if (!grant && currentState.extensionTrustSupportsGrantPatch) {
                        if (gate != null) {
                            wire.patchExtensionGrantAtomic(
                                manager = ctx.extensionTrustManagerId,
                                extensionId = cleanId,
                                category = cleanCat,
                                grant = false,
                                beforeEnqueueLocked = gate::beforeEnqueueLocked,
                            )
                        } else {
                            wire.patchExtensionGrant(ctx.extensionTrustManagerId, cleanId, cleanCat, false)
                        }
                    } else {
                        val expectedRev = expectedRevision ?: existing.revision?.takeIf(String::isNotBlank)
                        val defaultRev = currentState.extensionTrustDefaultRevision?.takeIf(String::isNotBlank)
                        val fullPutCanRestore = grant || existing.owner || nextCats.isNotEmpty()
                        if (fullPutCanRestore && (expectedRev.isNullOrBlank() || (defaultRev != null && expectedRev == defaultRev))) {
                            finishError(
                                ctx,
                                if (expectedRev.isNullOrBlank()) SpatialAssistantGovernanceErrorKind.Unsupported else SpatialAssistantGovernanceErrorKind.Conflict,
                                null,
                                defaultManagerScoped = true,
                            )
                            return@launchMutation
                        }
                        if (gate != null) {
                            wire.replaceExtensionTrustAtomic(
                                manager = ctx.extensionTrustManagerId,
                                extensionId = cleanId,
                                trust = existing.trust,
                                categories = nextCats,
                                expectedRevision = expectedRev,
                                beforeEnqueueLocked = gate::beforeEnqueueLocked,
                            )
                        } else {
                            wire.replaceExtensionTrust(
                                manager = ctx.extensionTrustManagerId,
                                extensionId = cleanId,
                                trust = existing.trust,
                                categories = nextCats,
                                expectedRevision = expectedRev,
                            )
                        }
                    }
                } catch (moved: SpatialExtensionTrustMovedException) {
                    val committedErrCtx = gate?.committedContext() ?: ctx
                    reconcileExtensionTrustConflict(committedErrCtx, moved, expectedExtensionId = cleanId)
                    return@launchMutation
                } catch (ce: CancellationException) {
                    throw ce
                } catch (aborted: SpatialDispatchAbortedException) {
                    throw aborted
                } catch (e: Throwable) {
                    val committedErrCtx = gate?.committedContext() ?: ctx
                    val (errKind, errDetail) = SpatialAssistantGovernanceModel.classifyError(e)
                    if (errKind == SpatialAssistantGovernanceErrorKind.Offline ||
                        errKind == SpatialAssistantGovernanceErrorKind.Failed
                    ) {
                        handleAmbiguousExtensionTrustWriteFailure(committedErrCtx, cleanId, errKind, errDetail)
                        return@launchMutation
                    }
                    throw e
                }
            }
            val committedCtx = gate?.committedContext() ?: ctx
            applyMutationAndFinish(
                committedCtx,
                SpatialAssistantGovernanceNoticeKind.ExtensionTrustSaved,
                defaultManagerScoped = true,
                mutatedExtensionId = cleanId,
                returnedExtTrustItem = saved,
            ) { gov ->
                // P2-3: Restore supported=true / forbidden=false when an authoritative write succeeds after an early 404!
                gov.copy(
                    extensionTrusts = upsertExtensionTrustItem(gov.extensionTrusts, saved),
                    extensionTrustSupported = true,
                    extensionTrustForbidden = false,
                    extensionTrustError = null,
                )
            }
        }
    }

    /**
     * R40-P1-4: Verifies the live installation identity (`GET /api/v1/extensions/{id}/-/`) AT PROMPT-OPEN TIME
     * before enabling Owner confirmation so any same-ID, same-name, same-version, same-source local reinstall
     * with a different publisher/origin/homepage/revision/kind/permissions between opening confirmation and tapping
     * Confirm is caught BEFORE Step A writes even a baseline row!
     */
    fun prepareOwnerConfirmation(
        extensionId: String,
        configured: Boolean,
        expectedRevision: String? = null,
        expectedOwner: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER,
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedInstallFingerprint: SpatialExtensionInstallFingerprint? = null,
    ) {
        val cleanId = SpatialAssistantGovernanceModel.normalizePathSegmentId(extensionId) ?: run {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        val prep = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            if (st.assistantGovernance.busy || st.assistantGovernance.outboundPolling) return
            val gov = st.assistantGovernance
            val activeSession = st.activeAssistantSession
            val activeManager = SpatialAssistantGovernanceModel.normalizeManager(activeSession?.manager)
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            if (!gov.loaded ||
                gov.loadedManager != activeManager ||
                gov.loadedSessionKey != activeSession?.key ||
                !matchesExpectedScopeLocked(st, expectedScope) ||
                isObsoleteDefaultManagerLocked(st) ||
                isObsoleteExtensionTrustOwnerLocked(st) ||
                !gov.extensionTrustOwnerChecked ||
                gov.extensionTrustSnapshotIncomplete ||
                gov.extensionTrustForbidden ||
                !gov.extensionTrustSupported ||
                (gov.extensionTrustError != null && gov.extensionTrusts.isEmpty()) ||
                (expectedOwner != SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER &&
                    gov.extensionTrustManagerId != expectedOwner)
            ) {
                emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                return
            }
            val existing = gov.extensionTrusts.firstOrNull { it.extension == cleanId }
            val liveRev = if (configured) {
                existing?.revision?.takeIf(String::isNotBlank)
            } else {
                gov.extensionTrustDefaultRevision?.takeIf(String::isNotBlank)
            }
            val fp = expectedInstallFingerprint?.copy(liveIdentity = null)
                ?: resolveInstalledExtensionFingerprintLocked(st, cleanId, gov.extensionTrustManagerId)
            val stateMatches = if (configured) {
                existing != null && !existing.owner
            } else {
                existing == null
            }
            if (!stateMatches ||
                needsExtTrustReconcile ||
                isLocallyUninstalledLocked(gov.extensionTrustManagerId, cleanId) ||
                !isExtensionCurrentlyInstalledLocked(st, cleanId, gov.extensionTrustManagerId) ||
                (expectedRevision != null && liveRev != expectedRevision) ||
                (!demoMode && liveRev == null) ||
                (!demoMode && (fp == null || !matchesExpectedInstallFingerprintLocked(st, cleanId, gov.extensionTrustManagerId, fp)))
            ) {
                emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                return
            }
            val baseTarget = SpatialOwnerConfirmationTarget(
                extensionId = cleanId,
                owner = gov.extensionTrustManagerId,
                configured = configured,
                trustRevision = liveRev,
                installFingerprint = fp,
                confirmedLiveIdentity = null,
            )
            cancelOwnerConfirmationLocked()
            val seq = ownerConfirmSeq
            if (demoMode) {
                val demoLive = SpatialLiveExtensionIdentity(
                    id = cleanId,
                    version = fp?.version,
                    source = fp?.source,
                    market = fp?.market,
                    name = fp?.name?.takeIf(String::isNotEmpty),
                    kind = fp?.kind,
                    description = fp?.description,
                    attached = fp?.attached != null,
                    attachedVersion = fp?.attached?.removePrefix("attached:")?.takeIf(String::isNotEmpty),
                )
                state.update { cur ->
                    cur.copy(
                        assistantGovernance = cur.assistantGovernance.copy(
                            pendingOwnerConfirmation = baseTarget.copy(
                                installFingerprint = fp?.copy(liveIdentity = demoLive),
                                confirmedLiveIdentity = demoLive,
                            ),
                            ownerConfirmationLoading = false,
                        ),
                    )
                }
                return
            }
            val scope = activeScopeLocked() ?: defaultScope
            val effectiveManager = activeManager ?: gov.loadedPinnedManager
            val managerApi = resolveApiLocked(hubGen, effectiveManager)
            val defaultApi = resolveApiLocked(hubGen, null)
            val wireClient = resolveWireClientLocked(hubGen, managerApi, defaultApi)
            state.update { cur ->
                cur.copy(
                    assistantGovernance = cur.assistantGovernance.copy(
                        pendingOwnerConfirmation = baseTarget,
                        ownerConfirmationLoading = true,
                    ),
                )
            }
            RequestContext(
                hubGen = hubGen,
                seq = seq,
                scope = scope,
                demoMode = false,
                manager = activeManager,
                effectiveManager = effectiveManager,
                activeSession = activeSession,
                managerApi = managerApi,
                defaultApi = defaultApi,
                wireClient = wireClient,
                extensionTrustManagerId = gov.extensionTrustManagerId,
                startExtOwnerEpoch = gov.extensionTrustOwnerEpoch,
                startExtAuthorityGen = currentExtensionsAuthorityGenLocked(),
                startExtOpEventSeq = extensionOpEventSeq,
                startParityExtensionsSyncSeq = parityExtensionsSyncSeq,
                startParityExtensionsCommitSeq = parityExtensionsCommitSeq,
                startExtSnapshotVersion = extensionTrustSnapshotVersion,
            ) to baseTarget
        }
        val (ctx, baseTarget) = prep
        val fp = baseTarget.installFingerprint ?: return
        val job = ctx.scope.launch {
            val wire = ctx.wireClient ?: run {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == ctx.hubGen && ownerConfirmSeq == ctx.seq) {
                        state.update { cur ->
                            cur.copy(
                                assistantGovernance = cur.assistantGovernance.copy(
                                    pendingOwnerConfirmation = null,
                                    ownerConfirmationLoading = false,
                                ),
                            )
                        }
                        emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Offline)
                    }
                }
                return@launch
            }
            try {
                val liveId = wire.liveExtensionIdentity(ctx.extensionTrustManagerId, cleanId)
                if (liveId == null) {
                    // R42-P2-15: Check ownerConfirmSeq BEFORE invoking onExtensionUninstalled (which bumps
                    // ownerConfirmSeq via cancelOwnerConfirmationLocked!) so Conflict is reliably surfaced AND
                    // parity + governance reconciliation always runs to clear needsExtTrustReconcile for other extensions!
                    val isStillCurrent = synchronized(hubStorageLock) {
                        if (currentGenLocked() == ctx.hubGen && ownerConfirmSeq == ctx.seq) {
                            state.update { cur ->
                                cur.copy(
                                    assistantGovernance = cur.assistantGovernance.copy(
                                        pendingOwnerConfirmation = null,
                                        ownerConfirmationLoading = false,
                                    ),
                                )
                            }
                            emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                            true
                        } else {
                            false
                        }
                    }
                    if (isStillCurrent) {
                        onExtensionUninstalled(
                            extensionId = cleanId,
                            expectedHubGen = ctx.hubGen,
                            expectedOwner = ctx.extensionTrustManagerId,
                            expectedOwnerEpoch = ctx.startExtOwnerEpoch,
                            expectedExtAuthorityGen = ctx.startExtAuthorityGen,
                            expectedExtOpSeq = ctx.startExtOpEventSeq,
                            expectedParitySyncSeq = ctx.startParityExtensionsSyncSeq,
                            expectedParityCommitSeq = ctx.startParityExtensionsCommitSeq,
                        )
                        onRequestParityRefresh(ctx.hubGen)
                        refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
                    }
                    return@launch
                }
                if (!liveId.matchesInstallFingerprint(fp)) {
                    var shouldReconcile = false
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == ctx.hubGen && ownerConfirmSeq == ctx.seq) {
                            needsExtTrustReconcile = true
                            extensionTrustSnapshotVersion++
                            lastLiveConfirmedManagers = null
                            onInvalidateExtensionsAuthorityLocked()
                            state.update { cur ->
                                cur.copy(
                                    hubParity = if (cur.hubParity.extensionsAuthoritative) {
                                        cur.hubParity.copy(extensionsAuthoritative = false)
                                    } else {
                                        cur.hubParity
                                    },
                                    assistantGovernance = cur.assistantGovernance.copy(
                                        pendingOwnerConfirmation = null,
                                        ownerConfirmationLoading = false,
                                    ),
                                )
                            }
                            emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                            shouldReconcile = true
                        }
                    }
                    if (shouldReconcile) {
                        onRequestParityRefresh(ctx.hubGen)
                        refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
                    }
                    return@launch
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != ctx.hubGen || ownerConfirmSeq != ctx.seq) return@synchronized
                    val cur = state.value
                    val gov = cur.assistantGovernance
                    val reconciled = SpatialAssistantGovernanceModel.reconcileConfirmingOwnerTarget(
                        confirming = baseTarget,
                        currentOwner = gov.extensionTrustManagerId,
                        extensionTrusts = gov.extensionTrusts,
                        installedExtensions = cur.hubParity.extensions,
                        defaultRevision = gov.extensionTrustDefaultRevision,
                        snapshotIncomplete = gov.extensionTrustSnapshotIncomplete,
                        locallyUninstalledExtensionIds = gov.locallyUninstalledExtensionIds,
                        extensionsAuthoritative = cur.hubParity.extensionsAuthoritative,
                    )
                    val stillConsistent = reconciled != null &&
                        !isObsoleteDefaultManagerLocked(cur) &&
                        !isObsoleteExtensionTrustOwnerLocked(cur) &&
                        !needsExtTrustReconcile &&
                        gov.extensionTrustManagerId == ctx.extensionTrustManagerId &&
                        gov.extensionTrustOwnerEpoch == ctx.startExtOwnerEpoch &&
                        currentExtensionsAuthorityGenLocked() == ctx.startExtAuthorityGen &&
                        extensionTrustSnapshotVersion == ctx.startExtSnapshotVersion &&
                        matchesExpectedScopeLocked(cur, expectedScope)
                    if (!stillConsistent) {
                        state.update { s ->
                            s.copy(
                                assistantGovernance = s.assistantGovernance.copy(
                                    pendingOwnerConfirmation = null,
                                    ownerConfirmationLoading = false,
                                ),
                            )
                        }
                        emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                    } else {
                        state.update { s ->
                            s.copy(
                                assistantGovernance = s.assistantGovernance.copy(
                                    pendingOwnerConfirmation = baseTarget.copy(
                                        installFingerprint = fp.copy(liveIdentity = liveId),
                                        confirmedLiveIdentity = liveId,
                                    ),
                                    ownerConfirmationLoading = false,
                                ),
                            )
                        }
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (errKind, errDetail) = SpatialAssistantGovernanceModel.classifyError(e)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == ctx.hubGen && ownerConfirmSeq == ctx.seq) {
                        state.update { s ->
                            val prev = s.assistantGovernance
                            s.copy(
                                assistantGovernance = prev.copy(
                                    pendingOwnerConfirmation = null,
                                    ownerConfirmationLoading = false,
                                    feedbackKind = null,
                                    feedbackErrorKind = errKind,
                                    feedbackDetail = errDetail,
                                    feedbackNonce = prev.feedbackNonce + 1L,
                                ),
                            )
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == ctx.hubGen && ownerConfirmSeq == ctx.seq) {
                ownerConfirmJob = job
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (ownerConfirmJob === job) {
                    ownerConfirmJob = null
                    if (currentGenLocked() == ctx.hubGen &&
                        ownerConfirmSeq == ctx.seq &&
                        state.value.assistantGovernance.ownerConfirmationLoading
                    ) {
                        state.update { s ->
                            s.copy(
                                assistantGovernance = s.assistantGovernance.copy(
                                    pendingOwnerConfirmation = null,
                                    ownerConfirmationLoading = false,
                                ),
                            )
                        }
                    }
                }
            }
        }
    }

    fun cancelOwnerConfirmation(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            cancelOwnerConfirmationLocked()
            state.update { cur ->
                val prev = cur.assistantGovernance
                if (prev.pendingOwnerConfirmation != null || prev.ownerConfirmationLoading) {
                    cur.copy(
                        assistantGovernance = prev.copy(
                            pendingOwnerConfirmation = null,
                            ownerConfirmationLoading = false,
                        ),
                    )
                } else {
                    cur
                }
            }
        }
    }

    private fun cancelOwnerConfirmationLocked() {
        ownerConfirmSeq++
        ownerConfirmJob?.cancel()
        ownerConfirmJob = null
    }

    /**
     * Replaces extension trust strictly on default manager (`forManager(null)`) carrying `expected_revision`.
     * P1-2 / R22-P1-1 / R22-P1-2 / R22-P1-3:
     * - Verifies caller [expectedRevision] against live authoritative revision (never falling back to defaultRevision on existing rows).
     * - Rejects privilege-widening operations (including Owner promotion and new row creation) whenever no authoritative revision exists.
     * - Requires current installation membership and clean reconciliation state for new trust rows, both at enqueue AND pre-dispatch.
     */
    fun saveExtensionTrust(
        extensionId: String,
        trust: String,
        categories: List<String>,
        expectedRevision: String? = null,
        expectedOwner: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER,
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedInstallFingerprint: SpatialExtensionInstallFingerprint? = null,
    ) {
        val validated = SpatialAssistantGovernanceModel.validateExtensionTrust(extensionId, trust, categories)
        if (validated == null) {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        var effectiveExpectedFp: SpatialExtensionInstallFingerprint? = expectedInstallFingerprint
        launchMutation(
            expectedHubGen = expectedHubGen,
            defaultManagerScoped = true,
            directDenialSection = DirectDenialSection.ExtensionTrust,
            atomicWireDispatch = true,
            precondition = { st, activeManager, activeSession ->
                val gov = st.assistantGovernance
                val existing = gov.extensionTrusts.firstOrNull { it.extension == validated.extension }
                val liveRev = if (existing != null) {
                    existing.revision?.takeIf(String::isNotBlank)
                } else {
                    gov.extensionTrustDefaultRevision?.takeIf(String::isNotBlank)
                }
                val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
                // R22-P1-3 / R23-P1-4: Full replacement PUT carrying trust=owner, any retained categories, or new row
                // creation requires an authoritative revision so stale PUTs never restore revoked privileges!
                val fullPutRequiresRevision = existing == null ||
                    validated.trust == ExtensionTrust.OWNER ||
                    validated.categories.isNotEmpty()
                // R37-P1-1: Every privilege-widening operation (creating a trust row, promoting to Owner, or adding
                // sensitive categories) requires affirmative authoritative installation evidence + matching fingerprint!
                val isPrivilegeWidening = existing == null ||
                    (validated.trust == ExtensionTrust.OWNER && !existing.owner) ||
                    validated.categories.any { it !in existing.categories }
                if (isPrivilegeWidening && effectiveExpectedFp == null) {
                    effectiveExpectedFp = resolveInstalledExtensionFingerprintLocked(st, validated.extension, gov.extensionTrustManagerId)
                }
                val wideningMissingInstallEvidence = isPrivilegeWidening && (
                    needsExtTrustReconcile ||
                        !isExtensionCurrentlyInstalledLocked(st, validated.extension, gov.extensionTrustManagerId) ||
                        (!demoMode && (effectiveExpectedFp == null || !matchesExpectedInstallFingerprintLocked(st, validated.extension, gov.extensionTrustManagerId, effectiveExpectedFp!!)))
                    )
                when {
                    !gov.loaded ||
                        gov.loadedManager != activeManager ||
                        gov.loadedSessionKey != activeSession?.key ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    gov.extensionTrustForbidden -> SpatialAssistantGovernanceErrorKind.Forbidden
                    !gov.extensionTrustSupported -> SpatialAssistantGovernanceErrorKind.Unsupported
                    gov.extensionTrustSnapshotIncomplete ||
                        !gov.extensionTrustOwnerChecked ||
                        (gov.extensionTrustError != null && gov.extensionTrusts.isEmpty()) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    expectedOwner != SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER &&
                        gov.extensionTrustManagerId != expectedOwner ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    isObsoleteExtensionTrustOwnerLocked(st) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    // R22-P1-2 / R36-P1-1 / R36-P2-3 / R38-P1-3: Reject locally uninstalled extensions on widening writes
                    // and explicit installation fingerprint drift; narrowing/downgrade writes on an existing trust row
                    // stay unblocked even if an older local uninstall marker has not yet been cleared by `/extensions`!
                    (isPrivilegeWidening && isLocallyUninstalledLocked(gov.extensionTrustManagerId, validated.extension)) ||
                        (expectedInstallFingerprint != null && !matchesExpectedInstallFingerprintLocked(st, validated.extension, gov.extensionTrustManagerId, expectedInstallFingerprint)) ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    // P1-1: Reject missing or changed live revisions whenever caller supplied a known revision!
                    expectedRevision != null && liveRev != expectedRevision ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    // R22-P1-3 / R23-P1-4: Require authoritative revision for full PUTs that can create/widen/restore cached privileges!
                    !demoMode && fullPutRequiresRevision && liveRev == null ->
                        SpatialAssistantGovernanceErrorKind.Unsupported
                    // R37-P1-1: Require live installed membership + reconciled snapshot + matching fingerprint for ALL widening!
                    wideningMissingInstallEvidence ->
                        SpatialAssistantGovernanceErrorKind.Conflict
                    else -> null
                }
            },
            preDispatchCheckLocked = { cur, ctx ->
                val gov = cur.assistantGovernance
                val startExisting = ctx.startGovState?.extensionTrusts?.firstOrNull { it.extension == validated.extension }
                val curExisting = gov.extensionTrusts.firstOrNull { it.extension == validated.extension }
                val isPrivilegeWidening = curExisting == null ||
                    (validated.trust == ExtensionTrust.OWNER && !curExisting.owner) ||
                    validated.categories.any { it !in curExisting.categories }
                val fp = effectiveExpectedFp
                val wideningOk = !isPrivilegeWidening || (
                    !isLocallyUninstalledLocked(gov.extensionTrustManagerId, validated.extension) &&
                        !needsExtTrustReconcile &&
                        currentExtensionsAuthorityGenLocked() == ctx.startExtAuthorityGen &&
                        isExtensionCurrentlyInstalledLocked(cur, validated.extension, gov.extensionTrustManagerId) &&
                        (ctx.demoMode || (fp != null && matchesExpectedInstallFingerprintLocked(cur, validated.extension, gov.extensionTrustManagerId, fp)))
                    )
                (expectedInstallFingerprint == null || matchesExpectedInstallFingerprintLocked(cur, validated.extension, gov.extensionTrustManagerId, expectedInstallFingerprint)) &&
                    (startExisting != null) == (curExisting != null) &&
                    wideningOk
            },
        ) { ctx ->
            // P1-2: Read ONLY the immutable snapshot captured atomically under hubStorageLock at launch time.
            val currentState = ctx.startGovState ?: state.value.assistantGovernance
            val existing = currentState.extensionTrusts.firstOrNull { it.extension == validated.extension }
            val authoritativeRev = if (existing != null) {
                existing.revision?.takeIf(String::isNotBlank)
            } else {
                currentState.extensionTrustDefaultRevision?.takeIf(String::isNotBlank)
            }
            val fullPutRequiresRevision = existing == null ||
                validated.trust == ExtensionTrust.OWNER ||
                validated.categories.isNotEmpty()
            val isPrivilegeWidening = existing == null ||
                (validated.trust == ExtensionTrust.OWNER && !existing.owner) ||
                validated.categories.any { it !in existing.categories }
            val revisionToSend = expectedRevision ?: authoritativeRev
            val gate = ctx.dispatchGate
            val saved = if (ctx.demoMode) {
                validated.copy(revision = "demo-rev-${System.nanoTime()}")
            } else {
                if (fullPutRequiresRevision && revisionToSend.isNullOrBlank()) {
                    finishError(ctx, SpatialAssistantGovernanceErrorKind.Unsupported, null, defaultManagerScoped = true)
                    return@launchMutation
                }
                val defaultRev = currentState.extensionTrustDefaultRevision?.takeIf(String::isNotBlank)
                if (existing != null && fullPutRequiresRevision && defaultRev != null && revisionToSend == defaultRev) {
                    finishError(ctx, SpatialAssistantGovernanceErrorKind.Conflict, null, defaultManagerScoped = true)
                    return@launchMutation
                }
                val wire = ctx.wireClient ?: run {
                    finishError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null, defaultManagerScoped = true)
                    return@launchMutation
                }
                // R34-P1-2 / R35-P1-1 / R37-P1-1: Verify live installation identity via non-kept
                // `GET /api/v1/extensions/{id}/-/` pinned to `extensionTrustManagerId` BEFORE any privilege widening
                // (or whenever caller explicitly bound an expectedInstallFingerprint); revocations stay independent!
                val isFirstTimePrivilegeWidening = existing == null &&
                    (validated.trust == ExtensionTrust.OWNER || validated.categories.isNotEmpty())
                val preIdentity = if (isPrivilegeWidening || expectedInstallFingerprint != null) {
                    val liveId = wire.liveExtensionIdentity(ctx.extensionTrustManagerId, validated.extension)
                    if (liveId == null) {
                        onExtensionUninstalled(
                            extensionId = validated.extension,
                            expectedHubGen = ctx.hubGen,
                            expectedOwner = ctx.extensionTrustManagerId,
                            expectedOwnerEpoch = ctx.startExtOwnerEpoch,
                            expectedExtAuthorityGen = ctx.startExtAuthorityGen,
                            expectedExtOpSeq = ctx.startExtOpEventSeq,
                            expectedParitySyncSeq = ctx.startParityExtensionsSyncSeq,
                            expectedParityCommitSeq = ctx.startParityExtensionsCommitSeq,
                        )
                        finishError(ctx, SpatialAssistantGovernanceErrorKind.Conflict, null, defaultManagerScoped = true)
                        // R43-P2-12: Reconcile Parity & Governance immediately after a negative live probe sets
                        // needsExtTrustReconcile=true so unrelated installed extensions are never stranded!
                        if (synchronized(hubStorageLock) { currentGenLocked() == ctx.hubGen }) {
                            onRequestParityRefresh(ctx.hubGen)
                            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
                        }
                        return@launchMutation
                    }
                    // R36-P1-1 / R37-P1-1 / R37-P2-9: Compare ALL stable live installation fields (version, source,
                    // market, attached, name — including disappearance of previously present fields!) against the
                    // confirmed installation fingerprint, and invalidate stale parity alongside governance refresh!
                    val expectedFp = effectiveExpectedFp
                    if (expectedFp == null || !liveId.matchesInstallFingerprint(expectedFp)) {
                        var shouldReconcileMismatch = false
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == ctx.hubGen) {
                                needsExtTrustReconcile = true
                                extensionTrustSnapshotVersion++
                                lastLiveConfirmedManagers = null
                                onInvalidateExtensionsAuthorityLocked()
                                state.update { cur ->
                                    if (cur.hubParity.extensionsAuthoritative) {
                                        cur.copy(hubParity = cur.hubParity.copy(extensionsAuthoritative = false))
                                    } else {
                                        cur
                                    }
                                }
                                shouldReconcileMismatch = true
                            }
                        }
                        finishError(ctx, SpatialAssistantGovernanceErrorKind.Conflict, null, defaultManagerScoped = true)
                        if (shouldReconcileMismatch) {
                            onRequestParityRefresh(ctx.hubGen)
                            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
                        }
                        return@launchMutation
                    }
                    liveId
                } else {
                    null
                }
                try {
                    if (isFirstTimePrivilegeWidening) {
                        // R35-P1-1: Two-step installation-bound promotion for first-time Owner/category grants!
                        // Step A: Create a zero-privilege `third_party, []` baseline row using `expected_revision = unset`
                        // to obtain a concrete non-unset server revision (an uninstall before Step A leaves ZERO privilege).
                        val baseline = if (gate != null) {
                            wire.replaceExtensionTrustAtomic(
                                manager = ctx.extensionTrustManagerId,
                                extensionId = validated.extension,
                                trust = ExtensionTrust.THIRD_PARTY,
                                categories = emptyList(),
                                expectedRevision = revisionToSend,
                                beforeEnqueueLocked = gate::beforeEnqueueLocked,
                            )
                        } else {
                            wire.replaceExtensionTrust(
                                manager = ctx.extensionTrustManagerId,
                                extensionId = validated.extension,
                                trust = ExtensionTrust.THIRD_PARTY,
                                categories = emptyList(),
                                expectedRevision = revisionToSend,
                            )
                        }
                        val stepCommittedCtx = gate?.committedContext() ?: ctx
                        val baselineRev = baseline.revision?.takeIf(String::isNotBlank)
                        if (baselineRev == null || baselineRev == revisionToSend || (defaultRev != null && baselineRev == defaultRev)) {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == ctx.hubGen) needsExtTrustReconcile = true
                            }
                            finishError(stepCommittedCtx, SpatialAssistantGovernanceErrorKind.Unsupported, null, defaultManagerScoped = true)
                            return@launchMutation
                        }
                        // Step B: Re-verify live installation identity AFTER the baseline row exists. If an uninstall
                        // or replacement ran before Step A or between Step A and Step B, abort BEFORE writing Owner/categories!
                        val postBaselineIdentity = wire.liveExtensionIdentity(ctx.extensionTrustManagerId, validated.extension)
                        if (postBaselineIdentity == null) {
                            onExtensionUninstalled(
                                extensionId = validated.extension,
                                expectedHubGen = ctx.hubGen,
                                expectedOwner = ctx.extensionTrustManagerId,
                                expectedOwnerEpoch = ctx.startExtOwnerEpoch,
                                expectedExtAuthorityGen = ctx.startExtAuthorityGen,
                                expectedExtOpSeq = ctx.startExtOpEventSeq,
                                expectedParitySyncSeq = ctx.startParityExtensionsSyncSeq,
                                expectedParityCommitSeq = ctx.startParityExtensionsCommitSeq,
                            )
                            finishError(stepCommittedCtx, SpatialAssistantGovernanceErrorKind.Conflict, null, defaultManagerScoped = true)
                            // R43-P2-12: Reconcile Parity & Governance immediately after a negative post-baseline probe
                            // sets needsExtTrustReconcile=true so unrelated installed extensions are never stranded!
                            if (synchronized(hubStorageLock) { currentGenLocked() == ctx.hubGen }) {
                                onRequestParityRefresh(ctx.hubGen)
                                refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
                            }
                            return@launchMutation
                        }
                        val expectedFp = effectiveExpectedFp
                        if (postBaselineIdentity != preIdentity ||
                            expectedFp == null ||
                            !postBaselineIdentity.matchesInstallFingerprint(expectedFp)
                        ) {
                            var shouldReconcileMismatch = false
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == ctx.hubGen) {
                                    needsExtTrustReconcile = true
                                    extensionTrustSnapshotVersion++
                                    lastLiveConfirmedManagers = null
                                    onInvalidateExtensionsAuthorityLocked()
                                    state.update { cur ->
                                        if (cur.hubParity.extensionsAuthoritative) {
                                            cur.copy(hubParity = cur.hubParity.copy(extensionsAuthoritative = false))
                                        } else {
                                            cur
                                        }
                                    }
                                    shouldReconcileMismatch = true
                                }
                            }
                            finishError(stepCommittedCtx, SpatialAssistantGovernanceErrorKind.Conflict, null, defaultManagerScoped = true)
                            if (shouldReconcileMismatch) {
                                onRequestParityRefresh(ctx.hubGen)
                                refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
                            }
                            return@launchMutation
                        }
                        // Step C: Promote using concrete `baselineRev != unset`. Revalidate originating active scope,
                        // expectedScope, installation-authority gen, live membership, reconciliation state, install
                        // fingerprint, and trust epoch immediately inside the enqueue critical section (R35-P1-1 / R36-P1-2 / R37-P1-2)!
                        val beforePromoteEnqueueLocked: () -> Boolean = {
                            synchronized(hubStorageLock) {
                                val cur = state.value
                                val gov = cur.assistantGovernance
                                val hubGen = stepCommittedCtx.hubGen
                                val curActiveSession = cur.activeAssistantSession
                                val curActiveManager = SpatialAssistantGovernanceModel.normalizeManager(curActiveSession?.manager)
                                val activeScopeMatches = curActiveManager == stepCommittedCtx.manager &&
                                    curActiveSession?.key == stepCommittedCtx.activeSession?.key &&
                                    !isObsoleteDefaultManagerLocked(cur) &&
                                    gov.loaded &&
                                    gov.loadedManager == stepCommittedCtx.manager &&
                                    gov.loadedSessionKey == stepCommittedCtx.activeSession?.key &&
                                    matchesExpectedScopeLocked(cur, expectedScope)
                                val ownerStillValid = gov.extensionTrustOwnerChecked &&
                                    !gov.extensionTrustSnapshotIncomplete &&
                                    gov.extensionTrustSupported &&
                                    !gov.extensionTrustForbidden &&
                                    !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen) &&
                                    !isObsoleteExtensionTrustOwnerLocked(cur) &&
                                    (!defaultManagerDiscovery.hasObservedLocked(hubGen) || (
                                        defaultManagerDiscovery.observedManagerLocked(hubGen) == stepCommittedCtx.extensionTrustManagerId &&
                                            defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen) == stepCommittedCtx.startExtOwnerEpoch
                                        )) &&
                                    gov.extensionTrustManagerId == stepCommittedCtx.extensionTrustManagerId &&
                                    gov.extensionTrustOwnerEpoch == stepCommittedCtx.startExtOwnerEpoch &&
                                    extensionTrustSnapshotVersion == stepCommittedCtx.startExtSnapshotVersion
                                isCurrentMutationLocked(hubGen, stepCommittedCtx.seq) &&
                                    activeScopeMatches &&
                                    ownerStillValid &&
                                    !isLocallyUninstalledLocked(stepCommittedCtx.extensionTrustManagerId, validated.extension) &&
                                    !needsExtTrustReconcile &&
                                    currentExtensionsAuthorityGenLocked() == stepCommittedCtx.startExtAuthorityGen &&
                                    isExtensionCurrentlyInstalledLocked(cur, validated.extension, stepCommittedCtx.extensionTrustManagerId) &&
                                    matchesExpectedInstallFingerprintLocked(cur, validated.extension, stepCommittedCtx.extensionTrustManagerId, expectedFp)
                            }
                        }
                        try {
                            wire.replaceExtensionTrustAtomic(
                                manager = ctx.extensionTrustManagerId,
                                extensionId = validated.extension,
                                trust = validated.trust,
                                categories = validated.categories,
                                expectedRevision = baselineRev,
                                beforeEnqueueLocked = beforePromoteEnqueueLocked,
                            )
                        } catch (_: SpatialDispatchAbortedException) {
                            var finishCurrent = false
                            var reconcileBaseline = false
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == ctx.hubGen) {
                                    needsExtTrustReconcile = true
                                    extensionTrustSnapshotVersion++
                                    loadedManagerEpoch = -1L
                                    finishCurrent = isCurrentMutationLocked(stepCommittedCtx.hubGen, stepCommittedCtx.seq)
                                    reconcileBaseline = true
                                }
                            }
                            if (finishCurrent) {
                                finishError(stepCommittedCtx, SpatialAssistantGovernanceErrorKind.Conflict, null, defaultManagerScoped = true)
                            }
                            if (reconcileBaseline) {
                                refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
                            }
                            return@launchMutation
                        }
                    } else if (gate != null) {
                        wire.replaceExtensionTrustAtomic(
                            manager = ctx.extensionTrustManagerId,
                            extensionId = validated.extension,
                            trust = validated.trust,
                            categories = validated.categories,
                            expectedRevision = revisionToSend,
                            beforeEnqueueLocked = gate::beforeEnqueueLocked,
                        )
                    } else {
                        wire.replaceExtensionTrust(
                            manager = ctx.extensionTrustManagerId,
                            extensionId = validated.extension,
                            trust = validated.trust,
                            categories = validated.categories,
                            expectedRevision = revisionToSend,
                        )
                    }
                } catch (moved: SpatialExtensionTrustMovedException) {
                    val committedErrCtx = gate?.committedContext() ?: ctx
                    reconcileExtensionTrustConflict(committedErrCtx, moved, expectedExtensionId = validated.extension)
                    return@launchMutation
                } catch (ce: CancellationException) {
                    throw ce
                } catch (aborted: SpatialDispatchAbortedException) {
                    throw aborted
                } catch (e: Throwable) {
                    val committedErrCtx = gate?.committedContext() ?: ctx
                    val (errKind, errDetail) = SpatialAssistantGovernanceModel.classifyError(e)
                    if (errKind == SpatialAssistantGovernanceErrorKind.Offline ||
                        errKind == SpatialAssistantGovernanceErrorKind.Failed
                    ) {
                        handleAmbiguousExtensionTrustWriteFailure(committedErrCtx, validated.extension, errKind, errDetail)
                        return@launchMutation
                    }
                    throw e
                }
            }
            val committedCtx = gate?.committedContext() ?: ctx
            applyMutationAndFinish(
                committedCtx,
                SpatialAssistantGovernanceNoticeKind.ExtensionTrustSaved,
                defaultManagerScoped = true,
                mutatedExtensionId = validated.extension,
                returnedExtTrustItem = saved,
            ) { gov ->
                // P2-3: Restore supported=true / forbidden=false when an authoritative write succeeds after an early 404!
                gov.copy(
                    extensionTrusts = upsertExtensionTrustItem(gov.extensionTrusts, saved),
                    extensionTrustSupported = true,
                    extensionTrustForbidden = false,
                    extensionTrustError = null,
                )
            }
        }
    }

    /**
     * Switches only the trust level (`owner` <-> `third_party`) on an existing extension using its
     * latest authoritative categories and revision read atomically under [hubStorageLock] (P1-2).
     */
    fun setExtensionTrustLevel(
        extensionId: String,
        trust: String,
        expectedRevision: String? = null,
        expectedOwner: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER,
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedInstallFingerprint: SpatialExtensionInstallFingerprint? = null,
    ) {
        val cleanId = SpatialAssistantGovernanceModel.normalizePathSegmentId(extensionId) ?: run {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        val cleanTrust = trust.trim()
        if (cleanTrust != ExtensionTrust.OWNER && cleanTrust != ExtensionTrust.THIRD_PARTY) {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        val (snapshotItem, snapshotOwner, snapshotScope, resolvedFp) = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            val gov = st.assistantGovernance
            val activeSession = st.activeAssistantSession
            val activeManager = SpatialAssistantGovernanceModel.normalizeManager(activeSession?.manager)
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            if (!gov.loaded ||
                gov.loadedManager != activeManager ||
                gov.loadedSessionKey != activeSession?.key ||
                !matchesExpectedScopeLocked(st, expectedScope) ||
                isObsoleteDefaultManagerLocked(st) ||
                isObsoleteExtensionTrustOwnerLocked(st) ||
                !gov.extensionTrustOwnerChecked ||
                gov.extensionTrustSnapshotIncomplete ||
                (gov.extensionTrustError != null && gov.extensionTrusts.isEmpty()) ||
                (expectedOwner != SpatialAssistantGovernanceModel.UNSPECIFIED_TRUST_OWNER &&
                    gov.extensionTrustManagerId != expectedOwner)
            ) {
                emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                return
            }
            val existing = gov.extensionTrusts.firstOrNull { it.extension == cleanId }
            val liveRev = existing?.revision?.takeIf(String::isNotBlank)
            val isPromotingOwner = cleanTrust == ExtensionTrust.OWNER && existing?.owner != true
            val effectiveFp = if (isPromotingOwner) {
                expectedInstallFingerprint ?: resolveInstalledExtensionFingerprintLocked(st, cleanId, gov.extensionTrustManagerId)
            } else {
                expectedInstallFingerprint
            }
            val missingPromoteEvidence = isPromotingOwner && (
                needsExtTrustReconcile ||
                    !isExtensionCurrentlyInstalledLocked(st, cleanId, gov.extensionTrustManagerId) ||
                    (!demoMode && (effectiveFp == null || !matchesExpectedInstallFingerprintLocked(st, cleanId, gov.extensionTrustManagerId, effectiveFp)))
                )
            // P1-1 / R22-P1-2 / R36-P1-1 / R36-P2-3 / R38-P1-3: Require existing row and matching revision/fingerprint;
            // block locally uninstalled rows ONLY on Owner promotion so Owner->Third-party downgrade NEVER stalls on an old uninstall marker!
            if (existing == null ||
                (isPromotingOwner && isLocallyUninstalledLocked(gov.extensionTrustManagerId, cleanId)) ||
                (expectedRevision != null && liveRev != expectedRevision) ||
                (expectedInstallFingerprint != null && !matchesExpectedInstallFingerprintLocked(st, cleanId, gov.extensionTrustManagerId, expectedInstallFingerprint))
            ) {
                emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                return
            }
            // R22-P1-3 / R23-P1-4: Any Owner PUT or full PUT carrying retained categories requires an authoritative row revision!
            if (!demoMode && (cleanTrust == ExtensionTrust.OWNER || existing.categories.isNotEmpty()) && liveRev == null) {
                emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Unsupported)
                return
            }
            // R37-P1-1: Require affirmative installation evidence + fingerprint for Owner promotion (revocation stays independent!).
            if (missingPromoteEvidence) {
                emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                return
            }
            val item = existing.copy(revision = liveRev)
            Quad(
                item,
                gov.extensionTrustManagerId,
                SpatialGovernanceScopeToken(gov.loadedManager, gov.loadedPinnedManager, gov.loadedSessionKey),
                effectiveFp,
            )
        }
        saveExtensionTrust(
            extensionId = cleanId,
            trust = cleanTrust,
            categories = snapshotItem.categories,
            expectedRevision = snapshotItem.revision,
            expectedOwner = snapshotOwner,
            expectedHubGen = expectedHubGen,
            expectedScope = snapshotScope,
            expectedInstallFingerprint = resolvedFp,
        )
    }

    /** Loads read-only skill inspection (`GET /api/v1/assistant/capabilities/inspect?kind=skill&name=...`). */
    fun loadSkillDetail(
        skillName: String,
        file: String = SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY,
        expectedHubGen: Long? = null,
        expectedScope: SpatialGovernanceScopeToken? = null,
        expectedMachineId: String? = SpatialAssistantGovernanceModel.UNSPECIFIED_MACHINE_ID,
        expectedSkillDetailSeq: Long? = null,
    ) {
        // R26-P2-6: Preserve canonical skillName and whitespace-sensitive file paths (never trim valid filenames)!
        val cleanName = skillName.takeIf(String::isNotBlank)
        val cleanFile = file.ifEmpty { SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY }
        if (cleanName == null || !SpatialAssistantGovernanceModel.isValidSkillInspectFile(cleanFile)) {
            emitValidationError(expectedHubGen, SpatialAssistantGovernanceErrorKind.InvalidInput)
            return
        }
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            // R42-P2-18: Reject deferred post-refresh reinspection if the user closed the skill or selected another!
            if (expectedSkillDetailSeq != null && skillDetailSeq != expectedSkillDetailSeq) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            val scope = activeScopeLocked() ?: defaultScope
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantGovernanceModel.normalizeManager(activeSession?.manager)
            val gov = st.assistantGovernance
            val machineId = gov.skills?.machineId?.takeIf(String::isNotBlank)
            // P2-4 / R21-P1-4 / R44-P2-8: Fence skill inspection callbacks against stale scope AND reject
            // unidentified machine metadata! If a deferred post-refresh reinspection is rejected after a rapid scope
            // change, clear `skillInspectionLoading` when no detail job is running so returning to A never spins!
            if (!gov.loaded ||
                gov.loadedManager != manager ||
                gov.loadedSessionKey != activeSession?.key ||
                !matchesExpectedScopeLocked(st, expectedScope) ||
                isObsoleteDefaultManagerLocked(st) ||
                (!demoMode && machineId == null) ||
                (expectedMachineId != SpatialAssistantGovernanceModel.UNSPECIFIED_MACHINE_ID && machineId != expectedMachineId)
            ) {
                if (expectedSkillDetailSeq != null && skillDetailJob?.isActive != true && gov.skillInspectionLoading) {
                    state.update { cur ->
                        cur.copy(assistantGovernance = cur.assistantGovernance.copy(skillInspectionLoading = false))
                    }
                } else if (expectedSkillDetailSeq == null) {
                    emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                }
                return
            }
            val expectedSkillSource = SpatialAssistantGovernanceModel.normalizeSkillSource(
                gov.skills?.skills?.firstOrNull { it.name == cleanName }?.source,
            )
            val effectiveManager = manager ?: gov.loadedPinnedManager
            val wireClient = if (demoMode) null else resolveWireClientLocked(hubGen, null, null)
            skillDetailSeq++
            val seq = skillDetailSeq
            pendingSkillReInspect = null
            skillDetailJob?.cancel()
            state.update { cur ->
                val sameSkill = cur.assistantGovernance.selectedSkillName == cleanName &&
                    cur.assistantGovernance.selectedSkillSource == expectedSkillSource
                cur.copy(
                    assistantGovernance = cur.assistantGovernance.copy(
                        selectedSkillName = cleanName,
                        selectedSkillSource = expectedSkillSource,
                        selectedSkillFile = cleanFile,
                        skillInspection = if (sameSkill) cur.assistantGovernance.skillInspection else null,
                        skillInspectionLocallyTruncated = if (sameSkill) cur.assistantGovernance.skillInspectionLocallyTruncated else false,
                        skillInspectionLoading = true,
                        skillInspectionError = null,
                        skillInspectionErrorDetail = null,
                    ),
                )
            }
            RequestContext(
                hubGen = hubGen,
                seq = seq,
                scope = scope,
                demoMode = demoMode,
                manager = manager,
                effectiveManager = effectiveManager,
                activeSession = activeSession,
                managerApi = null,
                defaultApi = null,
                wireClient = wireClient,
                machineId = machineId,
                expectedSkillSource = expectedSkillSource,
                startPinnedManagerEpoch = if (manager == null) gov.loadedPinnedManagerEpoch else 0L,
            )
        }

        val job = ctx.scope.launch {
            if (ctx.demoMode) {
                val demoDetail = SpatialAssistantGovernanceModel.demoSkillInspection(
                    skillName = cleanName,
                    file = cleanFile,
                    copy = demoSkillCopyProvider(),
                )
                synchronized(hubStorageLock) {
                    if (!isCurrentSkillDetailLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        val prev = cur.assistantGovernance
                        if (!matchesSkillScopeLocked(cur, ctx.manager, ctx.effectiveManager, ctx.machineId, ctx.startPinnedManagerEpoch)) {
                            return@update cur.copy(assistantGovernance = prev.copy(skillInspectionLoading = false))
                        }
                        cur.copy(
                            assistantGovernance = prev.copy(
                                selectedSkillName = cleanName,
                                selectedSkillFile = cleanFile,
                                skillInspection = demoDetail,
                                skillInspectionLocallyTruncated = false,
                                skillInspectionLoading = false,
                                skillInspectionError = null,
                                skillInspectionErrorDetail = null,
                            ),
                        )
                    }
                }
                return@launch
            }

            val wire = ctx.wireClient ?: run {
                finishSkillDetailError(ctx, SpatialAssistantGovernanceErrorKind.Offline, null)
                return@launch
            }
            try {
                // R39-P2-7: Pre-verify the manager's live assistant computer BEFORE invoking unpinned `scope=shared`
                // inspection so if the assistant computer already changed from A -> B, we NEVER inspect B's skill
                // under A's cached catalog (even if it later flips back to A)! Capture causal fetch-start ordering so
                // an older concurrent refresh can NEVER overwrite a fresher computer verified here (R5-P2-3 / R33-P2-2).
                val (preSkillsStartSnap, preSkillsFetchSeq) = synchronized(hubStorageLock) {
                    (skillsSnapshotVersions[ctx.effectiveManager] ?: 0L) to nextSkillsFetchStartSeqLocked()
                }
                val preSkillsRes = fetchSection { wire.skills(ctx.effectiveManager) }
                when (preSkillsRes) {
                    is SectionResult.Refused -> {
                        commitSkillVerifyRefusedLocked(
                            ctx = ctx,
                            cleanName = cleanName,
                            cleanFile = cleanFile,
                            verifySkillsStartSnap = preSkillsStartSnap,
                            verifySkillsFetchSeq = preSkillsFetchSeq,
                            reason = preSkillsRes.reason,
                        )
                        return@launch
                    }
                    SectionResult.Forbidden, SectionResult.Unsupported -> {
                        commitSkillVerifyRestrictedLocked(
                            ctx = ctx,
                            cleanName = cleanName,
                            cleanFile = cleanFile,
                            verifySkillsStartSnap = preSkillsStartSnap,
                            verifySkillsFetchSeq = preSkillsFetchSeq,
                            isForbidden = preSkillsRes is SectionResult.Forbidden,
                        )
                        return@launch
                    }
                    is SectionResult.Failed -> {
                        val (kind, detail) = SpatialAssistantGovernanceModel.classifyError(preSkillsRes.error)
                        finishSkillDetailError(ctx, kind, detail, directInspectDenial = false)
                        return@launch
                    }
                    is SectionResult.Loaded -> {
                        val preSkills = preSkillsRes.value
                        val preMachineId = preSkills.machineId.takeIf(String::isNotBlank)
                        val preSkill = preSkills.skills.firstOrNull { it.name == cleanName }
                        val preSource = SpatialAssistantGovernanceModel.normalizeSkillSource(preSkill?.source)
                        val preDiverged = ctx.machineId == null ||
                            preMachineId == null ||
                            preMachineId != ctx.machineId ||
                            preSkill == null ||
                            (ctx.expectedSkillSource != null && preSource != null && preSource != ctx.expectedSkillSource)
                        if (preDiverged) {
                            synchronized(hubStorageLock) {
                                if (isCurrentSkillDetailLocked(ctx.hubGen, ctx.seq)) {
                                    val snapAdvanced = (skillsSnapshotVersions[ctx.effectiveManager] ?: 0L) != preSkillsStartSnap
                                    val newerCommitted = (skillsCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > preSkillsFetchSeq
                                    if (snapAdvanced && newerCommitted) {
                                        state.update { cur ->
                                            val prev = cur.assistantGovernance
                                            val sameTarget = prev.selectedSkillName == cleanName && prev.selectedSkillFile == cleanFile
                                            cur.copy(
                                                assistantGovernance = prev.copy(
                                                    skillInspectionLoading = false,
                                                    skillInspectionError = if (sameTarget) SpatialAssistantGovernanceErrorKind.Conflict else prev.skillInspectionError,
                                                    skillInspectionErrorDetail = if (sameTarget) null else prev.skillInspectionErrorDetail,
                                                ),
                                            )
                                        }
                                        return@synchronized
                                    }
                                    var matchedCached = false
                                    state.update { cur ->
                                        val prev = cur.assistantGovernance
                                        val cachedOk = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                                        val activeOk = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                                        if (!cachedOk && !activeOk) {
                                            cur.copy(assistantGovernance = prev.copy(skillInspectionLoading = false))
                                        } else {
                                            matchedCached = true
                                            cur.copy(
                                                assistantGovernance = prev.copy(
                                                    skills = preSkills,
                                                    skillsUnavailableReason = null,
                                                    skillsError = null,
                                                    selectedSkillName = null,
                                                    selectedSkillSource = null,
                                                    selectedSkillFile = SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY,
                                                    skillInspection = null,
                                                    skillInspectionLocallyTruncated = false,
                                                    skillInspectionLoading = false,
                                                    skillInspectionError = null,
                                                    skillInspectionErrorDetail = null,
                                                ),
                                            )
                                        }
                                    }
                                    if (matchedCached) {
                                        bumpSkillsSnapshotVersionLocked(ctx.effectiveManager)
                                        recordSkillsCommittedSeqLocked(ctx.effectiveManager, preSkillsFetchSeq)
                                        bumpSkillsVerifyEpochLocked(ctx.effectiveManager, ctx.seq)
                                    }
                                }
                            }
                            return@launch
                        } else {
                            // R40-P2-9: Advance causal skills ordering on a successful matching preflight so an older
                            // concurrent background refresh (started earlier against stale computer B) can NEVER
                            // replace the freshly verified computer A catalog or cancel this inspection!
                            var abortedByNewerRefresh = false
                            synchronized(hubStorageLock) {
                                if (!isCurrentSkillDetailLocked(ctx.hubGen, ctx.seq)) return@synchronized
                                val snapAdvanced = (skillsSnapshotVersions[ctx.effectiveManager] ?: 0L) != preSkillsStartSnap
                                val newerCommitted = (skillsCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > preSkillsFetchSeq
                                if (snapAdvanced && newerCommitted) {
                                    val cur = state.value
                                    val prev = cur.assistantGovernance
                                    val newerMachineId = prev.skills?.machineId?.takeIf(String::isNotBlank)
                                    val newerSkill = prev.skills?.skills?.firstOrNull { it.name == cleanName }
                                    val newerSource = SpatialAssistantGovernanceModel.normalizeSkillSource(newerSkill?.source)
                                    val newerStillMatches = matchesSkillScopeLocked(
                                        cur,
                                        ctx.manager,
                                        ctx.effectiveManager,
                                        ctx.machineId,
                                        ctx.startPinnedManagerEpoch,
                                    ) && newerMachineId == ctx.machineId &&
                                        newerSkill != null &&
                                        (ctx.expectedSkillSource == null || newerSource == null || newerSource == ctx.expectedSkillSource)
                                    if (!newerStillMatches) {
                                        abortedByNewerRefresh = true
                                        state.update { s ->
                                            val p = s.assistantGovernance
                                            val sameTarget = p.selectedSkillName == cleanName && p.selectedSkillFile == cleanFile
                                            s.copy(
                                                assistantGovernance = p.copy(
                                                    skillInspectionLoading = false,
                                                    skillInspectionError = if (sameTarget) SpatialAssistantGovernanceErrorKind.Conflict else p.skillInspectionError,
                                                    skillInspectionErrorDetail = if (sameTarget) null else p.skillInspectionErrorDetail,
                                                ),
                                            )
                                        }
                                    }
                                } else {
                                    val cur = state.value
                                    val scopeOk = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch) ||
                                        matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                                    if (scopeOk) {
                                        bumpSkillsSnapshotVersionLocked(ctx.effectiveManager)
                                        recordSkillsCommittedSeqLocked(ctx.effectiveManager, preSkillsFetchSeq)
                                        bumpSkillsVerifyEpochLocked(ctx.effectiveManager, ctx.seq)
                                    }
                                }
                            }
                            if (abortedByNewerRefresh) return@launch
                        }
                    }
                }
                val raw = wire.inspectSkill(
                    manager = ctx.effectiveManager,
                    machineId = ctx.machineId,
                    skillName = cleanName,
                    file = cleanFile,
                )
                // P2-7 / R27-P2-6 / R41-P2-10: Verify response skill identity strictly matches exact untrimmed
                // canonical skill name AND on ready responses strictly matches the requested file!
                if (raw.name != cleanName || (raw.status == "ready" && raw.activeFile != cleanFile)) {
                    throw HubFailure(HubError.Protocol, "skill inspection identity mismatch", retryable = false)
                }
                // P2-5 / R20-P1-3 / R32-P2-3: Server overrides machine_id with current assistant profile machine for scope=shared.
                // Capture causal skills snapshot version & fetch-start seq right before verification so an older verification
                // returning 403/Unsupported/Refused NEVER erases a newer accessible skills catalog!
                val (verifySkillsStartSnap, verifySkillsFetchSeq) = synchronized(hubStorageLock) {
                    (skillsSnapshotVersions[ctx.effectiveManager] ?: 0L) to nextSkillsFetchStartSeqLocked()
                }
                val skillsResult = fetchSection { wire.skills(ctx.effectiveManager) }
                when (skillsResult) {
                    is SectionResult.Refused -> {
                        commitSkillVerifyRefusedLocked(
                            ctx = ctx,
                            cleanName = cleanName,
                            cleanFile = cleanFile,
                            verifySkillsStartSnap = verifySkillsStartSnap,
                            verifySkillsFetchSeq = verifySkillsFetchSeq,
                            reason = skillsResult.reason,
                        )
                        return@launch
                    }
                    SectionResult.Forbidden, SectionResult.Unsupported -> {
                        commitSkillVerifyRestrictedLocked(
                            ctx = ctx,
                            cleanName = cleanName,
                            cleanFile = cleanFile,
                            verifySkillsStartSnap = verifySkillsStartSnap,
                            verifySkillsFetchSeq = verifySkillsFetchSeq,
                            isForbidden = skillsResult is SectionResult.Forbidden,
                        )
                        return@launch
                    }
                    is SectionResult.Failed -> {
                        val (kind, detail) = SpatialAssistantGovernanceModel.classifyError(skillsResult.error)
                        finishSkillDetailError(ctx, kind, detail, directInspectDenial = false)
                        return@launch
                    }
                    is SectionResult.Loaded -> Unit
                }
                val verifiedSkills = skillsResult.value
                val (safeContent, locallyTruncated) =
                    SpatialAssistantGovernanceModel.sanitizeMultilineContentTracked(raw.content)
                // R25-P2-7 / R26-P2-6: Preserve canonical skill name AND validated activeFile path verbatim (never
                // truncate at 180 chars!) so insp.name == skill.name and fileEntry.path == insp.activeFile always match.
                val canonicalName = raw.name.takeIf(String::isNotBlank) ?: cleanName
                val canonicalActiveFile = raw.activeFile
                    .takeIf(SpatialAssistantGovernanceModel::isValidSkillInspectFile)
                    ?: cleanFile
                val sanitized = raw.copy(
                    name = canonicalName,
                    statusText = SpatialAssistantGovernanceModel.sanitizeDetail(raw.statusText),
                    activeFile = canonicalActiveFile,
                    content = safeContent,
                    files = raw.files.filter { SpatialAssistantGovernanceModel.isValidSkillInspectFile(it.path) },
                )
                synchronized(hubStorageLock) {
                    if (!isCurrentSkillDetailLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    val snapAdvanced = (skillsSnapshotVersions[ctx.effectiveManager] ?: 0L) != verifySkillsStartSnap
                    val newerCommitted = (skillsCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > verifySkillsFetchSeq
                    if (snapAdvanced && newerCommitted) {
                        // R37-P2-12: When a same-scope catalog refresh committed while our inspection verification GET
                        // was pending, revalidate the successful inspection against the newer committed catalog instead
                        // of silently discarding it; expose a retryable Conflict error if the newer catalog diverges!
                        state.update { cur ->
                            val prev = cur.assistantGovernance
                            val cachedOk = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                            val activeOk = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                            val sameTarget = prev.selectedSkillName == cleanName && prev.selectedSkillFile == cleanFile
                            if ((!cachedOk && !activeOk) || !sameTarget) {
                                return@update cur.copy(assistantGovernance = prev.copy(skillInspectionLoading = false))
                            }
                            val newerCatalog = prev.skills
                            val newerMachineId = newerCatalog?.machineId?.takeIf(String::isNotBlank)
                            val verifiedMachineId = verifiedSkills.machineId.takeIf(String::isNotBlank)
                            val newerSkill = newerCatalog?.skills?.firstOrNull { it.name == cleanName }
                            val verifiedSkill = verifiedSkills.skills.firstOrNull { it.name == cleanName }
                            val newerSource = SpatialAssistantGovernanceModel.normalizeSkillSource(newerSkill?.source)
                            val verifiedSource = SpatialAssistantGovernanceModel.normalizeSkillSource(verifiedSkill?.source)
                            val inspectedSource = SpatialAssistantGovernanceModel.normalizeSkillSource(sanitized.source)
                            val payloadMachineId = sanitized.machineId?.takeIf(String::isNotBlank)
                            val matchesNewerCatalog = newerMachineId == ctx.machineId &&
                                verifiedMachineId == ctx.machineId &&
                                (payloadMachineId == null || payloadMachineId == ctx.machineId) &&
                                newerSkill != null &&
                                verifiedSkill != null &&
                                newerSource != null &&
                                newerSource == verifiedSource &&
                                (inspectedSource == null || inspectedSource == newerSource) &&
                                (ctx.expectedSkillSource == null || newerSource == ctx.expectedSkillSource)
                            if (matchesNewerCatalog) {
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        selectedSkillName = cleanName,
                                        selectedSkillSource = newerSource,
                                        selectedSkillFile = canonicalActiveFile,
                                        skillInspection = sanitized,
                                        skillInspectionLocallyTruncated = locallyTruncated,
                                        skillInspectionLoading = false,
                                        skillInspectionError = null,
                                        skillInspectionErrorDetail = null,
                                    ),
                                )
                            } else {
                                cur.copy(
                                    assistantGovernance = prev.copy(
                                        skillInspectionLoading = false,
                                        skillInspectionError = SpatialAssistantGovernanceErrorKind.Conflict,
                                        skillInspectionErrorDetail = null,
                                    ),
                                )
                            }
                        }
                        return@synchronized
                    }
                    var matched = false
                    state.update { cur ->
                        val prev = cur.assistantGovernance
                        val cachedOk = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                        val activeOk = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                        if (!cachedOk && !activeOk) {
                            return@update cur.copy(assistantGovernance = prev.copy(skillInspectionLoading = false))
                        }
                        val verifiedMachineId = verifiedSkills.machineId.takeIf(String::isNotBlank)
                        val cachedMachineId = prev.skills?.machineId?.takeIf(String::isNotBlank)
                        val verifiedSkill = verifiedSkills.skills.firstOrNull { it.name == cleanName }
                        // P2-1 / R21-P1-4 / R22-P2-5: Require non-blank matching machineId (never compare null == null!) and
                        // reject optional payload machineId mismatch; evict cached inspection even offscreen on machine/skill replacement!
                        val verifiedSource = SpatialAssistantGovernanceModel.normalizeSkillSource(verifiedSkill?.source)
                        val inspectedSource = SpatialAssistantGovernanceModel.normalizeSkillSource(sanitized.source)
                        val machineBindingMismatch = verifiedMachineId == null ||
                            cachedMachineId == null ||
                            verifiedMachineId != ctx.machineId ||
                            cachedMachineId != ctx.machineId ||
                            (sanitized.machineId != null && sanitized.machineId != ctx.machineId)
                        val skillMissingOrReplaced = verifiedSkill == null ||
                            (ctx.expectedSkillSource != null && verifiedSource != null && verifiedSource != ctx.expectedSkillSource) ||
                            (inspectedSource != null && verifiedSource != null && verifiedSource != inspectedSource)
                        if (machineBindingMismatch || skillMissingOrReplaced) {
                            matched = true
                            return@update cur.copy(
                                assistantGovernance = prev.copy(
                                    skills = verifiedSkills,
                                    skillsUnavailableReason = null,
                                    skillsError = null,
                                    selectedSkillName = null,
                                    selectedSkillSource = null,
                                    selectedSkillFile = SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY,
                                    skillInspection = null,
                                    skillInspectionLocallyTruncated = false,
                                    skillInspectionLoading = false,
                                    skillInspectionError = null,
                                    skillInspectionErrorDetail = null,
                                ),
                            )
                        }
                        if (!activeOk) {
                            return@update cur.copy(assistantGovernance = prev.copy(skillInspectionLoading = false))
                        }
                        matched = true
                        cur.copy(
                            assistantGovernance = prev.copy(
                                skills = verifiedSkills,
                                selectedSkillName = cleanName,
                                selectedSkillSource = verifiedSource ?: inspectedSource ?: ctx.expectedSkillSource,
                                selectedSkillFile = sanitized.activeFile,
                                skillInspection = sanitized,
                                skillInspectionLocallyTruncated = locallyTruncated,
                                skillInspectionLoading = false,
                                skillInspectionError = null,
                                skillInspectionErrorDetail = null,
                            ),
                        )
                    }
                    if (matched) {
                        bumpSkillsSnapshotVersionLocked(ctx.effectiveManager)
                        recordSkillsCommittedSeqLocked(ctx.effectiveManager, verifySkillsFetchSeq)
                        bumpSkillsVerifyEpochLocked(ctx.effectiveManager, ctx.seq)
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (kind, detail) = SpatialAssistantGovernanceModel.classifyError(e)
                // R22-P2-5: Direct inspection denial (403/Unsupported/Refused) evicts retained previous-file content even offscreen!
                val isDirectDenial = kind == SpatialAssistantGovernanceErrorKind.Forbidden ||
                    kind == SpatialAssistantGovernanceErrorKind.Unsupported ||
                    kind == SpatialAssistantGovernanceErrorKind.Refused
                finishSkillDetailError(ctx, kind, detail, directInspectDenial = isDirectDenial)
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentSkillDetailLocked(ctx.hubGen, ctx.seq)) {
                skillDetailJob = job
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (skillDetailJob === job) {
                    skillDetailJob = null
                    if (isCurrentSkillDetailLocked(ctx.hubGen, ctx.seq) && state.value.assistantGovernance.skillInspectionLoading) {
                        state.update { cur ->
                            cur.copy(assistantGovernance = cur.assistantGovernance.copy(skillInspectionLoading = false))
                        }
                    }
                }
            }
        }
    }

    private fun launchMutation(
        expectedHubGen: Long?,
        defaultManagerScoped: Boolean = false,
        sessionScoped: Boolean = false,
        directDenialSection: DirectDenialSection? = null,
        atomicWireDispatch: Boolean = false,
        precondition: (SpatialUiState, String?, Session?) -> SpatialAssistantGovernanceErrorKind?,
        preDispatchCheckLocked: ((SpatialUiState, RequestContext) -> Boolean)? = null,
        block: suspend (RequestContext) -> Unit,
    ) {
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            if (st.assistantGovernance.busy || st.assistantGovernance.outboundPolling) return
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantGovernanceModel.normalizeManager(activeSession?.manager)
            val effectiveManager = manager ?: st.assistantGovernance.loadedPinnedManager
            if (isObsoleteDefaultManagerLocked(st)) {
                emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                return
            }
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            // R21-P1-8 / R36-P2-7: Reject conversation-scoped writes when the session's machine belongs to a different manager!
            if (sessionScoped && !demoMode) {
                val activeMid = activeSession?.machineId?.takeIf(String::isNotBlank)
                val isDefaultMgr = isEffectiveManagerDefaultLocked(hubGen, manager, effectiveManager)
                if (activeMid != null && !isSessionMachineAllowedForManager(st, activeMid, effectiveManager, isDefaultMgr)) {
                    emitValidationErrorLocked(SpatialAssistantGovernanceErrorKind.Conflict)
                    return
                }
            }
            val preErr = precondition(st, manager, activeSession)
            if (preErr != null) {
                emitValidationErrorLocked(preErr)
                return
            }
            val scope = activeScopeLocked() ?: defaultScope
            val managerApi = if (demoMode) null else resolveApiLocked(hubGen, effectiveManager)
            val defaultApi = if (demoMode) null else resolveApiLocked(hubGen, null)
            val wireClient = if (demoMode) null else resolveWireClientLocked(hubGen, managerApi, defaultApi)
            mutationSeq++
            val seq = mutationSeq
            mutationJob?.cancel()
            if (defaultManagerScoped) {
                cancelOwnerConfirmationLocked()
            }
            state.update { cur ->
                cur.copy(
                    assistantGovernance = cur.assistantGovernance.copy(
                        busy = true,
                        pendingOwnerConfirmation = if (defaultManagerScoped) null else cur.assistantGovernance.pendingOwnerConfirmation,
                        ownerConfirmationLoading = if (defaultManagerScoped) false else cur.assistantGovernance.ownerConfirmationLoading,
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
            RequestContext(
                hubGen = hubGen,
                seq = seq,
                scope = scope,
                demoMode = demoMode,
                manager = manager,
                effectiveManager = effectiveManager,
                activeSession = activeSession,
                managerApi = managerApi,
                defaultApi = defaultApi,
                wireClient = wireClient,
                extensionTrustManagerId = st.assistantGovernance.extensionTrustManagerId,
                startPinnedManagerEpoch = if (manager == null) st.assistantGovernance.loadedPinnedManagerEpoch else 0L,
                startExtOwnerEpoch = st.assistantGovernance.extensionTrustOwnerEpoch,
                startExtAuthorityGen = currentExtensionsAuthorityGenLocked(),
                startExtOpEventSeq = extensionOpEventSeq,
                startParityExtensionsSyncSeq = parityExtensionsSyncSeq,
                startParityExtensionsCommitSeq = parityExtensionsCommitSeq,
                startExtSnapshotVersion = extensionTrustSnapshotVersion,
                startExtAuthoritativeVersion = extensionTrustAuthoritativeVersion,
                startAlwaysSnapshotVersion = activeSession?.key?.let { alwaysSnapshotVersions[effectiveManager to it] ?: 0L } ?: 0L,
                startStandingSnapshotVersion = standingSnapshotVersions[effectiveManager] ?: 0L,
                startTaskTrustSnapshotVersion = taskTrustSnapshotVersions[effectiveManager] ?: 0L,
                startConvCatSnapshotVersion = activeSession?.key?.let { convCategorySnapshotVersions[effectiveManager to it] ?: 0L } ?: 0L,
                startGovState = st.assistantGovernance,
            )
        }

        val job = ctx.scope.launch {
            // R21-P1-8 / R22-P1-1 / R22-P1-2 / R23-P1-6 / R24-P1-5 / R30-P1-6 / R31-P1-5 / R32-P1-1:
            // Combine final scope/precondition validation, sequence reservation, and (when atomicWireDispatch=true on
            // live OkHttp) non-suspending call.enqueue INSIDE ONE SINGLE atomic critical section with ZERO gap!
            val validateAndReserve: () -> RequestContext? = {
                validateAndReserveMutationLocked(
                    ctx = ctx,
                    defaultManagerScoped = defaultManagerScoped,
                    sessionScoped = sessionScoped,
                    directDenialSection = directDenialSection,
                    precondition = precondition,
                    preDispatchCheckLocked = preDispatchCheckLocked,
                )
            }
            val dispatchGate = if (!ctx.demoMode && atomicWireDispatch) {
                AtomicDispatchGate(hubStorageLock, ctx, validateAndReserve)
            } else {
                null
            }
            val dispatchedCtx = when {
                ctx.demoMode -> ctx
                dispatchGate != null -> ctx.copy(dispatchGate = dispatchGate)
                else -> synchronized(hubStorageLock) { validateAndReserve() } ?: return@launch
            }
            try {
                block(dispatchedCtx)
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: SpatialDispatchAbortedException) {
                return@launch
            } catch (e: Throwable) {
                val committed = dispatchGate?.committedContext() ?: dispatchedCtx
                val (kind, detail) = SpatialAssistantGovernanceModel.classifyError(e)
                finishError(
                    ctx = committed,
                    kind = kind,
                    detail = detail,
                    defaultManagerScoped = defaultManagerScoped,
                    sessionScoped = sessionScoped,
                    directDenialSection = directDenialSection,
                    directDenialDispatchSeq = committed.dispatchSeq,
                )
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentMutationLocked(ctx.hubGen, ctx.seq)) {
                mutationJob = job
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (mutationJob === job) {
                    mutationJob = null
                    if (isCurrentMutationLocked(ctx.hubGen, ctx.seq) && state.value.assistantGovernance.busy) {
                        state.update { cur ->
                            cur.copy(assistantGovernance = cur.assistantGovernance.copy(busy = false))
                        }
                    }
                }
            }
        }
    }

    /**
     * R32-P1-1: Validates originating scope, complete precondition, and ownership under [hubStorageLock] and reserves
     * the causal dispatch sequence + snapshot versions in the same critical section.
     */
    private fun validateAndReserveMutationLocked(
        ctx: RequestContext,
        defaultManagerScoped: Boolean,
        sessionScoped: Boolean,
        directDenialSection: DirectDenialSection?,
        precondition: (SpatialUiState, String?, Session?) -> SpatialAssistantGovernanceErrorKind?,
        preDispatchCheckLocked: ((SpatialUiState, RequestContext) -> Boolean)?,
    ): RequestContext? {
        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return null
        val cur = state.value
        val gov = cur.assistantGovernance
        val curActiveSession = cur.activeAssistantSession
        val curActiveManager = SpatialAssistantGovernanceModel.normalizeManager(curActiveSession?.manager)
        val preErr: SpatialAssistantGovernanceErrorKind? = when {
            defaultManagerScoped -> {
                val hubGen = ctx.hubGen
                val activeScopeMatches = curActiveManager == ctx.manager &&
                    curActiveSession?.key == ctx.activeSession?.key &&
                    !isObsoleteDefaultManagerLocked(cur)
                val ownerStillValid = gov.loaded &&
                    gov.extensionTrustOwnerChecked &&
                    !gov.extensionTrustSnapshotIncomplete &&
                    gov.extensionTrustSupported &&
                    !gov.extensionTrustForbidden &&
                    !isObsoleteExtensionTrustOwnerLocked(cur) &&
                    !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen) &&
                    (!defaultManagerDiscovery.hasObservedLocked(hubGen) || (
                        defaultManagerDiscovery.observedManagerLocked(hubGen) == ctx.extensionTrustManagerId &&
                            defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen) == ctx.startExtOwnerEpoch
                        )) &&
                    gov.extensionTrustManagerId == ctx.extensionTrustManagerId &&
                    gov.extensionTrustOwnerEpoch == ctx.startExtOwnerEpoch &&
                    currentExtensionsAuthorityGenLocked() == ctx.startExtAuthorityGen &&
                    extensionTrustSnapshotVersion == ctx.startExtSnapshotVersion
                if (activeScopeMatches && ownerStillValid) {
                    precondition(cur, curActiveManager, curActiveSession)
                        ?: if (preDispatchCheckLocked?.invoke(cur, ctx) == false) {
                            SpatialAssistantGovernanceErrorKind.Conflict
                        } else {
                            null
                        }
                } else {
                    SpatialAssistantGovernanceErrorKind.Conflict
                }
            }
            sessionScoped -> {
                val isDefaultNow = isEffectiveManagerDefaultLocked(ctx.hubGen, ctx.manager, ctx.effectiveManager)
                val activeMid = ctx.activeSession?.machineId?.takeIf(String::isNotBlank)
                val machineAllowed = activeMid == null ||
                    isSessionMachineAllowedForManager(cur, activeMid, ctx.effectiveManager, isDefaultNow)
                val scopeStillMatches = matchesSessionAndActiveLocked(
                    cur,
                    ctx.manager,
                    ctx.effectiveManager,
                    ctx.activeSession?.key,
                    ctx.startPinnedManagerEpoch,
                )
                if (machineAllowed && scopeStillMatches) {
                    precondition(cur, ctx.manager, curActiveSession)
                        ?: if (preDispatchCheckLocked?.invoke(cur, ctx) == false) {
                            SpatialAssistantGovernanceErrorKind.Conflict
                        } else {
                            null
                        }
                } else {
                    SpatialAssistantGovernanceErrorKind.Conflict
                }
            }
            else -> {
                val ownershipValid = !isObsoleteDefaultManagerLocked(cur) &&
                    matchesManagerAndActiveLocked(
                        cur,
                        ctx.manager,
                        ctx.effectiveManager,
                        ctx.startPinnedManagerEpoch,
                    )
                if (ownershipValid) {
                    precondition(cur, ctx.manager, curActiveSession)
                        ?: if (preDispatchCheckLocked?.invoke(cur, ctx) == false) {
                            SpatialAssistantGovernanceErrorKind.Conflict
                        } else {
                            null
                        }
                } else {
                    SpatialAssistantGovernanceErrorKind.Conflict
                }
            }
        }
        if (preErr != null) {
            val stillViewingSameScope = curActiveManager == ctx.manager &&
                curActiveSession?.key == ctx.activeSession?.key
            state.update { s ->
                s.copy(
                    assistantGovernance = s.assistantGovernance.copy(
                        busy = false,
                        feedbackKind = if (stillViewingSameScope) null else s.assistantGovernance.feedbackKind,
                        feedbackErrorKind = if (stillViewingSameScope) preErr else s.assistantGovernance.feedbackErrorKind,
                        feedbackDetail = if (stillViewingSameScope) null else s.assistantGovernance.feedbackDetail,
                        feedbackNonce = if (stillViewingSameScope) s.assistantGovernance.feedbackNonce + 1L else s.assistantGovernance.feedbackNonce,
                    ),
                )
            }
            return null
        }
        val sectionDispatchSeq = when (directDenialSection) {
            DirectDenialSection.AlwaysGrants -> nextAlwaysFetchStartSeqLocked()
            DirectDenialSection.Standing -> nextStandingFetchStartSeqLocked()
            DirectDenialSection.TaskTrust -> nextTaskTrustFetchStartSeqLocked()
            DirectDenialSection.Outbound -> nextOutboundFetchStartSeqLocked()
            DirectDenialSection.ConversationCategories -> nextConvCatFetchStartSeqLocked()
            DirectDenialSection.ExtensionTrust -> nextExtTrustFetchStartSeqLocked()
            null -> 0L
        }
        return ctx.copy(
            startExtAuthoritativeVersion = extensionTrustAuthoritativeVersion,
            startAlwaysSnapshotVersion = ctx.activeSession?.key?.let {
                alwaysSnapshotVersions[ctx.effectiveManager to it] ?: 0L
            } ?: 0L,
            startStandingSnapshotVersion = standingSnapshotVersions[ctx.effectiveManager] ?: 0L,
            startTaskTrustSnapshotVersion = taskTrustSnapshotVersions[ctx.effectiveManager] ?: 0L,
            startOutboundSnapshotVersion = outboundSnapshotVersions[ctx.effectiveManager] ?: 0L,
            startConvCatSnapshotVersion = ctx.activeSession?.key?.let {
                convCategorySnapshotVersions[ctx.effectiveManager to it] ?: 0L
            } ?: 0L,
            dispatchSeq = sectionDispatchSeq,
        )
    }

    private fun applyMutationAndFinish(
        ctx: RequestContext,
        notice: SpatialAssistantGovernanceNoticeKind,
        defaultManagerScoped: Boolean = false,
        sessionScoped: Boolean = false,
        standingMutated: Boolean = false,
        reconciled: Boolean = true,
        mutatedExtensionId: String? = null,
        returnedExtTrustItem: SpatialExtensionTrustItem? = null,
        revokedAlwaysGrant: AlwaysGrant? = null,
        revokedStanding: StandingAuthorization? = null,
        returnedStandingRevision: Long? = null,
        standingRevisionJumped: Boolean = false,
        revokedTaskTrust: TaskTrustKind? = null,
        restartWarningScope: RestartWarningScope? = null,
        resolvedAlwaysReset: Pair<RestartWarningScope, String>? = null,
        transform: (SpatialAssistantGovernanceState) -> SpatialAssistantGovernanceState,
    ) {
        var shouldFollowUpRefresh = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            val prevMgrEpoch = managerWriteEpochs[ctx.effectiveManager] ?: 0L
            val prevSessEpoch = if (sessionScoped) {
                ctx.activeSession?.key?.let { sessionWriteEpochs[ctx.effectiveManager to it] ?: 0L } ?: 0L
            } else {
                0L
            }
            var nextMgrEpoch = prevMgrEpoch
            var nextSessEpoch = prevSessEpoch
            val isBaselineUnset = defaultManagerScoped &&
                returnedExtTrustItem != null &&
                SpatialAssistantGovernanceModel.isUnsetExtensionTrustRow(
                    returnedExtTrustItem,
                    state.value.assistantGovernance.extensionTrustDefaultRevision
                        ?: ctx.startGovState?.extensionTrustDefaultRevision,
                )
            val alwaysGrantSuperseded = revokedAlwaysGrant != null && ctx.activeSession?.key?.let { key ->
                (alwaysSnapshotVersions[ctx.effectiveManager to key] ?: 0L) != ctx.startAlwaysSnapshotVersion
            } == true
            val standingSuperseded = revokedStanding != null &&
                (standingSnapshotVersions[ctx.effectiveManager] ?: 0L) != ctx.startStandingSnapshotVersion
            val taskTrustSuperseded = revokedTaskTrust != null &&
                (taskTrustSnapshotVersions[ctx.effectiveManager] ?: 0L) != ctx.startTaskTrustSnapshotVersion
            if (resolvedAlwaysReset != null) {
                val (resScope, resHash) = resolvedAlwaysReset
                val pendingMap = unverifiedAlwaysResetsByScope[resScope]
                if (pendingMap != null) {
                    pendingMap.remove(resHash)
                    if (pendingMap.isEmpty()) {
                        unverifiedAlwaysResetsByScope.remove(resScope)
                    }
                }
            }
            if (defaultManagerScoped) {
                // R17 P1-1: ALWAYS bump owner & per-extension write epochs (including baseline `"unset"` removal)
                // so any older suspended GET cannot resurrect an evicted row or clear reconciliation markers!
                bumpExtensionTrustEpochLocked(ctx.extensionTrustManagerId, mutatedExtensionId)
            } else {
                nextMgrEpoch = bumpManagerEpochLocked(ctx.effectiveManager)
                if (standingMutated) {
                    bumpStandingSnapshotVersionLocked(ctx.effectiveManager)
                    recordStandingCommittedSeqLocked(ctx.effectiveManager, nextStandingFetchStartSeqLocked())
                    // R33-P2-1: Advance committed standing revision watermark from authoritative DELETE response
                    // (or startRev + 1 floor) so a subsequent stale pre-delete GET never restores the deleted row
                    // or clears its rotated-epoch unverified marker!
                    val postDeleteRev = if (!ctx.demoMode) {
                        listOfNotNull(
                            returnedStandingRevision,
                            ctx.startGovState?.standingList?.revision?.let { it + 1L },
                        ).maxOrNull()
                    } else {
                        null
                    }
                    if (postDeleteRev != null) {
                        recordStandingCommittedRevisionLocked(ctx.effectiveManager, postDeleteRev)
                    }
                }
                if (notice == SpatialAssistantGovernanceNoticeKind.TaskTrustRevoked) {
                    bumpTaskTrustSnapshotVersionLocked(ctx.effectiveManager)
                    recordTaskTrustCommittedSeqLocked(ctx.effectiveManager, nextTaskTrustFetchStartSeqLocked())
                }
                if (sessionScoped) {
                    nextSessEpoch = bumpSessionEpochLocked(ctx.effectiveManager, ctx.activeSession?.key)
                    if (notice == SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevoked ||
                        notice == SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevokedRestartRequired
                    ) {
                        ctx.activeSession?.key?.let {
                            bumpAlwaysSnapshotVersionLocked(ctx.effectiveManager, it)
                            recordAlwaysCommittedSeqLocked(ctx.effectiveManager, it, nextAlwaysFetchStartSeqLocked())
                        }
                    }
                }
            }
            val snapshotAdvanced = defaultManagerScoped && extensionTrustSnapshotVersion != ctx.startExtSnapshotVersion
            state.update { cur ->
                val prev = cur.assistantGovernance
                // P1-1 / P1-2 / P2-3 / P2-4: Verify originating pinned/owner epoch + active scope before committing!
                val scopeMatches = when {
                    defaultManagerScoped -> prev.extensionTrustManagerId == ctx.extensionTrustManagerId &&
                        prev.extensionTrustOwnerEpoch == ctx.startExtOwnerEpoch &&
                        !isObsoleteExtensionTrustOwnerLocked(cur)
                    sessionScoped -> matchesSessionAndActiveLocked(
                        cur,
                        ctx.manager,
                        ctx.effectiveManager,
                        ctx.activeSession?.key,
                        ctx.startPinnedManagerEpoch,
                    )
                    else -> matchesManagerAndActiveLocked(
                        cur,
                        ctx.manager,
                        ctx.effectiveManager,
                        ctx.startPinnedManagerEpoch,
                    )
                }
                // R29-P1-9 / R30-P1-8: Never hide a newly reissued/replaced Always-Allow, Standing, or Task-Trust row
                // (same hash/ID/key with changed fields) when an earlier DELETE finishes after a refresh loaded it!
                val reissuedAlwaysGrantPresent = revokedAlwaysGrant != null &&
                    prev.alwaysGrants.firstOrNull { it.keyHash == revokedAlwaysGrant.keyHash }
                        ?.let { it != revokedAlwaysGrant } == true
                val replacedStandingPresent = revokedStanding != null &&
                    prev.standingList.authorizations.firstOrNull { it.id == revokedStanding.id }
                        ?.let { it != revokedStanding } == true
                val replacedTaskTrustPresent = revokedTaskTrust != null &&
                    prev.taskTrust.firstOrNull { it.key == revokedTaskTrust.key }
                        ?.let { it != revokedTaskTrust } == true
                val anyReplacementPresent = reissuedAlwaysGrantPresent || replacedStandingPresent || replacedTaskTrustPresent
                if (!scopeMatches) {
                    // P1-1 / R30-P1-2: Mark discarded successful trust writes for reconciliation; if the displayed panel
                    // still targets the same concrete extension owner under a rotated epoch, mark snapshot incomplete
                    // (blocking stale edits) and reconcile immediately!
                    if (defaultManagerScoped) {
                        needsExtTrustReconcile = true
                        val sameDisplayedExtOwner = prev.loaded &&
                            prev.extensionTrustManagerId == ctx.extensionTrustManagerId
                        if (sameDisplayedExtOwner) {
                            shouldFollowUpRefresh = true
                            return@update cur.copy(
                                assistantGovernance = prev.copy(
                                    busy = false,
                                    extensionTrustSnapshotIncomplete = true,
                                ),
                            )
                        }
                    }
                    // R28-P2-7: When an offscreen revocation (Always-Allow, Standing, Task Trust) succeeds while the
                    // still-cached governance snapshot belongs to that exact scope, evict the revoked row from cache
                    // immediately so returning before another scope loads + receiving a 503 can never redisplay it!
                    val cachedRevocationMatches = !defaultManagerScoped &&
                        matchesCachedConcreteManagerLocked(
                            cur,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                        ) &&
                        (!sessionScoped || prev.loadedSessionKey == ctx.activeSession?.key)
                    // R29-P2-9: When a default-manager revocation completes after same-owner rediscovery rotated the
                    // pinned epoch, preserve the epoch fence AND schedule current-owner reconciliation immediately!
                    val sameOwnerEpochRotated = !defaultManagerScoped &&
                        !cachedRevocationMatches &&
                        prev.loaded &&
                        prev.loadedPinnedManager == ctx.effectiveManager &&
                        (!sessionScoped || prev.loadedSessionKey == ctx.activeSession?.key)
                    if (sameOwnerEpochRotated) {
                        loadedManagerEpoch = -1L
                        if (sessionScoped) loadedSessionEpoch = -1L
                        shouldFollowUpRefresh = true
                        // R32-P2-5: Server-side revocation succeeded under a rotated epoch without local eviction;
                        // mark the retained row unverified (and non-interactive) until authoritative GET reconciles it!
                        if (!anyReplacementPresent) {
                            if (revokedAlwaysGrant != null && ctx.activeSession?.key != null) {
                                unverifiedRevokedAlwaysGrants
                                    .getOrPut(ctx.effectiveManager to ctx.activeSession.key) { LinkedHashSet() }
                                    .add(revokedAlwaysGrant.keyHash)
                            }
                            if (revokedStanding != null) {
                                unverifiedRevokedStandingIds
                                    .getOrPut(ctx.effectiveManager) { LinkedHashSet() }
                                    .add(revokedStanding.id)
                            }
                            if (revokedTaskTrust != null) {
                                unverifiedRevokedTaskTrustKeys
                                    .getOrPut(ctx.effectiveManager) { LinkedHashSet() }
                                    .add(revokedTaskTrust.key)
                            }
                        }
                    }
                    if (cachedRevocationMatches && (anyReplacementPresent || alwaysGrantSuperseded || standingSuperseded || taskTrustSuperseded)) {
                        if (sessionScoped) loadedSessionEpoch = -1L else loadedManagerEpoch = -1L
                        shouldFollowUpRefresh = true
                    }
                    val baseGovRaw = if (cachedRevocationMatches && !anyReplacementPresent) transform(prev) else prev
                    val resolvedScope = resolvedAlwaysReset?.first
                    val panelMatchesResolvedScope = resolvedScope != null &&
                        prev.loaded &&
                        prev.loadedPinnedManager == resolvedScope.effectiveManager &&
                        prev.loadedSessionKey == resolvedScope.sessionKey
                    val projectedReset = if (panelMatchesResolvedScope) {
                        projectAlwaysResetStateLocked(
                            scope = resolvedScope,
                            displayedGrants = baseGovRaw.alwaysGrants,
                            grantsVerified = baseGovRaw.alwaysGrantsError == null &&
                                baseGovRaw.alwaysGrantsSupported &&
                                !baseGovRaw.alwaysGrantsForbidden,
                        )
                    } else {
                        null
                    }
                    val baseGov = if (sameOwnerEpochRotated) {
                        val unvAlways = ctx.activeSession?.key?.let { k ->
                            unverifiedRevokedAlwaysGrants[ctx.effectiveManager to k]?.toSet()
                        } ?: baseGovRaw.unverifiedAlwaysGrantHashes
                        val unvStanding = unverifiedRevokedStandingIds[ctx.effectiveManager]?.toSet()
                            ?: baseGovRaw.unverifiedStandingIds
                        val unvTask = unverifiedRevokedTaskTrustKeys[ctx.effectiveManager]?.toSet()
                            ?: baseGovRaw.unverifiedTaskTrustKeys
                        baseGovRaw.copy(
                            alwaysGrantResetUnverified = projectedReset?.first ?: baseGovRaw.alwaysGrantResetUnverified,
                            alwaysGrantResetBannerHash = if (projectedReset != null) projectedReset.second else baseGovRaw.alwaysGrantResetBannerHash,
                            alwaysGrantResetRetryHash = if (projectedReset != null) projectedReset.third else baseGovRaw.alwaysGrantResetRetryHash,
                            unverifiedAlwaysGrantHashes = unvAlways,
                            unverifiedStandingIds = unvStanding,
                            unverifiedTaskTrustKeys = unvTask,
                        )
                    } else if (projectedReset != null) {
                        baseGovRaw.copy(
                            alwaysGrantResetUnverified = projectedReset.first,
                            alwaysGrantResetBannerHash = projectedReset.second,
                            alwaysGrantResetRetryHash = projectedReset.third,
                        )
                    } else {
                        baseGovRaw
                    }
                    // R31-P2-3: When a revocation finishes after same-owner epoch rotation and a replacement row
                    // (Standing, Task Trust, or Always-Allow) is now displayed for this concrete owner, report Conflict
                    // while preserving the replacement row and scheduling follow-up refresh!
                    val curActiveMgrNorm = SpatialAssistantGovernanceModel.normalizeManager(cur.activeAssistantSession?.manager)
                    val activeMatchesRotatedConcrete = sameOwnerEpochRotated &&
                        (curActiveMgrNorm == ctx.manager || curActiveMgrNorm == ctx.effectiveManager) &&
                        (!sessionScoped || cur.activeAssistantSession?.key == ctx.activeSession?.key)
                    if (sameOwnerEpochRotated && anyReplacementPresent && activeMatchesRotatedConcrete) {
                        if (restartWarningScope != null) {
                            recordRestartWarningLocked(restartWarningScope, delivered = true)
                        }
                        return@update cur.copy(
                            assistantGovernance = baseGov.copy(
                                busy = false,
                                alwaysGrantRestartRequired = baseGov.alwaysGrantRestartRequired || (
                                    restartWarningScope != null &&
                                        prev.loadedSessionKey == restartWarningScope.sessionKey
                                    ),
                                feedbackKind = null,
                                feedbackErrorKind = SpatialAssistantGovernanceErrorKind.Conflict,
                                feedbackDetail = null,
                                feedbackNonce = prev.feedbackNonce + 1L,
                            ),
                        )
                    }
                    // R18-P1-2 / R23-P1-7: Retain restart-required revocation warning AND immediately project it onto
                    // a currently displayed matching concrete-manager/session panel (e.g. after same-owner rediscovery
                    // rotated the pinned epoch)!
                    if (restartWarningScope != null) {
                        val panelMatchesConcreteSession = prev.loaded &&
                            prev.loadedPinnedManager == restartWarningScope.effectiveManager &&
                            prev.loadedSessionKey == restartWarningScope.sessionKey
                        val activeMatchesConcreteSession = panelMatchesConcreteSession &&
                            cur.activeAssistantSession?.key == restartWarningScope.sessionKey
                        recordRestartWarningLocked(restartWarningScope, delivered = activeMatchesConcreteSession)
                        if (panelMatchesConcreteSession) {
                            return@update cur.copy(
                                assistantGovernance = baseGov.copy(
                                    busy = false,
                                    alwaysGrantRestartRequired = true,
                                    feedbackKind = if (activeMatchesConcreteSession) {
                                        SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevokedRestartRequired
                                    } else {
                                        prev.feedbackKind
                                    },
                                    feedbackErrorKind = if (activeMatchesConcreteSession) null else prev.feedbackErrorKind,
                                    feedbackDetail = if (activeMatchesConcreteSession) null else prev.feedbackDetail,
                                    feedbackNonce = if (activeMatchesConcreteSession) prev.feedbackNonce + 1L else prev.feedbackNonce,
                                ),
                            )
                        }
                    }
                    return@update cur.copy(assistantGovernance = baseGov.copy(busy = false))
                }
                if (anyReplacementPresent) {
                    if (restartWarningScope != null) {
                        recordRestartWarningLocked(restartWarningScope, delivered = true)
                    }
                    if (sessionScoped) loadedSessionEpoch = -1L else loadedManagerEpoch = -1L
                    shouldFollowUpRefresh = true
                    val resScope = resolvedAlwaysReset?.first
                    val projectedOnReplace = if (resScope != null &&
                        prev.loaded &&
                        prev.loadedPinnedManager == resScope.effectiveManager &&
                        prev.loadedSessionKey == resScope.sessionKey
                    ) {
                        projectAlwaysResetStateLocked(
                            scope = resScope,
                            displayedGrants = prev.alwaysGrants,
                            grantsVerified = prev.alwaysGrantsError == null &&
                                prev.alwaysGrantsSupported &&
                                !prev.alwaysGrantsForbidden,
                        )
                    } else {
                        null
                    }
                    return@update cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            alwaysGrantRestartRequired = prev.alwaysGrantRestartRequired || restartWarningScope != null,
                            alwaysGrantResetUnverified = projectedOnReplace?.first ?: prev.alwaysGrantResetUnverified,
                            alwaysGrantResetBannerHash = if (projectedOnReplace != null) projectedOnReplace.second else prev.alwaysGrantResetBannerHash,
                            alwaysGrantResetRetryHash = if (projectedOnReplace != null) projectedOnReplace.third else prev.alwaysGrantResetRetryHash,
                            feedbackKind = null,
                            feedbackErrorKind = SpatialAssistantGovernanceErrorKind.Conflict,
                            feedbackDetail = null,
                            feedbackNonce = prev.feedbackNonce + 1L,
                        ),
                    )
                }
                if (alwaysGrantSuperseded) {
                    loadedSessionEpoch = -1L
                    shouldFollowUpRefresh = true
                }
                if (standingSuperseded || taskTrustSuperseded || standingRevisionJumped) {
                    loadedManagerEpoch = -1L
                    shouldFollowUpRefresh = true
                }
                if (restartWarningScope != null) {
                    recordRestartWarningLocked(restartWarningScope, delivered = true)
                }
                if (!defaultManagerScoped && reconciled && !standingRevisionJumped) {
                    if (loadedManagerEpoch == prevMgrEpoch) loadedManagerEpoch = nextMgrEpoch
                    if (sessionScoped && loadedSessionEpoch == prevSessEpoch) loadedSessionEpoch = nextSessEpoch
                }
                // R17 P1-2: Enforce snapshot-version precedence BEFORE every row mutation (including baseline deletion
                // and newer Forbidden/Unsupported snapshots)! Never overwrite a newer authoritative snapshot or clear
                // newer access restrictions with a delayed response; reconcile instead!
                if (snapshotAdvanced) {
                    needsExtTrustReconcile = true
                    if (!hasInFlightRefresh) {
                        shouldFollowUpRefresh = true
                    }
                    return@update cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            extensionTrustSnapshotIncomplete = true,
                            feedbackKind = if (isBaselineUnset) null else notice,
                            feedbackErrorKind = if (isBaselineUnset) SpatialAssistantGovernanceErrorKind.Conflict else null,
                            feedbackDetail = null,
                            feedbackNonce = prev.feedbackNonce + 1L,
                        ),
                    )
                }
                // R16 P1-1: A returned baseline `"unset"` row on the current snapshot version means the extension has
                // no stored trust (removed)! Remove cached row and block new grants until reconciled.
                if (isBaselineUnset) {
                    needsExtTrustReconcile = true
                    return@update cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            extensionTrusts = if (mutatedExtensionId != null) {
                                prev.extensionTrusts.filterNot { it.extension == mutatedExtensionId }
                            } else {
                                prev.extensionTrusts
                            },
                            extensionTrustSnapshotIncomplete = true,
                            feedbackKind = null,
                            feedbackErrorKind = SpatialAssistantGovernanceErrorKind.Conflict,
                            feedbackDetail = null,
                            feedbackNonce = prev.feedbackNonce + 1L,
                        ),
                    )
                }
                // P1-2: If an incomplete/error snapshot was already active on this version, keep incomplete until reconciled.
                val extSnapshotWasIncomplete = defaultManagerScoped && (
                    prev.extensionTrustSnapshotIncomplete ||
                        !prev.extensionTrustSupported ||
                        prev.extensionTrustForbidden ||
                        (prev.extensionTrustError != null && prev.extensionTrusts.isEmpty())
                    )
                if (extSnapshotWasIncomplete) {
                    needsExtTrustReconcile = true
                }
                val transformed = transform(prev)
                val updated = transformed.copy(
                    busy = false,
                    extensionTrustSnapshotIncomplete = if (extSnapshotWasIncomplete) {
                        true
                    } else {
                        transformed.extensionTrustSnapshotIncomplete
                    },
                    feedbackKind = notice,
                    feedbackErrorKind = null,
                    feedbackDetail = null,
                    feedbackNonce = prev.feedbackNonce + 1L,
                )
                cur.copy(assistantGovernance = updated)
            }
        }
        if (shouldFollowUpRefresh) {
            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
        }
    }

    private fun reconcileExtensionTrustConflict(
        ctx: RequestContext,
        moved: SpatialExtensionTrustMovedException,
        expectedExtensionId: String,
    ) {
        var shouldFollowUpRefresh = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            // P2-7: Only merge conflict `current` row when its extension ID strictly matches the requested extension!
            val matchingCurrent = moved.current?.takeIf { it.extension == expectedExtensionId }
            val isBaselineUnset = matchingCurrent != null &&
                SpatialAssistantGovernanceModel.isUnsetExtensionTrustRow(
                    matchingCurrent,
                    state.value.assistantGovernance.extensionTrustDefaultRevision
                        ?: ctx.startGovState?.extensionTrustDefaultRevision,
                )
            val snapshotAdvanced = extensionTrustSnapshotVersion != ctx.startExtSnapshotVersion
            // R17 P1-1 / R31-P2-1: ALWAYS bump owner/extension epochs on authoritative 409 extension_trust_moved
            // (even when `current` payload is omitted or mismatched) so older suspended GETs never overwrite it!
            bumpExtensionTrustEpochLocked(ctx.extensionTrustManagerId, expectedExtensionId)
            state.update { cur ->
                val prev = cur.assistantGovernance
                if (prev.extensionTrustManagerId != ctx.extensionTrustManagerId ||
                    prev.extensionTrustOwnerEpoch != ctx.startExtOwnerEpoch ||
                    isObsoleteExtensionTrustOwnerLocked(cur)
                ) {
                    // P1-1 / R30-P1-2 / R31-P2-1: Mark rotated/obsolete conflict for reconciliation; if displayed panel
                    // still targets the same concrete owner under a rotated epoch, invalidate & refresh EVEN when
                    // the conflict payload lacked a valid matching `current` row!
                    val sameDisplayedOwner = prev.loaded && prev.extensionTrustManagerId == ctx.extensionTrustManagerId
                    if (matchingCurrent != null || sameDisplayedOwner) {
                        needsExtTrustReconcile = true
                    }
                    if (sameDisplayedOwner) {
                        shouldFollowUpRefresh = true
                        return@update cur.copy(
                            assistantGovernance = prev.copy(
                                busy = false,
                                extensionTrustSnapshotIncomplete = true,
                            ),
                        )
                    }
                    return@update cur.copy(assistantGovernance = prev.copy(busy = false))
                }
                // R17 P1-2: Enforce snapshot-version precedence BEFORE baseline eviction or row upsert so a delayed
                // 409 (including `"unset"`) never deletes a newly recreated row or overrides newer Forbidden/Unsupported!
                if (snapshotAdvanced) {
                    needsExtTrustReconcile = true
                    if (!hasInFlightRefresh) {
                        shouldFollowUpRefresh = true
                    }
                    return@update cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            extensionTrustSnapshotIncomplete = true,
                            feedbackKind = null,
                            feedbackErrorKind = SpatialAssistantGovernanceErrorKind.Conflict,
                            feedbackDetail = SpatialAssistantGovernanceModel.sanitizeDetail(moved.message),
                            feedbackNonce = prev.feedbackNonce + 1L,
                        ),
                    )
                }
                // R16 P1-1: 409 carrying synthetic `"unset"` baseline row on current snapshot version evicts cached row!
                if (isBaselineUnset) {
                    needsExtTrustReconcile = true
                    return@update cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            extensionTrusts = prev.extensionTrusts.filterNot { it.extension == expectedExtensionId },
                            extensionTrustSnapshotIncomplete = true,
                            feedbackKind = null,
                            feedbackErrorKind = SpatialAssistantGovernanceErrorKind.Conflict,
                            feedbackDetail = SpatialAssistantGovernanceModel.sanitizeDetail(moved.message),
                            feedbackNonce = prev.feedbackNonce + 1L,
                        ),
                    )
                }
                // R32-P2-4: Same-epoch 409 conflicts with missing or mismatched `current` payload CANNOT be trusted as
                // editable; mark incomplete, require reconciliation, and launch a feedback-preserving refresh!
                val unusableConflictPayload = matchingCurrent == null
                val extSnapshotWasIncomplete = unusableConflictPayload || (
                    prev.extensionTrustSnapshotIncomplete ||
                        !prev.extensionTrustSupported ||
                        prev.extensionTrustForbidden ||
                        (prev.extensionTrustError != null && prev.extensionTrusts.isEmpty())
                    )
                if (extSnapshotWasIncomplete) {
                    needsExtTrustReconcile = true
                }
                if (unusableConflictPayload) {
                    shouldFollowUpRefresh = true
                }
                val nextItems = if (matchingCurrent != null) {
                    upsertExtensionTrustItem(prev.extensionTrusts, matchingCurrent)
                } else {
                    prev.extensionTrusts
                }
                cur.copy(
                    assistantGovernance = prev.copy(
                        busy = false,
                        extensionTrusts = nextItems,
                        extensionTrustSnapshotIncomplete = if (extSnapshotWasIncomplete) {
                            true
                        } else {
                            prev.extensionTrustSnapshotIncomplete
                        },
                        feedbackKind = null,
                        feedbackErrorKind = SpatialAssistantGovernanceErrorKind.Conflict,
                        feedbackDetail = SpatialAssistantGovernanceModel.sanitizeDetail(moved.message),
                        feedbackNonce = prev.feedbackNonce + 1L,
                    ),
                )
            }
        }
        if (shouldFollowUpRefresh) {
            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
        }
    }

    /**
     * R32-P1-3: Handles ambiguous Offline/Failed outcomes after dispatching `DELETE .../always/{hash}`.
     * Because the server deletes persistent permission BEFORE calling `assistant.permissions.reset`, a lost response
     * can leave a running process authorized even if a subsequent GET returns `[]`. Keep a session-scoped warning
     * with an idempotent retry action until verified or explicitly acknowledged!
     */
    private fun handleAmbiguousAlwaysGrantRevokeFailure(
        ctx: RequestContext,
        sessionKey: SessionKey,
        keyHash: String,
        originalGrant: AlwaysGrant?,
        kind: SpatialAssistantGovernanceErrorKind,
        detail: String?,
    ) {
        var shouldReconcile = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            bumpSessionEpochLocked(ctx.effectiveManager, sessionKey)
            loadedSessionEpoch = -1L
            val scope = RestartWarningScope(
                hubGen = ctx.hubGen,
                effectiveManager = ctx.effectiveManager,
                sessionKey = sessionKey,
            )
            val pendingMap = unverifiedAlwaysResetsByScope.getOrPut(scope) { LinkedHashMap() }
            // R39-P2-4: Supersede a prior `blockedByReplacement` entry when the user explicitly revokes the newer
            // replacement grant G2 and loses its response, so Retry Reset stays available for G2!
            val existingPending = pendingMap[keyHash]
            if (existingPending == null || existingPending.blockedByReplacement) {
                pendingMap[keyHash] = PendingAlwaysReset(keyHash = keyHash, originalGrant = originalGrant)
            }
            // R35-P1-2: Mark the affected grant hash unverified until a verified GET confirms the live state so
            // ordinary Revoke cannot bypass unverified-reset protection after a failed reload!
            unverifiedRevokedAlwaysGrants.getOrPut(ctx.effectiveManager to sessionKey) { LinkedHashSet() }.add(keyHash)
            state.update { cur ->
                val prev = cur.assistantGovernance
                val activeMatches = matchesSessionAndActiveLocked(
                    cur,
                    ctx.manager,
                    ctx.effectiveManager,
                    sessionKey,
                    ctx.startPinnedManagerEpoch,
                )
                val sameOwnerPanel = prev.loaded &&
                    prev.loadedPinnedManager == ctx.effectiveManager &&
                    prev.loadedSessionKey == sessionKey
                if (sameOwnerPanel || activeMatches) {
                    shouldReconcile = true
                    val activeSameOwner = activeMatches || (
                        sameOwnerPanel &&
                            cur.activeAssistantSession?.key == sessionKey
                        )
                    val (resetUnverifiedNow, bannerHashNow, retryHashNow) = projectAlwaysResetStateLocked(
                        scope = scope,
                        displayedGrants = prev.alwaysGrants,
                        grantsVerified = false,
                    )
                    cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            alwaysGrantResetUnverified = resetUnverifiedNow,
                            alwaysGrantResetBannerHash = bannerHashNow,
                            alwaysGrantResetRetryHash = retryHashNow,
                            unverifiedAlwaysGrantHashes = prev.unverifiedAlwaysGrantHashes + keyHash,
                            alwaysGrantsError = kind,
                            feedbackKind = if (activeSameOwner) null else prev.feedbackKind,
                            feedbackErrorKind = if (activeSameOwner) kind else prev.feedbackErrorKind,
                            feedbackDetail = if (activeSameOwner) detail else prev.feedbackDetail,
                            feedbackNonce = if (activeSameOwner) prev.feedbackNonce + 1L else prev.feedbackNonce,
                        ),
                    )
                } else {
                    cur.copy(assistantGovernance = prev.copy(busy = false))
                }
            }
        }
        if (shouldReconcile) {
            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
        }
    }

    /**
     * R34-P1-4: Handles ambiguous/malformed Standing Authorization DELETE failures without removing the row or
     * advancing `standingCommittedRevision`; marks the row unverified and launches authoritative reconciliation!
     */
    private fun handleAmbiguousStandingRevokeFailure(
        ctx: RequestContext,
        standingId: String,
        kind: SpatialAssistantGovernanceErrorKind,
        detail: String?,
    ) {
        var shouldReconcile = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            bumpManagerEpochLocked(ctx.effectiveManager)
            loadedManagerEpoch = -1L
            unverifiedRevokedStandingIds
                .getOrPut(ctx.effectiveManager) { LinkedHashSet() }
                .add(standingId)
            val unvSet = unverifiedRevokedStandingIds[ctx.effectiveManager]?.toSet().orEmpty()
            state.update { cur ->
                val prev = cur.assistantGovernance
                val activeMatches = matchesManagerAndActiveLocked(
                    cur,
                    ctx.manager,
                    ctx.effectiveManager,
                    ctx.startPinnedManagerEpoch,
                )
                val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager
                if (sameOwnerPanel || activeMatches) {
                    shouldReconcile = true
                    val activeMgrNorm = SpatialAssistantGovernanceModel.normalizeManager(cur.activeAssistantSession?.manager)
                    val activeSameOwner = activeMatches || (
                        sameOwnerPanel && (activeMgrNorm == ctx.manager || activeMgrNorm == ctx.effectiveManager)
                        )
                    cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            unverifiedStandingIds = unvSet,
                            standingError = kind,
                            feedbackKind = if (activeSameOwner) null else prev.feedbackKind,
                            feedbackErrorKind = if (activeSameOwner) kind else prev.feedbackErrorKind,
                            feedbackDetail = if (activeSameOwner) detail else prev.feedbackDetail,
                            feedbackNonce = if (activeSameOwner) prev.feedbackNonce + 1L else prev.feedbackNonce,
                        ),
                    )
                } else {
                    cur.copy(assistantGovernance = prev.copy(busy = false))
                }
            }
        }
        if (shouldReconcile) {
            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
        }
    }

    /**
     * R34-P1-4: Handles ambiguous/malformed Task-Trust DELETE failures without removing the row; marks the key
     * unverified and launches authoritative reconciliation!
     */
    private fun handleAmbiguousTaskTrustRevokeFailure(
        ctx: RequestContext,
        taskKey: String,
        kind: SpatialAssistantGovernanceErrorKind,
        detail: String?,
    ) {
        var shouldReconcile = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            bumpManagerEpochLocked(ctx.effectiveManager)
            loadedManagerEpoch = -1L
            unverifiedRevokedTaskTrustKeys
                .getOrPut(ctx.effectiveManager) { LinkedHashSet() }
                .add(taskKey)
            val unvSet = unverifiedRevokedTaskTrustKeys[ctx.effectiveManager]?.toSet().orEmpty()
            state.update { cur ->
                val prev = cur.assistantGovernance
                val activeMatches = matchesManagerAndActiveLocked(
                    cur,
                    ctx.manager,
                    ctx.effectiveManager,
                    ctx.startPinnedManagerEpoch,
                )
                val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager
                if (sameOwnerPanel || activeMatches) {
                    shouldReconcile = true
                    val activeMgrNorm = SpatialAssistantGovernanceModel.normalizeManager(cur.activeAssistantSession?.manager)
                    val activeSameOwner = activeMatches || (
                        sameOwnerPanel && (activeMgrNorm == ctx.manager || activeMgrNorm == ctx.effectiveManager)
                        )
                    cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            unverifiedTaskTrustKeys = unvSet,
                            taskTrustError = kind,
                            feedbackKind = if (activeSameOwner) null else prev.feedbackKind,
                            feedbackErrorKind = if (activeSameOwner) kind else prev.feedbackErrorKind,
                            feedbackDetail = if (activeSameOwner) detail else prev.feedbackDetail,
                            feedbackNonce = if (activeSameOwner) prev.feedbackNonce + 1L else prev.feedbackNonce,
                        ),
                    )
                } else {
                    cur.copy(assistantGovernance = prev.copy(busy = false))
                }
            }
        }
        if (shouldReconcile) {
            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
        }
    }

    /**
     * R29-P1-7: When an already-dispatched extension-trust PUT/PATCH fails ambiguously (Offline/Timeout/5xx),
     * the server may have already persisted the privilege change. Advance write epochs, mark snapshot incomplete
     * (blocking further edits until reconciled), surface error feedback, and launch a feedback-preserving refresh!
     */
    private fun handleAmbiguousExtensionTrustWriteFailure(
        ctx: RequestContext,
        extensionId: String,
        kind: SpatialAssistantGovernanceErrorKind,
        detail: String?,
    ) {
        var shouldReconcile = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            bumpExtensionTrustEpochLocked(ctx.extensionTrustManagerId, extensionId)
            needsExtTrustReconcile = true
            state.update { cur ->
                val prev = cur.assistantGovernance
                val ownerMatches = prev.extensionTrustManagerId == ctx.extensionTrustManagerId &&
                    prev.extensionTrustOwnerEpoch == ctx.startExtOwnerEpoch &&
                    !isObsoleteExtensionTrustOwnerLocked(cur)
                val sameOwnerPanel = prev.loaded && prev.extensionTrustManagerId == ctx.extensionTrustManagerId
                if (ownerMatches || sameOwnerPanel) {
                    shouldReconcile = true
                    cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            extensionTrustSnapshotIncomplete = true,
                            feedbackKind = null,
                            feedbackErrorKind = kind,
                            feedbackDetail = detail,
                            feedbackNonce = prev.feedbackNonce + 1L,
                        ),
                    )
                } else {
                    cur.copy(assistantGovernance = prev.copy(busy = false))
                }
            }
        }
        if (shouldReconcile) {
            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
        }
    }

    /**
     * R30-P1-7: Handles ambiguous Offline/Failed outcomes after dispatching POST /outbound-messages/agent-communication
     * (where the server may have applied the change or created an approval card before the connection dropped).
     * Invalidates the cached outbound snapshot, disables directional edits, preserves failure feedback, and reconciles!
     */
    private fun handleAmbiguousOutboundPostFailure(
        ctx: RequestContext,
        kind: SpatialAssistantGovernanceErrorKind,
        detail: String?,
    ) {
        var shouldReconcile = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            bumpManagerEpochLocked(ctx.effectiveManager)
            loadedManagerEpoch = -1L
            recordOutboundUnverifiedLocked(ctx.effectiveManager)
            state.update { cur ->
                val prev = cur.assistantGovernance
                val activeMatches = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager
                if (sameOwnerPanel || activeMatches) {
                    shouldReconcile = true
                    val activeSameOwner = activeMatches || (
                        sameOwnerPanel &&
                            SpatialAssistantGovernanceModel.normalizeManager(cur.activeAssistantSession?.manager) == ctx.manager
                        )
                    cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            outbound = null,
                            outboundApprovalStatus = null,
                            outboundStateUnverified = true,
                            outboundError = kind,
                            feedbackKind = if (activeSameOwner) null else prev.feedbackKind,
                            feedbackErrorKind = if (activeSameOwner) kind else prev.feedbackErrorKind,
                            feedbackDetail = if (activeSameOwner) detail else prev.feedbackDetail,
                            feedbackNonce = if (activeSameOwner) prev.feedbackNonce + 1L else prev.feedbackNonce,
                        ),
                    )
                } else {
                    cur.copy(assistantGovernance = prev.copy(busy = false))
                }
            }
        }
        if (shouldReconcile) {
            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
        }
    }

    private fun finishError(
        ctx: RequestContext,
        kind: SpatialAssistantGovernanceErrorKind,
        detail: String?,
        defaultManagerScoped: Boolean = false,
        sessionScoped: Boolean = false,
        directDenialSection: DirectDenialSection? = null,
        directDenialDispatchSeq: Long = 0L,
    ) {
        var shouldFollowUpRefresh = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            val isDirectRestriction = directDenialSection != null && (
                kind == SpatialAssistantGovernanceErrorKind.Forbidden ||
                    kind == SpatialAssistantGovernanceErrorKind.Unsupported
                )
            val isForbidden = kind == SpatialAssistantGovernanceErrorKind.Forbidden
            if (isDirectRestriction) {
                when (directDenialSection) {
                    DirectDenialSection.AlwaysGrants -> {
                        val key = ctx.activeSession?.key
                        // R30-P1-6: Compare direct dispatch seq against latest authoritative read's start seq so an
                        // older refresh committing out of order never suppresses a newer direct 403/Unsupported!
                        val snapAdvanced = key != null &&
                            (alwaysSnapshotVersions[ctx.effectiveManager to key] ?: 0L) != ctx.startAlwaysSnapshotVersion
                        val newerCommitted = key != null && (
                            directDenialDispatchSeq <= 0L ||
                                (alwaysCommittedFetchStartSeq[ctx.effectiveManager to key] ?: 0L) > directDenialDispatchSeq
                            )
                        val notSuperseded = key != null && (!snapAdvanced || !newerCommitted)
                        if (notSuperseded) {
                            bumpAlwaysSnapshotVersionLocked(ctx.effectiveManager, key)
                            recordAlwaysCommittedSeqLocked(ctx.effectiveManager, key, directDenialDispatchSeq)
                            bumpSessionEpochLocked(ctx.effectiveManager, key)
                            state.update { cur ->
                                val prev = cur.assistantGovernance
                                val cachedMatches = matchesCachedSessionLocked(
                                    cur,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    key,
                                    ctx.startPinnedManagerEpoch,
                                )
                                val activeMatches = matchesSessionAndActiveLocked(
                                    cur,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    key,
                                    ctx.startPinnedManagerEpoch,
                                )
                                val rotatedSameOwnerPanel = !cachedMatches && !activeMatches &&
                                    prev.loaded &&
                                    prev.loadedPinnedManager == ctx.effectiveManager &&
                                    prev.loadedSessionKey == key
                                if (rotatedSameOwnerPanel) {
                                    shouldFollowUpRefresh = true
                                }
                                if (!cachedMatches && !activeMatches && !rotatedSameOwnerPanel) {
                                    cur.copy(assistantGovernance = prev.copy(busy = false))
                                } else {
                                    loadedSessionEpoch = -1L
                                    cur.copy(
                                        assistantGovernance = prev.copy(
                                            busy = false,
                                            alwaysGrants = emptyList(),
                                            alwaysGrantsSupported = isForbidden,
                                            alwaysGrantsForbidden = isForbidden,
                                            alwaysGrantsError = null,
                                            // R37-P2-11: Clear Retry Reset eligibility on definitive Forbidden/Unsupported
                                            // while retaining the unresolved reset warning banner & Close target!
                                            alwaysGrantResetRetryHash = null,
                                            feedbackKind = if (activeMatches) null else prev.feedbackKind,
                                            feedbackErrorKind = if (activeMatches) kind else prev.feedbackErrorKind,
                                            feedbackDetail = if (activeMatches) detail else prev.feedbackDetail,
                                            feedbackNonce = if (activeMatches) prev.feedbackNonce + 1L else prev.feedbackNonce,
                                        ),
                                    )
                                }
                            }
                            return@synchronized
                        }
                    }
                    DirectDenialSection.Standing -> {
                        val snapAdvanced = (standingSnapshotVersions[ctx.effectiveManager] ?: 0L) != ctx.startStandingSnapshotVersion
                        val newerCommitted = directDenialDispatchSeq <= 0L ||
                            (standingCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > directDenialDispatchSeq
                        val notSuperseded = !snapAdvanced || !newerCommitted
                        if (notSuperseded) {
                            bumpStandingSnapshotVersionLocked(ctx.effectiveManager)
                            recordStandingCommittedSeqLocked(ctx.effectiveManager, directDenialDispatchSeq)
                            bumpStandingDeniedVersionLocked(ctx.effectiveManager)
                            standingDeniedAsForbidden[ctx.effectiveManager] = isForbidden
                            bumpManagerEpochLocked(ctx.effectiveManager)
                            state.update { cur ->
                                val prev = cur.assistantGovernance
                                val cachedMatches = matchesCachedConcreteManagerLocked(
                                    cur,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    ctx.startPinnedManagerEpoch,
                                )
                                val activeMatches = matchesManagerAndActiveLocked(
                                    cur,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    ctx.startPinnedManagerEpoch,
                                )
                                val rotatedSameOwnerPanel = !cachedMatches && !activeMatches &&
                                    prev.loaded &&
                                    prev.loadedPinnedManager == ctx.effectiveManager
                                if (rotatedSameOwnerPanel) {
                                    shouldFollowUpRefresh = true
                                }
                                if (!cachedMatches && !activeMatches && !rotatedSameOwnerPanel) {
                                    cur.copy(assistantGovernance = prev.copy(busy = false))
                                } else {
                                    loadedManagerEpoch = -1L
                                    cur.copy(
                                        assistantGovernance = prev.copy(
                                            busy = false,
                                            standingList = StandingAuthorizationList(),
                                            standingSupported = isForbidden,
                                            standingForbidden = isForbidden,
                                            standingError = null,
                                            feedbackKind = if (activeMatches) null else prev.feedbackKind,
                                            feedbackErrorKind = if (activeMatches) kind else prev.feedbackErrorKind,
                                            feedbackDetail = if (activeMatches) detail else prev.feedbackDetail,
                                            feedbackNonce = if (activeMatches) prev.feedbackNonce + 1L else prev.feedbackNonce,
                                        ),
                                    )
                                }
                            }
                            return@synchronized
                        }
                    }
                    DirectDenialSection.TaskTrust -> {
                        val snapAdvanced = (taskTrustSnapshotVersions[ctx.effectiveManager] ?: 0L) != ctx.startTaskTrustSnapshotVersion
                        val newerCommitted = directDenialDispatchSeq <= 0L ||
                            (taskTrustCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > directDenialDispatchSeq
                        val notSuperseded = !snapAdvanced || !newerCommitted
                        if (notSuperseded) {
                            bumpTaskTrustSnapshotVersionLocked(ctx.effectiveManager)
                            recordTaskTrustCommittedSeqLocked(ctx.effectiveManager, directDenialDispatchSeq)
                            bumpManagerEpochLocked(ctx.effectiveManager)
                            state.update { cur ->
                                val prev = cur.assistantGovernance
                                val cachedMatches = matchesCachedConcreteManagerLocked(
                                    cur,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    ctx.startPinnedManagerEpoch,
                                )
                                val activeMatches = matchesManagerAndActiveLocked(
                                    cur,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    ctx.startPinnedManagerEpoch,
                                )
                                val rotatedSameOwnerPanel = !cachedMatches && !activeMatches &&
                                    prev.loaded &&
                                    prev.loadedPinnedManager == ctx.effectiveManager
                                if (rotatedSameOwnerPanel) {
                                    shouldFollowUpRefresh = true
                                }
                                if (!cachedMatches && !activeMatches && !rotatedSameOwnerPanel) {
                                    cur.copy(assistantGovernance = prev.copy(busy = false))
                                } else {
                                    loadedManagerEpoch = -1L
                                    cur.copy(
                                        assistantGovernance = prev.copy(
                                            busy = false,
                                            taskTrust = emptyList(),
                                            taskTrustSupported = isForbidden,
                                            taskTrustForbidden = isForbidden,
                                            taskTrustError = null,
                                            feedbackKind = if (activeMatches) null else prev.feedbackKind,
                                            feedbackErrorKind = if (activeMatches) kind else prev.feedbackErrorKind,
                                            feedbackDetail = if (activeMatches) detail else prev.feedbackDetail,
                                            feedbackNonce = if (activeMatches) prev.feedbackNonce + 1L else prev.feedbackNonce,
                                        ),
                                    )
                                }
                            }
                            return@synchronized
                        }
                    }
                    DirectDenialSection.Outbound, DirectDenialSection.ConversationCategories -> Unit
                    DirectDenialSection.ExtensionTrust -> {
                        val cur = state.value
                        val prev = cur.assistantGovernance
                        val ownerMatches = prev.extensionTrustManagerId == ctx.extensionTrustManagerId &&
                            prev.extensionTrustOwnerEpoch == ctx.startExtOwnerEpoch &&
                            !isObsoleteExtensionTrustOwnerLocked(cur)
                        // R27-P1-2 / R30-P1-6: Compare direct dispatch seq against latest authoritative read's start seq
                        // so an older GET committing out of order never suppresses a newer PUT/PATCH 403/Unsupported!
                        val snapAdvanced = extensionTrustAuthoritativeVersion != ctx.startExtAuthoritativeVersion
                        val newerCommitted = directDenialDispatchSeq <= 0L ||
                            (extTrustCommittedFetchStartSeq[ctx.extensionTrustManagerId] ?: 0L) > directDenialDispatchSeq
                        val notSuperseded = !snapAdvanced || !newerCommitted
                        if (ownerMatches && notSuperseded) {
                            extensionTrustSnapshotVersion++
                            extensionTrustAuthoritativeVersion++
                            recordExtTrustCommittedSeqLocked(ctx.extensionTrustManagerId, directDenialDispatchSeq)
                            bumpExtensionTrustEpochLocked(ctx.extensionTrustManagerId)
                            needsExtTrustReconcile = true
                            state.update { s ->
                                val g = s.assistantGovernance
                                s.copy(
                                    assistantGovernance = g.copy(
                                        busy = false,
                                        extensionTrusts = emptyList(),
                                        extensionTrustDefaultRevision = null,
                                        extensionTrustSupportsGrantPatch = false,
                                        extensionTrustSupported = isForbidden,
                                        extensionTrustForbidden = isForbidden,
                                        extensionTrustSnapshotIncomplete = false,
                                        extensionTrustError = null,
                                        feedbackKind = null,
                                        feedbackErrorKind = kind,
                                        feedbackDetail = detail,
                                        feedbackNonce = g.feedbackNonce + 1L,
                                    ),
                                )
                            }
                            return@synchronized
                        }
                    }
                }
            }
            state.update { cur ->
                val prev = cur.assistantGovernance
                val scopeMatches = when {
                    defaultManagerScoped -> prev.extensionTrustManagerId == ctx.extensionTrustManagerId &&
                        prev.extensionTrustOwnerEpoch == ctx.startExtOwnerEpoch &&
                        !isObsoleteExtensionTrustOwnerLocked(cur)
                    sessionScoped -> matchesSessionAndActiveLocked(
                        cur,
                        ctx.manager,
                        ctx.effectiveManager,
                        ctx.activeSession?.key,
                        ctx.startPinnedManagerEpoch,
                    )
                    else -> matchesManagerAndActiveLocked(
                        cur,
                        ctx.manager,
                        ctx.effectiveManager,
                        ctx.startPinnedManagerEpoch,
                    )
                }
                if (!scopeMatches) {
                    // P1-1: Mark discarded successful trust writes for reconciliation so A->B->A never shows stale permissions!
                    if (defaultManagerScoped) needsExtTrustReconcile = true
                    return@update cur.copy(assistantGovernance = prev.copy(busy = false))
                }
                cur.copy(
                    assistantGovernance = prev.copy(
                        busy = false,
                        feedbackKind = null,
                        feedbackErrorKind = kind,
                        feedbackDetail = detail,
                        feedbackNonce = prev.feedbackNonce + 1L,
                    ),
                )
            }
        }
        if (shouldFollowUpRefresh) {
            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
        }
    }

    private fun finishRefreshError(
        ctx: RequestContext,
        kind: SpatialAssistantGovernanceErrorKind,
        detail: String?,
        preserveFeedback: Boolean,
    ) {
        synchronized(hubStorageLock) {
            if (!isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) return
            hasInFlightRefresh = false
            val clearPendingInspect = pendingSkillReInspect != null && skillDetailJob == null
            if (clearPendingInspect) pendingSkillReInspect = null
            val curActiveSession = state.value.activeAssistantSession
            val curActiveManager = SpatialAssistantGovernanceModel.normalizeManager(curActiveSession?.manager)
            if (curActiveManager != ctx.manager || curActiveSession?.key != ctx.activeSession?.key) {
                val prevLoaded = state.value.assistantGovernance
                if (prevLoaded.loadedManager == ctx.manager) {
                    loadedManagerEpoch = -1L
                    if (prevLoaded.loadedSessionKey == ctx.activeSession?.key) {
                        loadedSessionEpoch = -1L
                    }
                }
                clearRefreshLoadingLocked()
                return
            }
            state.update { cur ->
                val prev = cur.assistantGovernance
                // R39-P2-5 / R40-P2-8: When a follow-up reconciliation refresh fails and drops `loaded = false`, NEVER leave
                // `feedbackErrorKind == null` (which would hide both the notice and failure and render the pre-load prompt!),
                // and NEVER leave a deferred skill re-inspection stranded in `skillInspectionLoading = true`!
                val nextErrorKind = if (preserveFeedback) (prev.feedbackErrorKind ?: kind) else kind
                val nextErrorDetail = if (preserveFeedback && prev.feedbackErrorKind != null) prev.feedbackDetail else detail
                val errorChanged = nextErrorKind != prev.feedbackErrorKind || nextErrorDetail != prev.feedbackDetail
                cur.copy(
                    assistantGovernance = prev.copy(
                        loaded = false,
                        loading = false,
                        skillInspectionLoading = if (clearPendingInspect) false else prev.skillInspectionLoading,
                        skillInspectionError = if (clearPendingInspect) nextErrorKind else prev.skillInspectionError,
                        skillInspectionErrorDetail = if (clearPendingInspect) nextErrorDetail else prev.skillInspectionErrorDetail,
                        feedbackKind = null,
                        feedbackErrorKind = nextErrorKind,
                        feedbackDetail = nextErrorDetail,
                        feedbackNonce = if (!preserveFeedback || errorChanged) prev.feedbackNonce + 1L else prev.feedbackNonce,
                    ),
                )
            }
        }
    }

    private fun commitSkillVerifyRefusedLocked(
        ctx: RequestContext,
        cleanName: String,
        cleanFile: String,
        verifySkillsStartSnap: Long,
        verifySkillsFetchSeq: Long,
        reason: String?,
    ) {
        synchronized(hubStorageLock) {
            if (!isCurrentSkillDetailLocked(ctx.hubGen, ctx.seq)) return
            val snapAdvanced = (skillsSnapshotVersions[ctx.effectiveManager] ?: 0L) != verifySkillsStartSnap
            val newerCommitted = (skillsCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > verifySkillsFetchSeq
            if (snapAdvanced && newerCommitted) {
                state.update { cur ->
                    val prev = cur.assistantGovernance
                    val sameTarget = prev.selectedSkillName == cleanName && prev.selectedSkillFile == cleanFile
                    cur.copy(
                        assistantGovernance = prev.copy(
                            skillInspectionLoading = false,
                            skillInspectionError = if (sameTarget) SpatialAssistantGovernanceErrorKind.Conflict else prev.skillInspectionError,
                            skillInspectionErrorDetail = if (sameTarget) null else prev.skillInspectionErrorDetail,
                        ),
                    )
                }
                return
            }
            var matchedCached = false
            state.update { cur ->
                val prev = cur.assistantGovernance
                val cachedOk = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val activeOk = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                if (!cachedOk && !activeOk) {
                    cur.copy(assistantGovernance = prev.copy(skillInspectionLoading = false))
                } else {
                    matchedCached = true
                    loadedManagerEpoch = -1L
                    cur.copy(
                        assistantGovernance = prev.copy(
                            skills = null,
                            skillsUnavailableReason = reason,
                            skillsError = null,
                            selectedSkillName = null,
                            selectedSkillSource = null,
                            selectedSkillFile = SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY,
                            skillInspection = null,
                            skillInspectionLocallyTruncated = false,
                            skillInspectionLoading = false,
                            skillInspectionError = null,
                            skillInspectionErrorDetail = null,
                        ),
                    )
                }
            }
            if (matchedCached) {
                bumpSkillsSnapshotVersionLocked(ctx.effectiveManager)
                recordSkillsCommittedSeqLocked(ctx.effectiveManager, verifySkillsFetchSeq)
                bumpSkillsVerifyEpochLocked(ctx.effectiveManager)
            }
        }
    }

    private fun commitSkillVerifyRestrictedLocked(
        ctx: RequestContext,
        cleanName: String,
        cleanFile: String,
        verifySkillsStartSnap: Long,
        verifySkillsFetchSeq: Long,
        isForbidden: Boolean,
    ) {
        synchronized(hubStorageLock) {
            if (!isCurrentSkillDetailLocked(ctx.hubGen, ctx.seq)) return
            val snapAdvanced = (skillsSnapshotVersions[ctx.effectiveManager] ?: 0L) != verifySkillsStartSnap
            val newerCommitted = (skillsCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > verifySkillsFetchSeq
            if (snapAdvanced && newerCommitted) {
                state.update { cur ->
                    val prev = cur.assistantGovernance
                    val sameTarget = prev.selectedSkillName == cleanName && prev.selectedSkillFile == cleanFile
                    cur.copy(
                        assistantGovernance = prev.copy(
                            skillInspectionLoading = false,
                            skillInspectionError = if (sameTarget) SpatialAssistantGovernanceErrorKind.Conflict else prev.skillInspectionError,
                            skillInspectionErrorDetail = if (sameTarget) null else prev.skillInspectionErrorDetail,
                        ),
                    )
                }
                return
            }
            var matchedCached = false
            state.update { cur ->
                val prev = cur.assistantGovernance
                val cachedOk = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val activeOk = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                if (!cachedOk && !activeOk) {
                    cur.copy(assistantGovernance = prev.copy(skillInspectionLoading = false))
                } else {
                    matchedCached = true
                    loadedManagerEpoch = -1L
                    cur.copy(
                        assistantGovernance = prev.copy(
                            skills = null,
                            skillsSupported = isForbidden,
                            skillsForbidden = isForbidden,
                            skillsUnavailableReason = null,
                            skillsError = null,
                            selectedSkillName = null,
                            selectedSkillSource = null,
                            selectedSkillFile = SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY,
                            skillInspection = null,
                            skillInspectionLocallyTruncated = false,
                            skillInspectionLoading = false,
                            skillInspectionError = if (activeOk) {
                                if (isForbidden) {
                                    SpatialAssistantGovernanceErrorKind.Forbidden
                                } else {
                                    SpatialAssistantGovernanceErrorKind.Unsupported
                                }
                            } else {
                                null
                            },
                            skillInspectionErrorDetail = null,
                        ),
                    )
                }
            }
            if (matchedCached) {
                bumpSkillsSnapshotVersionLocked(ctx.effectiveManager)
                recordSkillsCommittedSeqLocked(ctx.effectiveManager, verifySkillsFetchSeq)
                bumpSkillsVerifyEpochLocked(ctx.effectiveManager)
            }
        }
    }

    private fun finishApprovalPollError(
        ctx: RequestContext,
        approvalId: String,
        kind: SpatialAssistantGovernanceErrorKind,
        detail: String?,
    ) {
        synchronized(hubStorageLock) {
            if (!isCurrentApprovalPollLocked(ctx.hubGen, ctx.seq)) return
            state.update { cur ->
                val prev = cur.assistantGovernance
                if (!canCommitApprovalPollLocked(cur, ctx.manager, ctx.effectiveManager, approvalId, requireExactId = true, expectedPinnedEpoch = ctx.startPinnedManagerEpoch)) {
                    return@update cur.copy(assistantGovernance = prev.copy(outboundPolling = false))
                }
                cur.copy(
                    assistantGovernance = prev.copy(
                        outboundPolling = false,
                        feedbackKind = null,
                        feedbackErrorKind = kind,
                        feedbackDetail = detail,
                        feedbackNonce = prev.feedbackNonce + 1L,
                    ),
                )
            }
        }
    }

    private fun finishSkillDetailError(
        ctx: RequestContext,
        kind: SpatialAssistantGovernanceErrorKind,
        detail: String?,
        directInspectDenial: Boolean = false,
    ) {
        synchronized(hubStorageLock) {
            if (!isCurrentSkillDetailLocked(ctx.hubGen, ctx.seq)) return
            state.update { cur ->
                val prev = cur.assistantGovernance
                val activeOk = matchesSkillScopeLocked(cur, ctx.manager, ctx.effectiveManager, ctx.machineId, ctx.startPinnedManagerEpoch)
                val cachedOk = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                if (directInspectDenial && (activeOk || cachedOk)) {
                    // R22-P2-5: Evict retained previous-file inspection content on direct 403/Unsupported/Refused
                    // even when another manager is currently active!
                    return@update cur.copy(
                        assistantGovernance = prev.copy(
                            selectedSkillName = if (activeOk) prev.selectedSkillName else null,
                            selectedSkillSource = if (activeOk) prev.selectedSkillSource else null,
                            selectedSkillFile = if (activeOk) prev.selectedSkillFile else SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY,
                            skillInspection = null,
                            skillInspectionLocallyTruncated = false,
                            skillInspectionLoading = false,
                            skillInspectionError = if (activeOk) kind else null,
                            skillInspectionErrorDetail = if (activeOk) detail else null,
                        ),
                    )
                }
                if (!activeOk) {
                    return@update cur.copy(assistantGovernance = prev.copy(skillInspectionLoading = false))
                }
                cur.copy(
                    assistantGovernance = prev.copy(
                        skillInspectionLoading = false,
                        skillInspectionError = kind,
                        skillInspectionErrorDetail = detail,
                    ),
                )
            }
        }
    }

    /**
     * R23-P1-2: Immediately commits an authoritative `/managers` 403 denial against the shared discovery generation
     * and evicts cached extension trust so cancelling sibling requests never leaves stale trust writable.
     */
    private fun commitDiscoveryForbiddenLocked(ctx: RequestContext): Boolean {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen ||
                state.value.workspaceMode == WorkspaceMode.Unpaired ||
                ctx.seq < lastCommittedExtOwnerSeq
            ) {
                return false
            }
            if (!defaultManagerDiscovery.markDiscoveryForbiddenLocked(ctx.hubGen, ctx.discoverySeq)) {
                return false
            }
            lastCommittedExtOwnerSeq = ctx.seq
            extensionTrustSnapshotVersion++
            extensionTrustAuthoritativeVersion++
            invalidatedExtOwnerBySeq = ctx.seq
            needsExtTrustReconcile = true
            state.update { cur ->
                val prev = cur.assistantGovernance
                cur.copy(
                    assistantGovernance = prev.copy(
                        extensionTrustManagerId = null,
                        extensionTrustOwnerEpoch = 0L,
                        extensionTrusts = emptyList(),
                        extensionTrustDefaultRevision = null,
                        extensionTrustSupportsGrantPatch = false,
                        extensionTrustSupported = true,
                        extensionTrustForbidden = true,
                        extensionTrustSnapshotIncomplete = false,
                        extensionTrustOwnerChecked = false,
                        extensionTrustCheckedDefaultManagerId = null,
                        extensionTrustCheckedOwnerEpoch = 0L,
                        extensionTrustError = null,
                    ),
                )
            }
            return true
        }
    }

    private fun commitDiscoveredExtOwnerLocked(
        ctx: RequestContext,
        discoveredOwner: String?,
        defaultOnline: Boolean = true,
        liveObsSeq: Long = 0L,
    ): Long? {
        var invalidatedParity = false
        val resultAuthVer = synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen ||
                state.value.workspaceMode == WorkspaceMode.Unpaired ||
                ctx.seq < lastCommittedExtOwnerSeq
            ) {
                return@synchronized null
            }
            // P2-2 / R25-P1-1 / R34-P2-3 / R35-P2-4: Never publish or apply online-status / authority mutations from
            // an older discovery response after shared discovery moved away, invalidated, OR parity confirmed live
            // managers under a strictly newer shared observation sequence!
            val accepted = defaultManagerDiscovery.recordLocked(ctx.hubGen, ctx.discoverySeq, discoveredOwner) || (
                !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) &&
                    defaultManagerDiscovery.matchesCurrentOwnerEpochLocked(ctx.hubGen, ctx.discoverySeq, discoveredOwner)
                )
            if (!accepted) return@synchronized null
            lastCommittedExtOwnerSeq = ctx.seq
            val supersededByNewerParity = !defaultOnline &&
                discoveredOwner != null &&
                lastLiveConfirmedManagers?.contains(discoveredOwner) == true &&
                defaultManagerDiscovery.hasNewerLiveManagersConfirmationLocked(ctx.hubGen, liveObsSeq)
            val effectiveOnline = defaultOnline || supersededByNewerParity
            if (!supersededByNewerParity) {
                ownerOnlineByManager[discoveredOwner] = defaultOnline
                if (!defaultOnline) {
                    lastLiveConfirmedManagers = null
                    onInvalidateExtensionsAuthorityLocked()
                    invalidatedParity = true
                }
            }
            val ownerEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
            val prevGov = state.value.assistantGovernance
            if (discoveredOwner == prevGov.extensionTrustManagerId && prevGov.extensionTrustOwnerEpoch == ownerEpoch) {
                return@synchronized null
            }
            // R33-P1-2 / R37-P2-9: On default-manager switch or whenever the newly discovered owner lacks live parity
            // confirmation, invalidate installed-extension authority & generation AND request replacement parity!
            val hadEstablishedOwner = prevGov.extensionTrustOwnerEpoch != 0L || prevGov.extensionTrustManagerId != null
            val ownerAlreadyLiveConfirmed = effectiveOnline &&
                discoveredOwner != null &&
                lastLiveConfirmedManagers?.contains(discoveredOwner) == true
            if ((hadEstablishedOwner && discoveredOwner != prevGov.extensionTrustManagerId) || !ownerAlreadyLiveConfirmed) {
                lastLiveConfirmedManagers = null
                onInvalidateExtensionsAuthorityLocked()
                invalidatedParity = true
            }
            extensionTrustSnapshotVersion++
            extensionTrustAuthoritativeVersion++
            val newAuthVer = extensionTrustAuthoritativeVersion
            invalidatedExtOwnerBySeq = ctx.seq
            state.update { cur ->
                val prev = cur.assistantGovernance
                val hadCachedTrust = prev.loaded || prev.extensionTrusts.isNotEmpty()
                cur.copy(
                    assistantGovernance = prev.copy(
                        extensionTrustManagerId = discoveredOwner,
                        extensionTrustOwnerEpoch = ownerEpoch,
                        extensionTrusts = emptyList(),
                        extensionTrustDefaultRevision = null,
                        extensionTrustSupportsGrantPatch = false,
                        extensionTrustSnapshotIncomplete = false,
                        extensionTrustOwnerChecked = false,
                        extensionTrustCheckedDefaultManagerId = null,
                        extensionTrustCheckedOwnerEpoch = 0L,
                        extensionTrustError = if (hadCachedTrust) SpatialAssistantGovernanceErrorKind.Conflict else prev.extensionTrustError,
                    ),
                )
            }
            newAuthVer
        }
        if (invalidatedParity) {
            onRequestParityRefresh(ctx.hubGen)
        }
        return resultAuthVer
    }

    private fun commitDiscoveredExtSnapshotLocked(
        ctx: RequestContext,
        extFetch: ExtTrustFetch,
        expectedExtAuthVer: Long,
    ): Pair<Boolean, Boolean> {
        if (!extFetch.ownerResolved) return false to false
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen ||
                state.value.workspaceMode == WorkspaceMode.Unpaired ||
                ctx.seq < lastCommittedExtOwnerSeq
            ) {
                return false to false
            }
            val loadedExtSnap = (extFetch.result as? SectionResult.Loaded)?.value
            val snapExtOwner = loadedExtSnap?.managerId ?: extFetch.discoveredOwner
            val snapExtOwnerMutated =
                (extensionTrustWriteEpochs[snapExtOwner] ?: 0L) != (ctx.startExtTrustEpochs[snapExtOwner] ?: 0L)
            // P1-1 / P2-1 / R25-P1-1: Accept when monotonic OR still in the same non-invalidated owner epoch
            // (strictly rejecting stale snapshots after a newer Models/Governance 403 invalidated ownership!).
            val accepted = defaultManagerDiscovery.recordLocked(ctx.hubGen, ctx.discoverySeq, extFetch.discoveredOwner) || (
                !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) &&
                    defaultManagerDiscovery.matchesCurrentOwnerEpochLocked(ctx.hubGen, ctx.discoverySeq, extFetch.discoveredOwner)
                )
            if (!accepted) {
                if (defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) ||
                    defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
                ) {
                    needsExtTrustReconcile = true
                }
                return false to false
            }
            lastCommittedExtOwnerSeq = ctx.seq
            val ownerEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
            val prevGov = state.value.assistantGovernance
            val prevOwner = prevGov.extensionTrustManagerId
            val sameOwnerAndEpoch = extFetch.discoveredOwner == prevOwner && prevGov.extensionTrustOwnerEpoch == ownerEpoch
            // R28-P2-6 / R30-P1-6: If a causally newer direct PUT/PATCH 403 or authoritative snapshot already
            // advanced extensionTrustAuthoritativeVersion on this exact owner/epoch, reject this older GET!
            val authAdvanced = extensionTrustAuthoritativeVersion != expectedExtAuthVer
            val newerCommitted = extFetch.fetchStartSeq <= 0L ||
                (extTrustCommittedFetchStartSeq[snapExtOwner] ?: 0L) > extFetch.fetchStartSeq
            if (sameOwnerAndEpoch && authAdvanced && newerCommitted) {
                invalidatedExtOwnerBySeq = 0L
                needsExtTrustReconcile = true
                return true to false
            }
            // P1-1: Commit definitive same-owner AND cross-owner snapshots independently under the write-epoch fence!
            val isDefinitive = extFetch.result is SectionResult.Loaded ||
                extFetch.result is SectionResult.Unsupported ||
                extFetch.result is SectionResult.Forbidden
            val shouldApply = !sameOwnerAndEpoch ||
                invalidatedExtOwnerBySeq != 0L ||
                isDefinitive
            if (!shouldApply) return true to false
            if (sameOwnerAndEpoch && snapExtOwnerMutated) {
                // P1-1: Merge unmutated extensions (removing deleted rows like Y) while preserving concurrently mutated
                // extensions (like X), AND flag needsExtTrustReconcile so syncScope still reconciles cleanly!
                invalidatedExtOwnerBySeq = 0L
                needsExtTrustReconcile = true
                var committed = false
                if (loadedExtSnap != null && !prevGov.extensionTrustForbidden && prevGov.extensionTrustSupported) {
                    extensionTrustSnapshotVersion++
                    extensionTrustAuthoritativeVersion++
                    recordExtTrustCommittedSeqLocked(snapExtOwner, extFetch.fetchStartSeq)
                    committed = true
                    state.update { cur ->
                        val prev = cur.assistantGovernance
                        if (prev.extensionTrustManagerId != snapExtOwner ||
                            prev.extensionTrustOwnerEpoch != ownerEpoch ||
                            prev.extensionTrustForbidden ||
                            !prev.extensionTrustSupported
                        ) {
                            return@update cur
                        }
                        val cleanSnapItems = loadedExtSnap.items.filterNot {
                            SpatialAssistantGovernanceModel.isUnsetExtensionTrustRow(it, loadedExtSnap.defaultRevision)
                        }
                        val prevById = prev.extensionTrusts.associateBy { it.extension }
                        val snapById = cleanSnapItems.associateBy { it.extension }
                        val merged = ArrayList<SpatialExtensionTrustItem>(cleanSnapItems.size + prev.extensionTrusts.size)
                        for (snapItem in cleanSnapItems) {
                            val idMutated = (extensionTrustWriteEpochsById[snapExtOwner to snapItem.extension] ?: 0L) !=
                                (ctx.startExtTrustIdEpochs[snapExtOwner to snapItem.extension] ?: 0L)
                            if (idMutated) {
                                // R17 P1-1: Preserve concurrent eviction (absent in prevById) instead of restoring stale snapItem!
                                prevById[snapItem.extension]?.let { merged += it }
                            } else {
                                merged += snapItem
                            }
                        }
                        for (prevItem in prev.extensionTrusts) {
                            if (prevItem.extension !in snapById) {
                                val idMutated = (extensionTrustWriteEpochsById[snapExtOwner to prevItem.extension] ?: 0L) !=
                                    (ctx.startExtTrustIdEpochs[snapExtOwner to prevItem.extension] ?: 0L)
                                if (idMutated) merged += prevItem
                            }
                        }
                        cur.copy(
                            assistantGovernance = prev.copy(
                                extensionTrusts = merged.sortedBy { it.extension },
                                extensionTrustDefaultRevision = loadedExtSnap.defaultRevision,
                                extensionTrustSupportsGrantPatch = loadedExtSnap.supportsGrantPatch,
                                extensionTrustSupported = true,
                                extensionTrustForbidden = false,
                                // R17 P1-1: Keep incomplete=true when a concurrent removal/incomplete state occurred
                                // until a clean post-removal snapshot (!snapExtOwnerMutated) commits!
                                extensionTrustSnapshotIncomplete = prev.extensionTrustSnapshotIncomplete,
                                extensionTrustOwnerChecked = true,
                                extensionTrustCheckedDefaultManagerId = snapExtOwner,
                                extensionTrustCheckedOwnerEpoch = ownerEpoch,
                                extensionTrustError = null,
                            ),
                        )
                    }
                } else if (extFetch.result is SectionResult.Forbidden ||
                    extFetch.result is SectionResult.Unsupported ||
                    (extFetch.result is SectionResult.Loaded && loadedExtSnap == null)
                ) {
                    // R18-P1-1 / R27-P2-4: Preserve definitive Forbidden / Unsupported / Loaded(null) access restrictions
                    // independently from row-level write merging WITHOUT letting a stale non-null Loaded snapshot fall
                    // through and overwrite Forbidden with Unsupported!
                    val isForbidden = extFetch.result is SectionResult.Forbidden
                    val isUnsupported = extFetch.result is SectionResult.Unsupported ||
                        (extFetch.result is SectionResult.Loaded && loadedExtSnap == null)
                    extensionTrustSnapshotVersion++
                    extensionTrustAuthoritativeVersion++
                    recordExtTrustCommittedSeqLocked(snapExtOwner, extFetch.fetchStartSeq)
                    committed = true
                    state.update { cur ->
                        val prev = cur.assistantGovernance
                        if (prev.extensionTrustManagerId != snapExtOwner || prev.extensionTrustOwnerEpoch != ownerEpoch) {
                            return@update cur
                        }
                        cur.copy(
                            assistantGovernance = prev.copy(
                                extensionTrusts = emptyList(),
                                extensionTrustDefaultRevision = null,
                                extensionTrustSupportsGrantPatch = false,
                                extensionTrustSupported = !isUnsupported,
                                extensionTrustForbidden = isForbidden,
                                extensionTrustSnapshotIncomplete = true,
                                extensionTrustOwnerChecked = true,
                                extensionTrustCheckedDefaultManagerId = snapExtOwner,
                                extensionTrustCheckedOwnerEpoch = ownerEpoch,
                                extensionTrustError = null,
                            ),
                        )
                    }
                }
                return true to committed
            }
            val extOpAdvancedSinceFetch = extensionOpEventSeq != extFetch.startExtOpEventSeq
            if (extOpAdvancedSinceFetch) {
                needsExtTrustReconcile = true
            }
            if (isDefinitive && !snapExtOwnerMutated && !extOpAdvancedSinceFetch) {
                invalidatedExtOwnerBySeq = 0L
                needsExtTrustReconcile = false
            }
            applyDiscoveredExtTrustOwnerLocked(
                extFetch = extFetch,
                loadedExtSnap = loadedExtSnap,
                snapExtOwnerMutated = snapExtOwnerMutated || extOpAdvancedSinceFetch,
                ownerEpoch = ownerEpoch,
                forceForSameOwner = true,
            )
            return true to isDefinitive
        }
    }

    private fun applyDiscoveredExtTrustOwnerLocked(
        extFetch: ExtTrustFetch,
        loadedExtSnap: SpatialExtensionTrustSnapshot?,
        snapExtOwnerMutated: Boolean,
        ownerEpoch: Long,
        forceForSameOwner: Boolean = false,
    ) {
        if (!extFetch.ownerResolved) return
        val prevGov = state.value.assistantGovernance
        if (!forceForSameOwner &&
            extFetch.discoveredOwner == prevGov.extensionTrustManagerId &&
            prevGov.extensionTrustOwnerEpoch == ownerEpoch
        ) {
            return
        }
        val isDefinitive = extFetch.result is SectionResult.Loaded ||
            extFetch.result is SectionResult.Unsupported ||
            extFetch.result is SectionResult.Forbidden
        if (isDefinitive) {
            extensionTrustSnapshotVersion++
            extensionTrustAuthoritativeVersion++
            recordExtTrustCommittedSeqLocked(loadedExtSnap?.managerId ?: extFetch.discoveredOwner, extFetch.fetchStartSeq)
        }
        state.update { cur ->
            val prev = cur.assistantGovernance
            if (loadedExtSnap != null && !snapExtOwnerMutated) {
                cur.copy(
                    assistantGovernance = prev.copy(
                        extensionTrustManagerId = loadedExtSnap.managerId,
                        extensionTrustOwnerEpoch = ownerEpoch,
                        extensionTrusts = loadedExtSnap.items.filterNot {
                            SpatialAssistantGovernanceModel.isUnsetExtensionTrustRow(it, loadedExtSnap.defaultRevision)
                        },
                        extensionTrustDefaultRevision = loadedExtSnap.defaultRevision,
                        extensionTrustSupportsGrantPatch = loadedExtSnap.supportsGrantPatch,
                        extensionTrustSupported = true,
                        extensionTrustForbidden = false,
                        extensionTrustSnapshotIncomplete = false,
                        extensionTrustOwnerChecked = true,
                        extensionTrustCheckedDefaultManagerId = loadedExtSnap.managerId,
                        extensionTrustCheckedOwnerEpoch = ownerEpoch,
                        extensionTrustError = null,
                    ),
                )
            } else {
                // P2-3: Loaded(null) represents an ordinary 404/405 unsupported snapshot (NOT Conflict)!
                val isUnsupported = extFetch.result is SectionResult.Unsupported ||
                    (extFetch.result is SectionResult.Loaded && loadedExtSnap == null)
                val isForbidden = extFetch.result is SectionResult.Forbidden
                val isDefinitiveNonLoaded = isUnsupported || isForbidden
                cur.copy(
                    assistantGovernance = prev.copy(
                        extensionTrustManagerId = extFetch.discoveredOwner,
                        extensionTrustOwnerEpoch = ownerEpoch,
                        extensionTrusts = emptyList(),
                        extensionTrustDefaultRevision = null,
                        extensionTrustSupportsGrantPatch = false,
                        extensionTrustSupported = !isUnsupported,
                        extensionTrustForbidden = isForbidden,
                        extensionTrustSnapshotIncomplete = isDefinitiveNonLoaded && snapExtOwnerMutated,
                        extensionTrustOwnerChecked = isDefinitiveNonLoaded,
                        extensionTrustCheckedDefaultManagerId = if (isDefinitiveNonLoaded) extFetch.discoveredOwner else null,
                        extensionTrustCheckedOwnerEpoch = if (isDefinitiveNonLoaded) ownerEpoch else 0L,
                        extensionTrustError = when (val r = extFetch.result) {
                            is SectionResult.Failed -> SpatialAssistantGovernanceModel.classifyError(r.error).first
                            is SectionResult.Refused -> SpatialAssistantGovernanceErrorKind.Refused
                            is SectionResult.Unsupported, SectionResult.Forbidden -> null
                            is SectionResult.Loaded -> if (loadedExtSnap == null) null else SpatialAssistantGovernanceErrorKind.Conflict
                        },
                    ),
                )
            }
        }
    }

    private fun clearRefreshLoadingLocked() {
        hasInFlightRefresh = false
        inFlightRefreshManager = null
        inFlightRefreshSessionKey = null
        inFlightRefreshDiscoverySeq = 0L
        inFlightRefreshManagerEpoch = 0L
        inFlightRefreshSessionEpoch = 0L
        state.update { cur ->
            if (cur.assistantGovernance.loading) {
                cur.copy(assistantGovernance = cur.assistantGovernance.copy(loading = false))
            } else {
                cur
            }
        }
    }

    private fun cancelSkillDetailLocked() {
        skillDetailSeq++
        skillDetailJob?.cancel()
        skillDetailJob = null
    }

    private fun bumpManagerEpochLocked(manager: String?): Long {
        val next = (managerWriteEpochs[manager] ?: 0L) + 1L
        managerWriteEpochs[manager] = next
        return next
    }

    private fun bumpSessionEpochLocked(manager: String?, key: SessionKey?): Long {
        if (key == null) return 0L
        val scope = manager to key
        val next = (sessionWriteEpochs[scope] ?: 0L) + 1L
        sessionWriteEpochs[scope] = next
        return next
    }

    private fun bumpExtensionTrustEpochLocked(owner: String?, extensionId: String? = null): Long {
        val next = (extensionTrustWriteEpochs[owner] ?: 0L) + 1L
        extensionTrustWriteEpochs[owner] = next
        if (extensionId != null) {
            val key = owner to extensionId
            extensionTrustWriteEpochsById[key] = (extensionTrustWriteEpochsById[key] ?: 0L) + 1L
        }
        return next
    }

    private fun bumpSkillsVerifyEpochLocked(manager: String?, detailSeq: Long = 0L): Long {
        val next = (skillsVerifyEpochs[manager] ?: 0L) + 1L
        skillsVerifyEpochs[manager] = next
        if (detailSeq > 0L) {
            skillsVerifyCommittedDetailSeq[manager] = maxOf(skillsVerifyCommittedDetailSeq[manager] ?: 0L, detailSeq)
        }
        return next
    }

    private fun bumpStandingSnapshotVersionLocked(manager: String?): Long {
        val next = (standingSnapshotVersions[manager] ?: 0L) + 1L
        standingSnapshotVersions[manager] = next
        return next
    }

    private fun nextStandingFetchStartSeqLocked(): Long {
        standingFetchStartSeq++
        return standingFetchStartSeq
    }

    private fun recordStandingCommittedSeqLocked(manager: String?, fetchStartSeq: Long) {
        if (fetchStartSeq <= 0L) return
        val prev = standingCommittedFetchStartSeq[manager] ?: 0L
        if (fetchStartSeq > prev) {
            standingCommittedFetchStartSeq[manager] = fetchStartSeq
        }
    }

    private fun recordStandingCommittedRevisionLocked(manager: String?, revision: Long) {
        val prev = standingCommittedRevision[manager]
        if (prev == null || revision > prev) {
            standingCommittedRevision[manager] = revision
        }
    }

    private fun bumpSkillsSnapshotVersionLocked(manager: String?): Long {
        val next = (skillsSnapshotVersions[manager] ?: 0L) + 1L
        skillsSnapshotVersions[manager] = next
        return next
    }

    private fun nextSkillsFetchStartSeqLocked(): Long {
        skillsFetchStartSeq++
        return skillsFetchStartSeq
    }

    private fun recordSkillsCommittedSeqLocked(manager: String?, fetchStartSeq: Long) {
        if (fetchStartSeq <= 0L) return
        val prev = skillsCommittedFetchStartSeq[manager] ?: 0L
        if (fetchStartSeq > prev) {
            skillsCommittedFetchStartSeq[manager] = fetchStartSeq
        }
    }

    private fun bumpStandingDeniedVersionLocked(manager: String?): Long {
        val next = (standingDeniedVersions[manager] ?: 0L) + 1L
        standingDeniedVersions[manager] = next
        return next
    }

    private fun bumpOutboundSnapshotVersionLocked(manager: String?): Long {
        val next = (outboundSnapshotVersions[manager] ?: 0L) + 1L
        outboundSnapshotVersions[manager] = next
        return next
    }

    private fun nextOutboundFetchStartSeqLocked(): Long {
        outboundFetchStartSeq++
        return outboundFetchStartSeq
    }

    private fun recordOutboundCommittedSeqLocked(manager: String?, fetchStartSeq: Long) {
        if (fetchStartSeq <= 0L) return
        val prev = outboundCommittedFetchStartSeq[manager] ?: 0L
        if (fetchStartSeq > prev) {
            outboundCommittedFetchStartSeq[manager] = fetchStartSeq
        }
    }

    private fun bumpAlwaysSnapshotVersionLocked(manager: String?, key: SessionKey): Long {
        val scope = manager to key
        val next = (alwaysSnapshotVersions[scope] ?: 0L) + 1L
        alwaysSnapshotVersions[scope] = next
        return next
    }

    private fun nextAlwaysFetchStartSeqLocked(): Long {
        alwaysFetchStartSeq++
        return alwaysFetchStartSeq
    }

    private fun recordAlwaysCommittedSeqLocked(manager: String?, key: SessionKey, fetchStartSeq: Long) {
        if (fetchStartSeq <= 0L) return
        val scope = manager to key
        val prev = alwaysCommittedFetchStartSeq[scope] ?: 0L
        if (fetchStartSeq > prev) {
            alwaysCommittedFetchStartSeq[scope] = fetchStartSeq
        }
    }

    private fun bumpTaskTrustSnapshotVersionLocked(manager: String?): Long {
        val next = (taskTrustSnapshotVersions[manager] ?: 0L) + 1L
        taskTrustSnapshotVersions[manager] = next
        return next
    }

    private fun nextTaskTrustFetchStartSeqLocked(): Long {
        taskTrustFetchStartSeq++
        return taskTrustFetchStartSeq
    }

    private fun recordTaskTrustCommittedSeqLocked(manager: String?, fetchStartSeq: Long) {
        if (fetchStartSeq <= 0L) return
        val prev = taskTrustCommittedFetchStartSeq[manager] ?: 0L
        if (fetchStartSeq > prev) {
            taskTrustCommittedFetchStartSeq[manager] = fetchStartSeq
        }
    }

    private fun nextExtTrustFetchStartSeqLocked(): Long {
        extTrustFetchStartSeq++
        return extTrustFetchStartSeq
    }

    private fun recordExtTrustCommittedSeqLocked(owner: String?, fetchStartSeq: Long) {
        if (fetchStartSeq <= 0L) return
        val prev = extTrustCommittedFetchStartSeq[owner] ?: 0L
        if (fetchStartSeq > prev) {
            extTrustCommittedFetchStartSeq[owner] = fetchStartSeq
        }
    }

    private fun bumpConvCategorySnapshotVersionLocked(manager: String?, key: SessionKey): Long {
        val scope = manager to key
        val next = (convCategorySnapshotVersions[scope] ?: 0L) + 1L
        convCategorySnapshotVersions[scope] = next
        return next
    }

    private fun nextConvCatFetchStartSeqLocked(): Long {
        convCatFetchStartSeq++
        return convCatFetchStartSeq
    }

    private fun recordConvCatCommittedSeqLocked(manager: String?, key: SessionKey, fetchStartSeq: Long) {
        if (fetchStartSeq <= 0L) return
        val scope = manager to key
        val prev = convCatCommittedFetchStartSeq[scope] ?: 0L
        if (fetchStartSeq > prev) {
            convCatCommittedFetchStartSeq[scope] = fetchStartSeq
        }
    }

    /**
     * R19-P1-1 / R26-P1-4 / R31-P1-2 / R31-P2-5: Commits any unsuperseded definitive Forbidden / Unsupported section
     * restrictions from [bundle] before an overlapping-write early return discards row updates!
     */
    private fun applyDefinitiveSectionRestrictionsLocked(
        bundle: RefreshBundle,
        effectiveManager: String?,
        sameSession: Boolean,
        sessionKey: SessionKey? = null,
        alwaysSuperseded: Boolean = false,
        standingSuperseded: Boolean = false,
        taskTrustSuperseded: Boolean = false,
        outboundSuperseded: Boolean = false,
        convCatsSuperseded: Boolean = false,
        skillsSuperseded: Boolean = false,
        standingFetchStartSeq: Long = 0L,
        outboundFetchStartSeq: Long = 0L,
        alwaysFetchStartSeq: Long = 0L,
        taskTrustFetchStartSeq: Long = 0L,
        convCatFetchStartSeq: Long = 0L,
        skillsFetchStartSeq: Long = 0L,
    ) {
        val standingRestrict = !standingSuperseded &&
            (bundle.standing is SectionResult.Forbidden || bundle.standing is SectionResult.Unsupported)
        val taskTrustRestrict = !taskTrustSuperseded &&
            (bundle.taskTrust is SectionResult.Forbidden || bundle.taskTrust is SectionResult.Unsupported)
        val outboundRestrict = !outboundSuperseded &&
            (bundle.outbound is SectionResult.Forbidden || bundle.outbound is SectionResult.Unsupported)
        val skillsRestrict = !skillsSuperseded &&
            (bundle.skills is SectionResult.Forbidden || bundle.skills is SectionResult.Unsupported)
        val alwaysRestrict = !alwaysSuperseded && sameSession &&
            (bundle.alwaysGrants is SectionResult.Forbidden || bundle.alwaysGrants is SectionResult.Unsupported)
        val convCatsRestrict = !convCatsSuperseded && sameSession &&
            (bundle.conversationCategories is SectionResult.Forbidden || bundle.conversationCategories is SectionResult.Unsupported)
        if (!standingRestrict && !taskTrustRestrict && !outboundRestrict && !skillsRestrict && !alwaysRestrict && !convCatsRestrict) {
            return
        }
        if (skillsRestrict) {
            cancelSkillDetailLocked()
            bumpSkillsSnapshotVersionLocked(effectiveManager)
            recordSkillsCommittedSeqLocked(effectiveManager, skillsFetchStartSeq)
        }
        if (alwaysRestrict && sessionKey != null) {
            bumpAlwaysSnapshotVersionLocked(effectiveManager, sessionKey)
            recordAlwaysCommittedSeqLocked(effectiveManager, sessionKey, alwaysFetchStartSeq)
            unverifiedRevokedAlwaysGrants.remove(effectiveManager to sessionKey)
        }
        if (standingRestrict) {
            bumpStandingSnapshotVersionLocked(effectiveManager)
            recordStandingCommittedSeqLocked(effectiveManager, standingFetchStartSeq)
            bumpStandingDeniedVersionLocked(effectiveManager)
            standingDeniedAsForbidden[effectiveManager] = bundle.standing is SectionResult.Forbidden
            unverifiedRevokedStandingIds.remove(effectiveManager)
        }
        if (taskTrustRestrict) {
            bumpTaskTrustSnapshotVersionLocked(effectiveManager)
            recordTaskTrustCommittedSeqLocked(effectiveManager, taskTrustFetchStartSeq)
            unverifiedRevokedTaskTrustKeys.remove(effectiveManager)
        }
        if (outboundRestrict) {
            bumpOutboundSnapshotVersionLocked(effectiveManager)
            recordOutboundCommittedSeqLocked(effectiveManager, outboundFetchStartSeq)
            outboundDeniedAsForbidden[effectiveManager] = bundle.outbound is SectionResult.Forbidden
        }
        if (convCatsRestrict && sessionKey != null) {
            bumpConvCategorySnapshotVersionLocked(effectiveManager, sessionKey)
            recordConvCatCommittedSeqLocked(effectiveManager, sessionKey, convCatFetchStartSeq)
        }
        state.update { cur ->
            val prev = cur.assistantGovernance
            cur.copy(
                assistantGovernance = prev.copy(
                    alwaysGrants = if (alwaysRestrict) emptyList() else prev.alwaysGrants,
                    alwaysGrantsSupported = if (alwaysRestrict) bundle.alwaysGrants is SectionResult.Forbidden else prev.alwaysGrantsSupported,
                    alwaysGrantsForbidden = if (alwaysRestrict) bundle.alwaysGrants is SectionResult.Forbidden else prev.alwaysGrantsForbidden,
                    alwaysGrantsError = if (alwaysRestrict) null else prev.alwaysGrantsError,
                    alwaysGrantResetRetryHash = if (alwaysRestrict) null else prev.alwaysGrantResetRetryHash,
                    standingList = if (standingRestrict) StandingAuthorizationList() else prev.standingList,
                    standingSupported = if (standingRestrict) bundle.standing is SectionResult.Forbidden else prev.standingSupported,
                    standingForbidden = if (standingRestrict) bundle.standing is SectionResult.Forbidden else prev.standingForbidden,
                    standingError = if (standingRestrict) null else prev.standingError,
                    taskTrust = if (taskTrustRestrict) emptyList() else prev.taskTrust,
                    taskTrustSupported = if (taskTrustRestrict) bundle.taskTrust is SectionResult.Forbidden else prev.taskTrustSupported,
                    taskTrustForbidden = if (taskTrustRestrict) bundle.taskTrust is SectionResult.Forbidden else prev.taskTrustForbidden,
                    taskTrustError = if (taskTrustRestrict) null else prev.taskTrustError,
                    outbound = if (outboundRestrict) null else prev.outbound,
                    outboundApprovalStatus = if (outboundRestrict) null else prev.outboundApprovalStatus,
                    // R20-P2-1 / R22-P1-6: Keep concrete-manager unverifiedOutboundManagers intact across Forbidden/Unsupported!
                    outboundStateUnverified = if (outboundRestrict) (effectiveManager in unverifiedOutboundManagers) else prev.outboundStateUnverified,
                    outboundSupported = if (outboundRestrict) bundle.outbound is SectionResult.Forbidden else prev.outboundSupported,
                    outboundForbidden = if (outboundRestrict) bundle.outbound is SectionResult.Forbidden else prev.outboundForbidden,
                    outboundError = if (outboundRestrict) null else prev.outboundError,
                    conversationCategories = if (convCatsRestrict) null else prev.conversationCategories,
                    conversationCategoriesSupported = if (convCatsRestrict) bundle.conversationCategories is SectionResult.Forbidden else prev.conversationCategoriesSupported,
                    conversationCategoriesForbidden = if (convCatsRestrict) bundle.conversationCategories is SectionResult.Forbidden else prev.conversationCategoriesForbidden,
                    conversationCategoriesError = if (convCatsRestrict) null else prev.conversationCategoriesError,
                    skills = if (skillsRestrict) null else prev.skills,
                    skillsSupported = if (skillsRestrict) bundle.skills is SectionResult.Forbidden else prev.skillsSupported,
                    skillsForbidden = if (skillsRestrict) bundle.skills is SectionResult.Forbidden else prev.skillsForbidden,
                    skillsUnavailableReason = if (skillsRestrict) null else prev.skillsUnavailableReason,
                    skillsError = if (skillsRestrict) null else prev.skillsError,
                    selectedSkillName = if (skillsRestrict) null else prev.selectedSkillName,
                    selectedSkillSource = if (skillsRestrict) null else prev.selectedSkillSource,
                    skillInspection = if (skillsRestrict) null else prev.skillInspection,
                    skillInspectionLoading = if (skillsRestrict) false else prev.skillInspectionLoading,
                    skillInspectionError = if (skillsRestrict) null else prev.skillInspectionError,
                    skillInspectionErrorDetail = if (skillsRestrict) null else prev.skillInspectionErrorDetail,
                ),
            )
        }
    }

    /**
     * R43-P1-1: Records a completed same-scope AlwaysGrants GET result immediately upon wire completion (even while
     * sibling refresh sections like Skills or Standing are still in flight) so an older revoke/reset preflight can
     * never delete a replacement grant G2 that the client has already received!
     */
    private fun recordImmediateAlwaysGrantsObservation(
        ctx: RequestContext,
        effectiveManager: String?,
        key: SessionKey,
        alwaysStartSnapVer: Long,
        alwaysFetchStartSeq: Long,
        grants: List<AlwaysGrant>,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen) return
            val sharedObserved = defaultManagerDiscovery.hasObservedLocked(ctx.hubGen)
            val sharedInvalidated = defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
            val defaultMatchesShared = ctx.manager != null || (
                !sharedInvalidated && (
                    !sharedObserved ||
                        defaultManagerDiscovery.matchesCurrentOwnerEpochLocked(ctx.hubGen, ctx.discoverySeq, effectiveManager)
                    )
                )
            if (!defaultMatchesShared) return
            val scopeKey = effectiveManager to key
            val curSnap = alwaysSnapshotVersions[scopeKey] ?: 0L
            val snapAdvanced = curSnap != alwaysStartSnapVer
            val newerCommitted = alwaysFetchStartSeq <= 0L ||
                (alwaysCommittedFetchStartSeq[scopeKey] ?: 0L) > alwaysFetchStartSeq
            if (snapAdvanced && newerCommitted) return
            val existing = latestObservedAlwaysGrants[scopeKey]
            if (existing == null || existing.observedAtSnapVersion != curSnap || alwaysFetchStartSeq >= existing.fetchStartSeq) {
                latestObservedAlwaysGrants[scopeKey] = ObservedAlwaysGrantsSnapshot(
                    fetchStartSeq = alwaysFetchStartSeq,
                    observedAtSnapVersion = curSnap,
                    grants = grants,
                )
            }
            recordObservedAlwaysGrantsForResetLocked(
                RestartWarningScope(ctx.hubGen, effectiveManager, key),
                grants,
            )
        }
    }

    /**
     * R21-P1-1 / R22-P1-4: Commits a definitive Forbidden / Unsupported restriction as soon as an individual refresh section
     * completes, matching manager-wide sections by concrete manager identity (handling explicit/default aliases)
     * independently of sibling completion and `loaded`!
     */
    private fun commitImmediateSectionRestrictionIfNeeded(
        ctx: RequestContext,
        effectiveManager: String?,
        section: GovernanceSection,
        result: SectionResult<*>,
        standingStartSnapVer: Long? = null,
        standingFetchStartSeq: Long = 0L,
        outboundStartSnapVer: Long? = null,
        outboundFetchStartSeq: Long = 0L,
        alwaysStartSnapVer: Long? = null,
        alwaysFetchStartSeq: Long = 0L,
        taskTrustStartSnapVer: Long? = null,
        taskTrustFetchStartSeq: Long = 0L,
        convCatStartSnapVer: Long? = null,
        convCatFetchStartSeq: Long = 0L,
        skillsStartSnapVer: Long? = null,
        skillsFetchStartSeq: Long = 0L,
    ): Long? {
        if (result !is SectionResult.Forbidden && result !is SectionResult.Unsupported) return null
        val isForbidden = result is SectionResult.Forbidden
        return synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen) return@synchronized null
            val sharedObserved = defaultManagerDiscovery.hasObservedLocked(ctx.hubGen)
            val sharedInvalidated = defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
            val sharedEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
            val defaultMatchesShared = ctx.manager != null || (
                !sharedInvalidated && (
                    !sharedObserved ||
                        defaultManagerDiscovery.matchesCurrentOwnerEpochLocked(ctx.hubGen, ctx.discoverySeq, effectiveManager)
                    )
                )
            if (!defaultMatchesShared) return@synchronized null
            // R24-P1-3 / R24-P1-4 / R26-P1-4 / R27-P2-3 / R28-P1-1 / R28-P2-5 / R29-P1-1 / R29-P1-5 / R31-P1-2 / R31-P2-5:
            // Fence immediate restrictions across ALL five versioned sections by their dispatch-time snapshot version
            // and causal fetch-start seq so a cancelled older GET never overwrites a newer accessible snapshot!
            when (section) {
                GovernanceSection.AlwaysGrants -> {
                    val key = ctx.activeSession?.key
                    if (key != null) {
                        val startAlwaysVer = alwaysStartSnapVer ?: (alwaysSnapshotVersions[effectiveManager to key] ?: 0L)
                        val snapAdvanced = (alwaysSnapshotVersions[effectiveManager to key] ?: 0L) != startAlwaysVer
                        val newerCommitted = alwaysFetchStartSeq <= 0L ||
                            (alwaysCommittedFetchStartSeq[effectiveManager to key] ?: 0L) > alwaysFetchStartSeq
                        if (snapAdvanced && newerCommitted) {
                            return@synchronized null
                        }
                    }
                }
                GovernanceSection.Standing -> {
                    val startStandVer = standingStartSnapVer ?: (ctx.startStandingSnapshotVersions[effectiveManager] ?: 0L)
                    val snapAdvanced = (standingSnapshotVersions[effectiveManager] ?: 0L) != startStandVer
                    val newerCommitted = standingFetchStartSeq <= 0L ||
                        (standingCommittedFetchStartSeq[effectiveManager] ?: 0L) > standingFetchStartSeq
                    if (snapAdvanced && newerCommitted) {
                        return@synchronized null
                    }
                }
                GovernanceSection.TaskTrust -> {
                    val startTaskVer = taskTrustStartSnapVer ?: (taskTrustSnapshotVersions[effectiveManager] ?: 0L)
                    val snapAdvanced = (taskTrustSnapshotVersions[effectiveManager] ?: 0L) != startTaskVer
                    val newerCommitted = taskTrustFetchStartSeq <= 0L ||
                        (taskTrustCommittedFetchStartSeq[effectiveManager] ?: 0L) > taskTrustFetchStartSeq
                    if (snapAdvanced && newerCommitted) {
                        return@synchronized null
                    }
                }
                GovernanceSection.Outbound -> {
                    val startOutVer = outboundStartSnapVer ?: (ctx.startOutboundSnapshotVersions[effectiveManager] ?: 0L)
                    val snapAdvanced = (outboundSnapshotVersions[effectiveManager] ?: 0L) != startOutVer
                    val newerCommitted = outboundFetchStartSeq <= 0L ||
                        (outboundCommittedFetchStartSeq[effectiveManager] ?: 0L) > outboundFetchStartSeq
                    if (snapAdvanced && newerCommitted) {
                        return@synchronized null
                    }
                }
                GovernanceSection.ConversationCategories -> {
                    val key = ctx.activeSession?.key
                    if (key != null) {
                        val startCatVer = convCatStartSnapVer ?: (ctx.startConvCatSnapshotVersions[effectiveManager to key] ?: 0L)
                        val snapAdvanced = (convCategorySnapshotVersions[effectiveManager to key] ?: 0L) != startCatVer
                        val newerCommitted = convCatFetchStartSeq <= 0L ||
                            (convCatCommittedFetchStartSeq[effectiveManager to key] ?: 0L) > convCatFetchStartSeq
                        if (snapAdvanced && newerCommitted) {
                            return@synchronized null
                        }
                    }
                }
                GovernanceSection.Skills -> {
                    val startSkillsVer = skillsStartSnapVer ?: (skillsSnapshotVersions[effectiveManager] ?: 0L)
                    val snapAdvanced = (skillsSnapshotVersions[effectiveManager] ?: 0L) != startSkillsVer
                    val newerCommitted = skillsFetchStartSeq <= 0L ||
                        (skillsCommittedFetchStartSeq[effectiveManager] ?: 0L) > skillsFetchStartSeq
                    if (snapAdvanced && newerCommitted) {
                        return@synchronized null
                    }
                }
            }
            val preCacheSelfBump: Long? = when (section) {
                GovernanceSection.AlwaysGrants -> {
                    ctx.activeSession?.key?.let {
                        recordAlwaysCommittedSeqLocked(effectiveManager, it, alwaysFetchStartSeq)
                        unverifiedRevokedAlwaysGrants.remove(effectiveManager to it)
                        bumpAlwaysSnapshotVersionLocked(effectiveManager, it)
                    }
                }
                GovernanceSection.Standing -> {
                    val newSnapVer = bumpStandingSnapshotVersionLocked(effectiveManager)
                    recordStandingCommittedSeqLocked(effectiveManager, standingFetchStartSeq)
                    standingDeniedAsForbidden[effectiveManager] = isForbidden
                    bumpStandingDeniedVersionLocked(effectiveManager)
                    unverifiedRevokedStandingIds.remove(effectiveManager)
                    newSnapVer
                }
                GovernanceSection.TaskTrust -> {
                    recordTaskTrustCommittedSeqLocked(effectiveManager, taskTrustFetchStartSeq)
                    unverifiedRevokedTaskTrustKeys.remove(effectiveManager)
                    bumpTaskTrustSnapshotVersionLocked(effectiveManager)
                }
                GovernanceSection.Outbound -> {
                    outboundDeniedAsForbidden[effectiveManager] = isForbidden
                    recordOutboundCommittedSeqLocked(effectiveManager, outboundFetchStartSeq)
                    bumpOutboundSnapshotVersionLocked(effectiveManager)
                }
                GovernanceSection.ConversationCategories -> {
                    ctx.activeSession?.key?.let {
                        recordConvCatCommittedSeqLocked(effectiveManager, it, convCatFetchStartSeq)
                        bumpConvCategorySnapshotVersionLocked(effectiveManager, it)
                    }
                }
                GovernanceSection.Skills -> {
                    recordSkillsCommittedSeqLocked(effectiveManager, skillsFetchStartSeq)
                    bumpSkillsSnapshotVersionLocked(effectiveManager)
                }
            }
            val pinnedEpoch = if (ctx.manager == null) sharedEpoch else 0L
            val cur = state.value
            val prev = cur.assistantGovernance
            if (!matchesCachedConcreteManagerLocked(cur, ctx.manager, effectiveManager, pinnedEpoch)) {
                return@synchronized preCacheSelfBump
            }
            val isSessionSec = section == GovernanceSection.AlwaysGrants || section == GovernanceSection.ConversationCategories
            if (isSessionSec && prev.loadedSessionKey != ctx.activeSession?.key) return@synchronized preCacheSelfBump
            if (isSessionSec) {
                loadedSessionEpoch = -1L
            } else {
                loadedManagerEpoch = -1L
            }
            val selfBump: Long? = when (section) {
                GovernanceSection.Skills -> {
                    cancelSkillDetailLocked()
                    bumpSkillsVerifyEpochLocked(effectiveManager)
                }
                GovernanceSection.AlwaysGrants,
                GovernanceSection.Standing,
                GovernanceSection.TaskTrust,
                GovernanceSection.Outbound,
                GovernanceSection.ConversationCategories -> preCacheSelfBump
            }
            state.update { s ->
                val g = s.assistantGovernance
                val nextGov = when (section) {
                    GovernanceSection.AlwaysGrants -> g.copy(
                        alwaysGrants = emptyList(),
                        alwaysGrantsSupported = isForbidden,
                        alwaysGrantsForbidden = isForbidden,
                        alwaysGrantsError = null,
                        alwaysGrantResetRetryHash = null,
                    )
                    GovernanceSection.Standing -> g.copy(
                        standingList = StandingAuthorizationList(),
                        standingSupported = isForbidden,
                        standingForbidden = isForbidden,
                        standingError = null,
                    )
                    GovernanceSection.TaskTrust -> g.copy(
                        taskTrust = emptyList(),
                        taskTrustSupported = isForbidden,
                        taskTrustForbidden = isForbidden,
                        taskTrustError = null,
                    )
                    GovernanceSection.Outbound -> g.copy(
                        outbound = null,
                        outboundApprovalStatus = null,
                        outboundStateUnverified = effectiveManager in unverifiedOutboundManagers,
                        outboundSupported = isForbidden,
                        outboundForbidden = isForbidden,
                        outboundError = null,
                    )
                    GovernanceSection.ConversationCategories -> g.copy(
                        conversationCategories = null,
                        conversationCategoriesSupported = isForbidden,
                        conversationCategoriesForbidden = isForbidden,
                        conversationCategoriesError = null,
                    )
                    GovernanceSection.Skills -> g.copy(
                        skills = null,
                        skillsSupported = isForbidden,
                        skillsForbidden = isForbidden,
                        skillsUnavailableReason = null,
                        skillsError = null,
                        selectedSkillName = null,
                        selectedSkillSource = null,
                        skillInspection = null,
                        skillInspectionLoading = false,
                        skillInspectionError = null,
                        skillInspectionErrorDetail = null,
                    )
                }
                s.copy(assistantGovernance = nextGov)
            }
            selfBump
        }
    }

    private fun recordOutboundUnverifiedLocked(effectiveManager: String?) {
        // R21-P2-1 / R22-P1-6: Never silently evict unverified outbound reconciliation markers; key by concrete
        // effectiveManager so same-owner rediscovery never loses them, and clear ONLY on authoritative Loaded or clearLocked()!
        unverifiedOutboundManagers.add(effectiveManager)
    }

    private fun recordRestartWarningLocked(scope: RestartWarningScope, delivered: Boolean) {
        // R22-P1-6: Retain unacknowledged restart-required warnings without silent eviction until acknowledged or hub reset!
        activeRestartWarnings.remove(scope)
        activeRestartWarnings.add(scope)
        if (delivered) {
            undeliveredRestartWarnings.remove(scope)
        } else {
            undeliveredRestartWarnings.remove(scope)
            undeliveredRestartWarnings.add(scope)
        }
    }

    private fun recordConsumedApprovalLocked(approvalId: String, manager: String?) {
        val key = manager to approvalId
        consumedApprovalIds.remove(key)
        consumedApprovalIds.add(key)
        while (consumedApprovalIds.size > 64) {
            val eldest = consumedApprovalIds.firstOrNull() ?: break
            consumedApprovalIds.remove(eldest)
        }
    }

    private fun stripConsumedApprovalIdLocked(
        outbound: OutboundMessagesState?,
        manager: String?,
    ): OutboundMessagesState? {
        val id = outbound?.approvalId?.takeIf(String::isNotBlank) ?: return outbound
        return if ((manager to id) in consumedApprovalIds) {
            outbound.copy(approvalId = null)
        } else {
            outbound
        }
    }

    private fun isObsoleteDefaultManagerLocked(st: SpatialUiState): Boolean {
        val gov = st.assistantGovernance
        val activeMgr = SpatialAssistantGovernanceModel.normalizeManager(st.activeAssistantSession?.manager)
        val hubGen = currentGenLocked()
        if (activeMgr != null || !gov.loaded || gov.loadedManager != null) return false
        if (defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)) return true
        return defaultManagerDiscovery.hasObservedLocked(hubGen) && (
            gov.loadedPinnedManager != defaultManagerDiscovery.observedManagerLocked(hubGen) ||
                gov.loadedPinnedManagerEpoch != defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
            )
    }

    private fun isObsoleteExtensionTrustOwnerLocked(st: SpatialUiState): Boolean {
        val gov = st.assistantGovernance
        val hubGen = currentGenLocked()
        // P2-1 / R21-P1-7: Block trust writes whenever ownership is invalidated/unresolved OR observed owner/epoch moved!
        if (defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)) return true
        return defaultManagerDiscovery.hasObservedLocked(hubGen) && (
            gov.extensionTrustManagerId != defaultManagerDiscovery.observedManagerLocked(hubGen) ||
                gov.extensionTrustOwnerEpoch != defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
            )
    }

    private fun isEffectiveManagerDefaultLocked(
        hubGen: Long,
        explicitManager: String?,
        effectiveManager: String?,
    ): Boolean {
        if (explicitManager == null) return true
        val normEff = SpatialAssistantGovernanceModel.normalizeManager(effectiveManager) ?: return false
        return !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen) &&
            defaultManagerDiscovery.hasObservedLocked(hubGen) &&
            defaultManagerDiscovery.observedManagerLocked(hubGen) == normEff
    }

    private fun sessionMachineOwnerSnapshot(
        st: SpatialUiState,
        session: Session?,
    ): Pair<Boolean, String?>? {
        val mid = session?.machineId?.takeIf(String::isNotBlank) ?: return null
        val machine = st.machines.firstOrNull { it.id == mid }
        return (machine != null) to SpatialAssistantGovernanceModel.normalizeManager(machine?.manager)
    }

    private fun resolveInstalledExtensionFingerprintLocked(
        st: SpatialUiState,
        extensionId: String,
        trustOwnerId: String?,
    ): SpatialExtensionInstallFingerprint? {
        val matching = st.hubParity.extensions.firstOrNull { ext ->
            ext.id == extensionId && matchesExtensionOwnerLocked(ext.manager, trustOwnerId)
        } ?: return null
        return SpatialExtensionInstallFingerprint.from(matching)
    }

    private fun matchesExpectedInstallFingerprintLocked(
        st: SpatialUiState,
        extensionId: String,
        trustOwnerId: String?,
        expected: SpatialExtensionInstallFingerprint,
    ): Boolean {
        val matching = st.hubParity.extensions.firstOrNull { ext ->
            ext.id == extensionId && matchesExtensionOwnerLocked(ext.manager, trustOwnerId)
        } ?: return false
        return SpatialExtensionInstallFingerprint.from(matching) == expected.copy(liveIdentity = null)
    }

    private fun isSessionMachineAllowedForManager(
        st: SpatialUiState,
        machineId: String,
        effectiveManager: String?,
        isDefaultManager: Boolean,
    ): Boolean {
        val machine = st.machines.firstOrNull { it.id == machineId } ?: return true
        val mMgr = SpatialAssistantGovernanceModel.normalizeManager(machine.manager)
        return if (mMgr == null) isDefaultManager else mMgr == effectiveManager
    }

    private fun matchesExtensionOwnerLocked(
        extManager: String?,
        trustOwnerId: String?,
    ): Boolean {
        val normExt = SpatialAssistantGovernanceModel.normalizeManager(extManager)
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(trustOwnerId)
        if (normExt != null) {
            return normOwner != null && normExt == normOwner
        }
        // Null/blank extension.manager denotes the hub default manager (`HubExtension.kt:50`):
        // accept only when the trust owner IS the currently verified default manager (or legacy null owner)!
        val hubGen = currentGenLocked()
        val observedDefault = defaultManagerDiscovery.observedManagerLocked(hubGen)
        return normOwner == null || (
            !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen) &&
                (!defaultManagerDiscovery.hasObservedLocked(hubGen) || normOwner == observedDefault)
            )
    }

    private fun recordObservedAlwaysGrantsForResetLocked(
        scope: RestartWarningScope,
        grants: List<AlwaysGrant>,
    ) {
        val pendingMap = unverifiedAlwaysResetsByScope[scope] ?: return
        for ((hash, pending) in pendingMap.entries.toList()) {
            if (pending.blockedByReplacement) continue
            val displayed = grants.firstOrNull { it.keyHash == hash } ?: continue
            if (pending.originalGrant == null || displayed != pending.originalGrant) {
                pendingMap[hash] = pending.copy(blockedByReplacement = true)
            }
        }
    }

    private fun isAlwaysResetBlockedByReplacementLocked(
        pending: PendingAlwaysReset,
        displayedGrants: List<AlwaysGrant>,
    ): Boolean {
        // R34-P1-3: Preserve latched replacement-grant detection across failed reloads!
        if (pending.blockedByReplacement) return true
        val displayed = displayedGrants.firstOrNull { it.keyHash == pending.keyHash } ?: return false
        return pending.originalGrant == null || displayed != pending.originalGrant
    }

    private fun projectAlwaysResetStateLocked(
        scope: RestartWarningScope?,
        displayedGrants: List<AlwaysGrant>,
        grantsVerified: Boolean = true,
    ): Triple<Boolean, String?, String?> {
        if (scope == null) return Triple(false, null, null)
        val pendingMap = unverifiedAlwaysResetsByScope[scope]
        if (pendingMap.isNullOrEmpty()) return Triple(false, null, null)
        val retryableHash = if (!grantsVerified) {
            null
        } else {
            pendingMap.values
                .firstOrNull { !isAlwaysResetBlockedByReplacementLocked(it, displayedGrants) }
                ?.keyHash
        }
        // R35-P2-5: Always publish a concrete banner identity even when the head pending reset is non-retryable
        // so Close(A) targets A exclusively and a delayed duplicate Close(A) can never dismiss pending reset B!
        val bannerHash = retryableHash ?: pendingMap.keys.firstOrNull()
        return Triple(true, bannerHash, retryableHash)
    }

    private fun isExtensionManagerLiveConfirmedLocked(
        extManager: String?,
        trustOwnerId: String?,
        liveConfirmedManagers: Set<String>?,
    ): Boolean {
        // R33-P1-1: Never accept missing live-manager evidence or unspecified target owner for privilege-bearing actions!
        val liveSet = liveConfirmedManagers ?: return false
        val targetOwner = SpatialAssistantGovernanceModel.normalizeManager(extManager)
            ?: SpatialAssistantGovernanceModel.normalizeManager(trustOwnerId)
            ?: return false
        if (ownerOnlineByManager[targetOwner] == false) return false
        return targetOwner in liveSet
    }

    private fun isExtensionCurrentlyInstalledLocked(
        st: SpatialUiState,
        extensionId: String,
        trustOwnerId: String?,
    ): Boolean {
        if (isLocallyUninstalledLocked(trustOwnerId, extensionId)) return false
        // R29-P1-8 / R32-P1-2 / R33-P1-1: Require affirmative, live-manager-confirmed, owner-specific installation membership!
        val isDemo = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
        if (!isDemo) {
            if (!st.hubParity.extensionsAuthoritative) return false
            val normOwner = SpatialAssistantGovernanceModel.normalizeManager(trustOwnerId) ?: return false
            val liveSet = lastLiveConfirmedManagers ?: return false
            if (ownerOnlineByManager[normOwner] != true) return false
            if (normOwner !in liveSet) return false
        }
        return st.hubParity.extensions.any { ext ->
            ext.id == extensionId &&
                matchesExtensionOwnerLocked(ext.manager, trustOwnerId) &&
                (isDemo || isExtensionManagerLiveConfirmedLocked(ext.manager, trustOwnerId, lastLiveConfirmedManagers))
        }
    }

    /**
     * R22-P1-4: Matches manager-wide cached state by concrete manager identity (so explicit manager A and
     * default manager resolving to A share restriction eviction), while guarding default requests against stale epochs!
     */
    private fun matchesCachedConcreteManagerLocked(
        cur: SpatialUiState,
        reqManager: String?,
        effectiveManager: String?,
        reqPinnedEpoch: Long,
    ): Boolean {
        val prev = cur.assistantGovernance
        val hubGen = currentGenLocked()
        val observed = defaultManagerDiscovery.hasObservedLocked(hubGen)
        val invalidated = defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)
        val observedMgr = defaultManagerDiscovery.observedManagerLocked(hubGen)
        val observedEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
        val reqDefaultValid = reqManager != null || (
            !invalidated && (
                !observed || (effectiveManager == observedMgr && reqPinnedEpoch == observedEpoch)
                )
            )
        if (!reqDefaultValid) return false
        if (effectiveManager != null) {
            return prev.loadedPinnedManager == effectiveManager
        }
        val cacheDefaultValid = !invalidated && (!observed || (observedMgr == null && prev.loadedPinnedManagerEpoch == observedEpoch))
        return prev.loadedManager == null && prev.loadedPinnedManager == null && reqManager == null && cacheDefaultValid
    }

    private fun matchesCachedManagerLocked(
        cur: SpatialUiState,
        manager: String?,
        effectiveManager: String?,
        expectedPinnedEpoch: Long,
    ): Boolean {
        val prev = cur.assistantGovernance
        val hubGen = currentGenLocked()
        val observedEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
        val defaultMatches = manager != null ||
            (!defaultManagerDiscovery.hasObservedLocked(hubGen) && !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)) || (
                !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen) &&
                    effectiveManager == defaultManagerDiscovery.observedManagerLocked(hubGen) &&
                    expectedPinnedEpoch == observedEpoch &&
                    prev.loadedPinnedManagerEpoch == observedEpoch
                )
        return prev.loadedManager == manager &&
            prev.loadedPinnedManager == effectiveManager &&
            defaultMatches
    }

    private fun matchesCachedSessionLocked(
        cur: SpatialUiState,
        manager: String?,
        effectiveManager: String?,
        sessionKey: SessionKey?,
        expectedPinnedEpoch: Long,
    ): Boolean = matchesCachedManagerLocked(cur, manager, effectiveManager, expectedPinnedEpoch) &&
        cur.assistantGovernance.loadedSessionKey == sessionKey

    private fun matchesExpectedScopeLocked(
        st: SpatialUiState,
        expectedScope: SpatialGovernanceScopeToken?,
    ): Boolean {
        if (expectedScope == null) return true
        val gov = st.assistantGovernance
        val activeSession = st.activeAssistantSession
        val activeMgr = SpatialAssistantGovernanceModel.normalizeManager(activeSession?.manager)
        // P1-3: Always verify originating sessionKey as well as manager + pinnedManager!
        return gov.loadedManager == expectedScope.manager &&
            gov.loadedPinnedManager == expectedScope.pinnedManager &&
            gov.loadedSessionKey == expectedScope.sessionKey &&
            activeMgr == expectedScope.manager &&
            activeSession?.key == expectedScope.sessionKey
    }

    private fun matchesManagerAndActiveLocked(
        cur: SpatialUiState,
        manager: String?,
        effectiveManager: String?,
        expectedPinnedEpoch: Long,
    ): Boolean {
        val activeMgr = SpatialAssistantGovernanceModel.normalizeManager(cur.activeAssistantSession?.manager)
        val hubGen = currentGenLocked()
        val observedEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
        // R18-P2-1: ALWAYS compare expectedPinnedEpoch against observedEpoch regardless of loaded state!
        val defaultMatches = manager != null ||
            (!defaultManagerDiscovery.hasObservedLocked(hubGen) && !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)) || (
                !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen) &&
                    effectiveManager == defaultManagerDiscovery.observedManagerLocked(hubGen) &&
                    expectedPinnedEpoch == observedEpoch &&
                    (!cur.assistantGovernance.loaded || cur.assistantGovernance.loadedPinnedManagerEpoch == observedEpoch)
                )
        return cur.assistantGovernance.loadedManager == manager &&
            cur.assistantGovernance.loadedPinnedManager == effectiveManager &&
            activeMgr == manager &&
            defaultMatches
    }

    private fun matchesSessionAndActiveLocked(
        cur: SpatialUiState,
        manager: String?,
        effectiveManager: String?,
        sessionKey: SessionKey?,
        expectedPinnedEpoch: Long,
    ): Boolean {
        val activeSession = cur.activeAssistantSession
        val activeMgr = SpatialAssistantGovernanceModel.normalizeManager(activeSession?.manager)
        val hubGen = currentGenLocked()
        val observedEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
        // R18-P2-1: ALWAYS compare expectedPinnedEpoch against observedEpoch regardless of loaded state!
        val defaultMatches = manager != null ||
            (!defaultManagerDiscovery.hasObservedLocked(hubGen) && !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)) || (
                !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen) &&
                    effectiveManager == defaultManagerDiscovery.observedManagerLocked(hubGen) &&
                    expectedPinnedEpoch == observedEpoch &&
                    (!cur.assistantGovernance.loaded || cur.assistantGovernance.loadedPinnedManagerEpoch == observedEpoch)
                )
        return cur.assistantGovernance.loadedManager == manager &&
            cur.assistantGovernance.loadedPinnedManager == effectiveManager &&
            cur.assistantGovernance.loadedSessionKey == sessionKey &&
            activeMgr == manager &&
            activeSession?.key == sessionKey &&
            defaultMatches
    }

    private fun matchesSkillScopeLocked(
        cur: SpatialUiState,
        manager: String?,
        effectiveManager: String?,
        machineId: String?,
        expectedPinnedEpoch: Long,
    ): Boolean {
        // P2-1 / P2-3: Delegate manager & originating pinned epoch check to matchesManagerAndActiveLocked!
        val curMachineId = cur.assistantGovernance.skills?.machineId?.takeIf(String::isNotBlank)
        return matchesManagerAndActiveLocked(cur, manager, effectiveManager, expectedPinnedEpoch) &&
            curMachineId == machineId
    }

    private fun canCommitApprovalPollLocked(
        cur: SpatialUiState,
        manager: String?,
        effectiveManager: String?,
        approvalId: String,
        requireExactId: Boolean = false,
        expectedPinnedEpoch: Long,
    ): Boolean {
        if (!matchesManagerAndActiveLocked(cur, manager, effectiveManager, expectedPinnedEpoch)) return false
        val currentId = cur.assistantGovernance.outbound?.approvalId?.takeIf(String::isNotBlank)
        return if (requireExactId) {
            currentId == approvalId
        } else {
            currentId == null || currentId == approvalId
        }
    }

    private fun emitValidationError(expectedHubGen: Long?, kind: SpatialAssistantGovernanceErrorKind) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            emitValidationErrorLocked(kind)
        }
    }

    private fun emitValidationErrorLocked(kind: SpatialAssistantGovernanceErrorKind) {
        state.update { cur ->
            cur.copy(
                assistantGovernance = cur.assistantGovernance.copy(
                    feedbackKind = null,
                    feedbackErrorKind = kind,
                    feedbackDetail = null,
                    feedbackNonce = cur.assistantGovernance.feedbackNonce + 1L,
                ),
            )
        }
    }

    private suspend fun fetchOutboundReconciliation(
        wire: SpatialGovernanceWireClient,
        manager: String?,
    ): SectionResult<OutboundMessagesState> = fetchSection {
        wire.outboundMessages(manager)
    }

    private fun classifyDirectOutboundRestriction(e: Throwable): SectionResult<OutboundMessagesState>? {
        if (e is OutboundMessagesUnsupportedException || e is GovernanceUnsupportedException || e is UnsupportedOperationException) {
            return SectionResult.Unsupported
        }
        val status = SpatialAssistantGovernanceModel.httpStatusOf(e)
        return when {
            status == 403 -> SectionResult.Forbidden
            status == 404 && SpatialAssistantGovernanceModel.isNoManagerError(e) -> null
            status == 404 || status == 405 || status == 501 -> SectionResult.Unsupported
            else -> null
        }
    }

    private fun classifyDirectPollRestriction(e: Throwable): SectionResult<OutboundMessagesState>? {
        if (e is OutboundMessagesUnsupportedException || e is GovernanceUnsupportedException || e is UnsupportedOperationException) {
            return SectionResult.Unsupported
        }
        val status = SpatialAssistantGovernanceModel.httpStatusOf(e)
        return when (status) {
            403 -> SectionResult.Forbidden
            405, 501 -> SectionResult.Unsupported
            else -> null
        }
    }

    private fun applyStandingReconciliation(
        gov: SpatialAssistantGovernanceState,
        standingRes: SectionResult<StandingAuthorizationList>?,
    ): SpatialAssistantGovernanceState = when (standingRes) {
        null -> gov
        is SectionResult.Loaded -> gov.copy(
            standingList = standingRes.value,
            standingSupported = true,
            standingForbidden = false,
            standingError = null,
            unverifiedStandingIds = emptySet(),
        )
        SectionResult.Forbidden -> gov.copy(
            standingList = StandingAuthorizationList(),
            standingSupported = true,
            standingForbidden = true,
            standingError = null,
            unverifiedStandingIds = emptySet(),
        )
        SectionResult.Unsupported -> gov.copy(
            standingList = StandingAuthorizationList(),
            standingSupported = false,
            standingForbidden = false,
            standingError = null,
            unverifiedStandingIds = emptySet(),
        )
        is SectionResult.Refused -> gov.copy(standingError = SpatialAssistantGovernanceErrorKind.Refused)
        is SectionResult.Failed -> gov.copy(standingError = SpatialAssistantGovernanceModel.classifyError(standingRes.error).first)
    }

    /**
     * R22-P1-5 / R23-P1-5: Commits standing authorization restrictions (Forbidden/Unsupported) AND authoritative loaded results
     * EXACTLY ONCE with independent per-manager snapshot/denial version ordering against refreshes and definitive restrictions!
     */
    private fun commitStandingReconciliation(
        ctx: RequestContext,
        standingRes: SectionResult<StandingAuthorizationList>,
        startMgrEpoch: Long,
        startStandingSnapVer: Long,
        startStandingDeniedVer: Long,
        standingFetchStartSeq: Long = 0L,
        isCurrentCheck: () -> Boolean,
    ): Boolean {
        val isRestriction = standingRes is SectionResult.Forbidden || standingRes is SectionResult.Unsupported
        var shouldFollowUpRefresh = false
        val committed = synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen) return@synchronized false
            if (!isRestriction && !isCurrentCheck()) return@synchronized false
            val curMgrEpoch = managerWriteEpochs[ctx.effectiveManager] ?: 0L
            val curSnapVer = standingSnapshotVersions[ctx.effectiveManager] ?: 0L
            val curDeniedVer = standingDeniedVersions[ctx.effectiveManager] ?: 0L
            // R27-P2-3 / R29-P1-5 / R30-P2-1: Enforce causal fetch-start ordering for BOTH restrictive AND
            // successful standing reconciliations while keeping mutation & denial fences intact!
            val snapAdvanced = curSnapVer != startStandingSnapVer
            val newerCommitted = standingFetchStartSeq <= 0L ||
                (standingCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > standingFetchStartSeq
            if (isRestriction) {
                if (snapAdvanced && newerCommitted) {
                    return@synchronized false
                }
            } else if (curMgrEpoch != startMgrEpoch || curDeniedVer != startStandingDeniedVer || (snapAdvanced && newerCommitted)) {
                return@synchronized false
            } else if (standingRes is SectionResult.Loaded) {
                // R32-P2-2: Never roll back standing authorizations to an older revision than already committed!
                val committedRev = standingCommittedRevision[ctx.effectiveManager]
                if (committedRev != null && standingRes.value.revision < committedRev) {
                    return@synchronized false
                }
            }
            val cur = state.value
            if (!matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)) {
                if (isRestriction) {
                    bumpStandingSnapshotVersionLocked(ctx.effectiveManager)
                    recordStandingCommittedSeqLocked(ctx.effectiveManager, standingFetchStartSeq)
                    bumpStandingDeniedVersionLocked(ctx.effectiveManager)
                    standingDeniedAsForbidden[ctx.effectiveManager] = standingRes is SectionResult.Forbidden
                    // R31-P1-3: Even after same-owner rediscovery rotated the pinned epoch, immediately evict and
                    // restrict the still-displayed concrete owner's standing list and schedule reconciliation when no
                    // matching refresh is already in flight!
                    if (cur.assistantGovernance.loaded &&
                        cur.assistantGovernance.loadedPinnedManager == ctx.effectiveManager
                    ) {
                        loadedManagerEpoch = -1L
                        val activeMgrNow = SpatialAssistantGovernanceModel.normalizeManager(cur.activeAssistantSession?.manager)
                        val activeSameConcrete = activeMgrNow == ctx.manager || activeMgrNow == ctx.effectiveManager
                        if (activeSameConcrete && (!hasInFlightRefresh || inFlightRefreshManager != ctx.manager)) {
                            shouldFollowUpRefresh = true
                        }
                        state.update { s ->
                            val prev = s.assistantGovernance
                            if (prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager) {
                                s.copy(assistantGovernance = applyStandingReconciliation(prev, standingRes))
                            } else {
                                s
                            }
                        }
                    }
                }
                return@synchronized isRestriction
            }
            if (isRestriction) {
                loadedManagerEpoch = -1L
                bumpStandingSnapshotVersionLocked(ctx.effectiveManager)
                recordStandingCommittedSeqLocked(ctx.effectiveManager, standingFetchStartSeq)
                bumpStandingDeniedVersionLocked(ctx.effectiveManager)
                standingDeniedAsForbidden[ctx.effectiveManager] = standingRes is SectionResult.Forbidden
                unverifiedRevokedStandingIds.remove(ctx.effectiveManager)
            } else if (standingRes is SectionResult.Loaded) {
                bumpStandingSnapshotVersionLocked(ctx.effectiveManager)
                recordStandingCommittedSeqLocked(ctx.effectiveManager, standingFetchStartSeq)
                recordStandingCommittedRevisionLocked(ctx.effectiveManager, standingRes.value.revision)
                standingDeniedAsForbidden.remove(ctx.effectiveManager)
                unverifiedRevokedStandingIds.remove(ctx.effectiveManager)
            } else {
                loadedManagerEpoch = -1L
            }
            state.update { s ->
                val prev = s.assistantGovernance
                if (!matchesCachedConcreteManagerLocked(s, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)) {
                    s
                } else {
                    s.copy(assistantGovernance = applyStandingReconciliation(prev, standingRes))
                }
            }
            standingRes is SectionResult.Loaded || isRestriction
        }
        if (shouldFollowUpRefresh) {
            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = true)
        }
        return committed
    }

    private data class OutboundReconcileFetch(
        val result: SectionResult<OutboundMessagesState>,
        val expectedOutboundSnapVer: Long = 0L,
        val reconcileFetchStartSeq: Long = 0L,
        val immediateRestrictionSnapVer: Long? = null,
        val immediateSuperseded: Boolean = false,
        val immediateNeedsFollowUp: Boolean = false,
    )

    /**
     * R25-P1-4 / R28-P1-1: Commits an observed outbound reconciliation Forbidden/Unsupported immediately inside `outDef`
     * (without waiting for sibling `standDef`):
     * - Only treats a snapshot version advance as superseded when a causally NEWER outbound fetch committed (`committedSeq > reconcileFetchStartSeq`).
     * - When genuinely superseded, IMMEDIATELY strips any still-displayed consumed `resolvedApprovalId` & marks unverified
     *   without waiting behind sibling `standDef`, flagging `immediateNeedsFollowUp = true`!
     */
    private fun commitImmediateOutboundReconcileRestriction(
        hubGen: Long,
        manager: String?,
        effectiveManager: String?,
        startPinnedManagerEpoch: Long,
        restriction: SectionResult<OutboundMessagesState>,
        expectedOutboundSnapVer: Long,
        reconcileFetchStartSeq: Long,
        resolvedApprovalId: String?,
        markUnverified: Boolean,
        isCurrentCheck: () -> Boolean,
    ): OutboundReconcileFetch {
        val isForbidden = restriction is SectionResult.Forbidden
        return synchronized(hubStorageLock) {
            if (!isCurrentCheck()) {
                return@synchronized OutboundReconcileFetch(result = restriction, immediateSuperseded = true)
            }
            resolvedApprovalId?.takeIf(String::isNotBlank)?.let { recordConsumedApprovalLocked(it, effectiveManager) }
            val snapAdvanced = (outboundSnapshotVersions[effectiveManager] ?: 0L) != expectedOutboundSnapVer
            val newerCommitted = (outboundCommittedFetchStartSeq[effectiveManager] ?: 0L) > reconcileFetchStartSeq
            val superseded = snapAdvanced && newerCommitted
            if (superseded) {
                var needsFollowUp = false
                state.update { cur ->
                    val prev = cur.assistantGovernance
                    val staleDisplayed = !resolvedApprovalId.isNullOrBlank() &&
                        prev.loaded &&
                        prev.loadedPinnedManager == effectiveManager &&
                        prev.outbound?.approvalId == resolvedApprovalId
                    if (!staleDisplayed) return@update cur
                    loadedManagerEpoch = -1L
                    recordOutboundUnverifiedLocked(effectiveManager)
                    needsFollowUp = true
                    val stripped = stripConsumedApprovalIdLocked(prev.outbound, effectiveManager)
                    cur.copy(
                        assistantGovernance = prev.copy(
                            outbound = stripped,
                            outboundApprovalStatus = if (stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                            outboundStateUnverified = true,
                        ),
                    )
                }
                return@synchronized OutboundReconcileFetch(
                    result = restriction,
                    expectedOutboundSnapVer = expectedOutboundSnapVer,
                    reconcileFetchStartSeq = reconcileFetchStartSeq,
                    immediateSuperseded = true,
                    immediateNeedsFollowUp = needsFollowUp,
                )
            }
            // R26-P2-2: Do NOT bump managerWriteEpochs inside outDef before sibling standDef completes, so an
            // immediate outbound restriction never invalidates its own sibling standing reconciliation!
            val newVer = bumpOutboundSnapshotVersionLocked(effectiveManager)
            recordOutboundCommittedSeqLocked(effectiveManager, reconcileFetchStartSeq)
            outboundDeniedAsForbidden[effectiveManager] = isForbidden
            if (markUnverified) {
                recordOutboundUnverifiedLocked(effectiveManager)
            }
            var rotatedNeedsFollowUp = false
            state.update { cur ->
                val prev = cur.assistantGovernance
                val cachedMatches = matchesCachedConcreteManagerLocked(cur, manager, effectiveManager, startPinnedManagerEpoch)
                val activeMatches = matchesManagerAndActiveLocked(cur, manager, effectiveManager, startPinnedManagerEpoch)
                if (!cachedMatches && !activeMatches) {
                    // R29-P1-6 / R30-P1-4: After same-owner rediscovery rotated the default epoch, an unsuperseded
                    // definitive restriction on the displayed same owner MUST immediately evict/restrict stale outbound
                    // controls (even when unrelated approval B is displayed or markUnverified=false) and reconcile!
                    val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == effectiveManager
                    if (sameOwnerPanel) {
                        loadedManagerEpoch = -1L
                        if (markUnverified) {
                            recordOutboundUnverifiedLocked(effectiveManager)
                        }
                        rotatedNeedsFollowUp = true
                        cur.copy(
                            assistantGovernance = prev.copy(
                                outbound = null,
                                outboundApprovalStatus = null,
                                outboundStateUnverified = prev.outboundStateUnverified || (effectiveManager in unverifiedOutboundManagers),
                                outboundSupported = isForbidden,
                                outboundForbidden = isForbidden,
                                outboundError = null,
                            ),
                        )
                    } else {
                        cur
                    }
                } else {
                    loadedManagerEpoch = -1L
                    cur.copy(
                        assistantGovernance = prev.copy(
                            outbound = null,
                            outboundApprovalStatus = null,
                            outboundStateUnverified = prev.outboundStateUnverified || (effectiveManager in unverifiedOutboundManagers),
                            outboundSupported = isForbidden,
                            outboundForbidden = isForbidden,
                            outboundError = null,
                        ),
                    )
                }
            }
            OutboundReconcileFetch(
                result = restriction,
                expectedOutboundSnapVer = expectedOutboundSnapVer,
                reconcileFetchStartSeq = reconcileFetchStartSeq,
                immediateRestrictionSnapVer = newVer,
                immediateSuperseded = false,
                immediateNeedsFollowUp = rotatedNeedsFollowUp,
            )
        }
    }

    private fun finishImmediateOutboundMutationRestriction(
        ctx: RequestContext,
        outFetch: OutboundReconcileFetch,
        restriction: SectionResult<OutboundMessagesState>,
        resolvedApprovalId: String?,
        expectedOutboundSnapVer: Long,
        reconcileFetchStartSeq: Long,
    ) {
        if (outFetch.immediateRestrictionSnapVer == null && !outFetch.immediateSuperseded) {
            applyOutboundMutationRestriction(
                ctx = ctx,
                restriction = restriction,
                resolvedApprovalId = resolvedApprovalId,
                markUnverified = true,
                expectedOutboundSnapVer = expectedOutboundSnapVer,
                reconcileFetchStartSeq = reconcileFetchStartSeq,
            )
            return
        }
        val isForbidden = restriction is SectionResult.Forbidden
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            val stillCurrentVersion = !outFetch.immediateSuperseded &&
                outFetch.immediateRestrictionSnapVer != null &&
                (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) == outFetch.immediateRestrictionSnapVer
            if (stillCurrentVersion) {
                bumpManagerEpochLocked(ctx.effectiveManager)
            }
            var shouldFollowUpRefresh = outFetch.immediateNeedsFollowUp
            state.update { cur ->
                val prev = cur.assistantGovernance
                if (!stillCurrentVersion) {
                    val staleDisplayed = !resolvedApprovalId.isNullOrBlank() &&
                        prev.loaded &&
                        prev.loadedPinnedManager == ctx.effectiveManager &&
                        prev.outbound?.approvalId == resolvedApprovalId
                    if (staleDisplayed) {
                        loadedManagerEpoch = -1L
                        recordOutboundUnverifiedLocked(ctx.effectiveManager)
                        shouldFollowUpRefresh = true
                    }
                    val stripped = if (staleDisplayed) stripConsumedApprovalIdLocked(prev.outbound, ctx.effectiveManager) else prev.outbound
                    cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            outbound = stripped,
                            outboundApprovalStatus = if (staleDisplayed && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                            outboundStateUnverified = if (staleDisplayed) true else prev.outboundStateUnverified,
                        ),
                    )
                } else {
                    val activeMatches = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                    cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            feedbackKind = if (activeMatches) null else prev.feedbackKind,
                            feedbackErrorKind = if (activeMatches) {
                                if (isForbidden) SpatialAssistantGovernanceErrorKind.Forbidden
                                else SpatialAssistantGovernanceErrorKind.Unsupported
                            } else {
                                prev.feedbackErrorKind
                            },
                            feedbackDetail = if (activeMatches) null else prev.feedbackDetail,
                            feedbackNonce = if (activeMatches) prev.feedbackNonce + 1L else prev.feedbackNonce,
                        ),
                    )
                }
            }
            shouldFollowUpRefresh
        }.let { followUp ->
            if (followUp) {
                refresh(expectedHubGen = ctx.hubGen, preserveFeedback = false)
            }
        }
    }

    private fun finishImmediateOutboundPollRestriction(
        req: RequestContext,
        approvalId: String,
        outFetch: OutboundReconcileFetch,
        restriction: SectionResult<OutboundMessagesState>,
        markUnverified: Boolean,
        expectedOutboundSnapVer: Long,
        reconcileFetchStartSeq: Long,
    ) {
        if (outFetch.immediateRestrictionSnapVer == null && !outFetch.immediateSuperseded) {
            applyOutboundPollRestriction(
                req = req,
                approvalId = approvalId,
                restriction = restriction,
                markUnverified = markUnverified,
                expectedOutboundSnapVer = expectedOutboundSnapVer,
                reconcileFetchStartSeq = reconcileFetchStartSeq,
            )
            return
        }
        val isForbidden = restriction is SectionResult.Forbidden
        val shouldFollowUpRefresh = synchronized(hubStorageLock) {
            if (!isCurrentApprovalPollLocked(req.hubGen, req.seq)) return
            val stillCurrentVersion = !outFetch.immediateSuperseded &&
                outFetch.immediateRestrictionSnapVer != null &&
                (outboundSnapshotVersions[req.effectiveManager] ?: 0L) == outFetch.immediateRestrictionSnapVer
            if (stillCurrentVersion) {
                bumpManagerEpochLocked(req.effectiveManager)
            }
            var followUp = outFetch.immediateNeedsFollowUp
            state.update { cur ->
                val prev = cur.assistantGovernance
                if (!stillCurrentVersion) {
                    val staleDisplayed = prev.loaded &&
                        prev.loadedPinnedManager == req.effectiveManager &&
                        prev.outbound?.approvalId == approvalId
                    if (staleDisplayed) {
                        loadedManagerEpoch = -1L
                        recordOutboundUnverifiedLocked(req.effectiveManager)
                        followUp = true
                    }
                    val stripped = if (staleDisplayed) stripConsumedApprovalIdLocked(prev.outbound, req.effectiveManager) else prev.outbound
                    cur.copy(
                        assistantGovernance = prev.copy(
                            outboundPolling = false,
                            outbound = stripped,
                            outboundApprovalStatus = if (staleDisplayed && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                            outboundStateUnverified = if (staleDisplayed) true else prev.outboundStateUnverified,
                        ),
                    )
                } else {
                    val activeMatches = matchesManagerAndActiveLocked(cur, req.manager, req.effectiveManager, req.startPinnedManagerEpoch)
                    cur.copy(
                        assistantGovernance = prev.copy(
                            outboundPolling = false,
                            feedbackKind = if (activeMatches) null else prev.feedbackKind,
                            feedbackErrorKind = if (activeMatches) {
                                if (isForbidden) SpatialAssistantGovernanceErrorKind.Forbidden
                                else SpatialAssistantGovernanceErrorKind.Unsupported
                            } else {
                                prev.feedbackErrorKind
                            },
                            feedbackDetail = if (activeMatches) null else prev.feedbackDetail,
                            feedbackNonce = if (activeMatches) prev.feedbackNonce + 1L else prev.feedbackNonce,
                        ),
                    )
                }
            }
            followUp
        }
        if (shouldFollowUpRefresh) {
            refresh(expectedHubGen = req.hubGen, preserveFeedback = false)
        }
    }

    private fun applyOutboundMutationRestriction(
        ctx: RequestContext,
        restriction: SectionResult<OutboundMessagesState>,
        resolvedApprovalId: String?,
        markUnverified: Boolean,
        consumeApproval: Boolean = true,
        expectedOutboundSnapVer: Long? = null,
        reconcileFetchStartSeq: Long = 0L,
    ) {
        val isForbidden = restriction is SectionResult.Forbidden
        var shouldFollowUpRefresh = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            if (consumeApproval) {
                resolvedApprovalId?.takeIf(String::isNotBlank)?.let { recordConsumedApprovalLocked(it, ctx.effectiveManager) }
            }
            // R25-P1-4 / R27-P1-3 / R28-P1-1: Only treat as superseded when a causally NEWER outbound fetch committed!
            val snapAdvanced = expectedOutboundSnapVer != null &&
                (outboundSnapshotVersions[ctx.effectiveManager] ?: 0L) != expectedOutboundSnapVer
            val newerCommitted = reconcileFetchStartSeq <= 0L ||
                (outboundCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > reconcileFetchStartSeq
            val superseded = snapAdvanced && newerCommitted
            if (superseded) {
                state.update { cur ->
                    val prev = cur.assistantGovernance
                    val staleDisplayed = consumeApproval &&
                        !resolvedApprovalId.isNullOrBlank() &&
                        prev.loaded &&
                        prev.loadedPinnedManager == ctx.effectiveManager &&
                        prev.outbound?.approvalId == resolvedApprovalId
                    if (staleDisplayed) {
                        loadedManagerEpoch = -1L
                        recordOutboundUnverifiedLocked(ctx.effectiveManager)
                        shouldFollowUpRefresh = true
                    }
                    val stripped = if (staleDisplayed) stripConsumedApprovalIdLocked(prev.outbound, ctx.effectiveManager) else prev.outbound
                    cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            outbound = stripped,
                            outboundApprovalStatus = if (staleDisplayed && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                            outboundStateUnverified = if (staleDisplayed) true else prev.outboundStateUnverified,
                        ),
                    )
                }
                return@synchronized
            }
            bumpManagerEpochLocked(ctx.effectiveManager)
            bumpOutboundSnapshotVersionLocked(ctx.effectiveManager)
            recordOutboundCommittedSeqLocked(ctx.effectiveManager, reconcileFetchStartSeq)
            outboundDeniedAsForbidden[ctx.effectiveManager] = isForbidden
            if (markUnverified) {
                recordOutboundUnverifiedLocked(ctx.effectiveManager)
            }
            state.update { cur ->
                val prev = cur.assistantGovernance
                // R21-P1-2 / R21-P1-5 / R22-P1-4: Match concrete manager for eviction; separate active feedback delivery!
                val cachedMatches = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val activeMatches = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                if (!cachedMatches && !activeMatches) {
                    val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == ctx.effectiveManager
                    if (sameOwnerPanel) {
                        loadedManagerEpoch = -1L
                        if (markUnverified) {
                            recordOutboundUnverifiedLocked(ctx.effectiveManager)
                        }
                        shouldFollowUpRefresh = true
                        cur.copy(
                            assistantGovernance = prev.copy(
                                busy = false,
                                outbound = null,
                                outboundApprovalStatus = null,
                                outboundStateUnverified = prev.outboundStateUnverified || (ctx.effectiveManager in unverifiedOutboundManagers),
                                outboundSupported = isForbidden,
                                outboundForbidden = isForbidden,
                                outboundError = null,
                            ),
                        )
                    } else {
                        cur.copy(assistantGovernance = prev.copy(busy = false))
                    }
                } else {
                    loadedManagerEpoch = -1L
                    cur.copy(
                        assistantGovernance = prev.copy(
                            busy = false,
                            outbound = null,
                            outboundApprovalStatus = null,
                            outboundStateUnverified = prev.outboundStateUnverified || (ctx.effectiveManager in unverifiedOutboundManagers),
                            outboundSupported = isForbidden,
                            outboundForbidden = isForbidden,
                            outboundError = null,
                            feedbackKind = if (activeMatches) null else prev.feedbackKind,
                            feedbackErrorKind = if (activeMatches) {
                                if (isForbidden) {
                                    SpatialAssistantGovernanceErrorKind.Forbidden
                                } else {
                                    SpatialAssistantGovernanceErrorKind.Unsupported
                                }
                            } else {
                                prev.feedbackErrorKind
                            },
                            feedbackDetail = if (activeMatches) null else prev.feedbackDetail,
                            feedbackNonce = if (activeMatches) prev.feedbackNonce + 1L else prev.feedbackNonce,
                        ),
                    )
                }
            }
        }
        if (shouldFollowUpRefresh) {
            refresh(expectedHubGen = ctx.hubGen, preserveFeedback = false)
        }
    }

    private fun applyOutboundPollRestriction(
        req: RequestContext,
        approvalId: String,
        restriction: SectionResult<OutboundMessagesState>,
        markUnverified: Boolean,
        consumeApproval: Boolean = true,
        expectedOutboundSnapVer: Long? = null,
        reconcileFetchStartSeq: Long = 0L,
    ) {
        val isForbidden = restriction is SectionResult.Forbidden
        var shouldFollowUpRefresh = false
        synchronized(hubStorageLock) {
            if (!isCurrentApprovalPollLocked(req.hubGen, req.seq)) return
            if (consumeApproval) {
                recordConsumedApprovalLocked(approvalId, req.effectiveManager)
            }
            // R25-P1-4 / R27-P1-3 / R28-P1-1: Only treat as superseded when a causally NEWER outbound fetch committed!
            val snapAdvanced = expectedOutboundSnapVer != null &&
                (outboundSnapshotVersions[req.effectiveManager] ?: 0L) != expectedOutboundSnapVer
            val newerCommitted = reconcileFetchStartSeq <= 0L ||
                (outboundCommittedFetchStartSeq[req.effectiveManager] ?: 0L) > reconcileFetchStartSeq
            val superseded = snapAdvanced && newerCommitted
            if (superseded) {
                state.update { cur ->
                    val prev = cur.assistantGovernance
                    val staleDisplayed = consumeApproval &&
                        prev.loaded &&
                        prev.loadedPinnedManager == req.effectiveManager &&
                        prev.outbound?.approvalId == approvalId
                    if (staleDisplayed) {
                        loadedManagerEpoch = -1L
                        recordOutboundUnverifiedLocked(req.effectiveManager)
                        shouldFollowUpRefresh = true
                    }
                    val stripped = if (staleDisplayed) stripConsumedApprovalIdLocked(prev.outbound, req.effectiveManager) else prev.outbound
                    cur.copy(
                        assistantGovernance = prev.copy(
                            outboundPolling = false,
                            outbound = stripped,
                            outboundApprovalStatus = if (staleDisplayed && stripped?.approvalId.isNullOrBlank()) null else prev.outboundApprovalStatus,
                            outboundStateUnverified = if (staleDisplayed) true else prev.outboundStateUnverified,
                        ),
                    )
                }
                return@synchronized
            }
            bumpManagerEpochLocked(req.effectiveManager)
            bumpOutboundSnapshotVersionLocked(req.effectiveManager)
            recordOutboundCommittedSeqLocked(req.effectiveManager, reconcileFetchStartSeq)
            outboundDeniedAsForbidden[req.effectiveManager] = isForbidden
            if (markUnverified) {
                recordOutboundUnverifiedLocked(req.effectiveManager)
            }
            state.update { cur ->
                val prev = cur.assistantGovernance
                // R21-P1-2 / R21-P1-5 / R22-P1-4: Match concrete manager for eviction; separate active feedback delivery!
                val cachedMatches = matchesCachedConcreteManagerLocked(cur, req.manager, req.effectiveManager, req.startPinnedManagerEpoch)
                val activeMatches = matchesManagerAndActiveLocked(cur, req.manager, req.effectiveManager, req.startPinnedManagerEpoch)
                if (!cachedMatches && !activeMatches) {
                    val sameOwnerPanel = prev.loaded && prev.loadedPinnedManager == req.effectiveManager
                    if (sameOwnerPanel) {
                        loadedManagerEpoch = -1L
                        if (markUnverified) {
                            recordOutboundUnverifiedLocked(req.effectiveManager)
                        }
                        shouldFollowUpRefresh = true
                        cur.copy(
                            assistantGovernance = prev.copy(
                                outboundPolling = false,
                                outbound = null,
                                outboundApprovalStatus = null,
                                outboundStateUnverified = prev.outboundStateUnverified || (req.effectiveManager in unverifiedOutboundManagers),
                                outboundSupported = isForbidden,
                                outboundForbidden = isForbidden,
                                outboundError = null,
                            ),
                        )
                    } else {
                        cur.copy(assistantGovernance = prev.copy(outboundPolling = false))
                    }
                } else {
                    loadedManagerEpoch = -1L
                    cur.copy(
                        assistantGovernance = prev.copy(
                            outboundPolling = false,
                            outbound = null,
                            outboundApprovalStatus = null,
                            outboundStateUnverified = prev.outboundStateUnverified || (req.effectiveManager in unverifiedOutboundManagers),
                            outboundSupported = isForbidden,
                            outboundForbidden = isForbidden,
                            outboundError = null,
                            feedbackKind = if (activeMatches) null else prev.feedbackKind,
                            feedbackErrorKind = if (activeMatches) {
                                if (isForbidden) {
                                    SpatialAssistantGovernanceErrorKind.Forbidden
                                } else {
                                    SpatialAssistantGovernanceErrorKind.Unsupported
                                }
                            } else {
                                prev.feedbackErrorKind
                            },
                            feedbackDetail = if (activeMatches) null else prev.feedbackDetail,
                            feedbackNonce = if (activeMatches) prev.feedbackNonce + 1L else prev.feedbackNonce,
                        ),
                    )
                }
            }
        }
        if (shouldFollowUpRefresh) {
            refresh(expectedHubGen = req.hubGen, preserveFeedback = false)
        }
    }

    private fun reconcileTerminalOutboundLocked(
        prev: OutboundMessagesState?,
        refreshed: OutboundMessagesState?,
        resolvedApprovalId: String?,
        manager: String?,
        terminalStatus: OutboundApprovalStatus?,
    ): Pair<OutboundMessagesState?, OutboundApprovalStatus?> {
        if (refreshed != null) {
            val strippedResolved = if (!resolvedApprovalId.isNullOrBlank() && refreshed.approvalId == resolvedApprovalId) {
                refreshed.copy(approvalId = null)
            } else {
                refreshed
            }
            val cleaned = stripConsumedApprovalIdLocked(strippedResolved, manager)
            val nextStatus = if (!cleaned?.approvalId.isNullOrBlank()) {
                OutboundApprovalStatus.Pending
            } else {
                terminalStatus
            }
            return cleaned to nextStatus
        }
        val base = prev ?: return null to terminalStatus
        // P2-10: When reconciliation GET fails, preserve any unrelated pending approval ID instead of clearing it!
        val prevApproval = base.approvalId?.takeIf(String::isNotBlank)
        val keepUnrelatedApproval = prevApproval != null &&
            prevApproval != resolvedApprovalId &&
            (manager to prevApproval) !in consumedApprovalIds
        return if (keepUnrelatedApproval) {
            base to OutboundApprovalStatus.Pending
        } else {
            base.copy(approvalId = null) to terminalStatus
        }
    }

    private fun upsertExtensionTrustItem(
        list: List<SpatialExtensionTrustItem>,
        item: SpatialExtensionTrustItem,
    ): List<SpatialExtensionTrustItem> {
        val replaced = list.any { it.extension == item.extension }
        return if (replaced) {
            list.map { if (it.extension == item.extension) item else it }
        } else {
            (list + item).sortedBy { it.extension }
        }
    }

    private suspend fun <T> fetchSection(block: suspend () -> T): SectionResult<T> = try {
        SectionResult.Loaded(block())
    } catch (ce: CancellationException) {
        throw ce
    } catch (_: OutboundMessagesUnsupportedException) {
        SectionResult.Unsupported
    } catch (_: GovernanceUnsupportedException) {
        SectionResult.Unsupported
    } catch (_: UnsupportedOperationException) {
        SectionResult.Unsupported
    } catch (refused: AssistantRefused) {
        SectionResult.Refused(SpatialAssistantGovernanceModel.sanitizeDetail(refused.message))
    } catch (f: HubFailure) {
        when {
            f.status == 403 -> SectionResult.Forbidden
            f.status == 404 && f.code.equals("no_manager", ignoreCase = true) -> SectionResult.Failed(f)
            f.status == 404 || f.status == 405 || f.status == 501 -> SectionResult.Unsupported
            else -> SectionResult.Failed(f)
        }
    } catch (e: Throwable) {
        val status = SpatialAssistantGovernanceModel.httpStatusOf(e)
        when {
            status == 403 -> SectionResult.Forbidden
            status == 404 && SpatialAssistantGovernanceModel.isNoManagerError(e) -> SectionResult.Failed(e)
            status == 404 || status == 405 || status == 501 -> SectionResult.Unsupported
            else -> SectionResult.Failed(e)
        }
    }

    private fun resolveApiLocked(hubGen: Long, manager: String?): AssistantManagement? {
        assistantManagementOverride?.let { return it.forManager(manager) }
        val connection = activeLiveConnectionLocked() ?: return null
        val token = activeTokenLocked()?.takeIf(String::isNotBlank) ?: return null
        val baseUrl = connection.route.value?.endpoint?.url ?: activeHubUrlLocked() ?: return null
        return HttpAssistantManagement(
            baseUrl = baseUrl,
            token = token,
            client = connection.http.client,
            isCurrent = {
                synchronized(hubStorageLock) {
                    currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                }
            },
        ).forManager(manager)
    }

    private fun resolveWireClientLocked(
        hubGen: Long,
        fallbackManagerApi: AssistantManagement?,
        fallbackDefaultApi: AssistantManagement?,
    ): SpatialGovernanceWireClient? {
        wireClientOverride?.let { return it }
        val connection = activeLiveConnectionLocked()
        val token = activeTokenLocked()?.takeIf(String::isNotBlank)
        val baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
        if (connection != null && token != null && baseUrl != null) {
            return OkHttpSpatialGovernanceWireClient(
                baseUrl = baseUrl,
                token = token,
                client = connection.http.client,
                hubStorageLock = hubStorageLock,
                isCurrent = {
                    synchronized(hubStorageLock) {
                        currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                },
            )
        }
        val root = assistantManagementOverride ?: fallbackDefaultApi ?: fallbackManagerApi ?: return null
        return LegacyAssistantManagementWireAdapter(root)
    }

    private fun matchesGenLocked(expectedHubGen: Long?): Boolean =
        expectedHubGen == null || expectedHubGen == currentGenLocked()

    private fun isCurrentRefreshLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == refreshSeq

    private fun isCurrentMutationLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == mutationSeq

    private fun isCurrentApprovalPollLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == approvalPollSeq

    private fun isCurrentSkillDetailLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == skillDetailSeq

    private data class Quad<A, B, C, D>(val first: A, val second: B, val third: C, val fourth: D)
    private data class Quint<A, B, C, D, E>(val first: A, val second: B, val third: C, val fourth: D, val fifth: E)

    private data class ExtTrustFetch(
        val discoveredOwner: String?,
        val ownerResolved: Boolean,
        val result: SectionResult<SpatialExtensionTrustSnapshot?>,
        val discoveryAccepted: Boolean = true,
        val committedEarly: Boolean = false,
        val fetchStartSeq: Long = 0L,
        val startExtOpEventSeq: Long = 0L,
    )

    private data class RefreshBundle(
        val alwaysGrants: SectionResult<List<AlwaysGrant>>?,
        val standing: SectionResult<StandingAuthorizationList>,
        val taskTrust: SectionResult<List<TaskTrustKind>>,
        val outbound: SectionResult<OutboundMessagesState>,
        val conversationCategories: SectionResult<ConversationCategories>?,
        val extensionTrust: ExtTrustFetch,
        val skills: SectionResult<AssistantSkills>,
    )

    private companion object {
        const val BUILTIN_ASSISTANT_MANAGER_ID = "assistant"
    }
}

/**
 * Fallback adapter when tests supply only [AssistantManagement] override without a [SpatialGovernanceWireClient].
 */
private class LegacyAssistantManagementWireAdapter(
    private val rootApi: AssistantManagement,
) : SpatialGovernanceWireClient {
    override suspend fun alwaysGrants(manager: String?, sessionId: String): List<AlwaysGrant> =
        rootApi.forManager(manager).alwaysGrants(SessionKey("", sessionId))
            ?: throw GovernanceUnsupportedException("always grants unavailable")

    override suspend fun taskTrust(manager: String?): List<TaskTrustKind> =
        rootApi.forManager(manager).taskTrust()

    override suspend fun outboundMessages(manager: String?): OutboundMessagesState =
        rootApi.forManager(manager).outboundMessages()

    override suspend fun setAgentCommunication(manager: String?, enabled: Boolean): OutboundApprovalResult =
        rootApi.forManager(manager).setAgentCommunication(enabled)

    override suspend fun extensionTrustSnapshot(): SpatialExtensionTrustSnapshot? {
        val items = rootApi.forManager(null).extensionTrust() ?: return null
        return SpatialExtensionTrustSnapshot(
            items = items.map {
                SpatialExtensionTrustItem(
                    extension = it.extension,
                    trust = it.trust,
                    categories = it.categories,
                    revision = null,
                )
            },
            defaultRevision = null,
            supportsGrantPatch = false,
        )
    }

    override suspend fun replaceExtensionTrust(
        manager: String?,
        extensionId: String,
        trust: String,
        categories: List<String>,
        expectedRevision: String?,
    ): SpatialExtensionTrustItem {
        val saved = rootApi.forManager(manager).setExtensionTrust(
            extensionId,
            ExtensionTrust(extension = extensionId, trust = trust, categories = categories),
        )
        return SpatialExtensionTrustItem(
            extension = saved.extension,
            trust = saved.trust,
            categories = saved.categories,
            revision = expectedRevision,
        )
    }

    override suspend fun patchExtensionGrant(
        manager: String?,
        extensionId: String,
        category: String,
        grant: Boolean,
    ): SpatialExtensionTrustItem = throw UnsupportedOperationException("grant patch unavailable")

    override suspend fun skills(manager: String?): AssistantSkills =
        rootApi.forManager(manager).skills()

    override suspend fun inspectSkill(
        manager: String?,
        machineId: String?,
        skillName: String,
        file: String,
    ): SpatialSkillInspection = throw UnsupportedOperationException("skill inspection unavailable")
}

/**
 * Live OkHttp wire implementation for Wave 44 endpoints that require exact HTTP status/code preservation
 * (`403` vs `404` vs `404 no_manager`), versioned Extension Trust (`revision`/`expected_revision`/`PATCH`),
 * and Capability Skill Inspection.
 */
internal class OkHttpSpatialGovernanceWireClient(
    private val baseUrl: String,
    private val token: String,
    private val client: OkHttpClient,
    private val isCurrent: () -> Boolean,
    private val hubStorageLock: Any = Any(),
) : SpatialGovernanceWireClient {
    private val jsonMediaType = "application/json; charset=utf-8".toMediaType()
    private val compactClient: OkHttpClient by lazy {
        client.newBuilder().readTimeout(70, TimeUnit.SECONDS).build()
    }

    override suspend fun alwaysGrants(manager: String?, sessionId: String): List<AlwaysGrant> {
        val body = executeJson(
            method = "GET",
            segments = listOf("api", "v1", "assistant", "conversations", sessionId, "always"),
            manager = manager,
        )
        return parseAlwaysGrants(body)
    }

    internal fun parseAlwaysGrants(body: JsonObject): List<AlwaysGrant> {
        // P2-5 / R36-P2-1 / R37-P2-2 / R37-P2-3: Reject missing/non-array `grants`, non-object entries, missing or
        // untrimmed/invalid key_hash (never trim before validating!), missing/non-string tool_name, or duplicate hashes.
        // Accept explicitly present empty `tool_name` ("") per `0368_assistant_always.sql:7` & `fleet_ix.go:2320-2323`!
        val arr = body["grants"] as? JsonArray
            ?: throw HubFailure(HubError.Protocol, "malformed always grants response", retryable = false)
        val seenHashes = HashSet<String>(arr.size)
        return try {
            arr.map { el ->
                val obj = el as? JsonObject
                    ?: throw HubFailure(HubError.Protocol, "malformed always grants entry", retryable = false)
                val rawHash = (obj["key_hash"] as? JsonPrimitive)?.takeIf { it.isString }?.content
                    ?: throw HubFailure(HubError.Protocol, "missing always grant key_hash", retryable = false)
                if (!SpatialAssistantGovernanceModel.isValidAlwaysGrantHash(rawHash)) {
                    throw HubFailure(HubError.Protocol, "invalid always grant key_hash", retryable = false)
                }
                val toolPrim = obj["tool_name"] as? JsonPrimitive
                if (toolPrim == null || !toolPrim.isString) {
                    throw HubFailure(HubError.Protocol, "missing always grant tool_name", retryable = false)
                }
                if (!seenHashes.add(rawHash)) {
                    throw HubFailure(HubError.Protocol, "duplicate always grant key_hash", retryable = false)
                }
                JsonCodec.decodeFromJsonElement(AlwaysGrant.serializer(), obj)
            }
        } catch (f: HubFailure) {
            throw f
        } catch (e: Exception) {
            throw HubFailure(HubError.Protocol, "malformed always grants entry", retryable = false, cause = e)
        }
    }

    override suspend fun taskTrust(manager: String?): List<TaskTrustKind> {
        val body = executeJson(
            method = "GET",
            segments = listOf("api", "v1", "task-trust"),
            manager = manager,
        )
        return parseTaskTrustKinds(body)
    }

    internal fun parseTaskTrustKinds(body: JsonObject): List<TaskTrustKind> {
        // P2-5 / R36-P2-1 / R37-P2-2: Reject missing/non-array `kinds`, non-object entries, missing/blank/padded
        // `key` (validate original untrimmed identity so decoding & revocation never diverge!), or duplicate keys!
        val arr = body["kinds"] as? JsonArray
            ?: throw HubFailure(HubError.Protocol, "malformed task trust response", retryable = false)
        val seenKeys = HashSet<String>(arr.size)
        return try {
            arr.map { el ->
                val obj = el as? JsonObject
                    ?: throw HubFailure(HubError.Protocol, "malformed task trust entry", retryable = false)
                val rawKey = (obj["key"] as? JsonPrimitive)?.takeIf { it.isString }?.content
                    ?: throw HubFailure(HubError.Protocol, "missing task trust key", retryable = false)
                if (rawKey.isBlank() || rawKey != rawKey.trim()) {
                    throw HubFailure(HubError.Protocol, "invalid task trust key", retryable = false)
                }
                if (!seenKeys.add(rawKey)) {
                    throw HubFailure(HubError.Protocol, "duplicate task trust key", retryable = false)
                }
                JsonCodec.decodeFromJsonElement(TaskTrustKind.serializer(), obj)
            }
        } catch (f: HubFailure) {
            throw f
        } catch (e: Exception) {
            throw HubFailure(HubError.Protocol, "malformed task trust entry", retryable = false, cause = e)
        }
    }

    override suspend fun standingAuthorizations(manager: String?): StandingAuthorizationList {
        val body = executeJson(
            method = "GET",
            segments = listOf("api", "v1", "assistant", "standing-authorizations"),
            manager = manager,
        )
        return parseStandingAuthorizations(body)
    }

    internal fun parseStandingAuthorizations(body: JsonObject): StandingAuthorizationList {
        // R36-P2-2 / R37-P2-2: Validate live standing-authorizations envelope & untrimmed IDs strictly instead of
        // allowing a missing `authorizations` array or malformed/padded/duplicate rows to become an authoritative list!
        val revPrim = body["revision"] as? JsonPrimitive
        val rev = revPrim?.takeUnless { it.isString }?.longOrNull
            ?: throw HubFailure(HubError.Protocol, "malformed standing authorizations revision", retryable = false)
        if (rev < 0L) {
            throw HubFailure(HubError.Protocol, "negative standing authorizations revision", retryable = false)
        }
        val arr = body["authorizations"] as? JsonArray
            ?: throw HubFailure(HubError.Protocol, "malformed standing authorizations list", retryable = false)
        val seenIds = HashSet<String>(arr.size)
        for (el in arr) {
            val obj = el as? JsonObject
                ?: throw HubFailure(HubError.Protocol, "malformed standing authorization entry", retryable = false)
            val id = (obj["id"] as? JsonPrimitive)?.takeIf { it.isString }?.content
                ?: throw HubFailure(HubError.Protocol, "missing standing authorization id", retryable = false)
            if (id.isBlank() || id != id.trim() || !seenIds.add(id)) {
                throw HubFailure(HubError.Protocol, "invalid or duplicate standing authorization id", retryable = false)
            }
        }
        val decoded = decodeStandingAuthorizations(body)
        if (decoded.authorizations.size != arr.size) {
            throw HubFailure(HubError.Protocol, "malformed standing authorization row", retryable = false)
        }
        return decoded
    }

    override suspend fun outboundMessages(manager: String?): OutboundMessagesState {
        val body = executeJson(
            method = "GET",
            segments = listOf("api", "v1", "assistant", "outbound-messages"),
            manager = manager,
        )
        return parseOutboundMessagesState(body)
    }

    /**
     * R19-P2-2: Require an explicit JSON boolean `agent_communication` field (matching server
     * `outbound_settings_approval.go:86`) so an empty `{}` or malformed 200 OK never silently decodes as `false`
     * and clears `outboundStateUnverified`!
     */
    internal fun parseOutboundMessagesState(body: JsonObject): OutboundMessagesState {
        val commEl = body["agent_communication"]
        if (commEl !is JsonPrimitive || commEl.isString || commEl.booleanOrNull == null) {
            throw HubFailure(HubError.Protocol, "malformed outbound messages response", retryable = false)
        }
        return decodeOutboundMessagesState(body)
    }

    override suspend fun setAgentCommunication(manager: String?, enabled: Boolean): OutboundApprovalResult =
        setAgentCommunicationInternal(manager, enabled, beforeEnqueueLocked = null)

    override suspend fun setAgentCommunicationAtomic(
        manager: String?,
        enabled: Boolean,
        beforeEnqueueLocked: () -> Boolean,
    ): OutboundApprovalResult =
        setAgentCommunicationInternal(manager, enabled, beforeEnqueueLocked = beforeEnqueueLocked)

    private suspend fun setAgentCommunicationInternal(
        manager: String?,
        enabled: Boolean,
        beforeEnqueueLocked: (() -> Boolean)?,
    ): OutboundApprovalResult {
        val body = executeJson(
            method = "POST",
            segments = listOf("api", "v1", "assistant", "outbound-messages"),
            manager = manager,
            body = JsonObject(mapOf("agent_communication" to JsonPrimitive(enabled))),
            beforeEnqueueLocked = beforeEnqueueLocked,
        )
        return decodeOutboundApprovalResult(body)
    }

    suspend fun outboundApprovalStatusAtomic(
        manager: String?,
        approvalId: String,
        beforeEnqueueLocked: () -> Boolean,
    ): OutboundApprovalStatus = try {
        val body = executeJson(
            method = "GET",
            segments = listOf("api", "v1", "assistant", "outbound-messages"),
            manager = manager,
            query = mapOf("approval" to approvalId),
            beforeEnqueueLocked = beforeEnqueueLocked,
        )
        decodeOutboundApprovalResult(body).status
    } catch (f: HubFailure) {
        if (f.status == 405 || f.status == 501) {
            throw OutboundMessagesUnsupportedException(f.message)
        }
        throw f
    }

    suspend fun revokeAlwaysGrantAtomic(
        manager: String?,
        sessionId: String,
        keyHash: String,
        beforeEnqueueLocked: () -> Boolean,
    ): Boolean {
        val body = executeJson(
            method = "DELETE",
            segments = listOf("api", "v1", "assistant", "conversations", sessionId, "always", keyHash),
            manager = manager,
            httpClient = compactClient,
            beforeEnqueueLocked = beforeEnqueueLocked,
        )
        return parseAlwaysGrantRevokeResult(body)
    }

    internal fun parseAlwaysGrantRevokeResult(body: JsonObject): Boolean {
        // R33-P1-3: Require explicit boolean `ok == true` and explicit boolean `restart_required` per
        // `server/internal/assistant/always.go:72-77` so empty `{}` or malformed DELETE acks preserve reset uncertainty!
        val okPrim = body["ok"] as? JsonPrimitive
        val ok = okPrim?.takeIf { !it.isString }?.booleanOrNull
        if (ok != true) {
            throw HubFailure(HubError.Protocol, "malformed always-grant revoke acknowledgement", retryable = false)
        }
        val restartPrim = body["restart_required"] as? JsonPrimitive
        return restartPrim?.takeIf { !it.isString }?.booleanOrNull
            ?: throw HubFailure(HubError.Protocol, "malformed always-grant restart_required flag", retryable = false)
    }

    suspend fun revokeStandingAuthorizationAtomic(
        manager: String?,
        id: String,
        beforeEnqueueLocked: () -> Boolean,
    ): Long {
        val body = executeJson(
            method = "DELETE",
            segments = listOf("api", "v1", "assistant", "standing-authorizations", id),
            manager = manager,
            beforeEnqueueLocked = beforeEnqueueLocked,
        )
        return parseStandingRevokeRevision(body)
    }

    internal fun parseStandingRevokeRevision(body: JsonObject): Long {
        // R34-P1-4: Require explicit non-string boolean `ok == true` AND explicit non-string non-negative integer
        // `revision` per `server/internal/assistant/standing_authorizations.go:390`!
        val okPrim = body["ok"] as? JsonPrimitive
        val ok = okPrim?.takeIf { !it.isString }?.booleanOrNull
        if (ok != true) {
            throw HubFailure(HubError.Protocol, "malformed standing revoke acknowledgement", retryable = false)
        }
        val revPrim = body["revision"] as? JsonPrimitive
        return revPrim?.takeIf { !it.isString }?.longOrNull?.takeIf { it >= 0L }
            ?: throw HubFailure(HubError.Protocol, "malformed standing revoke revision", retryable = false)
    }

    suspend fun revokeTaskTrustAtomic(
        manager: String?,
        key: String,
        beforeEnqueueLocked: () -> Boolean,
    ) {
        val body = executeJson(
            method = "DELETE",
            segments = listOf("api", "v1", "task-trust"),
            manager = manager,
            query = mapOf("key" to key),
            beforeEnqueueLocked = beforeEnqueueLocked,
        )
        parseTaskTrustRevokeResult(body)
    }

    internal fun parseTaskTrustRevokeResult(body: JsonObject) {
        // R34-P1-4: Require explicit non-string boolean `ok == true` per `server/internal/assistant/today.go:297`!
        val okPrim = body["ok"] as? JsonPrimitive
        val ok = okPrim?.takeIf { !it.isString }?.booleanOrNull
        if (ok != true) {
            throw HubFailure(HubError.Protocol, "malformed task-trust revoke acknowledgement", retryable = false)
        }
    }

    override suspend fun isExtensionInstalledLive(manager: String?, extensionId: String): Boolean =
        liveExtensionIdentity(manager, extensionId) != null

    override suspend fun liveExtensionIdentity(manager: String?, extensionId: String): SpatialLiveExtensionIdentity? = try {
        // R34-P1-2 / R35-P1-1 / R37-P1-1 / R37-P2-6: Non-kept single-extension detail route
        // (`server/internal/extmgr/extension_routes.go:480`) routes directly to the live manager, returns 404 when
        // remotely uninstalled or 503 when offline, and carries embedded ExtensionView + ExtensionDetail fields
        // (`id`, `version`, `source`, `market`, `name`, `attached`, `origin`, `revision`, `publisher`)!
        val body = executeJson(
            method = "GET",
            segments = listOf("api", "v1", "extensions", extensionId, "-", ""),
            manager = manager,
        )
        parseLiveExtensionIdentity(body, extensionId)
    } catch (f: HubFailure) {
        if (f.status == 404 && !f.code.equals("no_manager", ignoreCase = true)) {
            null
        } else {
            throw f
        }
    }

    internal fun parseLiveExtensionIdentity(
        body: JsonObject,
        expectedExtensionId: String,
    ): SpatialLiveExtensionIdentity {
        // R37-P2-6: Treat mismatched or missing 200 OK identity as a Protocol failure (never as a 404 uninstall tombstone!).
        val id = (body["id"] as? JsonPrimitive)?.takeIf { it.isString }?.content
        if (id != expectedExtensionId) {
            throw HubFailure(HubError.Protocol, "mismatched extension identity response", retryable = false)
        }
        val attachedEl = body["attached"]
        val attachedObj = when (attachedEl) {
            null, is JsonNull -> null
            is JsonObject -> attachedEl
            else -> throw HubFailure(HubError.Protocol, "malformed extension attached metadata", retryable = false)
        }
        val attachedVersion = (attachedObj?.get("version") as? JsonPrimitive)
            ?.takeIf { it.isString }
            ?.content
            ?.trim()
            ?.takeIf(String::isNotEmpty)
        val permsEl = body["permissions"]
        val permissionsSignature = when (permsEl) {
            null, is JsonNull -> null
            is JsonArray -> permsEl.map { el ->
                val pObj = el as? JsonObject
                    ?: throw HubFailure(HubError.Protocol, "malformed extension permission entry", retryable = false)
                val pKey = (pObj["key"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim().orEmpty()
                val pTitle = (pObj["title"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim().orEmpty()
                val pDetail = (pObj["detail"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim().orEmpty()
                "$pKey|$pTitle|$pDetail"
            }.sorted()
            else -> throw HubFailure(HubError.Protocol, "malformed extension permissions metadata", retryable = false)
        }
        return SpatialLiveExtensionIdentity(
            id = id,
            version = (body["version"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty),
            source = (body["source"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty),
            market = (body["market"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty),
            name = (body["name"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty),
            kind = (body["kind"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty),
            description = (body["description"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty),
            attached = attachedObj != null,
            attachedVersion = attachedVersion,
            origin = (body["origin"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty),
            revision = (body["revision"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty),
            publisher = (body["publisher"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty),
            homepage = (body["homepage"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty),
            permissionsSignature = permissionsSignature,
        )
    }

    suspend fun conversationCategories(
        manager: String?,
        sessionId: String,
    ): ConversationCategories {
        val body = executeJson(
            method = "GET",
            segments = listOf("api", "v1", "assistant", "conversations", sessionId, "categories"),
            manager = manager,
        )
        return parseConversationCategories(body)
    }

    suspend fun changeConversationCategoriesAtomic(
        manager: String?,
        sessionId: String,
        add: List<String>,
        remove: List<String>,
        beforeEnqueueLocked: () -> Boolean,
    ): ConversationCategories {
        val payload = JsonObject(
            buildMap {
                if (add.isNotEmpty()) put("add", JsonArray(add.map(::JsonPrimitive)))
                if (remove.isNotEmpty()) put("remove", JsonArray(remove.map(::JsonPrimitive)))
            },
        )
        val body = executeJson(
            method = "PUT",
            segments = listOf("api", "v1", "assistant", "conversations", sessionId, "categories"),
            manager = manager,
            body = payload,
            beforeEnqueueLocked = beforeEnqueueLocked,
        )
        return parseConversationCategories(body)
    }

    /**
     * R35-P2-8: Require explicit JSON string arrays for `categories`, `floor`, and `removed` matching
     * `server/internal/assistantwire/info_access.go:96-100` so blank/empty `{}` 2xx responses never decode as empty
     * category sets and falsely clear uncertainty!
     */
    internal fun parseConversationCategories(body: JsonObject): ConversationCategories {
        fun parseStringArray(key: String): List<String> {
            val arr = body[key] as? JsonArray
                ?: throw HubFailure(HubError.Protocol, "malformed conversation categories ($key)", retryable = false)
            return arr.map { el ->
                val prim = el as? JsonPrimitive
                if (prim == null || !prim.isString) {
                    throw HubFailure(HubError.Protocol, "malformed conversation category element ($key)", retryable = false)
                }
                prim.content
            }
        }
        return ConversationCategories(
            categories = parseStringArray("categories"),
            floor = parseStringArray("floor"),
            removed = parseStringArray("removed"),
        )
    }

    override suspend fun defaultManagerId(): String? = fetchDefaultManagerStatus().id

    override suspend fun defaultManagerStatus(): SpatialDefaultManagerStatus = fetchDefaultManagerStatus()

    private suspend fun fetchDefaultManagerStatus(): SpatialDefaultManagerStatus = try {
        val body = executeJson(
            method = "GET",
            segments = listOf("api", "v1", "managers"),
            manager = null,
        )
        parseDefaultManagerStatus(body)
    } catch (f: HubFailure) {
        if ((f.status == 404 && !f.code.equals("no_manager", ignoreCase = true)) || f.status == 405 || f.status == 501) {
            // R33-P1-1: Legacy hubs without /api/v1/managers have NO affirmative online confirmation!
            SpatialDefaultManagerStatus(id = null, online = false)
        } else {
            throw f
        }
    }

    internal fun parseDefaultManagerStatus(body: JsonObject): SpatialDefaultManagerStatus {
        // R37-P2-1: Resolve the concrete default manager ID consistently with HubManagers.kt:81-82 (top-level `default`,
        // else uniquely flagged `default: true` entry in `managers`), reject ambiguous rosters, and NEVER return
        // `online = true` with `id = null`!
        val hasTopDefault = body.containsKey("default")
        val topDefault = if (hasTopDefault) {
            val defEl = body["default"]
            if (defEl !is JsonPrimitive || !defEl.isString || defEl.content.isBlank()) {
                throw HubFailure(HubError.Protocol, "malformed default manager id", retryable = false)
            }
            defEl.content
        } else {
            null
        }
        val managersEl = body["managers"]
        if (managersEl == null) {
            if (!hasTopDefault) {
                throw HubFailure(HubError.Protocol, "malformed managers response", retryable = false)
            }
            return SpatialDefaultManagerStatus(id = topDefault, online = false)
        }
        val managersArr = managersEl as? JsonArray
            ?: throw HubFailure(HubError.Protocol, "malformed managers array", retryable = false)
        var matchedTopCount = 0
        var topOnline = false
        var flaggedCount = 0
        var flaggedId: String? = null
        var flaggedOnline = false
        val seenIds = HashSet<String>()
        val segmentsByManager = LinkedHashMap<String, Boolean>()
        for (el in managersArr) {
            val mObj = el as? JsonObject
                ?: throw HubFailure(HubError.Protocol, "malformed manager entry", retryable = false)
            val id = (mObj["id"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank)
            // R38-P2-4: Reject duplicate manager identities across the entire roster regardless of `default` placement!
            if (id != null && !seenIds.add(id)) {
                throw HubFailure(HubError.Protocol, "duplicate manager entry", retryable = false)
            }
            val isRowDefault = (mObj["default"] as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull == true
            val isRowOnline = (mObj["online"] as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull == true
            // R38-P2-12: Capture explicit boolean `assistant_segments` per manager (`server/internal/hub/managers.go:122`).
            if (id != null) {
                (mObj["assistant_segments"] as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull?.let { segFlag ->
                    segmentsByManager[id] = segFlag
                }
            }
            if (topDefault != null) {
                if (id == topDefault) {
                    matchedTopCount++
                    topOnline = isRowOnline
                }
            } else if (isRowDefault) {
                if (id == null) {
                    throw HubFailure(HubError.Protocol, "flagged default manager missing id", retryable = false)
                }
                flaggedCount++
                if (flaggedCount > 1) {
                    throw HubFailure(HubError.Protocol, "ambiguous default managers", retryable = false)
                }
                flaggedId = id
                flaggedOnline = isRowOnline
            }
        }
        if (topDefault != null) {
            return SpatialDefaultManagerStatus(
                id = topDefault,
                online = matchedTopCount == 1 && topOnline,
                segmentsByManager = segmentsByManager,
            )
        }
        if (flaggedCount == 1) {
            return SpatialDefaultManagerStatus(
                id = flaggedId,
                online = flaggedOnline && flaggedId != null,
                segmentsByManager = segmentsByManager,
            )
        }
        if (managersArr.isNotEmpty()) {
            throw HubFailure(HubError.Protocol, "ambiguous managers roster without default", retryable = false)
        }
        return SpatialDefaultManagerStatus(id = null, online = false, segmentsByManager = segmentsByManager)
    }

    internal fun parseDefaultManagerId(body: JsonObject): String? =
        parseDefaultManagerStatus(body).id

    override suspend fun extensionTrustSnapshot(): SpatialExtensionTrustSnapshot? =
        extensionTrustSnapshotFor(fetchDefaultManagerStatus().id)

    override suspend fun extensionTrustSnapshotFor(pinnedManagerId: String?): SpatialExtensionTrustSnapshot? {
        // P1-2 / P2-11: Pin GET/PUT/PATCH via X-Persona-Manager so live default-manager switches can never
        // redirect a PATCH to another manager!
        val body = try {
            executeJson(
                method = "GET",
                segments = listOf("api", "v1", "assistant", "extension-trust"),
                manager = pinnedManagerId,
            )
        } catch (f: HubFailure) {
            if ((f.status == 404 && !f.code.equals("no_manager", ignoreCase = true)) || f.status == 405) {
                return null
            } else {
                throw f
            }
        }
        return parseExtensionTrustSnapshot(body, pinnedManagerId)
    }

    internal fun parseExtensionTrustSnapshot(
        body: JsonObject,
        pinnedManagerId: String?,
    ): SpatialExtensionTrustSnapshot {
        // P2-3: Validate default_revision AND require `items` array on 200 OK instead of silently treating malformed 200 as Unsupported!
        val defaultRevEl = body["default_revision"]
        val defaultRev = when {
            !body.containsKey("default_revision") -> null
            defaultRevEl is JsonPrimitive && defaultRevEl.isString && defaultRevEl.content.isNotBlank() -> defaultRevEl.content
            else -> throw HubFailure(HubError.Protocol, "malformed extension trust default revision", retryable = false)
        }
        val itemsArray = body["items"] as? JsonArray
            ?: throw HubFailure(HubError.Protocol, "malformed extension trust snapshot", retryable = false)
        // P2-5: Reject malformed rows instead of silently dropping them into unconfigured extensions!
        val items = ArrayList<SpatialExtensionTrustItem>(itemsArray.size)
        for (el in itemsArray) {
            val obj = el as? JsonObject
                ?: throw HubFailure(HubError.Protocol, "malformed extension trust snapshot row", retryable = false)
            val parsed = parseExtensionTrustItem(obj)
                ?: throw HubFailure(HubError.Protocol, "malformed extension trust snapshot row", retryable = false)
            items += parsed
        }
        val supportsPatch = (body["supports_grant_patch"] as? JsonPrimitive)?.booleanOrNull == true
        return SpatialExtensionTrustSnapshot(
            items = items,
            defaultRevision = defaultRev,
            supportsGrantPatch = supportsPatch,
            managerId = pinnedManagerId,
        )
    }

    override suspend fun replaceExtensionTrust(
        manager: String?,
        extensionId: String,
        trust: String,
        categories: List<String>,
        expectedRevision: String?,
    ): SpatialExtensionTrustItem =
        replaceExtensionTrustInternal(manager, extensionId, trust, categories, expectedRevision, beforeEnqueueLocked = null)

    override suspend fun replaceExtensionTrustAtomic(
        manager: String?,
        extensionId: String,
        trust: String,
        categories: List<String>,
        expectedRevision: String?,
        beforeEnqueueLocked: () -> Boolean,
    ): SpatialExtensionTrustItem =
        replaceExtensionTrustInternal(manager, extensionId, trust, categories, expectedRevision, beforeEnqueueLocked = beforeEnqueueLocked)

    private suspend fun replaceExtensionTrustInternal(
        manager: String?,
        extensionId: String,
        trust: String,
        categories: List<String>,
        expectedRevision: String?,
        beforeEnqueueLocked: (() -> Boolean)?,
    ): SpatialExtensionTrustItem {
        val payload = JsonObject(
            buildMap {
                put("trust", JsonPrimitive(trust))
                put("categories", JsonArray(categories.map(::JsonPrimitive)))
                if (expectedRevision != null) {
                    put("expected_revision", JsonPrimitive(expectedRevision))
                }
            },
        )
        val body = executeJson(
            method = "PUT",
            segments = listOf("api", "v1", "assistant", "extension-trust", extensionId),
            manager = manager,
            body = payload,
            parseTrustConflict = true,
            conflictExtensionId = extensionId,
            beforeEnqueueLocked = beforeEnqueueLocked,
        )
        return parseExtensionTrustItem(body)
            ?.takeIf { it.extension == extensionId }
            ?: throw HubFailure(HubError.Protocol, "malformed extension trust response", retryable = false)
    }

    override suspend fun patchExtensionGrant(
        manager: String?,
        extensionId: String,
        category: String,
        grant: Boolean,
    ): SpatialExtensionTrustItem =
        patchExtensionGrantInternal(manager, extensionId, category, grant, beforeEnqueueLocked = null)

    override suspend fun patchExtensionGrantAtomic(
        manager: String?,
        extensionId: String,
        category: String,
        grant: Boolean,
        beforeEnqueueLocked: () -> Boolean,
    ): SpatialExtensionTrustItem =
        patchExtensionGrantInternal(manager, extensionId, category, grant, beforeEnqueueLocked = beforeEnqueueLocked)

    private suspend fun patchExtensionGrantInternal(
        manager: String?,
        extensionId: String,
        category: String,
        grant: Boolean,
        beforeEnqueueLocked: (() -> Boolean)?,
    ): SpatialExtensionTrustItem {
        val payload = JsonObject(
            mapOf(
                "category" to JsonPrimitive(category),
                "action" to JsonPrimitive(if (grant) "grant" else "revoke"),
            ),
        )
        val body = executeJson(
            method = "PATCH",
            segments = listOf("api", "v1", "assistant", "extension-trust", extensionId),
            manager = manager,
            body = payload,
            parseTrustConflict = true,
            conflictExtensionId = extensionId,
            beforeEnqueueLocked = beforeEnqueueLocked,
        )
        return parseExtensionTrustItem(body)
            ?.takeIf { it.extension == extensionId }
            ?: throw HubFailure(HubError.Protocol, "malformed extension trust response", retryable = false)
    }

    override suspend fun skills(manager: String?): AssistantSkills = try {
        val body = executeJson(
            method = "GET",
            segments = listOf("api", "v1", "skills"),
            manager = manager,
        )
        parseSkills(body)
    } catch (f: HubFailure) {
        // P2-1: Only HTTP 409 ("no assistant machine") is a definitive AssistantRefused; 5xx remains HubFailure!
        val code = f.code
        if (f.status == 409 && !code.isNullOrBlank()) {
            throw AssistantRefused(code, f.detail ?: f.message)
        }
        throw f
    }

    internal fun parseSkills(body: JsonObject): AssistantSkills {
        // P2-9 / R21-P1-4: Require valid skills array AND non-blank authoritative string machine_id!
        val arr = body["skills"] as? JsonArray
            ?: throw HubFailure(HubError.Protocol, "malformed skills response", retryable = false)
        val machineIdPrim = body["machine_id"] as? JsonPrimitive
        if (machineIdPrim == null || !machineIdPrim.isString || machineIdPrim.content.isBlank()) {
            throw HubFailure(HubError.Protocol, "missing skills machine_id", retryable = false)
        }
        val machineId = machineIdPrim.content
        val machine = (body["machine"] as? JsonPrimitive)?.takeIf { it.isString }?.content
        val items = try {
            arr.map {
                JsonCodec.decodeFromJsonElement(persona.core.contracts.api.AgentSkill.serializer(), it)
            }.filter { it.name.isNotBlank() }
        } catch (e: Exception) {
            throw HubFailure(HubError.Protocol, "malformed skills entry", retryable = false, cause = e)
        }
        return AssistantSkills(machineId = machineId, machine = machine, skills = items)
    }

    override suspend fun inspectSkill(
        manager: String?,
        machineId: String?,
        skillName: String,
        file: String,
    ): SpatialSkillInspection {
        // R21-P1-4: Omit machine_id for scope=shared (matching web client; server always resolves current assistant machine).
        val query = buildMap {
            put("kind", "skill")
            put("name", skillName)
            put("scope", "shared")
            put("file", file)
        }
        val body = executeJson(
            method = "GET",
            segments = listOf("api", "v1", "assistant", "capabilities", "inspect"),
            manager = manager,
            query = query,
        )
        return parseSkillInspection(body, fallbackFile = file, expectedScope = "shared", expectedFile = file)
    }

    internal fun parseSkillInspection(
        body: JsonObject,
        fallbackFile: String,
        expectedScope: String = "shared",
        expectedFile: String = fallbackFile,
    ): SpatialSkillInspection {
        // P2-4 / R39-P2-8 / R40-P2-10: Enforce strict typed decoding against Go `CapabilitySkillInspection`
        // (`server/internal/assistantwire/capability_inspect.go:108-130` & `inspect_http.go:119-124`)!
        // Require `kind == "skill"`, `scope in {shared, cli}`, non-blank `name`, valid `status`, non-null string
        // `active_file` (never substituting `fallbackFile` over missing/null/blank!), non-null string `content`,
        // non-null non-negative ints `total_bytes`/`content_bytes`, non-null non-string bool `truncated`, and
        // present `files` (`JsonArray` or `JsonNull` for Go nil slice) with typed `path` & `size_bytes` entries.
        fun strictRequiredString(field: String, allowEmpty: Boolean = true): String {
            if (!body.containsKey(field) || body[field] is JsonNull) {
                throw HubFailure(HubError.Protocol, "missing skill inspection $field", retryable = false)
            }
            val prim = body[field] as? JsonPrimitive
            if (prim == null || !prim.isString) {
                throw HubFailure(HubError.Protocol, "malformed skill inspection $field", retryable = false)
            }
            if (!allowEmpty && prim.content.isBlank()) {
                throw HubFailure(HubError.Protocol, "blank skill inspection $field", retryable = false)
            }
            return prim.content
        }
        fun strictOptionalString(field: String): String? {
            if (!body.containsKey(field) || body[field] is JsonNull) return null
            val prim = body[field] as? JsonPrimitive
            if (prim == null || !prim.isString) {
                throw HubFailure(HubError.Protocol, "malformed skill inspection $field", retryable = false)
            }
            return prim.content
        }
        fun strictRequiredNonNegativeLong(field: String): Long {
            if (!body.containsKey(field) || body[field] is JsonNull) {
                throw HubFailure(HubError.Protocol, "missing skill inspection $field", retryable = false)
            }
            val prim = body[field] as? JsonPrimitive
            val value = prim?.takeIf { !it.isString }?.longOrNull
            if (value == null || value < 0L) {
                throw HubFailure(HubError.Protocol, "malformed skill inspection $field", retryable = false)
            }
            return value
        }
        val kindRaw = strictRequiredString("kind", allowEmpty = false)
        if (kindRaw != "skill") {
            throw HubFailure(HubError.Protocol, "invalid skill inspection kind", retryable = false)
        }
        val scopeRaw = strictRequiredString("scope", allowEmpty = false)
        if (scopeRaw !in VALID_SKILL_INSPECT_SCOPES || scopeRaw != expectedScope) {
            throw HubFailure(HubError.Protocol, "invalid skill inspection scope", retryable = false)
        }
        val nameRaw = strictRequiredString("name", allowEmpty = false)
        val statusRaw = strictRequiredString("status", allowEmpty = false)
        if (statusRaw !in VALID_SKILL_INSPECT_STATUSES) {
            throw HubFailure(HubError.Protocol, "invalid skill inspection status", retryable = false)
        }
        val source = strictOptionalString("source")
        val statusText = strictOptionalString("status_text")
        val activeFileRaw = strictRequiredString("active_file", allowEmpty = statusRaw != "ready")
        if (statusRaw == "ready" && (!SpatialAssistantGovernanceModel.isValidSkillInspectFile(activeFileRaw) || activeFileRaw != expectedFile)) {
            throw HubFailure(HubError.Protocol, "invalid skill inspection active_file", retryable = false)
        }
        if (statusRaw != "ready" && activeFileRaw.isNotEmpty() && !SpatialAssistantGovernanceModel.isValidSkillInspectFile(activeFileRaw)) {
            throw HubFailure(HubError.Protocol, "invalid skill inspection active_file", retryable = false)
        }
        val contentRaw = strictRequiredString("content", allowEmpty = true)
        val totalBytes = strictRequiredNonNegativeLong("total_bytes")
        val contentBytes = strictRequiredNonNegativeLong("content_bytes")
        val truncEl = body["truncated"]
        val truncated = if (truncEl == null || truncEl is JsonNull) {
            throw HubFailure(HubError.Protocol, "missing skill inspection truncated", retryable = false)
        } else {
            val prim = truncEl as? JsonPrimitive
            if (prim == null || prim.isString || prim.booleanOrNull == null) {
                throw HubFailure(HubError.Protocol, "malformed skill inspection truncated", retryable = false)
            }
            prim.booleanOrNull == true
        }
        if (!body.containsKey("files")) {
            throw HubFailure(HubError.Protocol, "missing skill inspection files", retryable = false)
        }
        val files = if (body["files"] is JsonNull) {
            emptyList()
        } else {
            val filesArr = body["files"] as? JsonArray
                ?: throw HubFailure(HubError.Protocol, "malformed skill inspection files", retryable = false)
            filesArr.map { el ->
                val obj = el as? JsonObject
                    ?: throw HubFailure(HubError.Protocol, "malformed skill inspection file entry", retryable = false)
                val pathPrim = obj["path"] as? JsonPrimitive
                if (pathPrim == null || !pathPrim.isString || pathPrim.content.isBlank()) {
                    throw HubFailure(HubError.Protocol, "malformed skill inspection file path", retryable = false)
                }
                val sizeEl = obj["size_bytes"]
                val size = when (sizeEl) {
                    is JsonPrimitive -> {
                        val v = sizeEl.takeIf { !it.isString }?.longOrNull
                        if (v == null || v < 0L) {
                            throw HubFailure(HubError.Protocol, "malformed skill inspection file size", retryable = false)
                        }
                        v
                    }
                    else -> throw HubFailure(HubError.Protocol, "malformed skill inspection file size", retryable = false)
                }
                SpatialSkillInspectFile(path = pathPrim.content, sizeBytes = size)
            }
        }
        // R22-P2-6: Distinguish genuine omission/JSON null from malformed present `machine_id` (numeric/blank/object)!
        val responseMachineId = if (!body.containsKey("machine_id") || body["machine_id"] is JsonNull) {
            null
        } else {
            val midPrim = body["machine_id"] as? JsonPrimitive
            if (midPrim == null || !midPrim.isString || midPrim.content.isBlank()) {
                throw HubFailure(HubError.Protocol, "malformed skill inspection machine_id", retryable = false)
            }
            midPrim.content
        }
        val resolvedActiveFile = if (activeFileRaw.isNotEmpty()) activeFileRaw else fallbackFile
        return SpatialSkillInspection(
            name = nameRaw,
            source = source,
            machineId = responseMachineId,
            status = statusRaw,
            statusText = statusText,
            totalBytes = totalBytes,
            files = files,
            activeFile = resolvedActiveFile,
            content = contentRaw,
            contentBytes = contentBytes,
            truncated = truncated,
        )
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun executeJson(
        method: String,
        segments: List<String>,
        manager: String?,
        query: Map<String, String> = emptyMap(),
        body: JsonObject? = null,
        parseTrustConflict: Boolean = false,
        conflictExtensionId: String? = null,
        httpClient: OkHttpClient = client,
        beforeEnqueueLocked: (() -> Boolean)? = null,
    ): JsonObject {
        if (!isCurrent()) throw CancellationException("Hub connection superseded")
        val root = baseUrl.trimEnd('/').toHttpUrlOrNull()
            ?: throw HubFailure(HubError.Unreachable, "invalid hub url", retryable = false)
        val urlBuilder = root.newBuilder()
        segments.forEach { urlBuilder.addPathSegment(it) }
        query.forEach { (k, v) -> urlBuilder.addQueryParameter(k, v) }
        val reqBody = body?.toString()?.toRequestBody(jsonMediaType)
        val reqBuilder = Request.Builder()
            .url(urlBuilder.build())
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
        if (!manager.isNullOrBlank()) {
            reqBuilder.header(ManagerHeader, manager)
        }
        reqBuilder.method(method, reqBody)
        val call = httpClient.newCall(reqBuilder.build())
        val responseDeferred = CompletableDeferred<Response>()
        val callback = object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                responseDeferred.completeExceptionally(HubFailure.from(e))
            }

            override fun onResponse(call: Call, response: Response) {
                // P2-12: Guarantee response.close() if coroutine already cancelled before onResponse!
                if (!responseDeferred.complete(response)) {
                    response.close()
                }
            }
        }
        // R32-P1-1: Combine final scope/precondition validation, sequence reservation, and non-suspending
        // call.enqueue(callback) inside ONE SINGLE hubStorageLock critical section; await response outside it!
        if (beforeEnqueueLocked != null) {
            val outcome = synchronized(hubStorageLock) {
                when {
                    !isCurrent() -> -1
                    !beforeEnqueueLocked() -> 0
                    else -> {
                        call.enqueue(callback)
                        1
                    }
                }
            }
            if (outcome < 0) throw CancellationException("Hub connection superseded")
            if (outcome == 0) throw SpatialDispatchAbortedException()
        } else {
            call.enqueue(callback)
        }
        val response = try {
            responseDeferred.await()
        } catch (ce: CancellationException) {
            call.cancel()
            responseDeferred.cancel()
            if (responseDeferred.isCompleted &&
                !responseDeferred.isCancelled &&
                responseDeferred.getCompletionExceptionOrNull() == null
            ) {
                try {
                    responseDeferred.getCompleted().close()
                } catch (_: Throwable) {
                    // Best-effort close on cancellation race.
                }
            }
            throw ce
        }
        response.use { res ->
            if (!isCurrent()) throw CancellationException("Hub connection superseded")
            if (!res.isSuccessful) {
                if (parseTrustConflict && res.code == 409) {
                    val peeked = try {
                        res.peekBody(65_536L).string()
                    } catch (_: Exception) {
                        ""
                    }
                    val parsed = try {
                        if (peeked.isBlank()) null else JsonCodec.parseToJsonElement(peeked).jsonObject
                    } catch (_: Exception) {
                        null
                    }
                    val code = (parsed?.get("code") as? JsonPrimitive)?.contentOrNull
                    if (code == "extension_trust_moved") {
                        val currentObj = parsed["current"] as? JsonObject
                        val currentItem = currentObj?.let(::parseExtensionTrustItem)?.takeIf {
                            conflictExtensionId == null || it.extension == conflictExtensionId
                        }
                        val msg = (parsed["error"] as? JsonPrimitive)?.contentOrNull ?: code
                        throw SpatialExtensionTrustMovedException(current = currentItem, detail = msg)
                    }
                }
                throw HubFailure.from(res)
            }
            val text = res.body?.string().orEmpty()
            return if (text.isBlank()) {
                JsonObject(emptyMap())
            } else {
                try {
                    JsonCodec.parseToJsonElement(text).jsonObject
                } catch (e: Exception) {
                    throw HubFailure(HubError.Protocol, "invalid governance JSON", retryable = false, cause = e)
                }
            }
        }
    }

    internal fun parseExtensionTrustItem(obj: JsonObject): SpatialExtensionTrustItem? {
        val extPrim = obj["extension"] as? JsonPrimitive ?: return null
        if (!extPrim.isString) return null
        val ext = extPrim.content.takeIf(String::isNotBlank) ?: return null
        val trustPrim = obj["trust"] as? JsonPrimitive ?: return null
        if (!trustPrim.isString) return null
        val trust = trustPrim.content
            .takeIf { it == ExtensionTrust.OWNER || it == ExtensionTrust.THIRD_PARTY }
            ?: return null
        // P2-4 / P2-7: Reject explicit JSON nulls and non-array/non-string field types on present keys!
        val cats = if (!obj.containsKey("categories")) {
            emptyList()
        } else {
            val catsEl = obj["categories"]
            if (catsEl !is JsonArray) return null
            val parsed = ArrayList<String>(catsEl.size)
            for (el in catsEl) {
                val prim = el as? JsonPrimitive ?: return null
                if (!prim.isString) return null
                parsed += prim.content
            }
            parsed
        }
        // P2-3: Reject present blank `revision` strings instead of silently converting to null!
        val rev = if (!obj.containsKey("revision")) {
            null
        } else {
            val revEl = obj["revision"]
            if (revEl !is JsonPrimitive || !revEl.isString || revEl.content.isBlank()) return null
            revEl.content
        }
        return SpatialExtensionTrustItem(
            extension = ext,
            trust = trust,
            categories = cats,
            revision = rev,
        )
    }

    private companion object {
        val VALID_SKILL_INSPECT_STATUSES = setOf("ready", "offline", "unavailable", "not_found")
        val VALID_SKILL_INSPECT_SCOPES = setOf("shared", "cli")
    }
}
