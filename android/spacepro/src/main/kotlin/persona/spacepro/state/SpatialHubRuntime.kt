package persona.spacepro.state

import android.content.Context
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.suspendCancellableCoroutine
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.Request
import okhttp3.Response
import persona.core.contracts.HubScope
import persona.core.contracts.ImageLimitsTable
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionsResponse
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.InboxActionsTransport
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.ReviewApi
import persona.core.contracts.api.TasksApi
import persona.core.demo.DemoHub
import persona.core.hub.HttpExtensionManagement
import persona.core.hub.HubDictationConfig
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubTerminalTransport
import persona.core.hub.HubUrlSigner
import persona.core.hub.HubWebViewAuth
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.remote.ScreenPhase
import java.io.IOException
import kotlin.coroutines.resumeWithException

internal enum class SessionReconcileOutcome {
    Applied,
    Superseded,
    OwnershipInvalidated,
    OwnerMismatch,
    Failed,
}

/**
 * R36-P2-11: Represents presence of a stale pre-restore `ModelPick` guard independently from its nullable value
 * so restoring from default (`pick == null`) rejects stale kept session rows echoing `modelPick == null`!
 */
internal data class ExpectedSupersededPick(val pick: persona.core.contracts.ModelPick?)

/**
 * Shared hub-lifecycle runtime state owned by [SpatialAppController] and accessed by its internal
 * coordinators strictly under the canonical lock hierarchy: `hubStorageLock -> terminalGridsLock`.
 */
