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
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.longOrNull
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import persona.core.contracts.JsonCodec
import persona.core.contracts.ModelPick
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantLaunchers
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantReadiness
import persona.core.contracts.api.AssistantReadinessFeature
import persona.core.contracts.api.ConversationSwitchRequest
import persona.core.contracts.api.ConversationSwitchState
import persona.core.contracts.api.LastGoodRestore
import persona.core.contracts.api.LastGoodSpec
import persona.core.contracts.api.LauncherModels
import persona.core.contracts.api.ModelRole
import persona.core.contracts.api.ModelRoleSave
import persona.core.contracts.api.ModelRolesUnavailable
import persona.core.contracts.api.ModelRolesView
import persona.core.contracts.api.ReadinessProbe
import persona.core.contracts.api.ResolvedBinding
import persona.core.contracts.api.SUPERVISE_ROLE
import persona.core.demo.DemoHub
import persona.core.domain.models.PersonaModelPanel
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.ManagerHeader
import persona.core.hub.OkHttpHubConnection
import java.io.IOException
import java.time.Instant
import java.util.UUID
import java.util.concurrent.TimeUnit
import kotlin.coroutines.resumeWithException

internal fun deleteModelPickUrl(root: HttpUrl, session: SessionKey): HttpUrl =
    root.newBuilder()
        .addPathSegments("api/v1/assistant/conversations")
        .addPathSegment(session.sessionId)
        .addPathSegment("model")
        .apply { if (session.machineId.isNotBlank()) addQueryParameter("machine_id", session.machineId) }
        .build()

/**
 * Coordinates Wave 43 native Assistant Model Picker, explicit cross-engine conversation switch,
 * Collaboration Model Roles, and Assistant Readiness Probe.
 *
 * Concurrency invariants:
 * - Every read and write checks [currentGenLocked] under [hubStorageLock] and drops stale hub generations.
 * - Independent monotonic fences ([refreshSeq], [modelsLoadSeq], [mutationSeq], [probeSeq]) isolate
 *   concurrent refreshes, launcher model lookups, mutations, and live probes.
 * - Manager-scoped routes bind `api.forManager(activeManager)` (or `forManager(null)` for default assistant).
 * - Explicit cross-engine switch preserves `operationId` and `expectedEpoch` across retries after uncertain failures.
 */
internal class SpatialAssistantModelsCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val idGenerator: () -> String = { UUID.randomUUID().toString() },
    private val nowIsoProvider: () -> String = { Instant.now().toString() },
    private val defaultManagerDiscovery: SpatialDefaultManagerDiscovery = SpatialDefaultManagerDiscovery(),
    private val seedSessionModelPickLocked: (Session?) -> Unit = {},
    private val markLocalModelPickMutationLocked: (SessionKey) -> Unit = {},
    private val markLocalModelPickClearedLocked: ((SessionKey, String?, String?, Long, ModelPick?, ModelPick?) -> Unit)? = null,
    private val currentClearGuardFallbackLocked: (SessionKey) -> Pair<Boolean, ModelPick?> = { false to null },
    private val fenceInFlightSessionReconcilesLocked: (SessionKey) -> Unit = {},
    private val hasRetiredLauncherOnlyBeforeImageLocked: (SessionKey) -> Boolean = { false },
    private val retireLawfulLauncherOnlyBeforeImagesLocked: (SessionKey) -> Unit = {},
    private val isStaleRetiredPreClearPickLocked: (SessionKey, ModelPick?) -> Boolean = { _, _ -> false },
    private val onClearConvergedLocked: (SessionKey) -> Unit = {},
    private val onWsOrInFlightClearConvergedLocked: (SessionKey) -> Unit = onClearConvergedLocked,
    private val recordCommittedSessionModelPickLocked: (SessionKey, String?, ModelPick?, String?, Long) -> Unit = { _, _, _, _, _ -> },
    private val recordCommittedSessionModelPickWithGuardLocked: ((SessionKey, String?, ModelPick?, String?, Long, ExpectedSupersededPick?) -> Unit)? = null,
    private val sessionModelPickEventSeqLocked: (SessionKey) -> Long = { 0L },
    private val reconcileAuthoritativeSession: (suspend (hubGen: Long, sessionKey: SessionKey, expectedManager: String?, expectedEffectiveManager: String?, expectedDefaultEpoch: Long) -> SessionReconcileOutcome)? = null,
    private val reconcileClearedSession: (suspend (hubGen: Long, sessionKey: SessionKey, expectedManager: String?, expectedEffectiveManager: String?, expectedDefaultEpoch: Long, expectedClearedPick: ModelPick?) -> SessionReconcileOutcome)? = null,
    private val reconcileRestoredSession: (suspend (hubGen: Long, sessionKey: SessionKey, expectedManager: String?, expectedEffectiveManager: String?, expectedDefaultEpoch: Long, expectedSupersededPick: ExpectedSupersededPick?) -> SessionReconcileOutcome)? = null,
    private val sessionLocalMutationSeqLocked: ((SessionKey) -> Long)? = null,
    private val reconcileSessionWithOriginMutation: (suspend (
        hubGen: Long,
        sessionKey: SessionKey,
        expectedManager: String?,
        expectedEffectiveManager: String?,
        expectedDefaultEpoch: Long,
        expectedClearedPick: ModelPick?,
        expectedSupersededPick: ExpectedSupersededPick?,
        isClearReconcile: Boolean,
        expectedMutationSeq: Long?,
    ) -> SessionReconcileOutcome)? = null,
    private val onDefaultManagerDiscoveryForbiddenLocked: (hubGen: Long) -> Unit = {},
) {
    @Volatile
    internal var assistantManagementOverride: AssistantManagement? = null

    @Volatile
    internal var defaultManagerIdOverride: (suspend () -> String?)? = null

    @Volatile
    internal var submitConversationSwitchPhaseOverride: (suspend (SessionKey, ConversationSwitchRequest) -> String)? = null

    /** R37-P2-19: Test hook returning `(operationId, phase)` to test receipt correlation & uncertain 2xx retention. */
    @Volatile
    internal var submitConversationSwitchReceiptOverride: (suspend (SessionKey, ConversationSwitchRequest) -> Pair<String?, String?>)? = null

    /** R37-P2-13: Test hook supplying affirmative active non-root segment evidence (`active.Ordinal > 1`). */
    @Volatile
    internal var activeNonRootSegmentOverride: (suspend (SessionKey) -> Boolean)? = null

    /** R39-P2-9: Test hook supplying `/items?limit=1` `clear_floor_seq` presence (`ClearFloorOrdinal >= 2`). */
    @Volatile
    internal var itemsClearFloorOverride: (suspend (SessionKey) -> Boolean)? = null

    /** R36-P1-3: Deterministic test hook invoked immediately before switch enqueue critical section. */
    @Volatile
    internal var onBeforeSwitchEnqueueForTest: (() -> Unit)? = null

    private var refreshJob: Job? = null
    private var modelsLoadJob: Job? = null
    private var mutationJob: Job? = null
    private var probeJob: Job? = null
    private var refreshSeq: Long = 0L
    private var modelsLoadSeq: Long = 0L
    private var mutationSeq: Long = 0L
    private var probeSeq: Long = 0L
    private var rolesSnapshotVersion: Long = 0L
    private var readinessSnapshotVersion: Long = 0L
    private val rolesWriteEpochs = HashMap<String?, Long>()
    private val readinessWriteEpochs = HashMap<String?, Long>()
    // R20-P2-4 / R21-P2-2: Key last committed/observed roles revision by concrete effectiveManager (matching rolesWriteEpochs)
    // so explicit and default representations of the same manager share ONE monotonic revision watermark!
    private val lastCommittedRolesRevision = HashMap<String?, Long>()
    // R21-P2-5 / R21-P2-6: Monotonic per-manager denial counter bumped whenever roles becomes Forbidden or Unsupported
    // so an older suspended refresh can NEVER treat its stale revision as strictly newer than a denied null view!
    private val rolesDeniedVersions = HashMap<String?, Long>()
    // R20-P2-7: Isolate authoritative session reconciliations per SessionKey outside mutationJob so subsequent
    // role/readiness mutations cannot cancel an in-flight chatTransport.sessions() reconciliation!
    private val sessionReconcileJobs = HashMap<SessionKey, Job>()
    private val sessionReconcileSeqs = HashMap<SessionKey, Long>()
    // R22-P2-3 / R24-P2-2: Retain sessions whose post-clear authoritative sessions() reconciliation failed
    // keyed by concrete (manager, effectiveManager, pinnedManagerEpoch, sessionKey) so A->B handovers never collide!
    private data class PendingClearScope(
        val manager: String?,
        val effectiveManager: String?,
        val pinnedManagerEpoch: Long,
        val sessionKey: SessionKey,
    )

    private val launcherRestrictedVersions = HashMap<Pair<String?, String?>, Long>()
    private val lastGoodRestrictedVersions = HashMap<Pair<String?, SessionKey>, Long>()
    // R35-P2-14: Track whether a session's last-good endpoint is CURRENTLY denied vs already recovered by a newer GET
    // so a delayed restore noticing an earlier denial never wipes a newer recovered Last Good card!
    private val lastGoodCurrentlyDenied = HashMap<Pair<String?, SessionKey>, Boolean>()
    // R32-P2-3: Per-section causal fetch-start ordering across Launchers, LastGood, Roles, and Readiness so an
    // older cancelled GET returning 403/Unsupported can NEVER erase a newer accessible snapshot!
    private var launchersFetchStartSeq: Long = 0L
    private val launchersSnapshotVersions = HashMap<Pair<String?, String?>, Long>()
    private val launchersCommittedFetchStartSeq = HashMap<Pair<String?, String?>, Long>()
    private var lastGoodFetchStartSeq: Long = 0L
    private val lastGoodSnapshotVersions = HashMap<Pair<String?, SessionKey>, Long>()
    private val lastGoodCommittedFetchStartSeq = HashMap<Pair<String?, SessionKey>, Long>()
    private var rolesFetchStartSeq: Long = 0L
    private val rolesCommittedFetchStartSeq = HashMap<String?, Long>()
    private var readinessFetchStartSeq: Long = 0L
    private val readinessCommittedFetchStartSeq = HashMap<String?, Long>()
    // R28-P1-3 / R29-P1-4: Track definitively restricted (Forbidden / NotSupported) launcher model catalogs per
    // (effectiveManager, machineId, launcherName) with shared monotonic request/commit sequence ordering across
    // BOTH refresh() and selectLauncher() so an older catalog success can NEVER erase a newer direct 403/Unsupported!
    private val restrictedLauncherModels = HashMap<Triple<String?, String?, String>, SpatialAssistantModelsErrorKind>()
    private var launcherModelsTargetSeq: Long = 0L
    private val launcherModelsCommittedSeqByTarget = HashMap<Triple<String?, String?, String>, Long>()
    private var pendingClearSeq: Long = 0L
    private val clearOperationSeqByScope = HashMap<PendingClearScope, Long>()
    private val clearReconcileInFlightByScope = HashMap<PendingClearScope, Int>()
    private val pendingClearReconcileSessions = LinkedHashMap<PendingClearScope, Long>()
    private val preClearPickByScope = HashMap<PendingClearScope, ModelPick>()
    private val clearOriginMutationSeqByScope = HashMap<PendingClearScope, Long>()
    private val clearAllowsLauncherOnlyByScope = HashMap<PendingClearScope, Boolean>()
    private val expiredInFlightClearScopes = HashSet<PendingClearScope>()
    // R47-P2-11 / R48-P2-8 / R48-P2-9: Track initial in-flight clear scopes that already received a non-stale
    // authoritative row OR were already migrated/superseded so a still-suspended E1 lookup can NEVER be migrated
    // a second time AND NEVER invoke `onClearConvergedLocked` to delete E2's active runtime guard!
    private val convergedInFlightClearScopes = HashSet<PendingClearScope>()
    private val retiredInFlightClearScopes = HashSet<PendingClearScope>()
    private val clearPendingFeedbackNonceByScope = HashMap<PendingClearScope, Long>()
    // R46-P2-13: Track each session's reset contract (root vs non-root launcher-only) for active clear confirmation
    // banners so an intervening authoritative model pick (e.g. WebSocket pick B) immediately clears or suppresses
    // any contradicted `ModelPickCleared` / `ModelPickClearConfirmed` notice!
    private val confirmedClearAllowsLauncherOnlyBySession = HashMap<SessionKey, Boolean>()
    // R32-P2-7 / R32-P2-8 / R36-P2-12: Queue session & clear reconciliations that completed while default ownership
    // was unresolved/invalidated, preserving reconciliation kind, nullable before-image guard, and mutation identity!
    private enum class DeferredSessionReconcileKind {
        Generic,
        Restore,
    }

    private data class DeferredSessionReconcileEntry(
        val hubGen: Long,
        val manager: String? = null,
        val kind: DeferredSessionReconcileKind = DeferredSessionReconcileKind.Generic,
        val expectedSupersededPick: ExpectedSupersededPick? = null,
        val mutationSeq: Long = 0L,
        val localMutationSeq: Long? = null,
    )

    private val pendingDeferredSessionReconciles = LinkedHashMap<Pair<String?, SessionKey>, DeferredSessionReconcileEntry>()
    private val pendingDeferredClearReconciles = LinkedHashMap<Pair<String?, SessionKey>, Long>()
    private val deferredPreClearPickByScope = HashMap<Pair<String?, SessionKey>, ModelPick>()
    private val deferredClearOriginMutationSeqByScope = HashMap<Pair<String?, SessionKey>, Long>()
    private val deferredClearAllowsLauncherOnlyByScope = HashMap<Pair<String?, SessionKey>, Boolean>()

    private fun findPendingClearTokenForScopeLocked(
        manager: String?,
        effectiveManager: String?,
        pinnedEpoch: Long,
        sessionKey: SessionKey?,
    ): Long? {
        if (sessionKey == null) return null
        return pendingClearReconcileSessions.entries.firstOrNull { (entry, _) ->
            entry.sessionKey == sessionKey &&
                entry.manager == manager &&
                entry.effectiveManager == effectiveManager &&
                (manager != null || entry.pinnedManagerEpoch == pinnedEpoch)
        }?.value
    }

    private fun hasPendingClearForScopeLocked(
        manager: String?,
        effectiveManager: String?,
        pinnedEpoch: Long,
        sessionKey: SessionKey?,
    ): Boolean = findPendingClearTokenForScopeLocked(manager, effectiveManager, pinnedEpoch, sessionKey) != null

    private fun removePendingClearForScopeLocked(
        manager: String?,
        effectiveManager: String?,
        pinnedEpoch: Long,
        sessionKey: SessionKey,
        expectedToken: Long? = null,
    ) {
        val it = pendingClearReconcileSessions.entries.iterator()
        while (it.hasNext()) {
            val (entry, token) = it.next()
            val latestClearOp = clearOperationSeqByScope[entry]
            if (entry.sessionKey == sessionKey &&
                entry.manager == manager &&
                entry.effectiveManager == effectiveManager &&
                (manager != null || entry.pinnedManagerEpoch == pinnedEpoch) &&
                (expectedToken == null || (token == expectedToken && (latestClearOp == null || latestClearOp == expectedToken)))
            ) {
                it.remove()
                preClearPickByScope.remove(entry)
                clearOriginMutationSeqByScope.remove(entry)
                clearAllowsLauncherOnlyByScope.remove(entry)
                convergedInFlightClearScopes.remove(entry)
                if (entry in clearReconcileInFlightByScope) {
                    retiredInFlightClearScopes += entry
                }
                clearPendingFeedbackNonceByScope.remove(entry)
            }
        }
    }

    /**
     * R34-P2-8: Supersedes ALL pending & in-flight clear operations for `(effectiveManager, sessionKey)` across any
     * epoch/alias by advancing `clearOperationSeqByScope` before any replacement reconciliation cancels an older
     * rotated-clear job, ensuring a cancelled clear can NEVER resurrect `pendingClearReconcileSessions` or its banner!
     */
    private fun supersedePendingClearsForSessionLocked(
        effectiveManager: String?,
        sessionKey: SessionKey,
    ) {
        val scopesToAdvance = HashSet<PendingClearScope>()
        val pendingIt = pendingClearReconcileSessions.entries.iterator()
        while (pendingIt.hasNext()) {
            val (entry, _) = pendingIt.next()
            if (entry.sessionKey == sessionKey && entry.effectiveManager == effectiveManager) {
                scopesToAdvance += entry
                pendingIt.remove()
                preClearPickByScope.remove(entry)
                clearOriginMutationSeqByScope.remove(entry)
                clearAllowsLauncherOnlyByScope.remove(entry)
                expiredInFlightClearScopes.remove(entry)
                clearPendingFeedbackNonceByScope.remove(entry)
            }
        }
        clearOperationSeqByScope.keys.forEach { entry ->
            if (entry.sessionKey == sessionKey && entry.effectiveManager == effectiveManager) {
                scopesToAdvance += entry
            }
        }
        scopesToAdvance.forEach { entry ->
            clearOperationSeqByScope[entry] = ++pendingClearSeq
            preClearPickByScope.remove(entry)
            clearOriginMutationSeqByScope.remove(entry)
            clearAllowsLauncherOnlyByScope.remove(entry)
            expiredInFlightClearScopes.remove(entry)
            convergedInFlightClearScopes.remove(entry)
            if (entry in clearReconcileInFlightByScope) {
                retiredInFlightClearScopes += entry
            }
            clearPendingFeedbackNonceByScope.remove(entry)
        }
        pendingDeferredClearReconciles.remove(effectiveManager to sessionKey)
        deferredPreClearPickByScope.remove(effectiveManager to sessionKey)
        deferredClearOriginMutationSeqByScope.remove(effectiveManager to sessionKey)
        deferredClearAllowsLauncherOnlyByScope.remove(effectiveManager to sessionKey)
        // R36-P2-12: Retire any older deferred session reconciliation when superseded by a newer session mutation!
        pendingDeferredSessionReconciles.remove(effectiveManager to sessionKey)
    }

    /**
     * R36-P2-10: Atomically retires older-epoch pending clear tokens for `(manager, effectiveManager, sessionKey)`
     * when transferring or completing reconciliation under [keepEpoch] so follow-up refresh migration never resurrects them!
     */
    private fun retireOlderEpochPendingClearsLocked(
        manager: String?,
        effectiveManager: String?,
        sessionKey: SessionKey,
        keepEpoch: Long,
    ) {
        val oldScopes = pendingClearReconcileSessions.keys.filter { entry ->
            entry.sessionKey == sessionKey &&
                entry.manager == manager &&
                entry.effectiveManager == effectiveManager &&
                (manager != null || entry.pinnedManagerEpoch != keepEpoch)
        }
        for (oldScope in oldScopes) {
            pendingClearReconcileSessions.remove(oldScope)
            preClearPickByScope.remove(oldScope)
            clearOriginMutationSeqByScope.remove(oldScope)
            clearAllowsLauncherOnlyByScope.remove(oldScope)
            expiredInFlightClearScopes.remove(oldScope)
            convergedInFlightClearScopes.remove(oldScope)
            if (oldScope in clearReconcileInFlightByScope) {
                retiredInFlightClearScopes += oldScope
            }
            clearPendingFeedbackNonceByScope.remove(oldScope)
            clearOperationSeqByScope[oldScope] = ++pendingClearSeq
        }
    }

    /**
     * R37-P2-20: Hub-level `hubFeatures` advertises only the default manager's capabilities (`extensions_link.go:288-292`).
     * Only treat missing hub-level `SEGMENTS` as a switch-unsupported gate for the default manager; explicit non-default
     * managers defer capability checks to their own manager-pinned `/segments` endpoint!
     */
    private fun isSegmentsFeatureGatedOutLocked(
        hubGen: Long,
        manager: String?,
        effectiveManager: String?,
        hubFeatures: Set<String>,
    ): Boolean {
        // R38-P2-12: Prefer live per-manager `assistant_segments` from `GET /api/v1/managers` (`managers.go:122`) so
        // default-manager handovers without WS reconnect reflect the new manager's actual SEGMENTS capability!
        val liveManagerSegments = effectiveManager?.let {
            defaultManagerDiscovery.managerSegmentsSupportLocked(hubGen, it)
        }
        if (liveManagerSegments != null) {
            return !liveManagerSegments
        }
        val isDefaultOwner = manager == null || (
            !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen) &&
                defaultManagerDiscovery.hasObservedLocked(hubGen) &&
                effectiveManager == defaultManagerDiscovery.observedManagerLocked(hubGen)
            )
        return isDefaultOwner && PersonaModelPanel.SEGMENTS !in hubFeatures
    }

    private data class ClearGuardClassification(
        val staleGuardPick: ModelPick?,
        val allowsLauncherOnlyReset: Boolean,
    )

    /**
     * R35-P2-11 / R36-P2-9 / R37-P2-13 / R40-P2-12 / R43-P2-16 / R43-P2-17: Classifies BOTH:
     * 1. Whether an unchanged post-clear launcher-only pick (or retired launcher-only before-image) is provably stale
     *    vs lawfully retained on an active non-root segment (`active.Ordinal > 1`), AND
     * 2. Whether Follow Default on this conversation can lawfully settle to an unpinned launcher-only pick
     *    (`allowsLauncherOnlyReset == true` ONLY on proven non-root segments; root conversations remove the pick -> `null`!).
     */
    private suspend fun resolveClearedPickStaleGuard(
        hubGen: Long,
        manager: String?,
        effectiveManager: String?,
        hubFeatures: Set<String>,
        api: AssistantManagement?,
        sessionKey: SessionKey,
        rawClearedPick: ModelPick?,
        isStillActiveLocked: (() -> Boolean)? = null,
    ): ClearGuardClassification {
        val rawIsUnpinnedLauncherOnly = rawClearedPick != null &&
            rawClearedPick.model.isNullOrBlank() &&
            rawClearedPick.effort.isNullOrBlank() &&
            !rawClearedPick.pinned
        val gatedOut = synchronized(hubStorageLock) {
            isSegmentsFeatureGatedOutLocked(hubGen, manager, effectiveManager, hubFeatures)
        }
        if (gatedOut) {
            return ClearGuardClassification(staleGuardPick = rawClearedPick, allowsLauncherOnlyReset = false)
        }
        val activeNonRoot = activeNonRootSegmentOverride?.let { overrideFn ->
            try {
                overrideFn(sessionKey)
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: Throwable) {
                false
            }
        } ?: if (api == null) {
            false
        } else {
            try {
                fetchHasActiveNonRootSegment(hubGen, effectiveManager, sessionKey)
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: Throwable) {
                // Definitive 404/405/501 proves segments unsupported (unswitched), and transient 500/503/network is
                // Unknown: BOTH retain stale guards and disallow launcher-only clear confirmation!
                false
            }
        }
        if (activeNonRoot) {
            synchronized(hubStorageLock) {
                // R42-P2-25: Revalidate that this clear operation was NOT superseded (e.g. by a newer pin!)
                // BEFORE retiring launcher-only before-image guards!
                if (currentGenLocked() == hubGen && (isStillActiveLocked == null || isStillActiveLocked())) {
                    retireLawfulLauncherOnlyBeforeImagesLocked(sessionKey)
                }
            }
            return ClearGuardClassification(
                staleGuardPick = if (rawIsUnpinnedLauncherOnly) null else rawClearedPick,
                allowsLauncherOnlyReset = true,
            )
        }
        return ClearGuardClassification(staleGuardPick = rawClearedPick, allowsLauncherOnlyReset = false)
    }

    internal fun parseHasActiveNonRootSegment(text: String): Boolean {
        if (text.isBlank()) return false
        val obj = try {
            JsonCodec.parseToJsonElement(text).jsonObject
        } catch (_: Exception) {
            return false
        }
        val epoch = (obj["epoch"] as? JsonPrimitive)?.takeUnless { it.isString }?.longOrNull ?: 0L
        if (epoch < 2L) return false
        val explicitActiveOrdinal = (obj["active_ordinal"] as? JsonPrimitive)?.takeUnless { it.isString }?.intOrNull
            ?: (obj["active_segment_ordinal"] as? JsonPrimitive)?.takeUnless { it.isString }?.intOrNull
        if (explicitActiveOrdinal != null) {
            return explicitActiveOrdinal > 1
        }
        val lastAutoFresh = (obj["last_auto_fresh_segment"] as? JsonPrimitive)?.takeUnless { it.isString }?.intOrNull
        if (lastAutoFresh != null && lastAutoFresh > 1) return true
        // R38-P2-7: Per `server/internal/assistant/autofresh/auto_fresh_segment.go:340-355`, Go omits `fresh_sessions`
        // completely when `active.Ordinal <= max(1, ClearFloorOrdinal)` (including rolled-back ordinal 1 at epoch 3),
        // and sets `view["fresh_sessions"] = boundaries` (even as `[]` or `null`) ONLY when `active.Ordinal > 1`!
        if (obj.containsKey("fresh_sessions")) {
            return when (val freshEl = obj["fresh_sessions"]) {
                is JsonNull -> true
                is JsonArray -> if (freshEl.isEmpty()) {
                    true
                } else {
                    freshEl.any { el ->
                        ((el as? JsonObject)?.get("ordinal") as? JsonPrimitive)?.takeUnless { it.isString }?.intOrNull?.let { it > 1 } == true
                    }
                }
                else -> false
            }
        }
        // Epoch >= 2 without `fresh_sessions` does NOT prove active.Ordinal > 1 (a rejected first turn rolls back to ordinal 1 at epoch 3).
        return false
    }

    private fun parseSegmentEpoch(text: String): Long {
        if (text.isBlank()) return 0L
        val obj = try {
            JsonCodec.parseToJsonElement(text).jsonObject
        } catch (_: Exception) {
            return 0L
        }
        return (obj["epoch"] as? JsonPrimitive)?.takeUnless { it.isString }?.longOrNull ?: 0L
    }

    /**
     * R39-P2-9: Per `server/internal/db/logical_conversations.go:106-112` & `logicalhistory/logical_history.go:312`,
     * `GET /api/v1/sessions/{machineId}/{sessionId}/items?limit=1` emits a non-null integer `"clear_floor_seq"`
     * IFF an accepted direction clear established `ClearFloorOrdinal >= 2` (so `active.Ordinal >= ClearFloorOrdinal >= 2`,
     * distinguishing a direction-cleared active segment at the clear floor from a rolled-back root ordinal 1 at epoch >= 2!).
     */
    internal fun parseItemsHasClearFloor(text: String): Boolean {
        if (text.isBlank()) return false
        val obj = try {
            JsonCodec.parseToJsonElement(text).jsonObject
        } catch (_: Exception) {
            return false
        }
        val raw = obj["clear_floor_seq"] as? JsonPrimitive ?: return false
        if (raw.isString) return false
        return raw.intOrNull != null
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun fetchHasActiveNonRootSegment(
        hubGen: Long,
        manager: String?,
        session: SessionKey,
    ): Boolean {
        if (assistantManagementOverride != null && assistantManagementOverride !is HttpAssistantManagement) {
            // Core `ConversationSwitchState` exposes only `(enabled, epoch, supervisionRequired)` with no active
            // ordinal, so without `activeNonRootSegmentOverride` we check `itemsClearFloorOverride` if provided.
            val overrideClearFloor = itemsClearFloorOverride ?: return false
            val switchEpoch = runCatching {
                assistantManagementOverride!!.forManager(manager).conversationSwitchState(session).epoch
            }.onFailure { if (it is CancellationException) throw it }.getOrDefault(0L)
            return switchEpoch >= 2L && overrideClearFloor(session)
        }
        val (connection, token, baseUrl) = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
            val conn = activeLiveConnectionLocked()
            val tok = activeTokenLocked()?.takeIf(String::isNotBlank)
            val url = conn?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            Triple(conn, tok, url)
        }
        if (connection == null || token == null || baseUrl == null) return false
        val root = baseUrl.trimEnd('/').toHttpUrlOrNull() ?: return false
        val url = root.newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("assistant")
            .addPathSegment("conversations")
            .addPathSegment(session.sessionId)
            .addPathSegment("segments")
            .addQueryParameter("machine_id", session.machineId)
            .build()
        val reqBuilder = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .get()
        manager?.takeIf(String::isNotBlank)?.let { reqBuilder.header(ManagerHeader, it) }
        val segBody = executeAuthenticatedGet(hubGen, connection, reqBuilder.build())
        if (parseHasActiveNonRootSegment(segBody)) return true
        if (parseSegmentEpoch(segBody) < 2L) return false
        // R39-P2-9: When `epoch >= 2` and `fresh_sessions` is omitted, disambiguate active-at-clear-floor
        // (`active.Ordinal == ClearFloorOrdinal >= 2`) from rolled-back ordinal 1 via `/items?limit=1` `clear_floor_seq`!
        itemsClearFloorOverride?.let { return it(session) }
        val itemsUrl = root.newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("sessions")
            .addPathSegment(session.machineId)
            .addPathSegment(session.sessionId)
            .addPathSegment("items")
            .addQueryParameter("limit", "1")
            .addQueryParameter("lazy_images", "1")
            .build()
        val itemsReq = Request.Builder()
            .url(itemsUrl)
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .get()
            .build()
        val itemsBody = executeAuthenticatedGet(hubGen, connection, itemsReq)
        return parseItemsHasClearFloor(itemsBody)
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun executeAuthenticatedGet(
        hubGen: Long,
        connection: OkHttpHubConnection,
        request: Request,
    ): String {
        val call = connection.http.client.newCall(request)
        val response = suspendCancellableCoroutine<Response> { cont ->
            cont.invokeOnCancellation { call.cancel() }
            call.enqueue(
                object : Callback {
                    override fun onFailure(call: Call, e: IOException) {
                        if (cont.isActive) cont.resumeWithException(HubFailure.from(e))
                    }

                    override fun onResponse(call: Call, response: Response) {
                        if (cont.isActive) {
                            cont.resume(response) { _, value, _ -> value.close() }
                        } else {
                            response.close()
                        }
                    }
                },
            )
        }
        return response.use { res ->
            val currentOk = synchronized(hubStorageLock) {
                currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
            }
            if (!currentOk) throw CancellationException("Hub connection superseded")
            if (!res.isSuccessful) {
                throw HubFailure.from(res)
            }
            res.body?.string().orEmpty()
        }
    }

    private suspend fun invokeClearReconcile(
        hubGen: Long,
        sessionKey: SessionKey,
        expectedManager: String?,
        expectedEffectiveManager: String?,
        expectedDefaultEpoch: Long,
        expectedClearedPick: ModelPick?,
        expectedMutationSeq: Long? = null,
    ): SessionReconcileOutcome? {
        val boundFn = reconcileSessionWithOriginMutation
        if (boundFn != null) {
            return boundFn(
                hubGen,
                sessionKey,
                expectedManager,
                expectedEffectiveManager,
                expectedDefaultEpoch,
                expectedClearedPick,
                null,
                true,
                expectedMutationSeq,
            )
        }
        val clearedFn = reconcileClearedSession
        if (clearedFn != null) {
            return clearedFn(hubGen, sessionKey, expectedManager, expectedEffectiveManager, expectedDefaultEpoch, expectedClearedPick)
        }
        val baseFn = reconcileAuthoritativeSession ?: return null
        return baseFn(hubGen, sessionKey, expectedManager, expectedEffectiveManager, expectedDefaultEpoch)
    }

    private enum class ModelsRestrictedSection {
        Launchers,
        LastGood,
        Roles,
        Readiness,
    }
    private var loadedRolesEpoch: Long = 0L
    private var loadedReadinessEpoch: Long = 0L
    private var hasInFlightRefresh: Boolean = false
    private var inFlightRefreshManager: String? = null
    private var inFlightRefreshSessionKey: SessionKey? = null
    private var inFlightRefreshIsMainSession: Boolean = false
    private var inFlightModelsLoadManager: String? = null
    private var inFlightModelsLoadEffectiveManager: String? = null
    private var inFlightModelsLoadSessionKey: SessionKey? = null
    private var inFlightModelsLoadLauncher: String? = null
    private var inFlightModelsLoadRefresh: Boolean = false
    // P2-2 / P2-7: Track interrupted explicit launcher refreshes per (manager, concrete effectiveManager, sessionKey)!
    private val interruptedModelsLoads = HashMap<Triple<String?, String?, SessionKey?>, Pair<String, Boolean>>()
    // P2-2: Preserve retryable pending switch keyed by (manager, concrete effectiveManager, sessionKey) so unstamped
    // sessions across concrete default managers A vs B can never collide or erase each other's retry state!
    private val retryablePendingSwitches = HashMap<Triple<String?, String?, SessionKey>, SpatialPendingSwitch>()

    private data class RequestContext(
        val hubGen: Long,
        val seq: Long,
        val discoverySeq: Long = 0L,
        val scope: CoroutineScope,
        val demoMode: Boolean,
        val manager: String?,
        val effectiveManager: String? = manager,
        val activeSession: Session?,
        val isMainSession: Boolean,
        val machineId: String?,
        val hubFeatures: Set<String>,
        val api: AssistantManagement?,
        val startPinnedManagerEpoch: Long = 0L,
        val startRolesSnapshotVersion: Long = 0L,
        val startReadinessSnapshotVersion: Long = 0L,
        val startLauncherRestrictedVersion: Long = 0L,
        val startLastGoodRestrictedVersion: Long = 0L,
        val startLoadedMachineId: String? = null,
        val startSessionModelPickSeq: Long = 0L,
        val startSessionModelPick: ModelPick? = null,
        val startModelsState: SpatialAssistantModelsState? = null,
        val startLastGoodSnapshotVersion: Long = 0L,
        val rolesDispatchSeq: Long = 0L,
        val readinessDispatchSeq: Long = 0L,
        val lastGoodDispatchSeq: Long = 0L,
        val startRolesEpochs: Map<String?, Long> = emptyMap(),
        val startReadinessEpochs: Map<String?, Long> = emptyMap(),
        val startRolesDeniedVersions: Map<String?, Long> = emptyMap(),
        val startLastGoodRestrictedVersions: Map<Pair<String?, SessionKey>, Long> = emptyMap(),
        val startFeedbackNonce: Long = 0L,
    )

    private sealed interface SectionResult<out T> {
        data class Loaded<T>(val value: T) : SectionResult<T>
        data object Unsupported : SectionResult<Nothing>
        data object Forbidden : SectionResult<Nothing>
        data class Failed(val error: Throwable) : SectionResult<Nothing>
    }

    fun clearLocked() {
        refreshSeq++
        modelsLoadSeq++
        mutationSeq++
        probeSeq++
        rolesSnapshotVersion = 0L
        readinessSnapshotVersion = 0L
        rolesWriteEpochs.clear()
        readinessWriteEpochs.clear()
        lastCommittedRolesRevision.clear()
        rolesDeniedVersions.clear()
        launcherRestrictedVersions.clear()
        lastGoodRestrictedVersions.clear()
        lastGoodCurrentlyDenied.clear()
        launchersFetchStartSeq = 0L
        launchersSnapshotVersions.clear()
        launchersCommittedFetchStartSeq.clear()
        lastGoodFetchStartSeq = 0L
        lastGoodSnapshotVersions.clear()
        lastGoodCommittedFetchStartSeq.clear()
        rolesFetchStartSeq = 0L
        rolesCommittedFetchStartSeq.clear()
        readinessFetchStartSeq = 0L
        readinessCommittedFetchStartSeq.clear()
        restrictedLauncherModels.clear()
        launcherModelsTargetSeq = 0L
        launcherModelsCommittedSeqByTarget.clear()
        sessionReconcileJobs.values.forEach { it.cancel() }
        sessionReconcileJobs.clear()
        sessionReconcileSeqs.clear()
        pendingClearSeq = 0L
        clearOperationSeqByScope.clear()
        clearReconcileInFlightByScope.clear()
        pendingClearReconcileSessions.clear()
        preClearPickByScope.clear()
        clearOriginMutationSeqByScope.clear()
        clearAllowsLauncherOnlyByScope.clear()
        expiredInFlightClearScopes.clear()
        convergedInFlightClearScopes.clear()
        retiredInFlightClearScopes.clear()
        clearPendingFeedbackNonceByScope.clear()
        confirmedClearAllowsLauncherOnlyBySession.clear()
        pendingDeferredSessionReconciles.clear()
        pendingDeferredClearReconciles.clear()
        deferredPreClearPickByScope.clear()
        deferredClearOriginMutationSeqByScope.clear()
        deferredClearAllowsLauncherOnlyByScope.clear()
        loadedRolesEpoch = 0L
        loadedReadinessEpoch = 0L
        hasInFlightRefresh = false
        inFlightRefreshManager = null
        inFlightRefreshSessionKey = null
        inFlightRefreshIsMainSession = false
        inFlightModelsLoadManager = null
        inFlightModelsLoadEffectiveManager = null
        inFlightModelsLoadSessionKey = null
        inFlightModelsLoadLauncher = null
        inFlightModelsLoadRefresh = false
        interruptedModelsLoads.clear()
        defaultManagerDiscovery.clearLocked()
        retryablePendingSwitches.clear()
        refreshJob?.cancel()
        modelsLoadJob?.cancel()
        mutationJob?.cancel()
        probeJob?.cancel()
        refreshJob = null
        modelsLoadJob = null
        mutationJob = null
        probeJob = null
    }

    /**
     * R21-P1-7: Invalidates cached default-manager ownership on `ManagersEvent` or reconnect so default-manager
     * model-pick / roles operations require fresh `GET /api/v1/managers` discovery.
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
            defaultManagerDiscovery.invalidateOwnershipLocked(currentGenLocked())
            loadedRolesEpoch = -1L
            loadedReadinessEpoch = -1L
        }
    }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            state.update { cur ->
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
        }
    }

    fun cancelPendingSwitch(
        expectedHubGen: Long? = null,
        expectedOperationId: String? = null,
    ) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            state.update { cur ->
                // P2-3: Never cancel or erase retry state while a switch submission is already in flight.
                if (cur.assistantModels.switchSubmitting) {
                    return@update cur
                }
                if (expectedOperationId != null &&
                    cur.assistantModels.pendingSwitch?.request?.operationId != expectedOperationId
                ) {
                    return@update cur
                }
                cur.assistantModels.pendingSwitch?.let { p ->
                    retryablePendingSwitches.remove(Triple(p.manager, p.effectiveManager, p.sessionKey))
                }
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        pendingSwitch = null,
                        switchSubmitting = false,
                    ),
                )
            }
        }
    }

    /**
     * Reconciles expanded models state whenever active manager or conversation changes,
     * including A->B->A bounces where an orphaned B refresh must be cancelled immediately (P1-4).
     */
    fun syncScope(expectedHubGen: Long? = null) {
        var reloadLauncherName: String? = null
        var reloadLauncherRefresh = false
        var reloadScopeToken: SpatialModelsScopeToken? = null
        var refreshPreferredLauncher: String? = null
        var refreshModelsForce = false
        val shouldRefresh = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            val models = st.assistantModels
            val activeSession = st.activeAssistantSession
            val activeManager = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
            val epochManagerKey = if (models.loadedManager == activeManager) models.loadedPinnedManager else activeManager
            val activeRolesEpoch = rolesWriteEpochs[epochManagerKey] ?: 0L
            val activeReadinessEpoch = readinessWriteEpochs[epochManagerKey] ?: 0L
            val hubGen = currentGenLocked()
            val effectiveMgrForScope = activeManager ?: when {
                defaultManagerDiscovery.hasObservedLocked(hubGen) ->
                    defaultManagerDiscovery.observedManagerLocked(hubGen)
                models.loaded && models.loadedManager == null -> models.loadedPinnedManager
                else -> null
            }
            val isDefaultMgrForScope = activeManager == null ||
                (defaultManagerDiscovery.hasObservedLocked(hubGen) &&
                    effectiveMgrForScope == defaultManagerDiscovery.observedManagerLocked(hubGen))
            val isDemo = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            val activePinnedEpochForClear = if (activeManager == null) {
                if (defaultManagerDiscovery.hasObservedLocked(hubGen)) {
                    defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
                } else {
                    models.loadedPinnedManagerEpoch
                }
            } else {
                0L
            }
            val isMainNow = isMainAssistantSession(st, activeSession)
            val needsLoad = !models.loaded ||
                models.loadedManager != activeManager ||
                models.loadedSessionKey != activeSession?.key ||
                models.loadedIsMainSession != isMainNow ||
                loadedRolesEpoch != activeRolesEpoch ||
                loadedReadinessEpoch != activeReadinessEpoch ||
                isObsoleteDefaultManagerLocked(st) ||
                hasPendingClearForScopeLocked(activeManager, effectiveMgrForScope, activePinnedEpochForClear, activeSession?.key) ||
                (!isDemo && !isLoadedMachineStillOwnedLocked(st, effectiveMgrForScope, isDefaultMgrForScope))
            val scopeKey = Triple(activeManager, effectiveMgrForScope, activeSession?.key)
            val interrupted = interruptedModelsLoads[scopeKey]
            if (needsLoad) {
                // P2-1 / P2-2 / P2-6: For explicit managers, forward interrupted preference directly; for unstamped
                // default-manager scopes (activeManager == null), let refresh() resolve interruptedModelsLoads
                // exclusively AFTER discovering the concrete default manager so A's preference never crosses onto B!
                if (activeManager != null && interrupted != null) {
                    refreshPreferredLauncher = interrupted.first
                    refreshModelsForce = interrupted.second
                }
                true
            } else {
                if (hasInFlightRefresh && (
                        inFlightRefreshManager != activeManager ||
                            inFlightRefreshSessionKey != activeSession?.key ||
                            inFlightRefreshIsMainSession != isMainNow
                        )
                ) {
                    refreshSeq++
                    hasInFlightRefresh = false
                    inFlightRefreshManager = null
                    inFlightRefreshSessionKey = null
                    inFlightRefreshIsMainSession = false
                    refreshJob?.cancel()
                    refreshJob = null
                    if (models.loading) {
                        state.update { cur ->
                            cur.copy(assistantModels = cur.assistantModels.copy(loading = false))
                        }
                    }
                }
                // P2-2 / R19-P2-4 / R28-P2-1 / R35-P1-3: Evict any displayed or cached pendingSwitch whose permission
                // mode drifted from the active conversation's current permissionMode, and restore retryable pendingSwitch
                // ONLY if role, permissionMode, and live launcher catalog still permit the target!
                val retryKey = activeSession?.key?.let { key ->
                    Triple(activeManager, models.loadedPinnedManager, key)
                }
                val displayedPendingInvalid = models.pendingSwitch != null &&
                    !pendingSwitchPermissionModeMatches(models.pendingSwitch, activeSession)
                if (displayedPendingInvalid) {
                    retryKey?.let { retryablePendingSwitches.remove(it) }
                    state.update { cur ->
                        if (cur.assistantModels.pendingSwitch == models.pendingSwitch) {
                            cur.copy(assistantModels = cur.assistantModels.copy(pendingSwitch = null))
                        } else {
                            cur
                        }
                    }
                }
                val rawRetryPending = if (!isActiveSessionMachineContradictedLocked(st, effectiveMgrForScope, isDefaultMgrForScope)) {
                    retryKey?.let { retryablePendingSwitches[it] }
                } else {
                    null
                }
                val savedRetryPending = rawRetryPending?.takeIf { cand ->
                    val ok = cand.isMainSession == isMainNow &&
                        pendingSwitchPermissionModeMatches(cand, activeSession) && (
                        isDemo || (
                            restrictedLauncherModels[Triple(models.loadedPinnedManager, models.loadedMachineId, cand.targetPick.launcher)] == null &&
                                models.launcherList?.launchers?.any { l ->
                                    l.name == cand.targetPick.launcher &&
                                        (!cand.switchState.supervisionRequired || PersonaModelPanel.launcherSupervisionPolicy(l))
                                } == true
                            )
                        )
                    if (!ok && retryKey != null) {
                        retryablePendingSwitches.remove(retryKey)
                    }
                    ok
                }
                if (savedRetryPending != null && (models.pendingSwitch == null || displayedPendingInvalid)) {
                    state.update { cur ->
                        if (cur.assistantModels.pendingSwitch == null &&
                            cur.assistantModels.loadedManager == activeManager &&
                            cur.assistantModels.loadedSessionKey == activeSession?.key &&
                            cur.assistantModels.loadedIsMainSession == isMainNow
                        ) {
                            cur.copy(assistantModels = cur.assistantModels.copy(pendingSwitch = savedRetryPending))
                        } else {
                            cur
                        }
                    }
                }
                // P2-4 / P2-6 / R29-P2-3: Restore an interrupted launcher-models lookup or restart a missing lookup
                // ONLY when the live launcher catalog permits that launcher and its catalog is NOT restricted!
                fun canAutoReloadLauncher(name: String): Boolean {
                    if (isDemo) return true
                    val inCatalog = models.launcherList?.launchers?.any { it.name == name } == true
                    val restricted = restrictedLauncherModels[Triple(models.loadedPinnedManager, models.loadedMachineId, name)] != null
                    return inCatalog && !restricted
                }
                if (interrupted != null && !models.launcherModelsLoading) {
                    if (canAutoReloadLauncher(interrupted.first)) {
                        reloadLauncherName = interrupted.first
                        reloadLauncherRefresh = interrupted.second
                        reloadScopeToken = SpatialModelsScopeToken(models.loadedManager, models.loadedPinnedManager, models.loadedSessionKey)
                    } else {
                        interruptedModelsLoads.remove(scopeKey)
                    }
                } else if (models.selectedLauncherName != null &&
                    models.selectedLauncherModels == null &&
                    !models.launcherModelsLoading &&
                    canAutoReloadLauncher(models.selectedLauncherName)
                ) {
                    reloadLauncherName = models.selectedLauncherName
                    reloadLauncherRefresh = false
                    reloadScopeToken = SpatialModelsScopeToken(models.loadedManager, models.loadedPinnedManager, models.loadedSessionKey)
                }
                false
            }
        }
        val targetReload = reloadLauncherName
        if (shouldRefresh) {
            refresh(
                expectedHubGen = expectedHubGen,
                refreshLaunchers = false,
                refreshModels = refreshModelsForce,
                preferredLauncher = refreshPreferredLauncher,
            )
        } else if (targetReload != null) {
            selectLauncher(
                launcherName = targetReload,
                refresh = reloadLauncherRefresh,
                expectedHubGen = expectedHubGen,
                expectedScope = reloadScopeToken,
                emitConflictOnMismatch = false,
            )
        }
    }

    fun refresh(
        expectedHubGen: Long? = null,
        refreshLaunchers: Boolean = false,
        preserveErrorFeedback: Boolean = false,
        refreshModels: Boolean = refreshLaunchers,
        preferredLauncher: String? = null,
        allowStaleRolesRetry: Boolean = true,
    ) {
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            val scope = activeScopeLocked() ?: defaultScope
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
            val machineId = if (demoMode) {
                resolveMachineId(st, activeSession, manager, isDefaultManager = manager == null)
            } else {
                activeSession?.machineId?.takeIf(String::isNotBlank)
            }
            val isMain = isMainAssistantSession(st, activeSession)
            val api = if (demoMode) null else resolveApiLocked(hubGen, manager)
            refreshSeq++
            val seq = refreshSeq
            val discoverySeq = defaultManagerDiscovery.nextSeqLocked()
            refreshJob?.cancel()
            hasInFlightRefresh = true
            inFlightRefreshManager = manager
            inFlightRefreshSessionKey = activeSession?.key
            inFlightRefreshIsMainSession = isMain
            // P2-2 / P2-4 / P2-7: Preserve interrupted launcher lookup keyed by (manager, concrete effectiveManager, sessionKey)!
            val prevLauncherInFlight = inFlightModelsLoadLauncher
            val incomingEffectiveMgr = manager ?: when {
                defaultManagerDiscovery.hasObservedLocked(hubGen) -> defaultManagerDiscovery.observedManagerLocked(hubGen)
                st.assistantModels.loaded && st.assistantModels.loadedManager == null -> st.assistantModels.loadedPinnedManager
                else -> null
            }
            if (modelsLoadJob != null && prevLauncherInFlight != null && (
                    inFlightModelsLoadManager != manager ||
                        inFlightModelsLoadEffectiveManager != incomingEffectiveMgr ||
                        inFlightModelsLoadSessionKey != activeSession?.key
                    )
            ) {
                interruptedModelsLoads[Triple(inFlightModelsLoadManager, inFlightModelsLoadEffectiveManager, inFlightModelsLoadSessionKey)] =
                    prevLauncherInFlight to inFlightModelsLoadRefresh
            } else if (modelsLoadJob != null &&
                inFlightModelsLoadManager == manager &&
                inFlightModelsLoadEffectiveManager == incomingEffectiveMgr &&
                inFlightModelsLoadSessionKey == activeSession?.key
            ) {
                interruptedModelsLoads.remove(Triple(manager, incomingEffectiveMgr, activeSession?.key))
            }
            modelsLoadSeq++
            modelsLoadJob?.cancel()
            modelsLoadJob = null
            inFlightModelsLoadManager = null
            inFlightModelsLoadEffectiveManager = null
            inFlightModelsLoadSessionKey = null
            inFlightModelsLoadLauncher = null
            inFlightModelsLoadRefresh = false
            val startRolesEps = rolesWriteEpochs.toMap()
            val startReadinessEps = readinessWriteEpochs.toMap()
            state.update { cur ->
                val sessionChanged = cur.assistantModels.loadedSessionKey != activeSession?.key
                val managerChanged = cur.assistantModels.loadedManager != manager
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        hubGeneration = hubGen,
                        loading = true,
                        launcherModelsLoading = false,
                        // P2-5: Clear pendingSwitch on manager reassignment even if SessionKey is unchanged!
                        pendingSwitch = if (sessionChanged || managerChanged) null else cur.assistantModels.pendingSwitch,
                        feedbackKind = if (preserveErrorFeedback) cur.assistantModels.feedbackKind else null,
                        feedbackErrorKind = if (preserveErrorFeedback) cur.assistantModels.feedbackErrorKind else null,
                        feedbackDetail = if (preserveErrorFeedback) cur.assistantModels.feedbackDetail else null,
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
                isMainSession = isMain,
                machineId = machineId,
                hubFeatures = st.hubFeatures,
                api = api,
                startRolesEpochs = startRolesEps,
                startReadinessEpochs = startReadinessEps,
                startRolesDeniedVersions = rolesDeniedVersions.toMap(),
                startLastGoodRestrictedVersions = lastGoodRestrictedVersions.toMap(),
                startFeedbackNonce = st.assistantModels.feedbackNonce,
            )
        }

        val job = ctx.scope.launch {
            if (ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    hasInFlightRefresh = false
                    loadedRolesEpoch = rolesWriteEpochs[ctx.manager] ?: 0L
                    loadedReadinessEpoch = readinessWriteEpochs[ctx.manager] ?: 0L
                    state.update { cur ->
                        val prev = cur.assistantModels
                        // P2-4: Preserve Demo selectedLauncherName ONLY when refreshing the same loaded scope!
                        val sameDemoScope = prev.loaded &&
                            prev.loadedManager == ctx.manager &&
                            prev.loadedPinnedManager == ctx.manager &&
                            prev.loadedSessionKey == ctx.activeSession?.key &&
                            prev.loadedIsMainSession == ctx.isMainSession
                        val sel = (if (sameDemoScope) prev.selectedLauncherName else null)
                            ?: ctx.activeSession?.modelPick?.launcher?.takeIf(String::isNotBlank)
                            ?: ctx.activeSession?.launcher?.takeIf(String::isNotBlank)
                            ?: "claude"
                        val nextDemoModels = if (sameDemoScope && prev.selectedLauncherName == sel) {
                            prev.selectedLauncherModels ?: SpatialAssistantModelsModel.demoLauncherModels(sel)
                        } else {
                            SpatialAssistantModelsModel.demoLauncherModels(sel)
                        }
                        cur.copy(
                            assistantModels = prev.copy(
                                hubGeneration = ctx.hubGen,
                                loadedManager = ctx.manager,
                                loadedPinnedManager = ctx.manager,
                                loadedPinnedManagerEpoch = 0L,
                                loadedSessionKey = ctx.activeSession?.key,
                                loadedMachineId = ctx.machineId,
                                loadedIsMainSession = ctx.isMainSession,
                                loaded = true,
                                loading = false,
                                selectedLauncherName = sel,
                                selectedLauncherModels = nextDemoModels,
                            ),
                        )
                    }
                }
                return@launch
            }

            val baseApi = ctx.api
            if (baseApi == null) {
                finishRefreshError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null, preserveErrorFeedback)
                return@launch
            }

            try {
                // P1-4: When activeSession is null (ctx.manager == null), discover & pin concrete default manager
                // ID from GET /api/v1/managers so a live default switch never redirects role deletes/saves to B!
                val effectiveManager: String?
                val api: AssistantManagement
                val startRolesEpoch: Long
                val startReadinessEpoch: Long
                if (ctx.manager == null) {
                    effectiveManager = try {
                        fetchDefaultManagerId(ctx.hubGen, ctx.discoverySeq)
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (e: Throwable) {
                        // R24-P1-1: Commit authoritative /managers 403 immediately against shared discovery & evict trust!
                        if (SpatialAssistantGovernanceModel.httpStatusOf(e) == 403) {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == ctx.hubGen &&
                                    state.value.workspaceMode != WorkspaceMode.Unpaired &&
                                    defaultManagerDiscovery.markDiscoveryForbiddenLocked(ctx.hubGen, ctx.discoverySeq)
                                ) {
                                    onDefaultManagerDiscoveryForbiddenLocked(ctx.hubGen)
                                }
                            }
                        }
                        throw e
                    }
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == ctx.hubGen && state.value.workspaceMode != WorkspaceMode.Unpaired) {
                            defaultManagerDiscovery.recordLocked(ctx.hubGen, ctx.discoverySeq, effectiveManager)
                        }
                    }
                    api = synchronized(hubStorageLock) {
                        if (effectiveManager != null) {
                            resolveApiLocked(ctx.hubGen, effectiveManager) ?: baseApi
                        } else {
                            baseApi
                        }
                    }
                } else {
                    effectiveManager = ctx.manager
                    api = baseApi
                    // R22-P2-9 / R24-P1-1: After roster invalidation, allow an explicit-manager refresh with an unstamped computer
                    // to establish whether its manager is default through Models alone — and propagate authoritative 403 denials!
                    val needsExplicitDefaultDiscovery = synchronized(hubStorageLock) {
                        val st = state.value
                        val unresolved = !defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) ||
                            defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
                        val hasUnstamped = st.machines.any {
                            SpatialAssistantModelsModel.normalizeManager(it.manager) == null
                        }
                        unresolved && hasUnstamped
                    }
                    if (needsExplicitDefaultDiscovery) {
                        runCatching { fetchDefaultManagerId(ctx.hubGen, ctx.discoverySeq) }
                            .onFailure { err ->
                                if (err is CancellationException) throw err
                                if (SpatialAssistantGovernanceModel.httpStatusOf(err) == 403) {
                                    synchronized(hubStorageLock) {
                                        if (currentGenLocked() == ctx.hubGen &&
                                            state.value.workspaceMode != WorkspaceMode.Unpaired &&
                                            defaultManagerDiscovery.markDiscoveryForbiddenLocked(ctx.hubGen, ctx.discoverySeq)
                                        ) {
                                            onDefaultManagerDiscoveryForbiddenLocked(ctx.hubGen)
                                        }
                                    }
                                }
                            }
                            .onSuccess { discoveredDefault ->
                                synchronized(hubStorageLock) {
                                    if (currentGenLocked() == ctx.hubGen && state.value.workspaceMode != WorkspaceMode.Unpaired) {
                                        defaultManagerDiscovery.recordLocked(ctx.hubGen, ctx.discoverySeq, discoveredDefault)
                                    }
                                }
                            }
                    }
                }
                // R22-P2-3 / R23-P2-4 / R24-P2-1 / R24-P2-2 / R27-P2-2 / R28-P2-3 / R32-P2-7 / R32-P2-8 / R33-P2-5:
                // Promote any deferred default-manager clear reconciliations into the verified epoch and SNAPSHOT
                // (without removing before await!) deferred session reconciliations so cancellation never loses keys!
                val deferredSessionEntriesToReconcile = mutableListOf<Pair<SessionKey, DeferredSessionReconcileEntry>>()
                val (pendingClearKey, pinnedEpochForClear, pendingClearToken, activeClearInFlight) = synchronized(hubStorageLock) {
                    val epoch = if (ctx.manager == null) defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen) else 0L
                    if (ctx.manager == null &&
                        !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) &&
                        defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                        defaultManagerDiscovery.observedManagerLocked(ctx.hubGen) == effectiveManager
                    ) {
                        // R35-P2-10 / R37-P2-14: Migrate any EXISTING pending clear tokens keyed to an earlier epoch of
                        // the SAME concrete default manager forward to the newly verified epoch, AND invalidate every
                        // older-epoch operation sequence so cancelling an in-flight E2 job can NEVER reinsert an obsolete
                        // token on a subsequent rotation (E2 -> E3)!
                        val oldPendingClears = pendingClearReconcileSessions.entries.filter { (entry, _) ->
                            entry.manager == null &&
                                entry.effectiveManager == effectiveManager &&
                                entry.pinnedManagerEpoch != epoch
                        }
                        for ((oldScope, _) in oldPendingClears) {
                            pendingClearReconcileSessions.remove(oldScope)
                            clearOperationSeqByScope[oldScope] = ++pendingClearSeq
                            val carriedPick = preClearPickByScope.remove(oldScope)
                            val carriedMutSeq = clearOriginMutationSeqByScope.remove(oldScope)
                            val carriedAllowsLauncherOnly = clearAllowsLauncherOnlyByScope.remove(oldScope)
                            val carriedFeedbackNonce = clearPendingFeedbackNonceByScope.remove(oldScope)
                            val carriedExpired = expiredInFlightClearScopes.remove(oldScope)
                            convergedInFlightClearScopes.remove(oldScope)
                            if (oldScope in clearReconcileInFlightByScope) {
                                retiredInFlightClearScopes += oldScope
                            }
                            val migratedScope = PendingClearScope(null, effectiveManager, epoch, oldScope.sessionKey)
                            retiredInFlightClearScopes.remove(migratedScope)
                            if (migratedScope !in pendingClearReconcileSessions) {
                                val migratedTok = ++pendingClearSeq
                                clearOperationSeqByScope[migratedScope] = migratedTok
                                pendingClearReconcileSessions[migratedScope] = migratedTok
                            }
                            if (carriedPick != null && migratedScope !in preClearPickByScope) {
                                preClearPickByScope[migratedScope] = carriedPick
                            }
                            if (carriedMutSeq != null && migratedScope !in clearOriginMutationSeqByScope) {
                                clearOriginMutationSeqByScope[migratedScope] = carriedMutSeq
                            }
                            if (carriedAllowsLauncherOnly != null && migratedScope !in clearAllowsLauncherOnlyByScope) {
                                clearAllowsLauncherOnlyByScope[migratedScope] = carriedAllowsLauncherOnly
                            }
                            if (carriedFeedbackNonce != null && migratedScope !in clearPendingFeedbackNonceByScope) {
                                clearPendingFeedbackNonceByScope[migratedScope] = carriedFeedbackNonce
                            }
                            if (carriedExpired) {
                                expiredInFlightClearScopes.add(migratedScope)
                            }
                        }
                        val staleInFlightScopes = clearOperationSeqByScope.keys.filter { entry ->
                            entry.manager == null &&
                                entry.effectiveManager == effectiveManager &&
                                entry.pinnedManagerEpoch != epoch &&
                                entry in clearReconcileInFlightByScope &&
                                entry !in retiredInFlightClearScopes
                        }
                        // R47-P2-11 / R48-P2-8 / R48-P2-9: Migrate any UNSETTLED initial in-flight clear forward into
                        // E2 ONCE, marking `oldInFlightScope` in `retiredInFlightClearScopes` so subsequent refreshes
                        // NEVER resurrect it AND subsequent snapshots NEVER let retired E1 remove E2's runtime guard!
                        for (oldInFlightScope in staleInFlightScopes) {
                            retiredInFlightClearScopes += oldInFlightScope
                            val wasExpired = expiredInFlightClearScopes.remove(oldInFlightScope)
                            val wasConverged = convergedInFlightClearScopes.remove(oldInFlightScope)
                            val carriedPick = preClearPickByScope.remove(oldInFlightScope)
                            val carriedMutSeq = clearOriginMutationSeqByScope.remove(oldInFlightScope)
                            val carriedAllowsLauncherOnly = clearAllowsLauncherOnlyByScope.remove(oldInFlightScope)
                            val carriedFeedbackNonce = clearPendingFeedbackNonceByScope.remove(oldInFlightScope)
                            clearOperationSeqByScope[oldInFlightScope] = ++pendingClearSeq
                            if (!wasExpired && !wasConverged) {
                                val migratedScope = PendingClearScope(null, effectiveManager, epoch, oldInFlightScope.sessionKey)
                                retiredInFlightClearScopes.remove(migratedScope)
                                if (migratedScope !in pendingClearReconcileSessions) {
                                    val migratedTok = ++pendingClearSeq
                                    clearOperationSeqByScope[migratedScope] = migratedTok
                                    pendingClearReconcileSessions[migratedScope] = migratedTok
                                }
                                if (carriedPick != null && migratedScope !in preClearPickByScope) {
                                    preClearPickByScope[migratedScope] = carriedPick
                                }
                                if (carriedMutSeq != null && migratedScope !in clearOriginMutationSeqByScope) {
                                    clearOriginMutationSeqByScope[migratedScope] = carriedMutSeq
                                }
                                if (carriedAllowsLauncherOnly != null && migratedScope !in clearAllowsLauncherOnlyByScope) {
                                    clearAllowsLauncherOnlyByScope[migratedScope] = carriedAllowsLauncherOnly
                                }
                                if (carriedFeedbackNonce != null && migratedScope !in clearPendingFeedbackNonceByScope) {
                                    clearPendingFeedbackNonceByScope[migratedScope] = carriedFeedbackNonce
                                }
                            }
                        }
                        val clearIt = pendingDeferredClearReconciles.entries.iterator()
                        while (clearIt.hasNext()) {
                            val (scopePair, gen) = clearIt.next()
                            if (gen != ctx.hubGen) {
                                clearIt.remove()
                                deferredPreClearPickByScope.remove(scopePair)
                                deferredClearOriginMutationSeqByScope.remove(scopePair)
                                deferredClearAllowsLauncherOnlyByScope.remove(scopePair)
                            } else if (scopePair.first == effectiveManager) {
                                retireOlderEpochPendingClearsLocked(
                                    manager = null,
                                    effectiveManager = effectiveManager,
                                    sessionKey = scopePair.second,
                                    keepEpoch = epoch,
                                )
                                val promotedScope = PendingClearScope(null, effectiveManager, epoch, scopePair.second)
                                retiredInFlightClearScopes.remove(promotedScope)
                                val promotedTok = ++pendingClearSeq
                                clearOperationSeqByScope[promotedScope] = promotedTok
                                pendingClearReconcileSessions[promotedScope] = promotedTok
                                deferredPreClearPickByScope.remove(scopePair)?.let { prevPick ->
                                    preClearPickByScope[promotedScope] = prevPick
                                }
                                deferredClearOriginMutationSeqByScope.remove(scopePair)?.let { mutSeq ->
                                    clearOriginMutationSeqByScope[promotedScope] = mutSeq
                                }
                                deferredClearAllowsLauncherOnlyByScope.remove(scopePair)?.let { allow ->
                                    clearAllowsLauncherOnlyByScope[promotedScope] = allow
                                }
                                clearIt.remove()
                            }
                        }
                    } else if (ctx.manager != null && effectiveManager == ctx.manager) {
                        // R54-P2-7: When a previously ownerless session row becomes explicitly stamped with its owning
                        // `effectiveManager` (triggering a Compose refresh with `ctx.manager == effectiveManager`),
                        // migrate any matching ownerless pending-clear token, unsettled in-flight clear, and deferred
                        // clear for `ctx.activeSession?.key` onto the explicit stamped scope so `clearReconcilePending`
                        // and targeted reconciliation continue seamlessly instead of hiding an unresolved clear!
                        val activeKey = ctx.activeSession?.key
                        if (activeKey != null) {
                            val explicitScope = PendingClearScope(ctx.manager, effectiveManager, 0L, activeKey)
                            val ownerlessPending = pendingClearReconcileSessions.entries.filter { (entry, _) ->
                                entry.manager == null &&
                                    entry.effectiveManager == effectiveManager &&
                                    entry.sessionKey == activeKey
                            }
                            for ((oldScope, _) in ownerlessPending) {
                                pendingClearReconcileSessions.remove(oldScope)
                                clearOperationSeqByScope[oldScope] = ++pendingClearSeq
                                val carriedPick = preClearPickByScope.remove(oldScope)
                                val carriedMutSeq = clearOriginMutationSeqByScope.remove(oldScope)
                                val carriedAllowsLauncherOnly = clearAllowsLauncherOnlyByScope.remove(oldScope)
                                val carriedFeedbackNonce = clearPendingFeedbackNonceByScope.remove(oldScope)
                                val carriedExpired = expiredInFlightClearScopes.remove(oldScope)
                                convergedInFlightClearScopes.remove(oldScope)
                                if (oldScope in clearReconcileInFlightByScope) {
                                    retiredInFlightClearScopes += oldScope
                                }
                                retiredInFlightClearScopes.remove(explicitScope)
                                if (explicitScope !in pendingClearReconcileSessions) {
                                    val migratedTok = ++pendingClearSeq
                                    clearOperationSeqByScope[explicitScope] = migratedTok
                                    pendingClearReconcileSessions[explicitScope] = migratedTok
                                }
                                if (carriedPick != null && explicitScope !in preClearPickByScope) {
                                    preClearPickByScope[explicitScope] = carriedPick
                                }
                                if (carriedMutSeq != null && explicitScope !in clearOriginMutationSeqByScope) {
                                    clearOriginMutationSeqByScope[explicitScope] = carriedMutSeq
                                }
                                if (carriedAllowsLauncherOnly != null && explicitScope !in clearAllowsLauncherOnlyByScope) {
                                    clearAllowsLauncherOnlyByScope[explicitScope] = carriedAllowsLauncherOnly
                                }
                                if (carriedFeedbackNonce != null && explicitScope !in clearPendingFeedbackNonceByScope) {
                                    clearPendingFeedbackNonceByScope[explicitScope] = carriedFeedbackNonce
                                }
                                if (carriedExpired) {
                                    expiredInFlightClearScopes.add(explicitScope)
                                }
                            }
                            val ownerlessInFlight = clearOperationSeqByScope.keys.filter { entry ->
                                entry.manager == null &&
                                    entry.effectiveManager == effectiveManager &&
                                    entry.sessionKey == activeKey &&
                                    entry in clearReconcileInFlightByScope &&
                                    entry !in retiredInFlightClearScopes
                            }
                            for (oldInFlightScope in ownerlessInFlight) {
                                retiredInFlightClearScopes += oldInFlightScope
                                val wasExpired = expiredInFlightClearScopes.remove(oldInFlightScope)
                                val wasConverged = convergedInFlightClearScopes.remove(oldInFlightScope)
                                val carriedPick = preClearPickByScope.remove(oldInFlightScope)
                                val carriedMutSeq = clearOriginMutationSeqByScope.remove(oldInFlightScope)
                                val carriedAllowsLauncherOnly = clearAllowsLauncherOnlyByScope.remove(oldInFlightScope)
                                val carriedFeedbackNonce = clearPendingFeedbackNonceByScope.remove(oldInFlightScope)
                                clearOperationSeqByScope[oldInFlightScope] = ++pendingClearSeq
                                if (!wasExpired && !wasConverged) {
                                    retiredInFlightClearScopes.remove(explicitScope)
                                    if (explicitScope !in pendingClearReconcileSessions) {
                                        val migratedTok = ++pendingClearSeq
                                        clearOperationSeqByScope[explicitScope] = migratedTok
                                        pendingClearReconcileSessions[explicitScope] = migratedTok
                                    }
                                    if (carriedPick != null && explicitScope !in preClearPickByScope) {
                                        preClearPickByScope[explicitScope] = carriedPick
                                    }
                                    if (carriedMutSeq != null && explicitScope !in clearOriginMutationSeqByScope) {
                                        clearOriginMutationSeqByScope[explicitScope] = carriedMutSeq
                                    }
                                    if (carriedAllowsLauncherOnly != null && explicitScope !in clearAllowsLauncherOnlyByScope) {
                                        clearAllowsLauncherOnlyByScope[explicitScope] = carriedAllowsLauncherOnly
                                    }
                                    if (carriedFeedbackNonce != null && explicitScope !in clearPendingFeedbackNonceByScope) {
                                        clearPendingFeedbackNonceByScope[explicitScope] = carriedFeedbackNonce
                                    }
                                }
                            }
                            val deferredOwnerKey = effectiveManager to activeKey
                            if (pendingDeferredClearReconciles[deferredOwnerKey] == ctx.hubGen) {
                                pendingDeferredClearReconciles.remove(deferredOwnerKey)
                                retiredInFlightClearScopes.remove(explicitScope)
                                if (explicitScope !in pendingClearReconcileSessions) {
                                    val promotedTok = ++pendingClearSeq
                                    clearOperationSeqByScope[explicitScope] = promotedTok
                                    pendingClearReconcileSessions[explicitScope] = promotedTok
                                }
                                deferredPreClearPickByScope.remove(deferredOwnerKey)?.let { prevPick ->
                                    if (explicitScope !in preClearPickByScope) preClearPickByScope[explicitScope] = prevPick
                                }
                                deferredClearOriginMutationSeqByScope.remove(deferredOwnerKey)?.let { mutSeq ->
                                    if (explicitScope !in clearOriginMutationSeqByScope) clearOriginMutationSeqByScope[explicitScope] = mutSeq
                                }
                                deferredClearAllowsLauncherOnlyByScope.remove(deferredOwnerKey)?.let { allow ->
                                    if (explicitScope !in clearAllowsLauncherOnlyByScope) clearAllowsLauncherOnlyByScope[explicitScope] = allow
                                }
                            }
                        }
                    }
                    // R37-P2-15 / R38-P2-9: Drain pending deferred session reconciles using each queued entry's OWN
                    // originating `entry.manager` (null for untagged default sessions vs explicit manager ID), gating
                    // untagged default entries on verified default ownership even when refreshed via explicit session T!
                    val defaultOwnerVerified = !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) &&
                        defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                        defaultManagerDiscovery.observedManagerLocked(ctx.hubGen) == effectiveManager
                    val sessIt = pendingDeferredSessionReconciles.entries.iterator()
                    while (sessIt.hasNext()) {
                        val (scopePair, entry) = sessIt.next()
                        if (entry.hubGen != ctx.hubGen) {
                            sessIt.remove()
                        } else if (scopePair.first == effectiveManager) {
                            val entryEligible = entry.manager != null || defaultOwnerVerified
                            if (entryEligible) {
                                // R33-P2-5 / R36-P2-12: Retain full deferred entry (including restore before-image
                                // guard & originating manager!) until authoritative reconcile returns Applied/Superseded!
                                deferredSessionEntriesToReconcile += scopePair.second to entry
                            }
                        }
                    }
                    val key = ctx.activeSession?.key
                    val activeClearScope = key?.let { PendingClearScope(ctx.manager, effectiveManager, epoch, it) }
                    val inFlight = activeClearScope != null &&
                        activeClearScope !in retiredInFlightClearScopes &&
                        (clearReconcileInFlightByScope[activeClearScope] ?: 0) > 0
                    val token = if (inFlight) null else findPendingClearTokenForScopeLocked(ctx.manager, effectiveManager, epoch, key)
                    Quad(if (token != null) key else null, epoch, token, inFlight)
                }
                if (deferredSessionEntriesToReconcile.isNotEmpty() && (reconcileSessionWithOriginMutation != null || reconcileRestoredSession != null || reconcileAuthoritativeSession != null)) {
                    for ((deferredKey, entry) in deferredSessionEntriesToReconcile) {
                        if (deferredKey == pendingClearKey) continue
                        // R42-P2-26: Revalidate that this deferred entry is STILL the active entry immediately before
                        // dispatch (another mutation on T may have committed while reconciling S!), and bind the
                        // runtime reconciliation strictly to `entry.localMutationSeq`!
                        val entryEpoch = synchronized(hubStorageLock) {
                            if (currentGenLocked() != ctx.hubGen ||
                                pendingDeferredSessionReconciles[effectiveManager to deferredKey] != entry
                            ) {
                                return@synchronized null
                            }
                            if (entry.manager == null) {
                                defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
                            } else {
                                0L
                            }
                        } ?: continue
                        val recOutcome = runCatching {
                            val boundFn = reconcileSessionWithOriginMutation
                            if (boundFn != null) {
                                boundFn.invoke(
                                    ctx.hubGen,
                                    deferredKey,
                                    entry.manager,
                                    effectiveManager,
                                    entryEpoch,
                                    null,
                                    entry.expectedSupersededPick,
                                    false,
                                    entry.localMutationSeq,
                                )
                            } else if ((entry.kind == DeferredSessionReconcileKind.Restore || entry.expectedSupersededPick != null) &&
                                reconcileRestoredSession != null
                            ) {
                                reconcileRestoredSession.invoke(
                                    ctx.hubGen,
                                    deferredKey,
                                    entry.manager,
                                    effectiveManager,
                                    entryEpoch,
                                    entry.expectedSupersededPick,
                                )
                            } else if (reconcileAuthoritativeSession != null) {
                                reconcileAuthoritativeSession.invoke(
                                    ctx.hubGen,
                                    deferredKey,
                                    entry.manager,
                                    effectiveManager,
                                    entryEpoch,
                                )
                            } else {
                                reconcileRestoredSession!!.invoke(
                                    ctx.hubGen,
                                    deferredKey,
                                    entry.manager,
                                    effectiveManager,
                                    entryEpoch,
                                    entry.expectedSupersededPick,
                                )
                            }
                        }
                            .onFailure { if (it is CancellationException) throw it }
                            .getOrDefault(SessionReconcileOutcome.Failed)
                        if (recOutcome == SessionReconcileOutcome.Applied || recOutcome == SessionReconcileOutcome.Superseded) {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == ctx.hubGen &&
                                    pendingDeferredSessionReconciles[effectiveManager to deferredKey] == entry
                                ) {
                                    pendingDeferredSessionReconciles.remove(effectiveManager to deferredKey)
                                }
                                // R45-P2-13: When a deferred generic recovery applies an authoritative row (which
                                // deletes runtime's pending clear guard), synchronize coordinator's pending clear state!
                                if (recOutcome == SessionReconcileOutcome.Applied && currentGenLocked() == ctx.hubGen) {
                                    state.value.sessions.firstOrNull { it.key == deferredKey }?.let { appliedRow ->
                                        onAuthoritativeSessionsSnapshotCommittedLocked(
                                            hubGen = ctx.hubGen,
                                            sessions = listOf(appliedRow),
                                            coveredKeys = setOf(deferredKey),
                                            isStaleRetiredPreClearPick = isStaleRetiredPreClearPickLocked,
                                            onClearConvergedLocked = onClearConvergedLocked,
                                        )
                                    }
                                }
                            }
                        }
                    }
                }
                var clearReconcileStillPending = activeClearInFlight
                var clearReconcileConflict = false
                var resolvedClearOwnedFeedbackNonce: Long? = null
                var resolvedClearAllowLauncherOnly = false
                if (pendingClearKey != null && pendingClearToken != null && (reconcileSessionWithOriginMutation != null || reconcileClearedSession != null || reconcileAuthoritativeSession != null)) {
                    val retryClearScope = PendingClearScope(ctx.manager, effectiveManager, pinnedEpochForClear, pendingClearKey)
                    val isRetryClearStillActiveLocked = {
                        currentGenLocked() == ctx.hubGen &&
                            clearOperationSeqByScope[retryClearScope] == pendingClearToken &&
                            pendingClearReconcileSessions[retryClearScope] == pendingClearToken
                    }
                    val rawExpectedClearedPick = synchronized(hubStorageLock) {
                        preClearPickByScope[retryClearScope]
                    }
                    // R36-P2-9 / R42-P2-25 / R43-P2-17: Re-verify segment state on retry while fencing before-image
                    // retirement against intervening mutations (e.g. a newer pin committing during segment lookup)!
                    val retryGuardClass = resolveClearedPickStaleGuard(
                        hubGen = ctx.hubGen,
                        manager = ctx.manager,
                        effectiveManager = effectiveManager,
                        hubFeatures = ctx.hubFeatures,
                        api = api,
                        sessionKey = pendingClearKey,
                        rawClearedPick = rawExpectedClearedPick,
                        isStillActiveLocked = isRetryClearStillActiveLocked,
                    )
                    val expectedClearedPick = retryGuardClass.staleGuardPick
                    // R42-P2-25 / R44-P2-13: Revalidate pendingClearToken right before dispatching reconciliation,
                    // synchronize `preClearPickByScope` with the reclassified `expectedClearedPick` (removing L once
                    // non-root is proven so subsequent authoritative L snapshots converge even if targeted GET fails!),
                    // AND pass the originating clear's local mutation seq!
                    val (stillActiveBeforeDispatch, expectedClearMutSeq) = synchronized(hubStorageLock) {
                        if (!isRetryClearStillActiveLocked()) {
                            false to null
                        } else {
                            clearAllowsLauncherOnlyByScope[retryClearScope] = retryGuardClass.allowsLauncherOnlyReset
                            if (expectedClearedPick != null) {
                                preClearPickByScope[retryClearScope] = expectedClearedPick
                            } else {
                                preClearPickByScope.remove(retryClearScope)
                            }
                            true to clearOriginMutationSeqByScope[retryClearScope]
                        }
                    }
                    if (stillActiveBeforeDispatch) {
                        val outcome = runCatching {
                            invokeClearReconcile(
                                ctx.hubGen,
                                pendingClearKey,
                                ctx.manager,
                                effectiveManager,
                                pinnedEpochForClear,
                                expectedClearedPick,
                                expectedMutationSeq = expectedClearMutSeq,
                            ) ?: SessionReconcileOutcome.Failed
                        }
                            .onFailure { if (it is CancellationException) throw it }
                            .getOrDefault(SessionReconcileOutcome.Failed)
                        synchronized(hubStorageLock) {
                            // R46-P2-12: Revalidate `isRetryClearStillActiveLocked()` after the suspended targeted
                            // GET completes so an already-converged/retired pending clear can NEVER be resurrected
                            // into `pendingDeferredClearReconciles` or `clearReconcileStillPending` after epoch rotation!
                            if (currentGenLocked() == ctx.hubGen && isRetryClearStillActiveLocked()) {
                                when (outcome) {
                                    SessionReconcileOutcome.Applied, SessionReconcileOutcome.Superseded -> {
                                        // R44-P2-14 / R45-P2-15: Capture clear-owned error nonce and launcher-only
                                        // reset eligibility BEFORE removing the pending clear, while revalidating
                                        // whether the live session row is STILL cleared at publication time!
                                        val ownedNonce = clearPendingFeedbackNonceByScope[retryClearScope]
                                        resolvedClearOwnedFeedbackNonce = ownedNonce
                                        resolvedClearAllowLauncherOnly = clearAllowsLauncherOnlyByScope[retryClearScope] == true
                                        removePendingClearForScopeLocked(
                                            ctx.manager,
                                            effectiveManager,
                                            pinnedEpochForClear,
                                            pendingClearKey,
                                            expectedToken = pendingClearToken,
                                        )
                                    }
                                    SessionReconcileOutcome.OwnershipInvalidated -> {
                                        // R34-P2-7 / R43-P2-19: Temporary ownership invalidation / epoch rotation must
                                        // NEVER drop queued clear reconciliation or its originating mutation seq!
                                        clearReconcileStillPending = true
                                        if (ctx.manager == null) {
                                            val ownerKey = effectiveManager to pendingClearKey
                                            pendingDeferredClearReconciles[ownerKey] = ctx.hubGen
                                            if (expectedClearedPick != null) {
                                                deferredPreClearPickByScope[ownerKey] = expectedClearedPick
                                            } else {
                                                deferredPreClearPickByScope.remove(ownerKey)
                                            }
                                            if (expectedClearMutSeq != null) {
                                                deferredClearOriginMutationSeqByScope[ownerKey] = expectedClearMutSeq
                                            }
                                            deferredClearAllowsLauncherOnlyByScope[ownerKey] = retryGuardClass.allowsLauncherOnlyReset
                                        }
                                    }
                                    SessionReconcileOutcome.OwnerMismatch -> {
                                        // R25-P2-2: Server row contradicted our still-displayed owner — keep pending & surface Conflict!
                                        clearReconcileStillPending = true
                                        clearReconcileConflict = true
                                    }
                                    SessionReconcileOutcome.Failed -> {
                                        clearReconcileStillPending = true
                                    }
                                }
                            }
                        }
                    }
                }
                // P2-5 / R21-P2-9: Revalidate refresh fence, active session/manager, and default owner epoch BEFORE
                // dispatching ANY launcher/roles/readiness/lastGood requests!
                val (canDispatchBundle, effectiveMachineId, followUpBeforeBundle) = synchronized(hubStorageLock) {
                    if (!isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) {
                        return@synchronized Triple(false, null, false)
                    }
                    val cur = state.value
                    val curActiveSession = cur.activeAssistantSession
                    val curActiveManager = SpatialAssistantModelsModel.normalizeManager(curActiveSession?.manager)
                    if (curActiveManager != ctx.manager ||
                        curActiveSession?.key != ctx.activeSession?.key ||
                        isMainAssistantSession(cur, curActiveSession) != ctx.isMainSession
                    ) {
                        hasInFlightRefresh = false
                        if (cur.assistantModels.loading) {
                            state.update { s -> s.copy(assistantModels = s.assistantModels.copy(loading = false)) }
                        }
                        return@synchronized Triple(false, null, false)
                    }
                    if (ctx.manager == null && (
                            defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) || (
                                defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                                    !defaultManagerDiscovery.matchesCurrentOwnerEpochLocked(ctx.hubGen, ctx.discoverySeq, effectiveManager)
                                )
                            )
                    ) {
                        hasInFlightRefresh = false
                        return@synchronized Triple(false, null, true)
                    }
                    val isDefaultMgr = ctx.manager == null ||
                        (defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                            effectiveManager == defaultManagerDiscovery.observedManagerLocked(ctx.hubGen))
                    Triple(true, resolveMachineId(cur, ctx.activeSession, effectiveManager, isDefaultMgr), false)
                }
                if (!canDispatchBundle) {
                    if (followUpBeforeBundle) {
                        refresh(
                            preferredLauncher = null,
                            refreshLaunchers = refreshLaunchers,
                            refreshModels = refreshModels,
                            expectedHubGen = ctx.hubGen,
                            preserveErrorFeedback = preserveErrorFeedback,
                        )
                    }
                    return@launch
                }
                startRolesEpoch = ctx.startRolesEpochs[effectiveManager] ?: 0L
                startReadinessEpoch = ctx.startReadinessEpochs[effectiveManager] ?: 0L

                var selfLaunchersSnapVersion: Long? = null
                var selfLastGoodSnapVersion: Long? = null
                var selfRolesSnapVersion: Long? = null
                var selfReadinessSnapVersion: Long? = null
                var selfRolesDeniedVersion: Long? = null
                var selfLastGoodRestrictedVersion: Long? = null
                var launchersStartSnapVerLocal = 0L
                var launchersFetchStartSeqLocal = 0L
                var lastGoodStartSnapVerLocal = 0L
                var lastGoodFetchStartSeqLocal = 0L
                var rolesStartSnapVerLocal = 0L
                var rolesFetchStartSeqLocal = 0L
                var readinessStartSnapVerLocal = 0L
                var readinessFetchStartSeqLocal = 0L
                val bundle = coroutineScope {
                    val launchersDeferred = async {
                        val mid = effectiveMachineId
                        if (mid.isNullOrBlank()) {
                            SectionResult.Loaded(null)
                        } else {
                            val (lStartSnap, lFetchSeq) = synchronized(hubStorageLock) {
                                (launchersSnapshotVersions[effectiveManager to mid] ?: 0L) to ++launchersFetchStartSeq
                            }
                            launchersStartSnapVerLocal = lStartSnap
                            launchersFetchStartSeqLocal = lFetchSeq
                            fetchSection {
                                if (ctx.isMainSession) {
                                    api.mainAssistantLauncherList(mid, refresh = refreshLaunchers)
                                } else {
                                    api.assistantLauncherList(mid, refresh = refreshLaunchers)
                                }
                            }.also { res ->
                                // R27-P1-1 / R32-P2-3: Commit definitive launcher 403/Unsupported immediately under
                                // causal fetch-start ordering so a cancelled older GET never clears newer launchers!
                                selfLaunchersSnapVersion = commitImmediateModelsRestrictionIfNeeded(
                                    ctx = ctx,
                                    effectiveManager = effectiveManager,
                                    section = ModelsRestrictedSection.Launchers,
                                    result = res,
                                    machineId = mid,
                                    startSnapVer = lStartSnap,
                                    fetchStartSeq = lFetchSeq,
                                )?.first
                            }
                        }
                    }
                    val lastGoodDeferred = async {
                        val key = ctx.activeSession?.key
                        if (key == null) {
                            SectionResult.Loaded(null)
                        } else {
                            val (lgStartSnap, lgFetchSeq) = synchronized(hubStorageLock) {
                                (lastGoodSnapshotVersions[effectiveManager to key] ?: 0L) to ++lastGoodFetchStartSeq
                            }
                            lastGoodStartSnapVerLocal = lgStartSnap
                            lastGoodFetchStartSeqLocal = lgFetchSeq
                            // P2-10 / R28-P1-2 / R32-P2-3: Commit definitive last-good 403/Unsupported immediately
                            // under causal fetch-start ordering!
                            fetchSection { fetchLastGoodModel(ctx.hubGen, effectiveManager, key, api) }.also { res ->
                                val imm = commitImmediateModelsRestrictionIfNeeded(
                                    ctx = ctx,
                                    effectiveManager = effectiveManager,
                                    section = ModelsRestrictedSection.LastGood,
                                    result = res,
                                    sessionKey = key,
                                    startSnapVer = lgStartSnap,
                                    fetchStartSeq = lgFetchSeq,
                                )
                                selfLastGoodSnapVersion = imm?.first
                                selfLastGoodRestrictedVersion = imm?.second
                            }
                        }
                    }
                    val rolesDeferred = async {
                        val (rStartSnap, rFetchSeq) = synchronized(hubStorageLock) {
                            rolesSnapshotVersion to ++rolesFetchStartSeq
                        }
                        rolesStartSnapVerLocal = rStartSnap
                        rolesFetchStartSeqLocal = rFetchSeq
                        fetchRolesSection { api.modelRoles() }.also { res ->
                            // R21-P2-3 / R32-P2-3: Commit definitive roles 403/Unsupported immediately under causal ordering!
                            val imm = commitImmediateModelsRestrictionIfNeeded(
                                ctx = ctx,
                                effectiveManager = effectiveManager,
                                section = ModelsRestrictedSection.Roles,
                                result = res,
                                startSnapVer = rStartSnap,
                                fetchStartSeq = rFetchSeq,
                            )
                            selfRolesSnapVersion = imm?.first
                            selfRolesDeniedVersion = imm?.second
                        }
                    }
                    val readinessDeferred = async {
                        val (rdStartSnap, rdFetchSeq) = synchronized(hubStorageLock) {
                            readinessSnapshotVersion to ++readinessFetchStartSeq
                        }
                        readinessStartSnapVerLocal = rdStartSnap
                        readinessFetchStartSeqLocal = rdFetchSeq
                        val res = if (AssistantReadinessFeature !in ctx.hubFeatures) {
                            SectionResult.Unsupported
                        } else {
                            fetchSection { api.readiness(probe = false) }
                        }
                        // R21-P2-3 / R32-P2-3: Commit definitive readiness 403/Unsupported immediately under causal ordering!
                        selfReadinessSnapVersion = commitImmediateModelsRestrictionIfNeeded(
                            ctx = ctx,
                            effectiveManager = effectiveManager,
                            section = ModelsRestrictedSection.Readiness,
                            result = res,
                            startSnapVer = rdStartSnap,
                            fetchStartSeq = rdFetchSeq,
                        )?.first
                        res
                    }
                    RefreshBundle(
                        launchers = launchersDeferred.await(),
                        lastGood = lastGoodDeferred.await(),
                        roles = rolesDeferred.await(),
                        readiness = readinessDeferred.await(),
                    )
                }

                val resolvedLaunchers = (bundle.launchers as? SectionResult.Loaded)?.value
                val (launcherAndSeq, interruptedAndCatalog, machineStillOwnedBeforeModels) = synchronized(hubStorageLock) {
                    val cur = state.value
                    val prevModels = cur.assistantModels
                    val pinnedEpochBeforeModels = if (ctx.manager == null) {
                        defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
                    } else {
                        0L
                    }
                    // P2-4 / R18-P2-5 / R28-P2-9 / R31-P2-6: Only preserve previous launcher selection & failed-fetch
                    // fallback catalog when refreshing the SAME loaded scope, owner epoch, computer, AND main role!
                    val sameScope = prevModels.loaded &&
                        prevModels.loadedManager == ctx.manager &&
                        prevModels.loadedPinnedManager == effectiveManager &&
                        prevModels.loadedPinnedManagerEpoch == pinnedEpochBeforeModels &&
                        prevModels.loadedSessionKey == ctx.activeSession?.key &&
                        prevModels.loadedMachineId == effectiveMachineId &&
                        prevModels.loadedIsMainSession == ctx.isMainSession
                    // R19-P2-3 / R21-P2-9 / R28-P2-9: Revalidate refresh fence, active scope, main role, default owner
                    // epoch, AND machine ownership immediately BEFORE dispatching api.launcherModels!
                    val curActiveSessionBeforeModels = cur.activeAssistantSession
                    val curActiveMgrBeforeModels = SpatialAssistantModelsModel.normalizeManager(curActiveSessionBeforeModels?.manager)
                    val activeScopeStillMatches = curActiveMgrBeforeModels == ctx.manager &&
                        curActiveSessionBeforeModels?.key == ctx.activeSession?.key &&
                        isMainAssistantSession(cur, curActiveSessionBeforeModels) == ctx.isMainSession
                    val defaultOwnerStillMatches = ctx.manager != null || (
                        !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) && (
                            !defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) ||
                                defaultManagerDiscovery.matchesCurrentOwnerEpochLocked(ctx.hubGen, ctx.discoverySeq, effectiveManager)
                            )
                        )
                    val isDefBeforeModels = ctx.manager == null ||
                        (defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                            effectiveManager == defaultManagerDiscovery.observedManagerLocked(ctx.hubGen))
                    val ownedBeforeModels = isCurrentRefreshLocked(ctx.hubGen, ctx.seq) &&
                        activeScopeStillMatches &&
                        defaultOwnerStillMatches && (
                            effectiveMachineId == null ||
                                if (ctx.activeSession?.machineId?.isNotBlank() == true) {
                                    isSessionMachineAllowedForManager(cur, effectiveMachineId, effectiveManager, isDefBeforeModels)
                                } else {
                                    isMachineOwnedByManager(cur, effectiveMachineId, effectiveManager, isDefBeforeModels)
                                }
                            )
                    // R28-P1-3 / R31-P2-6: Never issue fallback api.launcherModels() when launcher-list was definitively
                    // restricted OR when no current-epoch live launcher catalog exists!
                    val effectiveCatalogBeforeModels = resolvedLaunchers
                        ?: if (sameScope && bundle.launchers is SectionResult.Failed) prevModels.launcherList else null
                    val hasCatalogForModels = effectiveCatalogBeforeModels != null &&
                        bundle.launchers !is SectionResult.Forbidden &&
                        bundle.launchers !is SectionResult.Unsupported
                    Triple(
                        (if (sameScope && hasCatalogForModels) prevModels.selectedLauncherName else null) to modelsLoadSeq,
                        (if (hasCatalogForModels) {
                            interruptedModelsLoads[Triple(ctx.manager, effectiveManager, ctx.activeSession?.key)]
                        } else {
                            null
                        }) to effectiveCatalogBeforeModels,
                        ownedBeforeModels && hasCatalogForModels,
                    )
                }
                val (capturedSelectedLauncher, capturedModelsSeq) = launcherAndSeq
                val (resolvedInterrupted, effectiveCatalogBeforeModels) = interruptedAndCatalog
                val effectivePreferredLauncher = preferredLauncher ?: resolvedInterrupted?.first
                val effectiveForceModelsRefresh = refreshLaunchers || refreshModels || (resolvedInterrupted?.second == true)
                val effectiveCatalogForPick = if (machineStillOwnedBeforeModels) effectiveCatalogBeforeModels else null
                val desiredLauncher = if (machineStillOwnedBeforeModels && effectiveCatalogForPick != null) {
                    pickInitialLauncher(
                        previous = effectivePreferredLauncher ?: capturedSelectedLauncher,
                        session = ctx.activeSession,
                        launchers = effectiveCatalogForPick,
                    )
                } else {
                    null
                }
                val invokedLauncherModels = machineStillOwnedBeforeModels &&
                    !effectiveMachineId.isNullOrBlank() &&
                    !desiredLauncher.isNullOrBlank() &&
                    SpatialAssistantModelsModel.isValidProfileValue(desiredLauncher) &&
                    effectiveCatalogForPick?.launchers?.any { it.name == desiredLauncher } == true
                var modelsTargetReqSeq = 0L
                val modelsResult: SectionResult<LauncherModels?> =
                    if (invokedLauncherModels) {
                        val targetKey = Triple(effectiveManager, effectiveMachineId, desiredLauncher)
                        modelsTargetReqSeq = synchronized(hubStorageLock) { ++launcherModelsTargetSeq }
                        val rawRes = fetchSection {
                            api.launcherModels(effectiveMachineId, desiredLauncher, refresh = effectiveForceModelsRefresh)
                        }
                        // R29-P1-3: Production HttpAssistantManagement converts launcher-model HTTP 404 into null!
                        // Treat an invoked null response as Unsupported so restriction enforcement applies identically.
                        val normalizedRes: SectionResult<LauncherModels?> =
                            if (rawRes is SectionResult.Loaded && rawRes.value == null) {
                                SectionResult.Unsupported
                            } else {
                                rawRes
                            }
                        // R28-P1-3 / R29-P1-4: Record or clear per-launcher catalog restrictions ONLY when no
                        // causally newer direct/refresh lookup has already committed for this (manager, machine, launcher)!
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == ctx.hubGen &&
                                (launcherModelsCommittedSeqByTarget[targetKey] ?: 0L) <= modelsTargetReqSeq
                            ) {
                                when (normalizedRes) {
                                    SectionResult.Forbidden -> {
                                        launcherModelsCommittedSeqByTarget[targetKey] = modelsTargetReqSeq
                                        restrictedLauncherModels[targetKey] = SpatialAssistantModelsErrorKind.Forbidden
                                    }
                                    SectionResult.Unsupported -> {
                                        launcherModelsCommittedSeqByTarget[targetKey] = modelsTargetReqSeq
                                        restrictedLauncherModels[targetKey] = SpatialAssistantModelsErrorKind.NotSupported
                                    }
                                    is SectionResult.Loaded -> if (normalizedRes.value != null) {
                                        launcherModelsCommittedSeqByTarget[targetKey] = modelsTargetReqSeq
                                        restrictedLauncherModels.remove(targetKey)
                                    }
                                    is SectionResult.Failed -> Unit
                                }
                            }
                        }
                        normalizedRes
                    } else {
                        SectionResult.Loaded(null)
                    }

                var needsFollowUpRefresh = false
                var followUpDropPreferred = false
                var followUpAllowStaleRolesRetry = true
                synchronized(hubStorageLock) {
                    if (!isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    hasInFlightRefresh = false
                    // P1-4 / R28-P2-9: Fence against A->B->A bounce AND main-session reassignment!
                    val curActiveSession = state.value.activeAssistantSession
                    val curActiveManager = SpatialAssistantModelsModel.normalizeManager(curActiveSession?.manager)
                    if (curActiveManager != ctx.manager ||
                        curActiveSession?.key != ctx.activeSession?.key ||
                        isMainAssistantSession(state.value, curActiveSession) != ctx.isMainSession
                    ) {
                        if (state.value.assistantModels.loading) {
                            state.update { cur -> cur.copy(assistantModels = cur.assistantModels.copy(loading = false)) }
                        }
                        return@synchronized
                    }
                    // P2-1 / R21-P1-7: Never publish an older refresh against default A after shared discovery moved away or invalidated!
                    if (ctx.manager == null && (
                            defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) || (
                                defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                                    !defaultManagerDiscovery.matchesCurrentOwnerEpochLocked(ctx.hubGen, ctx.discoverySeq, effectiveManager)
                                )
                            )
                    ) {
                        needsFollowUpRefresh = true
                        followUpDropPreferred = true
                        return@synchronized
                    }
                    // R18-P2-4 / R18-P2-5: Revalidate machine ownership against live roster BEFORE committing refresh!
                    val isDefNow = ctx.manager == null ||
                        (defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                            effectiveManager == defaultManagerDiscovery.observedManagerLocked(ctx.hubGen))
                    val machineStillOwnedNow = effectiveMachineId == null ||
                        if (ctx.activeSession?.machineId?.isNotBlank() == true) {
                            isSessionMachineAllowedForManager(state.value, effectiveMachineId, effectiveManager, isDefNow)
                        } else {
                            isMachineOwnedByManager(state.value, effectiveMachineId, effectiveManager, isDefNow)
                        }
                    if (!machineStillOwnedNow) {
                        loadedRolesEpoch = -1L
                        loadedReadinessEpoch = -1L
                        needsFollowUpRefresh = true
                        followUpDropPreferred = true
                        return@synchronized
                    }
                    val modelsSelectionMoved = modelsLoadSeq != capturedModelsSeq
                    val currentRolesEpoch = rolesWriteEpochs[effectiveManager] ?: 0L
                    val currentReadinessEpoch = readinessWriteEpochs[effectiveManager] ?: 0L
                    val rolesMutatedSinceStart = currentRolesEpoch != startRolesEpoch
                    val readinessMutatedSinceStart = currentReadinessEpoch != startReadinessEpoch
                    val prevBefore = state.value.assistantModels
                    val pinnedEpoch = if (ctx.manager == null) {
                        defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
                    } else {
                        0L
                    }
                    // P2-2: Treat a pinned-manager owner-epoch change (A -> B -> A) as a manager change so
                    // failed sections never retain stale pre-B cached data under the new epoch!
                    val managerChangedBefore =
                        prevBefore.loadedManager != ctx.manager ||
                            prevBefore.loadedPinnedManager != effectiveManager ||
                            prevBefore.loadedPinnedManagerEpoch != pinnedEpoch
                    // R19-P2-6 / R20-P2-4 / R21-P2-2 / R21-P2-5: Compare incoming roles revision against THIS concrete
                    // manager's unified watermark (shared across explicit & default views!) AND block older refreshes
                    // from resurrecting roles after a newer denial!
                    val incomingRolesView = (bundle.roles as? SectionResult.Loaded)?.value
                    val expectedDeniedVer = selfRolesDeniedVersion ?: (ctx.startRolesDeniedVersions[effectiveManager] ?: 0L)
                    val rolesDeniedSinceStart = (rolesDeniedVersions[effectiveManager] ?: 0L) != expectedDeniedVer
                    val curRolesRev = if (!managerChangedBefore) {
                        val displayedRev = prevBefore.rolesView?.revision
                        val recordedRev = lastCommittedRolesRevision[effectiveManager]
                        when {
                            displayedRev != null && recordedRev != null -> maxOf(displayedRev, recordedRev)
                            else -> displayedRev ?: recordedRev
                        }
                    } else {
                        lastCommittedRolesRevision[effectiveManager]
                    }
                    val incomingRolesStrictlyNewer = !rolesDeniedSinceStart &&
                        incomingRolesView != null &&
                        (curRolesRev == null || incomingRolesView.revision > curRolesRev)
                    val incomingRolesStrictlyOlder = incomingRolesView != null &&
                        curRolesRev != null &&
                        incomingRolesView.revision < curRolesRev
                    val incomingRolesRestriction = bundle.roles is SectionResult.Forbidden ||
                        bundle.roles is SectionResult.Unsupported
                    val incomingReadinessRestriction = bundle.readiness is SectionResult.Forbidden ||
                        bundle.readiness is SectionResult.Unsupported
                    val rolesOrderAmbiguous = (rolesMutatedSinceStart || rolesDeniedSinceStart) &&
                        !managerChangedBefore &&
                        !incomingRolesStrictlyNewer &&
                        !incomingRolesStrictlyOlder &&
                        !incomingRolesRestriction
                    if ((((managerChangedBefore || loadedRolesEpoch != currentRolesEpoch) && (rolesMutatedSinceStart || rolesDeniedSinceStart)) &&
                            !incomingRolesStrictlyNewer && !incomingRolesRestriction) ||
                        ((managerChangedBefore || loadedReadinessEpoch != currentReadinessEpoch) && readinessMutatedSinceStart && !incomingReadinessRestriction)
                    ) {
                        // R20-P2-5 / R21-P2-5 / R22-P1-4: Apply definitive roles / readiness Forbidden or Unsupported restrictions
                        // against matching concrete cached manager before early-returning; keep lastCommittedRolesRevision intact!
                        if ((incomingRolesRestriction || incomingReadinessRestriction) &&
                            matchesCachedConcreteManagerLocked(state.value, ctx.manager, effectiveManager, pinnedEpoch)
                        ) {
                            val applyRolesRestrict = incomingRolesRestriction && !(
                                rolesFetchStartSeqLocal > 0L &&
                                    rolesSnapshotVersion != (selfRolesSnapVersion ?: rolesStartSnapVerLocal) &&
                                    (rolesCommittedFetchStartSeq[effectiveManager] ?: 0L) > rolesFetchStartSeqLocal
                                )
                            val applyReadinessRestrict = incomingReadinessRestriction && !(
                                readinessFetchStartSeqLocal > 0L &&
                                    readinessSnapshotVersion != (selfReadinessSnapVersion ?: readinessStartSnapVerLocal) &&
                                    (readinessCommittedFetchStartSeq[effectiveManager] ?: 0L) > readinessFetchStartSeqLocal
                                )
                            if (applyRolesRestrict) {
                                rolesSnapshotVersion++
                                if (rolesFetchStartSeqLocal > 0L) {
                                    rolesCommittedFetchStartSeq[effectiveManager] = maxOf(
                                        rolesCommittedFetchStartSeq[effectiveManager] ?: 0L,
                                        rolesFetchStartSeqLocal,
                                    )
                                }
                                bumpRolesDeniedVersionLocked(effectiveManager)
                            }
                            if (applyReadinessRestrict) {
                                readinessSnapshotVersion++
                                if (readinessFetchStartSeqLocal > 0L) {
                                    readinessCommittedFetchStartSeq[effectiveManager] = maxOf(
                                        readinessCommittedFetchStartSeq[effectiveManager] ?: 0L,
                                        readinessFetchStartSeqLocal,
                                    )
                                }
                            }
                            if (applyRolesRestrict || applyReadinessRestrict) {
                                state.update { cur ->
                                    val prev = cur.assistantModels
                                    cur.copy(
                                        assistantModels = prev.copy(
                                            rolesView = if (applyRolesRestrict) null else prev.rolesView,
                                            rolesSupported = if (applyRolesRestrict) bundle.roles is SectionResult.Forbidden else prev.rolesSupported,
                                            rolesForbidden = if (applyRolesRestrict) bundle.roles is SectionResult.Forbidden else prev.rolesForbidden,
                                            readiness = if (applyReadinessRestrict) null else prev.readiness,
                                            readinessSupported = if (applyReadinessRestrict) bundle.readiness is SectionResult.Forbidden else prev.readinessSupported,
                                            readinessForbidden = if (applyReadinessRestrict) bundle.readiness is SectionResult.Forbidden else prev.readinessForbidden,
                                        ),
                                    )
                                }
                            }
                        }
                        loadedRolesEpoch = -1L
                        loadedReadinessEpoch = -1L
                        needsFollowUpRefresh = true
                        return@synchronized
                    }
                    // P2-2 / R19-P2-6 / R21-P2-5 / R22-P2-4: Never adopt a strictly older roles revision (even on an ordinary
                    // refresh without concurrent mutations!), and only advance loadedRolesEpoch when sections resolved cleanly!
                    val rolesDefinitive = bundle.roles !is SectionResult.Failed
                    val readinessDefinitive = bundle.readiness !is SectionResult.Failed
                    val pickerSectionsDefinitive = bundle.launchers !is SectionResult.Failed &&
                        bundle.lastGood !is SectionResult.Failed &&
                        modelsResult !is SectionResult.Failed
                    val adoptIncomingRoles = incomingRolesRestriction || (
                        !rolesDeniedSinceStart &&
                            !incomingRolesStrictlyOlder && (
                                managerChangedBefore ||
                                    !rolesMutatedSinceStart ||
                                    incomingRolesStrictlyNewer
                                )
                        )
                    if (incomingRolesRestriction && (rolesMutatedSinceStart || rolesDeniedSinceStart) && !managerChangedBefore) {
                        loadedRolesEpoch = -1L
                        needsFollowUpRefresh = true
                    } else if (rolesOrderAmbiguous || (rolesDeniedSinceStart && !incomingRolesRestriction)) {
                        loadedRolesEpoch = -1L
                        needsFollowUpRefresh = true
                    } else if (incomingRolesStrictlyOlder) {
                        val sameConcreteCached = prevBefore.loadedPinnedManager == effectiveManager
                        if (!sameConcreteCached || prevBefore.rolesView == null) {
                            loadedRolesEpoch = -1L
                            if (allowStaleRolesRetry) {
                                needsFollowUpRefresh = true
                                followUpAllowStaleRolesRetry = false
                            }
                        }
                    } else if (rolesDefinitive && (!managerChangedBefore || pickerSectionsDefinitive)) {
                        if (incomingRolesStrictlyNewer && rolesMutatedSinceStart) {
                            loadedRolesEpoch = currentRolesEpoch
                        } else if (managerChangedBefore || !rolesMutatedSinceStart) {
                            loadedRolesEpoch = startRolesEpoch
                        }
                    } else if (managerChangedBefore) {
                        loadedRolesEpoch = -1L
                    }
                    // R18-P2-11 / R19-P2-6 / R20-P2-4 / R21-P2-2 / R21-P2-5: Update snapshot versions & concrete-manager watermark!
                    if (rolesDefinitive && adoptIncomingRoles) {
                        rolesSnapshotVersion++
                        if (incomingRolesView != null) {
                            lastCommittedRolesRevision[effectiveManager] = maxOf(
                                lastCommittedRolesRevision[effectiveManager] ?: Long.MIN_VALUE,
                                incomingRolesView.revision,
                            )
                        } else if (incomingRolesRestriction) {
                            bumpRolesDeniedVersionLocked(effectiveManager)
                        }
                    }
                    if (readinessDefinitive && (managerChangedBefore || !readinessMutatedSinceStart || incomingReadinessRestriction)) {
                        readinessSnapshotVersion++
                    }
                    if (incomingReadinessRestriction && readinessMutatedSinceStart && !managerChangedBefore) {
                        loadedReadinessEpoch = -1L
                        needsFollowUpRefresh = true
                    } else if (readinessDefinitive) {
                        if (managerChangedBefore || !readinessMutatedSinceStart) {
                            loadedReadinessEpoch = startReadinessEpoch
                        }
                    } else if (managerChangedBefore) {
                        loadedReadinessEpoch = -1L
                    }
                    interruptedModelsLoads.remove(Triple(ctx.manager, effectiveManager, ctx.activeSession?.key))
                    state.update { cur ->
                        val prev = cur.assistantModels
                        val managerChanged =
                            prev.loadedManager != ctx.manager ||
                                prev.loadedPinnedManager != effectiveManager ||
                                prev.loadedPinnedManagerEpoch != pinnedEpoch
                        val sessionChanged = prev.loadedSessionKey != ctx.activeSession?.key
                        val machineChanged = prev.loadedMachineId != effectiveMachineId
                        val roleChanged = prev.loadedIsMainSession != ctx.isMainSession
                        val sameLauncher = prev.selectedLauncherName == desiredLauncher

                        val launchersSuperseded = !effectiveMachineId.isNullOrBlank() &&
                            launchersFetchStartSeqLocal > 0L &&
                            (launchersSnapshotVersions[effectiveManager to effectiveMachineId] ?: 0L) !=
                                (selfLaunchersSnapVersion ?: launchersStartSnapVerLocal) &&
                            (launchersCommittedFetchStartSeq[effectiveManager to effectiveMachineId] ?: 0L) > launchersFetchStartSeqLocal
                        val nextLaunchers = if (launchersSuperseded && !managerChanged && !sessionChanged && !machineChanged && !roleChanged) {
                            prev.launcherList
                        } else {
                            when (val r = bundle.launchers) {
                                is SectionResult.Loaded -> {
                                    if (!effectiveMachineId.isNullOrBlank() && launchersFetchStartSeqLocal > 0L) {
                                        val lk = effectiveManager to effectiveMachineId
                                        launchersSnapshotVersions[lk] = (launchersSnapshotVersions[lk] ?: 0L) + 1L
                                        launchersCommittedFetchStartSeq[lk] = maxOf(
                                            launchersCommittedFetchStartSeq[lk] ?: 0L,
                                            launchersFetchStartSeqLocal,
                                        )
                                    }
                                    r.value
                                }
                                SectionResult.Unsupported, SectionResult.Forbidden -> {
                                    if (!effectiveMachineId.isNullOrBlank() && launchersFetchStartSeqLocal > 0L) {
                                        val lk = effectiveManager to effectiveMachineId
                                        launchersSnapshotVersions[lk] = (launchersSnapshotVersions[lk] ?: 0L) + 1L
                                        launchersCommittedFetchStartSeq[lk] = maxOf(
                                            launchersCommittedFetchStartSeq[lk] ?: 0L,
                                            launchersFetchStartSeqLocal,
                                        )
                                    }
                                    null
                                }
                                // R18-P2-5 / R28-P2-9: Never retain previous computer's or opposite main/secondary role's launcher list!
                                is SectionResult.Failed -> if (managerChanged || sessionChanged || machineChanged || roleChanged) null else prev.launcherList
                            }
                        }
                        val modelsTargetKey = if (!effectiveMachineId.isNullOrBlank() && !desiredLauncher.isNullOrBlank()) {
                            Triple(effectiveManager, effectiveMachineId, desiredLauncher)
                        } else {
                            null
                        }
                        val modelsSupersededByNewerTarget = invokedLauncherModels &&
                            modelsTargetKey != null &&
                            (launcherModelsCommittedSeqByTarget[modelsTargetKey] ?: 0L) > modelsTargetReqSeq
                        val currentTargetRestriction = modelsTargetKey?.let { restrictedLauncherModels[it] }
                        val nextModels = if (modelsSupersededByNewerTarget) {
                            if (currentTargetRestriction != null) null
                            else if (managerChanged || sessionChanged || machineChanged || roleChanged || !sameLauncher) null
                            else prev.selectedLauncherModels
                        } else {
                            when (val r = modelsResult) {
                                is SectionResult.Loaded -> r.value
                                SectionResult.Unsupported, SectionResult.Forbidden -> null
                                // R18-P2-5 / R28-P2-9: Never retain previous computer's or role's model catalog on failure!
                                is SectionResult.Failed ->
                                    if (managerChanged || sessionChanged || machineChanged || roleChanged || !sameLauncher || currentTargetRestriction != null) null
                                    else prev.selectedLauncherModels
                            }
                        }
                        val nextModelsError: SpatialAssistantModelsErrorKind? = when {
                            desiredLauncher == null || nextLaunchers == null -> null
                            modelsSupersededByNewerTarget -> currentTargetRestriction
                            modelsResult is SectionResult.Forbidden -> SpatialAssistantModelsErrorKind.Forbidden
                            modelsResult is SectionResult.Unsupported -> SpatialAssistantModelsErrorKind.NotSupported
                            modelsResult is SectionResult.Loaded && invokedLauncherModels -> null
                            else -> currentTargetRestriction
                        }
                        // R29-P1-2: Never resurrect Last Good from an earlier refresh if direct restoreLastGoodModel
                        // returned 403/Unsupported/NoLastGood while this refresh was in flight!
                        val expectedLgRestrictedVer = selfLastGoodRestrictedVersion ?: (
                            ctx.activeSession?.key?.let { ctx.startLastGoodRestrictedVersions[effectiveManager to it] ?: 0L } ?: 0L
                            )
                        val lgDeniedSinceStart = ctx.activeSession?.key?.let { key ->
                            (lastGoodRestrictedVersions[effectiveManager to key] ?: 0L) != expectedLgRestrictedVer
                        } == true
                        val lgSupersededByNewer = ctx.activeSession?.key?.let { key ->
                            lastGoodFetchStartSeqLocal > 0L &&
                                (lastGoodSnapshotVersions[effectiveManager to key] ?: 0L) != (selfLastGoodSnapVersion ?: lastGoodStartSnapVerLocal) &&
                                (lastGoodCommittedFetchStartSeq[effectiveManager to key] ?: 0L) > lastGoodFetchStartSeqLocal
                        } == true
                        val nextLastGood = if (lgDeniedSinceStart) {
                            null
                        } else if (lgSupersededByNewer && !managerChanged && !sessionChanged) {
                            prev.lastGood
                        } else {
                            when (val r = bundle.lastGood) {
                                is SectionResult.Loaded -> {
                                    ctx.activeSession?.key?.let { key ->
                                        if (lastGoodFetchStartSeqLocal > 0L) {
                                            val lgk = effectiveManager to key
                                            lastGoodSnapshotVersions[lgk] = (lastGoodSnapshotVersions[lgk] ?: 0L) + 1L
                                            lastGoodCommittedFetchStartSeq[lgk] = maxOf(
                                                lastGoodCommittedFetchStartSeq[lgk] ?: 0L,
                                                lastGoodFetchStartSeqLocal,
                                            )
                                            lastGoodCurrentlyDenied[lgk] = false
                                        }
                                    }
                                    r.value
                                }
                                SectionResult.Unsupported, SectionResult.Forbidden -> {
                                    ctx.activeSession?.key?.let { key ->
                                        if (lastGoodFetchStartSeqLocal > 0L) {
                                            val lgk = effectiveManager to key
                                            lastGoodSnapshotVersions[lgk] = (lastGoodSnapshotVersions[lgk] ?: 0L) + 1L
                                            lastGoodCommittedFetchStartSeq[lgk] = maxOf(
                                                lastGoodCommittedFetchStartSeq[lgk] ?: 0L,
                                                lastGoodFetchStartSeqLocal,
                                            )
                                            lastGoodCurrentlyDenied[lgk] = true
                                        }
                                    }
                                    null
                                }
                                // P2-4: Clear lastGood on manager reassignment even when SessionKey is unchanged!
                                is SectionResult.Failed -> if (managerChanged || sessionChanged) null else prev.lastGood
                            }
                        }
                        val rolesSupersededByNewer = !incomingRolesStrictlyNewer &&
                            rolesFetchStartSeqLocal > 0L &&
                            rolesSnapshotVersion != (selfRolesSnapVersion ?: rolesStartSnapVerLocal) &&
                            (rolesCommittedFetchStartSeq[effectiveManager] ?: 0L) > rolesFetchStartSeqLocal
                        val preserveLocalRoles = !adoptIncomingRoles || (rolesSupersededByNewer && !managerChanged)
                        if (!preserveLocalRoles && rolesFetchStartSeqLocal > 0L && bundle.roles !is SectionResult.Failed) {
                            rolesCommittedFetchStartSeq[effectiveManager] = maxOf(
                                rolesCommittedFetchStartSeq[effectiveManager] ?: 0L,
                                rolesFetchStartSeqLocal,
                            )
                        }
                        val sameConcreteForRoles = prev.loadedPinnedManager == effectiveManager
                        val nextRolesSupported = if (preserveLocalRoles) {
                            if (sameConcreteForRoles) prev.rolesSupported else true
                        } else {
                            when (bundle.roles) {
                                SectionResult.Unsupported -> false
                                is SectionResult.Loaded -> true
                                SectionResult.Forbidden -> true
                                // R19-P2-7: Reset inherited capability flag to true when switching managers so B's
                                // unsupported status never destroys A's retained edit draft on a transient A failure!
                                is SectionResult.Failed -> if (managerChanged) true else prev.rolesSupported
                            }
                        }
                        val nextRolesForbidden = if (preserveLocalRoles) {
                            if (sameConcreteForRoles) prev.rolesForbidden else false
                        } else {
                            when (bundle.roles) {
                                SectionResult.Forbidden -> true
                                is SectionResult.Loaded, SectionResult.Unsupported -> false
                                is SectionResult.Failed -> if (managerChanged) false else prev.rolesForbidden
                            }
                        }
                        val nextRolesView = if (preserveLocalRoles) {
                            if (sameConcreteForRoles) prev.rolesView else null
                        } else {
                            when (val r = bundle.roles) {
                                is SectionResult.Loaded -> r.value
                                SectionResult.Unsupported, SectionResult.Forbidden -> null
                                is SectionResult.Failed -> if (managerChanged) null else prev.rolesView
                            }
                        }
                        // R20-P2-5 / R32-P2-3: Apply definitive readiness Forbidden / Unsupported consistently under causal ordering!
                        val readinessSupersededByNewer = readinessFetchStartSeqLocal > 0L &&
                            readinessSnapshotVersion != (selfReadinessSnapVersion ?: readinessStartSnapVerLocal) &&
                            (readinessCommittedFetchStartSeq[effectiveManager] ?: 0L) > readinessFetchStartSeqLocal
                        val preserveLocalReadiness = !managerChanged && (
                            readinessSupersededByNewer || (readinessMutatedSinceStart && !incomingReadinessRestriction)
                            )
                        if (!preserveLocalReadiness && readinessFetchStartSeqLocal > 0L && bundle.readiness !is SectionResult.Failed) {
                            readinessCommittedFetchStartSeq[effectiveManager] = maxOf(
                                readinessCommittedFetchStartSeq[effectiveManager] ?: 0L,
                                readinessFetchStartSeqLocal,
                            )
                        }
                        val nextReadinessSupported = if (preserveLocalReadiness) {
                            prev.readinessSupported
                        } else {
                            when (bundle.readiness) {
                                SectionResult.Unsupported -> false
                                is SectionResult.Loaded -> true
                                SectionResult.Forbidden -> true
                                // R19-P2-7: Reset inherited readiness capability flag on manager switch!
                                is SectionResult.Failed -> if (managerChanged) true else prev.readinessSupported
                            }
                        }
                        val nextReadinessForbidden = if (preserveLocalReadiness) {
                            prev.readinessForbidden
                        } else {
                            when (bundle.readiness) {
                                SectionResult.Forbidden -> true
                                is SectionResult.Loaded, SectionResult.Unsupported -> false
                                is SectionResult.Failed -> if (managerChanged) false else prev.readinessForbidden
                            }
                        }
                        val nextReadiness = if (preserveLocalReadiness) {
                            prev.readiness
                        } else {
                            when (val r = bundle.readiness) {
                                is SectionResult.Loaded -> r.value
                                SectionResult.Unsupported, SectionResult.Forbidden -> null
                                is SectionResult.Failed -> if (managerChanged) null else prev.readiness
                            }
                        }

                        // P2-4 / R18-P2-5 / R28-P2-9 / R30-P2-5 / R31-P2-7 / R31-P2-8 / R32-P2-6:
                        // Cancel any in-flight direct launcher lookup whose target disappeared from nextLaunchers
                        // (even when started BEFORE capturedModelsSeq was sampled!).
                        val preserveMovedLauncherCandidate = modelsSelectionMoved && !managerChanged && !sessionChanged && !machineChanged && !roleChanged
                        val movedLauncherStillInCatalog = nextLaunchers != null &&
                            !prev.selectedLauncherName.isNullOrBlank() &&
                            nextLaunchers.launchers.any { it.name == prev.selectedLauncherName }
                        val inFlightRemovedFromCatalog = inFlightModelsLoadLauncher != null && (
                            nextLaunchers == null || nextLaunchers.launchers.none { it.name == inFlightModelsLoadLauncher }
                            )
                        val preserveMovedLauncher = preserveMovedLauncherCandidate && movedLauncherStillInCatalog
                        if ((preserveMovedLauncherCandidate && !movedLauncherStillInCatalog) || inFlightRemovedFromCatalog) {
                            modelsLoadSeq++
                            modelsLoadJob?.cancel()
                            modelsLoadJob = null
                            inFlightModelsLoadManager = null
                            inFlightModelsLoadEffectiveManager = null
                            inFlightModelsLoadSessionKey = null
                            inFlightModelsLoadLauncher = null
                            inFlightModelsLoadRefresh = false
                        }
                        val finalSelectedLauncher = if (preserveMovedLauncher) prev.selectedLauncherName else desiredLauncher
                        val finalTargetRestriction = if (!effectiveMachineId.isNullOrBlank() && !finalSelectedLauncher.isNullOrBlank()) {
                            restrictedLauncherModels[Triple(effectiveManager, effectiveMachineId, finalSelectedLauncher)]
                        } else {
                            null
                        }
                        val adoptRefreshSuccessForSameMovedLauncher = preserveMovedLauncher &&
                            finalSelectedLauncher == desiredLauncher &&
                            invokedLauncherModels &&
                            !modelsSupersededByNewerTarget &&
                            modelsResult is SectionResult.Loaded &&
                            modelsResult.value != null
                        val finalSelectedModels = when {
                            finalTargetRestriction != null -> null
                            adoptRefreshSuccessForSameMovedLauncher -> modelsResult.value
                            preserveMovedLauncher -> prev.selectedLauncherModels
                            else -> nextModels
                        }
                        val finalSelectedModelsError = when {
                            finalSelectedLauncher == null || nextLaunchers == null -> null
                            adoptRefreshSuccessForSameMovedLauncher -> null
                            preserveMovedLauncher -> finalTargetRestriction ?: prev.selectedLauncherModelsError
                            else -> nextModelsError
                        }
                        val firstError = listOfNotNull(
                            bundle.launchers,
                            bundle.roles.takeUnless { rolesMutatedSinceStart && !managerChanged },
                            bundle.readiness.takeUnless { readinessMutatedSinceStart && !managerChanged },
                            bundle.lastGood,
                            modelsResult.takeUnless { preserveMovedLauncher },
                        ).filterIsInstance<SectionResult.Failed>()
                            .firstOrNull()
                            ?.error
                        val classified = firstError?.let(SpatialAssistantModelsModel::classifyError)
                        val clearPendingForSession = hasPendingClearForScopeLocked(
                            ctx.manager,
                            effectiveManager,
                            pinnedEpoch,
                            ctx.activeSession?.key,
                        )
                        // R45-P2-15 / R46-P2-13: Inspect the live session row AT PUBLICATION TIME before deciding
                        // whether to preserve any existing clear confirmation notice OR publish a new one so an
                        // intervening WebSocket pick (e.g. explicit model B) can NEVER stay paired with
                        // `ModelPickClearConfirmed` / `ModelPickCleared` ("Conversation now follows default model")!
                        val liveRowAtCommit = ctx.activeSession?.key?.let { key ->
                            cur.sessions.firstOrNull {
                                it.key == key && SpatialAssistantModelsModel.normalizeManager(it.manager) == ctx.manager
                            }
                        }
                        val prevClearNoticeContradicted = !managerChanged &&
                            !sessionChanged &&
                            prev.feedbackErrorKind == null &&
                            (prev.feedbackKind == SpatialAssistantModelsNoticeKind.ModelPickCleared ||
                                prev.feedbackKind == SpatialAssistantModelsNoticeKind.ModelPickClearConfirmed) &&
                            liveRowAtCommit != null &&
                            !SpatialHubRuntime.isClearedModelPick(
                                liveRowAtCommit.modelPick,
                                allowLauncherOnly = confirmedClearAllowsLauncherOnlyBySession[liveRowAtCommit.key] == true,
                            )
                        // P3-6 / R30-P2-7 / R43-P2-18 / R44-P2-14 / R46-P2-13: Preserve newer independently generated
                        // feedback (e.g. a readiness probe failure completing while Refresh was in flight), WHILE
                        // clearing a clear-owned failure nonce once THIS refresh reconciled that clear AND dropping
                        // any earlier WS/local clear confirmation contradicted by the live session row!
                        val showingResolvedOwnClearError = !managerChanged &&
                            !sessionChanged &&
                            !clearPendingForSession &&
                            resolvedClearOwnedFeedbackNonce != null &&
                            prev.feedbackNonce == resolvedClearOwnedFeedbackNonce &&
                            (prev.feedbackErrorKind == SpatialAssistantModelsErrorKind.Failed ||
                                prev.feedbackErrorKind == SpatialAssistantModelsErrorKind.Conflict)
                        val feedbackAdvancedSinceStart = !managerChanged && !sessionChanged &&
                            prev.feedbackNonce != ctx.startFeedbackNonce
                        val preserveNewerIndependentFeedback = !showingResolvedOwnClearError &&
                            !prevClearNoticeContradicted &&
                            (feedbackAdvancedSinceStart || (preserveErrorFeedback && !managerChanged && !sessionChanged)) &&
                            (prev.feedbackKind != null || prev.feedbackErrorKind != null)
                        val keepExistingFeedback = !showingResolvedOwnClearError &&
                            !prevClearNoticeContradicted && (
                                preserveErrorFeedback ||
                                    preserveMovedLauncher ||
                                    feedbackAdvancedSinceStart ||
                                    lgDeniedSinceStart ||
                                    (rolesMutatedSinceStart && !managerChanged) ||
                                    (readinessMutatedSinceStart && !managerChanged)
                                )

                        // R29-P2-5: Recompute activeClearInFlight at commit time so a clear that succeeded while
                        // this refresh was in flight never has its cleared warning restored by a stale start flag!
                        val stillClearInFlight = ctx.activeSession?.key?.let { key ->
                            val scope = PendingClearScope(ctx.manager, effectiveManager, pinnedEpoch, key)
                            scope !in retiredInFlightClearScopes && (clearReconcileInFlightByScope[scope] ?: 0) > 0
                        } == true
                        val effectiveClearConflict = clearPendingForSession && clearReconcileConflict
                        val effectiveErrorKind = if (preserveNewerIndependentFeedback) {
                            prev.feedbackErrorKind
                        } else if (clearPendingForSession) {
                            if (effectiveClearConflict) {
                                SpatialAssistantModelsErrorKind.Conflict
                            } else {
                                classified?.first ?: SpatialAssistantModelsErrorKind.Failed
                            }
                        } else if (keepExistingFeedback) {
                            prev.feedbackErrorKind
                        } else {
                            classified?.first
                        }
                        val resolvedClearSettledAtCommit = liveRowAtCommit != null && SpatialHubRuntime.isClearedModelPick(
                            liveRowAtCommit.modelPick,
                            allowLauncherOnly = resolvedClearAllowLauncherOnly,
                        )
                        val effectiveNoticeKind = if (preserveNewerIndependentFeedback) {
                            prev.feedbackKind
                        } else if (clearPendingForSession) {
                            null
                        } else if (showingResolvedOwnClearError && classified == null && resolvedClearSettledAtCommit) {
                            SpatialAssistantModelsNoticeKind.ModelPickClearConfirmed
                        } else if (keepExistingFeedback) {
                            prev.feedbackKind
                        } else {
                            null
                        }
                        val effectiveErrorDetail = if (preserveNewerIndependentFeedback) {
                            prev.feedbackDetail
                        } else if (clearPendingForSession) {
                            classified?.second
                        } else if (keepExistingFeedback) {
                            prev.feedbackDetail
                        } else {
                            classified?.second
                        }
                        val bumpFeedbackNonce = !preserveNewerIndependentFeedback &&
                            (clearPendingForSession || showingResolvedOwnClearError || prevClearNoticeContradicted || (!keepExistingFeedback && classified != null))
                        val nextFeedbackNonce = if (bumpFeedbackNonce) prev.feedbackNonce + 1L else prev.feedbackNonce
                        if (effectiveNoticeKind == SpatialAssistantModelsNoticeKind.ModelPickClearConfirmed) {
                            ctx.activeSession?.key?.let { key ->
                                confirmedClearAllowsLauncherOnlyBySession[key] = resolvedClearAllowLauncherOnly
                            }
                        } else if (prevClearNoticeContradicted) {
                            liveRowAtCommit.key.let { confirmedClearAllowsLauncherOnlyBySession.remove(it) }
                        }
                        // R41-P2-14 / R42-P2-24 / R43-P2-18: Only record pending-clear ownership of the displayed
                        // feedbackNonce when the clear error/conflict itself produced the displayed feedback (NEVER
                        // when a newer independent probe/mutation or unrelated section failure owns it!).
                        if (clearPendingForSession) {
                            ctx.activeSession?.key?.let { key ->
                                val pendingScope = PendingClearScope(ctx.manager, effectiveManager, pinnedEpoch, key)
                                val displayedFeedbackOwnedByClear = !preserveNewerIndependentFeedback &&
                                    (effectiveClearConflict || classified == null)
                                if (displayedFeedbackOwnedByClear) {
                                    clearPendingFeedbackNonceByScope[pendingScope] = nextFeedbackNonce
                                } else if (!preserveNewerIndependentFeedback || clearPendingFeedbackNonceByScope[pendingScope] != nextFeedbackNonce) {
                                    clearPendingFeedbackNonceByScope.remove(pendingScope)
                                }
                            }
                        }

                        cur.copy(
                            assistantModels = prev.copy(
                                hubGeneration = ctx.hubGen,
                                loadedManager = ctx.manager,
                                loadedPinnedManager = effectiveManager,
                                loadedPinnedManagerEpoch = pinnedEpoch,
                                loadedSessionKey = ctx.activeSession?.key,
                                loadedMachineId = effectiveMachineId,
                                loadedIsMainSession = ctx.isMainSession,
                                loaded = true,
                                loading = false,
                                clearReconcilePending = clearPendingForSession || stillClearInFlight,
                                launcherList = nextLaunchers,
                                selectedLauncherName = finalSelectedLauncher,
                                selectedLauncherModels = finalSelectedModels,
                                selectedLauncherModelsError = finalSelectedModelsError,
                                launcherModelsLoading = if (preserveMovedLauncher) prev.launcherModelsLoading else false,
                                lastGood = nextLastGood,
                                // R19-P2-4 / R26-P1-3 / R27-P1-1 / R28-P2-1 / R28-P2-9 / R29-P2-10: Clear BOTH pendingSwitch AND
                                // retryablePendingSwitches whenever machine contradicts roster, launcher catalog is
                                // restricted, conversation role changed, or live launcher / supervision policy no longer permits the target!
                                pendingSwitch = if (isActiveSessionMachineContradictedLocked(cur, effectiveManager, isDefNow) ||
                                    bundle.launchers is SectionResult.Forbidden ||
                                    bundle.launchers is SectionResult.Unsupported
                                ) {
                                    ctx.activeSession?.key?.let { key ->
                                        retryablePendingSwitches.remove(Triple(ctx.manager, effectiveManager, key))
                                    }
                                    null
                                } else {
                                    val retryKey = ctx.activeSession?.key?.let { key ->
                                        Triple(ctx.manager, effectiveManager, key)
                                    }
                                    val candidate = if (sessionChanged || managerChanged || machineChanged || roleChanged) {
                                        retryKey?.let { retryablePendingSwitches[it] }
                                    } else {
                                        prev.pendingSwitch ?: retryKey?.let { retryablePendingSwitches[it] }
                                    }
                                    candidate?.takeIf { cand ->
                                        val roleMatches = cand.isMainSession == ctx.isMainSession
                                        val permMatches = pendingSwitchPermissionModeMatches(cand, ctx.activeSession)
                                        val modelsRestricted = !ctx.demoMode &&
                                            restrictedLauncherModels[Triple(effectiveManager, effectiveMachineId, cand.targetPick.launcher)] != null
                                        val ok = roleMatches && permMatches && (
                                            ctx.demoMode || (
                                                !modelsRestricted && nextLaunchers?.launchers?.any { l ->
                                                    l.name == cand.targetPick.launcher &&
                                                        (!cand.switchState.supervisionRequired || PersonaModelPanel.launcherSupervisionPolicy(l))
                                                } == true
                                                )
                                            )
                                        if (!ok && retryKey != null && (!roleMatches || !permMatches || bundle.launchers is SectionResult.Loaded || modelsRestricted)) {
                                            retryablePendingSwitches.remove(retryKey)
                                        }
                                        ok
                                    }
                                },
                                rolesView = nextRolesView,
                                rolesSupported = nextRolesSupported,
                                rolesForbidden = nextRolesForbidden,
                                readiness = nextReadiness,
                                readinessSupported = nextReadinessSupported,
                                readinessForbidden = nextReadinessForbidden,
                                feedbackKind = effectiveNoticeKind,
                                feedbackErrorKind = effectiveErrorKind,
                                feedbackDetail = effectiveErrorDetail,
                                feedbackNonce = nextFeedbackNonce,
                            ),
                        )
                    }
                }
                if (needsFollowUpRefresh) {
                    refresh(
                        expectedHubGen = ctx.hubGen,
                        refreshLaunchers = false,
                        preserveErrorFeedback = true,
                        refreshModels = if (followUpDropPreferred) false else refreshModels,
                        preferredLauncher = if (followUpDropPreferred) null else preferredLauncher,
                        allowStaleRolesRetry = followUpAllowStaleRolesRetry,
                    )
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (kind, detail) = SpatialAssistantModelsModel.classifyError(e)
                finishRefreshError(ctx, kind, detail, preserveErrorFeedback)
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
                    if (isCurrentRefreshLocked(ctx.hubGen, ctx.seq) && state.value.assistantModels.loading) {
                        state.update { cur ->
                            cur.copy(assistantModels = cur.assistantModels.copy(loading = false))
                        }
                    }
                }
            }
        }
    }

    fun selectLauncher(
        launcherName: String,
        refresh: Boolean = false,
        expectedHubGen: Long? = null,
        expectedScope: SpatialModelsScopeToken? = null,
        emitConflictOnMismatch: Boolean = true,
        expectedModelsLoadSeq: Long? = null,
    ) {
        if (launcherName.isEmpty() || !SpatialAssistantModelsModel.isValidProfileValue(launcherName)) {
            emitValidationError(expectedHubGen, SpatialAssistantModelsErrorKind.InvalidLauncher)
            return
        }
        val cleanLauncher = launcherName
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            // R20-P2-8: Atomic modelsLoadSeq fence so a delayed post-restore/pick reload never overwrites a newer selection!
            if (expectedModelsLoadSeq != null && modelsLoadSeq != expectedModelsLoadSeq) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
            // P1-2 / P2-1 / R28-P2-9: Enforce loaded + active scope + main-session role + current default manager!
            if (!st.assistantModels.loaded ||
                st.assistantModels.loadedManager != manager ||
                st.assistantModels.loadedSessionKey != activeSession?.key ||
                st.assistantModels.loadedIsMainSession != isMainAssistantSession(st, activeSession) ||
                !matchesExpectedScopeLocked(st, expectedScope) ||
                isObsoleteDefaultManagerLocked(st)
            ) {
                if (emitConflictOnMismatch) {
                    emitValidationErrorLocked(SpatialAssistantModelsErrorKind.Conflict)
                }
                return
            }
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            val scope = activeScopeLocked() ?: defaultScope
            val effectiveManager = manager ?: st.assistantModels.loadedPinnedManager
            val isDefaultMgr = manager == null ||
                (defaultManagerDiscovery.hasObservedLocked(hubGen) &&
                    effectiveManager == defaultManagerDiscovery.observedManagerLocked(hubGen))
            // P2-5 / R18-P2-4: Revalidate computer ownership (both active-session and sessionless) before querying launcherModels!
            val activeSessionMachine = activeSession?.machineId?.takeIf(String::isNotBlank)
            val sessionMachineContradicted = !demoMode &&
                activeSessionMachine != null &&
                !isSessionMachineAllowedForManager(st, activeSessionMachine, effectiveManager, isDefaultMgr)
            if (!demoMode && (
                    sessionMachineContradicted ||
                        !isLoadedMachineStillOwnedLocked(st, effectiveManager, isDefaultMgr) ||
                        st.assistantModels.launcherList?.launchers?.any { it.name == cleanLauncher } != true
                    )
            ) {
                if (emitConflictOnMismatch) {
                    emitValidationErrorLocked(SpatialAssistantModelsErrorKind.Conflict)
                }
                return
            }
            val machineId = resolveOwnedMachineId(st, activeSession, effectiveManager, isDefaultMgr)
            val api = if (demoMode) null else resolveApiLocked(hubGen, effectiveManager)
            modelsLoadSeq++
            val seq = modelsLoadSeq
            modelsLoadJob?.cancel()
            val willLaunchLive = !demoMode && api != null && !machineId.isNullOrBlank()
            interruptedModelsLoads.remove(Triple(manager, effectiveManager, activeSession?.key))
            if (willLaunchLive) {
                inFlightModelsLoadManager = manager
                inFlightModelsLoadEffectiveManager = effectiveManager
                inFlightModelsLoadSessionKey = activeSession?.key
                inFlightModelsLoadLauncher = cleanLauncher
                inFlightModelsLoadRefresh = refresh
            } else {
                inFlightModelsLoadManager = null
                inFlightModelsLoadEffectiveManager = null
                inFlightModelsLoadSessionKey = null
                inFlightModelsLoadLauncher = null
                inFlightModelsLoadRefresh = false
            }
            state.update { cur ->
                val switched = cur.assistantModels.selectedLauncherName != cleanLauncher
                val existingRestriction = if (demoMode) null else restrictedLauncherModels[Triple(effectiveManager, machineId, cleanLauncher)]
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        selectedLauncherName = cleanLauncher,
                        selectedLauncherModels = if (switched || existingRestriction != null) null else cur.assistantModels.selectedLauncherModels,
                        selectedLauncherModelsError = existingRestriction,
                        // P3-5: Only enter loading state when a live request will actually be launched.
                        launcherModelsLoading = willLaunchLive,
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
                isMainSession = isMainAssistantSession(st, activeSession),
                machineId = machineId,
                hubFeatures = st.hubFeatures,
                api = api,
                startPinnedManagerEpoch = if (manager == null) st.assistantModels.loadedPinnedManagerEpoch else 0L,
                startModelsState = st.assistantModels,
            )
        }

        if (ctx.demoMode) {
            synchronized(hubStorageLock) {
                if (!isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq)) return
                state.update { cur ->
                    cur.copy(
                        assistantModels = cur.assistantModels.copy(
                            selectedLauncherName = cleanLauncher,
                            selectedLauncherModels = SpatialAssistantModelsModel.demoLauncherModels(cleanLauncher),
                            launcherModelsLoading = false,
                        ),
                    )
                }
            }
            return
        }

        val api = ctx.api ?: return
        val mid = ctx.machineId?.takeIf(String::isNotBlank) ?: return
        val job = ctx.scope.launch {
            // R20-P2-2: Revalidate fence, machine ownership, and active scope immediately BEFORE dispatching
            // launcherModels so a queued selectLauncher whose computer was reassigned sends zero network requests!
            val dispatchAllowed = synchronized(hubStorageLock) {
                if (!isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq)) return@synchronized false
                val cur = state.value
                val isDefNow = ctx.manager == null ||
                    (defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                        ctx.effectiveManager == defaultManagerDiscovery.observedManagerLocked(ctx.hubGen))
                val machineStillOwned = if (ctx.activeSession?.machineId?.isNotBlank() == true) {
                    isSessionMachineAllowedForManager(cur, mid, ctx.effectiveManager, isDefNow)
                } else {
                    isMachineOwnedByManager(cur, mid, ctx.effectiveManager, isDefNow)
                }
                val scopeStillMatches = matchesSessionAndActiveLocked(
                    cur,
                    ctx.manager,
                    ctx.effectiveManager,
                    ctx.activeSession?.key,
                    ctx.startPinnedManagerEpoch,
                )
                val launcherInCatalog = cur.assistantModels.launcherList?.launchers?.any { it.name == cleanLauncher } == true
                if (!machineStillOwned || !scopeStillMatches || !launcherInCatalog) {
                    inFlightModelsLoadManager = null
                    inFlightModelsLoadEffectiveManager = null
                    inFlightModelsLoadSessionKey = null
                    inFlightModelsLoadLauncher = null
                    inFlightModelsLoadRefresh = false
                    if (launcherInCatalog) {
                        interruptedModelsLoads[Triple(ctx.manager, ctx.effectiveManager, ctx.activeSession?.key)] = cleanLauncher to refresh
                    }
                    state.update { it.copy(assistantModels = it.assistantModels.copy(launcherModelsLoading = false)) }
                    false
                } else {
                    true
                }
            }
            if (!dispatchAllowed) return@launch
            val targetKey = Triple(ctx.effectiveManager, mid, cleanLauncher)
            val targetReqSeq = synchronized(hubStorageLock) { ++launcherModelsTargetSeq }
            try {
                val models = api.launcherModels(mid, cleanLauncher, refresh = refresh)
                // R29-P1-3: Production HttpAssistantManagement normalizes HTTP 404 on launcherModels() to null!
                // Treat an invoked null response identically to an explicit NotSupported restriction!
                if (models == null) {
                    synchronized(hubStorageLock) {
                        if (!isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq)) return@synchronized
                        inFlightModelsLoadManager = null
                        inFlightModelsLoadEffectiveManager = null
                        inFlightModelsLoadSessionKey = null
                        inFlightModelsLoadLauncher = null
                        inFlightModelsLoadRefresh = false
                        val supersededByNewer = (launcherModelsCommittedSeqByTarget[targetKey] ?: 0L) > targetReqSeq
                        val curBefore = state.value
                        val launcherStillInCatalog = curBefore.assistantModels.launcherList?.launchers?.any { it.name == cleanLauncher } == true
                        val selectedMatches = curBefore.assistantModels.loadedMachineId == mid &&
                            curBefore.assistantModels.selectedLauncherName == cleanLauncher
                        // R33-P2-4: Verify catalog membership & selected-launcher identity BEFORE recording restrictions
                        // or discarding retryable switches on null (HTTP 404) completion!
                        if (!supersededByNewer && launcherStillInCatalog && selectedMatches) {
                            launcherModelsCommittedSeqByTarget[targetKey] = targetReqSeq
                            restrictedLauncherModels[targetKey] = SpatialAssistantModelsErrorKind.NotSupported
                            interruptedModelsLoads.remove(Triple(ctx.manager, ctx.effectiveManager, ctx.activeSession?.key))
                            ctx.activeSession?.key?.let { key ->
                                val rKey = Triple(ctx.manager, ctx.effectiveManager, key)
                                if (retryablePendingSwitches[rKey]?.targetPick?.launcher == cleanLauncher) {
                                    retryablePendingSwitches.remove(rKey)
                                }
                            }
                        }
                        state.update { cur ->
                            val activeMatches = matchesSessionAndActiveLocked(
                                cur,
                                ctx.manager,
                                ctx.effectiveManager,
                                ctx.activeSession?.key,
                                ctx.startPinnedManagerEpoch,
                            )
                            val inCatalogNow = cur.assistantModels.launcherList?.launchers?.any { it.name == cleanLauncher } == true
                            val selectedNow = cur.assistantModels.loadedMachineId == mid &&
                                cur.assistantModels.selectedLauncherName == cleanLauncher
                            val cachedLauncherMatches = matchesCachedConcreteManagerLocked(
                                cur,
                                ctx.manager,
                                ctx.effectiveManager,
                                ctx.startPinnedManagerEpoch,
                            ) && selectedNow
                            val clearPending = !supersededByNewer &&
                                inCatalogNow &&
                                selectedNow &&
                                matchesCachedConcreteManagerLocked(
                                    cur,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    ctx.startPinnedManagerEpoch,
                                ) &&
                                cur.assistantModels.pendingSwitch?.targetPick?.launcher == cleanLauncher
                            if (supersededByNewer || !inCatalogNow || !selectedNow) {
                                return@update cur.copy(
                                    assistantModels = cur.assistantModels.copy(
                                        launcherModelsLoading = false,
                                        pendingSwitch = if (clearPending) null else cur.assistantModels.pendingSwitch,
                                    ),
                                )
                            }
                            val applyToDisplayed = activeMatches || cachedLauncherMatches
                            cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    launcherModelsLoading = false,
                                    selectedLauncherModels = if (applyToDisplayed) null else cur.assistantModels.selectedLauncherModels,
                                    selectedLauncherModelsError = if (applyToDisplayed) {
                                        SpatialAssistantModelsErrorKind.NotSupported
                                    } else {
                                        cur.assistantModels.selectedLauncherModelsError
                                    },
                                    pendingSwitch = if (clearPending) null else cur.assistantModels.pendingSwitch,
                                    feedbackKind = if (activeMatches) null else cur.assistantModels.feedbackKind,
                                    feedbackErrorKind = if (activeMatches) SpatialAssistantModelsErrorKind.NotSupported else cur.assistantModels.feedbackErrorKind,
                                    feedbackDetail = if (activeMatches) null else cur.assistantModels.feedbackDetail,
                                    feedbackNonce = if (activeMatches) cur.assistantModels.feedbackNonce + 1L else cur.assistantModels.feedbackNonce,
                                ),
                            )
                        }
                    }
                    return@launch
                }
                synchronized(hubStorageLock) {
                    if (!isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    inFlightModelsLoadManager = null
                    inFlightModelsLoadEffectiveManager = null
                    inFlightModelsLoadSessionKey = null
                    inFlightModelsLoadLauncher = null
                    inFlightModelsLoadRefresh = false
                    val supersededByNewer = (launcherModelsCommittedSeqByTarget[targetKey] ?: 0L) > targetReqSeq
                    if (supersededByNewer) {
                        state.update { cur ->
                            cur.copy(assistantModels = cur.assistantModels.copy(launcherModelsLoading = false))
                        }
                        return@synchronized
                    }
                    state.update { cur ->
                        val isDefNow = ctx.manager == null ||
                            (defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                                ctx.effectiveManager == defaultManagerDiscovery.observedManagerLocked(ctx.hubGen))
                        // R18-P2-4: Validate contradictory roster ownership on active-session computers too!
                        val machineStillOwned = if (ctx.activeSession?.machineId?.isNotBlank() == true) {
                            isSessionMachineAllowedForManager(cur, mid, ctx.effectiveManager, isDefNow)
                        } else {
                            isMachineOwnedByManager(cur, mid, ctx.effectiveManager, isDefNow)
                        }
                        val launcherStillInCatalog = cur.assistantModels.launcherList?.launchers?.any { it.name == cleanLauncher } == true
                        // R33-P2-4: Require strict non-null selected-launcher identity match on success completion!
                        val targetStillSelected = cur.assistantModels.loadedMachineId == mid &&
                            cur.assistantModels.selectedLauncherName == cleanLauncher
                        if (!machineStillOwned ||
                            !launcherStillInCatalog ||
                            !targetStillSelected ||
                            !matchesSessionAndActiveLocked(
                                cur,
                                ctx.manager,
                                ctx.effectiveManager,
                                ctx.activeSession?.key,
                                ctx.startPinnedManagerEpoch,
                            )
                        ) {
                            // P2-2 / P2-7 / R31-P2-8 / R32-P2-6: Only preserve interruptedModelsLoads when launcher is still in live catalog & targeted!
                            if (launcherStillInCatalog && targetStillSelected) {
                                interruptedModelsLoads[Triple(ctx.manager, ctx.effectiveManager, ctx.activeSession?.key)] = cleanLauncher to refresh
                            }
                            return@update cur.copy(assistantModels = cur.assistantModels.copy(launcherModelsLoading = false))
                        }
                        launcherModelsCommittedSeqByTarget[targetKey] = targetReqSeq
                        restrictedLauncherModels.remove(targetKey)
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                selectedLauncherName = cleanLauncher,
                                selectedLauncherModels = models,
                                selectedLauncherModelsError = null,
                                launcherModelsLoading = false,
                            ),
                        )
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (kind, detail) = SpatialAssistantModelsModel.classifyError(e)
                // R28-P1-3 / R29-P1-4: Definitive 403/Unsupported on api.launcherModels() MUST evict cached selectedLauncherModels
                // and mark the launcher's catalog restricted under causal target ordering so stale choices cannot be submitted!
                val isRestriction = kind == SpatialAssistantModelsErrorKind.Forbidden ||
                    kind == SpatialAssistantModelsErrorKind.NotSupported
                synchronized(hubStorageLock) {
                    if (!isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    inFlightModelsLoadManager = null
                    inFlightModelsLoadEffectiveManager = null
                    inFlightModelsLoadSessionKey = null
                    inFlightModelsLoadLauncher = null
                    inFlightModelsLoadRefresh = false
                    val supersededByNewer = (launcherModelsCommittedSeqByTarget[targetKey] ?: 0L) > targetReqSeq
                    val curErrBefore = state.value
                    val sameMachineErr = curErrBefore.assistantModels.loadedMachineId == mid
                    val errInCatalog = curErrBefore.assistantModels.launcherList?.launchers?.any { it.name == cleanLauncher } == true
                    val errSelectedMatches = sameMachineErr && curErrBefore.assistantModels.selectedLauncherName == cleanLauncher
                    // R33-P2-4: Do not record restrictions for a launcher removed from the same machine's catalog or moved away!
                    val allowRecordRestriction = isRestriction && !supersededByNewer &&
                        (!sameMachineErr || (errInCatalog && errSelectedMatches))
                    if (allowRecordRestriction) {
                        launcherModelsCommittedSeqByTarget[targetKey] = targetReqSeq
                        restrictedLauncherModels[targetKey] = kind
                        interruptedModelsLoads.remove(Triple(ctx.manager, ctx.effectiveManager, ctx.activeSession?.key))
                        ctx.activeSession?.key?.let { key ->
                            val rKey = Triple(ctx.manager, ctx.effectiveManager, key)
                            if (retryablePendingSwitches[rKey]?.targetPick?.launcher == cleanLauncher) {
                                retryablePendingSwitches.remove(rKey)
                            }
                        }
                    }
                    state.update { cur ->
                        val activeMatches = matchesSessionAndActiveLocked(
                            cur,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.activeSession?.key,
                            ctx.startPinnedManagerEpoch,
                        )
                        val cachedLauncherMatches = matchesCachedConcreteManagerLocked(
                            cur,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                        ) && cur.assistantModels.loadedMachineId == mid &&
                            cur.assistantModels.selectedLauncherName == cleanLauncher
                        val applyRestriction = isRestriction && !supersededByNewer
                        val clearRestrictedPending = applyRestriction &&
                            matchesCachedConcreteManagerLocked(
                                cur,
                                ctx.manager,
                                ctx.effectiveManager,
                                ctx.startPinnedManagerEpoch,
                            ) &&
                            cur.assistantModels.loadedMachineId == mid &&
                            cur.assistantModels.pendingSwitch?.targetPick?.launcher == cleanLauncher
                        val launcherStillInCatalog = cur.assistantModels.launcherList?.launchers?.any { it.name == cleanLauncher } == true
                        val selectedMatches = cur.assistantModels.loadedMachineId == mid &&
                            cur.assistantModels.selectedLauncherName == cleanLauncher
                        if (!activeMatches) {
                            if (!isRestriction && !supersededByNewer && launcherStillInCatalog && selectedMatches) {
                                // P2-2 / P2-7 / R31-P2-8: Preserve discarded non-restriction lookup ONLY if still in catalog & selected!
                                interruptedModelsLoads[Triple(ctx.manager, ctx.effectiveManager, ctx.activeSession?.key)] = cleanLauncher to refresh
                            }
                            return@update cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    launcherModelsLoading = false,
                                    selectedLauncherModels = if (applyRestriction && cachedLauncherMatches && launcherStillInCatalog) null else cur.assistantModels.selectedLauncherModels,
                                    selectedLauncherModelsError = if (applyRestriction && cachedLauncherMatches && launcherStillInCatalog) kind else cur.assistantModels.selectedLauncherModelsError,
                                    pendingSwitch = if (clearRestrictedPending) null else cur.assistantModels.pendingSwitch,
                                ),
                            )
                        }
                        if (!launcherStillInCatalog || !selectedMatches) {
                            return@update cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    launcherModelsLoading = false,
                                    pendingSwitch = if (clearRestrictedPending) null else cur.assistantModels.pendingSwitch,
                                ),
                            )
                        }
                        val liveRestriction = if (cachedLauncherMatches) restrictedLauncherModels[targetKey] else null
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                launcherModelsLoading = false,
                                selectedLauncherModels = if (applyRestriction || liveRestriction != null) null else cur.assistantModels.selectedLauncherModels,
                                selectedLauncherModelsError = when {
                                    applyRestriction -> kind
                                    liveRestriction != null -> liveRestriction
                                    else -> cur.assistantModels.selectedLauncherModelsError
                                },
                                pendingSwitch = if (clearRestrictedPending) null else cur.assistantModels.pendingSwitch,
                                feedbackKind = null,
                                feedbackErrorKind = kind,
                                feedbackDetail = detail,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq)) {
                modelsLoadJob = job
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (modelsLoadJob === job) {
                    modelsLoadJob = null
                    inFlightModelsLoadManager = null
                    inFlightModelsLoadEffectiveManager = null
                    inFlightModelsLoadSessionKey = null
                    inFlightModelsLoadLauncher = null
                    inFlightModelsLoadRefresh = false
                    if (isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq) && state.value.assistantModels.launcherModelsLoading) {
                        state.update { cur ->
                            cur.copy(assistantModels = cur.assistantModels.copy(launcherModelsLoading = false))
                        }
                    }
                }
            }
        }
    }

    fun applyModelPick(
        launcher: String,
        model: String?,
        effort: String?,
        expectedHubGen: Long? = null,
        expectedScope: SpatialModelsScopeToken? = null,
    ) {
        if (launcher.isEmpty() || !SpatialAssistantModelsModel.isValidProfileValue(launcher)) {
            emitValidationError(expectedHubGen, SpatialAssistantModelsErrorKind.InvalidLauncher)
            return
        }
        // R18-P2-10: Use shared ModelPanel.typedModelId contract (256-byte grammar) for conversation model IDs!
        if ((model != null && model.isNotEmpty() && !SpatialAssistantModelsModel.isValidModelId(model)) ||
            (effort != null && !SpatialAssistantModelsModel.isValidProfileValue(effort))
        ) {
            emitValidationError(expectedHubGen, SpatialAssistantModelsErrorKind.InvalidModel)
            return
        }
        val cleanLauncher = launcher
        val cleanModel = model?.takeIf(String::isNotEmpty)
        val cleanEffort = effort?.takeIf(String::isNotEmpty)

        launchMutation(
            expectedHubGen = expectedHubGen,
            sessionScoped = true,
            precondition = { st ->
                val session = st.activeAssistantSession
                val activeMgr = SpatialAssistantModelsModel.normalizeManager(session?.manager)
                val effMgr = activeMgr ?: st.assistantModels.loadedPinnedManager
                val isDemo = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
                val restrictedModelsErr = if (!isDemo) {
                    restrictedLauncherModels[Triple(effMgr, st.assistantModels.loadedMachineId, cleanLauncher)]
                } else {
                    null
                }
                when {
                    session == null -> SpatialAssistantModelsErrorKind.NoActiveConversation
                    !st.assistantModels.loaded ||
                        st.assistantModels.loadedManager != activeMgr ||
                        st.assistantModels.loadedSessionKey != session.key ||
                        st.assistantModels.loadedIsMainSession != isMainAssistantSession(st, session) ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantModelsErrorKind.Conflict
                    !isDemo && PersonaModelPanel.MODEL_PICK !in st.hubFeatures ->
                        SpatialAssistantModelsErrorKind.NotSupported
                    // R26-P1-3: Require a live launcher catalog containing cleanLauncher in live mode so
                    // requiresExplicitSwitch and supervisionPolicy can never be bypassed when launcherList is null!
                    !isDemo && st.assistantModels.launcherList?.launchers?.any { it.name == cleanLauncher } != true ->
                        SpatialAssistantModelsErrorKind.Conflict
                    // R28-P1-3: Block submissions targeting a launcher whose model catalog was definitively restricted!
                    restrictedModelsErr != null -> restrictedModelsErr
                    else -> null
                }
            },
            preDispatchCheckLocked = { cur, ctx ->
                // R25-P1-5 / R26-P1-3 / R28-P1-3: Abort if launcher catalog disappeared or models catalog was restricted!
                val restrictedErr = if (!ctx.demoMode) {
                    restrictedLauncherModels[Triple(ctx.effectiveManager, cur.assistantModels.loadedMachineId, cleanLauncher)]
                } else {
                    null
                }
                when {
                    !ctx.demoMode && cur.assistantModels.launcherList?.launchers?.any { it.name == cleanLauncher } != true ->
                        SpatialAssistantModelsErrorKind.Conflict
                    restrictedErr != null -> restrictedErr
                    else -> null
                }
            },
        ) { ctx ->
            // R26-P1-1: Keep originating session key IMMUTABLE! Never target cur.activeAssistantSession if user switched conversations.
            val targetSessionKey = ctx.activeSession?.key ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NoActiveConversation, null, sessionScoped = true)
                return@launchMutation
            }
            val dispatchSnapshot = synchronized(hubStorageLock) {
                if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized null
                val cur = state.value
                val isDefaultNow = ctx.manager == null || (
                    !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) &&
                        defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                        ctx.effectiveManager == defaultManagerDiscovery.observedManagerLocked(ctx.hubGen)
                    )
                val scopeMatches = matchesSessionAndActiveLocked(
                    cur,
                    ctx.manager,
                    ctx.effectiveManager,
                    targetSessionKey,
                    ctx.startPinnedManagerEpoch,
                )
                val contradicted = !ctx.demoMode && isActiveSessionMachineContradictedLocked(cur, ctx.effectiveManager, isDefaultNow)
                val liveSession = cur.sessions.firstOrNull {
                    it.key == targetSessionKey && SpatialAssistantModelsModel.normalizeManager(it.manager) == ctx.manager
                }
                val liveLauncher = cur.assistantModels.launcherList?.launchers?.firstOrNull { it.name == cleanLauncher }
                if (!scopeMatches || contradicted || liveSession == null || (!ctx.demoMode && liveLauncher == null)) {
                    val stillViewingSameScope = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager) == ctx.manager &&
                        cur.activeAssistantSession?.key == targetSessionKey
                    state.update { s ->
                        s.copy(
                            assistantModels = s.assistantModels.copy(
                                busy = false,
                                switchSubmitting = false,
                                feedbackKind = if (stillViewingSameScope) null else s.assistantModels.feedbackKind,
                                feedbackErrorKind = if (stillViewingSameScope) SpatialAssistantModelsErrorKind.Conflict else s.assistantModels.feedbackErrorKind,
                                feedbackDetail = if (stillViewingSameScope) null else s.assistantModels.feedbackDetail,
                                feedbackNonce = if (stillViewingSameScope) s.assistantModels.feedbackNonce + 1L else s.assistantModels.feedbackNonce,
                            ),
                        )
                    }
                    null
                } else {
                    Triple(liveSession, liveLauncher, cur.hubFeatures)
                }
            } ?: return@launchMutation
            val (session, targetLauncher, liveHubFeatures) = dispatchSnapshot
            val pick = ModelPick(
                launcher = cleanLauncher,
                model = cleanModel,
                effort = cleanEffort,
            )
            val needsSwitch = targetLauncher != null &&
                SpatialAssistantModelsModel.requiresExplicitSwitch(session, targetLauncher)

            if (needsSwitch) {
                // R37-P2-20: Apply per-manager SEGMENTS capability handling (hubFeatures reflects default manager only!).
                val segmentsGatedOut = !ctx.demoMode && synchronized(hubStorageLock) {
                    isSegmentsFeatureGatedOutLocked(ctx.hubGen, ctx.manager, ctx.effectiveManager, liveHubFeatures)
                }
                if (segmentsGatedOut) {
                    finishError(ctx, SpatialAssistantModelsErrorKind.SwitchUnsupported, null, sessionScoped = true)
                    return@launchMutation
                }
                val switchState = if (ctx.demoMode) {
                    ConversationSwitchState(
                        enabled = true,
                        epoch = 1L,
                        supervisionRequired = ctx.isMainSession,
                    )
                } else {
                    val api = ctx.api ?: run {
                        finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null, sessionScoped = true)
                        return@launchMutation
                    }
                    try {
                        api.conversationSwitchState(session.key)
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (e: Throwable) {
                        val (errKind, errDetail) = SpatialAssistantModelsModel.classifyError(e)
                        if (errKind == SpatialAssistantModelsErrorKind.NotSupported) {
                            finishError(ctx, SpatialAssistantModelsErrorKind.SwitchUnsupported, null, sessionScoped = true)
                            return@launchMutation
                        }
                        finishError(ctx, errKind, errDetail, sessionScoped = true)
                        return@launchMutation
                    }
                }
                if (switchState.supervisionRequired && !PersonaModelPanel.launcherSupervisionPolicy(targetLauncher)) {
                    finishError(ctx, SpatialAssistantModelsErrorKind.SupervisionNotAllowed, null, sessionScoped = true)
                    return@launchMutation
                }
                val request = PersonaModelPanel.buildSwitchRequest(
                    session = session,
                    pick = pick,
                    state = switchState,
                    operationId = idGenerator(),
                )
                if (request == null) {
                    finishError(ctx, SpatialAssistantModelsErrorKind.SwitchUnsupported, null, sessionScoped = true)
                    return@launchMutation
                }
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    val launcherDeniedSinceStart = !ctx.demoMode &&
                        (launcherRestrictedVersions[ctx.effectiveManager to ctx.startLoadedMachineId] ?: 0L) !=
                            ctx.startLauncherRestrictedVersion
                    state.update { cur ->
                        // P2-5 / P2-7 / R27-P1-1 / R30-P2-6: Fence pendingSwitch publication on loaded + active manager/session,
                        // captured main/secondary role, AND revalidated live launcher availability + supervision policy!
                        val scopeMatches = matchesSessionAndActiveLocked(
                            cur,
                            ctx.manager,
                            ctx.effectiveManager,
                            session.key,
                            ctx.startPinnedManagerEpoch,
                        ) && cur.assistantModels.loadedIsMainSession == ctx.isMainSession &&
                            isMainAssistantSession(cur, cur.activeAssistantSession) == ctx.isMainSession
                        if (!scopeMatches) {
                            return@update cur.copy(assistantModels = cur.assistantModels.copy(busy = false))
                        }
                        val liveLauncher = if (ctx.demoMode) {
                            targetLauncher
                        } else {
                            cur.assistantModels.launcherList?.launchers?.firstOrNull { it.name == targetLauncher.name }
                        }
                        val restrictedModelsErr = if (!ctx.demoMode) {
                            restrictedLauncherModels[Triple(ctx.effectiveManager, cur.assistantModels.loadedMachineId, targetLauncher.name)]
                        } else {
                            null
                        }
                        val permDrifted = SpatialAssistantModelsModel.normalizePermissionMode(cur.activeAssistantSession?.permissionMode) !=
                            SpatialAssistantModelsModel.normalizePermissionMode(request.permissionMode)
                        if (launcherDeniedSinceStart || liveLauncher == null || restrictedModelsErr != null || permDrifted) {
                            retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, session.key))
                            return@update cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    pendingSwitch = null,
                                    feedbackKind = null,
                                    feedbackErrorKind = restrictedModelsErr ?: SpatialAssistantModelsErrorKind.Conflict,
                                    feedbackDetail = null,
                                    feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                                ),
                            )
                        }
                        if (switchState.supervisionRequired && !PersonaModelPanel.launcherSupervisionPolicy(liveLauncher)) {
                            retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, session.key))
                            return@update cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    pendingSwitch = null,
                                    feedbackKind = null,
                                    feedbackErrorKind = SpatialAssistantModelsErrorKind.SupervisionNotAllowed,
                                    feedbackDetail = null,
                                    feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                                ),
                            )
                        }
                        retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, session.key))
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                pendingSwitch = SpatialPendingSwitch(
                                    sessionKey = session.key,
                                    manager = ctx.manager,
                                    effectiveManager = ctx.effectiveManager,
                                    isMainSession = ctx.isMainSession,
                                    targetPick = pick,
                                    targetLauncherTitle = liveLauncher.title,
                                    switchState = switchState,
                                    request = request,
                                    sourcePermissionMode = SpatialAssistantModelsModel.normalizePermissionMode(session.permissionMode),
                                ),
                                feedbackKind = null,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                            ),
                        )
                    }
                }
                return@launchMutation
            }

            if (ctx.demoMode) {
                applySessionModelPickAndFinish(
                    ctx = ctx,
                    sessionKey = session.key,
                    updatedPick = pick.copy(pinned = session.modelPick?.pinned == true),
                    notice = SpatialAssistantModelsNoticeKind.ModelPickSaved,
                )
                return@launchMutation
            }

            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null, sessionScoped = true)
                return@launchMutation
            }
            try {
                // R37-P2-18: Validate ordinary model-pick acknowledgements strictly (`ok=true` + nonblank `model_pick.launcher`)
                // instead of falling back to the requested pick or retiring pending clears on malformed 2xx payloads!
                val kept = putModelPick(
                    hubGen = ctx.hubGen,
                    manager = ctx.effectiveManager,
                    session = session.key,
                    pick = pick,
                    fallbackApi = api,
                )
                applySessionModelPickAndFinish(
                    ctx = ctx,
                    sessionKey = session.key,
                    updatedPick = kept,
                    notice = SpatialAssistantModelsNoticeKind.ModelPickSaved,
                )
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                if (e is HubFailure && e.kind == HubError.Protocol) {
                    handleUncertainPickMutationProtocolError(ctx, session.key, e)
                    return@launchMutation
                }
                if (SpatialAssistantModelsModel.isExplicitSwitchError(e)) {
                    // R26-P1-1 / R26-P1-3 / R37-P2-20: Revalidate immutable targetSessionKey ownership, per-manager
                    // SEGMENTS support, and live target launcher BEFORE querying conversationSwitchState!
                    val fallbackCheck = synchronized(hubStorageLock) {
                        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized null
                        val cur = state.value
                        val isDefaultNow = ctx.manager == null || (
                            !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) &&
                                defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                                ctx.effectiveManager == defaultManagerDiscovery.observedManagerLocked(ctx.hubGen)
                            )
                        val scopeStillMatches = matchesSessionAndActiveLocked(
                            cur,
                            ctx.manager,
                            ctx.effectiveManager,
                            targetSessionKey,
                            ctx.startPinnedManagerEpoch,
                        )
                        val contradicted = isActiveSessionMachineContradictedLocked(cur, ctx.effectiveManager, isDefaultNow)
                        val liveTargetSession = cur.sessions.firstOrNull {
                            it.key == targetSessionKey && SpatialAssistantModelsModel.normalizeManager(it.manager) == ctx.manager
                        }
                        val liveTargetLauncher = cur.assistantModels.launcherList?.launchers?.firstOrNull { it.name == cleanLauncher }
                        val hasSegments = !isSegmentsFeatureGatedOutLocked(ctx.hubGen, ctx.manager, ctx.effectiveManager, cur.hubFeatures)
                        when {
                            !scopeStillMatches || contradicted || liveTargetSession == null -> {
                                state.update { s ->
                                    s.copy(assistantModels = s.assistantModels.copy(busy = false, switchSubmitting = false))
                                }
                                null
                            }
                            !hasSegments -> {
                                state.update { s ->
                                    s.copy(
                                        assistantModels = s.assistantModels.copy(
                                            busy = false,
                                            switchSubmitting = false,
                                            feedbackKind = null,
                                            feedbackErrorKind = SpatialAssistantModelsErrorKind.SwitchUnsupported,
                                            feedbackDetail = null,
                                            feedbackNonce = s.assistantModels.feedbackNonce + 1L,
                                        ),
                                    )
                                }
                                null
                            }
                            liveTargetLauncher == null -> {
                                state.update { s ->
                                    s.copy(
                                        assistantModels = s.assistantModels.copy(
                                            busy = false,
                                            switchSubmitting = false,
                                            feedbackKind = null,
                                            feedbackErrorKind = SpatialAssistantModelsErrorKind.Conflict,
                                            feedbackDetail = null,
                                            feedbackNonce = s.assistantModels.feedbackNonce + 1L,
                                        ),
                                    )
                                }
                                null
                            }
                            else -> liveTargetSession to liveTargetLauncher
                        }
                    } ?: return@launchMutation
                    val (catchSession, catchTargetLauncher) = fallbackCheck
                    val switchState = runCatching { api.conversationSwitchState(targetSessionKey) }
                        .onFailure { if (it is CancellationException) throw it }
                        .getOrNull()
                    if (switchState != null) {
                        if (switchState.supervisionRequired &&
                            !PersonaModelPanel.launcherSupervisionPolicy(catchTargetLauncher)
                        ) {
                            finishError(ctx, SpatialAssistantModelsErrorKind.SupervisionNotAllowed, null, sessionScoped = true)
                            return@launchMutation
                        }
                        val req = PersonaModelPanel.buildSwitchRequest(
                            session = catchSession,
                            pick = pick,
                            state = switchState,
                            operationId = idGenerator(),
                        )
                        if (req != null) {
                            synchronized(hubStorageLock) {
                                if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                                val launcherDeniedSinceStart =
                                    (launcherRestrictedVersions[ctx.effectiveManager to ctx.startLoadedMachineId] ?: 0L) !=
                                        ctx.startLauncherRestrictedVersion
                                state.update { cur ->
                                    val scopeMatches = matchesSessionAndActiveLocked(
                                        cur,
                                        ctx.manager,
                                        ctx.effectiveManager,
                                        targetSessionKey,
                                        ctx.startPinnedManagerEpoch,
                                    ) && cur.assistantModels.loadedIsMainSession == ctx.isMainSession &&
                                        isMainAssistantSession(cur, cur.activeAssistantSession) == ctx.isMainSession
                                    if (!scopeMatches) {
                                        return@update cur.copy(assistantModels = cur.assistantModels.copy(busy = false))
                                    }
                                    val stillLauncher = cur.assistantModels.launcherList?.launchers?.firstOrNull { it.name == cleanLauncher }
                                    val restrictedModelsErr = restrictedLauncherModels[Triple(ctx.effectiveManager, cur.assistantModels.loadedMachineId, cleanLauncher)]
                                    val permDrifted = SpatialAssistantModelsModel.normalizePermissionMode(cur.activeAssistantSession?.permissionMode) !=
                                        SpatialAssistantModelsModel.normalizePermissionMode(req.permissionMode)
                                    if (launcherDeniedSinceStart || stillLauncher == null || restrictedModelsErr != null || permDrifted) {
                                        retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, targetSessionKey))
                                        return@update cur.copy(
                                            assistantModels = cur.assistantModels.copy(
                                                busy = false,
                                                pendingSwitch = null,
                                                feedbackKind = null,
                                                feedbackErrorKind = restrictedModelsErr ?: SpatialAssistantModelsErrorKind.Conflict,
                                                feedbackDetail = null,
                                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                                            ),
                                        )
                                    }
                                    if (switchState.supervisionRequired && !PersonaModelPanel.launcherSupervisionPolicy(stillLauncher)) {
                                        retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, targetSessionKey))
                                        return@update cur.copy(
                                            assistantModels = cur.assistantModels.copy(
                                                busy = false,
                                                pendingSwitch = null,
                                                feedbackKind = null,
                                                feedbackErrorKind = SpatialAssistantModelsErrorKind.SupervisionNotAllowed,
                                                feedbackDetail = null,
                                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                                            ),
                                        )
                                    }
                                    // P2-2 / P2-5: Clear prior retryable switch ONLY once the replacement can commit!
                                    retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, targetSessionKey))
                                    cur.copy(
                                        assistantModels = cur.assistantModels.copy(
                                            busy = false,
                                            pendingSwitch = SpatialPendingSwitch(
                                                sessionKey = targetSessionKey,
                                                manager = ctx.manager,
                                                effectiveManager = ctx.effectiveManager,
                                                isMainSession = ctx.isMainSession,
                                                targetPick = pick,
                                                targetLauncherTitle = stillLauncher.title,
                                                switchState = switchState,
                                                request = req,
                                                sourcePermissionMode = SpatialAssistantModelsModel.normalizePermissionMode(catchSession.permissionMode),
                                            ),
                                            feedbackKind = null,
                                            feedbackErrorKind = null,
                                            feedbackDetail = null,
                                        ),
                                    )
                                }
                            }
                            return@launchMutation
                        }
                    }
                }
                throw e
            }
        }
    }

    fun confirmPendingSwitch(
        expectedHubGen: Long? = null,
        expectedOperationId: String? = null,
        expectedScope: SpatialModelsScopeToken? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            sessionScoped = true,
            precondition = { st ->
                val pending = st.assistantModels.pendingSwitch
                val activeSession = st.activeAssistantSession
                val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
                val isDemo = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
                val liveTargetLauncher = pending?.let { p ->
                    st.assistantModels.launcherList?.launchers?.firstOrNull { it.name == p.targetPick.launcher }
                }
                val restrictedModelsErr = if (!isDemo && pending != null) {
                    restrictedLauncherModels[Triple(pending.effectiveManager, st.assistantModels.loadedMachineId, pending.targetPick.launcher)]
                } else {
                    null
                }
                when {
                    pending == null -> SpatialAssistantModelsErrorKind.Failed
                    // P1-3 / P2-5 / R25-P1-5: Require matching operationId, SessionKey, loaded + active manager & scope token,
                    // live SEGMENTS support, and live target launcher supervision policy!
                    !pendingSwitchPermissionModeMatches(pending, activeSession) -> {
                        retryablePendingSwitches.remove(Triple(pending.manager, pending.effectiveManager, pending.sessionKey))
                        state.update { cur ->
                            if (cur.assistantModels.pendingSwitch == pending) {
                                cur.copy(assistantModels = cur.assistantModels.copy(pendingSwitch = null))
                            } else {
                                cur
                            }
                        }
                        SpatialAssistantModelsErrorKind.Conflict
                    }
                    (expectedOperationId != null && pending.request.operationId != expectedOperationId) ||
                        !st.assistantModels.loaded ||
                        st.assistantModels.loadedManager != activeMgr ||
                        st.assistantModels.loadedSessionKey != activeSession?.key ||
                        st.assistantModels.loadedIsMainSession != isMainAssistantSession(st, activeSession) ||
                        pending.isMainSession != isMainAssistantSession(st, activeSession) ||
                        !matchesExpectedScopeLocked(st, expectedScope) ||
                        activeSession?.key != pending.sessionKey ||
                        activeMgr != pending.manager ||
                        st.assistantModels.loadedManager != pending.manager ||
                        st.assistantModels.loadedPinnedManager != pending.effectiveManager ->
                        SpatialAssistantModelsErrorKind.Conflict
                    !isDemo && (!pending.switchState.enabled || isSegmentsFeatureGatedOutLocked(currentGenLocked(), pending.manager, pending.effectiveManager, st.hubFeatures)) ->
                        SpatialAssistantModelsErrorKind.SwitchUnsupported
                    // R26-P1-3: Require liveTargetLauncher to exist in live mode even when launcherList is null!
                    !isDemo && liveTargetLauncher == null ->
                        SpatialAssistantModelsErrorKind.Conflict
                    restrictedModelsErr != null -> restrictedModelsErr
                    pending.switchState.supervisionRequired &&
                        liveTargetLauncher != null &&
                        !PersonaModelPanel.launcherSupervisionPolicy(liveTargetLauncher) ->
                        SpatialAssistantModelsErrorKind.SupervisionNotAllowed
                    else -> null
                }
            },
            preDispatchCheckLocked = { cur, ctx ->
                val pending = cur.assistantModels.pendingSwitch
                val restrictedErr = if (!ctx.demoMode && pending != null) {
                    restrictedLauncherModels[Triple(ctx.effectiveManager, cur.assistantModels.loadedMachineId, pending.targetPick.launcher)]
                } else {
                    null
                }
                when {
                    pending != null && (
                        pending.isMainSession != isMainAssistantSession(cur, cur.activeAssistantSession) ||
                            !pendingSwitchPermissionModeMatches(pending, cur.activeAssistantSession)
                        ) ->
                        SpatialAssistantModelsErrorKind.Conflict
                    else -> restrictedErr
                }
            },
            markSwitchSubmitting = true,
        ) { ctx ->
            val pending = (ctx.startModelsState ?: state.value.assistantModels).pendingSwitch ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.Failed, null, sessionScoped = true)
                return@launchMutation
            }
            if (ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, pending.sessionKey))
                    supersedePendingClearsForSessionLocked(ctx.effectiveManager, pending.sessionKey)
                    state.update { cur ->
                        val sessionOwnerMatches = matchesSessionOwnerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                        val updatedSessions = if (sessionOwnerMatches) {
                            cur.sessions.map { s ->
                                if (s.key == pending.sessionKey &&
                                    SpatialAssistantModelsModel.normalizeManager(s.manager) == ctx.manager
                                ) {
                                    s.copy(
                                        launcher = pending.targetPick.launcher,
                                        model = pending.targetPick.model ?: s.model,
                                        effort = pending.targetPick.effort ?: s.effort,
                                        modelPick = pending.targetPick,
                                    )
                                } else {
                                    s
                                }
                            }
                        } else {
                            cur.sessions
                        }
                        if (!matchesSessionAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, pending.sessionKey, ctx.startPinnedManagerEpoch)) {
                            return@update cur.copy(
                                sessions = updatedSessions,
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    switchSubmitting = false,
                                    pendingSwitch = cur.assistantModels.pendingSwitch?.takeUnless {
                                        it.request.operationId == pending.request.operationId
                                    },
                                ),
                            )
                        }
                        cur.copy(
                            sessions = updatedSessions,
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                switchSubmitting = false,
                                clearReconcilePending = false,
                                pendingSwitch = null,
                                selectedLauncherName = pending.targetPick.launcher,
                                selectedLauncherModels = SpatialAssistantModelsModel.demoLauncherModels(
                                    pending.targetPick.launcher,
                                ),
                                feedbackKind = SpatialAssistantModelsNoticeKind.SwitchSubmitted,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
                return@launchMutation
            }

            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null, sessionScoped = true)
                return@launchMutation
            }
            var enqueueAbortError: SpatialAssistantModelsErrorKind? = null
            try {
                // R35-P2-15 / R36-P1-3: Revalidate immutable operation, active session, permission mode, launcher
                // eligibility, supervision policy, and ownership inside the EXACT critical section as HTTP enqueue!
                val beforeSwitchEnqueueLocked: () -> Boolean = {
                    val cur = state.value
                    val curPending = cur.assistantModels.pendingSwitch
                    val activeSession = cur.activeAssistantSession
                    val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
                    val isDefaultNow = ctx.manager == null || (
                        !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) &&
                            defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                            ctx.effectiveManager == defaultManagerDiscovery.observedManagerLocked(ctx.hubGen)
                        )
                    val contradicted = isActiveSessionMachineContradictedLocked(cur, ctx.effectiveManager, isDefaultNow)
                    val liveTargetLauncher = cur.assistantModels.launcherList?.launchers?.firstOrNull {
                        it.name == pending.targetPick.launcher
                    }
                    val restrictedErr = restrictedLauncherModels[
                        Triple(ctx.effectiveManager, cur.assistantModels.loadedMachineId, pending.targetPick.launcher),
                    ]
                    val modeMatches = pendingSwitchPermissionModeMatches(pending, activeSession)
                    val err: SpatialAssistantModelsErrorKind? = when {
                        !isCurrentMutationLocked(ctx.hubGen, ctx.seq) -> SpatialAssistantModelsErrorKind.Conflict
                        !modeMatches -> {
                            retryablePendingSwitches.remove(Triple(pending.manager, pending.effectiveManager, pending.sessionKey))
                            state.update { s ->
                                if (s.assistantModels.pendingSwitch?.request?.operationId == pending.request.operationId) {
                                    s.copy(assistantModels = s.assistantModels.copy(pendingSwitch = null))
                                } else {
                                    s
                                }
                            }
                            SpatialAssistantModelsErrorKind.Conflict
                        }
                        curPending == null ||
                            curPending.request.operationId != pending.request.operationId ||
                            curPending.sessionKey != pending.sessionKey ||
                            contradicted ||
                            !matchesSessionAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, pending.sessionKey, ctx.startPinnedManagerEpoch) ||
                            activeMgr != pending.manager ||
                            pending.isMainSession != isMainAssistantSession(cur, activeSession) ->
                            SpatialAssistantModelsErrorKind.Conflict
                        !pending.switchState.enabled || isSegmentsFeatureGatedOutLocked(ctx.hubGen, ctx.manager, ctx.effectiveManager, cur.hubFeatures) ->
                            SpatialAssistantModelsErrorKind.SwitchUnsupported
                        liveTargetLauncher == null ->
                            SpatialAssistantModelsErrorKind.Conflict
                        restrictedErr != null -> restrictedErr
                        pending.switchState.supervisionRequired &&
                            !PersonaModelPanel.launcherSupervisionPolicy(liveTargetLauncher) ->
                            SpatialAssistantModelsErrorKind.SupervisionNotAllowed
                        else -> null
                    }
                    if (err != null) {
                        enqueueAbortError = err
                        false
                    } else {
                        true
                    }
                }
                val phase = postConversationSwitch(
                    hubGen = ctx.hubGen,
                    manager = ctx.effectiveManager,
                    session = pending.sessionKey,
                    request = pending.request,
                    fallbackApi = api,
                    beforeEnqueueLocked = beforeSwitchEnqueueLocked,
                )
                if (phase != null && !isAcceptedSwitchSubmitPhase(phase)) {
                    // R37-P2-19: Only terminal rejection/cancel/failure receipts discard pendingSwitch; unrecognized
                    // phases are uncertain and retain pendingSwitch for safe idempotent retry with same operation_id!
                    if (phase !in setOf("rejected", "canceled", "cancelled", "failed")) {
                        throw SpatialUncertainSwitchReceiptException("unrecognized conversation switch phase: $phase")
                    }
                    synchronized(hubStorageLock) {
                        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                        retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, pending.sessionKey))
                        val errKind = if (phase == "rejected" || phase == "canceled" || phase == "cancelled") {
                            SpatialAssistantModelsErrorKind.Conflict
                        } else {
                            SpatialAssistantModelsErrorKind.Failed
                        }
                        state.update { cur ->
                            if (!matchesSessionAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, pending.sessionKey, ctx.startPinnedManagerEpoch)) {
                                return@update cur.copy(
                                    assistantModels = cur.assistantModels.copy(
                                        busy = false,
                                        switchSubmitting = false,
                                        pendingSwitch = cur.assistantModels.pendingSwitch?.takeUnless {
                                            it.request.operationId == pending.request.operationId
                                        },
                                    ),
                                )
                            }
                            cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    switchSubmitting = false,
                                    pendingSwitch = null,
                                    feedbackKind = null,
                                    feedbackErrorKind = errKind,
                                    feedbackDetail = null,
                                    feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                                ),
                            )
                        }
                    }
                    return@launchMutation
                }
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, pending.sessionKey))
                    supersedePendingClearsForSessionLocked(ctx.effectiveManager, pending.sessionKey)
                    state.update { cur ->
                        // P2-7: Fence switch submission success notice on loaded + active manager & session!
                        if (!matchesSessionAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, pending.sessionKey, ctx.startPinnedManagerEpoch)) {
                            return@update cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    switchSubmitting = false,
                                    pendingSwitch = cur.assistantModels.pendingSwitch?.takeUnless {
                                        it.request.operationId == pending.request.operationId
                                    },
                                ),
                            )
                        }
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                switchSubmitting = false,
                                clearReconcilePending = false,
                                pendingSwitch = null,
                                feedbackKind = SpatialAssistantModelsNoticeKind.SwitchSubmitted,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: SpatialDispatchAbortedException) {
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    val errKind = enqueueAbortError ?: SpatialAssistantModelsErrorKind.Conflict
                    state.update { cur ->
                        val activeMatches = matchesSessionAndActiveLocked(
                            cur,
                            ctx.manager,
                            ctx.effectiveManager,
                            pending.sessionKey,
                            ctx.startPinnedManagerEpoch,
                        )
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                switchSubmitting = false,
                                feedbackKind = if (activeMatches) null else cur.assistantModels.feedbackKind,
                                feedbackErrorKind = if (activeMatches) errKind else cur.assistantModels.feedbackErrorKind,
                                feedbackDetail = if (activeMatches) null else cur.assistantModels.feedbackDetail,
                                feedbackNonce = if (activeMatches) cur.assistantModels.feedbackNonce + 1L else cur.assistantModels.feedbackNonce,
                            ),
                        )
                    }
                }
                return@launchMutation
            } catch (e: Throwable) {
                // Retryable / uncertain failure preserves `pendingSwitch` with identical operationId & expectedEpoch!
                val keepPending = SpatialAssistantModelsModel.isRetryableSwitchError(e)
                val (kind, detail) = SpatialAssistantModelsModel.classifyError(e)
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    val retryKey = Triple(ctx.manager, ctx.effectiveManager, pending.sessionKey)
                    val curSnap = state.value
                    val launcherDeniedSinceStart = !ctx.demoMode &&
                        (launcherRestrictedVersions[ctx.effectiveManager to ctx.startLoadedMachineId] ?: 0L) !=
                            ctx.startLauncherRestrictedVersion
                    val sameCachedMachine = curSnap.assistantModels.loaded &&
                        curSnap.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                        curSnap.assistantModels.loadedMachineId == ctx.startLoadedMachineId
                    val liveLauncher = curSnap.assistantModels.launcherList?.launchers?.firstOrNull {
                        it.name == pending.targetPick.launcher
                    }
                    val modelsRestrictedAtStartMachine = !ctx.demoMode &&
                        restrictedLauncherModels[Triple(ctx.effectiveManager, ctx.startLoadedMachineId, pending.targetPick.launcher)] != null
                    val roleStillMatchesSnap = curSnap.activeAssistantSession?.key != pending.sessionKey || (
                        pending.isMainSession == isMainAssistantSession(curSnap, curSnap.activeAssistantSession) &&
                            pendingSwitchPermissionModeMatches(pending, curSnap.activeAssistantSession)
                        )
                    val liveLauncherPermitted = roleStillMatchesSnap && (
                        ctx.demoMode || (
                            !launcherDeniedSinceStart &&
                                !modelsRestrictedAtStartMachine && (
                                !sameCachedMachine || (
                                    liveLauncher != null &&
                                        (!pending.switchState.supervisionRequired || PersonaModelPanel.launcherSupervisionPolicy(liveLauncher))
                                    )
                                )
                            )
                        )
                    val effectiveKeepPending = keepPending && liveLauncherPermitted
                    if (effectiveKeepPending) {
                        retryablePendingSwitches[retryKey] = pending
                    } else {
                        retryablePendingSwitches.remove(retryKey)
                    }
                    state.update { cur ->
                        if (!matchesSessionAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, pending.sessionKey, ctx.startPinnedManagerEpoch)) {
                            return@update cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    switchSubmitting = false,
                                    pendingSwitch = if (effectiveKeepPending) {
                                        cur.assistantModels.pendingSwitch
                                    } else {
                                        cur.assistantModels.pendingSwitch?.takeUnless {
                                            it.request.operationId == pending.request.operationId
                                        }
                                    },
                                ),
                            )
                        }
                        val liveNow = cur.assistantModels.launcherList?.launchers?.firstOrNull {
                            it.name == pending.targetPick.launcher
                        }
                        val modelsRestrictedNow = !ctx.demoMode &&
                            restrictedLauncherModels[Triple(ctx.effectiveManager, cur.assistantModels.loadedMachineId, pending.targetPick.launcher)] != null
                        val roleMatchesNow = pending.isMainSession == isMainAssistantSession(cur, cur.activeAssistantSession)
                        val restoreAllowed = effectiveKeepPending && roleMatchesNow && (
                            ctx.demoMode || (
                                !modelsRestrictedNow &&
                                    liveNow != null &&
                                    (!pending.switchState.supervisionRequired || PersonaModelPanel.launcherSupervisionPolicy(liveNow))
                                )
                            )
                        if (!restoreAllowed) {
                            retryablePendingSwitches.remove(retryKey)
                        }
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                switchSubmitting = false,
                                // P2-2 / R27-P1-1: Restore `pending` on retryable timeout ONLY when live launcher is still permitted!
                                pendingSwitch = if (restoreAllowed) {
                                    cur.assistantModels.pendingSwitch?.takeIf {
                                        it.request.operationId == pending.request.operationId
                                    } ?: pending
                                } else {
                                    null
                                },
                                feedbackKind = null,
                                feedbackErrorKind = kind,
                                feedbackDetail = detail,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
            }
        }
    }

    fun toggleModelPickPinned(
        pinned: Boolean,
        expectedHubGen: Long? = null,
        expectedScope: SpatialModelsScopeToken? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            sessionScoped = true,
            precondition = { st ->
                val session = st.activeAssistantSession
                val activeMgr = SpatialAssistantModelsModel.normalizeManager(session?.manager)
                when {
                    session == null -> SpatialAssistantModelsErrorKind.NoActiveConversation
                    !st.assistantModels.loaded ||
                        st.assistantModels.loadedManager != activeMgr ||
                        st.assistantModels.loadedSessionKey != session.key ||
                        st.assistantModels.loadedIsMainSession != isMainAssistantSession(st, session) ||
                        !matchesExpectedScopeLocked(st, expectedScope) ||
                        (expectedScope?.verifyModelPick == true && session.modelPick != expectedScope.expectedModelPick) ->
                        SpatialAssistantModelsErrorKind.Conflict
                    session.modelPick?.launcher.isNullOrBlank() -> SpatialAssistantModelsErrorKind.Refused
                    st.workspaceMode != WorkspaceMode.Demo &&
                        activeDemoHubLocked() == null &&
                        PersonaModelPanel.PICK_PIN !in st.hubFeatures ->
                        SpatialAssistantModelsErrorKind.NotSupported
                    else -> null
                }
            },
            preDispatchCheckLocked = { cur, ctx ->
                // R25-P1-5: Never pin a replacement pick that arrived while this pin request was queued!
                val key = ctx.activeSession?.key
                val seqChanged = key != null && sessionModelPickEventSeqLocked(key) != ctx.startSessionModelPickSeq
                val pickChanged = cur.activeAssistantSession?.modelPick != ctx.startSessionModelPick
                if (seqChanged || pickChanged) SpatialAssistantModelsErrorKind.Conflict else null
            },
        ) { ctx ->
            val session = ctx.activeSession ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NoActiveConversation, null, sessionScoped = true)
                return@launchMutation
            }
            val notice = if (pinned) {
                SpatialAssistantModelsNoticeKind.ModelPickPinned
            } else {
                SpatialAssistantModelsNoticeKind.ModelPickUnpinned
            }
            if (ctx.demoMode) {
                val updated = session.modelPick?.copy(pinned = pinned) ?: run {
                    finishError(ctx, SpatialAssistantModelsErrorKind.Refused, null, sessionScoped = true)
                    return@launchMutation
                }
                applySessionModelPickAndFinish(ctx, session.key, updated, notice)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null, sessionScoped = true)
                return@launchMutation
            }
            // R37-P2-18 / R43-P1-3: Validate pin acknowledgements strictly AND apply final pick, owner, session, and
            // mutation validation atomically under hubStorageLock right before HTTP enqueue!
            var enqueueAbortError: SpatialAssistantModelsErrorKind? = null
            val beforeEnqueueLocked: () -> Boolean = {
                val cur = state.value
                val activeSess = cur.activeAssistantSession
                val isDefaultNow = ctx.manager == null || (
                    !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) &&
                        defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                        ctx.effectiveManager == defaultManagerDiscovery.observedManagerLocked(ctx.hubGen)
                    )
                val contradicted = isActiveSessionMachineContradictedLocked(cur, ctx.effectiveManager, isDefaultNow)
                val scopeStillMatches = matchesSessionAndActiveLocked(
                    cur,
                    ctx.manager,
                    ctx.effectiveManager,
                    session.key,
                    ctx.startPinnedManagerEpoch,
                )
                val seqChanged = sessionModelPickEventSeqLocked(session.key) != ctx.startSessionModelPickSeq
                val pickChanged = activeSess?.modelPick != ctx.startSessionModelPick
                val abortErr = when {
                    !isCurrentMutationLocked(ctx.hubGen, ctx.seq) -> SpatialAssistantModelsErrorKind.Conflict
                    contradicted || !scopeStillMatches || seqChanged || pickChanged -> SpatialAssistantModelsErrorKind.Conflict
                    PersonaModelPanel.PICK_PIN !in cur.hubFeatures -> SpatialAssistantModelsErrorKind.NotSupported
                    activeSess?.modelPick?.launcher.isNullOrBlank() -> SpatialAssistantModelsErrorKind.Refused
                    else -> null
                }
                if (abortErr != null) {
                    enqueueAbortError = abortErr
                    false
                } else {
                    true
                }
            }
            val kept = try {
                putModelPickPinned(
                    hubGen = ctx.hubGen,
                    manager = ctx.effectiveManager,
                    session = session.key,
                    pinned = pinned,
                    fallbackApi = api,
                    beforeEnqueueLocked = beforeEnqueueLocked,
                )
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: SpatialDispatchAbortedException) {
                finishError(ctx, enqueueAbortError ?: SpatialAssistantModelsErrorKind.Conflict, null, sessionScoped = true)
                return@launchMutation
            } catch (e: HubFailure) {
                if (e.kind == HubError.Protocol) {
                    handleUncertainPickMutationProtocolError(ctx, session.key, e)
                    return@launchMutation
                }
                throw e
            }
            applySessionModelPickAndFinish(ctx, session.key, kept, notice)
        }
    }

    fun clearModelPick(
        expectedHubGen: Long? = null,
        expectedScope: SpatialModelsScopeToken? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            sessionScoped = true,
            precondition = { st ->
                val session = st.activeAssistantSession
                val activeMgr = SpatialAssistantModelsModel.normalizeManager(session?.manager)
                when {
                    session == null -> SpatialAssistantModelsErrorKind.NoActiveConversation
                    !st.assistantModels.loaded ||
                        st.assistantModels.loadedManager != activeMgr ||
                        st.assistantModels.loadedSessionKey != session.key ||
                        st.assistantModels.loadedIsMainSession != isMainAssistantSession(st, session) ||
                        !matchesExpectedScopeLocked(st, expectedScope) ||
                        (expectedScope?.verifyModelPick == true && session.modelPick != expectedScope.expectedModelPick) ->
                        SpatialAssistantModelsErrorKind.Conflict
                    st.workspaceMode != WorkspaceMode.Demo &&
                        activeDemoHubLocked() == null &&
                        PersonaModelPanel.MODEL_PICK !in st.hubFeatures ->
                        SpatialAssistantModelsErrorKind.NotSupported
                    else -> null
                }
            },
            preDispatchCheckLocked = { cur, ctx ->
                // R25-P1-5: Never clear a replacement pick received from another device while this clear was queued!
                val key = ctx.activeSession?.key
                val seqChanged = key != null && sessionModelPickEventSeqLocked(key) != ctx.startSessionModelPickSeq
                val pickChanged = cur.activeAssistantSession?.modelPick != ctx.startSessionModelPick
                if (seqChanged || pickChanged) SpatialAssistantModelsErrorKind.Conflict else null
            },
        ) { ctx ->
            val session = ctx.activeSession ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NoActiveConversation, null, sessionScoped = true)
                return@launchMutation
            }
            if (ctx.demoMode) {
                applySessionModelPickAndFinish(ctx, session.key, null, SpatialAssistantModelsNoticeKind.ModelPickCleared)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null, sessionScoped = true)
                return@launchMutation
            }
            // R43-P1-3: Revalidate live pick, owner, session, and mutation atomically under hubStorageLock right
            // before HTTP DELETE enqueue so a WebSocket row replacing A with B aborts cleanly with ZERO wire mutation!
            var enqueueAbortError: SpatialAssistantModelsErrorKind? = null
            val beforeEnqueueLocked: () -> Boolean = {
                val cur = state.value
                val activeSess = cur.activeAssistantSession
                val isDefaultNow = ctx.manager == null || (
                    !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) &&
                        defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                        ctx.effectiveManager == defaultManagerDiscovery.observedManagerLocked(ctx.hubGen)
                    )
                val contradicted = isActiveSessionMachineContradictedLocked(cur, ctx.effectiveManager, isDefaultNow)
                val scopeStillMatches = matchesSessionAndActiveLocked(
                    cur,
                    ctx.manager,
                    ctx.effectiveManager,
                    session.key,
                    ctx.startPinnedManagerEpoch,
                )
                val seqChanged = sessionModelPickEventSeqLocked(session.key) != ctx.startSessionModelPickSeq
                val pickChanged = activeSess?.modelPick != ctx.startSessionModelPick
                val abortErr = when {
                    !isCurrentMutationLocked(ctx.hubGen, ctx.seq) -> SpatialAssistantModelsErrorKind.Conflict
                    contradicted || !scopeStillMatches || seqChanged || pickChanged -> SpatialAssistantModelsErrorKind.Conflict
                    PersonaModelPanel.MODEL_PICK !in cur.hubFeatures -> SpatialAssistantModelsErrorKind.NotSupported
                    else -> null
                }
                if (abortErr != null) {
                    enqueueAbortError = abortErr
                    false
                } else {
                    // R44-P2-16: Fence any in-flight background restore/generic lookup right as DELETE enqueues so
                    // an older suspended pre-clear GET can never slip a stale pick into `state.sessions` while
                    // `DELETE /model` is on the wire!
                    sessionReconcileJobs.remove(session.key)?.cancel()
                    sessionReconcileSeqs[session.key] = (sessionReconcileSeqs[session.key] ?: 0L) + 1L
                    fenceInFlightSessionReconcilesLocked(session.key)
                    true
                }
            }
            try {
                deleteModelPick(
                    hubGen = ctx.hubGen,
                    manager = ctx.effectiveManager,
                    session = session.key,
                    fallbackApi = api,
                    beforeEnqueueLocked = beforeEnqueueLocked,
                )
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: SpatialDispatchAbortedException) {
                finishError(ctx, enqueueAbortError ?: SpatialAssistantModelsErrorKind.Conflict, null, sessionScoped = true)
                return@launchMutation
            }
            // R21-P2-8 / R22-P2-3 / R23-P2-1 / R27-P2-2 / R44-P2-16 / R45-P2-10: Immediately cancel & fence out
            // any older background restore reconciliation, advance the local mutation sequence, AND install a
            // preliminary clear guard BEFORE awaiting segment discovery so an older pre-clear full snapshot carrying
            // a retired stale pick A can NEVER overwrite B during segment discovery!
            val clearScope = PendingClearScope(ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch, session.key)
            val rawClearedPick = ctx.startSessionModelPick
            val (postDeleteMutSeq, fallbackDisplayAtDelete) = synchronized(hubStorageLock) {
                if (currentGenLocked() == ctx.hubGen) {
                    sessionReconcileJobs.remove(session.key)?.cancel()
                    sessionReconcileSeqs[session.key] = (sessionReconcileSeqs[session.key] ?: 0L) + 1L
                    pendingDeferredSessionReconciles.remove(ctx.effectiveManager to session.key)
                    // R46-P2-11 / R56-P2-5 / R58-F4: Distinguish an existing live row with VERIFIED clear provenance
                    // whose authoritative `modelPick` is ALREADY `null` from an unverified/other-manager row so the
                    // preliminary guard NEVER adopts another manager's unstamped WS pick or replaces `null` with stale pick!
                    val liveRowAtDelete = state.value.sessions.firstOrNull { it.key == session.key }
                    val liveRowAtDeleteVerified = liveRowMatchesClearProvenanceLocked(
                        cur = state.value,
                        liveRow = liveRowAtDelete,
                        manager = ctx.manager,
                        effectiveManager = ctx.effectiveManager,
                        expectedPinnedEpoch = ctx.startPinnedManagerEpoch,
                    )
                    val displayBeforeGuard: ModelPick? = if (liveRowAtDeleteVerified && liveRowAtDelete != null) {
                        liveRowAtDelete.modelPick
                    } else {
                        rawClearedPick
                    }
                    val clearGuardRecorder = markLocalModelPickClearedLocked
                    if (clearGuardRecorder != null) {
                        clearGuardRecorder(
                            session.key,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                            rawClearedPick,
                            displayBeforeGuard,
                        )
                    } else {
                        markLocalModelPickMutationLocked(session.key)
                    }
                    sessionLocalMutationSeqLocked?.invoke(session.key) to displayBeforeGuard
                } else {
                    null to rawClearedPick
                }
            }
            // R35-P2-11 / R36-P2-9 / R43-P2-16 / R43-P2-17: Classify BOTH stale-pick guard AND whether this
            // conversation is a proven non-root logical segment whose reset lawfully retains a launcher-only pick!
            val guardClass = resolveClearedPickStaleGuard(
                hubGen = ctx.hubGen,
                manager = ctx.manager,
                effectiveManager = ctx.effectiveManager,
                hubFeatures = ctx.hubFeatures,
                api = api,
                sessionKey = session.key,
                rawClearedPick = rawClearedPick,
            )
            val clearedPick: ModelPick? = guardClass.staleGuardPick
            val allowsLauncherOnlyReset = guardClass.allowsLauncherOnlyReset
            val (clearToken, alreadyConvergedBeforeLookup) = synchronized(hubStorageLock) {
                if (currentGenLocked() == ctx.hubGen) {
                    val noInterveningLocalMutation = postDeleteMutSeq == null ||
                        sessionLocalMutationSeqLocked?.invoke(session.key) == postDeleteMutSeq
                    if (!noInterveningLocalMutation) {
                        // A newer local pick/pin/restore committed while segment discovery was suspended.
                        0L to true
                    } else {
                        sessionReconcileJobs.remove(session.key)?.cancel()
                        sessionReconcileSeqs[session.key] = (sessionReconcileSeqs[session.key] ?: 0L) + 1L
                        pendingDeferredSessionReconciles.remove(ctx.effectiveManager to session.key)
                        val cur = state.value
                        val liveRow = cur.sessions.firstOrNull {
                            val rowMgr = SpatialAssistantModelsModel.normalizeManager(it.manager)
                            it.key == session.key && (
                                rowMgr == ctx.manager ||
                                    (ctx.manager == null && ctx.effectiveManager != null && rowMgr == ctx.effectiveManager)
                                )
                        }
                        val liveRowStampedSameOwner = ctx.manager == null &&
                            ctx.effectiveManager != null &&
                            SpatialAssistantModelsModel.normalizeManager(liveRow?.manager) == ctx.effectiveManager
                        val sessionOwnerMatches = liveRowStampedSameOwner || matchesSessionOwnerLocked(
                            cur,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                        )
                        // R40-P2-15 / R44-P2-16 / R55-P2-5: If a full HTTP snapshot or WS event already published the
                        // converged cleared row while `DELETE /model` or segment discovery was in flight, finish
                        // immediately while preserving `pendingClearGuardByKey` via `onWsOrInFlightClearConvergedLocked`
                        // so a lagging HTTP snapshot within TTL cannot restore the cleared pick!
                        val seqAdvanced = sessionModelPickEventSeqLocked(session.key) != ctx.startSessionModelPickSeq
                        val pickChanged = liveRow != null && liveRow.modelPick != ctx.startSessionModelPick
                        val rowNotStale = liveRow != null &&
                            (clearedPick == null || (
                                liveRow.modelPick != clearedPick &&
                                    !SpatialHubRuntime.isIntermediatePinnedClearEcho(clearedPick, liveRow.modelPick)
                                )) &&
                            !isStaleRetiredPreClearPickLocked(session.key, liveRow.modelPick)
                        val convergedNow = sessionOwnerMatches && liveRow != null && (seqAdvanced || pickChanged) && rowNotStale
                        if (convergedNow && isCurrentMutationLocked(ctx.hubGen, ctx.seq)) {
                            onWsOrInFlightClearConvergedLocked(session.key)
                            retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, session.key))
                            val tok = ++pendingClearSeq
                            clearOperationSeqByScope[clearScope] = tok
                            pendingClearReconcileSessions.remove(clearScope)
                            preClearPickByScope.remove(clearScope)
                            clearOriginMutationSeqByScope.remove(clearScope)
                            clearAllowsLauncherOnlyByScope.remove(clearScope)
                            clearPendingFeedbackNonceByScope.remove(clearScope)
                            val clearedRowSettledNow = SpatialHubRuntime.isClearedModelPick(
                                liveRow.modelPick,
                                allowLauncherOnly = allowsLauncherOnlyReset,
                            )
                            state.update { s ->
                                val activeSession = s.activeAssistantSession
                                val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
                                val panelMatches = s.assistantModels.loaded &&
                                    s.assistantModels.loadedManager == ctx.manager &&
                                    s.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                                    s.assistantModels.loadedSessionKey == session.key &&
                                    activeMgr == ctx.manager &&
                                    activeSession?.key == session.key
                                if (!panelMatches) {
                                    s.copy(
                                        assistantModels = s.assistantModels.copy(
                                            busy = false,
                                            switchSubmitting = false,
                                            pendingSwitch = s.assistantModels.pendingSwitch?.takeUnless {
                                                it.sessionKey == session.key &&
                                                    it.manager == ctx.manager &&
                                                    it.effectiveManager == ctx.effectiveManager
                                            },
                                        ),
                                    )
                                } else {
                                    // R42-P2-23 / R43-P2-17 / R44-P2-15: Preserve newer independent feedback (e.g. a
                                    // readiness probe that completed while Clear was in flight) and only announce
                                    // ModelPickCleared when the converged row matches this conversation's reset contract!
                                    val preserveNewerFeedback = s.assistantModels.feedbackNonce != ctx.startFeedbackNonce &&
                                        (s.assistantModels.feedbackKind != null || s.assistantModels.feedbackErrorKind != null)
                                    if (!preserveNewerFeedback && clearedRowSettledNow) {
                                        confirmedClearAllowsLauncherOnlyBySession[session.key] = allowsLauncherOnlyReset
                                    }
                                    s.copy(
                                        assistantModels = s.assistantModels.copy(
                                            busy = false,
                                            switchSubmitting = false,
                                            clearReconcilePending = false,
                                            pendingSwitch = null,
                                            feedbackKind = if (preserveNewerFeedback) {
                                                s.assistantModels.feedbackKind
                                            } else if (clearedRowSettledNow) {
                                                SpatialAssistantModelsNoticeKind.ModelPickCleared
                                            } else {
                                                null
                                            },
                                            feedbackErrorKind = if (preserveNewerFeedback) s.assistantModels.feedbackErrorKind else null,
                                            feedbackDetail = if (preserveNewerFeedback) s.assistantModels.feedbackDetail else null,
                                            feedbackNonce = if (preserveNewerFeedback) s.assistantModels.feedbackNonce else s.assistantModels.feedbackNonce + 1L,
                                        ),
                                    )
                                }
                            }
                            tok to true
                        } else {
                            // R45-P2-10 / R46-P2-11 / R58-F4: Update the preliminary guard with the refined
                            // `clearedPick` while requiring VERIFIED clear provenance on `liveRow` so an unstamped
                            // WS row arriving after default switch or invalidation NEVER contaminates the guard's
                            // owner-validated fallback!
                            val (hasExistingGuard, existingGuardFallback) = currentClearGuardFallbackLocked(session.key)
                            val retainedFallback: ModelPick? = (if (hasExistingGuard) existingGuardFallback else fallbackDisplayAtDelete)
                                ?.takeUnless { isStaleRetiredPreClearPickLocked(session.key, it) }
                            val liveRowVerified = liveRowMatchesClearProvenanceLocked(
                                cur = cur,
                                liveRow = liveRow,
                                manager = ctx.manager,
                                effectiveManager = ctx.effectiveManager,
                                expectedPinnedEpoch = ctx.startPinnedManagerEpoch,
                            )
                            val safeFallbackDisplay: ModelPick? = if (liveRowVerified && liveRow != null) {
                                val currentPick = liveRow.modelPick
                                val currentPickStale = (clearedPick != null && (
                                    currentPick == clearedPick ||
                                        SpatialHubRuntime.isIntermediatePinnedClearEcho(clearedPick, currentPick)
                                    )) || isStaleRetiredPreClearPickLocked(session.key, currentPick)
                                if (currentPickStale) {
                                    retainedFallback
                                } else {
                                    currentPick
                                }
                            } else {
                                retainedFallback
                            }
                            val clearGuardRecorder = markLocalModelPickClearedLocked
                            if (clearGuardRecorder != null) {
                                clearGuardRecorder(
                                    session.key,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    ctx.startPinnedManagerEpoch,
                                    clearedPick,
                                    safeFallbackDisplay,
                                )
                            } else {
                                markLocalModelPickMutationLocked(session.key)
                            }
                            val tok = ++pendingClearSeq
                            clearOperationSeqByScope[clearScope] = tok
                            expiredInFlightClearScopes.remove(clearScope)
                            convergedInFlightClearScopes.remove(clearScope)
                            retiredInFlightClearScopes.remove(clearScope)
                            sessionLocalMutationSeqLocked?.invoke(session.key)?.let { mutSeq ->
                                clearOriginMutationSeqByScope[clearScope] = mutSeq
                            }
                            clearAllowsLauncherOnlyByScope[clearScope] = allowsLauncherOnlyReset
                            // R45-P2-12: Synchronize `preClearPickByScope` even on repeated Clear when `clearedPick == null`
                            // so a proven non-root Clear removes any obsolete stale L from an earlier probe-failed Clear!
                            if (clearedPick != null) {
                                preClearPickByScope[clearScope] = clearedPick
                            } else {
                                preClearPickByScope.remove(clearScope)
                            }
                            if (reconcileSessionWithOriginMutation != null || reconcileClearedSession != null || reconcileAuthoritativeSession != null) {
                                clearReconcileInFlightByScope[clearScope] = (clearReconcileInFlightByScope[clearScope] ?: 0) + 1
                            }
                            tok to false
                        }
                    }
                } else {
                    0L to false
                }
            }
            if (alreadyConvergedBeforeLookup) {
                return@launchMutation
            }
            if (reconcileSessionWithOriginMutation != null || reconcileClearedSession != null || reconcileAuthoritativeSession != null) {
                val clearOriginMutSeq = synchronized(hubStorageLock) { clearOriginMutationSeqByScope[clearScope] }
                var inFlightDecremented = false
                var shouldReconcileRotatedOwner = false
                var rotatedReconcileEpoch = ctx.startPinnedManagerEpoch
                var rotatedShouldRefresh = false
                try {
                    val outcome = runCatching {
                        invokeClearReconcile(
                            ctx.hubGen,
                            session.key,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                            clearedPick,
                            expectedMutationSeq = clearOriginMutSeq,
                        ) ?: SessionReconcileOutcome.Failed
                    }
                        .onFailure { if (it is CancellationException) throw it }
                        .getOrDefault(SessionReconcileOutcome.Failed)
                    synchronized(hubStorageLock) {
                        // R43-P2-15: Decrement clearReconcileInFlightByScope, consume expiredInFlightClearScopes, and
                        // register pendingClearReconcileSessions in ONE SINGLE atomic critical section so guard expiry
                        // can NEVER slip through between lookup completion and pending registration!
                        if (!inFlightDecremented && currentGenLocked() == ctx.hubGen) {
                            val rem = (clearReconcileInFlightByScope[clearScope] ?: 0) - 1
                            if (rem <= 0) {
                                clearReconcileInFlightByScope.remove(clearScope)
                                retiredInFlightClearScopes.remove(clearScope)
                            } else {
                                clearReconcileInFlightByScope[clearScope] = rem
                            }
                            inFlightDecremented = true
                        }
                        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@launchMutation
                        retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, session.key))
                        val latestOp = clearOperationSeqByScope[clearScope]
                        val guardExpiredDuringLookup = expiredInFlightClearScopes.remove(clearScope)
                        val convergedSignalDuringLookup = convergedInFlightClearScopes.remove(clearScope)
                        // R41-P2-13 / R42-P2-22 / R42-P2-23 / R43-P2-16 / R43-P2-17: Recognize same-owner convergence
                        // during targeted lookup (including verified unchanged launcher-only L on a non-root segment
                        // when a later full snapshot superseded lookup!) while scoping launcher-only confirmation
                        // strictly to proven non-root logical conversations!
                        val liveRowAfter = state.value.sessions.firstOrNull {
                            val rowMgr = SpatialAssistantModelsModel.normalizeManager(it.manager)
                            it.key == session.key && (
                                rowMgr == ctx.manager ||
                                    (ctx.manager == null && ctx.effectiveManager != null && rowMgr == ctx.effectiveManager)
                                )
                        }
                        val liveRowAfterStampedSameOwner = ctx.manager == null &&
                            ctx.effectiveManager != null &&
                            SpatialAssistantModelsModel.normalizeManager(liveRowAfter?.manager) == ctx.effectiveManager
                        val ownerMatchesAfter = liveRowAfterStampedSameOwner || matchesSessionOwnerLocked(
                            state.value,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                        )
                        val sameClearStillLatest = latestOp == clearToken && (
                            clearOriginMutSeq == null ||
                                sessionLocalMutationSeqLocked?.invoke(session.key) == clearOriginMutSeq
                            )
                        // R44-P2-12: Only treat an unchanged launcher-only pick `L` as converged when a later
                        // authoritative snapshot actually superseded lookup (`outcome == Superseded`), NEVER when the
                        // targeted GET simply failed without any post-clear session evidence!
                        val unchangedVerifiedLauncherOnly = outcome == SessionReconcileOutcome.Superseded &&
                            allowsLauncherOnlyReset &&
                            clearedPick == null &&
                            liveRowAfter != null &&
                            liveRowAfter.modelPick == ctx.startSessionModelPick &&
                            SpatialHubRuntime.isClearedModelPick(liveRowAfter.modelPick, allowLauncherOnly = true)
                        val rowChangedAndNotStale = ownerMatchesAfter &&
                            liveRowAfter != null &&
                            (unchangedVerifiedLauncherOnly ||
                                sessionModelPickEventSeqLocked(session.key) != ctx.startSessionModelPickSeq ||
                                liveRowAfter.modelPick != ctx.startSessionModelPick) &&
                            (clearedPick == null || (
                                liveRowAfter.modelPick != clearedPick &&
                                    !SpatialHubRuntime.isIntermediatePinnedClearEcho(clearedPick, liveRowAfter.modelPick)
                                )) &&
                            !isStaleRetiredPreClearPickLocked(session.key, liveRowAfter.modelPick)
                        val convergedDuringLookup = !guardExpiredDuringLookup && sameClearStillLatest && (
                            convergedSignalDuringLookup || (
                                rowChangedAndNotStale && (
                                    outcome == SessionReconcileOutcome.Failed ||
                                        (outcome == SessionReconcileOutcome.Superseded &&
                                            SpatialHubRuntime.isClearedModelPick(liveRowAfter.modelPick, allowLauncherOnly = allowsLauncherOnlyReset))
                                    )
                                )
                            )
                        val retiredByGuardExpiry = (outcome == SessionReconcileOutcome.Failed ||
                            outcome == SessionReconcileOutcome.OwnershipInvalidated) &&
                            guardExpiredDuringLookup &&
                            !convergedDuringLookup
                        val effectiveOutcome = when {
                            convergedDuringLookup -> SessionReconcileOutcome.Applied
                            else -> outcome
                        }
                        val settledAsCleared = SpatialHubRuntime.isClearedModelPick(
                            liveRowAfter?.modelPick,
                            allowLauncherOnly = allowsLauncherOnlyReset,
                        )
                        when {
                            retiredByGuardExpiry -> {
                                // R42-P2-20: Guard expired during the initial targeted lookup -> retire cleanly without
                                // stranding a permanent clearReconcilePending banner or emitting ModelPickCleared!
                                onClearConvergedLocked(session.key)
                                if (latestOp == clearToken && (pendingClearReconcileSessions[clearScope] ?: 0L) <= clearToken) {
                                    pendingClearReconcileSessions.remove(clearScope)
                                    preClearPickByScope.remove(clearScope)
                                    clearOriginMutationSeqByScope.remove(clearScope)
                                    clearAllowsLauncherOnlyByScope.remove(clearScope)
                                    clearPendingFeedbackNonceByScope.remove(clearScope)
                                }
                            }
                            effectiveOutcome == SessionReconcileOutcome.Applied || effectiveOutcome == SessionReconcileOutcome.Superseded -> {
                                if (convergedDuringLookup) {
                                    // R55-P2-5: Preserve `pendingClearGuardByKey` within TTL when convergence came from
                                    // a concurrent WS row during in-flight lookup so lagging HTTP snapshots stay fenced!
                                    onWsOrInFlightClearConvergedLocked(session.key)
                                }
                                if (latestOp == clearToken && (pendingClearReconcileSessions[clearScope] ?: 0L) <= clearToken) {
                                    pendingClearReconcileSessions.remove(clearScope)
                                    preClearPickByScope.remove(clearScope)
                                    clearOriginMutationSeqByScope.remove(clearScope)
                                    clearAllowsLauncherOnlyByScope.remove(clearScope)
                                    clearPendingFeedbackNonceByScope.remove(clearScope)
                                }
                            }
                            else -> {
                                if (latestOp == clearToken) {
                                    pendingClearReconcileSessions[clearScope] = clearToken
                                }
                            }
                        }
                        var recordedClearPendingNonce: Long? = null
                        var shouldClearPendingNonce = false
                        state.update { cur ->
                            val activeSession = cur.activeAssistantSession
                            val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
                            val activeStampedSameOwner = ctx.manager == null &&
                                ctx.effectiveManager != null &&
                                activeMgr == ctx.effectiveManager
                            val sessionOwnerMatches = activeStampedSameOwner ||
                                matchesSessionOwnerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                            val panelMatches = sessionOwnerMatches &&
                                cur.assistantModels.loaded &&
                                cur.assistantModels.loadedManager == ctx.manager &&
                                cur.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                                cur.assistantModels.loadedSessionKey == session.key &&
                                (activeMgr == ctx.manager || activeStampedSameOwner) &&
                                activeSession?.key == session.key
                            // R45-P2-11 / R46-P2-12: Only launch rotated or deferred reconciliation when this clear
                            // token is STILL active (`latestOp == clearToken`), NOT retired by TTL guard expiry, and
                            // NOT settled (`Applied`/`Superseded`)!
                            val stillNeedsPostLookupReconcile = latestOp == clearToken &&
                                !retiredByGuardExpiry &&
                                effectiveOutcome != SessionReconcileOutcome.Applied &&
                                effectiveOutcome != SessionReconcileOutcome.Superseded
                            if (stillNeedsPostLookupReconcile && !sessionOwnerMatches && ctx.manager == null) {
                                val invalidatedNow = defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
                                val observedNow = defaultManagerDiscovery.hasObservedLocked(ctx.hubGen)
                                if (!invalidatedNow &&
                                    observedNow &&
                                    defaultManagerDiscovery.observedManagerLocked(ctx.hubGen) == ctx.effectiveManager
                                ) {
                                    rotatedReconcileEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
                                    shouldReconcileRotatedOwner = true
                                    // R36-P2-10: Atomically retire the obsolete pre-rotation clearScope token BEFORE
                                    // releasing the lock so rotated success + follow-up refresh can never resurrect it!
                                    retireOlderEpochPendingClearsLocked(
                                        manager = ctx.manager,
                                        effectiveManager = ctx.effectiveManager,
                                        sessionKey = session.key,
                                        keepEpoch = rotatedReconcileEpoch,
                                    )
                                    rotatedShouldRefresh = cur.assistantModels.loaded &&
                                        cur.assistantModels.loadedManager == null &&
                                        cur.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                                        cur.assistantModels.loadedSessionKey == session.key
                                } else if (invalidatedNow || !observedNow) {
                                    // R32-P2-7 / R32-P2-8 / R34-P2-7 / R34-P2-10 / R43-P2-19: Ownership is currently
                                    // unresolved; queue clear reconciliation, pre-clear pick, originating mutation seq,
                                    // AND root/non-root launcher-only allowance by concrete owner!
                                    val ownerKey = ctx.effectiveManager to session.key
                                    pendingDeferredClearReconciles[ownerKey] = ctx.hubGen
                                    if (clearedPick != null) {
                                        deferredPreClearPickByScope[ownerKey] = clearedPick
                                    } else {
                                        deferredPreClearPickByScope.remove(ownerKey)
                                    }
                                    if (clearOriginMutSeq != null) {
                                        deferredClearOriginMutationSeqByScope[ownerKey] = clearOriginMutSeq
                                    }
                                    deferredClearAllowsLauncherOnlyByScope[ownerKey] = allowsLauncherOnlyReset
                                }
                            }
                            if (!panelMatches) {
                                recordedClearPendingNonce = null
                                shouldClearPendingNonce = false
                                val sameRotatedOwnerPanel = cur.assistantModels.loaded &&
                                    cur.assistantModels.loadedManager == ctx.manager &&
                                    cur.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                                    cur.assistantModels.loadedSessionKey == session.key
                                cur.copy(
                                    assistantModels = cur.assistantModels.copy(
                                        busy = false,
                                        switchSubmitting = false,
                                        clearReconcilePending = when {
                                            rotatedShouldRefresh -> true
                                            !stillNeedsPostLookupReconcile && latestOp == clearToken && sameRotatedOwnerPanel -> false
                                            else -> cur.assistantModels.clearReconcilePending
                                        },
                                        pendingSwitch = cur.assistantModels.pendingSwitch?.takeUnless {
                                            it.sessionKey == session.key &&
                                                it.manager == ctx.manager &&
                                                it.effectiveManager == ctx.effectiveManager
                                        },
                                    ),
                                )
                            } else {
                                // R24-P2-1 / R25-P2-2 / R34-P2-10 / R42-P2-20 / R42-P2-23 / R43-P2-17 / R44-P2-15:
                                // Preserve newer independent feedback (e.g. a readiness probe finishing during Clear!)
                                // without claiming its nonce as clear-owned, and only emit ModelPickCleared when the
                                // settled pick satisfies this conversation's reset contract!
                                val preserveNewerFeedback = cur.assistantModels.feedbackNonce != ctx.startFeedbackNonce &&
                                    (cur.assistantModels.feedbackKind != null || cur.assistantModels.feedbackErrorKind != null)
                                val nextNotice = when {
                                    retiredByGuardExpiry -> null
                                    effectiveOutcome == SessionReconcileOutcome.Applied && settledAsCleared ->
                                        SpatialAssistantModelsNoticeKind.ModelPickCleared
                                    else -> null
                                }
                                val nextError = when {
                                    retiredByGuardExpiry -> null
                                    effectiveOutcome == SessionReconcileOutcome.Applied -> null
                                    effectiveOutcome == SessionReconcileOutcome.Superseded ||
                                        effectiveOutcome == SessionReconcileOutcome.OwnershipInvalidated ||
                                        effectiveOutcome == SessionReconcileOutcome.OwnerMismatch ->
                                        SpatialAssistantModelsErrorKind.Conflict
                                    else -> SpatialAssistantModelsErrorKind.Failed
                                }
                                val nextPending = !retiredByGuardExpiry && (
                                    effectiveOutcome == SessionReconcileOutcome.Failed ||
                                        effectiveOutcome == SessionReconcileOutcome.OwnerMismatch ||
                                        effectiveOutcome == SessionReconcileOutcome.OwnershipInvalidated
                                    )
                                val nextNonce = if (preserveNewerFeedback) {
                                    cur.assistantModels.feedbackNonce
                                } else {
                                    cur.assistantModels.feedbackNonce + 1L
                                }
                                if (nextPending && !preserveNewerFeedback) {
                                    recordedClearPendingNonce = nextNonce
                                    shouldClearPendingNonce = false
                                } else {
                                    recordedClearPendingNonce = null
                                    shouldClearPendingNonce = true
                                }
                                if (!preserveNewerFeedback && nextNotice == SpatialAssistantModelsNoticeKind.ModelPickCleared) {
                                    confirmedClearAllowsLauncherOnlyBySession[session.key] = allowsLauncherOnlyReset
                                }
                                cur.copy(
                                    assistantModels = cur.assistantModels.copy(
                                        busy = false,
                                        switchSubmitting = false,
                                        clearReconcilePending = nextPending,
                                        pendingSwitch = null,
                                        feedbackKind = if (preserveNewerFeedback) cur.assistantModels.feedbackKind else nextNotice,
                                        feedbackErrorKind = if (preserveNewerFeedback) cur.assistantModels.feedbackErrorKind else nextError,
                                        feedbackDetail = if (preserveNewerFeedback) cur.assistantModels.feedbackDetail else null,
                                        feedbackNonce = nextNonce,
                                    ),
                                )
                            }
                        }
                        recordedClearPendingNonce?.let { nonce ->
                            clearPendingFeedbackNonceByScope[clearScope] = nonce
                        } ?: run {
                            if (shouldClearPendingNonce) {
                                clearPendingFeedbackNonceByScope.remove(clearScope)
                            }
                        }
                    }
                } finally {
                    if (!inFlightDecremented) {
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == ctx.hubGen) {
                                val rem = (clearReconcileInFlightByScope[clearScope] ?: 0) - 1
                                if (rem <= 0) {
                                    clearReconcileInFlightByScope.remove(clearScope)
                                    retiredInFlightClearScopes.remove(clearScope)
                                } else {
                                    clearReconcileInFlightByScope[clearScope] = rem
                                }
                            }
                        }
                    }
                }
                if (shouldReconcileRotatedOwner) {
                    // R32-P2-8 / R33-P2-6 / R34-P2-10 / R43-P2-19: Launch rotated clear reconciliation carrying
                    // clearedPick, originating local mutation seq, AND root/non-root launcher-only allowance!
                    val rotatedScope = PendingClearScope(ctx.manager, ctx.effectiveManager, rotatedReconcileEpoch, session.key)
                    launchRotatedClearReconcile(
                        scope = ctx.scope,
                        hubGen = ctx.hubGen,
                        sessionKey = session.key,
                        expectedManager = ctx.manager,
                        expectedEffectiveManager = ctx.effectiveManager,
                        rotatedEpoch = rotatedReconcileEpoch,
                        rotatedScope = rotatedScope,
                        expectedClearedPick = clearedPick,
                        shouldRefresh = rotatedShouldRefresh,
                        originMutationSeq = clearOriginMutSeq,
                        allowsLauncherOnlyReset = allowsLauncherOnlyReset,
                        startFeedbackNonce = ctx.startFeedbackNonce,
                    )
                }
            } else {
                applySessionModelPickAndFinish(ctx, session.key, null, SpatialAssistantModelsNoticeKind.ModelPickCleared)
            }
        }
    }

    fun restoreLastGoodModel(
        expectedHubGen: Long? = null,
        expectedScope: SpatialModelsScopeToken? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            sessionScoped = true,
            precondition = { st ->
                val session = st.activeAssistantSession
                val activeMgr = SpatialAssistantModelsModel.normalizeManager(session?.manager)
                when {
                    session == null -> SpatialAssistantModelsErrorKind.NoActiveConversation
                    !st.assistantModels.loaded ||
                        st.assistantModels.loadedManager != activeMgr ||
                        st.assistantModels.loadedSessionKey != session.key ||
                        st.assistantModels.loadedIsMainSession != isMainAssistantSession(st, session) ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantModelsErrorKind.Conflict
                    st.assistantModels.lastGood == null ||
                        !SpatialAssistantModelsModel.isRestorableLastGood(st.assistantModels.lastGood) ->
                        SpatialAssistantModelsErrorKind.NoLastGood
                    else -> null
                }
            },
        ) { ctx ->
            val session = ctx.activeSession ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NoActiveConversation, null, sessionScoped = true)
                return@launchMutation
            }
            if (ctx.demoMode) {
                val lg = (ctx.startModelsState ?: state.value.assistantModels).lastGood ?: run {
                    finishError(ctx, SpatialAssistantModelsErrorKind.NoLastGood, null, sessionScoped = true)
                    return@launchMutation
                }
                val restoredPick = ModelPick(
                    launcher = lg.launcher.ifBlank { session.launcher ?: "claude" },
                    model = lg.spec.model,
                    effort = lg.spec.effort,
                    runtime = lg.spec.runtime,
                    channel = lg.spec.channel,
                )
                applySessionModelPickAndFinish(
                    ctx = ctx,
                    sessionKey = session.key,
                    updatedPick = restoredPick,
                    notice = SpatialAssistantModelsNoticeKind.LastGoodRestored,
                )
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null, sessionScoped = true)
                return@launchMutation
            }
            // P2-10 / R28-P1-2: Use direct transport on live connections AND evict cached lastGood on direct 403/Unsupported!
            val restored = try {
                postRestoreLastGoodModel(ctx.hubGen, ctx.effectiveManager, session.key, api)
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (errKind, errDetail) = SpatialAssistantModelsModel.classifyError(e)
                val isDirectRestriction = errKind == SpatialAssistantModelsErrorKind.Forbidden ||
                    errKind == SpatialAssistantModelsErrorKind.NotSupported
                if (isDirectRestriction) {
                    synchronized(hubStorageLock) {
                        if (isCurrentMutationLocked(ctx.hubGen, ctx.seq)) {
                            val lgKey = ctx.effectiveManager to session.key
                            // R33-P2-3: Compare dispatch-time lastGood causal seq before overwriting newer refresh!
                            val snapAdv = (lastGoodSnapshotVersions[lgKey] ?: 0L) != ctx.startLastGoodSnapshotVersion
                            val newerCommitted = ctx.lastGoodDispatchSeq <= 0L ||
                                (lastGoodCommittedFetchStartSeq[lgKey] ?: 0L) > ctx.lastGoodDispatchSeq
                            val superseded = snapAdv && newerCommitted
                            if (!superseded) {
                                lastGoodRestrictedVersions[lgKey] = (lastGoodRestrictedVersions[lgKey] ?: 0L) + 1L
                                lastGoodSnapshotVersions[lgKey] = (lastGoodSnapshotVersions[lgKey] ?: 0L) + 1L
                                if (ctx.lastGoodDispatchSeq > 0L) {
                                    lastGoodCommittedFetchStartSeq[lgKey] = maxOf(
                                        lastGoodCommittedFetchStartSeq[lgKey] ?: 0L,
                                        ctx.lastGoodDispatchSeq,
                                    )
                                }
                            }
                            state.update { cur ->
                                val cachedMatches = matchesCachedConcreteManagerLocked(
                                    cur,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    ctx.startPinnedManagerEpoch,
                                ) && cur.assistantModels.loadedSessionKey == session.key
                                val activeMatches = matchesSessionAndActiveLocked(
                                    cur,
                                    ctx.manager,
                                    ctx.effectiveManager,
                                    session.key,
                                    ctx.startPinnedManagerEpoch,
                                )
                                cur.copy(
                                    assistantModels = cur.assistantModels.copy(
                                        busy = false,
                                        switchSubmitting = false,
                                        lastGood = if (!superseded && cachedMatches) null else cur.assistantModels.lastGood,
                                        feedbackKind = if (activeMatches) null else cur.assistantModels.feedbackKind,
                                        feedbackErrorKind = if (activeMatches) errKind else cur.assistantModels.feedbackErrorKind,
                                        feedbackDetail = if (activeMatches) errDetail else cur.assistantModels.feedbackDetail,
                                        feedbackNonce = if (activeMatches) cur.assistantModels.feedbackNonce + 1L else cur.assistantModels.feedbackNonce,
                                    ),
                                )
                            }
                        }
                    }
                    return@launchMutation
                }
                if (e is HubFailure && e.kind == HubError.Protocol) {
                    // R36-P2-13 / R44-P2-17: Malformed HTTP 200 restore acknowledgement is uncertain: never emit
                    // LastGoodRestored or clear pending clears; bind recovery strictly to the pre-release local mutation
                    // sequence so a newer pin committing before recovery runs can never be overwritten!
                    var reconcileEpochOnProto = ctx.startPinnedManagerEpoch
                    var shouldReconcileOnProto = !ctx.demoMode
                    var originLocalMutSeqOnProto: Long? = null
                    synchronized(hubStorageLock) {
                        if (isCurrentMutationLocked(ctx.hubGen, ctx.seq)) {
                            originLocalMutSeqOnProto = sessionLocalMutationSeqLocked?.invoke(session.key)
                            val cur = state.value
                            val ownerMatchesNow = matchesSessionOwnerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                            if (!ctx.demoMode && ctx.manager == null && !ownerMatchesNow) {
                                val invalidatedNow = defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
                                val observedNow = defaultManagerDiscovery.hasObservedLocked(ctx.hubGen)
                                if (!invalidatedNow && observedNow && defaultManagerDiscovery.observedManagerLocked(ctx.hubGen) == ctx.effectiveManager) {
                                    reconcileEpochOnProto = defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
                                } else if (invalidatedNow || !observedNow) {
                                    pendingDeferredSessionReconciles[ctx.effectiveManager to session.key] = DeferredSessionReconcileEntry(
                                        hubGen = ctx.hubGen,
                                        manager = ctx.manager,
                                        kind = DeferredSessionReconcileKind.Generic,
                                        expectedSupersededPick = null,
                                        mutationSeq = ctx.seq,
                                        localMutationSeq = originLocalMutSeqOnProto,
                                    )
                                    shouldReconcileOnProto = false
                                }
                            }
                        } else {
                            shouldReconcileOnProto = false
                        }
                    }
                    finishError(ctx, SpatialAssistantModelsErrorKind.Failed, errDetail, sessionScoped = true)
                    if (shouldReconcileOnProto) {
                        launchAuthoritativeSessionReconcile(
                            scope = ctx.scope,
                            hubGen = ctx.hubGen,
                            sessionKey = session.key,
                            expectedManager = ctx.manager,
                            expectedEffectiveManager = ctx.effectiveManager,
                            expectedDefaultEpoch = reconcileEpochOnProto,
                            reconcileKind = DeferredSessionReconcileKind.Generic,
                            mutationSeq = ctx.seq,
                            expectedLocalMutationSeq = originLocalMutSeqOnProto,
                        )
                    }
                    return@launchMutation
                }
                throw e
            }
            if (restored == null || !restored.ok) {
                // R29-P2-2 / R33-P2-3: Plain restore 404 (null) or ok=false evicts matching stale card under dispatch-time causal seq!
                synchronized(hubStorageLock) {
                    if (isCurrentMutationLocked(ctx.hubGen, ctx.seq)) {
                        val lgKey = ctx.effectiveManager to session.key
                        val snapAdv = (lastGoodSnapshotVersions[lgKey] ?: 0L) != ctx.startLastGoodSnapshotVersion
                        val newerCommitted = ctx.lastGoodDispatchSeq <= 0L ||
                            (lastGoodCommittedFetchStartSeq[lgKey] ?: 0L) > ctx.lastGoodDispatchSeq
                        val superseded = snapAdv && newerCommitted
                        if (!superseded) {
                            lastGoodRestrictedVersions[lgKey] = (lastGoodRestrictedVersions[lgKey] ?: 0L) + 1L
                            lastGoodSnapshotVersions[lgKey] = (lastGoodSnapshotVersions[lgKey] ?: 0L) + 1L
                            if (ctx.lastGoodDispatchSeq > 0L) {
                                lastGoodCommittedFetchStartSeq[lgKey] = maxOf(
                                    lastGoodCommittedFetchStartSeq[lgKey] ?: 0L,
                                    ctx.lastGoodDispatchSeq,
                                )
                            }
                        }
                        state.update { cur ->
                            val cachedMatches = matchesCachedConcreteManagerLocked(
                                cur,
                                ctx.manager,
                                ctx.effectiveManager,
                                ctx.startPinnedManagerEpoch,
                            ) && cur.assistantModels.loadedSessionKey == session.key
                            val activeMatches = matchesSessionAndActiveLocked(
                                cur,
                                ctx.manager,
                                ctx.effectiveManager,
                                session.key,
                                ctx.startPinnedManagerEpoch,
                            )
                            cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    switchSubmitting = false,
                                    lastGood = if (!superseded && cachedMatches) null else cur.assistantModels.lastGood,
                                    feedbackKind = if (activeMatches) null else cur.assistantModels.feedbackKind,
                                    feedbackErrorKind = if (activeMatches) SpatialAssistantModelsErrorKind.NoLastGood else cur.assistantModels.feedbackErrorKind,
                                    feedbackDetail = if (activeMatches) null else cur.assistantModels.feedbackDetail,
                                    feedbackNonce = if (activeMatches) cur.assistantModels.feedbackNonce + 1L else cur.assistantModels.feedbackNonce,
                                ),
                            )
                        }
                    }
                }
                return@launchMutation
            }
            // R36-P2-13 / R37-P2-17: Require a non-blank resolved `launcher` on `model_pick` (matching server
            // `assistant/models/model_pick.go:513-516,570-575`) BEFORE superseding pending clears or reporting success!
            val restoredPickRaw = restored.modelPick
            val hasUsableRestoredPick = restoredPickRaw != null && restoredPickRaw.launcher.isNotBlank()
            if (!hasUsableRestoredPick) {
                var reconcileEpochOnUncertain = ctx.startPinnedManagerEpoch
                var shouldReconcileOnUncertain = !ctx.demoMode
                var originLocalMutSeqOnUncertain: Long? = null
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@launchMutation
                    originLocalMutSeqOnUncertain = sessionLocalMutationSeqLocked?.invoke(session.key)
                    val cur = state.value
                    val ownerMatchesNow = matchesSessionOwnerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                    if (!ctx.demoMode && ctx.manager == null && !ownerMatchesNow) {
                        val invalidatedNow = defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
                        val observedNow = defaultManagerDiscovery.hasObservedLocked(ctx.hubGen)
                        if (!invalidatedNow && observedNow && defaultManagerDiscovery.observedManagerLocked(ctx.hubGen) == ctx.effectiveManager) {
                            reconcileEpochOnUncertain = defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
                        } else if (invalidatedNow || !observedNow) {
                            pendingDeferredSessionReconciles[ctx.effectiveManager to session.key] = DeferredSessionReconcileEntry(
                                hubGen = ctx.hubGen,
                                manager = ctx.manager,
                                kind = DeferredSessionReconcileKind.Generic,
                                expectedSupersededPick = null,
                                mutationSeq = ctx.seq,
                                localMutationSeq = originLocalMutSeqOnUncertain,
                            )
                            shouldReconcileOnUncertain = false
                        }
                    }
                    state.update { s ->
                        val activeMatches = matchesSessionAndActiveLocked(
                            s,
                            ctx.manager,
                            ctx.effectiveManager,
                            session.key,
                            ctx.startPinnedManagerEpoch,
                        )
                        s.copy(
                            assistantModels = s.assistantModels.copy(
                                busy = false,
                                switchSubmitting = false,
                                feedbackKind = if (activeMatches) null else s.assistantModels.feedbackKind,
                                feedbackErrorKind = if (activeMatches) SpatialAssistantModelsErrorKind.Failed else s.assistantModels.feedbackErrorKind,
                                feedbackDetail = if (activeMatches) null else s.assistantModels.feedbackDetail,
                                feedbackNonce = if (activeMatches) s.assistantModels.feedbackNonce + 1L else s.assistantModels.feedbackNonce,
                            ),
                        )
                    }
                }
                if (shouldReconcileOnUncertain) {
                    launchAuthoritativeSessionReconcile(
                        scope = ctx.scope,
                        hubGen = ctx.hubGen,
                        sessionKey = session.key,
                        expectedManager = ctx.manager,
                        expectedEffectiveManager = ctx.effectiveManager,
                        expectedDefaultEpoch = reconcileEpochOnUncertain,
                        reconcileKind = DeferredSessionReconcileKind.Generic,
                        mutationSeq = ctx.seq,
                        expectedLocalMutationSeq = originLocalMutSeqOnUncertain,
                    )
                }
                return@launchMutation
            }
            var shouldReconcileLivePick = false
            var reconcileEpochForSession = ctx.startPinnedManagerEpoch
            var shouldRefreshAfterRotatedRestore = false
            var expectedSupersededRestorePick: ExpectedSupersededPick? = null
            var queuedDeferredRestoreReconcile = false
            var livePickWasSuperseded = false
            var committedRestoreLocalMutSeq: Long? = null
            val (shouldReloadLauncher, committedModelsLoadSeq) = synchronized(hubStorageLock) {
                if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized (null to null)
                // R28-P1-2 / R29-P2-1: Fence delayed restore response against a concurrent definitive last-good
                // restriction WITHOUT clearing an unrelated session B's newly loaded lastGood!
                val lastGoodDeniedSinceStart =
                    (lastGoodRestrictedVersions[ctx.effectiveManager to session.key] ?: 0L) !=
                        ctx.startLastGoodRestrictedVersion
                if (lastGoodDeniedSinceStart) {
                    // R32-P2-7 / R34-P2-8 / R35-P2-14: Supersede any pending clear tokens BEFORE launching replacement
                    // reconciliation, queue/run authoritative session reconciliation, and NEVER wipe a newer Last Good
                    // card that already recovered AFTER the intervening denial!
                    supersedePendingClearsForSessionLocked(ctx.effectiveManager, session.key)
                    var earlyReconcileEpoch: Long? = null
                    val lgStillDeniedNow = lastGoodCurrentlyDenied[ctx.effectiveManager to session.key] == true
                    state.update { cur ->
                        val cachedMatches = matchesCachedConcreteManagerLocked(
                            cur,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                        ) && cur.assistantModels.loadedSessionKey == session.key
                        val activeMatches = matchesSessionAndActiveLocked(
                            cur,
                            ctx.manager,
                            ctx.effectiveManager,
                            session.key,
                            ctx.startPinnedManagerEpoch,
                        )
                        val ownerMatchesNow = matchesSessionOwnerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                        val restoreGuard = if (ctx.startSessionModelPick != restoredPickRaw) {
                            ExpectedSupersededPick(ctx.startSessionModelPick)
                        } else {
                            null
                        }
                        if (!ctx.demoMode && ctx.manager == null && !ownerMatchesNow) {
                            val invalidatedNow = defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
                            val observedNow = defaultManagerDiscovery.hasObservedLocked(ctx.hubGen)
                            if (!invalidatedNow && observedNow && defaultManagerDiscovery.observedManagerLocked(ctx.hubGen) == ctx.effectiveManager) {
                                earlyReconcileEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
                                expectedSupersededRestorePick = restoreGuard
                            } else if (invalidatedNow || !observedNow) {
                                expectedSupersededRestorePick = restoreGuard
                                queuedDeferredRestoreReconcile = true
                                pendingDeferredSessionReconciles[ctx.effectiveManager to session.key] = DeferredSessionReconcileEntry(
                                    hubGen = ctx.hubGen,
                                    manager = ctx.manager,
                                    kind = DeferredSessionReconcileKind.Restore,
                                    expectedSupersededPick = restoreGuard,
                                    mutationSeq = ctx.seq,
                                    localMutationSeq = sessionLocalMutationSeqLocked?.invoke(session.key),
                                )
                            }
                        }
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                switchSubmitting = false,
                                lastGood = if (cachedMatches && lgStillDeniedNow) null else cur.assistantModels.lastGood,
                                feedbackKind = if (activeMatches) null else cur.assistantModels.feedbackKind,
                                feedbackErrorKind = if (activeMatches) SpatialAssistantModelsErrorKind.Conflict else cur.assistantModels.feedbackErrorKind,
                                feedbackDetail = if (activeMatches) null else cur.assistantModels.feedbackDetail,
                                feedbackNonce = if (activeMatches) cur.assistantModels.feedbackNonce + 1L else cur.assistantModels.feedbackNonce,
                            ),
                        )
                    }
                    earlyReconcileEpoch?.let { verifiedEp ->
                        reconcileEpochForSession = verifiedEp
                        shouldReconcileLivePick = true
                        committedRestoreLocalMutSeq = sessionLocalMutationSeqLocked?.invoke(session.key)
                    }
                    return@synchronized (null to null)
                }
                // P2-6 / R25-P2-2 / R34-P2-8: Supersede pendingSwitch & ALL pending/in-flight clear tokens on
                // successful restoration BEFORE replacement reconciliation can cancel an old rotated-clear job!
                retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, session.key))
                supersedePendingClearsForSessionLocked(ctx.effectiveManager, session.key)
                val restoredLauncher = restoredPickRaw.launcher.takeIf(String::isNotBlank)
                var reloadTarget: String? = null
                state.update { cur ->
                    // P2-1 / P2-14: Fence panel AND unstamped-manager session updates by pinned default manager AND
                    // latest discovered default manager so a late restore on A never contaminates B's modelsLoadSeq!
                    val activeSession = cur.activeAssistantSession
                    val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
                    val sessionOwnerMatches = matchesSessionOwnerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                    val panelMatches = sessionOwnerMatches &&
                        cur.assistantModels.loaded &&
                        cur.assistantModels.loadedManager == ctx.manager &&
                        cur.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                        cur.assistantModels.loadedSessionKey == session.key &&
                        activeMgr == ctx.manager &&
                        activeSession?.key == session.key
                    // R18-P2-13 / R19-P2-9: Preserve existing pin when server restore payload omits pinned flag
                    // (`execution_lastgood.go:187` / `model_pick.go:65-67`) AND do NOT overwrite newer live picks!
                    val liveSessionRow = cur.sessions.firstOrNull {
                        it.key == session.key && SpatialAssistantModelsModel.normalizeManager(it.manager) == ctx.manager
                    }
                    val existingPinned = liveSessionRow?.modelPick?.pinned == true ||
                        ctx.startSessionModelPick?.pinned == true
                    val effectiveRestoredPick = if (!restoredPickRaw.pinned && existingPinned) {
                        restoredPickRaw.copy(pinned = true)
                    } else {
                        restoredPickRaw
                    }
                    val livePickSeqAdvanced = sessionModelPickEventSeqLocked(session.key) != ctx.startSessionModelPickSeq
                    val livePickChanged = liveSessionRow != null && liveSessionRow.modelPick != ctx.startSessionModelPick
                    val livePickSuperseded = (livePickSeqAdvanced || livePickChanged) &&
                        liveSessionRow?.modelPick != effectiveRestoredPick
                    livePickWasSuperseded = livePickSuperseded
                    if (livePickSuperseded) {
                        shouldReconcileLivePick = true
                    }
                    // R35-P2-13 / R36-P2-11 / R36-P2-12 / R39-P2-11: Compute nullable-safe before-image guard ONLY when
                    // the live row has NOT already converged past `ctx.startSessionModelPick` (preventing a delayed
                    // response after convergence from re-arming a stale `ExpectedSupersededPick(null)` against future resets!).
                    val restoreGuard = if (!livePickSuperseded &&
                        !livePickSeqAdvanced &&
                        liveSessionRow?.modelPick == ctx.startSessionModelPick &&
                        ctx.startSessionModelPick != effectiveRestoredPick
                    ) {
                        ExpectedSupersededPick(ctx.startSessionModelPick)
                    } else {
                        null
                    }
                    var restoreOriginLocalMutationSeq: Long? = null
                    // P2-5 / R22-P2-2 / R23-P2-3 / R37-P2-15 / R43-P2-20: Only update & record local committed pick
                    // (with concrete owner + epoch + nullable before-image guard!) when matching live row exists,
                    // AND capture the resulting local mutation seq immediately inside this critical section!
                    val updatedSessions = if (sessionOwnerMatches && !livePickSuperseded && liveSessionRow != null) {
                        expectedSupersededRestorePick = restoreGuard
                        val guardRecorder = recordCommittedSessionModelPickWithGuardLocked
                        if (guardRecorder != null) {
                            guardRecorder(
                                session.key,
                                ctx.manager,
                                effectiveRestoredPick,
                                ctx.effectiveManager,
                                ctx.startPinnedManagerEpoch,
                                restoreGuard,
                            )
                        } else {
                            recordCommittedSessionModelPickLocked(
                                session.key,
                                ctx.manager,
                                effectiveRestoredPick,
                                ctx.effectiveManager,
                                ctx.startPinnedManagerEpoch,
                            )
                        }
                        restoreOriginLocalMutationSeq = sessionLocalMutationSeqLocked?.invoke(session.key)
                        cur.sessions.map { s ->
                            if (s.key == session.key &&
                                SpatialAssistantModelsModel.normalizeManager(s.manager) == ctx.manager
                            ) {
                                s.copy(modelPick = effectiveRestoredPick)
                            } else {
                                s
                            }
                        }
                    } else {
                        restoreOriginLocalMutationSeq = sessionLocalMutationSeqLocked?.invoke(session.key)
                        cur.sessions
                    }
                    committedRestoreLocalMutSeq = restoreOriginLocalMutationSeq
                    if (!panelMatches) {
                        // R31-P2-10 / R32-P2-7 / R36-P2-12: When default-manager restore completes after same-owner
                        // rediscovery rotated the epoch (or while default ownership is currently unresolved!), preserve
                        // restoreGuard across rotated and deferred reconciliations!
                        if (!ctx.demoMode && !sessionOwnerMatches && ctx.manager == null && liveSessionRow != null) {
                            val invalidatedNow = defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
                            val observedNow = defaultManagerDiscovery.hasObservedLocked(ctx.hubGen)
                            if (!invalidatedNow &&
                                observedNow &&
                                defaultManagerDiscovery.observedManagerLocked(ctx.hubGen) == ctx.effectiveManager
                            ) {
                                reconcileEpochForSession = defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
                                expectedSupersededRestorePick = restoreGuard
                                shouldRefreshAfterRotatedRestore = cur.assistantModels.loaded &&
                                    cur.assistantModels.loadedManager == null &&
                                    cur.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                                    cur.assistantModels.loadedSessionKey == session.key
                            } else if (invalidatedNow || !observedNow) {
                                // R37-P2-16 / R38-P2-10: Record queued deferred restore (respecting livePickSuperseded)
                                // AND mark queuedDeferredRestoreReconcile so we NEVER launch a redundant immediate
                                // reconciliation with an obsolete epoch that could overwrite the queued entry!
                                val deferredKind = if (livePickSuperseded) {
                                    DeferredSessionReconcileKind.Generic
                                } else {
                                    DeferredSessionReconcileKind.Restore
                                }
                                val deferredGuard = if (livePickSuperseded) null else restoreGuard
                                expectedSupersededRestorePick = deferredGuard
                                queuedDeferredRestoreReconcile = true
                                pendingDeferredSessionReconciles[ctx.effectiveManager to session.key] = DeferredSessionReconcileEntry(
                                    hubGen = ctx.hubGen,
                                    manager = ctx.manager,
                                    kind = deferredKind,
                                    expectedSupersededPick = deferredGuard,
                                    mutationSeq = ctx.seq,
                                    localMutationSeq = sessionLocalMutationSeqLocked?.invoke(session.key),
                                )
                            }
                        }
                        return@update cur.copy(
                            sessions = updatedSessions,
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                pendingSwitch = cur.assistantModels.pendingSwitch?.takeUnless {
                                    it.sessionKey == session.key &&
                                        it.manager == ctx.manager &&
                                        it.effectiveManager == ctx.effectiveManager
                                },
                            ),
                        )
                    }
                    if (livePickSuperseded) {
                        return@update cur.copy(
                            sessions = updatedSessions,
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                clearReconcilePending = false,
                                pendingSwitch = null,
                                feedbackKind = SpatialAssistantModelsNoticeKind.LastGoodRestored,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                    val wasLoading = cur.assistantModels.launcherModelsLoading
                    if (restoredLauncher != null) {
                        modelsLoadSeq++
                        modelsLoadJob?.cancel()
                        modelsLoadJob = null
                        inFlightModelsLoadManager = null
                        inFlightModelsLoadEffectiveManager = null
                        inFlightModelsLoadSessionKey = null
                        inFlightModelsLoadLauncher = null
                        inFlightModelsLoadRefresh = false
                    }
                    val prevLauncher = cur.assistantModels.selectedLauncherName
                    val nextLauncher = restoredLauncher ?: prevLauncher
                    val launcherSwitched = restoredLauncher != null && restoredLauncher != prevLauncher
                    val nextLauncherRestriction = if (ctx.demoMode || nextLauncher.isNullOrBlank() || cur.assistantModels.loadedMachineId.isNullOrBlank()) {
                        null
                    } else {
                        restrictedLauncherModels[Triple(ctx.effectiveManager, cur.assistantModels.loadedMachineId, nextLauncher)]
                    }
                    // P2-16: Restart models load if we cancelled an active load or models are missing for the restored launcher.
                    if (restoredLauncher != null && (launcherSwitched || wasLoading || cur.assistantModels.selectedLauncherModels == null)) {
                        reloadTarget = restoredLauncher
                    }
                    // R34-P2-9: Enforce dispatch-time causal ordering for lastGood so a delayed restore echo can NEVER
                    // overwrite a newer GET lastGood card loaded after restoreLastGoodModel was dispatched!
                    val lgKey = ctx.effectiveManager to session.key
                    val lgSnapAdvanced = (lastGoodSnapshotVersions[lgKey] ?: 0L) != ctx.startLastGoodSnapshotVersion
                    val lgNewerCommitted = ctx.lastGoodDispatchSeq <= 0L ||
                        (lastGoodCommittedFetchStartSeq[lgKey] ?: 0L) > ctx.lastGoodDispatchSeq
                    val lgSupersededByNewer = lgSnapAdvanced && lgNewerCommitted
                    val nextLastGood = if (lgSupersededByNewer) {
                        cur.assistantModels.lastGood
                    } else if (restored.lastGood != null) {
                        lastGoodSnapshotVersions[lgKey] = (lastGoodSnapshotVersions[lgKey] ?: 0L) + 1L
                        lastGoodCurrentlyDenied[lgKey] = false
                        if (ctx.lastGoodDispatchSeq > 0L) {
                            lastGoodCommittedFetchStartSeq[lgKey] = maxOf(
                                lastGoodCommittedFetchStartSeq[lgKey] ?: 0L,
                                ctx.lastGoodDispatchSeq,
                            )
                        }
                        restored.lastGood
                    } else {
                        cur.assistantModels.lastGood
                    }
                    cur.copy(
                        sessions = updatedSessions,
                        assistantModels = cur.assistantModels.copy(
                            busy = false,
                            clearReconcilePending = false,
                            pendingSwitch = null,
                            lastGood = nextLastGood,
                            selectedLauncherName = nextLauncher,
                            selectedLauncherModels = if (launcherSwitched || nextLauncherRestriction != null) null else cur.assistantModels.selectedLauncherModels,
                            selectedLauncherModelsError = nextLauncherRestriction,
                            launcherModelsLoading = if (restoredLauncher != null) false else cur.assistantModels.launcherModelsLoading,
                            feedbackKind = SpatialAssistantModelsNoticeKind.LastGoodRestored,
                            feedbackErrorKind = null,
                            feedbackDetail = null,
                            feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                        ),
                    )
                }
                reloadTarget to modelsLoadSeq
            }
            // R19-P2-8 / R19-P2-9 / R20-P2-7 / R20-P2-8 / R23-P2-2 / R38-P2-10: Launch authoritative session reconciliation
            // independently of mutationJob carrying owning manager & epoch, SKIPPING immediate reconcile whenever a deferred
            // entry was already queued under invalidated ownership (even if a concurrent live-pick update also occurred)!
            if (shouldReconcileLivePick || shouldRefreshAfterRotatedRestore) {
                if (!ctx.demoMode && !queuedDeferredRestoreReconcile) {
                    launchAuthoritativeSessionReconcile(
                        scope = ctx.scope,
                        hubGen = ctx.hubGen,
                        sessionKey = session.key,
                        expectedManager = ctx.manager,
                        expectedEffectiveManager = ctx.effectiveManager,
                        expectedDefaultEpoch = reconcileEpochForSession,
                        expectedSupersededPick = if (livePickWasSuperseded) null else expectedSupersededRestorePick,
                        reconcileKind = if (livePickWasSuperseded) DeferredSessionReconcileKind.Generic else DeferredSessionReconcileKind.Restore,
                        mutationSeq = ctx.seq,
                        expectedLocalMutationSeq = committedRestoreLocalMutSeq,
                    )
                }
                refresh(expectedHubGen = ctx.hubGen, preserveErrorFeedback = true)
            } else {
                if (!ctx.demoMode && !queuedDeferredRestoreReconcile) {
                    launchAuthoritativeSessionReconcile(
                        scope = ctx.scope,
                        hubGen = ctx.hubGen,
                        sessionKey = session.key,
                        expectedManager = ctx.manager,
                        expectedEffectiveManager = ctx.effectiveManager,
                        expectedDefaultEpoch = reconcileEpochForSession,
                        expectedSupersededPick = expectedSupersededRestorePick,
                        reconcileKind = DeferredSessionReconcileKind.Restore,
                        mutationSeq = ctx.seq,
                        expectedLocalMutationSeq = committedRestoreLocalMutSeq,
                    )
                }
                if (shouldReloadLauncher != null) {
                    selectLauncher(
                        launcherName = shouldReloadLauncher,
                        refresh = false,
                        expectedHubGen = ctx.hubGen,
                        expectedScope = SpatialModelsScopeToken(ctx.manager, ctx.effectiveManager, session.key),
                        emitConflictOnMismatch = false,
                        expectedModelsLoadSeq = committedModelsLoadSeq,
                    )
                }
            }
        }
    }

    fun saveModelRole(
        existingId: String?,
        draft: SpatialModelRoleDraft,
        expectedHubGen: Long? = null,
        expectedScope: SpatialModelsScopeToken? = null,
    ) {
        val (currentView, scopeOk) = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            val activeSession = st.activeAssistantSession
            val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
            val ok = st.assistantModels.loaded &&
                st.assistantModels.loadedManager == activeMgr &&
                st.assistantModels.loadedSessionKey == activeSession?.key &&
                matchesExpectedScopeLocked(st, expectedScope)
            st.assistantModels.rolesView to ok
        }
        if (!scopeOk) {
            emitValidationError(expectedHubGen, SpatialAssistantModelsErrorKind.Conflict)
            return
        }
        if (currentView == null) {
            emitValidationError(expectedHubGen, SpatialAssistantModelsErrorKind.RolesUnavailable)
            return
        }
        val validated = SpatialAssistantModelsModel.validateRoleDraft(currentView, existingId, draft)
        if (validated is ModelRoleDraftValidation.Invalid) {
            emitValidationError(expectedHubGen, validated.error)
            return
        }
        val valid = validated as ModelRoleDraftValidation.Valid

        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val activeSession = st.activeAssistantSession
                val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
                when {
                    !st.assistantModels.loaded ||
                        st.assistantModels.loadedManager != activeMgr ||
                        st.assistantModels.loadedSessionKey != activeSession?.key ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantModelsErrorKind.Conflict
                    st.assistantModels.rolesForbidden -> SpatialAssistantModelsErrorKind.Forbidden
                    !st.assistantModels.rolesSupported || st.assistantModels.rolesView == null ->
                        SpatialAssistantModelsErrorKind.RolesUnavailable
                    st.assistantModels.rolesView.revision != valid.input.revision ->
                        SpatialAssistantModelsErrorKind.Conflict
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    val prevEpoch = rolesWriteEpochs[ctx.effectiveManager] ?: 0L
                    val nextEpoch = bumpRolesEpochLocked(ctx.effectiveManager)
                    state.update { cur ->
                        if (!matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)) {
                            return@update cur.copy(assistantModels = cur.assistantModels.copy(busy = false))
                        }
                        if (loadedRolesEpoch == prevEpoch) loadedRolesEpoch = nextEpoch
                        val prev = cur.assistantModels.rolesView ?: ModelRolesView()
                        val mutable = prev.roles.toMutableMap()
                        val prevId = valid.input.previousId
                        if (prevId != null && prevId != valid.id) {
                            mutable.remove(prevId)
                        }
                        val isSys = valid.id == SUPERVISE_ROLE
                        val oldRole = mutable[valid.id]
                        mutable[valid.id] = ModelRole(
                            tier = valid.input.tier,
                            builtIn = oldRole?.builtIn == true || isSys,
                            inherit = isSys && valid.input.inherit,
                            roleKind = if (isSys) "system" else "worker",
                            resolved = if (isSys && valid.input.inherit) {
                                ResolvedBinding(provider = "claude", model = "claude-opus-4-6", effort = "high")
                            } else {
                                ResolvedBinding(
                                    provider = valid.input.tier.launcher,
                                    model = valid.input.tier.model,
                                    effort = valid.input.tier.effort,
                                )
                            },
                        )
                        val nextDefault = when {
                            valid.input.default == true -> valid.id
                            valid.input.default == false && prev.defaultRole == valid.id -> null
                            prevId != null && prev.defaultRole == prevId -> valid.id
                            else -> prev.defaultRole
                        }
                        val updatedView = prev.copy(
                            revision = prev.revision + 1L,
                            roles = mutable,
                            defaultRole = nextDefault,
                            effectiveDefaultRole = nextDefault ?: "",
                        )
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                rolesView = updatedView,
                                feedbackKind = SpatialAssistantModelsNoticeKind.RoleSaved,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
                return@launchMutation
            }

            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.RolesUnavailable, null)
                return@launchMutation
            }
            val saveResult = try {
                api.saveModelRole(valid.id, valid.input)
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val directRestriction = classifyDirectRolesRestriction(e)
                if (directRestriction != null) {
                    applyDirectRolesRestriction(ctx, directRestriction)
                    return@launchMutation
                }
                throw e
            }
            when (saveResult) {
                is ModelRoleSave.Saved -> {
                    var shouldReconcileRoles = false
                    synchronized(hubStorageLock) {
                        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                        val prevEpoch = rolesWriteEpochs[ctx.effectiveManager] ?: 0L
                        val nextEpoch = bumpRolesEpochLocked(ctx.effectiveManager)
                        lastCommittedRolesRevision[ctx.effectiveManager] = maxOf(
                            lastCommittedRolesRevision[ctx.effectiveManager] ?: Long.MIN_VALUE,
                            saveResult.view.revision,
                        )
                        val snapshotAdvanced = rolesSnapshotVersion != ctx.startRolesSnapshotVersion
                        state.update { cur ->
                            if (!matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)) {
                                // R31-P2-11: If same-owner rediscovery rotated epoch while this concrete owner is STILL
                                // active and displayed, mark roles stale and refresh (never interrupt a switch to manager B)!
                                val activeMgrNow = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager)
                                if (cur.assistantModels.loaded &&
                                    cur.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                                    (activeMgrNow == ctx.manager || activeMgrNow == ctx.effectiveManager)
                                ) {
                                    loadedRolesEpoch = -1L
                                    shouldReconcileRoles = true
                                }
                                return@update cur.copy(assistantModels = cur.assistantModels.copy(busy = false))
                            }
                            // R18-P2-11: Fence delayed same-manager role save against intervening snapshots or newer revisions!
                            val curRev = cur.assistantModels.rolesView?.revision
                            val staleRevision = curRev != null && saveResult.view.revision < curRev
                            if (snapshotAdvanced || staleRevision) {
                                loadedRolesEpoch = -1L
                                if (!hasInFlightRefresh) shouldReconcileRoles = true
                                return@update cur.copy(
                                    assistantModels = cur.assistantModels.copy(
                                        busy = false,
                                        feedbackKind = SpatialAssistantModelsNoticeKind.RoleSaved,
                                        feedbackErrorKind = null,
                                        feedbackDetail = null,
                                        feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                                    ),
                                )
                            }
                            if (loadedRolesEpoch == prevEpoch) loadedRolesEpoch = nextEpoch
                            rolesSnapshotVersion++
                            if (ctx.rolesDispatchSeq > 0L) {
                                rolesCommittedFetchStartSeq[ctx.effectiveManager] = maxOf(
                                    rolesCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L,
                                    ctx.rolesDispatchSeq,
                                )
                            }
                            cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    rolesView = saveResult.view,
                                    rolesSupported = true,
                                    rolesForbidden = false,
                                    feedbackKind = SpatialAssistantModelsNoticeKind.RoleSaved,
                                    feedbackErrorKind = null,
                                    feedbackDetail = null,
                                    feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                                ),
                            )
                        }
                    }
                    if (shouldReconcileRoles) {
                        refresh(expectedHubGen = ctx.hubGen, preserveErrorFeedback = true)
                    }
                }
                ModelRoleSave.Conflict -> {
                    finishErrorAndRefreshRoles(ctx, SpatialAssistantModelsErrorKind.Conflict, null)
                }
            }
        }
    }

    fun deleteModelRole(
        roleId: String,
        expectedHubGen: Long? = null,
        expectedScope: SpatialModelsScopeToken? = null,
        expectedRevision: Long? = null,
    ) {
        val cleanId = roleId.trim()
        if (cleanId.isEmpty() || cleanId == SUPERVISE_ROLE) {
            emitValidationError(expectedHubGen, SpatialAssistantModelsErrorKind.SystemRoleConstraint)
            return
        }
        val capturedRevision = expectedRevision ?: synchronized(hubStorageLock) {
            state.value.assistantModels.rolesView?.revision
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val activeSession = st.activeAssistantSession
                val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
                val view = st.assistantModels.rolesView
                val target = view?.roles?.get(cleanId)
                when {
                    !st.assistantModels.loaded ||
                        st.assistantModels.loadedManager != activeMgr ||
                        st.assistantModels.loadedSessionKey != activeSession?.key ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantModelsErrorKind.Conflict
                    st.assistantModels.rolesForbidden -> SpatialAssistantModelsErrorKind.Forbidden
                    !st.assistantModels.rolesSupported || view == null ->
                        SpatialAssistantModelsErrorKind.RolesUnavailable
                    // P1-2 / R24-P1-5: Reject stale delete confirmations after a refresh replaced the role / bumped revision!
                    (capturedRevision != null && view.revision != capturedRevision) || target == null ->
                        SpatialAssistantModelsErrorKind.Conflict
                    target.isSystem(cleanId) -> SpatialAssistantModelsErrorKind.SystemRoleConstraint
                    else -> null
                }
            },
        ) { ctx ->
            // P1-4: Read ONLY the immutable rolesView captured atomically under hubStorageLock at launch time!
            val currentView = (ctx.startModelsState ?: state.value.assistantModels).rolesView ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.RolesUnavailable, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    val prevEpoch = rolesWriteEpochs[ctx.effectiveManager] ?: 0L
                    val nextEpoch = bumpRolesEpochLocked(ctx.effectiveManager)
                    state.update { cur ->
                        if (!matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)) {
                            return@update cur.copy(assistantModels = cur.assistantModels.copy(busy = false))
                        }
                        if (loadedRolesEpoch == prevEpoch) loadedRolesEpoch = nextEpoch
                        val prev = cur.assistantModels.rolesView ?: return@update cur
                        val nextRoles = prev.roles - cleanId
                        val nextDefault = if (prev.defaultRole == cleanId) null else prev.defaultRole
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                rolesView = prev.copy(
                                    revision = prev.revision + 1L,
                                    roles = nextRoles,
                                    defaultRole = nextDefault,
                                    effectiveDefaultRole = nextDefault ?: "",
                                ),
                                feedbackKind = SpatialAssistantModelsNoticeKind.RoleDeleted,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.RolesUnavailable, null)
                return@launchMutation
            }
            val deleteResult = try {
                api.deleteModelRole(cleanId, currentView.revision)
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val directRestriction = classifyDirectRolesRestriction(e)
                if (directRestriction != null) {
                    applyDirectRolesRestriction(ctx, directRestriction)
                    return@launchMutation
                }
                throw e
            }
            when (deleteResult) {
                is ModelRoleSave.Saved -> {
                    var shouldReconcileRoles = false
                    synchronized(hubStorageLock) {
                        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                        val prevEpoch = rolesWriteEpochs[ctx.effectiveManager] ?: 0L
                        val nextEpoch = bumpRolesEpochLocked(ctx.effectiveManager)
                        lastCommittedRolesRevision[ctx.effectiveManager] = maxOf(
                            lastCommittedRolesRevision[ctx.effectiveManager] ?: Long.MIN_VALUE,
                            deleteResult.view.revision,
                        )
                        val snapshotAdvanced = rolesSnapshotVersion != ctx.startRolesSnapshotVersion
                        state.update { cur ->
                            if (!matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)) {
                                // R31-P2-11: If same-owner rediscovery rotated epoch while this concrete owner is STILL
                                // active and displayed, mark roles stale and refresh (never interrupt a switch to manager B)!
                                val activeMgrNow = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager)
                                if (cur.assistantModels.loaded &&
                                    cur.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                                    (activeMgrNow == ctx.manager || activeMgrNow == ctx.effectiveManager)
                                ) {
                                    loadedRolesEpoch = -1L
                                    shouldReconcileRoles = true
                                }
                                return@update cur.copy(assistantModels = cur.assistantModels.copy(busy = false))
                            }
                            // R18-P2-11: Fence delayed same-manager role delete against intervening snapshots or newer revisions!
                            val curRev = cur.assistantModels.rolesView?.revision
                            val staleRevision = curRev != null && deleteResult.view.revision < curRev
                            if (snapshotAdvanced || staleRevision) {
                                loadedRolesEpoch = -1L
                                if (!hasInFlightRefresh) shouldReconcileRoles = true
                                return@update cur.copy(
                                    assistantModels = cur.assistantModels.copy(
                                        busy = false,
                                        feedbackKind = SpatialAssistantModelsNoticeKind.RoleDeleted,
                                        feedbackErrorKind = null,
                                        feedbackDetail = null,
                                        feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                                    ),
                                )
                            }
                            if (loadedRolesEpoch == prevEpoch) loadedRolesEpoch = nextEpoch
                            rolesSnapshotVersion++
                            if (ctx.rolesDispatchSeq > 0L) {
                                rolesCommittedFetchStartSeq[ctx.effectiveManager] = maxOf(
                                    rolesCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L,
                                    ctx.rolesDispatchSeq,
                                )
                            }
                            cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    rolesView = deleteResult.view,
                                    feedbackKind = SpatialAssistantModelsNoticeKind.RoleDeleted,
                                    feedbackErrorKind = null,
                                    feedbackDetail = null,
                                    feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                                ),
                            )
                        }
                    }
                    if (shouldReconcileRoles) {
                        refresh(expectedHubGen = ctx.hubGen, preserveErrorFeedback = true)
                    }
                }
                ModelRoleSave.Conflict -> {
                    finishErrorAndRefreshRoles(ctx, SpatialAssistantModelsErrorKind.Conflict, null)
                }
            }
        }
    }

    fun probeReadiness(
        expectedHubGen: Long? = null,
        expectedScope: SpatialModelsScopeToken? = null,
    ) {
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            if (st.assistantModels.readinessProbing) return
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
            // P1-2 / P1-4: Fence readiness probe against stale scope, cross-manager/session, or obsolete default!
            if (!st.assistantModels.loaded ||
                st.assistantModels.loadedManager != manager ||
                st.assistantModels.loadedSessionKey != activeSession?.key ||
                !matchesExpectedScopeLocked(st, expectedScope) ||
                isObsoleteDefaultManagerLocked(st)
            ) {
                emitValidationErrorLocked(SpatialAssistantModelsErrorKind.Conflict)
                return
            }
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            // R24-P1-5: Enforce readiness permissions & support at enqueue as well as pre-dispatch!
            if (st.assistantModels.readinessForbidden) {
                emitValidationErrorLocked(SpatialAssistantModelsErrorKind.Forbidden)
                return
            }
            if (!demoMode && (AssistantReadinessFeature !in st.hubFeatures || !st.assistantModels.readinessSupported)) {
                emitValidationErrorLocked(SpatialAssistantModelsErrorKind.ReadinessUnavailable)
                return
            }
            if (!demoMode && AssistantReadinessFeature !in st.hubFeatures) {
                emitValidationErrorLocked(SpatialAssistantModelsErrorKind.ReadinessUnavailable)
                return
            }
            val scope = activeScopeLocked() ?: defaultScope
            val effectiveManager = manager ?: st.assistantModels.loadedPinnedManager
            val api = if (demoMode) null else resolveApiLocked(hubGen, effectiveManager)
            probeSeq++
            val seq = probeSeq
            probeJob?.cancel()
            state.update { cur ->
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        readinessProbing = true,
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
            val isDefaultMgr = manager == null ||
                (defaultManagerDiscovery.hasObservedLocked(hubGen) &&
                    effectiveManager == defaultManagerDiscovery.observedManagerLocked(hubGen))
            // R18-P2-13: Seed observed session modelPick under hubStorageLock so subsequent WS changes bump seq!
            seedSessionModelPickLocked(activeSession)
            val startPickSeq = activeSession?.key?.let(sessionModelPickEventSeqLocked) ?: 0L
            RequestContext(
                hubGen = hubGen,
                seq = seq,
                scope = scope,
                demoMode = demoMode,
                manager = manager,
                effectiveManager = effectiveManager,
                activeSession = activeSession,
                isMainSession = isMainAssistantSession(st, activeSession),
                machineId = resolveOwnedMachineId(st, activeSession, effectiveManager, isDefaultMgr),
                hubFeatures = st.hubFeatures,
                api = api,
                startPinnedManagerEpoch = if (manager == null) st.assistantModels.loadedPinnedManagerEpoch else 0L,
                startRolesSnapshotVersion = rolesSnapshotVersion,
                startReadinessSnapshotVersion = readinessSnapshotVersion,
                startLauncherRestrictedVersion = launcherRestrictedVersions[effectiveManager to st.assistantModels.loadedMachineId] ?: 0L,
                startLastGoodRestrictedVersion = activeSession?.key?.let { lastGoodRestrictedVersions[effectiveManager to it] ?: 0L } ?: 0L,
                startLoadedMachineId = st.assistantModels.loadedMachineId,
                startSessionModelPickSeq = startPickSeq,
                startSessionModelPick = activeSession?.modelPick,
                startModelsState = st.assistantModels,
                startFeedbackNonce = st.assistantModels.feedbackNonce,
            )
        }

        val job = ctx.scope.launch {
            if (ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentProbeLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        val prev = cur.assistantModels.readiness ?: AssistantReadiness()
                        val updated = prev.copy(
                            probe = ReadinessProbe(
                                ok = true,
                                agent = prev.launcher.ifBlank { "claude" },
                                model = cur.activeAssistantSession?.modelPick?.model
                                    ?: cur.activeAssistantSession?.model
                                    ?: "claude-opus-4-6",
                                answer = "ok",
                                millis = 520L,
                            ),
                            checkedAt = nowIsoProvider(),
                        )
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                readinessProbing = false,
                                readiness = updated,
                                readinessSupported = true,
                                feedbackKind = SpatialAssistantModelsNoticeKind.ReadinessProbed,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
                return@launch
            }

            val api = ctx.api
            if (api == null) {
                finishProbeError(ctx, SpatialAssistantModelsErrorKind.ReadinessUnavailable, null)
                return@launch
            }
            // R23-P1-6 / R24-P1-5 / R33-P2-3: Revalidate ownership & reserve dispatch-time readiness snapshot/seq atomically!
            val dispatchedProbeCtx = synchronized(hubStorageLock) {
                if (!isCurrentProbeLocked(ctx.hubGen, ctx.seq)) return@synchronized null
                val cur = state.value
                val ownershipValid = !isObsoleteDefaultManagerLocked(cur) &&
                    matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val probeErr: SpatialAssistantModelsErrorKind? = when {
                    !ownershipValid -> SpatialAssistantModelsErrorKind.Conflict
                    cur.assistantModels.readinessForbidden -> SpatialAssistantModelsErrorKind.Forbidden
                    AssistantReadinessFeature !in cur.hubFeatures || !cur.assistantModels.readinessSupported ->
                        SpatialAssistantModelsErrorKind.ReadinessUnavailable
                    else -> null
                }
                if (probeErr != null) {
                    val stillViewingSameScope = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager) == ctx.manager &&
                        cur.activeAssistantSession?.key == ctx.activeSession?.key
                    state.update { s ->
                        s.copy(
                            assistantModels = s.assistantModels.copy(
                                readinessProbing = false,
                                feedbackKind = if (stillViewingSameScope) null else s.assistantModels.feedbackKind,
                                feedbackErrorKind = if (stillViewingSameScope) probeErr else s.assistantModels.feedbackErrorKind,
                                feedbackDetail = if (stillViewingSameScope) null else s.assistantModels.feedbackDetail,
                                feedbackNonce = if (stillViewingSameScope) s.assistantModels.feedbackNonce + 1L else s.assistantModels.feedbackNonce,
                            ),
                        )
                    }
                    null
                } else {
                    ctx.copy(
                        startReadinessSnapshotVersion = readinessSnapshotVersion,
                        readinessDispatchSeq = ++readinessFetchStartSeq,
                    )
                }
            } ?: return@launch
            try {
                val probed = api.readiness(probe = true)
                var shouldReconcileReadiness = false
                synchronized(hubStorageLock) {
                    if (!isCurrentProbeLocked(dispatchedProbeCtx.hubGen, dispatchedProbeCtx.seq)) return@synchronized
                    val prevEpoch = readinessWriteEpochs[dispatchedProbeCtx.effectiveManager] ?: 0L
                    val nextEpoch = bumpReadinessEpochLocked(dispatchedProbeCtx.effectiveManager)
                    val readinessSnapshotAdvanced = readinessSnapshotVersion != dispatchedProbeCtx.startReadinessSnapshotVersion
                    state.update { cur ->
                        if (!matchesManagerAndActiveLocked(cur, dispatchedProbeCtx.manager, dispatchedProbeCtx.effectiveManager, dispatchedProbeCtx.startPinnedManagerEpoch)) {
                            // R31-P2-11: If same-owner rediscovery rotated epoch while this concrete owner is STILL
                            // active and displayed, mark readiness stale and refresh!
                            val activeMgrNow = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager)
                            if (cur.assistantModels.loaded &&
                                cur.assistantModels.loadedPinnedManager == dispatchedProbeCtx.effectiveManager &&
                                (activeMgrNow == dispatchedProbeCtx.manager || activeMgrNow == dispatchedProbeCtx.effectiveManager)
                            ) {
                                loadedReadinessEpoch = -1L
                                shouldReconcileReadiness = true
                            }
                            return@update cur.copy(assistantModels = cur.assistantModels.copy(readinessProbing = false))
                        }
                        // R21-P2-4: Never overwrite a newer authoritative Forbidden/Unsupported readiness snapshot
                        // with an older probe result! Reconcile via follow-up refresh instead!
                        if (readinessSnapshotAdvanced) {
                            loadedReadinessEpoch = -1L
                            if (!hasInFlightRefresh) shouldReconcileReadiness = true
                            return@update cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    readinessProbing = false,
                                ),
                            )
                        }
                        if (loadedReadinessEpoch == prevEpoch) loadedReadinessEpoch = nextEpoch
                        readinessSnapshotVersion++
                        if (dispatchedProbeCtx.readinessDispatchSeq > 0L) {
                            readinessCommittedFetchStartSeq[dispatchedProbeCtx.effectiveManager] = maxOf(
                                readinessCommittedFetchStartSeq[dispatchedProbeCtx.effectiveManager] ?: 0L,
                                dispatchedProbeCtx.readinessDispatchSeq,
                            )
                        }
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                readinessProbing = false,
                                readiness = probed,
                                readinessSupported = true,
                                readinessForbidden = false,
                                feedbackKind = SpatialAssistantModelsNoticeKind.ReadinessProbed,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
                if (shouldReconcileReadiness) {
                    refresh(expectedHubGen = dispatchedProbeCtx.hubGen, preserveErrorFeedback = true)
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (kind, detail) = SpatialAssistantModelsModel.classifyError(e)
                val mapped = if (kind == SpatialAssistantModelsErrorKind.NotSupported) {
                    SpatialAssistantModelsErrorKind.ReadinessUnavailable
                } else {
                    kind
                }
                finishProbeError(dispatchedProbeCtx, mapped, detail)
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentProbeLocked(ctx.hubGen, ctx.seq)) {
                probeJob = job
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (probeJob === job) {
                    probeJob = null
                    if (isCurrentProbeLocked(ctx.hubGen, ctx.seq) && state.value.assistantModels.readinessProbing) {
                        state.update { cur ->
                            cur.copy(assistantModels = cur.assistantModels.copy(readinessProbing = false))
                        }
                    }
                }
            }
        }
    }

    fun setReadinessDismissed(
        dismissed: Boolean,
        expectedHubGen: Long? = null,
        expectedScope: SpatialModelsScopeToken? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val demo = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
                val activeSession = st.activeAssistantSession
                val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
                when {
                    // P1-4: Fence readiness dismiss against stale scope / cross-manager / cross-session transitions!
                    !st.assistantModels.loaded ||
                        st.assistantModels.loadedManager != activeMgr ||
                        st.assistantModels.loadedSessionKey != activeSession?.key ||
                        !matchesExpectedScopeLocked(st, expectedScope) ->
                        SpatialAssistantModelsErrorKind.Conflict
                    st.assistantModels.readinessForbidden -> SpatialAssistantModelsErrorKind.Forbidden
                    !demo && (AssistantReadinessFeature !in st.hubFeatures || !st.assistantModels.readinessSupported || st.assistantModels.readiness == null) ->
                        SpatialAssistantModelsErrorKind.ReadinessUnavailable
                    else -> null
                }
            },
        ) { ctx ->
            val notice = if (dismissed) {
                SpatialAssistantModelsNoticeKind.ReadinessDismissed
            } else {
                SpatialAssistantModelsNoticeKind.ReadinessRestored
            }
            if (!ctx.demoMode) {
                val api = ctx.api ?: run {
                    finishError(ctx, SpatialAssistantModelsErrorKind.ReadinessUnavailable, null)
                    return@launchMutation
                }
                try {
                    api.dismissReadiness(dismissed)
                } catch (ce: CancellationException) {
                    throw ce
                } catch (e: Throwable) {
                    // R28-P2-8: Evict cached readiness & mark Forbidden/Unsupported on direct dismissal restriction!
                    val directRestriction = classifyDirectReadinessRestriction(e)
                    if (directRestriction != null) {
                        applyDirectReadinessRestriction(ctx, directRestriction)
                        return@launchMutation
                    }
                    throw e
                }
            }
            var shouldReconcileReadiness = false
            synchronized(hubStorageLock) {
                if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                val prevEpoch = readinessWriteEpochs[ctx.effectiveManager] ?: 0L
                val nextEpoch = bumpReadinessEpochLocked(ctx.effectiveManager)
                state.update { cur ->
                    if (!matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)) {
                        // R31-P2-11: If same-owner rediscovery rotated epoch while this concrete owner is STILL
                        // active and displayed, mark readiness stale and refresh!
                        val activeMgrNow = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager)
                        if (cur.assistantModels.loaded &&
                            cur.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                            (activeMgrNow == ctx.manager || activeMgrNow == ctx.effectiveManager)
                        ) {
                            loadedReadinessEpoch = -1L
                            shouldReconcileReadiness = true
                        }
                        return@update cur.copy(assistantModels = cur.assistantModels.copy(busy = false))
                    }
                    if (loadedReadinessEpoch == prevEpoch) loadedReadinessEpoch = nextEpoch
                    readinessSnapshotVersion++
                    if (ctx.readinessDispatchSeq > 0L) {
                        readinessCommittedFetchStartSeq[ctx.effectiveManager] = maxOf(
                            readinessCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L,
                            ctx.readinessDispatchSeq,
                        )
                    }
                    cur.copy(
                        assistantModels = cur.assistantModels.copy(
                            busy = false,
                            readiness = cur.assistantModels.readiness?.copy(dismissed = dismissed),
                            feedbackKind = notice,
                            feedbackErrorKind = null,
                            feedbackDetail = null,
                            feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                        ),
                    )
                }
            }
            if (shouldReconcileReadiness) {
                refresh(expectedHubGen = ctx.hubGen, preserveErrorFeedback = true)
            }
        }
    }

    private fun launchMutation(
        expectedHubGen: Long?,
        precondition: (SpatialUiState) -> SpatialAssistantModelsErrorKind?,
        markSwitchSubmitting: Boolean = false,
        sessionScoped: Boolean = false,
        preDispatchCheckLocked: ((SpatialUiState, RequestContext) -> SpatialAssistantModelsErrorKind?)? = null,
        block: suspend (RequestContext) -> Unit,
    ) {
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            if (st.assistantModels.busy) return
            if (isObsoleteDefaultManagerLocked(st)) {
                emitValidationErrorLocked(SpatialAssistantModelsErrorKind.Conflict)
                return
            }
            val preconditionError = precondition(st)
            if (preconditionError != null) {
                emitValidationErrorLocked(preconditionError)
                return
            }
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            val scope = activeScopeLocked() ?: defaultScope
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
            val effectiveManager = manager ?: st.assistantModels.loadedPinnedManager
            val isDefaultMgr = manager == null ||
                (defaultManagerDiscovery.hasObservedLocked(hubGen) &&
                    effectiveManager == defaultManagerDiscovery.observedManagerLocked(hubGen))
            // R19-P2-4: Block session/machine-dependent mutations (including pendingSwitch confirmation!)
            // whenever the active session's computer contradicts live roster ownership!
            if (sessionScoped && !demoMode && isActiveSessionMachineContradictedLocked(st, effectiveManager, isDefaultMgr)) {
                emitValidationErrorLocked(SpatialAssistantModelsErrorKind.Conflict)
                return
            }
            val api = if (demoMode) null else resolveApiLocked(hubGen, effectiveManager)
            mutationSeq++
            val seq = mutationSeq
            mutationJob?.cancel()
            state.update { cur ->
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        busy = true,
                        switchSubmitting = markSwitchSubmitting,
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
            // R18-P2-13 / R19-P2-8: Sync observed session modelPick under hubStorageLock so subsequent WS changes bump seq!
            seedSessionModelPickLocked(activeSession)
            val startPickSeq = activeSession?.key?.let(sessionModelPickEventSeqLocked) ?: 0L
            RequestContext(
                hubGen = hubGen,
                seq = seq,
                scope = scope,
                demoMode = demoMode,
                manager = manager,
                effectiveManager = effectiveManager,
                activeSession = activeSession,
                isMainSession = isMainAssistantSession(st, activeSession),
                machineId = resolveOwnedMachineId(st, activeSession, effectiveManager, isDefaultMgr),
                hubFeatures = st.hubFeatures,
                api = api,
                startPinnedManagerEpoch = if (manager == null) st.assistantModels.loadedPinnedManagerEpoch else 0L,
                startRolesSnapshotVersion = rolesSnapshotVersion,
                startReadinessSnapshotVersion = readinessSnapshotVersion,
                startLauncherRestrictedVersion = launcherRestrictedVersions[effectiveManager to st.assistantModels.loadedMachineId] ?: 0L,
                startLastGoodRestrictedVersion = activeSession?.key?.let { lastGoodRestrictedVersions[effectiveManager to it] ?: 0L } ?: 0L,
                startLoadedMachineId = st.assistantModels.loadedMachineId,
                startSessionModelPickSeq = startPickSeq,
                startSessionModelPick = activeSession?.modelPick,
                startModelsState = st.assistantModels,
                startFeedbackNonce = st.assistantModels.feedbackNonce,
            )
        }

        val job = ctx.scope.launch {
            // R22-P2-1 / R23-P1-6 / R24-P1-5 / R33-P2-3: Revalidate fence, scope, permissions/support AND reserve
            // dispatch-time causal seqs + snapshot versions atomically before invoking block!
            val dispatchedCtx = if (!ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized null
                    val cur = state.value
                    val preErr = if (sessionScoped) {
                        val isDefaultNow = ctx.manager == null || (
                            !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) &&
                                defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) &&
                                ctx.effectiveManager == defaultManagerDiscovery.observedManagerLocked(ctx.hubGen)
                            )
                        val contradicted = isActiveSessionMachineContradictedLocked(cur, ctx.effectiveManager, isDefaultNow)
                        val scopeStillMatches = matchesSessionAndActiveLocked(
                            cur,
                            ctx.manager,
                            ctx.effectiveManager,
                            ctx.activeSession?.key,
                            ctx.startPinnedManagerEpoch,
                        )
                        if (!contradicted && scopeStillMatches) {
                            precondition(cur) ?: preDispatchCheckLocked?.invoke(cur, ctx)
                        } else {
                            SpatialAssistantModelsErrorKind.Conflict
                        }
                    } else {
                        val ownershipValid = !isObsoleteDefaultManagerLocked(cur) &&
                            matchesManagerAndActiveLocked(
                                cur,
                                ctx.manager,
                                ctx.effectiveManager,
                                ctx.startPinnedManagerEpoch,
                                allowUnloaded = true,
                            )
                        if (ownershipValid) {
                            precondition(cur) ?: preDispatchCheckLocked?.invoke(cur, ctx)
                        } else {
                            SpatialAssistantModelsErrorKind.Conflict
                        }
                    }
                    if (preErr != null) {
                        val stillViewingSameScope = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager) == ctx.manager &&
                            cur.activeAssistantSession?.key == ctx.activeSession?.key
                        state.update { s ->
                            s.copy(
                                assistantModels = s.assistantModels.copy(
                                    busy = false,
                                    switchSubmitting = false,
                                    feedbackKind = if (stillViewingSameScope) null else s.assistantModels.feedbackKind,
                                    feedbackErrorKind = if (stillViewingSameScope) preErr else s.assistantModels.feedbackErrorKind,
                                    feedbackDetail = if (stillViewingSameScope) null else s.assistantModels.feedbackDetail,
                                    feedbackNonce = if (stillViewingSameScope) s.assistantModels.feedbackNonce + 1L else s.assistantModels.feedbackNonce,
                                ),
                            )
                        }
                        null
                    } else {
                        ctx.copy(
                            startRolesSnapshotVersion = rolesSnapshotVersion,
                            startReadinessSnapshotVersion = readinessSnapshotVersion,
                            startLastGoodSnapshotVersion = ctx.activeSession?.key?.let {
                                lastGoodSnapshotVersions[ctx.effectiveManager to it] ?: 0L
                            } ?: 0L,
                            rolesDispatchSeq = if (!sessionScoped) ++rolesFetchStartSeq else 0L,
                            readinessDispatchSeq = if (!sessionScoped) ++readinessFetchStartSeq else 0L,
                            lastGoodDispatchSeq = if (sessionScoped) ++lastGoodFetchStartSeq else 0L,
                        )
                    }
                } ?: return@launch
            } else {
                ctx
            }
            try {
                block(dispatchedCtx)
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (kind, detail) = SpatialAssistantModelsModel.classifyError(e)
                finishError(dispatchedCtx, kind, detail, sessionScoped = sessionScoped)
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
                    if (isCurrentMutationLocked(ctx.hubGen, ctx.seq) &&
                        (state.value.assistantModels.busy || state.value.assistantModels.switchSubmitting)
                    ) {
                        state.update { cur ->
                            cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    switchSubmitting = false,
                                ),
                            )
                        }
                    }
                }
            }
        }
    }

    private suspend fun applySessionModelPickAndFinish(
        ctx: RequestContext,
        sessionKey: SessionKey,
        updatedPick: ModelPick?,
        notice: SpatialAssistantModelsNoticeKind,
    ) {
        var shouldReconcileLivePick = false
        var shouldReconcileRotatedOwner = false
        var shouldRefreshAfterRotatedPick = false
        var reconcileEpochForSession = ctx.startPinnedManagerEpoch
        var rotatedBeforeImageGuard: ExpectedSupersededPick? = null
        var committedPickLocalMutSeq: Long? = null
        val (reloadLauncher, committedModelsLoadSeq) = synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            retryablePendingSwitches.remove(Triple(ctx.manager, ctx.effectiveManager, sessionKey))
            // R25-P2-2 / R34-P2-8: A successful replacement model pick / pin / demo clear supersedes ALL prior clear tokens!
            supersedePendingClearsForSessionLocked(ctx.effectiveManager, sessionKey)
            val pickedLauncher = updatedPick?.launcher?.takeIf(String::isNotBlank)
            var reloadTarget: String? = null
            state.update { cur ->
                val activeSession = cur.activeAssistantSession
                val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
                // P2-1 / P2-14: Only update panel fields when active + loaded scope AND discovered default owner match!
                val sessionOwnerMatches = matchesSessionOwnerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val panelMatches = sessionOwnerMatches &&
                    cur.assistantModels.loaded &&
                    cur.assistantModels.loadedManager == ctx.manager &&
                    cur.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                    cur.assistantModels.loadedSessionKey == sessionKey &&
                    activeMgr == ctx.manager &&
                    activeSession?.key == sessionKey
                // R18-P2-13: Do NOT overwrite newer live SessionsEvent/SessionRowEvent modelPick with a delayed response!
                val liveSessionRow = cur.sessions.firstOrNull {
                    it.key == sessionKey && SpatialAssistantModelsModel.normalizeManager(it.manager) == ctx.manager
                }
                val livePickSeqAdvanced = sessionModelPickEventSeqLocked(sessionKey) != ctx.startSessionModelPickSeq
                val livePickChanged = liveSessionRow != null && liveSessionRow.modelPick != ctx.startSessionModelPick
                val livePickSuperseded = (livePickSeqAdvanced || livePickChanged) &&
                    liveSessionRow?.modelPick != updatedPick
                if (livePickSuperseded) {
                    shouldReconcileLivePick = true
                }
                // R39-P2-12: Attach a nullable-safe before-image guard on ordinary pick/pin commits too when the hub's
                // kept row has not yet caught up, so a full HTTP snapshot started right after commit cannot revert a
                // confirmed pin/pick back to the old before-image!
                val pickBeforeImageGuard = if (!ctx.demoMode &&
                    !livePickSuperseded &&
                    !livePickSeqAdvanced &&
                    liveSessionRow?.modelPick == ctx.startSessionModelPick &&
                    ctx.startSessionModelPick != updatedPick
                ) {
                    ExpectedSupersededPick(ctx.startSessionModelPick)
                } else {
                    null
                }
                // P2-5 / R19-P2-8 / R22-P2-2 / R23-P2-3 / R39-P2-12 / R43-P2-20: Only record concrete-owner + epoch
                // overlay when matching live row still belongs to ctx.manager, and capture originating local mut seq!
                val updatedSessions = if (sessionOwnerMatches && !livePickSuperseded && liveSessionRow != null) {
                    val guardRecorder = recordCommittedSessionModelPickWithGuardLocked
                    if (guardRecorder != null) {
                        guardRecorder(
                            sessionKey,
                            ctx.manager,
                            updatedPick,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                            pickBeforeImageGuard,
                        )
                    } else {
                        recordCommittedSessionModelPickLocked(
                            sessionKey,
                            ctx.manager,
                            updatedPick,
                            ctx.effectiveManager,
                            ctx.startPinnedManagerEpoch,
                        )
                    }
                    committedPickLocalMutSeq = sessionLocalMutationSeqLocked?.invoke(sessionKey)
                    cur.sessions.map { s ->
                        if (s.key == sessionKey &&
                            SpatialAssistantModelsModel.normalizeManager(s.manager) == ctx.manager
                        ) {
                            s.copy(modelPick = updatedPick)
                        } else {
                            s
                        }
                    }
                } else {
                    committedPickLocalMutSeq = sessionLocalMutationSeqLocked?.invoke(sessionKey)
                    cur.sessions
                }
                if (!panelMatches) {
                    // R31-P2-10 / R32-P2-7: When a default-manager model pick or pin completes after same-owner
                    // rediscovery rotated the epoch (or while default ownership is currently unresolved!), reconcile
                    // under the verified epoch immediately or queue reconciliation until ownership is re-verified!
                    if (!ctx.demoMode && !sessionOwnerMatches && ctx.manager == null && liveSessionRow != null) {
                        val invalidatedNow = defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
                        val observedNow = defaultManagerDiscovery.hasObservedLocked(ctx.hubGen)
                        if (!invalidatedNow &&
                            observedNow &&
                            defaultManagerDiscovery.observedManagerLocked(ctx.hubGen) == ctx.effectiveManager
                        ) {
                            reconcileEpochForSession = defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
                            shouldReconcileRotatedOwner = true
                            rotatedBeforeImageGuard = pickBeforeImageGuard
                            shouldRefreshAfterRotatedPick = cur.assistantModels.loaded &&
                                cur.assistantModels.loadedManager == null &&
                                cur.assistantModels.loadedPinnedManager == ctx.effectiveManager &&
                                cur.assistantModels.loadedSessionKey == sessionKey
                        } else if (invalidatedNow || !observedNow) {
                            pendingDeferredSessionReconciles[ctx.effectiveManager to sessionKey] = DeferredSessionReconcileEntry(
                                hubGen = ctx.hubGen,
                                manager = ctx.manager,
                                kind = DeferredSessionReconcileKind.Generic,
                                expectedSupersededPick = pickBeforeImageGuard,
                                mutationSeq = ctx.seq,
                                localMutationSeq = sessionLocalMutationSeqLocked?.invoke(sessionKey),
                            )
                        }
                    }
                    return@update cur.copy(
                        sessions = updatedSessions,
                        assistantModels = cur.assistantModels.copy(
                            busy = false,
                            switchSubmitting = false,
                            // P2-7: Clear matching superseded pendingSwitch even when user navigated away before completion!
                            pendingSwitch = cur.assistantModels.pendingSwitch?.takeUnless {
                                it.sessionKey == sessionKey &&
                                    it.manager == ctx.manager &&
                                    it.effectiveManager == ctx.effectiveManager
                            },
                        ),
                    )
                }
                if (livePickSuperseded) {
                    return@update cur.copy(
                        sessions = updatedSessions,
                        assistantModels = cur.assistantModels.copy(
                            busy = false,
                            switchSubmitting = false,
                            clearReconcilePending = false,
                            pendingSwitch = null,
                            feedbackKind = notice,
                            feedbackErrorKind = null,
                            feedbackDetail = null,
                            feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                        ),
                    )
                }
                val wasLoading = cur.assistantModels.launcherModelsLoading
                if (pickedLauncher != null) {
                    modelsLoadSeq++
                    modelsLoadJob?.cancel()
                    modelsLoadJob = null
                    inFlightModelsLoadManager = null
                    inFlightModelsLoadEffectiveManager = null
                    inFlightModelsLoadSessionKey = null
                    inFlightModelsLoadLauncher = null
                    inFlightModelsLoadRefresh = false
                }
                val prevLauncher = cur.assistantModels.selectedLauncherName
                val nextLauncher = pickedLauncher ?: prevLauncher
                val launcherSwitched = pickedLauncher != null && pickedLauncher != prevLauncher
                val nextLauncherRestriction = if (ctx.demoMode || nextLauncher.isNullOrBlank() || cur.assistantModels.loadedMachineId.isNullOrBlank()) {
                    null
                } else {
                    restrictedLauncherModels[Triple(ctx.effectiveManager, cur.assistantModels.loadedMachineId, nextLauncher)]
                }
                val nextModels = when {
                    nextLauncherRestriction != null -> null
                    !launcherSwitched -> cur.assistantModels.selectedLauncherModels
                    ctx.demoMode -> SpatialAssistantModelsModel.demoLauncherModels(pickedLauncher)
                    else -> null
                }
                // P2-16: Restart models load when cancelling an active load or switching launchers in live mode.
                if (pickedLauncher != null && !ctx.demoMode && (launcherSwitched || wasLoading || nextModels == null)) {
                    reloadTarget = pickedLauncher
                }
                cur.copy(
                    sessions = updatedSessions,
                    assistantModels = cur.assistantModels.copy(
                        busy = false,
                        switchSubmitting = false,
                        clearReconcilePending = false,
                        pendingSwitch = null,
                        selectedLauncherName = nextLauncher,
                        selectedLauncherModels = nextModels,
                        selectedLauncherModelsError = nextLauncherRestriction,
                        launcherModelsLoading = if (pickedLauncher != null) false else cur.assistantModels.launcherModelsLoading,
                        feedbackKind = notice,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                        feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                    ),
                )
            }
            reloadTarget to modelsLoadSeq
        }
        if (shouldReconcileLivePick || shouldReconcileRotatedOwner) {
            launchAuthoritativeSessionReconcile(
                ctx.scope,
                ctx.hubGen,
                sessionKey,
                ctx.manager,
                ctx.effectiveManager,
                reconcileEpochForSession,
                expectedSupersededPick = if (shouldReconcileLivePick) null else rotatedBeforeImageGuard,
                expectedLocalMutationSeq = committedPickLocalMutSeq,
            )
            if (shouldReconcileLivePick || shouldRefreshAfterRotatedPick) {
                refresh(expectedHubGen = ctx.hubGen, preserveErrorFeedback = true)
            }
        } else if (reloadLauncher != null) {
            selectLauncher(
                launcherName = reloadLauncher,
                refresh = false,
                expectedHubGen = ctx.hubGen,
                expectedScope = SpatialModelsScopeToken(ctx.manager, ctx.effectiveManager, sessionKey),
                emitConflictOnMismatch = false,
                expectedModelsLoadSeq = committedModelsLoadSeq,
            )
        }
    }

    private fun launchAuthoritativeSessionReconcile(
        scope: CoroutineScope,
        hubGen: Long,
        sessionKey: SessionKey,
        expectedManager: String?,
        expectedEffectiveManager: String?,
        expectedDefaultEpoch: Long,
        expectedSupersededPick: ExpectedSupersededPick? = null,
        reconcileKind: DeferredSessionReconcileKind = DeferredSessionReconcileKind.Generic,
        mutationSeq: Long = 0L,
        expectedLocalMutationSeq: Long? = null,
    ) {
        val boundFn = reconcileSessionWithOriginMutation
        val restoredFn = reconcileRestoredSession
        val baseFn = reconcileAuthoritativeSession
        if (boundFn == null && restoredFn == null && baseFn == null) return
        val seq = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen) return
            val nextSeq = (sessionReconcileSeqs[sessionKey] ?: 0L) + 1L
            sessionReconcileSeqs[sessionKey] = nextSeq
            sessionReconcileJobs.remove(sessionKey)?.cancel()
            nextSeq
        }
        val job = scope.launch {
            // R43-P2-20: Bind immediate post-restore/post-pick reconciliation strictly to its originating local mutation
            // sequence so a newer local mutation (e.g. pinning the restored pick before this job runs!) supersedes it!
            val supersededBeforeDispatch = expectedLocalMutationSeq != null && synchronized(hubStorageLock) {
                currentGenLocked() != hubGen ||
                    sessionLocalMutationSeqLocked?.invoke(sessionKey) != expectedLocalMutationSeq
            }
            val outcome = if (supersededBeforeDispatch) {
                SessionReconcileOutcome.Superseded
            } else {
                runCatching {
                    if (boundFn != null) {
                        boundFn(
                            hubGen,
                            sessionKey,
                            expectedManager,
                            expectedEffectiveManager,
                            expectedDefaultEpoch,
                            null,
                            expectedSupersededPick,
                            false,
                            expectedLocalMutationSeq,
                        )
                    } else if ((expectedSupersededPick != null || reconcileKind == DeferredSessionReconcileKind.Restore) && restoredFn != null) {
                        restoredFn(hubGen, sessionKey, expectedManager, expectedEffectiveManager, expectedDefaultEpoch, expectedSupersededPick)
                    } else if (baseFn != null) {
                        baseFn(hubGen, sessionKey, expectedManager, expectedEffectiveManager, expectedDefaultEpoch)
                    } else {
                        restoredFn!!.invoke(hubGen, sessionKey, expectedManager, expectedEffectiveManager, expectedDefaultEpoch, expectedSupersededPick)
                    }
                }
                    .onFailure { if (it is CancellationException) throw it }
                    .getOrDefault(SessionReconcileOutcome.Failed)
            }
            // R45-P2-13: When generic/restore recovery applies an authoritative row (which removes runtime's
            // pending clear guard), synchronize the coordinator's pending-clear state so it can NEVER be orphaned!
            if (outcome == SessionReconcileOutcome.Applied) {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen) {
                        state.value.sessions.firstOrNull { it.key == sessionKey }?.let { appliedRow ->
                            onAuthoritativeSessionsSnapshotCommittedLocked(
                                hubGen = hubGen,
                                sessions = listOf(appliedRow),
                                coveredKeys = setOf(sessionKey),
                                isStaleRetiredPreClearPick = isStaleRetiredPreClearPickLocked,
                                onClearConvergedLocked = onClearConvergedLocked,
                            )
                        }
                    }
                }
            }
            // R35-P2-9 / R36-P2-12 / R37-P2-15 / R43-P2-20: Re-queue deferred reconciliation preserving the ORIGINAL
            // `expectedLocalMutationSeq` (and never requeuing if a newer local mutation superseded it!).
            val shouldRequeueDeferred = (outcome == SessionReconcileOutcome.OwnershipInvalidated && expectedManager == null) ||
                (outcome == SessionReconcileOutcome.Failed && reconcileKind == DeferredSessionReconcileKind.Restore && expectedSupersededPick != null)
            if (shouldRequeueDeferred) {
                synchronized(hubStorageLock) {
                    val mutStillMatches = expectedLocalMutationSeq == null ||
                        sessionLocalMutationSeqLocked?.invoke(sessionKey) == expectedLocalMutationSeq
                    if (currentGenLocked() == hubGen && sessionReconcileSeqs[sessionKey] == seq && mutStillMatches) {
                        pendingDeferredSessionReconciles[expectedEffectiveManager to sessionKey] = DeferredSessionReconcileEntry(
                            hubGen = hubGen,
                            manager = expectedManager,
                            kind = reconcileKind,
                            expectedSupersededPick = expectedSupersededPick,
                            mutationSeq = mutationSeq,
                            localMutationSeq = expectedLocalMutationSeq ?: sessionLocalMutationSeqLocked?.invoke(sessionKey),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && sessionReconcileSeqs[sessionKey] == seq) {
                sessionReconcileJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (sessionReconcileJobs[sessionKey] === job) {
                    sessionReconcileJobs.remove(sessionKey)
                }
            }
        }
    }

    /**
     * R39-P2-13: Retires pending post-clear markers (and clears the stale `clearReconcilePending` banner on an open
     * Models panel) as soon as an authoritative session snapshot or live WS row update delivers a converged pick that
     * no longer echoes the pre-clear pick or any retired pre-restore pick! Caller MUST hold [hubStorageLock].
     */
    /**
     * R53-P2-11 / R53-P2-12: Unified owner-matching predicate for clear reconciliation across all coordinator loops,
     * matching [SpatialHubRuntime.overlayUnreplayedLocalModelPicksLocked] and [SpatialHubRuntime.evaluateWsClearGuardsLocked]:
     * - Explicitly manager-scoped clears require `rowMgr == scopeManager`.
     * - Ownerless clears (`scopeManager == null`, pinned to `scopeEffectiveManager`) accept BOTH explicitly stamped
     *   rows (`rowMgr != null && scopeEffectiveManager != null && rowMgr == scopeEffectiveManager`, even during
     *   ownership invalidation or after default-manager switch!) AND still-unstamped rows (`rowMgr == null`) when
     *   confirmed non-invalidated default discovery equals `scopeEffectiveManager`.
     */
    private fun rowMatchesClearOwnerLocked(
        hubGen: Long,
        scopeManager: String?,
        scopeEffectiveManager: String?,
        rowMgr: String?,
    ): Boolean {
        if (scopeManager != null) {
            return rowMgr == scopeManager
        }
        val normEff = SpatialAssistantModelsModel.normalizeManager(scopeEffectiveManager)
        if (rowMgr != null) {
            return normEff != null && rowMgr == normEff
        }
        val invalidated = defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)
        val observed = defaultManagerDiscovery.hasObservedLocked(hubGen)
        return !invalidated && observed && defaultManagerDiscovery.observedManagerLocked(hubGen) == normEff
    }

    private fun activeManagerMatchesClearScope(
        scopeManager: String?,
        scopeEffectiveManager: String?,
        activeMgr: String?,
    ): Boolean {
        if (scopeManager != null) {
            return activeMgr == scopeManager
        }
        val normEff = SpatialAssistantModelsModel.normalizeManager(scopeEffectiveManager)
        return activeMgr == null || (normEff != null && activeMgr == normEff)
    }

    fun onAuthoritativeSessionsSnapshotCommittedLocked(
        hubGen: Long,
        sessions: List<Session>,
        coveredKeys: Set<SessionKey>,
        isStaleRetiredPreClearPick: (SessionKey, ModelPick?) -> Boolean = { _, _ -> false },
        onClearConvergedLocked: (SessionKey) -> Unit = {},
        expiredClearGuardKeys: Set<SessionKey> = emptySet(),
    ) {
        if (currentGenLocked() != hubGen) return
        // R42-P2-20 / R53-P2-12: Retain guard expiry against any in-flight clear lookup (matching BOTH ownerless and
        // newly stamped rows via `rowMatchesClearOwnerLocked`!) so a subsequent failed lookup retires cleanly!
        if (expiredClearGuardKeys.isNotEmpty() && clearReconcileInFlightByScope.isNotEmpty()) {
            val sessionsByKeyForExpiry = HashMap<SessionKey, Session>(sessions.size)
            sessions.forEach { sessionsByKeyForExpiry[it.key] = it }
            for (inFlightScope in clearReconcileInFlightByScope.keys) {
                if (inFlightScope in retiredInFlightClearScopes) continue
                if (inFlightScope.sessionKey !in expiredClearGuardKeys) continue
                val row = sessionsByKeyForExpiry[inFlightScope.sessionKey] ?: continue
                val rowMgr = SpatialAssistantModelsModel.normalizeManager(row.manager)
                if (!rowMatchesClearOwnerLocked(hubGen, inFlightScope.manager, inFlightScope.effectiveManager, rowMgr)) continue
                expiredInFlightClearScopes += inFlightScope
            }
        }
        val sessionsByKey = HashMap<SessionKey, Session>(sessions.size)
        sessions.forEach { sessionsByKey[it.key] = it }

        // R47-P2-11 / R53-P2-12: Also observe non-stale authoritative WS/snapshot convergence for still-in-flight
        // initial clear lookups (including rows newly stamped with `inFlightScope.effectiveManager`!).
        if (clearReconcileInFlightByScope.isNotEmpty()) {
            for (inFlightScope in clearReconcileInFlightByScope.keys) {
                if (inFlightScope in retiredInFlightClearScopes) continue
                if (inFlightScope.sessionKey !in coveredKeys) continue
                if (inFlightScope.sessionKey in expiredClearGuardKeys) continue
                val row = sessionsByKey[inFlightScope.sessionKey]
                if (row == null) {
                    convergedInFlightClearScopes += inFlightScope
                    onClearConvergedLocked(inFlightScope.sessionKey)
                    continue
                }
                val rowMgr = SpatialAssistantModelsModel.normalizeManager(row.manager)
                if (!rowMatchesClearOwnerLocked(hubGen, inFlightScope.manager, inFlightScope.effectiveManager, rowMgr)) continue
                val expectedCleared = preClearPickByScope[inFlightScope]
                val stillStale = (expectedCleared != null && (
                    row.modelPick == expectedCleared ||
                        SpatialHubRuntime.isIntermediatePinnedClearEcho(expectedCleared, row.modelPick)
                    )) || isStaleRetiredPreClearPick(inFlightScope.sessionKey, row.modelPick)
                val clearlyConverged = if (expectedCleared != null) {
                    !stillStale
                } else {
                    !stillStale && (row.modelPick == null || !SpatialHubRuntime.isClearedModelPick(row.modelPick, allowLauncherOnly = true))
                }
                if (clearlyConverged) {
                    convergedInFlightClearScopes += inFlightScope
                    onClearConvergedLocked(inFlightScope.sessionKey)
                }
            }
        }

        // R46-P2-13: Even when no pending clear tokens remain, clear any displayed `ModelPickCleared` or
        // `ModelPickClearConfirmed` banner the instant an authoritative snapshot/WebSocket row shows a non-cleared
        // explicit model pick (e.g. another device selected model B), so stale confirmation never lingers!
        run {
            val curState = state.value
            val prev = curState.assistantModels
            val loadedKey = prev.loadedSessionKey
            if (prev.loaded &&
                loadedKey != null &&
                loadedKey in coveredKeys &&
                prev.feedbackErrorKind == null &&
                (prev.feedbackKind == SpatialAssistantModelsNoticeKind.ModelPickCleared ||
                    prev.feedbackKind == SpatialAssistantModelsNoticeKind.ModelPickClearConfirmed)
            ) {
                val activeSession = curState.activeAssistantSession
                val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
                val row = sessionsByKey[loadedKey]
                val rowMgr = row?.let { SpatialAssistantModelsModel.normalizeManager(it.manager) }
                val ownerMatches = row != null && rowMatchesClearOwnerLocked(
                    hubGen = hubGen,
                    scopeManager = prev.loadedManager,
                    scopeEffectiveManager = prev.loadedPinnedManager,
                    rowMgr = rowMgr,
                )
                val allowLauncherOnly = confirmedClearAllowsLauncherOnlyBySession[loadedKey] == true
                if (ownerMatches &&
                    activeSession?.key == loadedKey &&
                    activeManagerMatchesClearScope(prev.loadedManager, prev.loadedPinnedManager, activeMgr) &&
                    !SpatialHubRuntime.isClearedModelPick(row.modelPick, allowLauncherOnly = allowLauncherOnly)
                ) {
                    confirmedClearAllowsLauncherOnlyBySession.remove(loadedKey)
                    state.update { s ->
                        val p = s.assistantModels
                        if (p.loadedSessionKey == loadedKey &&
                            p.loadedManager == prev.loadedManager &&
                            p.feedbackNonce == prev.feedbackNonce &&
                            p.feedbackKind == prev.feedbackKind &&
                            p.feedbackErrorKind == null
                        ) {
                            s.copy(
                                assistantModels = p.copy(
                                    feedbackKind = null,
                                    feedbackNonce = p.feedbackNonce + 1L,
                                ),
                            )
                        } else {
                            s
                        }
                    }
                }
            }
        }

        if (pendingClearReconcileSessions.isEmpty() && pendingDeferredClearReconciles.isEmpty()) return

        val convergedScopes = ArrayList<PendingClearScope>()
        val convergedAllowLauncherOnlyByScope = HashMap<PendingClearScope, Boolean>()
        val removedScopes = ArrayList<PendingClearScope>()
        val expiredScopes = ArrayList<PendingClearScope>()
        val matchedPendingNonces = HashMap<PendingClearScope, Long>()

        for ((scope, token) in pendingClearReconcileSessions.entries.toList()) {
            if (scope.sessionKey !in coveredKeys) continue
            val row = sessionsByKey[scope.sessionKey]
            if (row == null) {
                pendingClearReconcileSessions.remove(scope)
                preClearPickByScope.remove(scope)
                clearOriginMutationSeqByScope.remove(scope)
                clearAllowsLauncherOnlyByScope.remove(scope)
                expiredInFlightClearScopes.remove(scope)
                convergedInFlightClearScopes.remove(scope)
                if (scope in clearReconcileInFlightByScope) {
                    retiredInFlightClearScopes += scope
                }
                clearPendingFeedbackNonceByScope.remove(scope)?.let { matchedPendingNonces[scope] = it }
                clearOperationSeqByScope[scope] = ++pendingClearSeq
                removedScopes += scope
                continue
            }
            val rowMgr = SpatialAssistantModelsModel.normalizeManager(row.manager)
            if (!rowMatchesClearOwnerLocked(hubGen, scope.manager, scope.effectiveManager, rowMgr)) continue
            val guardExpired = scope.sessionKey in expiredClearGuardKeys
            val expectedCleared = preClearPickByScope[scope]
            val stillStale = (expectedCleared != null && (
                row.modelPick == expectedCleared ||
                    SpatialHubRuntime.isIntermediatePinnedClearEcho(expectedCleared, row.modelPick)
                )) || isStaleRetiredPreClearPick(scope.sessionKey, row.modelPick)
            if (stillStale && !guardExpired) continue
            val latestOp = clearOperationSeqByScope[scope]
            if (latestOp != null && latestOp != token) continue
            val allowLauncherOnly = clearAllowsLauncherOnlyByScope.remove(scope) == true
            pendingClearReconcileSessions.remove(scope)
            preClearPickByScope.remove(scope)
            clearOriginMutationSeqByScope.remove(scope)
            expiredInFlightClearScopes.remove(scope)
            convergedInFlightClearScopes.remove(scope)
            if (scope in clearReconcileInFlightByScope) {
                retiredInFlightClearScopes += scope
            }
            clearPendingFeedbackNonceByScope.remove(scope)?.let { matchedPendingNonces[scope] = it }
            clearOperationSeqByScope[scope] = ++pendingClearSeq
            onClearConvergedLocked(scope.sessionKey)
            // R42-P2-19 / R42-P2-23 / R43-P2-17: Classify TTL expiry directly from `guardExpired` AND require
            // root/non-root reset contract match before announcing ModelPickClearConfirmed ("following default")!
            if (guardExpired || !SpatialHubRuntime.isClearedModelPick(row.modelPick, allowLauncherOnly = allowLauncherOnly)) {
                expiredScopes += scope
            } else {
                convergedScopes += scope
                convergedAllowLauncherOnlyByScope[scope] = allowLauncherOnly
            }
        }

        for ((ownerKey, entryGen) in pendingDeferredClearReconciles.entries.toList()) {
            if (entryGen != hubGen) continue
            val (effMgr, sessionKey) = ownerKey
            if (sessionKey !in coveredKeys) continue
            val row = sessionsByKey[sessionKey]
            val curEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
            if (row == null) {
                val invalidated = defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)
                val observed = defaultManagerDiscovery.hasObservedLocked(hubGen)
                if (invalidated || !observed || defaultManagerDiscovery.observedManagerLocked(hubGen) != effMgr) continue
                pendingDeferredClearReconciles.remove(ownerKey)
                deferredPreClearPickByScope.remove(ownerKey)
                deferredClearOriginMutationSeqByScope.remove(ownerKey)
                deferredClearAllowsLauncherOnlyByScope.remove(ownerKey)
                removedScopes += PendingClearScope(null, effMgr, curEpoch, sessionKey)
                continue
            }
            val rowMgr = SpatialAssistantModelsModel.normalizeManager(row.manager)
            if (!rowMatchesClearOwnerLocked(hubGen, scopeManager = null, scopeEffectiveManager = effMgr, rowMgr = rowMgr)) continue
            val expectedCleared = deferredPreClearPickByScope[ownerKey]
            val stillStale = (expectedCleared != null && (
                row.modelPick == expectedCleared ||
                    SpatialHubRuntime.isIntermediatePinnedClearEcho(expectedCleared, row.modelPick)
                )) || isStaleRetiredPreClearPick(sessionKey, row.modelPick)
            val guardExpired = sessionKey in expiredClearGuardKeys
            if (stillStale && !guardExpired) continue
            val allowLauncherOnly = deferredClearAllowsLauncherOnlyByScope.remove(ownerKey) == true
            pendingDeferredClearReconciles.remove(ownerKey)
            deferredPreClearPickByScope.remove(ownerKey)
            deferredClearOriginMutationSeqByScope.remove(ownerKey)
            onClearConvergedLocked(sessionKey)
            val deferredScope = PendingClearScope(null, effMgr, curEpoch, sessionKey)
            if (guardExpired || !SpatialHubRuntime.isClearedModelPick(row.modelPick, allowLauncherOnly = allowLauncherOnly)) {
                expiredScopes += deferredScope
            } else {
                convergedScopes += deferredScope
                convergedAllowLauncherOnlyByScope[deferredScope] = allowLauncherOnly
            }
        }

        if (convergedScopes.isEmpty() && removedScopes.isEmpty() && expiredScopes.isEmpty()) return
        var confirmedClearSession: Pair<SessionKey, Boolean>? = null
        state.update { cur ->
            val prev = cur.assistantModels
            if (!prev.clearReconcilePending || !prev.loaded) return@update cur
            val activeSession = cur.activeAssistantSession
            val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
            val matchedConvergedScope = convergedScopes.firstOrNull { sc ->
                (sc.manager == prev.loadedManager ||
                    (prev.loadedManager == null && sc.manager != null && sc.manager == prev.loadedPinnedManager)) &&
                    sc.effectiveManager == prev.loadedPinnedManager &&
                    (sc.manager != null || sc.pinnedManagerEpoch >= prev.loadedPinnedManagerEpoch) &&
                    sc.sessionKey == prev.loadedSessionKey &&
                    (activeSession?.key == sc.sessionKey && activeManagerMatchesClearScope(sc.manager, sc.effectiveManager, activeMgr) ||
                        sessionsByKey[sc.sessionKey]?.let { row ->
                            rowMatchesClearOwnerLocked(hubGen, sc.manager, sc.effectiveManager, SpatialAssistantModelsModel.normalizeManager(row.manager))
                        } == true)
            }
            val matchedExpiredScope = expiredScopes.firstOrNull { sc ->
                (sc.manager == prev.loadedManager ||
                    (prev.loadedManager == null && sc.manager != null && sc.manager == prev.loadedPinnedManager)) &&
                    sc.effectiveManager == prev.loadedPinnedManager &&
                    sc.sessionKey == prev.loadedSessionKey &&
                    (activeSession?.key == sc.sessionKey && activeManagerMatchesClearScope(sc.manager, sc.effectiveManager, activeMgr) ||
                        sessionsByKey[sc.sessionKey]?.let { row ->
                            rowMatchesClearOwnerLocked(hubGen, sc.manager, sc.effectiveManager, SpatialAssistantModelsModel.normalizeManager(row.manager))
                        } == true)
            }
            val matchedRemovedScope = removedScopes.firstOrNull { sc ->
                (sc.manager == prev.loadedManager ||
                    (prev.loadedManager == null && sc.manager != null && sc.manager == prev.loadedPinnedManager)) &&
                    sc.effectiveManager == prev.loadedPinnedManager &&
                    (sc.manager != null || sc.pinnedManagerEpoch == prev.loadedPinnedManagerEpoch) &&
                    sc.sessionKey == prev.loadedSessionKey
            }
            val matchedScope = matchedConvergedScope ?: matchedExpiredScope ?: matchedRemovedScope ?: return@update cur
            // R40-P2-16 / R41-P2-11 / R41-P2-14: Only replace feedback when the displayed error belongs to THIS
            // pending clear's recorded feedbackNonce (never erasing an intervening role-save failure!), emit
            // ModelPickClearConfirmed ONLY on genuine clear convergence (never on TTL expiry after remote re-select!),
            // and never wipe newer custom model drafts!
            val recordedNonce = matchedPendingNonces[matchedScope]
            val ownClearErrorShowing = recordedNonce != null &&
                prev.feedbackNonce == recordedNonce &&
                (prev.feedbackErrorKind == SpatialAssistantModelsErrorKind.Failed ||
                    prev.feedbackErrorKind == SpatialAssistantModelsErrorKind.Conflict)
            val publishClearConfirmed = matchedConvergedScope != null && ownClearErrorShowing && prev.feedbackKind == null
            confirmedClearSession = if (publishClearConfirmed) {
                matchedConvergedScope.sessionKey to (convergedAllowLauncherOnlyByScope[matchedConvergedScope] == true)
            } else {
                null
            }
            cur.copy(
                assistantModels = prev.copy(
                    clearReconcilePending = false,
                    feedbackKind = if (publishClearConfirmed) {
                        SpatialAssistantModelsNoticeKind.ModelPickClearConfirmed
                    } else {
                        prev.feedbackKind
                    },
                    feedbackErrorKind = if (ownClearErrorShowing) null else prev.feedbackErrorKind,
                    feedbackDetail = if (ownClearErrorShowing) null else prev.feedbackDetail,
                    feedbackNonce = if (ownClearErrorShowing) prev.feedbackNonce + 1L else prev.feedbackNonce,
                ),
            )
        }
        confirmedClearSession?.let { (key, allowLauncherOnly) ->
            confirmedClearAllowsLauncherOnlyBySession[key] = allowLauncherOnly
        }
    }

    /**
     * R33-P2-6: Runs rotated-epoch clear reconciliation independently of `mutationJob` (so unrelated role/readiness
     * mutations can never cancel it!) and pre-registers `pendingClearReconcileSessions[rotatedScope]` before awaiting.
     */
    private fun launchRotatedClearReconcile(
        scope: CoroutineScope,
        hubGen: Long,
        sessionKey: SessionKey,
        expectedManager: String?,
        expectedEffectiveManager: String?,
        rotatedEpoch: Long,
        rotatedScope: PendingClearScope,
        expectedClearedPick: ModelPick?,
        shouldRefresh: Boolean,
        originMutationSeq: Long? = null,
        allowsLauncherOnlyReset: Boolean = false,
        startFeedbackNonce: Long? = null,
    ) {
        val (seq, rotatedToken, capturedStartFeedbackNonce) = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen) return
            val nextSeq = (sessionReconcileSeqs[sessionKey] ?: 0L) + 1L
            sessionReconcileSeqs[sessionKey] = nextSeq
            sessionReconcileJobs.remove(sessionKey)?.cancel()
            // R36-P2-10: Atomically retire any older-epoch pending clear token when scheduling rotated reconciliation!
            retireOlderEpochPendingClearsLocked(
                manager = expectedManager,
                effectiveManager = expectedEffectiveManager,
                sessionKey = sessionKey,
                keepEpoch = rotatedEpoch,
            )
            val tok = ++pendingClearSeq
            clearOperationSeqByScope[rotatedScope] = tok
            pendingClearReconcileSessions[rotatedScope] = tok
            if (expectedClearedPick != null) {
                preClearPickByScope[rotatedScope] = expectedClearedPick
            } else {
                preClearPickByScope.remove(rotatedScope)
            }
            if (originMutationSeq != null) {
                clearOriginMutationSeqByScope[rotatedScope] = originMutationSeq
            }
            clearAllowsLauncherOnlyByScope[rotatedScope] = allowsLauncherOnlyReset
            retiredInFlightClearScopes.remove(rotatedScope)
            clearReconcileInFlightByScope[rotatedScope] = (clearReconcileInFlightByScope[rotatedScope] ?: 0) + 1
            val baselineNonce = startFeedbackNonce ?: state.value.assistantModels.feedbackNonce
            state.update { cur ->
                val sameRotatedPanel = cur.assistantModels.loaded &&
                    cur.assistantModels.loadedManager == expectedManager &&
                    cur.assistantModels.loadedPinnedManager == expectedEffectiveManager &&
                    cur.assistantModels.loadedPinnedManagerEpoch == rotatedEpoch &&
                    cur.assistantModels.loadedSessionKey == sessionKey
                if (sameRotatedPanel && !cur.assistantModels.clearReconcilePending) {
                    cur.copy(assistantModels = cur.assistantModels.copy(clearReconcilePending = true))
                } else {
                    cur
                }
            }
            Triple(nextSeq, tok, baselineNonce)
        }
        val job = scope.launch {
            var completedOutcome: SessionReconcileOutcome? = null
            try {
                completedOutcome = runCatching {
                    invokeClearReconcile(
                        hubGen,
                        sessionKey,
                        expectedManager,
                        expectedEffectiveManager,
                        rotatedEpoch,
                        expectedClearedPick,
                        expectedMutationSeq = originMutationSeq,
                    ) ?: SessionReconcileOutcome.Failed
                }
                    .onFailure { if (it is CancellationException) throw it }
                    .getOrDefault(SessionReconcileOutcome.Failed)
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen) {
                        val rem = (clearReconcileInFlightByScope[rotatedScope] ?: 0) - 1
                        if (rem <= 0) {
                            clearReconcileInFlightByScope.remove(rotatedScope)
                            retiredInFlightClearScopes.remove(rotatedScope)
                        } else {
                            clearReconcileInFlightByScope[rotatedScope] = rem
                        }
                        val latestRotatedOp = clearOperationSeqByScope[rotatedScope]
                        // R34-P2-8: If a newer mutation (e.g. restoreLastGoodModel / setModelPick) superseded this
                        // clear token (`latestRotatedOp != rotatedToken`), NEVER recreate the pending entry or banner!
                        when (val outcome = completedOutcome) {
                            SessionReconcileOutcome.Applied, SessionReconcileOutcome.Superseded -> {
                                if (latestRotatedOp == rotatedToken &&
                                    (pendingClearReconcileSessions[rotatedScope] ?: 0L) <= rotatedToken
                                ) {
                                    pendingClearReconcileSessions.remove(rotatedScope)
                                    preClearPickByScope.remove(rotatedScope)
                                    clearOriginMutationSeqByScope.remove(rotatedScope)
                                    clearAllowsLauncherOnlyByScope.remove(rotatedScope)
                                    expiredInFlightClearScopes.remove(rotatedScope)
                                    clearPendingFeedbackNonceByScope.remove(rotatedScope)
                                    retireOlderEpochPendingClearsLocked(
                                        manager = expectedManager,
                                        effectiveManager = expectedEffectiveManager,
                                        sessionKey = sessionKey,
                                        keepEpoch = rotatedEpoch,
                                    )
                                }
                                if (pendingClearReconcileSessions[rotatedScope] == null &&
                                    clearReconcileInFlightByScope[rotatedScope] == null
                                ) {
                                    state.update { cur ->
                                        val sameRotatedPanel = cur.assistantModels.loaded &&
                                            cur.assistantModels.loadedManager == expectedManager &&
                                            cur.assistantModels.loadedPinnedManager == expectedEffectiveManager &&
                                            cur.assistantModels.loadedPinnedManagerEpoch == rotatedEpoch &&
                                            cur.assistantModels.loadedSessionKey == sessionKey
                                        if (sameRotatedPanel && cur.assistantModels.clearReconcilePending) {
                                            cur.copy(assistantModels = cur.assistantModels.copy(clearReconcilePending = false))
                                        } else {
                                            cur
                                        }
                                    }
                                }
                            }
                            SessionReconcileOutcome.OwnershipInvalidated -> {
                                val rotatedExpiredOnInv = expiredInFlightClearScopes.remove(rotatedScope)
                                if (rotatedExpiredOnInv && latestRotatedOp == rotatedToken) {
                                    onClearConvergedLocked(sessionKey)
                                    pendingClearReconcileSessions.remove(rotatedScope)
                                    preClearPickByScope.remove(rotatedScope)
                                    clearOriginMutationSeqByScope.remove(rotatedScope)
                                    clearAllowsLauncherOnlyByScope.remove(rotatedScope)
                                    clearPendingFeedbackNonceByScope.remove(rotatedScope)
                                    state.update { cur ->
                                        val sameRotatedPanel = cur.assistantModels.loaded &&
                                            cur.assistantModels.loadedManager == expectedManager &&
                                            cur.assistantModels.loadedPinnedManager == expectedEffectiveManager &&
                                            cur.assistantModels.loadedSessionKey == sessionKey
                                        if (sameRotatedPanel && cur.assistantModels.clearReconcilePending) {
                                            cur.copy(assistantModels = cur.assistantModels.copy(clearReconcilePending = false))
                                        } else {
                                            cur
                                        }
                                    }
                                } else if (latestRotatedOp == rotatedToken) {
                                    pendingClearReconcileSessions[rotatedScope] = rotatedToken
                                    if (expectedManager == null) {
                                        val ownerKey = expectedEffectiveManager to sessionKey
                                        pendingDeferredClearReconciles[ownerKey] = hubGen
                                        if (expectedClearedPick != null) {
                                            deferredPreClearPickByScope[ownerKey] = expectedClearedPick
                                        } else {
                                            deferredPreClearPickByScope.remove(ownerKey)
                                        }
                                        if (originMutationSeq != null) {
                                            deferredClearOriginMutationSeqByScope[ownerKey] = originMutationSeq
                                        }
                                        deferredClearAllowsLauncherOnlyByScope[ownerKey] = allowsLauncherOnlyReset
                                    }
                                    state.update { cur ->
                                        val sameRotatedPanel = cur.assistantModels.loaded &&
                                            cur.assistantModels.loadedManager == expectedManager &&
                                            cur.assistantModels.loadedPinnedManager == expectedEffectiveManager &&
                                            cur.assistantModels.loadedPinnedManagerEpoch == rotatedEpoch &&
                                            cur.assistantModels.loadedSessionKey == sessionKey
                                        if (!sameRotatedPanel) {
                                            cur
                                        } else {
                                            cur.copy(assistantModels = cur.assistantModels.copy(clearReconcilePending = true))
                                        }
                                    }
                                }
                            }
                            SessionReconcileOutcome.OwnerMismatch, SessionReconcileOutcome.Failed, null -> {
                                val rotatedExpired = outcome == SessionReconcileOutcome.Failed &&
                                    expiredInFlightClearScopes.remove(rotatedScope)
                                if (rotatedExpired && latestRotatedOp == rotatedToken) {
                                    onClearConvergedLocked(sessionKey)
                                    pendingClearReconcileSessions.remove(rotatedScope)
                                    preClearPickByScope.remove(rotatedScope)
                                    clearOriginMutationSeqByScope.remove(rotatedScope)
                                    clearAllowsLauncherOnlyByScope.remove(rotatedScope)
                                    clearPendingFeedbackNonceByScope.remove(rotatedScope)
                                    state.update { cur ->
                                        val sameRotatedPanel = cur.assistantModels.loaded &&
                                            cur.assistantModels.loadedManager == expectedManager &&
                                            cur.assistantModels.loadedPinnedManager == expectedEffectiveManager &&
                                            cur.assistantModels.loadedPinnedManagerEpoch == rotatedEpoch &&
                                            cur.assistantModels.loadedSessionKey == sessionKey
                                        if (sameRotatedPanel && cur.assistantModels.clearReconcilePending) {
                                            cur.copy(assistantModels = cur.assistantModels.copy(clearReconcilePending = false))
                                        } else {
                                            cur
                                        }
                                    }
                                } else if (latestRotatedOp == rotatedToken) {
                                    pendingClearReconcileSessions[rotatedScope] = rotatedToken
                                    // R44-P2-14 / R45-P2-14: Record rotated-clear failure's feedbackNonce ONLY when
                                    // no newer independent feedback (e.g. a readiness probe 403!) arrived since Clear
                                    // started; preserve newer readiness feedback without claiming its nonce!
                                    var recordedRotatedNonce: Long? = null
                                    var clearRotatedOwnedNonce = false
                                    state.update { cur ->
                                        val sameRotatedPanel = cur.assistantModels.loaded &&
                                            cur.assistantModels.loadedManager == expectedManager &&
                                            cur.assistantModels.loadedPinnedManager == expectedEffectiveManager &&
                                            cur.assistantModels.loadedPinnedManagerEpoch == rotatedEpoch &&
                                            cur.assistantModels.loadedSessionKey == sessionKey
                                        if (!sameRotatedPanel) {
                                            recordedRotatedNonce = null
                                            clearRotatedOwnedNonce = false
                                            cur
                                        } else {
                                            val preserveNewerFeedback = cur.assistantModels.feedbackNonce != capturedStartFeedbackNonce &&
                                                (cur.assistantModels.feedbackKind != null || cur.assistantModels.feedbackErrorKind != null)
                                            if (preserveNewerFeedback) {
                                                recordedRotatedNonce = null
                                                clearRotatedOwnedNonce = true
                                                cur.copy(assistantModels = cur.assistantModels.copy(clearReconcilePending = true))
                                            } else {
                                                val errKind = if (outcome == SessionReconcileOutcome.OwnerMismatch) {
                                                    SpatialAssistantModelsErrorKind.Conflict
                                                } else {
                                                    SpatialAssistantModelsErrorKind.Failed
                                                }
                                                val nextNonce = if (outcome != null) {
                                                    cur.assistantModels.feedbackNonce + 1L
                                                } else {
                                                    cur.assistantModels.feedbackNonce
                                                }
                                                recordedRotatedNonce = if (outcome != null) nextNonce else null
                                                clearRotatedOwnedNonce = outcome == null
                                                cur.copy(
                                                    assistantModels = cur.assistantModels.copy(
                                                        clearReconcilePending = true,
                                                        feedbackKind = if (outcome != null) null else cur.assistantModels.feedbackKind,
                                                        feedbackErrorKind = if (outcome != null) errKind else cur.assistantModels.feedbackErrorKind,
                                                        feedbackDetail = if (outcome != null) null else cur.assistantModels.feedbackDetail,
                                                        feedbackNonce = nextNonce,
                                                    ),
                                                )
                                            }
                                        }
                                    }
                                    recordedRotatedNonce?.let { clearPendingFeedbackNonceByScope[rotatedScope] = it }
                                        ?: run { if (clearRotatedOwnedNonce) clearPendingFeedbackNonceByScope.remove(rotatedScope) }
                                }
                            }
                        }
                    }
                }
            }
            if (shouldRefresh) {
                refresh(expectedHubGen = hubGen, preserveErrorFeedback = true)
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && sessionReconcileSeqs[sessionKey] == seq) {
                sessionReconcileJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (sessionReconcileJobs[sessionKey] === job) {
                    sessionReconcileJobs.remove(sessionKey)
                }
            }
        }
    }

    private suspend fun finishErrorAndRefreshRoles(
        ctx: RequestContext,
        kind: SpatialAssistantModelsErrorKind,
        detail: String?,
    ) {
        // R20-P2-6 / R33-P2-3: Capture causal roles snapshot version & fetch-start seq right BEFORE conflict-reload GET!
        val (reloadStartSnapVer, reloadFetchSeq) = synchronized(hubStorageLock) {
            rolesSnapshotVersion to ++rolesFetchStartSeq
        }
        val refreshedRes = ctx.api?.let { api ->
            fetchRolesSection { api.modelRoles() }
        }
        val refreshed = (refreshedRes as? SectionResult.Loaded)?.value
        val refreshedRestricted = refreshedRes is SectionResult.Forbidden || refreshedRes is SectionResult.Unsupported
        var shouldReconcileRoles = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            val reloadSnapAdv = rolesSnapshotVersion != reloadStartSnapVer
            val reloadNewerCommitted = (rolesCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > reloadFetchSeq
            val reloadSuperseded = reloadSnapAdv && reloadNewerCommitted
            // P1-3 / P1-5 / R18-P2-11 / R20-P2-4 / R20-P2-6: Bump per-manager roles epoch on conflict reconciliation;
            // fence against intervening snapshots or newer revisions, and immediately clear editable rolesView on 403/Unsupported!
            val prevEpoch = rolesWriteEpochs[ctx.effectiveManager] ?: 0L
            val nextEpoch = bumpRolesEpochLocked(ctx.effectiveManager)
            if (refreshed != null) {
                lastCommittedRolesRevision[ctx.effectiveManager] = maxOf(
                    lastCommittedRolesRevision[ctx.effectiveManager] ?: Long.MIN_VALUE,
                    refreshed.revision,
                )
            } else if (refreshedRestricted && !reloadSuperseded) {
                // R21-P2-5: Bump denial watermark & keep lastCommittedRolesRevision intact so older suspended
                // refreshes can NEVER treat a stale revision as strictly newer than null!
                bumpRolesDeniedVersionLocked(ctx.effectiveManager)
            }
            val snapshotAdvanced = rolesSnapshotVersion != ctx.startRolesSnapshotVersion
            var shouldBumpSnapshotVersion = false
            state.update { cur ->
                val cachedMatches = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val activeMatches = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                // R32-P2-9 / R33-P2-3: Apply unsuperseded conflict-reload 403/Unsupported onto matching displayed
                // concrete owner even after same-owner epoch rotation, recording its dispatch-time fetch seq!
                val activeMgrNow = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager)
                val rotatedSameOwnerPanel = !cachedMatches && !activeMatches &&
                    cur.assistantModels.loaded &&
                    cur.assistantModels.loadedPinnedManager == ctx.effectiveManager
                if (refreshedRestricted && !reloadSuperseded && (cachedMatches || activeMatches || rotatedSameOwnerPanel)) {
                    shouldBumpSnapshotVersion = true
                    rolesCommittedFetchStartSeq[ctx.effectiveManager] = maxOf(
                        rolesCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L,
                        reloadFetchSeq,
                    )
                    loadedRolesEpoch = -1L
                    if ((activeMatches && snapshotAdvanced && !hasInFlightRefresh) ||
                        (rotatedSameOwnerPanel && (activeMgrNow == ctx.manager || activeMgrNow == ctx.effectiveManager))
                    ) {
                        shouldReconcileRoles = true
                    }
                    return@update cur.copy(
                        assistantModels = cur.assistantModels.copy(
                            busy = false,
                            switchSubmitting = false,
                            rolesView = null,
                            rolesSupported = refreshedRes is SectionResult.Forbidden,
                            rolesForbidden = refreshedRes is SectionResult.Forbidden,
                            feedbackKind = if (activeMatches) null else cur.assistantModels.feedbackKind,
                            feedbackErrorKind = if (activeMatches) kind else cur.assistantModels.feedbackErrorKind,
                            feedbackDetail = if (activeMatches) detail else cur.assistantModels.feedbackDetail,
                            feedbackNonce = if (activeMatches) cur.assistantModels.feedbackNonce + 1L else cur.assistantModels.feedbackNonce,
                        ),
                    )
                }
                if (!activeMatches) {
                    return@update cur.copy(
                        assistantModels = cur.assistantModels.copy(
                            busy = false,
                            switchSubmitting = false,
                        ),
                    )
                }
                val curRev = cur.assistantModels.rolesView?.revision
                val staleRevision = curRev != null && refreshed != null && refreshed.revision < curRev
                val blockedByNewerSnapshot = snapshotAdvanced || staleRevision || reloadSuperseded
                if (blockedByNewerSnapshot) {
                    loadedRolesEpoch = -1L
                    if (!hasInFlightRefresh) shouldReconcileRoles = true
                } else if (refreshed != null) {
                    shouldBumpSnapshotVersion = true
                    rolesCommittedFetchStartSeq[ctx.effectiveManager] = maxOf(
                        rolesCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L,
                        reloadFetchSeq,
                    )
                    if (loadedRolesEpoch == prevEpoch) {
                        loadedRolesEpoch = nextEpoch
                    }
                }
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        busy = false,
                        switchSubmitting = false,
                        rolesView = if (blockedByNewerSnapshot) cur.assistantModels.rolesView else (refreshed ?: cur.assistantModels.rolesView),
                        rolesSupported = if (!blockedByNewerSnapshot && refreshed != null) true else cur.assistantModels.rolesSupported,
                        rolesForbidden = if (!blockedByNewerSnapshot && refreshed != null) false else cur.assistantModels.rolesForbidden,
                        feedbackKind = null,
                        feedbackErrorKind = kind,
                        feedbackDetail = detail,
                        feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                    ),
                )
            }
            if (shouldBumpSnapshotVersion) {
                rolesSnapshotVersion++
            }
        }
        if (shouldReconcileRoles) {
            refresh(expectedHubGen = ctx.hubGen, preserveErrorFeedback = true)
        }
    }

    private fun finishError(
        ctx: RequestContext,
        kind: SpatialAssistantModelsErrorKind,
        detail: String?,
        sessionScoped: Boolean = false,
    ) {
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            state.update { cur ->
                val scopeMatches = if (sessionScoped) {
                    matchesSessionAndActiveLocked(
                        cur,
                        ctx.manager,
                        ctx.effectiveManager,
                        ctx.activeSession?.key,
                        ctx.startPinnedManagerEpoch,
                    )
                } else {
                    matchesManagerAndActiveLocked(
                        cur,
                        ctx.manager,
                        ctx.effectiveManager,
                        ctx.startPinnedManagerEpoch,
                        allowUnloaded = true,
                    )
                }
                if (!scopeMatches) {
                    return@update cur.copy(
                        assistantModels = cur.assistantModels.copy(
                            busy = false,
                            switchSubmitting = false,
                        ),
                    )
                }
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        busy = false,
                        switchSubmitting = false,
                        feedbackKind = null,
                        feedbackErrorKind = kind,
                        feedbackDetail = detail,
                        feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                    ),
                )
            }
        }
    }

    private fun finishRefreshError(
        ctx: RequestContext,
        kind: SpatialAssistantModelsErrorKind,
        detail: String?,
        preserveErrorFeedback: Boolean,
    ) {
        synchronized(hubStorageLock) {
            if (!isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) return
            hasInFlightRefresh = false
            val curActiveSession = state.value.activeAssistantSession
            val curActiveManager = SpatialAssistantModelsModel.normalizeManager(curActiveSession?.manager)
            if (curActiveManager != ctx.manager ||
                curActiveSession?.key != ctx.activeSession?.key ||
                isMainAssistantSession(state.value, curActiveSession) != ctx.isMainSession
            ) {
                state.update { cur -> cur.copy(assistantModels = cur.assistantModels.copy(loading = false)) }
                return
            }
            state.update { cur ->
                val prev = cur.assistantModels
                // R31-P2-9: Apply feedback nonce and last-good restriction checks here too so a delayed
                // default-manager discovery failure never overwrites a newer restore Forbidden/NoLastGood notice!
                val sameLoadedScope = prev.loaded &&
                    prev.loadedManager == ctx.manager &&
                    prev.loadedSessionKey == ctx.activeSession?.key
                val feedbackAdvancedSinceStart = sameLoadedScope && prev.feedbackNonce != ctx.startFeedbackNonce
                val lgDeniedSinceStart = ctx.activeSession?.key?.let { key ->
                    val effectiveMgr = ctx.manager ?: prev.loadedPinnedManager
                    val startVer = ctx.startLastGoodRestrictedVersions[effectiveMgr to key] ?: 0L
                    (lastGoodRestrictedVersions[effectiveMgr to key] ?: 0L) != startVer
                } == true
                val keepExistingFeedback = preserveErrorFeedback || feedbackAdvancedSinceStart || lgDeniedSinceStart
                cur.copy(
                    assistantModels = prev.copy(
                        loading = false,
                        feedbackKind = if (keepExistingFeedback) prev.feedbackKind else null,
                        feedbackErrorKind = if (keepExistingFeedback) prev.feedbackErrorKind else kind,
                        feedbackDetail = if (keepExistingFeedback) prev.feedbackDetail else detail,
                        feedbackNonce = if (keepExistingFeedback) prev.feedbackNonce else prev.feedbackNonce + 1L,
                    ),
                )
            }
        }
    }

    private fun finishProbeError(
        ctx: RequestContext,
        kind: SpatialAssistantModelsErrorKind,
        detail: String?,
    ) {
        val isRestriction = kind == SpatialAssistantModelsErrorKind.Forbidden ||
            kind == SpatialAssistantModelsErrorKind.ReadinessUnavailable
        var shouldReconcileReadiness = false
        synchronized(hubStorageLock) {
            if (!isCurrentProbeLocked(ctx.hubGen, ctx.seq)) return
            // R33-P2-3: Enforce dispatch-time causal ordering so a delayed probe 403/Unsupported NEVER erases a newer
            // accessible readiness refresh, AND handle rotated same-concrete-owner panels consistently!
            val snapAdv = readinessSnapshotVersion != ctx.startReadinessSnapshotVersion
            val newerCommitted = ctx.readinessDispatchSeq <= 0L ||
                (readinessCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > ctx.readinessDispatchSeq
            val applyRestriction = isRestriction && !(snapAdv && newerCommitted)
            if (applyRestriction) {
                bumpReadinessEpochLocked(ctx.effectiveManager)
                readinessSnapshotVersion++
                if (ctx.readinessDispatchSeq > 0L) {
                    readinessCommittedFetchStartSeq[ctx.effectiveManager] = maxOf(
                        readinessCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L,
                        ctx.readinessDispatchSeq,
                    )
                }
            }
            state.update { cur ->
                val cachedMatches = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val activeMatches = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val activeMgrNow = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager)
                val rotatedSameOwnerPanel = applyRestriction &&
                    !cachedMatches &&
                    !activeMatches &&
                    cur.assistantModels.loaded &&
                    cur.assistantModels.loadedPinnedManager == ctx.effectiveManager
                if (rotatedSameOwnerPanel && (activeMgrNow == ctx.manager || activeMgrNow == ctx.effectiveManager)) {
                    shouldReconcileReadiness = true
                }
                if (!activeMatches && !(applyRestriction && (cachedMatches || rotatedSameOwnerPanel))) {
                    return@update cur.copy(assistantModels = cur.assistantModels.copy(readinessProbing = false))
                }
                if (applyRestriction) {
                    loadedReadinessEpoch = -1L
                }
                val isForbidden = kind == SpatialAssistantModelsErrorKind.Forbidden
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        readinessProbing = false,
                        readiness = if (applyRestriction) null else cur.assistantModels.readiness,
                        readinessSupported = if (applyRestriction) isForbidden else cur.assistantModels.readinessSupported,
                        readinessForbidden = if (applyRestriction) isForbidden else cur.assistantModels.readinessForbidden,
                        feedbackKind = if (activeMatches) null else cur.assistantModels.feedbackKind,
                        feedbackErrorKind = if (activeMatches) kind else cur.assistantModels.feedbackErrorKind,
                        feedbackDetail = if (activeMatches) detail else cur.assistantModels.feedbackDetail,
                        feedbackNonce = if (activeMatches) cur.assistantModels.feedbackNonce + 1L else cur.assistantModels.feedbackNonce,
                    ),
                )
            }
        }
        if (shouldReconcileReadiness) {
            refresh(expectedHubGen = ctx.hubGen, preserveErrorFeedback = true)
        }
    }

    private fun classifyDirectRolesRestriction(e: Throwable): SectionResult<ModelRolesView>? = when (e) {
        is ModelRolesUnavailable, is UnsupportedOperationException -> SectionResult.Unsupported
        is HubFailure -> when {
            e.status == 403 -> SectionResult.Forbidden
            e.status == 404 && e.code.equals("no_manager", ignoreCase = true) -> null
            e.status == 404 || e.status == 405 || e.status == 501 || e.status == 409 -> SectionResult.Unsupported
            else -> null
        }
        else -> null
    }

    private fun applyDirectRolesRestriction(
        ctx: RequestContext,
        restriction: SectionResult<ModelRolesView>,
    ) {
        val isForbidden = restriction is SectionResult.Forbidden
        var shouldReconcileRoles = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            // R33-P2-3: Compare dispatch-time causal seq before applying direct role restriction!
            val snapAdv = rolesSnapshotVersion != ctx.startRolesSnapshotVersion
            val newerCommitted = ctx.rolesDispatchSeq <= 0L ||
                (rolesCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > ctx.rolesDispatchSeq
            val applyRestriction = !(snapAdv && newerCommitted)
            if (applyRestriction) {
                bumpRolesEpochLocked(ctx.effectiveManager)
                bumpRolesDeniedVersionLocked(ctx.effectiveManager)
                rolesSnapshotVersion++
                if (ctx.rolesDispatchSeq > 0L) {
                    rolesCommittedFetchStartSeq[ctx.effectiveManager] = maxOf(
                        rolesCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L,
                        ctx.rolesDispatchSeq,
                    )
                }
            }
            state.update { cur ->
                val cachedMatches = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val activeMatches = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val activeMgrNow = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager)
                val rotatedSameOwnerPanel = applyRestriction &&
                    !cachedMatches &&
                    !activeMatches &&
                    cur.assistantModels.loaded &&
                    cur.assistantModels.loadedPinnedManager == ctx.effectiveManager
                if (rotatedSameOwnerPanel && (activeMgrNow == ctx.manager || activeMgrNow == ctx.effectiveManager)) {
                    shouldReconcileRoles = true
                }
                if (!activeMatches && !(applyRestriction && (cachedMatches || rotatedSameOwnerPanel))) {
                    cur.copy(assistantModels = cur.assistantModels.copy(busy = false, switchSubmitting = false))
                } else {
                    if (applyRestriction) loadedRolesEpoch = -1L
                    cur.copy(
                        assistantModels = cur.assistantModels.copy(
                            busy = false,
                            switchSubmitting = false,
                            rolesView = if (applyRestriction) null else cur.assistantModels.rolesView,
                            rolesSupported = if (applyRestriction) isForbidden else cur.assistantModels.rolesSupported,
                            rolesForbidden = if (applyRestriction) isForbidden else cur.assistantModels.rolesForbidden,
                            feedbackKind = if (activeMatches) null else cur.assistantModels.feedbackKind,
                            feedbackErrorKind = if (activeMatches) {
                                if (isForbidden) {
                                    SpatialAssistantModelsErrorKind.Forbidden
                                } else {
                                    SpatialAssistantModelsErrorKind.RolesUnavailable
                                }
                            } else {
                                cur.assistantModels.feedbackErrorKind
                            },
                            feedbackDetail = if (activeMatches) null else cur.assistantModels.feedbackDetail,
                            feedbackNonce = if (activeMatches) cur.assistantModels.feedbackNonce + 1L else cur.assistantModels.feedbackNonce,
                        ),
                    )
                }
            }
        }
        if (shouldReconcileRoles) {
            refresh(expectedHubGen = ctx.hubGen, preserveErrorFeedback = true)
        }
    }

    private fun classifyDirectReadinessRestriction(e: Throwable): SectionResult<AssistantReadiness>? = when (e) {
        is UnsupportedOperationException -> SectionResult.Unsupported
        is HubFailure -> when {
            e.status == 403 -> SectionResult.Forbidden
            e.status == 404 && e.code.equals("no_manager", ignoreCase = true) -> null
            e.status == 404 || e.status == 405 || e.status == 501 -> SectionResult.Unsupported
            else -> null
        }
        else -> {
            val coded = persona.core.contracts.api.hubCodedFailure(e)
            when {
                coded == null -> null
                coded.status == 403 -> SectionResult.Forbidden
                coded.status == 404 && coded.code.equals("no_manager", ignoreCase = true) -> null
                coded.status == 404 || coded.status == 405 || coded.status == 501 -> SectionResult.Unsupported
                else -> null
            }
        }
    }

    private fun applyDirectReadinessRestriction(
        ctx: RequestContext,
        restriction: SectionResult<AssistantReadiness>,
    ) {
        val isForbidden = restriction is SectionResult.Forbidden
        var shouldReconcileReadiness = false
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            // R33-P2-3: Compare dispatch-time causal seq before applying direct readiness restriction!
            val snapAdv = readinessSnapshotVersion != ctx.startReadinessSnapshotVersion
            val newerCommitted = ctx.readinessDispatchSeq <= 0L ||
                (readinessCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L) > ctx.readinessDispatchSeq
            val applyRestriction = !(snapAdv && newerCommitted)
            if (applyRestriction) {
                bumpReadinessEpochLocked(ctx.effectiveManager)
                readinessSnapshotVersion++
                if (ctx.readinessDispatchSeq > 0L) {
                    readinessCommittedFetchStartSeq[ctx.effectiveManager] = maxOf(
                        readinessCommittedFetchStartSeq[ctx.effectiveManager] ?: 0L,
                        ctx.readinessDispatchSeq,
                    )
                }
            }
            state.update { cur ->
                val cachedMatches = matchesCachedConcreteManagerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val activeMatches = matchesManagerAndActiveLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                val activeMgrNow = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager)
                val rotatedSameOwnerPanel = applyRestriction &&
                    !cachedMatches &&
                    !activeMatches &&
                    cur.assistantModels.loaded &&
                    cur.assistantModels.loadedPinnedManager == ctx.effectiveManager
                if (rotatedSameOwnerPanel && (activeMgrNow == ctx.manager || activeMgrNow == ctx.effectiveManager)) {
                    shouldReconcileReadiness = true
                }
                if (!activeMatches && !(applyRestriction && (cachedMatches || rotatedSameOwnerPanel))) {
                    cur.copy(assistantModels = cur.assistantModels.copy(busy = false, switchSubmitting = false))
                } else {
                    if (applyRestriction) loadedReadinessEpoch = -1L
                    cur.copy(
                        assistantModels = cur.assistantModels.copy(
                            busy = false,
                            switchSubmitting = false,
                            readiness = if (applyRestriction) null else cur.assistantModels.readiness,
                            readinessSupported = if (applyRestriction) isForbidden else cur.assistantModels.readinessSupported,
                            readinessForbidden = if (applyRestriction) isForbidden else cur.assistantModels.readinessForbidden,
                            feedbackKind = if (activeMatches) null else cur.assistantModels.feedbackKind,
                            feedbackErrorKind = if (activeMatches) {
                                if (isForbidden) {
                                    SpatialAssistantModelsErrorKind.Forbidden
                                } else {
                                    SpatialAssistantModelsErrorKind.ReadinessUnavailable
                                }
                            } else {
                                cur.assistantModels.feedbackErrorKind
                            },
                            feedbackDetail = if (activeMatches) null else cur.assistantModels.feedbackDetail,
                            feedbackNonce = if (activeMatches) cur.assistantModels.feedbackNonce + 1L else cur.assistantModels.feedbackNonce,
                        ),
                    )
                }
            }
        }
        if (shouldReconcileReadiness) {
            refresh(expectedHubGen = ctx.hubGen, preserveErrorFeedback = true)
        }
    }

    private fun commitImmediateModelsRestrictionIfNeeded(
        ctx: RequestContext,
        effectiveManager: String?,
        section: ModelsRestrictedSection,
        result: SectionResult<*>,
        machineId: String? = null,
        sessionKey: SessionKey? = null,
        startSnapVer: Long = 0L,
        fetchStartSeq: Long = 0L,
    ): Pair<Long?, Long?>? {
        if (result !is SectionResult.Forbidden && result !is SectionResult.Unsupported) return null
        val isForbidden = result is SectionResult.Forbidden
        return synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen) return@synchronized null
            val defaultMatches = ctx.manager != null || (
                !defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen) && (
                    !defaultManagerDiscovery.hasObservedLocked(ctx.hubGen) ||
                        defaultManagerDiscovery.matchesCurrentOwnerEpochLocked(ctx.hubGen, ctx.discoverySeq, effectiveManager)
                    )
                )
            if (!defaultMatches) return@synchronized null
            val pinnedEpoch = if (ctx.manager == null) defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen) else 0L
            // R32-P2-3: Enforce per-section causal fetch-start ordering before mutating versions or clearing cached UI
            // so a cancelled older GET returning 403/Unsupported can NEVER erase a newer accessible snapshot!
            if (section == ModelsRestrictedSection.Launchers) {
                val verKey = effectiveManager to machineId
                val snapAdvanced = (launchersSnapshotVersions[verKey] ?: 0L) != startSnapVer
                val newerCommitted = fetchStartSeq <= 0L || (launchersCommittedFetchStartSeq[verKey] ?: 0L) > fetchStartSeq
                if (snapAdvanced && newerCommitted) {
                    return@synchronized null
                }
                val newSnapVer = (launchersSnapshotVersions[verKey] ?: 0L) + 1L
                launchersSnapshotVersions[verKey] = newSnapVer
                if (fetchStartSeq > 0L) {
                    launchersCommittedFetchStartSeq[verKey] = maxOf(launchersCommittedFetchStartSeq[verKey] ?: 0L, fetchStartSeq)
                }
                launcherRestrictedVersions[verKey] = (launcherRestrictedVersions[verKey] ?: 0L) + 1L
                // R28-P2-2: Only clear retryable switches belonging to THIS machineId (never destroy machine A's
                // recoverable retry when a launcher denial arrives for machine B under the same manager!).
                val cachedSameMachine = state.value.assistantModels.loadedMachineId == machineId
                val retryKeys = retryablePendingSwitches.keys.filter { (mgr, eff, sKey) ->
                    val matchesMachine = sKey.machineId == machineId || (
                        sKey.machineId.isBlank() &&
                            cachedSameMachine &&
                            sKey == state.value.assistantModels.loadedSessionKey
                        )
                    eff == effectiveManager &&
                        matchesMachine &&
                        (mgr == ctx.manager || effectiveManager != null)
                }
                retryKeys.forEach { retryablePendingSwitches.remove(it) }
                if (!matchesCachedConcreteManagerLocked(state.value, ctx.manager, effectiveManager, pinnedEpoch) ||
                    !cachedSameMachine
                ) {
                    return@synchronized (newSnapVer to null)
                }
                modelsLoadSeq++
                modelsLoadJob?.cancel()
                modelsLoadJob = null
                inFlightModelsLoadManager = null
                inFlightModelsLoadEffectiveManager = null
                inFlightModelsLoadSessionKey = null
                inFlightModelsLoadLauncher = null
                inFlightModelsLoadRefresh = false
                state.update { cur ->
                    val prev = cur.assistantModels
                    cur.copy(
                        assistantModels = prev.copy(
                            launcherList = null,
                            selectedLauncherName = null,
                            selectedLauncherModels = null,
                            selectedLauncherModelsError = null,
                            launcherModelsLoading = false,
                            pendingSwitch = null,
                        ),
                    )
                }
                return@synchronized (newSnapVer to null)
            }
            if (section == ModelsRestrictedSection.LastGood) {
                val targetKey = sessionKey ?: ctx.activeSession?.key
                if (targetKey != null) {
                    val lgKey = effectiveManager to targetKey
                    val snapAdvanced = (lastGoodSnapshotVersions[lgKey] ?: 0L) != startSnapVer
                    val newerCommitted = fetchStartSeq <= 0L || (lastGoodCommittedFetchStartSeq[lgKey] ?: 0L) > fetchStartSeq
                    if (snapAdvanced && newerCommitted) {
                        return@synchronized null
                    }
                }
                var newSnapVer: Long? = null
                val newLgVer = if (targetKey != null) {
                    val lgKey = effectiveManager to targetKey
                    val ns = (lastGoodSnapshotVersions[lgKey] ?: 0L) + 1L
                    lastGoodSnapshotVersions[lgKey] = ns
                    newSnapVer = ns
                    if (fetchStartSeq > 0L) {
                        lastGoodCommittedFetchStartSeq[lgKey] = maxOf(lastGoodCommittedFetchStartSeq[lgKey] ?: 0L, fetchStartSeq)
                    }
                    val nextVer = (lastGoodRestrictedVersions[lgKey] ?: 0L) + 1L
                    lastGoodRestrictedVersions[lgKey] = nextVer
                    lastGoodCurrentlyDenied[lgKey] = true
                    nextVer
                } else {
                    null
                }
                if (targetKey == null ||
                    !matchesCachedConcreteManagerLocked(state.value, ctx.manager, effectiveManager, pinnedEpoch) ||
                    state.value.assistantModels.loadedSessionKey != targetKey
                ) {
                    return@synchronized (newSnapVer to newLgVer)
                }
                state.update { cur ->
                    cur.copy(assistantModels = cur.assistantModels.copy(lastGood = null))
                }
                return@synchronized (newSnapVer to newLgVer)
            }
            when (section) {
                ModelsRestrictedSection.Launchers, ModelsRestrictedSection.LastGood -> Unit
                ModelsRestrictedSection.Roles -> {
                    val snapAdvanced = rolesSnapshotVersion != startSnapVer
                    val newerCommitted = fetchStartSeq <= 0L || (rolesCommittedFetchStartSeq[effectiveManager] ?: 0L) > fetchStartSeq
                    if (snapAdvanced && newerCommitted) return@synchronized null
                }
                ModelsRestrictedSection.Readiness -> {
                    val snapAdvanced = readinessSnapshotVersion != startSnapVer
                    val newerCommitted = fetchStartSeq <= 0L || (readinessCommittedFetchStartSeq[effectiveManager] ?: 0L) > fetchStartSeq
                    if (snapAdvanced && newerCommitted) return@synchronized null
                }
            }
            if (!matchesCachedConcreteManagerLocked(state.value, ctx.manager, effectiveManager, pinnedEpoch)) return@synchronized null
            val (newSnapVer, bumpedDeniedVer) = when (section) {
                ModelsRestrictedSection.Launchers, ModelsRestrictedSection.LastGood -> null to null
                ModelsRestrictedSection.Roles -> {
                    rolesSnapshotVersion++
                    if (fetchStartSeq > 0L) {
                        rolesCommittedFetchStartSeq[effectiveManager] = maxOf(rolesCommittedFetchStartSeq[effectiveManager] ?: 0L, fetchStartSeq)
                    }
                    loadedRolesEpoch = -1L
                    rolesSnapshotVersion to bumpRolesDeniedVersionLocked(effectiveManager)
                }
                ModelsRestrictedSection.Readiness -> {
                    readinessSnapshotVersion++
                    if (fetchStartSeq > 0L) {
                        readinessCommittedFetchStartSeq[effectiveManager] = maxOf(readinessCommittedFetchStartSeq[effectiveManager] ?: 0L, fetchStartSeq)
                    }
                    loadedReadinessEpoch = -1L
                    readinessSnapshotVersion to null
                }
            }
            state.update { cur ->
                val prev = cur.assistantModels
                cur.copy(
                    assistantModels = when (section) {
                        ModelsRestrictedSection.Launchers, ModelsRestrictedSection.LastGood -> prev
                        ModelsRestrictedSection.Roles -> prev.copy(
                            rolesView = null,
                            rolesSupported = isForbidden,
                            rolesForbidden = isForbidden,
                        )
                        ModelsRestrictedSection.Readiness -> prev.copy(
                            readiness = null,
                            readinessSupported = isForbidden,
                            readinessForbidden = isForbidden,
                        )
                    },
                )
            }
            newSnapVer to bumpedDeniedVer
        }
    }

    /**
     * R22-P1-4: Matches manager-wide cached Models state by concrete manager identity so explicit manager A and
     * default manager resolving to A share restriction eviction while guarding default requests against stale epochs!
     */
    private fun matchesCachedConcreteManagerLocked(
        cur: SpatialUiState,
        reqManager: String?,
        effectiveManager: String?,
        reqPinnedEpoch: Long,
    ): Boolean {
        val prev = cur.assistantModels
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

    private fun bumpRolesDeniedVersionLocked(manager: String?): Long {
        val next = (rolesDeniedVersions[manager] ?: 0L) + 1L
        rolesDeniedVersions[manager] = next
        return next
    }

    private fun bumpRolesEpochLocked(manager: String?): Long {
        val next = (rolesWriteEpochs[manager] ?: 0L) + 1L
        rolesWriteEpochs[manager] = next
        return next
    }

    private fun bumpReadinessEpochLocked(manager: String?): Long {
        val next = (readinessWriteEpochs[manager] ?: 0L) + 1L
        readinessWriteEpochs[manager] = next
        return next
    }

    private fun isObsoleteDefaultManagerLocked(st: SpatialUiState): Boolean {
        val models = st.assistantModels
        val activeMgr = SpatialAssistantModelsModel.normalizeManager(st.activeAssistantSession?.manager)
        val hubGen = currentGenLocked()
        if (activeMgr != null || !models.loaded || models.loadedManager != null) return false
        if (defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)) return true
        return defaultManagerDiscovery.hasObservedLocked(hubGen) && (
            models.loadedPinnedManager != defaultManagerDiscovery.observedManagerLocked(hubGen) ||
                models.loadedPinnedManagerEpoch != defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
            )
    }

    private fun liveRowMatchesClearProvenanceLocked(
        cur: SpatialUiState,
        liveRow: Session?,
        manager: String?,
        effectiveManager: String?,
        expectedPinnedEpoch: Long,
    ): Boolean {
        if (liveRow == null) return false
        val normMgr = SpatialAssistantModelsModel.normalizeManager(manager)
        val normEffMgr = SpatialAssistantModelsModel.normalizeManager(effectiveManager)
        val rowMgr = SpatialAssistantModelsModel.normalizeManager(liveRow.manager)
        if (normMgr != null) return rowMgr == normMgr
        if (rowMgr != null) return normEffMgr != null && rowMgr == normEffMgr
        val hubGen = currentGenLocked()
        if (defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)) return false
        if (defaultManagerDiscovery.hasObservedLocked(hubGen)) {
            val obsMgr = SpatialAssistantModelsModel.normalizeManager(defaultManagerDiscovery.observedManagerLocked(hubGen))
            val obsEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
            return normEffMgr != null &&
                obsMgr == normEffMgr &&
                obsEpoch == expectedPinnedEpoch
        }
        return normEffMgr == null &&
            cur.assistantModels.loaded &&
            cur.assistantModels.loadedManager == null &&
            cur.assistantModels.loadedPinnedManager == null
    }

    private fun matchesSessionOwnerLocked(
        cur: SpatialUiState,
        manager: String?,
        effectiveManager: String?,
        expectedPinnedEpoch: Long,
    ): Boolean {
        val hubGen = currentGenLocked()
        if (manager == null && defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)) return false
        return manager != null || (
            cur.assistantModels.loaded &&
                cur.assistantModels.loadedManager == null &&
                cur.assistantModels.loadedPinnedManager == effectiveManager &&
                (!defaultManagerDiscovery.hasObservedLocked(hubGen) || (
                    defaultManagerDiscovery.observedManagerLocked(hubGen) == effectiveManager &&
                        cur.assistantModels.loadedPinnedManagerEpoch == defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen) &&
                        cur.assistantModels.loadedPinnedManagerEpoch == expectedPinnedEpoch
                    ))
            )
    }

    private fun matchesExpectedScopeLocked(
        st: SpatialUiState,
        expectedScope: SpatialModelsScopeToken?,
    ): Boolean {
        if (expectedScope == null) return true
        val models = st.assistantModels
        val activeSession = st.activeAssistantSession
        val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
        // P1-4: Always validate originating sessionKey in addition to manager + pinnedManager!
        return models.loadedManager == expectedScope.manager &&
            models.loadedPinnedManager == expectedScope.pinnedManager &&
            models.loadedSessionKey == expectedScope.sessionKey &&
            activeMgr == expectedScope.manager &&
            activeSession?.key == expectedScope.sessionKey
    }

    private fun matchesManagerAndActiveLocked(
        cur: SpatialUiState,
        manager: String?,
        effectiveManager: String?,
        expectedPinnedEpoch: Long,
        allowUnloaded: Boolean = false,
    ): Boolean {
        val activeMgr = SpatialAssistantModelsModel.normalizeManager(cur.activeAssistantSession?.manager)
        val loadedMatches = (allowUnloaded && !cur.assistantModels.loaded) || (
            cur.assistantModels.loadedManager == manager &&
                cur.assistantModels.loadedPinnedManager == effectiveManager
            )
        val hubGen = currentGenLocked()
        val observedEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
        // R18-P2-1: ALWAYS compare expectedPinnedEpoch against observedEpoch regardless of loaded state!
        val defaultMatches = manager != null ||
            (!defaultManagerDiscovery.hasObservedLocked(hubGen) && !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)) || (
                !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen) &&
                    effectiveManager == defaultManagerDiscovery.observedManagerLocked(hubGen) &&
                    expectedPinnedEpoch == observedEpoch &&
                    (!cur.assistantModels.loaded || cur.assistantModels.loadedPinnedManagerEpoch == observedEpoch)
                )
        return loadedMatches && activeMgr == manager && defaultMatches
    }

    private fun matchesSessionAndActiveLocked(
        cur: SpatialUiState,
        manager: String?,
        effectiveManager: String?,
        sessionKey: SessionKey?,
        expectedPinnedEpoch: Long,
    ): Boolean {
        val activeSession = cur.activeAssistantSession
        val activeMgr = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
        val loadedMatches = !cur.assistantModels.loaded || (
            cur.assistantModels.loadedManager == manager &&
                cur.assistantModels.loadedPinnedManager == effectiveManager &&
                cur.assistantModels.loadedSessionKey == sessionKey &&
                cur.assistantModels.loadedIsMainSession == isMainAssistantSession(cur, activeSession)
            )
        val hubGen = currentGenLocked()
        val observedEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
        // R18-P2-1: ALWAYS compare expectedPinnedEpoch against observedEpoch regardless of loaded state!
        val defaultMatches = manager != null ||
            (!defaultManagerDiscovery.hasObservedLocked(hubGen) && !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)) || (
                !defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen) &&
                    effectiveManager == defaultManagerDiscovery.observedManagerLocked(hubGen) &&
                    expectedPinnedEpoch == observedEpoch &&
                    (!cur.assistantModels.loaded || cur.assistantModels.loadedPinnedManagerEpoch == observedEpoch)
                )
        return loadedMatches && activeMgr == manager && activeSession?.key == sessionKey && defaultMatches
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun fetchDefaultManagerId(hubGen: Long, discoverySeq: Long = 0L): String? {
        defaultManagerIdOverride?.let { return it() }
        val (connection, token, baseUrl) = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
            val conn = activeLiveConnectionLocked()
            val tok = activeTokenLocked()?.takeIf(String::isNotBlank)
            val url = conn?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            Triple(conn, tok, url)
        }
        if (connection == null || token == null || baseUrl == null) return null
        val root = baseUrl.trimEnd('/').toHttpUrlOrNull()
            ?: throw HubFailure(HubError.Unreachable, "invalid hub url", retryable = false)
        val req = Request.Builder()
            .url(root.newBuilder().addPathSegment("api").addPathSegment("v1").addPathSegment("managers").build())
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .get()
            .build()
        val call = connection.http.client.newCall(req)
        val response = suspendCancellableCoroutine<Response> { cont ->
            cont.invokeOnCancellation { call.cancel() }
            call.enqueue(
                object : Callback {
                    override fun onFailure(call: Call, e: IOException) {
                        if (cont.isActive) cont.resumeWithException(HubFailure.from(e))
                    }

                    override fun onResponse(call: Call, response: Response) {
                        if (cont.isActive) {
                            cont.resume(response) { _, value, _ -> value.close() }
                        } else {
                            response.close()
                        }
                    }
                },
            )
        }
        return response.use { res ->
            val currentOk = synchronized(hubStorageLock) {
                currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
            }
            if (!currentOk) throw CancellationException("Hub connection superseded")
            if (!res.isSuccessful) {
                val failure = HubFailure.from(res)
                if ((failure.status == 404 && !failure.code.equals("no_manager", ignoreCase = true)) ||
                    failure.status == 405 ||
                    failure.status == 501
                ) {
                    return@use null
                }
                throw failure
            }
            val text = res.body?.string().orEmpty()
            if (text.isBlank()) {
                throw HubFailure(HubError.Protocol, "empty managers JSON", retryable = false)
            }
            val obj = try {
                JsonCodec.parseToJsonElement(text).jsonObject
            } catch (e: Exception) {
                throw HubFailure(HubError.Protocol, "invalid managers JSON", retryable = false, cause = e)
            }
            val (resolvedDefault, segmentsByManager) = parseDefaultManagerRoster(obj)
            if (segmentsByManager.isNotEmpty()) {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                        val effSeq = if (discoverySeq > 0L) discoverySeq else defaultManagerDiscovery.nextSeqLocked()
                        defaultManagerDiscovery.recordManagerSegmentsLocked(hubGen, effSeq, segmentsByManager)
                    }
                }
            }
            resolvedDefault
        }
    }

    internal fun parseDefaultManagerRoster(obj: JsonObject): Pair<String?, Map<String, Boolean>> {
        // P2-8 / R37-P2-1 / R38-P2-4 / R38-P2-12: Resolve default manager ID consistently with HubManagers.kt:81-82,
        // reject duplicate/ambiguous rosters across ALL manager rows, and extract per-manager `assistant_segments`!
        val hasTopDefault = obj.containsKey("default")
        val topDefault = if (hasTopDefault) {
            val defEl = obj["default"]
            if (defEl !is JsonPrimitive || !defEl.isString || defEl.content.isBlank()) {
                throw HubFailure(HubError.Protocol, "malformed default manager id", retryable = false)
            }
            defEl.content
        } else {
            null
        }
        val managersEl = obj["managers"]
        if (managersEl == null) {
            if (!hasTopDefault) {
                throw HubFailure(HubError.Protocol, "malformed managers response", retryable = false)
            }
            return topDefault to emptyMap()
        }
        val managersArr = managersEl as? JsonArray
            ?: throw HubFailure(HubError.Protocol, "malformed managers array", retryable = false)
        var flaggedCount = 0
        var flaggedId: String? = null
        val seenIds = HashSet<String>()
        val segmentsByManager = LinkedHashMap<String, Boolean>()
        for (el in managersArr) {
            val mObj = el as? JsonObject
                ?: throw HubFailure(HubError.Protocol, "malformed manager entry", retryable = false)
            val id = (mObj["id"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank)
            if (id != null && !seenIds.add(id)) {
                throw HubFailure(HubError.Protocol, "duplicate manager entry", retryable = false)
            }
            if (id != null) {
                (mObj["assistant_segments"] as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull?.let { segFlag ->
                    segmentsByManager[id] = segFlag
                }
            }
            val isRowDefault = (mObj["default"] as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull == true
            if (topDefault == null && isRowDefault) {
                if (id == null) {
                    throw HubFailure(HubError.Protocol, "flagged default manager missing id", retryable = false)
                }
                flaggedCount++
                if (flaggedCount > 1) {
                    throw HubFailure(HubError.Protocol, "ambiguous default managers", retryable = false)
                }
                flaggedId = id
            }
        }
        if (topDefault != null) return topDefault to segmentsByManager
        if (flaggedCount == 1) return flaggedId to segmentsByManager
        if (managersArr.isNotEmpty()) {
            throw HubFailure(HubError.Protocol, "ambiguous managers roster without default", retryable = false)
        }
        return null to segmentsByManager
    }

    internal fun parseDefaultManagerId(obj: JsonObject): String? =
        parseDefaultManagerRoster(obj).first

    /**
     * R38-P2-11: Strict manual validator for `proto.ModelPick` wire objects so tolerant `WireSerializer` never
     * silently drops malformed optional fields such as `"pinned": "true"` or `"model": 17`!
     */
    private fun parseStrictModelPick(pickObj: JsonObject): ModelPick {
        val launcherEl = pickObj["launcher"] as? JsonPrimitive
        val launcher = launcherEl?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank)
            ?: throw HubFailure(HubError.Protocol, "launcherless or malformed model_pick launcher", retryable = false)
        fun strictOptionalString(field: String): String? {
            val el = pickObj[field] ?: return null
            if (el is JsonNull) return null
            val prim = el as? JsonPrimitive
            if (prim == null || !prim.isString) {
                throw HubFailure(HubError.Protocol, "malformed model_pick $field", retryable = false)
            }
            return prim.content
        }
        val pinnedEl = pickObj["pinned"]
        val pinned = when (pinnedEl) {
            null, is JsonNull -> false
            is JsonPrimitive -> {
                if (pinnedEl.isString || pinnedEl.booleanOrNull == null) {
                    throw HubFailure(HubError.Protocol, "malformed model_pick pinned", retryable = false)
                }
                pinnedEl.booleanOrNull == true
            }
            else -> throw HubFailure(HubError.Protocol, "malformed model_pick pinned", retryable = false)
        }
        return ModelPick(
            launcher = launcher,
            model = strictOptionalString("model"),
            effort = strictOptionalString("effort"),
            runtime = strictOptionalString("runtime"),
            channel = strictOptionalString("channel"),
            pinned = pinned,
        )
    }

    /**
     * R37-P2-18 / R38-P2-11: Strict parser for `PUT /api/v1/assistant/conversations/{id}/model` (both pick save & pin
     * toggle), matching `server/internal/assistant/models/model_pick.go:1484` (`{"ok": true, "model_pick": ...}`).
     * Requires explicit non-string boolean `ok == true`, strictly typed `model_pick` fields (no tolerant dropping of
     * malformed optional fields!), non-blank `launcher`, and matching `pinned` when [expectedPinned] is supplied!
     */
    internal fun parseModelPickMutationResponse(
        text: String,
        expectedPinned: Boolean? = null,
    ): ModelPick {
        if (text.isBlank()) {
            throw HubFailure(HubError.Protocol, "empty model pick response", retryable = false)
        }
        val obj = try {
            JsonCodec.parseToJsonElement(text).jsonObject
        } catch (e: Exception) {
            throw HubFailure(HubError.Protocol, "invalid model pick JSON", retryable = false, cause = e)
        }
        val okPrim = obj["ok"] as? JsonPrimitive
        val okVal = okPrim?.takeUnless { it.isString }?.booleanOrNull
        if (okVal != true) {
            throw HubFailure(HubError.Protocol, "malformed model pick ok flag", retryable = false)
        }
        val pickObj = obj["model_pick"] as? JsonObject
            ?: throw HubFailure(HubError.Protocol, "missing model_pick object", retryable = false)
        val decoded = parseStrictModelPick(pickObj)
        if (expectedPinned != null && decoded.pinned != expectedPinned) {
            throw HubFailure(HubError.Protocol, "mismatched pinned model_pick response", retryable = false)
        }
        return decoded
    }

    private fun handleUncertainPickMutationProtocolError(
        ctx: RequestContext,
        sessionKey: SessionKey,
        error: Throwable,
    ) {
        val (_, errDetail) = SpatialAssistantModelsModel.classifyError(error)
        var reconcileEpoch = ctx.startPinnedManagerEpoch
        var shouldReconcile = !ctx.demoMode
        var originLocalMutSeq: Long? = null
        synchronized(hubStorageLock) {
            if (isCurrentMutationLocked(ctx.hubGen, ctx.seq)) {
                originLocalMutSeq = sessionLocalMutationSeqLocked?.invoke(sessionKey)
                val cur = state.value
                val ownerMatchesNow = matchesSessionOwnerLocked(cur, ctx.manager, ctx.effectiveManager, ctx.startPinnedManagerEpoch)
                if (!ctx.demoMode && ctx.manager == null && !ownerMatchesNow) {
                    val invalidatedNow = defaultManagerDiscovery.isOwnershipInvalidatedLocked(ctx.hubGen)
                    val observedNow = defaultManagerDiscovery.hasObservedLocked(ctx.hubGen)
                    if (!invalidatedNow && observedNow && defaultManagerDiscovery.observedManagerLocked(ctx.hubGen) == ctx.effectiveManager) {
                        reconcileEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(ctx.hubGen)
                    } else if (invalidatedNow || !observedNow) {
                        pendingDeferredSessionReconciles[ctx.effectiveManager to sessionKey] = DeferredSessionReconcileEntry(
                            hubGen = ctx.hubGen,
                            manager = ctx.manager,
                            kind = DeferredSessionReconcileKind.Generic,
                            expectedSupersededPick = null,
                            mutationSeq = ctx.seq,
                            localMutationSeq = originLocalMutSeq,
                        )
                        shouldReconcile = false
                    }
                }
            } else {
                shouldReconcile = false
            }
        }
        finishError(ctx, SpatialAssistantModelsErrorKind.Failed, errDetail, sessionScoped = true)
        if (shouldReconcile) {
            launchAuthoritativeSessionReconcile(
                scope = ctx.scope,
                hubGen = ctx.hubGen,
                sessionKey = sessionKey,
                expectedManager = ctx.manager,
                expectedEffectiveManager = ctx.effectiveManager,
                expectedDefaultEpoch = reconcileEpoch,
                reconcileKind = DeferredSessionReconcileKind.Generic,
                mutationSeq = ctx.seq,
                expectedLocalMutationSeq = originLocalMutSeq,
            )
        }
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun putModelPick(
        hubGen: Long,
        manager: String?,
        session: SessionKey,
        pick: ModelPick,
        fallbackApi: AssistantManagement,
    ): ModelPick {
        if (assistantManagementOverride != null && assistantManagementOverride !is HttpAssistantManagement) {
            val kept = fallbackApi.setModelPick(session, pick)
            if (kept.launcher.isBlank()) {
                throw HubFailure(HubError.Protocol, "launcherless model_pick response", retryable = false)
            }
            return kept
        }
        val (connection, token, baseUrl) = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
            val conn = activeLiveConnectionLocked()
            val tok = activeTokenLocked()?.takeIf(String::isNotBlank)
            val url = conn?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            Triple(conn, tok, url)
        }
        if (connection == null || token == null || baseUrl == null) {
            val kept = fallbackApi.setModelPick(session, pick)
            if (kept.launcher.isBlank()) {
                throw HubFailure(HubError.Protocol, "launcherless model_pick response", retryable = false)
            }
            return kept
        }
        val root = baseUrl.trimEnd('/').toHttpUrlOrNull()
            ?: throw HubFailure(HubError.Unreachable, "invalid hub url", retryable = false)
        val url = root.newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("assistant")
            .addPathSegment("conversations")
            .addPathSegment(session.sessionId)
            .addPathSegment("model")
            .build()
        val payload = JsonObject(
            buildMap {
                put("launcher", JsonPrimitive(pick.launcher))
                pick.model?.takeIf(String::isNotBlank)?.let { put("model", JsonPrimitive(it)) }
                pick.effort?.takeIf(String::isNotBlank)?.let { put("effort", JsonPrimitive(it)) }
                pick.runtime?.takeIf(String::isNotBlank)?.let { put("runtime", JsonPrimitive(it)) }
                pick.channel?.takeIf(String::isNotBlank)?.let { put("channel", JsonPrimitive(it)) }
                if (session.machineId.isNotBlank()) put("machine_id", JsonPrimitive(session.machineId))
            },
        )
        val body = payload.toString().toRequestBody("application/json; charset=utf-8".toMediaType())
        val reqBuilder = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .put(body)
        manager?.takeIf(String::isNotBlank)?.let { reqBuilder.header(ManagerHeader, it) }
        val modelPickClient = buildLastGoodHttpClient(connection.http.client)
        val call = modelPickClient.newCall(reqBuilder.build())
        val response = suspendCancellableCoroutine<Response> { cont ->
            cont.invokeOnCancellation { call.cancel() }
            call.enqueue(
                object : Callback {
                    override fun onFailure(call: Call, e: IOException) {
                        if (cont.isActive) cont.resumeWithException(HubFailure.from(e))
                    }

                    override fun onResponse(call: Call, response: Response) {
                        if (cont.isActive) {
                            cont.resume(response) { _, value, _ -> value.close() }
                        } else {
                            response.close()
                        }
                    }
                },
            )
        }
        return response.use { res ->
            val currentOk = synchronized(hubStorageLock) {
                currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
            }
            if (!currentOk) throw CancellationException("Hub connection superseded")
            if (!res.isSuccessful) {
                throw HubFailure.from(res)
            }
            parseModelPickMutationResponse(res.body?.string().orEmpty(), expectedPinned = null)
        }
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun putModelPickPinned(
        hubGen: Long,
        manager: String?,
        session: SessionKey,
        pinned: Boolean,
        fallbackApi: AssistantManagement,
        beforeEnqueueLocked: (() -> Boolean)? = null,
    ): ModelPick {
        if (assistantManagementOverride != null && assistantManagementOverride !is HttpAssistantManagement) {
            if (beforeEnqueueLocked != null) {
                val allowed = synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
                    beforeEnqueueLocked()
                }
                if (!allowed) throw SpatialDispatchAbortedException()
            }
            val kept = fallbackApi.setModelPickPinned(session, pinned)
            if (kept.launcher.isBlank() || kept.pinned != pinned) {
                throw HubFailure(HubError.Protocol, "malformed pinned model_pick response", retryable = false)
            }
            return kept
        }
        val (connection, token, baseUrl) = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
            val conn = activeLiveConnectionLocked()
            val tok = activeTokenLocked()?.takeIf(String::isNotBlank)
            val url = conn?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            Triple(conn, tok, url)
        }
        if (connection == null || token == null || baseUrl == null) {
            if (beforeEnqueueLocked != null) {
                val allowed = synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
                    beforeEnqueueLocked()
                }
                if (!allowed) throw SpatialDispatchAbortedException()
            }
            val kept = fallbackApi.setModelPickPinned(session, pinned)
            if (kept.launcher.isBlank() || kept.pinned != pinned) {
                throw HubFailure(HubError.Protocol, "malformed pinned model_pick response", retryable = false)
            }
            return kept
        }
        val root = baseUrl.trimEnd('/').toHttpUrlOrNull()
            ?: throw HubFailure(HubError.Unreachable, "invalid hub url", retryable = false)
        val url = root.newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("assistant")
            .addPathSegment("conversations")
            .addPathSegment(session.sessionId)
            .addPathSegment("model")
            .build()
        val payload = JsonObject(
            buildMap {
                put("pinned", JsonPrimitive(pinned))
                if (session.machineId.isNotBlank()) put("machine_id", JsonPrimitive(session.machineId))
            },
        )
        val body = payload.toString().toRequestBody("application/json; charset=utf-8".toMediaType())
        val reqBuilder = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .put(body)
        manager?.takeIf(String::isNotBlank)?.let { reqBuilder.header(ManagerHeader, it) }
        val modelPickClient = buildLastGoodHttpClient(connection.http.client)
        val call = modelPickClient.newCall(reqBuilder.build())
        val responseDeferred = CompletableDeferred<Response>()
        val callback = object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                responseDeferred.completeExceptionally(HubFailure.from(e))
            }

            override fun onResponse(call: Call, response: Response) {
                if (!responseDeferred.complete(response)) {
                    response.close()
                }
            }
        }
        // R43-P1-3: Revalidate rendered pick, event seq, owner, session, and mutation atomically in the EXACT same
        // hubStorageLock critical section as non-suspending `call.enqueue(callback)`!
        if (beforeEnqueueLocked != null) {
            val outcome = synchronized(hubStorageLock) {
                when {
                    currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection -> -1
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
        return response.use { res ->
            val currentOk = synchronized(hubStorageLock) {
                currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
            }
            if (!currentOk) throw CancellationException("Hub connection superseded")
            if (!res.isSuccessful) {
                throw HubFailure.from(res)
            }
            parseModelPickMutationResponse(res.body?.string().orEmpty(), expectedPinned = pinned)
        }
    }

    /**
     * R43-P1-3: Dispatches `DELETE /api/v1/assistant/conversations/{sessionId}/model` with an atomic
     * `beforeEnqueueLocked` fence under `hubStorageLock` so a replacement pick observed via WebSocket right before
     * enqueue aborts cleanly with ZERO wire mutation!
     */
    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun deleteModelPick(
        hubGen: Long,
        manager: String?,
        session: SessionKey,
        fallbackApi: AssistantManagement,
        beforeEnqueueLocked: (() -> Boolean)? = null,
    ) {
        if (assistantManagementOverride != null && assistantManagementOverride !is HttpAssistantManagement) {
            if (beforeEnqueueLocked != null) {
                val allowed = synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
                    beforeEnqueueLocked()
                }
                if (!allowed) throw SpatialDispatchAbortedException()
            }
            fallbackApi.clearModelPick(session)
            return
        }
        val (connection, token, baseUrl) = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
            val conn = activeLiveConnectionLocked()
            val tok = activeTokenLocked()?.takeIf(String::isNotBlank)
            val url = conn?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            Triple(conn, tok, url)
        }
        if (connection == null || token == null || baseUrl == null) {
            if (beforeEnqueueLocked != null) {
                val allowed = synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
                    beforeEnqueueLocked()
                }
                if (!allowed) throw SpatialDispatchAbortedException()
            }
            fallbackApi.clearModelPick(session)
            return
        }
        val root = baseUrl.trimEnd('/').toHttpUrlOrNull()
            ?: throw HubFailure(HubError.Unreachable, "invalid hub url", retryable = false)
        val reqBuilder = Request.Builder()
            .url(deleteModelPickUrl(root, session))
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .delete()
        manager?.takeIf(String::isNotBlank)?.let { reqBuilder.header(ManagerHeader, it) }
        val modelPickClient = buildLastGoodHttpClient(connection.http.client)
        val call = modelPickClient.newCall(reqBuilder.build())
        val responseDeferred = CompletableDeferred<Response>()
        val callback = object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                responseDeferred.completeExceptionally(HubFailure.from(e))
            }

            override fun onResponse(call: Call, response: Response) {
                if (!responseDeferred.complete(response)) {
                    response.close()
                }
            }
        }
        if (beforeEnqueueLocked != null) {
            val outcome = synchronized(hubStorageLock) {
                when {
                    currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection -> -1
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
            val currentOk = synchronized(hubStorageLock) {
                currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
            }
            if (!currentOk) throw CancellationException("Hub connection superseded")
            if (!res.isSuccessful) {
                throw HubFailure.from(res)
            }
        }
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun fetchLastGoodModel(
        hubGen: Long,
        manager: String?,
        session: SessionKey,
        fallbackApi: AssistantManagement,
    ): LastGoodSpec? {
        if (assistantManagementOverride != null) return fallbackApi.lastGoodModel(session)
        val (connection, token, baseUrl) = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
            val conn = activeLiveConnectionLocked()
            val tok = activeTokenLocked()?.takeIf(String::isNotBlank)
            val url = conn?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            Triple(conn, tok, url)
        }
        if (connection == null || token == null || baseUrl == null) return fallbackApi.lastGoodModel(session)
        val root = baseUrl.trimEnd('/').toHttpUrlOrNull()
            ?: throw HubFailure(HubError.Unreachable, "invalid hub url", retryable = false)
        val url = root.newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("assistant")
            .addPathSegment("conversations")
            .addPathSegment(session.sessionId)
            .addPathSegment("model")
            .addPathSegment("last-good")
            .build()
        val reqBuilder = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .get()
        manager?.takeIf(String::isNotBlank)?.let { reqBuilder.header(ManagerHeader, it) }
        // P2-10: Match HttpAssistantManagement.modelPickHttp (40s read timeout for 30s server restore budget).
        val modelPickClient = buildLastGoodHttpClient(connection.http.client)
        val call = modelPickClient.newCall(reqBuilder.build())
        val response = suspendCancellableCoroutine<Response> { cont ->
            cont.invokeOnCancellation { call.cancel() }
            call.enqueue(
                object : Callback {
                    override fun onFailure(call: Call, e: IOException) {
                        if (cont.isActive) cont.resumeWithException(HubFailure.from(e))
                    }

                    override fun onResponse(call: Call, response: Response) {
                        if (cont.isActive) {
                            cont.resume(response) { _, value, _ -> value.close() }
                        } else {
                            response.close()
                        }
                    }
                },
            )
        }
        return response.use { res ->
            val currentOk = synchronized(hubStorageLock) {
                currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
            }
            if (!currentOk) throw CancellationException("Hub connection superseded")
            if (!res.isSuccessful) {
                val failure = HubFailure.from(res)
                if (isPlainLastGoodNotFound(failure)) return@use null
                throw failure
            }
            parseLastGoodResponse(res.body?.string().orEmpty())
        }
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun postRestoreLastGoodModel(
        hubGen: Long,
        manager: String?,
        session: SessionKey,
        fallbackApi: AssistantManagement,
    ): LastGoodRestore? {
        if (assistantManagementOverride != null) return fallbackApi.restoreLastGoodModel(session)
        val (connection, token, baseUrl) = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
            val conn = activeLiveConnectionLocked()
            val tok = activeTokenLocked()?.takeIf(String::isNotBlank)
            val url = conn?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            Triple(conn, tok, url)
        }
        if (connection == null || token == null || baseUrl == null) return fallbackApi.restoreLastGoodModel(session)
        val root = baseUrl.trimEnd('/').toHttpUrlOrNull()
            ?: throw HubFailure(HubError.Unreachable, "invalid hub url", retryable = false)
        val url = root.newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("assistant")
            .addPathSegment("conversations")
            .addPathSegment(session.sessionId)
            .addPathSegment("model")
            .addPathSegment("restore")
            .build()
        val body = "{}".toRequestBody("application/json; charset=utf-8".toMediaType())
        val reqBuilder = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .post(body)
        manager?.takeIf(String::isNotBlank)?.let { reqBuilder.header(ManagerHeader, it) }
        // P2-10: Match HttpAssistantManagement.modelPickHttp (40s read timeout for 30s server restore budget).
        val modelPickClient = buildLastGoodHttpClient(connection.http.client)
        val call = modelPickClient.newCall(reqBuilder.build())
        val response = suspendCancellableCoroutine<Response> { cont ->
            cont.invokeOnCancellation { call.cancel() }
            call.enqueue(
                object : Callback {
                    override fun onFailure(call: Call, e: IOException) {
                        if (cont.isActive) cont.resumeWithException(HubFailure.from(e))
                    }

                    override fun onResponse(call: Call, response: Response) {
                        if (cont.isActive) {
                            cont.resume(response) { _, value, _ -> value.close() }
                        } else {
                            response.close()
                        }
                    }
                },
            )
        }
        return response.use { res ->
            val currentOk = synchronized(hubStorageLock) {
                currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
            }
            if (!currentOk) throw CancellationException("Hub connection superseded")
            if (!res.isSuccessful) {
                val failure = HubFailure.from(res)
                if (isPlainLastGoodNotFound(failure)) return@use null
                throw failure
            }
            parseRestoreLastGoodResponse(res.body?.string().orEmpty())
        }
    }

    internal fun isPlainLastGoodNotFound(failure: HubFailure): Boolean =
        failure.status == 404 && !failure.code.equals("no_manager", ignoreCase = true)

    internal fun parseLastGoodResponse(text: String): LastGoodSpec? {
        if (text.isBlank()) return null
        val obj = try {
            JsonCodec.parseToJsonElement(text).jsonObject
        } catch (e: Exception) {
            throw HubFailure(HubError.Protocol, "invalid last-good JSON", retryable = false, cause = e)
        }
        val rawEl = obj["last_good"] ?: return null
        if (rawEl is kotlinx.serialization.json.JsonNull) return null
        val lg = rawEl as? JsonObject
            ?: throw HubFailure(HubError.Protocol, "invalid last_good payload", retryable = false)
        return try {
            JsonCodec.decodeFromJsonElement<LastGoodSpec>(lg)
        } catch (e: Exception) {
            throw HubFailure(HubError.Protocol, "invalid last_good payload", retryable = false, cause = e)
        }
    }

    private fun pendingSwitchPermissionModeMatches(
        pending: SpatialPendingSwitch,
        session: Session?,
    ): Boolean {
        val curMode = SpatialAssistantModelsModel.normalizePermissionMode(session?.permissionMode)
        return curMode == SpatialAssistantModelsModel.normalizePermissionMode(pending.sourcePermissionMode) &&
            curMode == SpatialAssistantModelsModel.normalizePermissionMode(pending.request.permissionMode)
    }

    internal fun parseConversationSwitchSubmitPhase(
        text: String,
        expectedOperationId: String? = null,
    ): String {
        // R37-P2-19: Correlate the returned `operation_id` with the submitted operation (per
        // `assistant/convswitch/logical_http.go:64-68`), and raise `SpatialUncertainSwitchReceiptException` on
        // malformed/mismatched 2xx receipts so `pendingSwitch` is retained for idempotent retry!
        if (text.isBlank()) {
            throw SpatialUncertainSwitchReceiptException("empty conversation switch response")
        }
        val obj = try {
            JsonCodec.parseToJsonElement(text).jsonObject
        } catch (e: Exception) {
            throw SpatialUncertainSwitchReceiptException("invalid conversation switch JSON", cause = e)
        }
        if (expectedOperationId != null) {
            val opPrim = obj["operation_id"] as? JsonPrimitive
            val returnedOpId = opPrim?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank)
                ?: throw SpatialUncertainSwitchReceiptException("missing conversation switch operation_id")
            if (returnedOpId != expectedOperationId) {
                throw SpatialUncertainSwitchReceiptException("mismatched conversation switch operation_id")
            }
        }
        val phasePrim = obj["phase"] as? JsonPrimitive
        return phasePrim?.takeIf { it.isString }?.content?.trim()?.lowercase()?.takeIf(String::isNotEmpty)
            ?: throw SpatialUncertainSwitchReceiptException("missing conversation switch phase")
    }

    internal fun isAcceptedSwitchSubmitPhase(phase: String): Boolean =
        phase.trim().lowercase() in setOf(
            "accepted",
            "pending",
            "preparing",
            "prepared",
            "in_doubt",
            "activating",
            "active",
            "running",
            "succeeded",
            "completed",
            "committed",
        )

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun postConversationSwitch(
        hubGen: Long,
        manager: String?,
        session: SessionKey,
        request: ConversationSwitchRequest,
        fallbackApi: AssistantManagement,
        beforeEnqueueLocked: (() -> Boolean)? = null,
    ): String? {
        onBeforeSwitchEnqueueForTest?.invoke()
        submitConversationSwitchReceiptOverride?.let { receiptOverride ->
            if (beforeEnqueueLocked != null) {
                val allowed = synchronized(hubStorageLock) {
                    currentGenLocked() == hubGen && beforeEnqueueLocked()
                }
                if (!allowed) throw SpatialDispatchAbortedException()
            }
            val (returnedOpId, returnedPhase) = receiptOverride(session, request)
            if (returnedOpId.isNullOrBlank() || returnedOpId != request.operationId) {
                throw SpatialUncertainSwitchReceiptException("mismatched conversation switch operation_id")
            }
            val cleanPhase = returnedPhase?.trim()?.lowercase()?.takeIf(String::isNotEmpty)
                ?: throw SpatialUncertainSwitchReceiptException("missing conversation switch phase")
            return cleanPhase
        }
        submitConversationSwitchPhaseOverride?.let { overrideFn ->
            if (beforeEnqueueLocked != null) {
                val allowed = synchronized(hubStorageLock) {
                    currentGenLocked() == hubGen && beforeEnqueueLocked()
                }
                if (!allowed) throw SpatialDispatchAbortedException()
            }
            return overrideFn(session, request).trim().lowercase()
        }
        if (assistantManagementOverride != null && assistantManagementOverride !is HttpAssistantManagement) {
            if (beforeEnqueueLocked != null) {
                val allowed = synchronized(hubStorageLock) {
                    currentGenLocked() == hubGen && beforeEnqueueLocked()
                }
                if (!allowed) throw SpatialDispatchAbortedException()
            }
            fallbackApi.submitConversationSwitch(session, request)
            return null
        }
        val (connection, token, baseUrl) = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen) throw CancellationException("Hub connection superseded")
            val conn = activeLiveConnectionLocked()
            val tok = activeTokenLocked()?.takeIf(String::isNotBlank)
            val url = conn?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            Triple(conn, tok, url)
        }
        if (connection == null || token == null || baseUrl == null) {
            if (beforeEnqueueLocked != null) {
                val allowed = synchronized(hubStorageLock) {
                    currentGenLocked() == hubGen && beforeEnqueueLocked()
                }
                if (!allowed) throw SpatialDispatchAbortedException()
            }
            fallbackApi.submitConversationSwitch(session, request)
            return null
        }
        val root = baseUrl.trimEnd('/').toHttpUrlOrNull()
            ?: throw HubFailure(HubError.Unreachable, "invalid hub url", retryable = false)
        val url = root.newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("assistant")
            .addPathSegment("conversations")
            .addPathSegment(session.sessionId)
            .addPathSegment("switch")
            .build()
        val payload = JsonObject(
            buildMap {
                put("operation_id", JsonPrimitive(request.operationId))
                put("expected_epoch", JsonPrimitive(request.expectedEpoch))
                put("source_machine_id", JsonPrimitive(request.sourceMachineId))
                put("machine_id", JsonPrimitive(request.machineId))
                put("launcher", JsonPrimitive(request.launcher))
                request.model?.takeIf(String::isNotBlank)?.let { put("model", JsonPrimitive(it)) }
                request.effort?.takeIf(String::isNotBlank)?.let { put("effort", JsonPrimitive(it)) }
                request.permissionMode?.takeIf(String::isNotBlank)?.let { put("permission_mode", JsonPrimitive(it)) }
            },
        )
        val body = payload.toString().toRequestBody("application/json; charset=utf-8".toMediaType())
        val reqBuilder = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .post(body)
        manager?.takeIf(String::isNotBlank)?.let { reqBuilder.header(ManagerHeader, it) }
        val compactClient = connection.http.client.newBuilder()
            .followRedirects(false)
            .followSslRedirects(false)
            .retryOnConnectionFailure(false)
            .build()
        val call = compactClient.newCall(reqBuilder.build())
        val responseDeferred = CompletableDeferred<Response>()
        val callback = object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                responseDeferred.completeExceptionally(HubFailure.from(e))
            }

            override fun onResponse(call: Call, response: Response) {
                if (!responseDeferred.complete(response)) {
                    response.close()
                }
            }
        }
        // R36-P1-3: Revalidate permission mode, active session, launcher eligibility, and ownership in the EXACT
        // same hubStorageLock critical section as non-suspending `call.enqueue(callback)`!
        if (beforeEnqueueLocked != null) {
            val outcome = synchronized(hubStorageLock) {
                when {
                    currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection -> -1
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
        return response.use { res ->
            val currentOk = synchronized(hubStorageLock) {
                currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
            }
            if (!currentOk) throw CancellationException("Hub connection superseded")
            if (!res.isSuccessful) {
                throw HubFailure.from(res)
            }
            parseConversationSwitchSubmitPhase(
                text = res.body?.string().orEmpty(),
                expectedOperationId = request.operationId,
            )
        }
    }

    internal fun parseRestoreLastGoodResponse(text: String): LastGoodRestore {
        if (text.isBlank()) {
            throw HubFailure(HubError.Protocol, "empty restore response", retryable = false)
        }
        val obj = try {
            JsonCodec.parseToJsonElement(text).jsonObject
        } catch (e: Exception) {
            throw HubFailure(HubError.Protocol, "invalid restore JSON", retryable = false, cause = e)
        }
        // R36-P2-13: Require explicit boolean `ok` and (when `ok=true`) valid `model_pick` + `last_good` objects
        // matching `server/internal/assistant/models/execution_lastgood.go:187`!
        val okPrim = obj["ok"] as? JsonPrimitive
        val okVal = okPrim?.takeUnless { it.isString }?.booleanOrNull
            ?: throw HubFailure(HubError.Protocol, "malformed restore ok flag", retryable = false)
        val decoded = try {
            JsonCodec.decodeFromJsonElement<LastGoodRestore>(obj)
        } catch (e: Exception) {
            throw HubFailure(HubError.Protocol, "invalid restore JSON", retryable = false, cause = e)
        }
        if (okVal) {
            val pickObj = obj["model_pick"] as? JsonObject
                ?: throw HubFailure(HubError.Protocol, "malformed restore payload", retryable = false)
            if (obj["last_good"] !is JsonObject) {
                throw HubFailure(HubError.Protocol, "malformed restore payload", retryable = false)
            }
            // R37-P2-17 / R38-P2-11: Strictly validate every field of `model_pick` (no tolerant field dropping)!
            val strictPick = parseStrictModelPick(pickObj)
            val lg = decoded.lastGood
            val lgValid = lg != null &&
                !lg.spec.runtime.isNullOrBlank() &&
                !lg.spec.channel.isNullOrBlank()
            if (!lgValid) {
                throw HubFailure(HubError.Protocol, "incomplete restore payload", retryable = false)
            }
            return decoded.copy(modelPick = strictPick)
        }
        return decoded
    }

    private fun emitValidationError(expectedHubGen: Long?, kind: SpatialAssistantModelsErrorKind) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            emitValidationErrorLocked(kind)
        }
    }

    private fun emitValidationErrorLocked(kind: SpatialAssistantModelsErrorKind) {
        state.update { cur ->
            cur.copy(
                assistantModels = cur.assistantModels.copy(
                    feedbackKind = null,
                    feedbackErrorKind = kind,
                    feedbackDetail = null,
                    feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                ),
            )
        }
    }

    private suspend fun <T> fetchSection(block: suspend () -> T): SectionResult<T> = try {
        SectionResult.Loaded(block())
    } catch (ce: CancellationException) {
        throw ce
    } catch (_: UnsupportedOperationException) {
        SectionResult.Unsupported
    } catch (f: HubFailure) {
        when {
            f.status == 403 -> SectionResult.Forbidden
            // P2-6: Preserve coded 404 `no_manager` as a failed load instead of clearing cache / marking unsupported!
            f.status == 404 && f.code.equals("no_manager", ignoreCase = true) -> SectionResult.Failed(f)
            f.status == 404 || f.status == 405 || f.status == 501 -> SectionResult.Unsupported
            else -> SectionResult.Failed(f)
        }
    } catch (e: Throwable) {
        SectionResult.Failed(e)
    }

    private suspend fun fetchRolesSection(block: suspend () -> ModelRolesView): SectionResult<ModelRolesView> = try {
        SectionResult.Loaded(block())
    } catch (ce: CancellationException) {
        throw ce
    } catch (_: ModelRolesUnavailable) {
        SectionResult.Unsupported
    } catch (_: UnsupportedOperationException) {
        SectionResult.Unsupported
    } catch (f: HubFailure) {
        when {
            f.status == 403 -> SectionResult.Forbidden
            // P2-6: Preserve coded 404 `no_manager` as a failed load instead of advancing loadedRolesEpoch!
            f.status == 404 && f.code.equals("no_manager", ignoreCase = true) -> SectionResult.Failed(f)
            f.status == 404 || f.status == 405 || f.status == 501 -> SectionResult.Unsupported
            f.status == 409 -> SectionResult.Unsupported // hub answers 409 when collaboration roles are disabled
            else -> SectionResult.Failed(f)
        }
    } catch (e: Throwable) {
        SectionResult.Failed(e)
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

    internal fun buildLastGoodHttpClient(base: OkHttpClient): OkHttpClient =
        base.newBuilder()
            .followRedirects(false)
            .followSslRedirects(false)
            .retryOnConnectionFailure(false)
            .readTimeout(LAST_GOOD_READ_TIMEOUT_SECONDS, TimeUnit.SECONDS)
            .build()

    private fun isMachineOwnedByManager(
        st: SpatialUiState,
        machineId: String,
        effectiveManager: String?,
        isDefaultManager: Boolean,
    ): Boolean {
        val machine = st.machines.firstOrNull { it.id == machineId } ?: return false
        val owner = SpatialAssistantModelsModel.normalizeManager(machine.manager)
        return when {
            effectiveManager != null -> owner == effectiveManager || (isDefaultManager && owner == null)
            else -> owner == null
        }
    }

    /**
     * Active-session machine ownership check (R18-P2-4): allows an active session's machine when it is absent from
     * `st.machines` yet, but strictly rejects it whenever `st.machines` reports a contradictory manager owner.
     */
    private fun isSessionMachineAllowedForManager(
        st: SpatialUiState,
        machineId: String,
        effectiveManager: String?,
        isDefaultManager: Boolean,
    ): Boolean {
        val machine = st.machines.firstOrNull { it.id == machineId } ?: return true
        val owner = SpatialAssistantModelsModel.normalizeManager(machine.manager)
        return when {
            effectiveManager != null -> owner == effectiveManager || (isDefaultManager && owner == null)
            else -> owner == null
        }
    }

    private fun isActiveSessionMachineContradictedLocked(
        st: SpatialUiState,
        effectiveManager: String?,
        isDefaultManager: Boolean,
    ): Boolean {
        if (st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null) return false
        val sessionMachineId = st.activeAssistantSession?.machineId?.takeIf(String::isNotBlank) ?: return false
        return !isSessionMachineAllowedForManager(st, sessionMachineId, effectiveManager, isDefaultManager)
    }

    private fun isLoadedMachineStillOwnedLocked(
        st: SpatialUiState,
        effectiveManager: String?,
        isDefaultManager: Boolean,
    ): Boolean {
        val sessionMachineId = st.activeAssistantSession?.machineId?.takeIf(String::isNotBlank)
        val cachedId = st.assistantModels.loadedMachineId?.takeIf(String::isNotBlank)
        if (sessionMachineId != null) {
            val sessionAllowed = isSessionMachineAllowedForManager(st, sessionMachineId, effectiveManager, isDefaultManager)
            if (!sessionAllowed) {
                return cachedId == null
            }
            return cachedId == sessionMachineId
        }
        if (cachedId == null) return true
        return isMachineOwnedByManager(st, cachedId, effectiveManager, isDefaultManager)
    }

    private fun resolveOwnedMachineId(
        st: SpatialUiState,
        activeSession: Session?,
        effectiveManager: String?,
        isDefaultManager: Boolean,
    ): String? {
        activeSession?.machineId?.takeIf(String::isNotBlank)?.let { sessionMachineId ->
            return if (isSessionMachineAllowedForManager(st, sessionMachineId, effectiveManager, isDefaultManager)) {
                sessionMachineId
            } else {
                null
            }
        }
        val cachedId = st.assistantModels.loadedMachineId?.takeIf(String::isNotBlank)
        if (cachedId != null && isMachineOwnedByManager(st, cachedId, effectiveManager, isDefaultManager)) {
            return cachedId
        }
        return resolveMachineId(st, activeSession, effectiveManager, isDefaultManager)
    }

    private fun resolveMachineId(
        st: SpatialUiState,
        activeSession: Session?,
        effectiveManager: String?,
        isDefaultManager: Boolean,
    ): String? {
        activeSession?.machineId?.takeIf(String::isNotBlank)?.let { sessionMachineId ->
            return if (isSessionMachineAllowedForManager(st, sessionMachineId, effectiveManager, isDefaultManager)) {
                sessionMachineId
            } else {
                null
            }
        }
        // P2-5: Restrict no-session computer fallback strictly to machines owned by effectiveManager
        // (with unstamped machine.manager == null allowed only for the default manager on legacy hubs)!
        val owned = st.machines.filter { machine ->
            val owner = SpatialAssistantModelsModel.normalizeManager(machine.manager)
            when {
                effectiveManager != null -> owner == effectiveManager || (isDefaultManager && owner == null)
                else -> owner == null
            }
        }
        return owned.firstOrNull { it.online }?.id
            ?: owned.firstOrNull()?.id
    }

    private data class Quad<A, B, C, D>(val first: A, val second: B, val third: C, val fourth: D)

    private companion object {
        private const val LAST_GOOD_READ_TIMEOUT_SECONDS = 40L
    }

    private fun isMainAssistantSession(st: SpatialUiState, activeSession: Session?): Boolean {
        val session = activeSession ?: return true
        val mainId = st.mainAssistantSessionId?.takeIf(String::isNotBlank) ?: return false
        return session.sessionId == mainId
    }

    private fun pickInitialLauncher(
        previous: String?,
        session: Session?,
        launchers: AssistantLaunchers?,
    ): String? {
        val validLaunchers = launchers?.launchers.orEmpty().filter {
            it.name.isNotBlank() && SpatialAssistantModelsModel.isValidProfileValue(it.name)
        }
        // R30-P2-4: Never select a previous, saved, or default launcher when the server returned zero valid launchers!
        if (validLaunchers.isEmpty()) return null
        val offered = validLaunchers.map { it.name }.toSet()
        val candidates = listOfNotNull(
            previous?.takeIf(String::isNotBlank),
            session?.modelPick?.launcher?.takeIf(String::isNotBlank),
            session?.launcher?.takeIf(String::isNotBlank),
            launchers?.default?.provider?.takeIf(String::isNotBlank),
            validLaunchers.first().name,
        ).filter { SpatialAssistantModelsModel.isValidProfileValue(it) }
        return candidates.firstOrNull { it in offered }
    }

    private fun matchesGenLocked(expectedHubGen: Long?): Boolean =
        expectedHubGen == null || expectedHubGen == currentGenLocked()

    private fun isCurrentRefreshLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == refreshSeq

    private fun isCurrentModelsLoadLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == modelsLoadSeq

    private fun isCurrentMutationLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == mutationSeq

    private fun isCurrentProbeLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == probeSeq

    private data class RefreshBundle(
        val launchers: SectionResult<AssistantLaunchers?>,
        val lastGood: SectionResult<LastGoodSpec?>,
        val roles: SectionResult<ModelRolesView>,
        val readiness: SectionResult<AssistantReadiness>,
    )
}