internal class SpatialHubRuntime(
    val hubStorageLock: Any = Any(),
    val terminalGridsLock: Any = Any(),
) {
    @Volatile
    var appContext: Context? = null

    var activeDemoHub: DemoHub? = null
    @Volatile var activeLiveConnection: OkHttpHubConnection? = null
    /**
     * Explicit single-owner provenance established at SpacePro connection creation (`P2-07(R19)`):
     * holds the exact [OkHttpHubConnection] constructed with `members = emptyList()` so the custom
     * single-owner `/api/v1/machines` streaming path fails closed for unknown provenance.
     */
    @Volatile var verifiedSingleOwnerConnection: OkHttpHubConnection? = null
    /** True after an authenticated single-owner HTTP response halts the live connection on `AppTooOld`/`HubTooOld` (`P1-01(R19)`). */
    var terminalHttpIncompatible: Boolean = false
    @Volatile var activeWebViewAuth: HubWebViewAuth? = null
    @Volatile var activeUrlSigner: HubUrlSigner? = null
    var activeChatTransport: ChatTransport? = null
    var activeMessageTransport: MessageTransport? = null
    @Volatile var activeComposerService: ChatComposerService? = null
    @Volatile var activeImageLimits: () -> ImageLimitsTable = { ImageLimitsTable.Standard }
    @Volatile var activeTerminalTransport: persona.core.contracts.api.TerminalTransport? = null
    var activeInboxTransport: InboxAssistantTransport? = null
    var activeInboxActionsTransport: InboxActionsTransport? = null
    var activeTasksApi: TasksApi? = null
    @Volatile var activeReviewApi: ReviewApi? = null
    var reviewApiOverride: ReviewApi? = null
    var activeExtensionManagement: HttpExtensionManagement? = null
    @Volatile var activeHubScope: HubScope? = null
    var activeHubId: String? = null
    var activeHubUrl: String? = null
    var activeCandidates: List<String> = emptyList()
    var activeToken: String? = null
    var activeDeviceId: String? = null
    var activeFingerprint: String? = null
    var activeSystemOrigins: Set<String> = emptySet()
    var hubJob: Job? = null
    @Volatile var hubCoroutineScope: CoroutineScope? = null

    /** Monotonic hub-lifecycle generation guarded by [hubStorageLock]. */
    var lifecycleGen: Long = 0L

    /** All lifecycle generations belonging to the active continuous Demo session (across Demo language refreshes). */
    var activeDemoSessionGens: Set<Long> = emptySet()

    /** Unsent drafts preserved across in-place Demo relocalization (including rapid consecutive language switches). */
    var pendingRelocalizedDemoDrafts: Map<SessionKey, String> = emptyMap()

    /** Active desk preset preserved across in-place Demo relocalization while companions remain open. */
    var pendingRelocalizedDemoPreset: SpatialDeskPresetKind? = null

    /** True after Focus suppresses Overview while the OS Overview window may still remain mounted; guarded by [hubStorageLock]. */
    var overviewExcludedByFocus: Boolean = false
    /** Monotonic epoch incremented each time Focus hides Overview; guarded by [hubStorageLock]. */
    var overviewFocusEpoch: Long = 0L

    data class OverviewAttachment(
        val id: Long,
        val focusEpoch: Long,
    )

    data class PendingOverviewLaunch(
        val token: Long,
        val hubGen: Long,
        val layoutVersion: Long,
        val focusEpoch: Long,
        val isRecall: Boolean,
    )

    /** Per-attachment Focus epochs for mounted Overview windows; guarded by [hubStorageLock]. */
    val attachedOverviews = mutableListOf<OverviewAttachment>()
    var nextOverviewAttachmentId: Long = 0L
    /** Active Overview launch/recall bridging close-reopen and launch-to-mount gaps; guarded by [hubStorageLock]. */
    var nextOverviewLaunchToken: Long = 0L
    var pendingOverviewLaunch: PendingOverviewLaunch? = null

    /** Mounted native Machines workbench attachments coordinating visibility-scoped telemetry polling; guarded by [hubStorageLock]. */
    val attachedMachinesWorkbenches = HashSet<Long>()
    var nextMachinesWorkbenchAttachmentId: Long = 0L
    var machinesPeriodicRefreshJob: Job? = null

    data class RemoteScreenAttachment(
        val id: Long,
        val hubGen: Long,
        val machineId: String,
        val focusEpoch: Long,
        val launchLayoutVersion: Long? = null,
        val launchToken: Long? = null,
        var phase: ScreenPhase = ScreenPhase.Unknown,
    )

    data class RelocalizedRemoteScreenAttachment(
        val id: Long,
        val hubGen: Long,
        val machineId: String,
        val launchLayoutVersion: Long?,
        val launchToken: Long?,
    )

    data class RemoteScreenLaunchOwnership(
        val layoutVersion: Long,
        val fromPreset: Boolean,
        val launchToken: Long,
        val hasBundleToken: Boolean = true,
    )

    /** Per-attachment Focus epochs for mounted Remote Screen windows; guarded by [hubStorageLock]. */
    val attachedRemoteScreens = mutableListOf<RemoteScreenAttachment>()
    /** Per-attachment identities preserved across in-place Demo relocalization; guarded by [hubStorageLock]. */
    val relocalizedMountedRemoteScreens = mutableListOf<RelocalizedRemoteScreenAttachment>()
    /** Unattached Remote Screen launches explicitly started in the current Focus epoch; guarded by [hubStorageLock]. */
    val pendingRemoteScreenLaunches = LinkedHashMap<String, MutableList<RemoteScreenLaunchOwnership>>()
    /** Pending launch token that established [SpatialUiState.activeRemoteScreenMachineId] (explicitly or via fallback), or null when owned by a mounted attachment; guarded by [hubStorageLock]. */
    var activeRemoteScreenLaunchToken: Long? = null
    /** Monotonic epoch bumped whenever live Remote Screen route credentials rotate; guarded by [hubStorageLock]. */
    var remoteScreenRouteEpoch: Long = 0L
    var nextRemoteScreenLaunchToken: Long = 0L
    var nextRemoteScreenAttachmentId: Long = 0L
    var remoteScreenFocusEpoch: Long = 0L
    /** Monotonic workspace layout version fencing Overview/preset/restore operations; guarded by [hubStorageLock]. */
    var workspaceLayoutVersion: Long = 0L
    /** Monotonic preset/restore layout version (distinct from Overview recall) fencing companion window ownership; guarded by [hubStorageLock]. */
    var presetLayoutVersion: Long = 0L

    /** Caller MUST hold [hubStorageLock]. Appends a pending launch for [machineId]. */
    fun recordPendingRemoteScreenLaunchLocked(machineId: String, owner: RemoteScreenLaunchOwnership) {
        pendingRemoteScreenLaunches.getOrPut(machineId) { mutableListOf() }.add(owner)
    }

    /** Caller MUST hold [hubStorageLock]. Removes one specific pending launch (e.g., on failed/superseded launch rollback). Returns true if removed. */
    fun removePendingRemoteScreenLaunchLocked(machineId: String, owner: RemoteScreenLaunchOwnership): Boolean {
        val list = pendingRemoteScreenLaunches[machineId] ?: return false
        val removed = list.remove(owner)
        if (list.isEmpty()) pendingRemoteScreenLaunches.remove(machineId)
        return removed
    }

    /** Caller MUST hold [hubStorageLock]. Removes one pending launch by exact [launchToken] when an unattached container closes. Returns true if removed. */
    fun removePendingRemoteScreenLaunchByTokenLocked(machineId: String, launchToken: Long): RemoteScreenLaunchOwnership? {
        val list = pendingRemoteScreenLaunches[machineId] ?: return null
        val idx = list.indexOfFirst { it.launchToken == launchToken }
        if (idx < 0) return null
        val removed = list.removeAt(idx)
        if (list.isEmpty()) pendingRemoteScreenLaunches.remove(machineId)
        return removed
    }

    /** Caller MUST hold [hubStorageLock]. True when [launchToken] matches a currently pending launch for [machineId]. */
    fun hasPendingRemoteScreenLaunchTokenLocked(machineId: String, launchToken: Long): Boolean =
        pendingRemoteScreenLaunches[machineId]?.any { it.launchToken == launchToken } == true

    /** Caller MUST hold [hubStorageLock]. Consumes the matching pending launch once its window container attaches. */
    fun consumePendingRemoteScreenLaunchLocked(
        machineId: String,
        launchToken: Long?,
        launchLayoutVersion: Long?,
    ) {
        val list = pendingRemoteScreenLaunches[machineId] ?: return
        if (launchToken != null) {
            val matched = list.firstOrNull { it.launchToken == launchToken } ?: return
            list.removeAll { candidate ->
                candidate.launchToken == launchToken ||
                    (candidate.launchToken < launchToken && (!matched.fromPreset || candidate.fromPreset))
            }
        } else if (launchLayoutVersion != null) {
            list.removeAll { it.fromPreset && it.layoutVersion == launchLayoutVersion }
        } else {
            // Tokenless attachment must never consume a bundle-token-bearing direct launch.
            list.removeAll { !it.fromPreset && !it.hasBundleToken }
        }
        if (list.isEmpty()) pendingRemoteScreenLaunches.remove(machineId)
    }

    /** Caller MUST hold [hubStorageLock]. True when [machineId] has at least one unattached pending launch. */
    fun hasPendingRemoteScreenLaunchLocked(machineId: String): Boolean =
        pendingRemoteScreenLaunches[machineId]?.isNotEmpty() == true

    /**
     * Caller MUST hold [hubStorageLock]. Resets cached per-attachment phases and advances [remoteScreenRouteEpoch]
     * whenever a route change rotates URL/token/fingerprint credentials on live Remote Screen targets or credentials.
     */
    fun invalidateRemoteScreenPhasesForRouteChangeLocked(
        previousTargets: Map<String, RemoteScreenTarget>,
        updatedTargets: Map<String, RemoteScreenTarget>,
        previousCredentials: RemoteScreenCredentials? = null,
        updatedCredentials: RemoteScreenCredentials? = null,
    ) {
        val credsRotated = previousCredentials != null && updatedCredentials != null && (
            previousCredentials.hubUrl != updatedCredentials.hubUrl ||
                previousCredentials.bearerToken != updatedCredentials.bearerToken ||
                previousCredentials.hubFingerprint != updatedCredentials.hubFingerprint ||
                previousCredentials.systemTrusted != updatedCredentials.systemTrusted ||
                previousCredentials.demoMode != updatedCredentials.demoMode
            )
        var anyRotated = credsRotated
        if (credsRotated) {
            attachedRemoteScreens.forEach { att ->
                att.phase = ScreenPhase.Unknown
            }
        }
        updatedTargets.forEach { (machineId, next) ->
            val prev = previousTargets[machineId]
            val rotated = prev != null && (
                prev.hubUrl != next.hubUrl ||
                    prev.bearerToken != next.bearerToken ||
                    prev.hubFingerprint != next.hubFingerprint ||
                    prev.systemTrusted != next.systemTrusted
                )
            if (rotated) {
                anyRotated = true
                attachedRemoteScreens.forEach { att ->
                    if (att.machineId == machineId) {
                        att.phase = ScreenPhase.Unknown
                    }
                }
            }
        }
        if (anyRotated) {
            remoteScreenRouteEpoch += 1L
        }
    }

    /** Caller MUST hold [hubStorageLock]. Returns the effective ScreenPhase across current-epoch attachments for [machineId]. */
    fun effectiveRemoteScreenPhaseLocked(machineId: String): ScreenPhase {
        val eligible = attachedRemoteScreens.filter {
            it.machineId == machineId && it.focusEpoch >= remoteScreenFocusEpoch
        }
        if (eligible.isEmpty()) return ScreenPhase.Unknown
        if (eligible.any { it.phase == ScreenPhase.Live }) return ScreenPhase.Live
        return eligible.lastOrNull { it.phase != ScreenPhase.Unknown }?.phase ?: ScreenPhase.Unknown
    }

    /** Caller MUST hold [hubStorageLock]. Returns the most recent online mounted, relocalized, or pending-launched Remote Screen machine ID. */
    fun fallbackOnlineRemoteScreenIdLocked(onlineIds: Set<String>, markPromoted: Boolean = false): String? {
        attachedRemoteScreens
            .lastOrNull { att -> att.focusEpoch >= remoteScreenFocusEpoch && att.machineId in onlineIds }
            ?.machineId
            ?.let {
                if (markPromoted) activeRemoteScreenLaunchToken = null
                return it
            }
        relocalizedMountedRemoteScreens
            .asSequence()
            .filter { it.machineId in onlineIds }
            .maxByOrNull { it.id }
            ?.machineId
            ?.let {
                if (markPromoted) activeRemoteScreenLaunchToken = null
                return it
            }
        val winningPending = pendingRemoteScreenLaunches.entries
            .asSequence()
            .filter { (id, pending) -> id in onlineIds && pending.isNotEmpty() }
            .mapNotNull { (id, pending) -> pending.maxByOrNull { it.launchToken }?.let { id to it } }
            .maxByOrNull { (_, owner) -> owner.launchToken }
            ?: run {
                if (markPromoted) activeRemoteScreenLaunchToken = null
                return null
            }
        if (markPromoted) {
            activeRemoteScreenLaunchToken = winningPending.second.launchToken
        }
        return winningPending.first
    }

    /**
     * Caller MUST hold [hubStorageLock]. Restores active Remote Screen ownership after in-place Demo
     * relocalization, retaining an active pending launch token when it still identifies an online
     * surviving pending launch and falling back to mounted/relocalized/pending recency otherwise.
     */
    fun restoreActiveRemoteScreenAfterRelocalizationLocked(onlineIds: Set<String>): String? {
        val activeTok = activeRemoteScreenLaunchToken
        if (activeTok != null) {
            val preservedId = pendingRemoteScreenLaunches.entries.firstOrNull { (id, pending) ->
                id in onlineIds && pending.any { it.launchToken == activeTok }
            }?.key
            if (preservedId != null) {
                return preservedId
            }
        }
        return fallbackOnlineRemoteScreenIdLocked(onlineIds = onlineIds, markPromoted = true)
    }

    /**
     * Reconciles Remote Screen targets and active fallback against an authoritative [machines] list.
     * Caller MUST hold [hubStorageLock].
     */
    fun reconcileMachinesForRemoteScreenLocked(
        current: SpatialUiState,
        machines: List<persona.core.contracts.Machine>,
        prebuiltIndex: SpatialMachineIndexHolder? = null,
    ): SpatialUiState {
        // P1-03(R17): Reuse or attach an immutable snapshot-owned MachineIndex so overlapping
        // A/B rosters never evict each other from a shared single-slot cache.
        val holder = prebuiltIndex?.takeIf { it.matchOrNull(machines) != null }
            ?: current.machineIndexHolder.takeIf { it.matchOrNull(machines) != null }
            ?: SpatialMachineIndexHolder.of(machines)
        val idx = holder.index!!
        val machinesById = idx.byId
        val onlineIds = idx.onlineIds
        pendingRemoteScreenLaunches.entries.removeIf { it.key !in machinesById || machinesById[it.key]?.pending == true }
        relocalizedMountedRemoteScreens.removeAll { it.machineId !in machinesById || machinesById[it.machineId]?.pending == true }
        val nextRemoteTargets = buildMap(current.remoteScreenTargets.size) {
            current.remoteScreenTargets.forEach { (id, target) ->
                val machine = machinesById[id]?.takeIf { !it.pending } ?: return@forEach
                val freshName = machine.displayName
                val freshOs = RemoteScreenTargets.osOf(machine) ?: target.os
                val updated = if (target.machineName == freshName && target.os == freshOs) {
                    target
                } else {
                    target.copy(machineName = freshName, os = freshOs)
                }
                put(id, updated)
            }
        }
        val retained = current.activeRemoteScreenMachineId?.takeIf { it in onlineIds }
        // If the active Remote Screen computer went offline or disappeared, fall back to any other
        // eligible online mounted or pending-launched Remote Screen window (respecting Focus epochs).
        val nextActiveRemoteId = retained ?: fallbackOnlineRemoteScreenIdLocked(onlineIds, markPromoted = true)
        val nextMachinesSeq = if (current.machines !== machines) current.machinesMutationSeq + 1L else current.machinesMutationSeq
        return current.copy(
            machinesMutationSeq = nextMachinesSeq,
            machines = machines,
            machineIndexHolder = holder,
            remoteScreenTargets = nextRemoteTargets,
            activeRemoteScreenMachineId = nextActiveRemoteId,
        )
    }

    /** Monotonic counter bumped on every live `MachinesEvent` under [hubStorageLock]. */
    var machinesEventSeq: Long = 0L

    /**
     * Monotonic roster authority counter bumped on every accepted `MachinesEvent`, accepted HTTP
     * snapshot machines commit, and locally committed machine rename/remove under [hubStorageLock].
     */
    var machinesRosterAuthoritySeq: Long = 0L

    /** Monotonic counter bumped on every live `SessionsEvent` / `SessionRowEvent` under [hubStorageLock]. */
    var sessionsEventSeq: Long = 0L

    /** Last observed `Session.modelPick` per session key for live event-driven model-pick fencing; guarded by [hubStorageLock]. */
    private val lastObservedSessionModelPickByKey = HashMap<SessionKey, persona.core.contracts.ModelPick?>()

    /** Per-session monotonic sequence bumped whenever a live `SessionsEvent` / `SessionRowEvent` changes `modelPick`; guarded by [hubStorageLock]. */
    private val sessionModelPickEventSeqByKey = HashMap<SessionKey, Long>()

    /** Per-session monotonic sequence bumped on local committed HTTP model-pick / restore / reconciliation writes for overlay fencing; guarded by [hubStorageLock]. */
    private val localCommittedPickSeqByKey = HashMap<SessionKey, Long>()

    /** Per-session monotonic sequence bumped ONLY by direct local HTTP mutations (pick, pin, restore, clear) so an older reconcile can never defeat a newer clear (R23-P2-1); guarded by [hubStorageLock]. */
    private val localMutationPickSeqByKey = HashMap<SessionKey, Long>()

    /** Per-session monotonic sequence bumped at the start of every [reconcileAuthoritativeSessionRow] call so older reconciliations never outrace newer ones (R23-P2-1); guarded by [hubStorageLock]. */
    private val reconcileSessionSeqByKey = HashMap<SessionKey, Long>()

    /** Per-session highest [reconcileSessionSeqByKey] that actually committed an authoritative row (R28-P2-3 / R29-P2-6); guarded by [hubStorageLock]. */
    private val lastAppliedReconcileSeqByKey = HashMap<SessionKey, Long>()

    private data class LocalCommittedModelPick(
        val manager: String?,
        val effectiveManager: String?,
        val defaultOwnerEpoch: Long,
        val pick: persona.core.contracts.ModelPick?,
        val eventSeq: Long,
        val reconcileFetchOrderSeq: Long? = null,
        val hasReconciledRowFields: Boolean = false,
        val reconciledFieldsOrderSeq: Long = 0L,
        val reconciledLauncher: String? = null,
        val reconciledModel: String? = null,
        val reconciledRequestedModel: String? = null,
        val reconciledEffort: String? = null,
        val expectedSupersededPick: ExpectedSupersededPick? = null,
        val committedAtMs: Long = 0L,
        val isClearOrigin: Boolean = false,
    )

    private data class PendingClearBeforeImageGuard(
        val manager: String?,
        val effectiveManager: String?,
        val defaultOwnerEpoch: Long,
        val clearedPick: persona.core.contracts.ModelPick?,
        val fallbackDisplayPick: persona.core.contracts.ModelPick?,
        val eventSeq: Long,
        val createdAtMs: Long = 0L,
    )

    /** Monotonic clock hook for deterministic TTL tests of before-image guards (R40-P2-14). */
    @Volatile
    internal var clockMsForTest: (() -> Long)? = null

    internal fun nowMs(): Long = clockMsForTest?.invoke() ?: (System.nanoTime() / 1_000_000L)

    /** Last locally committed `ModelPick` + concrete owning manager & default epoch per session key for live snapshot overlay fencing (R22-P2-2 / R23-P2-3); guarded by [hubStorageLock]. */
    private val localCommittedPickByKey = HashMap<SessionKey, LocalCommittedModelPick>()

    /**
     * R39-P2-10: Non-null pre-restore/pre-pick before-image picks retired by a subsequent clear or replacement pick
     * while the hub's async fleet publication is still catching up. Retained until an authoritative converged row
     * commits or the hub tears down so a restore-then-clear sequence can NEVER accept the older pre-restore pick!
     * Guarded by [hubStorageLock].
     */
    private val retiredBeforeImagePicksByKey = HashMap<SessionKey, MutableSet<persona.core.contracts.ModelPick>>()

    /**
     * R40-P2-13: Tracks sessions whose chained mutation history started from `modelPick == null` (e.g. `null -> pick A -> pin A`)
     * so a subsequent full snapshot echoing stale `null` cannot erase the confirmed non-null pick and pin!
     * Guarded by [hubStorageLock].
     */
    private val retiredNullBeforeImageKeys = HashSet<SessionKey>()

    /**
     * R40-P2-11: Retains full-snapshot protection across a pending clear (e.g. `A -> restore B -> clear B`) so a full
     * HTTP snapshot carrying retired pre-restore `A` or pre-clear `B` never regresses the displayed session row to `A`!
     * Guarded by [hubStorageLock].
     */
    private val pendingClearGuardByKey = HashMap<SessionKey, PendingClearBeforeImageGuard>()
    // R50-P2-10 / R51-P2-7 / R51-P2-8 / R52-P1-4: Track ownerless clear guards encountered while default ownership was
    // invalidated during a reconnect snapshot, keyed by SessionKey -> expected effectiveManager, with a monotonic
    // epoch so bounded refresh recovery resets cleanly per reconnect!
    private val deferredInvalidatedClearGuardByKey = HashMap<SessionKey, String?>()
    private var deferredInvalidatedClearGuardEpoch: Long = 0L

    /** R39-P2-14: Test hook overriding targeted single-session lookup (`GET /api/v1/sessions?machine_id=...&session_id=...`). */
    @Volatile
    internal var singleSessionFetchOverrideForTest: (suspend (SessionKey) -> List<Session>?)? = null

    /** Most recent [sessionsEventSeq] on which a live WS `SessionsEvent` / `SessionRowEvent` delivered a row for [SessionKey]; guarded by [hubStorageLock]. */
    private val lastWsRowEventSeqByKey = HashMap<SessionKey, Long>()
    /** R57-P2-4 / R58-F9: Explicitly stamped WS row sequence per `(SessionKey, explicitManager)` (written ONLY when `session.manager != null`). */
    private val lastExplicitWsRowEventSeqByOwner = HashMap<Pair<SessionKey, String>, Long>()
    /** R58-F9: Unstamped WS row sequence per `(SessionKey, verifiedDefaultManager)` (written ONLY when `session.manager == null`). */
    private val lastUnstampedWsRowEventSeqByOwner = HashMap<Pair<SessionKey, String?>, Long>()
    /** R60-P2-5: Provenance of the FINAL effective WS row delivered per [SessionKey], preventing mixed-owner replay false confirmation. */
    private data class LastWsRowProvenance(
        val eventSeq: Long,
        val explicitManager: String?,
        val verifiedUnstampedOwner: String?,
        val ownershipInvalidated: Boolean,
    )
    private val lastWsRowProvenanceByKey = HashMap<SessionKey, LastWsRowProvenance>()
    /** R57-P2-4: Default-manager discovery wired by [SpatialAppController] so WS clear-guard advancement verifies unstamped ownership! */
    internal var defaultManagerDiscovery: SpatialDefaultManagerDiscovery? = null

    /**
     * R57-P2-4 / R57-P2-5 / R57-P2-7: Unified ownership-matching predicate for clear guards, WS-backed committed
     * clear overlays, WS row advancement, AND raw HTTP convergence validation!
     */
    private fun rowMatchesClearProvenance(
        provenanceManager: String?,
        effectiveManager: String?,
        provenanceDefaultEpoch: Long,
        rowMgr: String?,
        observedDefaultManager: String?,
        observedDefaultEpoch: Long,
        defaultOwnershipInvalidated: Boolean,
        requireEpochMatchForUnstamped: Boolean = false,
    ): Boolean {
        val normProvMgr = SpatialAssistantModelsModel.normalizeManager(provenanceManager)
        val normEffMgr = SpatialAssistantModelsModel.normalizeManager(effectiveManager)
        val normObsMgr = SpatialAssistantModelsModel.normalizeManager(observedDefaultManager)
        return if (normProvMgr != null) {
            rowMgr != null && rowMgr == normProvMgr
        } else if (rowMgr != null) {
            normEffMgr != null && rowMgr == normEffMgr
        } else {
            !defaultOwnershipInvalidated &&
                normEffMgr == normObsMgr &&
                (!requireEpochMatchForUnstamped || provenanceDefaultEpoch == observedDefaultEpoch)
        }
    }

    private fun resolveWsDefaultOwnershipLocked(
        observedDefaultManager: String?,
        observedDefaultEpoch: Long,
        defaultOwnershipInvalidated: Boolean?,
    ): Triple<String?, Long, Boolean> {
        if (defaultOwnershipInvalidated != null || observedDefaultManager != null) {
            return Triple(
                SpatialAssistantModelsModel.normalizeManager(observedDefaultManager),
                observedDefaultEpoch,
                defaultOwnershipInvalidated ?: false,
            )
        }
        val disc = defaultManagerDiscovery
        if (disc != null) {
            val obs = disc.hasObservedLocked(lifecycleGen)
            val inv = !obs || disc.isOwnershipInvalidatedLocked(lifecycleGen)
            return Triple(
                if (!inv) SpatialAssistantModelsModel.normalizeManager(disc.observedManagerLocked(lifecycleGen)) else null,
                disc.ownerEstablishedSeqLocked(lifecycleGen),
                inv,
            )
        }
        return Triple(null, 0L, true)
    }

    /**
     * R58-F6: Validates whether a RAW HTTP session row can authoritatively prove convergence and retire clear/before-image
     * protection. Explicitly stamped matching rows (`rawRowMgr != null`) remain valid across default-manager rotation,
     * while unstamped raw rows (`rawRowMgr == null`) require uninterrupted verified matching default ownership from HTTP
     * fetch start through commit AND matching clear provenance epoch!
     */
    private fun rawRowMatchesClearConvergence(
        provenanceManager: String?,
        effectiveManager: String?,
        provenanceDefaultEpoch: Long,
        rawRowMgr: String?,
        startObservedDefaultManager: String?,
        startObservedDefaultEpoch: Long,
        startDefaultOwnershipInvalidated: Boolean,
        endObservedDefaultManager: String?,
        endObservedDefaultEpoch: Long,
        endDefaultOwnershipInvalidated: Boolean,
        requireProvenanceEpochMatch: Boolean = true,
    ): Boolean {
        val normProvMgr = SpatialAssistantModelsModel.normalizeManager(provenanceManager)
        val normEffMgr = SpatialAssistantModelsModel.normalizeManager(effectiveManager)
        if (normProvMgr != null) {
            return rawRowMgr != null && rawRowMgr == normProvMgr
        }
        if (rawRowMgr != null) {
            return normEffMgr != null && rawRowMgr == normEffMgr
        }
        val normStartObsMgr = SpatialAssistantModelsModel.normalizeManager(startObservedDefaultManager)
        val normEndObsMgr = SpatialAssistantModelsModel.normalizeManager(endObservedDefaultManager)
        return !startDefaultOwnershipInvalidated &&
            !endDefaultOwnershipInvalidated &&
            normStartObsMgr == normEffMgr &&
            normEndObsMgr == normEffMgr &&
            startObservedDefaultEpoch == endObservedDefaultEpoch &&
            (!requireProvenanceEpochMatch || provenanceDefaultEpoch <= 0L || endObservedDefaultEpoch == provenanceDefaultEpoch)
    }

    private fun finalWsRowMatchesOwnerLocked(
        provenance: LastWsRowProvenance,
        provenanceManager: String?,
        effectiveManager: String?,
    ): Boolean {
        val normProvMgr = SpatialAssistantModelsModel.normalizeManager(provenanceManager)
        val normEffMgr = SpatialAssistantModelsModel.normalizeManager(effectiveManager)
        return when {
            normProvMgr != null -> provenance.explicitManager != null && provenance.explicitManager == normProvMgr
            normEffMgr != null -> when {
                provenance.explicitManager != null -> provenance.explicitManager == normEffMgr
                provenance.ownershipInvalidated -> false
                provenance.verifiedUnstampedOwner != null -> provenance.verifiedUnstampedOwner == normEffMgr
                else -> defaultManagerDiscovery == null
            }
            else -> !provenance.ownershipInvalidated
        }
    }

    private fun effectiveLastWsSeqForOwnerLocked(
        key: SessionKey,
        provenanceManager: String?,
        effectiveManager: String?,
    ): Long {
        val normProvMgr = SpatialAssistantModelsModel.normalizeManager(provenanceManager)
        val normEffMgr = SpatialAssistantModelsModel.normalizeManager(effectiveManager)
        return when {
            normProvMgr != null -> lastExplicitWsRowEventSeqByOwner[key to normProvMgr] ?: 0L
            normEffMgr != null -> maxOf(
                lastExplicitWsRowEventSeqByOwner[key to normEffMgr] ?: 0L,
                lastUnstampedWsRowEventSeqByOwner[key to normEffMgr] ?: 0L,
                if (defaultManagerDiscovery == null) lastUnstampedWsRowEventSeqByOwner[key to null] ?: 0L else 0L,
            )
            else -> lastWsRowEventSeqByKey[key] ?: 0L
        }
    }

    internal fun isPickStaleAgainstClearLocked(
        sessionKey: SessionKey,
        pick: persona.core.contracts.ModelPick?,
    ): Boolean = pick != null && pick in retiredBeforeImagePicksByKey[sessionKey].orEmpty()

    internal fun hasRetiredLauncherOnlyBeforeImageLocked(sessionKey: SessionKey): Boolean {
        val fromRetired = retiredBeforeImagePicksByKey[sessionKey]?.any {
            it.model.isNullOrBlank() && it.effort.isNullOrBlank() && !it.pinned
        } == true
        if (fromRetired) return true
        val pendingExpected = localCommittedPickByKey[sessionKey]?.expectedSupersededPick?.pick
        return pendingExpected != null &&
            pendingExpected.model.isNullOrBlank() &&
            pendingExpected.effort.isNullOrBlank() &&
            !pendingExpected.pinned
    }

    internal fun retireLawfulLauncherOnlyBeforeImagesLocked(sessionKey: SessionKey) {
        retiredBeforeImagePicksByKey[sessionKey]?.let { set ->
            set.removeAll { it.model.isNullOrBlank() && it.effort.isNullOrBlank() && !it.pinned }
            if (set.isEmpty()) retiredBeforeImagePicksByKey.remove(sessionKey)
        }
        localCommittedPickByKey[sessionKey]?.let { cur ->
            val exp = cur.expectedSupersededPick?.pick
            if (exp != null && exp.model.isNullOrBlank() && exp.effort.isNullOrBlank() && !exp.pinned) {
                localCommittedPickByKey[sessionKey] = cur.copy(expectedSupersededPick = null)
            }
        }
        pendingClearGuardByKey[sessionKey]?.let { guard ->
            val cp = guard.clearedPick
            if (cp != null && cp.model.isNullOrBlank() && cp.effort.isNullOrBlank() && !cp.pinned) {
                pendingClearGuardByKey[sessionKey] = guard.copy(clearedPick = null)
            }
        }
    }

    internal fun localMutationPickSeqLocked(key: SessionKey): Long =
        localMutationPickSeqByKey[key] ?: 0L

    internal fun clearRetiredBeforeImagePicksLocked(sessionKey: SessionKey) {
        retiredBeforeImagePicksByKey.remove(sessionKey)
        retiredNullBeforeImageKeys.remove(sessionKey)
        pendingClearGuardByKey.remove(sessionKey)
        deferredInvalidatedClearGuardByKey.remove(sessionKey)
    }

    /**
     * R47-P2-12 / R54-P2-8 / R56-P2-3: Retires deferred invalidated markers on live WebSocket convergence WITHOUT
     * removing `pendingClearGuardByKey` OR its paired `retiredBeforeImagePicksByKey` / `retiredNullBeforeImageKeys`
     * while the clear guard is still active! That ensures both the pre-clear pick AND any earlier retired before-images
     * (`A -> restore B -> clear B -> WS null`) stay fenced until raw HTTP itself converges, TTL expires, or a
     * superseding local mutation commits!
     */
    internal fun clearRetiredBeforeImagePicksForWsConvergenceLocked(sessionKey: SessionKey) {
        deferredInvalidatedClearGuardByKey.remove(sessionKey)
        if (sessionKey !in pendingClearGuardByKey) {
            retiredBeforeImagePicksByKey.remove(sessionKey)
            retiredNullBeforeImageKeys.remove(sessionKey)
        }
    }

    internal fun deferredInvalidatedClearGuardEpochLocked(): Long = deferredInvalidatedClearGuardEpoch

    internal fun hasDeferredInvalidatedClearGuardForManagerLocked(observedManager: String?): Boolean {
        if (deferredInvalidatedClearGuardByKey.isEmpty()) return false
        val normObserved = SpatialAssistantModelsModel.normalizeManager(observedManager)
        val it = deferredInvalidatedClearGuardByKey.entries.iterator()
        var matched = false
        while (it.hasNext()) {
            val (key, expectedMgr) = it.next()
            if (key !in pendingClearGuardByKey) {
                it.remove()
            } else if (SpatialAssistantModelsModel.normalizeManager(expectedMgr) == normObserved) {
                matched = true
            }
        }
        return matched
    }

    fun seedObservedSessionModelPickLocked(session: Session?) {
        val target = session ?: return
        // R19-P2-8: Keep the observation baseline aligned with the current live session row.
        lastObservedSessionModelPickByKey[target.key] = target.modelPick
    }

    /**
     * Shared monotonic fetch-order counter between full HTTP snapshots (`refreshLiveSnapshot`) and single-session
     * reconciliations (`reconcileAuthoritativeSessionRow`) under [hubStorageLock] (R24-P2-3).
     */
    private var sessionsFetchOrderSeq: Long = 0L
    private var lastCommittedFullSnapshotStartSeq: Long = 0L
    /** R31-P2-13: Per-session authoritative full-snapshot coverage so unlisted search-preserved stubs are never falsely superseded! */
    private val lastCommittedFullSnapshotSeqByKey = HashMap<SessionKey, Long>()

    fun nextFullSessionsSnapshotStartSeqLocked(): Long {
        sessionsFetchOrderSeq += 1L
        return sessionsFetchOrderSeq
    }

    fun recordFullSessionsSnapshotCommittedLocked(
        startSeq: Long,
        coveredKeys: Set<SessionKey>? = null,
    ) {
        if (coveredKeys == null) {
            if (startSeq > lastCommittedFullSnapshotStartSeq) {
                lastCommittedFullSnapshotStartSeq = startSeq
            }
            // R33-P2-7: Retire reconciled row fields older than this authoritative full snapshot so a later direct
            // pick/pin can NEVER reattach older reconciled fields onto future snapshots!
            val it = localCommittedPickByKey.entries.iterator()
            while (it.hasNext()) {
                val entry = it.next()
                val cur = entry.value
                if (cur.hasReconciledRowFields && cur.reconciledFieldsOrderSeq < startSeq) {
                    entry.setValue(
                        cur.copy(
                            hasReconciledRowFields = false,
                            reconciledFieldsOrderSeq = 0L,
                            reconciledLauncher = null,
                            reconciledModel = null,
                            reconciledRequestedModel = null,
                            reconciledEffort = null,
                        ),
                    )
                }
            }
        } else {
            coveredKeys.forEach { key ->
                val prev = lastCommittedFullSnapshotSeqByKey[key] ?: 0L
                if (startSeq > prev) {
                    lastCommittedFullSnapshotSeqByKey[key] = startSeq
                }
                val cur = localCommittedPickByKey[key]
                if (cur != null && cur.hasReconciledRowFields && cur.reconciledFieldsOrderSeq < startSeq) {
                    localCommittedPickByKey[key] = cur.copy(
                        hasReconciledRowFields = false,
                        reconciledFieldsOrderSeq = 0L,
                        reconciledLauncher = null,
                        reconciledModel = null,
                        reconciledRequestedModel = null,
                        reconciledEffort = null,
                    )
                }
            }
        }
    }

    private fun isSupersededByFullSnapshotLocked(sessionKey: SessionKey, fetchOrderSeq: Long): Boolean {
        val effectiveSeq = maxOf(lastCommittedFullSnapshotStartSeq, lastCommittedFullSnapshotSeqByKey[sessionKey] ?: 0L)
        return fetchOrderSeq < effectiveSeq
    }

    /**
     * Marks a completed direct HTTP mutation (such as `clearModelPick`) under [hubStorageLock], immediately
     * invalidating any earlier in-flight background reconciliation AND transferring any non-null prior before-image
     * guard into [retiredBeforeImagePicksByKey] so a subsequent clear cannot accept an older pre-restore pick
     * (R23-P2-1 / R38-P2-8 / R39-P2-10).
     */
    /**
     * R44-P2-16: Bumps [reconcileSessionSeqByKey] without disturbing [localCommittedPickByKey] so in-flight
     * pre-clear background reconciles cannot slip a stale pick into `state.sessions` while `DELETE /model` is on the wire!
     */
    fun fenceInFlightSessionReconcilesLocked(key: SessionKey) {
        reconcileSessionSeqByKey[key] = (reconcileSessionSeqByKey[key] ?: 0L) + 1L
    }

    fun markLocalModelPickMutationLocked(key: SessionKey) {
        localMutationPickSeqByKey[key] = (localMutationPickSeqByKey[key] ?: 0L) + 1L
        reconcileSessionSeqByKey[key] = (reconcileSessionSeqByKey[key] ?: 0L) + 1L
        val prior = localCommittedPickByKey.remove(key)
        retiredNullBeforeImageKeys.remove(key)
        pendingClearGuardByKey.remove(key)
        deferredInvalidatedClearGuardByKey.remove(key)
        val priorBeforeImage = prior?.expectedSupersededPick?.pick
        if (priorBeforeImage != null) {
            retiredBeforeImagePicksByKey.getOrPut(key) { LinkedHashSet() }.add(priorBeforeImage)
        }
    }

    /**
     * R40-P2-11: Marks a completed `clearModelPick` HTTP mutation and attaches a [PendingClearBeforeImageGuard] so
     * full HTTP snapshots carrying either the pre-clear pick or an earlier retired pre-restore pick cannot regress
     * the displayed session row while hub fleet publication catches up!
     */
    fun markLocalModelPickClearedLocked(
        key: SessionKey,
        manager: String?,
        effectiveManager: String?,
        defaultOwnerEpoch: Long,
        clearedPick: persona.core.contracts.ModelPick?,
        fallbackDisplayPick: persona.core.contracts.ModelPick?,
    ) {
        markLocalModelPickMutationLocked(key)
        val normMgr = SpatialAssistantModelsModel.normalizeManager(manager)
        val effMgr = if (normMgr == null) effectiveManager else normMgr
        val ep = if (normMgr == null) defaultOwnerEpoch else 0L
        pendingClearGuardByKey[key] = PendingClearBeforeImageGuard(
            manager = normMgr,
            effectiveManager = effMgr,
            defaultOwnerEpoch = ep,
            clearedPick = clearedPick,
            fallbackDisplayPick = fallbackDisplayPick,
            eventSeq = sessionsEventSeq,
            createdAtMs = nowMs(),
        )
    }

    /** R58-F4: Returns `(hasGuard, ownerValidatedFallbackDisplayPick)` for an active pending clear guard under [hubStorageLock]. */
    fun currentClearGuardFallbackLocked(key: SessionKey): Pair<Boolean, persona.core.contracts.ModelPick?> {
        val guard = pendingClearGuardByKey[key] ?: return false to null
        return true to guard.fallbackDisplayPick
    }

    /**
     * Synchronizes the observation baseline with a committed HTTP model-pick / restore result without bumping
     * [sessionModelPickEventSeqByKey], so a delayed WS echo of our own committed pick never falsely triggers
     * sequence divergence during the next mutation (R19-P2-8), while bumping [localMutationPickSeqByKey] &
     * [localCommittedPickSeqByKey] and recording concrete ownership + default epoch to fence concurrent
     * reconciliations and full live snapshots without contaminating another manager's row (R20-P2-7 / R22-P2-2 / R23-P2-3).
     */
    fun recordCommittedSessionModelPickLocked(
        key: SessionKey,
        manager: String?,
        pick: persona.core.contracts.ModelPick?,
        effectiveManager: String? = manager,
        defaultOwnerEpoch: Long = 0L,
    ) {
        recordCommittedSessionModelPickWithGuardLocked(
            key = key,
            manager = manager,
            pick = pick,
            effectiveManager = effectiveManager,
            defaultOwnerEpoch = defaultOwnerEpoch,
            expectedSupersededPick = null,
        )
    }

    /**
     * R37-P2-15: Variant of [recordCommittedSessionModelPickLocked] that also attaches a nullable-safe
     * [expectedSupersededPick] before-image guard so full live HTTP snapshots started AFTER a restore
     * (carrying kept pre-restore rows, including `modelPick = null`) cannot revert the restored pick until
     * the server actually converges or a newer WS event/mutation supersedes it.
     */
    fun recordCommittedSessionModelPickWithGuardLocked(
        key: SessionKey,
        manager: String?,
        pick: persona.core.contracts.ModelPick?,
        effectiveManager: String? = manager,
        defaultOwnerEpoch: Long = 0L,
        expectedSupersededPick: ExpectedSupersededPick? = null,
    ) {
        val normMgr = SpatialAssistantModelsModel.normalizeManager(manager)
        val effMgr = if (normMgr == null) effectiveManager else normMgr
        val ep = if (normMgr == null) defaultOwnerEpoch else 0L
        val prevEntry = localCommittedPickByKey[key]
        pendingClearGuardByKey.remove(key)
        deferredInvalidatedClearGuardByKey.remove(key)
        // R39-P2-10 / R40-P2-13: Preserve ANY earlier before-image (including nullable `null` in chains like
        // `null -> pick A -> pin A`!) across back-to-back mutations before fleet catch-up, while removing the
        // newly committed pick itself so deliberately re-selecting it is never flagged stale!
        val prevExpected = prevEntry?.expectedSupersededPick
        if (prevExpected != null) {
            val prevBeforeImage = prevExpected.pick
            if (prevBeforeImage == null) {
                if (pick != null) {
                    retiredNullBeforeImageKeys.add(key)
                }
            } else if (prevBeforeImage != pick) {
                retiredBeforeImagePicksByKey.getOrPut(key) { LinkedHashSet() }.add(prevBeforeImage)
            }
        }
        if (pick != null) {
            retiredBeforeImagePicksByKey[key]?.let { retired ->
                retired.remove(pick)
                if (retired.isEmpty()) retiredBeforeImagePicksByKey.remove(key)
            }
        } else {
            retiredNullBeforeImageKeys.remove(key)
        }
        val lastRowWsSeq = lastWsRowEventSeqByKey[key] ?: 0L
        // R32-P2-10 / R33-P2-7: Retain applicable reconciled row fields (launcher/model/requestedModel/effort) across
        // subsequent direct pick/pin commits using THIS session's WS event baseline (never global sessionsEventSeq!)
        // AND ONLY while not retired by a newer authoritative full HTTP snapshot!
        val keepReconciledFields = prevEntry != null &&
            prevEntry.hasReconciledRowFields &&
            prevEntry.manager == normMgr &&
            prevEntry.effectiveManager == effMgr &&
            prevEntry.defaultOwnerEpoch == ep &&
            lastRowWsSeq <= prevEntry.eventSeq &&
            !isSupersededByFullSnapshotLocked(key, prevEntry.reconciledFieldsOrderSeq)
        lastObservedSessionModelPickByKey[key] = pick
        localMutationPickSeqByKey[key] = (localMutationPickSeqByKey[key] ?: 0L) + 1L
        localCommittedPickSeqByKey[key] = (localCommittedPickSeqByKey[key] ?: 0L) + 1L
        localCommittedPickByKey[key] = LocalCommittedModelPick(
            manager = normMgr,
            effectiveManager = effMgr,
            defaultOwnerEpoch = ep,
            pick = pick,
            eventSeq = sessionsEventSeq,
            hasReconciledRowFields = keepReconciledFields,
            reconciledFieldsOrderSeq = if (keepReconciledFields) prevEntry.reconciledFieldsOrderSeq else 0L,
            reconciledLauncher = if (keepReconciledFields) prevEntry.reconciledLauncher else null,
            reconciledModel = if (keepReconciledFields) prevEntry.reconciledModel else null,
            reconciledRequestedModel = if (keepReconciledFields) prevEntry.reconciledRequestedModel else null,
            reconciledEffort = if (keepReconciledFields) prevEntry.reconciledEffort else null,
            expectedSupersededPick = expectedSupersededPick,
            committedAtMs = nowMs(),
        )
        // R32-P2-11: Keep any locally preserved search stub aligned with committed direct modelPick!
        searchOpenedSessions[key]?.let { stub ->
            if (SpatialAssistantModelsModel.normalizeManager(stub.manager) == normMgr) {
                searchOpenedSessions[key] = stub.copy(modelPick = pick)
            }
        }
    }

    fun sessionModelPickEventSeqLocked(key: SessionKey): Long =
        sessionModelPickEventSeqByKey[key] ?: 0L

    fun localCommittedPickSeqLocked(key: SessionKey): Long =
        localCommittedPickSeqByKey[key] ?: 0L

    fun snapshotLocalCommittedPickSeqsLocked(): Map<SessionKey, Long> =
        localCommittedPickSeqByKey.toMap()

    /**
     * Preserves any locally committed HTTP `ModelPick` written after [startLocalPickSeqs] was captured when no
     * newer live WS session event has arrived for that session since the local commit AND the session row's
     * manager (and for unstamped rows, concrete default owner + epoch!) still matches (R21-P2-7 / R22-P2-2 / R23-P2-3).
     * Caller MUST hold [hubStorageLock].
     */
    fun overlayUnreplayedLocalModelPicksLocked(
        replayed: List<Session>,
        startLocalPickSeqs: Map<SessionKey, Long>,
        observedDefaultManager: String? = null,
        observedDefaultEpoch: Long = 0L,
        defaultOwnershipInvalidated: Boolean = false,
        fullSnapshotStartSeq: Long = Long.MAX_VALUE,
        protectedBeforeImageKeysOut: MutableSet<SessionKey>? = null,
        fullSnapshotStartMs: Long = nowMs(),
        expiredClearGuardKeysOut: MutableSet<SessionKey>? = null,
        retainedClearGuardKeysOut: MutableSet<SessionKey>? = null,
        rawSnapshot: List<Session>? = null,
        wsOnlyConvergedClearKeysOut: MutableSet<SessionKey>? = null,
        rawFetchStartObservedDefaultManager: String? = observedDefaultManager,
        rawFetchStartObservedDefaultEpoch: Long = observedDefaultEpoch,
        rawFetchStartDefaultOwnershipInvalidated: Boolean = defaultOwnershipInvalidated,
        fullSnapshotStartEventSeq: Long = Long.MAX_VALUE,
    ): List<Session> {
        if (localCommittedPickSeqByKey.isEmpty() && pendingClearGuardByKey.isEmpty() && deferredInvalidatedClearGuardByKey.isEmpty()) return replayed
        val normObservedMgr = SpatialAssistantModelsModel.normalizeManager(observedDefaultManager)
        val rawByKey = rawSnapshot?.associateBy { it.key }
        val coveredKeys = HashSet<SessionKey>(replayed.size)
        val overlaid = replayed.map { row ->
            coveredKeys.add(row.key)
            val rawRow = if (rawByKey != null) rawByKey[row.key] else row
            val curSeq = localCommittedPickSeqByKey[row.key] ?: 0L
            val startSeq = startLocalPickSeqs[row.key] ?: 0L
            val entry = localCommittedPickByKey[row.key]
            val lastWsSeq = lastWsRowEventSeqByKey[row.key] ?: 0L
            val rowMgr = SpatialAssistantModelsModel.normalizeManager(row.manager)
            if (entry == null) {
                // R40-P2-11 / R41-P2-11 / R41-P2-12 / R43-P2-14 / R44-P2-10 / R56-P2-7: Protect a pending clear from
                // full HTTP snapshots echoing the pre-clear pick, Go's intermediate pinned logical reset, or an earlier
                // retired pre-restore pick (`A`), bounded by BEFORE_IMAGE_GUARD_TTL_MS. Only retire clear protection
                // when RAW HTTP itself converged (`!rawStaleEcho`) or TTL expired — NEVER when WS replay masked a
                // still-stale raw HTTP snapshot!
                val clearGuard = pendingClearGuardByKey[row.key]
                if (clearGuard != null) {
                    // R52-P1-4 / R53-P2-11 / R53-P2-12 / R57-P2-5: Unify concrete owner matching with ModelsCoordinator.
                    val clearConcreteOwnerMatches = rowMatchesClearProvenance(
                        provenanceManager = clearGuard.manager,
                        effectiveManager = clearGuard.effectiveManager,
                        provenanceDefaultEpoch = clearGuard.defaultOwnerEpoch,
                        rowMgr = rowMgr,
                        observedDefaultManager = normObservedMgr,
                        observedDefaultEpoch = observedDefaultEpoch,
                        defaultOwnershipInvalidated = defaultOwnershipInvalidated,
                        requireEpochMatchForUnstamped = false,
                    )
                    // R57-P2-5: Explicitly stamped matching rows (`rowMgr != null`) remain usable across default-epoch
                    // rotation; only unstamped rows (`rowMgr == null`) require matching `defaultOwnerEpoch`!
                    val clearEpochMatches = clearGuard.manager != null ||
                        rowMgr != null ||
                        clearGuard.defaultOwnerEpoch == observedDefaultEpoch
                    val clearLastWsSeq = effectiveLastWsSeqForOwnerLocked(
                        key = row.key,
                        provenanceManager = clearGuard.manager,
                        effectiveManager = clearGuard.effectiveManager,
                    )
                    if (clearConcreteOwnerMatches) {
                        deferredInvalidatedClearGuardByKey.remove(row.key)
                        val clearGuardWithinTtl = (fullSnapshotStartMs - clearGuard.createdAtMs) < BEFORE_IMAGE_GUARD_TTL_MS
                        val clearStaleEcho = (clearGuard.clearedPick != null && (
                            row.modelPick == clearGuard.clearedPick ||
                                isIntermediatePinnedClearEcho(clearGuard.clearedPick, row.modelPick)
                            )) || isPickStaleAgainstClearLocked(row.key, row.modelPick)
                        // R57-P2-7 / R58-F6: Validate raw HTTP row ownership independently — requiring uninterrupted
                        // matching default ownership from fetch start through commit & provenance epoch for unstamped
                        // raw rows while preserving explicit matching stamps across rotation!
                        val rawRowMgr = rawRow?.let { SpatialAssistantModelsModel.normalizeManager(it.manager) }
                        val rawOwnerConsistentAcrossFetch = rawRow != null && rawRowMatchesClearConvergence(
                            provenanceManager = clearGuard.manager,
                            effectiveManager = clearGuard.effectiveManager,
                            provenanceDefaultEpoch = clearGuard.defaultOwnerEpoch,
                            rawRowMgr = rawRowMgr,
                            startObservedDefaultManager = rawFetchStartObservedDefaultManager,
                            startObservedDefaultEpoch = rawFetchStartObservedDefaultEpoch,
                            startDefaultOwnershipInvalidated = rawFetchStartDefaultOwnershipInvalidated,
                            endObservedDefaultManager = normObservedMgr,
                            endObservedDefaultEpoch = observedDefaultEpoch,
                            endDefaultOwnershipInvalidated = defaultOwnershipInvalidated,
                            requireProvenanceEpochMatch = false,
                        )
                        val rawOwnerVerified = rawOwnerConsistentAcrossFetch && rawRowMatchesClearConvergence(
                            provenanceManager = clearGuard.manager,
                            effectiveManager = clearGuard.effectiveManager,
                            provenanceDefaultEpoch = clearGuard.defaultOwnerEpoch,
                            rawRowMgr = rawRowMgr,
                            startObservedDefaultManager = rawFetchStartObservedDefaultManager,
                            startObservedDefaultEpoch = rawFetchStartObservedDefaultEpoch,
                            startDefaultOwnershipInvalidated = rawFetchStartDefaultOwnershipInvalidated,
                            endObservedDefaultManager = normObservedMgr,
                            endObservedDefaultEpoch = observedDefaultEpoch,
                            endDefaultOwnershipInvalidated = defaultOwnershipInvalidated,
                            requireProvenanceEpochMatch = true,
                        )
                        val rawClearStaleEcho = rawRow == null || !rawOwnerVerified || (clearGuard.clearedPick != null && (
                            rawRow.modelPick == clearGuard.clearedPick ||
                                isIntermediatePinnedClearEcho(clearGuard.clearedPick, rawRow.modelPick)
                            )) || isPickStaleAgainstClearLocked(row.key, rawRow.modelPick)
                        val lastWsProv = lastWsRowProvenanceByKey[row.key]
                        val wsReplayedSinceStart = fullSnapshotStartEventSeq != Long.MAX_VALUE &&
                            lastWsProv != null &&
                            lastWsProv.eventSeq > fullSnapshotStartEventSeq
                        val verifiedWsReplayed = if (fullSnapshotStartEventSeq != Long.MAX_VALUE) {
                            wsReplayedSinceStart && finalWsRowMatchesOwnerLocked(
                                provenance = lastWsProv,
                                provenanceManager = clearGuard.manager,
                                effectiveManager = clearGuard.effectiveManager,
                            )
                        } else if (rawRow != null && row != rawRow) {
                            lastWsProv == null || finalWsRowMatchesOwnerLocked(
                                provenance = lastWsProv,
                                provenanceManager = clearGuard.manager,
                                effectiveManager = clearGuard.effectiveManager,
                            )
                        } else {
                            false
                        }
                        // R59-P2-4 / R60-P2-4 / R60-P2-5: Evaluate cross-owner/invalidated raw ownership AND final
                        // replayed WS provenance BEFORE guard TTL expiry so neither TTL expiry on a cross-owner raw
                        // row nor mixed-owner WS replay can confirm a clear, while genuine same-owner snapshots still
                        // honor TTL expiry across same-manager epoch rotation!
                        val crossOwnerOrInvalidFinalRow = if (fullSnapshotStartEventSeq != Long.MAX_VALUE) {
                            if (wsReplayedSinceStart) !verifiedWsReplayed else !rawOwnerConsistentAcrossFetch
                        } else {
                            !rawOwnerConsistentAcrossFetch && !verifiedWsReplayed
                        }
                        val unverifiedWithinTtlRow = if (fullSnapshotStartEventSeq != Long.MAX_VALUE) {
                            if (wsReplayedSinceStart) !verifiedWsReplayed else !rawOwnerVerified
                        } else {
                            !rawOwnerVerified && !verifiedWsReplayed
                        }
                        if (crossOwnerOrInvalidFinalRow) {
                            protectedBeforeImageKeysOut?.add(row.key)
                            retainedClearGuardKeysOut?.add(row.key)
                            return@map row.copy(modelPick = clearGuard.fallbackDisplayPick)
                        } else if (!clearGuardWithinTtl) {
                            pendingClearGuardByKey.remove(row.key)
                            retiredBeforeImagePicksByKey.remove(row.key)
                            retiredNullBeforeImageKeys.remove(row.key)
                            if (clearStaleEcho) {
                                expiredClearGuardKeysOut?.add(row.key)
                            }
                        } else if (unverifiedWithinTtlRow) {
                            protectedBeforeImageKeysOut?.add(row.key)
                            retainedClearGuardKeysOut?.add(row.key)
                            return@map row.copy(modelPick = clearGuard.fallbackDisplayPick)
                        } else if (clearEpochMatches && clearLastWsSeq <= clearGuard.eventSeq) {
                            if (clearStaleEcho) {
                                protectedBeforeImageKeysOut?.add(row.key)
                                return@map row.copy(modelPick = clearGuard.fallbackDisplayPick)
                            } else if (rawClearStaleEcho) {
                                // R56-P2-7 / R57-P2-7: WS replay made `row` appear converged while raw HTTP was either
                                // still stale OR lacked verified matching ownership within TTL — keep guard intact!
                                wsOnlyConvergedClearKeysOut?.add(row.key)
                                retainedClearGuardKeysOut?.add(row.key)
                            } else {
                                pendingClearGuardByKey.remove(row.key)
                                retiredBeforeImagePicksByKey.remove(row.key)
                                retiredNullBeforeImageKeys.remove(row.key)
                            }
                        } else if (clearStaleEcho) {
                            retainedClearGuardKeysOut?.add(row.key)
                        } else if (rawClearStaleEcho) {
                            wsOnlyConvergedClearKeysOut?.add(row.key)
                            retainedClearGuardKeysOut?.add(row.key)
                        } else {
                            pendingClearGuardByKey.remove(row.key)
                            retiredBeforeImagePicksByKey.remove(row.key)
                            retiredNullBeforeImageKeys.remove(row.key)
                        }
                    } else if (clearGuard.manager == null && rowMgr == null && defaultOwnershipInvalidated) {
                        // R49-P2-11 / R50-P2-10 / R51-P2-7 / R51-P2-8: While default ownership is invalidated across
                        // reconnect, retain the guard and record its expected manager for BOTH stale echoes AND
                        // genuinely cleared rows (`modelPick == null`), because ModelsCoordinator skips convergence
                        // while invalidated! Only keep the bounded timer armed on stale echoes within 2x TTL.
                        val alreadyDeferredSameOwner = row.key in deferredInvalidatedClearGuardByKey &&
                            deferredInvalidatedClearGuardByKey[row.key] == clearGuard.effectiveManager
                        deferredInvalidatedClearGuardByKey[row.key] = clearGuard.effectiveManager
                        if (!alreadyDeferredSameOwner) {
                            deferredInvalidatedClearGuardEpoch += 1L
                        }
                        val clearStaleEcho = (clearGuard.clearedPick != null && (
                            row.modelPick == clearGuard.clearedPick ||
                                isIntermediatePinnedClearEcho(clearGuard.clearedPick, row.modelPick)
                            )) || isPickStaleAgainstClearLocked(row.key, row.modelPick)
                        if (clearStaleEcho && (fullSnapshotStartMs - clearGuard.createdAtMs) < BEFORE_IMAGE_GUARD_TTL_MS * 2L) {
                            retainedClearGuardKeysOut?.add(row.key)
                        }
                    }
                }
                return@map row
            }
            val entryEffMgr = SpatialAssistantModelsModel.normalizeManager(entry.effectiveManager)
            val entryHasClearGuard = row.key in pendingClearGuardByKey
            // R57-P2-5 / R58-F5: Preserve unified clear provenance for BOTH active clear guards AND completed
            // clear-origin commits (`entry.isClearOrigin`) so an older stamped full snapshot arriving AFTER a
            // converged targeted GET retired `pendingClearGuardByKey` still matches and never regresses the pick!
            val useClearProvenance = entryHasClearGuard || entry.isClearOrigin
            // R61-P2-4: Separate current effective-owner eligibility from original default-owner epoch matching so
            // ownerless committed entries after A -> B -> A epoch rotation STILL enforce cross-owner raw HTTP and
            // mixed-owner WS replay protection before permitting authoritative coverage or guard retirement!
            val effectiveOwnerMatches = if (useClearProvenance) {
                rowMatchesClearProvenance(
                    provenanceManager = entry.manager,
                    effectiveManager = entry.effectiveManager,
                    provenanceDefaultEpoch = entry.defaultOwnerEpoch,
                    rowMgr = rowMgr,
                    observedDefaultManager = normObservedMgr,
                    observedDefaultEpoch = observedDefaultEpoch,
                    defaultOwnershipInvalidated = defaultOwnershipInvalidated,
                    requireEpochMatchForUnstamped = false,
                )
            } else if (entry.manager != null) {
                entry.manager == rowMgr
            } else {
                rowMgr == null &&
                    !defaultOwnershipInvalidated &&
                    entryEffMgr == normObservedMgr
            }
            val ownerEpochMatches = entry.manager != null ||
                (useClearProvenance && rowMgr != null) ||
                entry.defaultOwnerEpoch == observedDefaultEpoch
            val ownerMatches = effectiveOwnerMatches && ownerEpochMatches
            val entryLastWsSeq = if (useClearProvenance) {
                effectiveLastWsSeqForOwnerLocked(
                    key = row.key,
                    provenanceManager = entry.manager,
                    effectiveManager = entry.effectiveManager,
                )
            } else {
                lastWsSeq
            }
            // R25-P2-1: Direct local writes (reconcileFetchOrderSeq == null) always overlay; single-session
            // reconciliations ONLY overlay when started AFTER this full snapshot began!
            val overlayNewerThanSnapshot = entry.reconcileFetchOrderSeq == null ||
                entry.reconcileFetchOrderSeq > fullSnapshotStartSeq
            // R37-P2-15 / R39-P2-10 / R39-P2-12 / R40-P2-13 / R40-P2-14 / R56-P2-7 / R57-P2-7 / R58-F6:
            // Protect committed picks/restores across full snapshots started AFTER the mutation whenever the hub's
            // kept `/api/v1/sessions` still echoes the pre-mutation before-image (including `null` across chained
            // `null -> pick A -> pin A` writes!), bounded by BEFORE_IMAGE_GUARD_TTL_MS so a genuine coalesced remote
            // reversal (`unpinned A -> pin A -> remote unpin A`) ALWAYS converges automatically on re-check!
            val guardWithinTtl = (fullSnapshotStartMs - entry.committedAtMs) < BEFORE_IMAGE_GUARD_TTL_MS
            val retiredEcho = row.modelPick != null &&
                row.modelPick in retiredBeforeImagePicksByKey[row.key].orEmpty()
            val retiredNullEcho = entry.pick != null &&
                row.modelPick == null &&
                row.key in retiredNullBeforeImageKeys
            val beforeImageEcho = guardWithinTtl && (
                (entry.expectedSupersededPick != null && (
                    row.modelPick == entry.expectedSupersededPick.pick ||
                        isIntermediatePinnedClearEcho(entry.expectedSupersededPick.pick, row.modelPick)
                    )) ||
                    retiredEcho ||
                    retiredNullEcho
                )
            val hasActiveBeforeImageProtection = entryHasClearGuard ||
                entry.expectedSupersededPick != null ||
                retiredBeforeImagePicksByKey[row.key]?.isNotEmpty() == true ||
                (entry.pick != null && row.key in retiredNullBeforeImageKeys)
            val rawRowMgrForEntry = rawRow?.let { SpatialAssistantModelsModel.normalizeManager(it.manager) }
            val rawOwnerConsistentForEntry = rawRow != null && rawRowMatchesClearConvergence(
                provenanceManager = entry.manager,
                effectiveManager = entry.effectiveManager,
                provenanceDefaultEpoch = entry.defaultOwnerEpoch,
                rawRowMgr = rawRowMgrForEntry,
                startObservedDefaultManager = rawFetchStartObservedDefaultManager,
                startObservedDefaultEpoch = rawFetchStartObservedDefaultEpoch,
                startDefaultOwnershipInvalidated = rawFetchStartDefaultOwnershipInvalidated,
                endObservedDefaultManager = normObservedMgr,
                endObservedDefaultEpoch = observedDefaultEpoch,
                endDefaultOwnershipInvalidated = defaultOwnershipInvalidated,
                requireProvenanceEpochMatch = false,
            )
            val rawOwnerVerifiedForEntry = rawOwnerConsistentForEntry && rawRowMatchesClearConvergence(
                provenanceManager = entry.manager,
                effectiveManager = entry.effectiveManager,
                provenanceDefaultEpoch = entry.defaultOwnerEpoch,
                rawRowMgr = rawRowMgrForEntry,
                startObservedDefaultManager = rawFetchStartObservedDefaultManager,
                startObservedDefaultEpoch = rawFetchStartObservedDefaultEpoch,
                startDefaultOwnershipInvalidated = rawFetchStartDefaultOwnershipInvalidated,
                endObservedDefaultManager = normObservedMgr,
                endObservedDefaultEpoch = observedDefaultEpoch,
                endDefaultOwnershipInvalidated = defaultOwnershipInvalidated,
                requireProvenanceEpochMatch = true,
            )
            val rawBeforeImageEcho = guardWithinTtl && hasActiveBeforeImageProtection && (
                rawRow == null ||
                    !rawOwnerVerifiedForEntry ||
                    (entry.expectedSupersededPick != null && (
                        rawRow.modelPick == entry.expectedSupersededPick.pick ||
                            isIntermediatePinnedClearEcho(entry.expectedSupersededPick.pick, rawRow.modelPick)
                        )) ||
                    (rawRow.modelPick != null && rawRow.modelPick in retiredBeforeImagePicksByKey[row.key].orEmpty()) ||
                    (entry.pick != null && rawRow.modelPick == null && row.key in retiredNullBeforeImageKeys)
                )
            val lastWsProvForEntry = lastWsRowProvenanceByKey[row.key]
            val wsReplayedSinceStartForEntry = fullSnapshotStartEventSeq != Long.MAX_VALUE &&
                lastWsProvForEntry != null &&
                lastWsProvForEntry.eventSeq > fullSnapshotStartEventSeq
            val verifiedWsReplayedForEntry = if (fullSnapshotStartEventSeq != Long.MAX_VALUE) {
                wsReplayedSinceStartForEntry && finalWsRowMatchesOwnerLocked(
                    provenance = lastWsProvForEntry,
                    provenanceManager = entry.manager,
                    effectiveManager = entry.effectiveManager,
                )
            } else if (rawRow != null && row != rawRow) {
                lastWsProvForEntry == null || finalWsRowMatchesOwnerLocked(
                    provenance = lastWsProvForEntry,
                    provenanceManager = entry.manager,
                    effectiveManager = entry.effectiveManager,
                )
            } else {
                false
            }
            val crossOwnerOrInvalidForEntry = if (fullSnapshotStartEventSeq != Long.MAX_VALUE) {
                if (wsReplayedSinceStartForEntry) !verifiedWsReplayedForEntry else !rawOwnerConsistentForEntry
            } else {
                !rawOwnerConsistentForEntry && !verifiedWsReplayedForEntry
            }
            val unverifiedWithinTtlForEntry = if (fullSnapshotStartEventSeq != Long.MAX_VALUE) {
                if (wsReplayedSinceStartForEntry) !verifiedWsReplayedForEntry else !rawOwnerVerifiedForEntry
            } else {
                !rawOwnerVerifiedForEntry && !verifiedWsReplayedForEntry
            }
            // R60-P2-4 / R60-P2-5 / R61-P2-4: Evaluate cross-owner/invalidated raw ownership AND final replayed WS
            // provenance on `effectiveOwnerMatches` (independent of original epoch rotation!) BEFORE permitting
            // authoritative coverage or guard retirement; also reject epoch-rotated unverified rows within TTL!
            val unverifiedRawOnlyEntry = hasActiveBeforeImageProtection &&
                effectiveOwnerMatches &&
                (crossOwnerOrInvalidForEntry || (guardWithinTtl && unverifiedWithinTtlForEntry))
            if (unverifiedRawOnlyEntry) {
                protectedBeforeImageKeysOut?.add(row.key)
                retainedClearGuardKeysOut?.add(row.key)
                // R62: When protecting a committed entry against an unverified/cross-owner row, also preserve its
                // reconciled runtime fields so cross-owner launcher/model/effort never leak into the displayed row!
                return@map if (entry.hasReconciledRowFields) {
                    row.copy(
                        modelPick = entry.pick,
                        launcher = entry.reconciledLauncher,
                        model = entry.reconciledModel,
                        requestedModel = entry.reconciledRequestedModel,
                        effort = entry.reconciledEffort,
                    )
                } else {
                    row.copy(modelPick = entry.pick)
                }
            }
            val shouldOverlay = effectiveOwnerMatches &&
                entryLastWsSeq <= entry.eventSeq && (
                (ownerEpochMatches && curSeq != startSeq && overlayNewerThanSnapshot) || beforeImageEcho
                )
            if (shouldOverlay) {
                if (beforeImageEcho) {
                    protectedBeforeImageKeysOut?.add(row.key)
                }
                if (rawBeforeImageEcho) {
                    wsOnlyConvergedClearKeysOut?.add(row.key)
                    if (!beforeImageEcho) {
                        retainedClearGuardKeysOut?.add(row.key)
                    }
                }
                // R31-P2-12 / R32-P2-10 / R33-P2-7: Only overlay reconciled row fields when their authoritative
                // reconcile order seq is strictly newer than THIS full snapshot's start seq!
                if (entry.hasReconciledRowFields && entry.reconciledFieldsOrderSeq > fullSnapshotStartSeq) {
                    row.copy(
                        modelPick = entry.pick,
                        launcher = entry.reconciledLauncher,
                        model = entry.reconciledModel,
                        requestedModel = entry.reconciledRequestedModel,
                        effort = entry.reconciledEffort,
                    )
                } else {
                    row.copy(modelPick = entry.pick)
                }
            } else {
                // Once a full snapshot delivers a RAW HTTP row converged past the pre-mutation before-image(s) — OR
                // once the bounded before-image TTL expires on a verified same-owner snapshot — retire guards!
                // If WS replay converged `row` while raw HTTP itself was still stale within TTL, preserve guards!
                if (effectiveOwnerMatches && !beforeImageEcho && rawBeforeImageEcho) {
                    wsOnlyConvergedClearKeysOut?.add(row.key)
                    retainedClearGuardKeysOut?.add(row.key)
                } else if (entryHasClearGuard && beforeImageEcho) {
                    retainedClearGuardKeysOut?.add(row.key)
                } else if (curSeq == startSeq &&
                    effectiveOwnerMatches &&
                    !beforeImageEcho &&
                    !crossOwnerOrInvalidForEntry &&
                    (!guardWithinTtl || !unverifiedWithinTtlForEntry)
                ) {
                    val staleEchoWithoutTtl = (entry.expectedSupersededPick != null && (
                        row.modelPick == entry.expectedSupersededPick.pick ||
                            isIntermediatePinnedClearEcho(entry.expectedSupersededPick.pick, row.modelPick)
                        )) || retiredEcho || retiredNullEcho
                    if (!guardWithinTtl && staleEchoWithoutTtl && entryHasClearGuard) {
                        expiredClearGuardKeysOut?.add(row.key)
                    }
                    if (entry.expectedSupersededPick != null) {
                        localCommittedPickByKey[row.key] = entry.copy(expectedSupersededPick = null)
                    }
                    pendingClearGuardByKey.remove(row.key)
                    retiredBeforeImagePicksByKey.remove(row.key)
                    retiredNullBeforeImageKeys.remove(row.key)
                } else if (hasActiveBeforeImageProtection && entry.manager == null && rowMgr == null && defaultOwnershipInvalidated) {
                    val alreadyDeferredSameOwner = row.key in deferredInvalidatedClearGuardByKey &&
                        deferredInvalidatedClearGuardByKey[row.key] == entry.effectiveManager
                    deferredInvalidatedClearGuardByKey[row.key] = entry.effectiveManager
                    if (!alreadyDeferredSameOwner) {
                        deferredInvalidatedClearGuardEpoch += 1L
                    }
                    val staleEchoWithoutTtl = (entry.expectedSupersededPick != null && (
                        row.modelPick == entry.expectedSupersededPick.pick ||
                            isIntermediatePinnedClearEcho(entry.expectedSupersededPick.pick, row.modelPick)
                        )) || retiredEcho || retiredNullEcho
                    if (staleEchoWithoutTtl && (fullSnapshotStartMs - entry.committedAtMs) < BEFORE_IMAGE_GUARD_TTL_MS * 2L) {
                        retainedClearGuardKeysOut?.add(row.key)
                    }
                }
                row
            }
        }
        if (!defaultOwnershipInvalidated && deferredInvalidatedClearGuardByKey.isNotEmpty()) {
            val it = deferredInvalidatedClearGuardByKey.entries.iterator()
            while (it.hasNext()) {
                val (key, expectedMgr) = it.next()
                if (SpatialAssistantModelsModel.normalizeManager(expectedMgr) == normObservedMgr && key !in coveredKeys) {
                    // R52-P2-8: Retire ONLY the deferred refresh marker when a matching full snapshot omits `key`;
                    // keep `pendingClearGuardByKey` / `retiredBeforeImagePicksByKey` intact so if the session was
                    // temporarily removed via a machine SessionsEvent and later returns, TTL expiry still fires!
                    it.remove()
                }
            }
        }
        return overlaid
    }

    /**
     * R53-P2-15: Evaluates [pendingClearGuardByKey] against incoming WebSocket session rows (`SessionsEvent` /
     * `SessionRowEvent`) under [hubStorageLock] using the exact same owner-matching predicate as
     * [overlayUnreplayedLocalModelPicksLocked] and [SpatialAssistantModelsCoordinator]. When a temporarily absent
     * session returns via WebSocket after [BEFORE_IMAGE_GUARD_TTL_MS] with a stale pre-clear pick, retires the guard
     * and returns its key so pending clear banners settle immediately; when still within TTL on a stale echo, records
     * it in [retainedClearGuardKeysOut] so a bounded post-TTL snapshot recheck can be armed!
     */
    fun evaluateWsClearGuardsLocked(
        incoming: List<Session>,
        observedDefaultManager: String?,
        defaultOwnershipInvalidated: Boolean,
        nowTimestampMs: Long = nowMs(),
        retainedClearGuardKeysOut: MutableSet<SessionKey>? = null,
    ): Set<SessionKey> {
        if (pendingClearGuardByKey.isEmpty() || incoming.isEmpty()) return emptySet()
        val normObservedMgr = SpatialAssistantModelsModel.normalizeManager(observedDefaultManager)
        val expired = HashSet<SessionKey>()
        for (row in incoming) {
            val clearGuard = pendingClearGuardByKey[row.key] ?: continue
            val rowMgr = SpatialAssistantModelsModel.normalizeManager(row.manager)
            val guardEffMgr = SpatialAssistantModelsModel.normalizeManager(clearGuard.effectiveManager)
            val ownerMatches = if (clearGuard.manager != null) {
                clearGuard.manager == rowMgr
            } else if (rowMgr != null) {
                guardEffMgr != null && guardEffMgr == rowMgr
            } else {
                !defaultOwnershipInvalidated && guardEffMgr == normObservedMgr
            }
            if (ownerMatches) {
                deferredInvalidatedClearGuardByKey.remove(row.key)
                val clearStaleEcho = (clearGuard.clearedPick != null && (
                    row.modelPick == clearGuard.clearedPick ||
                        isIntermediatePinnedClearEcho(clearGuard.clearedPick, row.modelPick)
                    )) || isPickStaleAgainstClearLocked(row.key, row.modelPick)
                val withinTtl = (nowTimestampMs - clearGuard.createdAtMs) < BEFORE_IMAGE_GUARD_TTL_MS
                if (!withinTtl) {
                    pendingClearGuardByKey.remove(row.key)
                    retiredBeforeImagePicksByKey.remove(row.key)
                    if (clearStaleEcho) {
                        expired.add(row.key)
                    }
                } else if (clearStaleEcho) {
                    retainedClearGuardKeysOut?.add(row.key)
                }
                // R54-P2-8: When `withinTtl && !clearStaleEcho`, intentionally retain `pendingClearGuardByKey[row.key]`
                // (whose `fallbackDisplayPick` and `eventSeq` were already advanced by `advanceClearGuardFromWsRowLocked`)
                // so a lagging HTTP `/api/v1/sessions` snapshot arriving within TTL cannot regress the WS update!
            } else if (clearGuard.manager == null && rowMgr == null && defaultOwnershipInvalidated) {
                val alreadyDeferredSameOwner = row.key in deferredInvalidatedClearGuardByKey &&
                    deferredInvalidatedClearGuardByKey[row.key] == clearGuard.effectiveManager
                deferredInvalidatedClearGuardByKey[row.key] = clearGuard.effectiveManager
                if (!alreadyDeferredSameOwner) {
                    deferredInvalidatedClearGuardEpoch += 1L
                }
                val clearStaleEcho = (clearGuard.clearedPick != null && (
                    row.modelPick == clearGuard.clearedPick ||
                        isIntermediatePinnedClearEcho(clearGuard.clearedPick, row.modelPick)
                    )) || isPickStaleAgainstClearLocked(row.key, row.modelPick)
                if (clearStaleEcho && (nowTimestampMs - clearGuard.createdAtMs) < BEFORE_IMAGE_GUARD_TTL_MS * 2L) {
                    retainedClearGuardKeysOut?.add(row.key)
                }
            }
        }
        return expired
    }

    /**
     * R39-P2-11: Observes authoritative HTTP session snapshots under [hubStorageLock] so pick transitions delivered
     * via HTTP refresh (e.g. `null -> B -> null` on `sessions_list`-only hubs without row-bearing WS events) advance
     * [sessionModelPickEventSeqByKey] and fence delayed restore/pick responses from overwriting newer remote resets!
     */
    fun observeAuthoritativeSessionsSnapshotLocked(
        sessions: List<Session>,
        coveredKeys: Set<SessionKey>,
    ) {
        sessions.forEach { s ->
            if (s.key in coveredKeys) {
                observeLiveSessionModelPickLocked(s)
            }
        }
    }

    /**
     * Fetches the authoritative session snapshot using targeted single-session lookup
     * (`GET /api/v1/sessions?machine_id=...&session_id=...`, falling back on legacy hubs to machine-scoped and full
     * [activeChatTransport] fetches so large >16 MiB fleets never fail post-clear reconciliation — R39-P2-14),
     * replays any WS events received while the GET was in flight, validates live-row ownership against
     * [expectedManager] / [expectedEffectiveManager] / [expectedDefaultEpoch], and updates [sessionKey] in [state]
     * unless superseded by a hub generation change, a newer full HTTP snapshot, a newer reconciliation, or a newer
     * direct local mutation (R20-P2-7 / R22-P2-3 / R23-P2-1 / R23-P2-2 / R24-P2-1 / R24-P2-3).
     * Returns [SessionReconcileOutcome.Applied] when the live row was updated, [SessionReconcileOutcome.Superseded]
     * when ownership/order moved on, or [SessionReconcileOutcome.Failed] when the GET failed, replay overflowed,
     * transport was unavailable, or the row was missing so callers can retain retry/error state.
     */
    internal suspend fun reconcileAuthoritativeSessionRow(
        hubGen: Long,
        sessionKey: SessionKey,
        state: MutableStateFlow<SpatialUiState>,
        expectedManager: String? = null,
        expectedEffectiveManager: String? = expectedManager,
        expectedDefaultEpoch: Long = 0L,
        defaultManagerDiscovery: SpatialDefaultManagerDiscovery? = null,
        validateManager: Boolean = false,
        expectedClearedPick: persona.core.contracts.ModelPick? = null,
        expectedSupersededPick: ExpectedSupersededPick? = null,
        isClearReconcile: Boolean = false,
        expectedMutationSeq: Long? = null,
    ): SessionReconcileOutcome {
        val start = synchronized(hubStorageLock) {
            if (lifecycleGen != hubGen) return SessionReconcileOutcome.Superseded
            // R42-P2-25 / R42-P2-26: Bind delayed clear/restore reconciliations strictly to their originating
            // local mutation sequence so a newer pin or model pick committing before dispatch returns Superseded!
            val curMutationSeq = localMutationPickSeqByKey[sessionKey] ?: 0L
            if (expectedMutationSeq != null && curMutationSeq != expectedMutationSeq) {
                return SessionReconcileOutcome.Superseded
            }
            val transport = activeChatTransport
            val connection = activeLiveConnection
            val token = activeToken?.takeIf(String::isNotBlank)
            val baseUrl = (connection?.route?.value?.endpoint?.url ?: activeHubUrl)?.takeIf(String::isNotBlank)
            if (transport == null && singleSessionFetchOverrideForTest == null && (connection == null || token == null || baseUrl == null)) {
                return SessionReconcileOutcome.Failed
            }
            val nextRecSeq = (reconcileSessionSeqByKey[sessionKey] ?: 0L) + 1L
            reconcileSessionSeqByKey[sessionKey] = nextRecSeq
            sessionsFetchOrderSeq += 1L
            val discAtStart = defaultManagerDiscovery ?: this.defaultManagerDiscovery
            val startObsOk = discAtStart == null || (discAtStart.hasObservedLocked(hubGen) && !discAtStart.isOwnershipInvalidatedLocked(hubGen))
            val startObsMgr = if (startObsOk) SpatialAssistantModelsModel.normalizeManager(discAtStart?.observedManagerLocked(hubGen)) else null
            val startObsEpoch = discAtStart?.ownerEstablishedSeqLocked(hubGen) ?: 0L
            val startInvalidated = discAtStart != null && !startObsOk
            ReconcileStart(
                transport = transport,
                connection = connection,
                baseUrl = baseUrl,
                token = token,
                startEventSeq = sessionsEventSeq,
                startMutationSeq = expectedMutationSeq ?: curMutationSeq,
                reconcileSeq = nextRecSeq,
                fetchOrderSeq = sessionsFetchOrderSeq,
                startObservedDefaultManager = startObsMgr,
                startObservedDefaultEpoch = startObsEpoch,
                startDefaultOwnershipInvalidated = startInvalidated,
            )
        }
        fun isRowPickStaleLocked(pick: persona.core.contracts.ModelPick?): Boolean {
            if (expectedClearedPick != null && (
                    pick == expectedClearedPick ||
                        isIntermediatePinnedClearEcho(expectedClearedPick, pick)
                    )
            ) {
                return true
            }
            if (expectedSupersededPick != null && pick == expectedSupersededPick.pick) return true
            if (!isClearReconcile && expectedSupersededPick != null && pick == null && sessionKey in retiredNullBeforeImageKeys) {
                return true
            }
            if ((isClearReconcile || expectedClearedPick != null || expectedSupersededPick != null) &&
                isPickStaleAgainstClearLocked(sessionKey, pick)
            ) {
                return true
            }
            // R44-P2-18: Protect any unrelated active pending-clear guard from a generic uncertain-ack recovery
            // (e.g. malformed restore/pick 200) accepting stale pre-clear pick A and wiping pendingClearGuardByKey!
            if (!isClearReconcile && expectedClearedPick == null && expectedSupersededPick == null) {
                val activeClearGuard = pendingClearGuardByKey[sessionKey]
                if (activeClearGuard != null) {
                    val normExpMgr = SpatialAssistantModelsModel.normalizeManager(expectedManager)
                    val guardOwnerMatches = if (activeClearGuard.manager != null) {
                        activeClearGuard.manager == normExpMgr
                    } else {
                        (normExpMgr == null || (activeClearGuard.effectiveManager != null && normExpMgr == activeClearGuard.effectiveManager)) &&
                            activeClearGuard.effectiveManager == expectedEffectiveManager
                    }
                    if (guardOwnerMatches && (
                            (activeClearGuard.clearedPick != null && (
                                pick == activeClearGuard.clearedPick ||
                                    isIntermediatePinnedClearEcho(activeClearGuard.clearedPick, pick)
                                )) || isPickStaleAgainstClearLocked(sessionKey, pick)
                            )
                    ) {
                        return true
                    }
                }
            }
            return false
        }
        val raw = try {
            fetchTargetedSessionSnapshot(
                hubGen = hubGen,
                start = start,
                sessionKey = sessionKey,
            )
        } catch (ce: CancellationException) {
            throw ce
        } catch (_: Throwable) {
            // R30-P2-9 / R31-P2-13 / R35-P2-12 / R39-P2-10: Recheck proven committed supersession (requiring authoritative coverage for
            // sessionKey) under the lock on failure, while NEVER letting a stale full snapshot that still echoes the exact
            // cleared pre-clear pick or a retired pre-restore pick consume a pending clear retry!
            return synchronized(hubStorageLock) {
                val fullSuperseded = isSupersededByFullSnapshotLocked(sessionKey, start.fetchOrderSeq)
                val liveRowPick = state.value.sessions.firstOrNull { it.key == sessionKey }?.modelPick
                val fullSnapshotStillEchoesStale = fullSuperseded && isRowPickStaleLocked(liveRowPick)
                if (lifecycleGen != hubGen ||
                    (fullSuperseded && !fullSnapshotStillEchoesStale) ||
                    (localMutationPickSeqByKey[sessionKey] ?: 0L) != start.startMutationSeq ||
                    (lastAppliedReconcileSeqByKey[sessionKey] ?: 0L) > start.reconcileSeq
                ) {
                    SessionReconcileOutcome.Superseded
                } else {
                    SessionReconcileOutcome.Failed
                }
            }
        }
        return synchronized(hubStorageLock) {
            if (lifecycleGen != hubGen) return@synchronized SessionReconcileOutcome.Superseded
            // R24-P2-3 / R31-P2-13 / R35-P2-12 / R36-P2-11 / R39-P2-10: Never let an older single-session reconcile overwrite a
            // newer authoritative full snapshot, EXCEPT when checking a pending clear/restore and the live row covered
            // by that full snapshot STILL echoes the exact stale pre-clear, pre-restore, or retired pick!
            if (isSupersededByFullSnapshotLocked(sessionKey, start.fetchOrderSeq)) {
                val liveRowPick = state.value.sessions.firstOrNull { it.key == sessionKey }?.modelPick
                return@synchronized if (isRowPickStaleLocked(liveRowPick)) {
                    SessionReconcileOutcome.Failed
                } else {
                    SessionReconcileOutcome.Superseded
                }
            }
            // R20-P2-7: Never overwrite a newer direct local pick/restore/clear mutation with an earlier sessions() GET!
            if ((localMutationPickSeqByKey[sessionKey] ?: 0L) != start.startMutationSeq) return@synchronized SessionReconcileOutcome.Superseded
            // R23-P2-1 / R28-P2-3 / R29-P2-6: Never allow an older reconcile to overtake a newer reconcile; ONLY classify
            // as Superseded when a newer reconcile has ACTUALLY APPLIED an authoritative row (never while a competing
            // read is still unresolved or failed, so pending clear tokens can never be consumed prematurely!).
            if (reconcileSessionSeqByKey[sessionKey] != start.reconcileSeq) {
                return@synchronized if ((lastAppliedReconcileSeqByKey[sessionKey] ?: 0L) > start.reconcileSeq) {
                    SessionReconcileOutcome.Superseded
                } else {
                    SessionReconcileOutcome.Failed
                }
            }
            val replayed = replaySessionsSinceLocked(raw, start.startEventSeq) ?: return@synchronized SessionReconcileOutcome.Failed
            val authoritative = replayed.firstOrNull { it.key == sessionKey } ?: return@synchronized SessionReconcileOutcome.Failed
            val normExpected = SpatialAssistantModelsModel.normalizeManager(expectedManager)
            val normExpectedEff = SpatialAssistantModelsModel.normalizeManager(expectedEffectiveManager)
            val authMgr = SpatialAssistantModelsModel.normalizeManager(authoritative.manager)
            // R23-P2-2 / R24-P2-1 / R55-P2-4: Verify live row exists AND still belongs to expectedManager (or was
            // newly stamped with the same concrete `expectedEffectiveManager` for an ownerless clear!) BEFORE updating!
            val liveRow = state.value.sessions.firstOrNull { it.key == sessionKey } ?: return@synchronized SessionReconcileOutcome.Failed
            val liveMgr = SpatialAssistantModelsModel.normalizeManager(liveRow.manager)
            val liveMatchesSameEffectiveOwner = normExpected == null && normExpectedEff != null && liveMgr == normExpectedEff
            val authMatchesSameEffectiveOwner = normExpected == null && normExpectedEff != null && authMgr == normExpectedEff
            if (validateManager) {
                // R25-P2-2 / R55-P2-4 / R56-P2-8: Validate live and authoritative ownership INDEPENDENTLY!
                // Distinguish live row moved to a genuinely different owner (Superseded) from the same ownerless
                // session newly stamped with its own `expectedEffectiveManager`. Require verified default ownership
                // whenever EITHER the live row OR the authoritative HTTP row is unstamped (`liveMgr == null || authMgr == null`),
                // so a concrete live row can NEVER stamp/publish an unverified unstamped HTTP response!
                if (liveMgr != normExpected && !liveMatchesSameEffectiveOwner) return@synchronized SessionReconcileOutcome.Superseded
                if (authMgr != normExpected && !authMatchesSameEffectiveOwner) return@synchronized SessionReconcileOutcome.OwnerMismatch
                if (normExpected == null && (liveMgr == null || authMgr == null) && defaultManagerDiscovery != null) {
                    val invalidated = defaultManagerDiscovery.isOwnershipInvalidatedLocked(hubGen)
                    val observed = defaultManagerDiscovery.hasObservedLocked(hubGen)
                    // R34-P2-7: Distinguish temporary ownership invalidation / same-owner epoch rotation
                    // (OwnershipInvalidated -> caller retains deferred reconciliation work) from default moving
                    // to a genuinely different manager (OwnerMismatch when live row is already concrete A, else Superseded)!
                    if (invalidated || !observed) {
                        return@synchronized SessionReconcileOutcome.OwnershipInvalidated
                    }
                    val observedMgr = defaultManagerDiscovery.observedManagerLocked(hubGen)
                    val observedEpoch = defaultManagerDiscovery.ownerEstablishedSeqLocked(hubGen)
                    if (observedMgr != expectedEffectiveManager) {
                        return@synchronized if (liveMatchesSameEffectiveOwner) {
                            SessionReconcileOutcome.OwnerMismatch
                        } else {
                            SessionReconcileOutcome.Superseded
                        }
                    }
                    if (observedEpoch != expectedDefaultEpoch) {
                        return@synchronized SessionReconcileOutcome.OwnershipInvalidated
                    }
                }
            }
            // R34-P2-10 / R35-P2-13 / R39-P2-10: Hub `GET /api/v1/sessions` serves kept rows while manager fleet publication is async
            // (`server/internal/assistant/service.go:1539-1541`, `server/internal/hub/http.go:1034-1043`). If a
            // post-clear or post-restore snapshot still echoes the exact pre-clear, pre-restore, or retired before-image
            // ModelPick unchanged, reject it as stale instead of falsely confirming clear or reverting a newly restored pick!
            if (isRowPickStaleLocked(authoritative.modelPick)) {
                return@synchronized SessionReconcileOutcome.Failed
            }
            val effectiveAuthoritative = if (liveMatchesSameEffectiveOwner && authMgr == null) {
                authoritative.copy(manager = liveRow.manager)
            } else {
                authoritative
            }
            val effectiveAuthMgr = SpatialAssistantModelsModel.normalizeManager(effectiveAuthoritative.manager)
            var applied = false
            state.update { cur ->
                val target = cur.sessions.firstOrNull { s ->
                    val sMgr = SpatialAssistantModelsModel.normalizeManager(s.manager)
                    s.key == sessionKey && (!validateManager || sMgr == normExpected || (liveMatchesSameEffectiveOwner && sMgr == liveMgr))
                }
                if (target == null) {
                    cur
                } else {
                    applied = true
                    cur.copy(
                        sessionsMutationSeq = cur.sessionsMutationSeq + 1L,
                        sessions = cur.sessions.map { s ->
                            val sMgr = SpatialAssistantModelsModel.normalizeManager(s.manager)
                            if (s.key == sessionKey && (!validateManager || sMgr == normExpected || (liveMatchesSameEffectiveOwner && sMgr == liveMgr))) {
                                effectiveAuthoritative
                            } else {
                                s
                            }
                        },
                    )
                }
            }
            if (!applied) {
                return@synchronized if (validateManager && liveMgr != normExpected && !liveMatchesSameEffectiveOwner) {
                    SessionReconcileOutcome.Superseded
                } else {
                    SessionReconcileOutcome.Failed
                }
            }
            // R32-P2-11: Atomically update any locally preserved search stub when authoritative reconciliation commits
            // so a subsequent full snapshot omitting this session cannot reintroduce the stale stub!
            if (sessionKey in searchOpenedSessions) {
                searchOpenedSessions[sessionKey] = effectiveAuthoritative
            }
            val rawRow = raw.firstOrNull { it.key == sessionKey }
            val activeGuardBeforeClear = pendingClearGuardByKey[sessionKey]
            // R57-P2-7 / R58-F6: Validate raw HTTP row ownership independently — requiring uninterrupted verified
            // matching default ownership from fetch start through commit & provenance epoch for unstamped raw rows
            // while preserving explicit matching stamps across rotation!
            val rawRowMgr = rawRow?.let { SpatialAssistantModelsModel.normalizeManager(it.manager) }
            val rawOwnerVerified = rawRow != null && if (!validateManager) {
                true
            } else {
                val disc = defaultManagerDiscovery ?: this.defaultManagerDiscovery
                val obsOk = disc == null || (disc.hasObservedLocked(hubGen) && !disc.isOwnershipInvalidatedLocked(hubGen))
                val obsMgr = if (obsOk) disc?.observedManagerLocked(hubGen) else null
                val obsEp = disc?.ownerEstablishedSeqLocked(hubGen) ?: 0L
                val provMgr = normExpected ?: activeGuardBeforeClear?.manager
                val provEff = normExpectedEff ?: activeGuardBeforeClear?.effectiveManager
                val provEp = if (provMgr == null) (activeGuardBeforeClear?.defaultOwnerEpoch ?: expectedDefaultEpoch) else 0L
                rawRowMatchesClearConvergence(
                    provenanceManager = provMgr,
                    effectiveManager = provEff,
                    provenanceDefaultEpoch = provEp,
                    rawRowMgr = rawRowMgr,
                    startObservedDefaultManager = start.startObservedDefaultManager,
                    startObservedDefaultEpoch = start.startObservedDefaultEpoch,
                    startDefaultOwnershipInvalidated = start.startDefaultOwnershipInvalidated,
                    endObservedDefaultManager = obsMgr,
                    endObservedDefaultEpoch = obsEp,
                    endDefaultOwnershipInvalidated = disc != null && !obsOk,
                )
            }
            val rawRowStillStale = rawRow == null || !rawOwnerVerified || isRowPickStaleLocked(rawRow.modelPick)
            // R39-P2-10 / R40-P2-11 / R40-P2-13 / R55-P2-5 / R57-P2-7: Clear retired before-image sets & clear guards
            // ONLY once raw HTTP ITSELF has verified matching ownership and caught up past stale picks; if
            // `authoritative` only converged via WS replay over a stale or unverified raw row, keep guards alive!
            if (!rawRowStillStale) {
                retiredBeforeImagePicksByKey.remove(sessionKey)
                retiredNullBeforeImageKeys.remove(sessionKey)
                pendingClearGuardByKey.remove(sessionKey)
            }
            // R39-P2-11: Observe via observeLiveSessionModelPickLocked so genuine remote transitions advance pick seq
            // while matching our already-committed local baseline remains idempotent!
            observeLiveSessionModelPickLocked(effectiveAuthoritative)
            localCommittedPickSeqByKey[sessionKey] = (localCommittedPickSeqByKey[sessionKey] ?: 0L) + 1L
            val carriedBeforeImage = if (rawRowStillStale) {
                (expectedClearedPick ?: activeGuardBeforeClear?.clearedPick)?.let { ExpectedSupersededPick(it) }
                    ?: expectedSupersededPick
            } else {
                null
            }
            // R57-P2-5: Preserve original ownerless clear provenance `(null, expectedEffectiveManager, expectedDefaultEpoch)`
            // independently of whether the latest converged WS row was explicitly stamped, so subsequent unstamped HTTP
            // rows under the verified default AND explicitly stamped HTTP rows BOTH match the clear overlay!
            val preserveOwnerlessProvenance = normExpected == null && (isClearReconcile || activeGuardBeforeClear != null)
            val committedMgr = if (preserveOwnerlessProvenance) null else effectiveAuthMgr
            val committedEffMgr = if (preserveOwnerlessProvenance) {
                expectedEffectiveManager ?: activeGuardBeforeClear?.effectiveManager ?: effectiveAuthMgr
            } else {
                if (effectiveAuthMgr == null) expectedEffectiveManager else effectiveAuthMgr
            }
            val committedEpoch = if (preserveOwnerlessProvenance) {
                activeGuardBeforeClear?.defaultOwnerEpoch ?: expectedDefaultEpoch
            } else {
                if (effectiveAuthMgr == null) expectedDefaultEpoch else 0L
            }
            localCommittedPickByKey[sessionKey] = LocalCommittedModelPick(
                manager = committedMgr,
                effectiveManager = committedEffMgr,
                defaultOwnerEpoch = committedEpoch,
                pick = effectiveAuthoritative.modelPick,
                eventSeq = sessionsEventSeq,
                reconcileFetchOrderSeq = start.fetchOrderSeq,
                hasReconciledRowFields = true,
                reconciledFieldsOrderSeq = start.fetchOrderSeq,
                reconciledLauncher = effectiveAuthoritative.launcher,
                reconciledModel = effectiveAuthoritative.model,
                reconciledRequestedModel = effectiveAuthoritative.requestedModel,
                reconciledEffort = effectiveAuthoritative.effort,
                expectedSupersededPick = carriedBeforeImage,
                committedAtMs = if (rawRowStillStale && activeGuardBeforeClear != null) activeGuardBeforeClear.createdAtMs else nowMs(),
                isClearOrigin = isClearReconcile || activeGuardBeforeClear != null,
            )
            lastAppliedReconcileSeqByKey[sessionKey] = maxOf(lastAppliedReconcileSeqByKey[sessionKey] ?: 0L, start.reconcileSeq)
            SessionReconcileOutcome.Applied
        }
    }

    /**
     * R39-P2-14: Queries `GET /api/v1/sessions?machine_id=...&session_id=...` directly when a live hub connection
     * is active so single-conversation reconciliation remains tiny (~1 KB) even when the full fleet exceeds 16 MiB
     * (`snapshot_page_too_large` in `HubChatTransport.kt:40`). Falls back cleanly on older hubs (400/404/405/501) to
     * machine-scoped lookup and then [ChatTransport.sessions].
     */
    private suspend fun fetchTargetedSessionSnapshot(
        hubGen: Long,
        start: ReconcileStart,
        sessionKey: SessionKey,
    ): List<Session> {
        singleSessionFetchOverrideForTest?.let { override ->
            val rows = override(sessionKey)
            if (rows != null) return rows
        }
        val connection = start.connection
        val baseUrl = start.baseUrl
        val token = start.token
        if (connection != null && !baseUrl.isNullOrBlank() && !token.isNullOrBlank()) {
            try {
                return fetchSessionsQueryDirect(
                    hubGen = hubGen,
                    connection = connection,
                    baseUrl = baseUrl,
                    token = token,
                    machineId = sessionKey.machineId,
                    sessionId = sessionKey.sessionId,
                )
            } catch (ce: CancellationException) {
                throw ce
            } catch (failure: HubFailure) {
                if (failure.status !in TARGETED_LOOKUP_FALLBACK_STATUSES) throw failure
            }
            try {
                return fetchSessionsQueryDirect(
                    hubGen = hubGen,
                    connection = connection,
                    baseUrl = baseUrl,
                    token = token,
                    machineId = sessionKey.machineId,
                    sessionId = null,
                )
            } catch (ce: CancellationException) {
                throw ce
            } catch (failure: HubFailure) {
                if (failure.status !in TARGETED_LOOKUP_FALLBACK_STATUSES) throw failure
            }
        }
        val transport = start.transport ?: throw HubFailure(HubError.Unreachable, retryable = true)
        return transport.sessions()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun fetchSessionsQueryDirect(
        hubGen: Long,
        connection: OkHttpHubConnection,
        baseUrl: String,
        token: String,
        machineId: String,
        sessionId: String?,
    ): List<Session> {
        val root = baseUrl.trimEnd('/').toHttpUrlOrNull()
            ?: throw HubFailure(HubError.Protocol, retryable = false)
        val urlBuilder = root.newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("sessions")
            .addQueryParameter("machine_id", machineId)
        if (!sessionId.isNullOrBlank()) {
            urlBuilder.addQueryParameter("session_id", sessionId)
        }
        val request = Request.Builder()
            .url(urlBuilder.build())
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .get()
            .build()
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
                lifecycleGen == hubGen && activeLiveConnection === connection
            }
            if (!currentOk) throw CancellationException("Hub connection superseded")
            if (!res.isSuccessful) {
                throw HubFailure.from(res)
            }
            val body = res.body ?: throw HubFailure(HubError.Protocol, retryable = false)
            if (body.contentLength() > MAX_TARGETED_SESSION_BYTES || body.source().request(MAX_TARGETED_SESSION_BYTES + 1L)) {
                throw HubFailure(HubError.Protocol, code = "snapshot_page_too_large", retryable = false)
            }
            try {
                JsonCodec.decodeFromString<SessionsResponse>(body.string()).sessions
            } catch (e: Exception) {
                throw HubFailure(HubError.Protocol, retryable = false, cause = e)
            }
        }
    }

    private data class ReconcileStart(
        val transport: ChatTransport?,
        val connection: OkHttpHubConnection?,
        val baseUrl: String?,
        val token: String?,
        val startEventSeq: Long,
        val startMutationSeq: Long,
        val reconcileSeq: Long,
        val fetchOrderSeq: Long,
        val startObservedDefaultManager: String? = null,
        val startObservedDefaultEpoch: Long = 0L,
        val startDefaultOwnershipInvalidated: Boolean = false,
    )

    private fun observeLiveSessionModelPickLocked(session: Session) {
        val key = session.key
        val had = lastObservedSessionModelPickByKey.containsKey(key)
        val prev = lastObservedSessionModelPickByKey[key]
        if (!had || prev != session.modelPick) {
            lastObservedSessionModelPickByKey[key] = session.modelPick
            if (had) {
                sessionModelPickEventSeqByKey[key] = (sessionModelPickEventSeqByKey[key] ?: 0L) + 1L
            }
        }
    }

    /** Monotonic counter bumped on every live `InteractionEvent` / `InteractionResolvedEvent` / `InteractionReansweredEvent` under [hubStorageLock]. */
    var interactionsEventSeq: Long = 0L

    sealed interface SessionWsMutation {
        data class MachineSnapshot(val machineId: String, val sessions: List<Session>) : SessionWsMutation
        data class RowUpsert(val session: Session) : SessionWsMutation
    }

    data class InteractionWsMutation(
        val id: String,
        val replacement: Interaction?,
    )

    private val recentSessionMutations = ArrayDeque<Pair<Long, SessionWsMutation>>()
    private val recentInteractionMutations = ArrayDeque<Pair<Long, InteractionWsMutation>>()

    /** Synthetic Demo sessions created locally by Demo Fork/Restore (never known to `DemoHub`). */
    val demoSyntheticItems = LinkedHashMap<SessionKey, MutableList<Item>>()

    /** Enriched or mutated Demo session overlays that survive `DemoHub` reconnect snapshots. */
    val demoSessionOverrides = LinkedHashMap<SessionKey, Session>()

    /**
     * Monotonic per-session generation bumped under [hubStorageLock] whenever a session is created or
     * converted into a read-only Swarm worker stub, fencing queued writes even across later row restoration.
     */
    val readOnlyStubGenerationBySession = HashMap<SessionKey, Long>()

    fun readOnlyStubGenerationLocked(sessionKey: SessionKey): Long =
        readOnlyStubGenerationBySession[sessionKey] ?: 0L

    fun bumpReadOnlyStubGenerationLocked(sessionKey: SessionKey): Long {
        val next = (readOnlyStubGenerationBySession[sessionKey] ?: 0L) + 1L
        readOnlyStubGenerationBySession[sessionKey] = next
        return next
    }

    /**
     * R47-P2-12 / R56-P2-6 / R57-P2-4 / R57-P2-6: When a live WebSocket row arrives with verified matching ownership
     * and a non-stale authoritative `modelPick` while a preliminary clear guard is active, advance BOTH the guard's
     * `fallbackDisplayPick`/`eventSeq` AND any matching clear-guarded committed overlay in `localCommittedPickByKey`
     * (including entries protected solely by retired before-images such as lawful launcher-only resets!), preserving
     * original TTL and rejecting unverified/mismatched unstamped WS rows!
     */
    private fun advanceClearGuardFromWsRowLocked(
        session: Session,
        observedDefaultManager: String?,
        observedDefaultEpoch: Long,
        defaultOwnershipInvalidated: Boolean,
    ) {
        val clearGuard = pendingClearGuardByKey[session.key] ?: return
        val rowMgr = SpatialAssistantModelsModel.normalizeManager(session.manager)
        val ownerMatches = rowMatchesClearProvenance(
            provenanceManager = clearGuard.manager,
            effectiveManager = clearGuard.effectiveManager,
            provenanceDefaultEpoch = clearGuard.defaultOwnerEpoch,
            rowMgr = rowMgr,
            observedDefaultManager = observedDefaultManager,
            observedDefaultEpoch = observedDefaultEpoch,
            defaultOwnershipInvalidated = defaultOwnershipInvalidated,
            requireEpochMatchForUnstamped = false,
        )
        if (!ownerMatches) return
        val isStaleEcho = (clearGuard.clearedPick != null && (
            session.modelPick == clearGuard.clearedPick ||
                isIntermediatePinnedClearEcho(clearGuard.clearedPick, session.modelPick)
            )) || isPickStaleAgainstClearLocked(session.key, session.modelPick)
        if (!isStaleEcho) {
            pendingClearGuardByKey[session.key] = clearGuard.copy(
                fallbackDisplayPick = session.modelPick,
                eventSeq = sessionsEventSeq,
            )
            // R56-P2-6 / R57-P2-4 / R57-P2-6: Advance any matching committed clear overlay protected by this active
            // clear guard (including entries with `expectedSupersededPick == null` protected solely by
            // `retiredBeforeImagePicksByKey`!), preserving `committedAtMs` TTL!
            localCommittedPickByKey[session.key]?.let { committed ->
                val committedOwnerMatches = rowMatchesClearProvenance(
                    provenanceManager = committed.manager,
                    effectiveManager = committed.effectiveManager,
                    provenanceDefaultEpoch = committed.defaultOwnerEpoch,
                    rowMgr = rowMgr,
                    observedDefaultManager = observedDefaultManager,
                    observedDefaultEpoch = observedDefaultEpoch,
                    defaultOwnershipInvalidated = defaultOwnershipInvalidated,
                    requireEpochMatchForUnstamped = false,
                )
                val protectedByClearGuard = committed.expectedSupersededPick != null ||
                    retiredBeforeImagePicksByKey[session.key]?.isNotEmpty() == true ||
                    committed.reconcileFetchOrderSeq != null
                if (committedOwnerMatches && protectedByClearGuard) {
                    localCommittedPickByKey[session.key] = committed.copy(
                        pick = session.modelPick,
                        eventSeq = sessionsEventSeq,
                        hasReconciledRowFields = true,
                        reconciledLauncher = session.launcher,
                        reconciledModel = session.model,
                        reconciledRequestedModel = session.requestedModel,
                        reconciledEffort = session.effort,
                    )
                }
            }
        }
    }

    internal class PreparedSessionProvenance(
        val session: Session,
        val explicitManager: String?,
        val verifiedUnstampedOwner: String?,
        val ownershipInvalidated: Boolean,
    )

    internal class PreparedSessionsProvenanceBatch(
        val machineId: String,
        val effectiveSessions: List<Session>,
        val rows: List<PreparedSessionProvenance>,
        val observedDefaultManager: String?,
        val observedDefaultEpoch: Long,
        val invalidated: Boolean,
    )

    internal fun snapshotDefaultOwnershipForSessionsEventLocked(
        observedDefaultManager: String? = null,
        observedDefaultEpoch: Long = 0L,
        defaultOwnershipInvalidated: Boolean? = null,
    ): Triple<String?, Long, Boolean> = resolveWsDefaultOwnershipLocked(
        observedDefaultManager = observedDefaultManager,
        observedDefaultEpoch = observedDefaultEpoch,
        defaultOwnershipInvalidated = defaultOwnershipInvalidated,
    )

    internal fun prepareSessionsProvenanceOffLock(
        machineId: String,
        effectiveSessions: List<Session>,
        obsMgr: String?,
        obsEpoch: Long,
        invalidated: Boolean,
        explicitInvalidated: Boolean,
    ): PreparedSessionsProvenanceBatch {
        val rows = ArrayList<PreparedSessionProvenance>(effectiveSessions.size)
        for (s in effectiveSessions) {
            val explicitMgr = SpatialAssistantModelsModel.normalizeManager(s.manager)
            val verifiedOwner = if (explicitMgr == null && !explicitInvalidated && !invalidated) obsMgr else null
            val rowInvalidated = explicitMgr == null && (explicitInvalidated || invalidated)
            rows.add(
                PreparedSessionProvenance(
                    session = s,
                    explicitManager = explicitMgr,
                    verifiedUnstampedOwner = verifiedOwner,
                    ownershipInvalidated = rowInvalidated,
                ),
            )
        }
        return PreparedSessionsProvenanceBatch(
            machineId = machineId,
            effectiveSessions = effectiveSessions,
            rows = rows,
            observedDefaultManager = obsMgr,
            observedDefaultEpoch = obsEpoch,
            invalidated = invalidated,
        )
    }

    internal fun commitPreparedSessionsProvenanceLocked(batch: PreparedSessionsProvenanceBatch) {
        val seq = ++sessionsEventSeq
        for (entry in batch.rows) {
            val s = entry.session
            lastWsRowEventSeqByKey[s.key] = seq
            if (entry.explicitManager != null) {
                lastExplicitWsRowEventSeqByOwner[s.key to entry.explicitManager] = seq
            } else if (!entry.ownershipInvalidated) {
                lastUnstampedWsRowEventSeqByOwner[s.key to entry.verifiedUnstampedOwner] = seq
            }
            lastWsRowProvenanceByKey[s.key] = LastWsRowProvenance(
                eventSeq = seq,
                explicitManager = entry.explicitManager,
                verifiedUnstampedOwner = entry.verifiedUnstampedOwner,
                ownershipInvalidated = entry.ownershipInvalidated,
            )
            observeLiveSessionModelPickLocked(s)
            advanceClearGuardFromWsRowLocked(s, batch.observedDefaultManager, batch.observedDefaultEpoch, batch.invalidated)
        }
        recentSessionMutations.addLast(seq to SessionWsMutation.MachineSnapshot(batch.machineId, batch.effectiveSessions))
        while (recentSessionMutations.size > MAX_WAL_MUTATIONS) recentSessionMutations.removeFirst()
    }

    fun recordSessionsEventLocked(
        machineId: String,
        sessions: List<Session>,
        observedDefaultManager: String? = null,
        observedDefaultEpoch: Long = 0L,
        defaultOwnershipInvalidated: Boolean? = null,
    ) {
        val (obsMgr, obsEpoch, invalidated) = resolveWsDefaultOwnershipLocked(
            observedDefaultManager = observedDefaultManager,
            observedDefaultEpoch = observedDefaultEpoch,
            defaultOwnershipInvalidated = defaultOwnershipInvalidated,
        )
        val explicitInvalidated = defaultOwnershipInvalidated == true || (defaultManagerDiscovery != null && invalidated)
        val batch = prepareSessionsProvenanceOffLock(
            machineId = machineId,
            effectiveSessions = sessions,
            obsMgr = obsMgr,
            obsEpoch = obsEpoch,
            invalidated = invalidated,
            explicitInvalidated = explicitInvalidated,
        )
        commitPreparedSessionsProvenanceLocked(batch)
    }

    fun recordSessionRowEventLocked(
        session: Session,
        observedDefaultManager: String? = null,
        observedDefaultEpoch: Long = 0L,
        defaultOwnershipInvalidated: Boolean? = null,
    ) {
        val (obsMgr, obsEpoch, invalidated) = resolveWsDefaultOwnershipLocked(
            observedDefaultManager = observedDefaultManager,
            observedDefaultEpoch = observedDefaultEpoch,
            defaultOwnershipInvalidated = defaultOwnershipInvalidated,
        )
        val explicitInvalidated = defaultOwnershipInvalidated == true || (defaultManagerDiscovery != null && invalidated)
        sessionsEventSeq += 1L
        lastWsRowEventSeqByKey[session.key] = sessionsEventSeq
        val explicitMgr = SpatialAssistantModelsModel.normalizeManager(session.manager)
        if (explicitMgr != null) {
            lastExplicitWsRowEventSeqByOwner[session.key to explicitMgr] = sessionsEventSeq
        } else if (!explicitInvalidated) {
            val verifiedOwner = if (!invalidated) obsMgr else null
            lastUnstampedWsRowEventSeqByOwner[session.key to verifiedOwner] = sessionsEventSeq
        }
        lastWsRowProvenanceByKey[session.key] = LastWsRowProvenance(
            eventSeq = sessionsEventSeq,
            explicitManager = explicitMgr,
            verifiedUnstampedOwner = if (explicitMgr == null && !explicitInvalidated && !invalidated) obsMgr else null,
            ownershipInvalidated = explicitMgr == null && (explicitInvalidated || invalidated),
        )
        observeLiveSessionModelPickLocked(session)
        advanceClearGuardFromWsRowLocked(session, obsMgr, obsEpoch, invalidated)
        recentSessionMutations.addLast(sessionsEventSeq to SessionWsMutation.RowUpsert(session))
        while (recentSessionMutations.size > MAX_WAL_MUTATIONS) recentSessionMutations.removeFirst()
    }

    fun recordInteractionMutationLocked(interactionId: String, replacement: Interaction?) {
        interactionsEventSeq += 1L
        recentInteractionMutations.addLast(interactionsEventSeq to InteractionWsMutation(interactionId, replacement))
        while (recentInteractionMutations.size > MAX_WAL_MUTATIONS) recentInteractionMutations.removeFirst()
    }

    fun recordInteractionReansweredLocked() {
        interactionsEventSeq += 1L
    }

    /**
     * Replays any WebSocket session events received after [startEventSeq] onto the HTTP [snapshot],
     * preserving newer live updates without discarding other machines' sessions.
     * Returns null only when the bounded WAL overflowed (caller schedules a replacement refresh).
     * Caller MUST hold [hubStorageLock].
     */
    fun replaySessionsSinceLocked(snapshot: List<Session>, startEventSeq: Long): List<Session>? {
        if (sessionsEventSeq == startEventSeq) return snapshot
        val firstKeptSeq = recentSessionMutations.firstOrNull()?.first
        if (firstKeptSeq == null || firstKeptSeq > startEventSeq + 1L) return null
        var merged = snapshot
        for ((seq, mutation) in recentSessionMutations) {
            if (seq <= startEventSeq) continue
            merged = when (mutation) {
                is SessionWsMutation.MachineSnapshot ->
                    merged.filterNot { it.machineId == mutation.machineId } + mutation.sessions
                is SessionWsMutation.RowUpsert ->
                    SpatialServerEventProjection.upsertSessionRow(merged, mutation.session)
            }
        }
        return merged
    }

    /**
     * Replays any WebSocket interaction mutations received after [startInteractionsSeq] onto [snapshot],
     * preserving newer live approvals/resolutions without dropping unrelated pending approvals.
     * Returns null only when the bounded WAL overflowed (caller schedules a replacement refresh).
     * Caller MUST hold [hubStorageLock].
     */
    fun replayInteractionsSinceLocked(snapshot: List<Interaction>, startInteractionsSeq: Long): List<Interaction>? {
        if (interactionsEventSeq == startInteractionsSeq) return snapshot
        val after = recentInteractionMutations.filter { it.first > startInteractionsSeq }
        if (after.isEmpty()) return snapshot
        val oldestKept = recentInteractionMutations.firstOrNull()?.first ?: return null
        if (recentInteractionMutations.size >= MAX_WAL_MUTATIONS && oldestKept > startInteractionsSeq + 1L) return null
        var merged = snapshot
        for ((_, mutation) in after) {
            val remaining = merged.filterNot { it.id == mutation.id }
            merged = if (mutation.replacement == null) remaining else remaining + mutation.replacement
        }
        return merged
    }

    /**
     * Archived or otherwise unlisted assistant sessions opened via Hub chat search. Preserved across
     * subsequent `SessionsEvent` and full snapshot reconciliations until replaced by an authoritative row
     * or hub teardown (Wave 9 review hardening).
     */
    val searchOpenedSessions = LinkedHashMap<SessionKey, Session>()

    fun isCurrentHubGen(hubGen: Long): Boolean = synchronized(hubStorageLock) {
        lifecycleGen == hubGen
    }

    fun isCurrentLiveConnection(hubGen: Long, connection: OkHttpHubConnection): Boolean = synchronized(hubStorageLock) {
        lifecycleGen == hubGen &&
            activeLiveConnection === connection &&
            !terminalHttpIncompatible &&
            connection.state.value != persona.core.contracts.api.ConnectionState.Revoked
    }

    fun currentWorkspaceHubIdLocked(): String? =
        activeHubId ?: if (activeDemoHub != null) SpatialAppController.DEMO_WORKSPACE_HUB_ID else null

    fun createHubCoroutineScopeLocked(parentScope: CoroutineScope): CoroutineScope {
        hubJob?.cancel()
        val childJob = SupervisorJob(parentScope.coroutineContext[Job])
        val childScope = CoroutineScope(parentScope.coroutineContext + childJob)
        hubJob = childJob
        hubCoroutineScope = childScope
        return childScope
    }

    fun resolveHubWebAccessLocked(): HubWebAccess? {
        val token = activeToken?.takeIf(String::isNotBlank) ?: return null
        val liveUrl = activeLiveConnection?.route?.value?.endpoint?.url ?: activeHubUrl ?: return null
        return SpatialHubEndpoints.resolveHubWebAccess(
            liveUrl = liveUrl,
            allAllowedUrls = (listOfNotNull(activeHubUrl) + activeCandidates).distinct(),
            token = token,
            fingerprint = activeFingerprint,
            systemOrigins = activeSystemOrigins,
        )
    }

    fun currentHubDictationConfig(shouldUseHubLocked: () -> Boolean): HubDictationConfig? = synchronized(hubStorageLock) {
        if (!shouldUseHubLocked()) return@synchronized null
        val connection = activeLiveConnection ?: return@synchronized null
        val token = activeToken?.takeIf(String::isNotBlank) ?: return@synchronized null
        val url = (connection.route.value?.endpoint?.url ?: activeHubUrl)?.takeIf(String::isNotBlank)
            ?: return@synchronized null
        HubDictationConfig(
            hubBaseUrl = url,
            bearerToken = token,
            httpClient = connection.http.client,
        )
    }

    /**
     * Preserves search-opened archived/unlisted sessions across a full authoritative Hub snapshot while
     * dropping stubs once the Hub delivers an authoritative row for the same [SessionKey].
     * Caller MUST hold [hubStorageLock].
     */
    fun mergePreservedSearchSessionsLocked(authoritativeIncoming: List<Session>): List<Session> {
        if (searchOpenedSessions.isEmpty()) return authoritativeIncoming
        val incomingKeys = authoritativeIncoming.mapTo(HashSet(authoritativeIncoming.size)) { it.key }
        incomingKeys.forEach { searchOpenedSessions.remove(it) }
        if (searchOpenedSessions.isEmpty()) return authoritativeIncoming
        return authoritativeIncoming + searchOpenedSessions.values
    }

    /**
     * Applies a per-machine `SessionsEvent` while promoting only rows actually delivered in [incoming]
     * as authoritative (never treating preserved stubs from other machines as authoritative).
     * Caller MUST hold [hubStorageLock].
     */
    fun mergeMachineSessionsEventLocked(
        current: List<Session>,
        machineId: String,
        incoming: List<Session>,
    ): List<Session> {
        if (searchOpenedSessions.isNotEmpty()) {
            incoming.forEach { searchOpenedSessions.remove(it.key) }
        }
        val others = current.filterNot { it.machineId == machineId }
        val combined = others + incoming
        if (searchOpenedSessions.isEmpty()) return combined
        val presentKeys = combined.mapTo(HashSet(combined.size)) { it.key }
        val missingStubs = searchOpenedSessions.values.filter { it.key !in presentKeys }
        return if (missingStubs.isEmpty()) combined else combined + missingStubs
    }

    /** Cancels and clears the active hub coroutine scope early in teardown. Caller MUST hold [hubStorageLock]. */
    fun cancelHubScopeLocked() {
        hubJob?.cancel()
        hubJob = null
        hubCoroutineScope = null
    }

    /** Clears active connection handles during teardown. Caller MUST hold [hubStorageLock]. */
    fun clearHandlesForTeardownLocked(preserveFocusEpochs: Boolean = false): Pair<DemoHub?, OkHttpHubConnection?> {
        cancelHubScopeLocked()
        val previousDemo = activeDemoHub
        activeDemoHub = null
        val previousLive = activeLiveConnection
        activeLiveConnection = null
        verifiedSingleOwnerConnection = null
        terminalHttpIncompatible = false
        activeWebViewAuth = null
        activeUrlSigner = null
        activeChatTransport = null
        activeMessageTransport = null
        activeComposerService = null
        activeImageLimits = { ImageLimitsTable.Standard }
        activeTerminalTransport = null
        activeInboxTransport = null
        activeInboxActionsTransport = null
        activeTasksApi = null
        activeReviewApi = null
        activeExtensionManagement = null
        activeHubScope = null
        activeHubId = null
        activeHubUrl = null
        activeCandidates = emptyList()
        activeToken = null
        activeDeviceId = null
        activeFingerprint = null
        activeSystemOrigins = emptySet()
        if (preserveFocusEpochs) {
            attachedRemoteScreens.forEach { att ->
                if (att.focusEpoch >= remoteScreenFocusEpoch) {
                    relocalizedMountedRemoteScreens.add(
                        RelocalizedRemoteScreenAttachment(
                            id = att.id,
                            hubGen = att.hubGen,
                            machineId = att.machineId,
                            launchLayoutVersion = att.launchLayoutVersion,
                            launchToken = att.launchToken,
                        ),
                    )
                }
            }
            // Preserve independent pending direct launches across in-place Demo language refreshes while dropping preset claims.
            val pendingIter = pendingRemoteScreenLaunches.entries.iterator()
            while (pendingIter.hasNext()) {
                val entry = pendingIter.next()
                entry.value.removeAll { it.fromPreset }
                if (entry.value.isEmpty()) pendingIter.remove()
            }
            // Transfer a valid pending Overview recall/open across in-place Demo language refreshes.
            pendingOverviewLaunch = pendingOverviewLaunch?.takeIf {
                !overviewExcludedByFocus && it.focusEpoch >= overviewFocusEpoch
            }?.copy(hubGen = lifecycleGen)
        } else {
            relocalizedMountedRemoteScreens.clear()
            pendingRemoteScreenLaunches.clear()
            activeRemoteScreenLaunchToken = null
            pendingOverviewLaunch = null
        }
        attachedRemoteScreens.clear()
        attachedMachinesWorkbenches.clear()
        machinesPeriodicRefreshJob?.cancel()
        machinesPeriodicRefreshJob = null
        if (!preserveFocusEpochs) {
            overviewExcludedByFocus = false
            remoteScreenFocusEpoch += 1L
            remoteScreenRouteEpoch += 1L
        }
        sessionsEventSeq = 0L
        sessionsFetchOrderSeq = 0L
        lastCommittedFullSnapshotStartSeq = 0L
        lastCommittedFullSnapshotSeqByKey.clear()
        lastObservedSessionModelPickByKey.clear()
        sessionModelPickEventSeqByKey.clear()
        localCommittedPickSeqByKey.clear()
        localMutationPickSeqByKey.clear()
        reconcileSessionSeqByKey.clear()
        lastAppliedReconcileSeqByKey.clear()
        localCommittedPickByKey.clear()
        retiredBeforeImagePicksByKey.clear()
        retiredNullBeforeImageKeys.clear()
        pendingClearGuardByKey.clear()
        deferredInvalidatedClearGuardByKey.clear()
        deferredInvalidatedClearGuardEpoch = 0L
        lastWsRowEventSeqByKey.clear()
        lastExplicitWsRowEventSeqByOwner.clear()
        lastUnstampedWsRowEventSeqByOwner.clear()
        lastWsRowProvenanceByKey.clear()
        interactionsEventSeq = 0L
        recentSessionMutations.clear()
        recentInteractionMutations.clear()
        demoSyntheticItems.clear()
        demoSessionOverrides.clear()
        searchOpenedSessions.clear()
        readOnlyStubGenerationBySession.clear()
        return previousDemo to previousLive
    }

    companion object {
        private const val MAX_WAL_MUTATIONS = 64
        private const val MAX_TARGETED_SESSION_BYTES = 16L shl 20
        private val TARGETED_LOOKUP_FALLBACK_STATUSES = setOf(400, 404, 405, 501)
        internal const val BEFORE_IMAGE_GUARD_TTL_MS = 8_000L

        /**
         * R41-P2-12 / R42-P2-21: Go resets the logical pick (`model_pick.go:597-612, 1506-1516`) — potentially
         * switching to a different configured default launcher B on the same engine! — BEFORE removing its pin
         * (`model_pick_pins.go:165-179, 219-230`), publishing an intermediate launcher-only `(B, null, null, pinned=true)`
         * snapshot. Treat ANY launcher-only pinned row as an intermediate clear echo when clearing a pinned pick!
         */
        internal fun isIntermediatePinnedClearEcho(
            clearedPick: persona.core.contracts.ModelPick?,
            candidate: persona.core.contracts.ModelPick?,
        ): Boolean {
            if (clearedPick == null || !clearedPick.pinned || candidate == null) return false
            return candidate.pinned &&
                candidate.model.isNullOrBlank() &&
                candidate.effort.isNullOrBlank()
        }

        /**
         * R42-P2-23 / R43-P2-17: Go's `DELETE /model` reset contract (`server/internal/assistant/logical_pick.go:36-53`)
         * removes the pick completely (`null`) on root conversations (`allowLauncherOnly=false`), while non-root
         * logical conversations (`allowLauncherOnly=true`, `active.Ordinal > 1`) lawfully retain an unpinned
         * launcher-only pick (`model == null && effort == null && !pinned`). An explicit replacement pick (including
         * an explicit launcher-only selection on a root conversation) retires pending clear WITHOUT confirming Follow Default!
         */
        internal fun isClearedModelPick(
            candidate: persona.core.contracts.ModelPick?,
            allowLauncherOnly: Boolean = false,
        ): Boolean = candidate == null || (
            allowLauncherOnly &&
                !candidate.pinned &&
                candidate.model.isNullOrBlank() &&
                candidate.effort.isNullOrBlank()
            )
    }
}
