package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.Machine
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HerdrState
import persona.core.contracts.api.LauncherQuotaAnswer
import persona.core.contracts.api.MachineRemoveResult
import persona.core.demo.DemoHub
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HttpMachineManagement
import persona.core.hub.OkHttpHubConnection

/**
 * Thin wire seam over [HttpMachineManagement] (covering all Wave 45 machine management routes plus
 * hub-wide `gatewayQuotas`) so live mode uses canonical `android/core/hub` HTTP transport while
 * JVM unit tests can inject deterministic fakes without reflection.
 */
internal interface SpatialMachineManagementWire {
    suspend fun reconnect(machineId: String)
    suspend fun deploy(machineId: String)
    suspend fun rename(machineId: String, name: String): String
    suspend fun remove(machineId: String): MachineRemoveResult
    suspend fun herdr(machineId: String): HerdrState
    suspend fun startHerdr(machineId: String): HerdrState
    suspend fun launchers(machineId: String): List<AgentLauncher>
    suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean = false): LauncherQuotaAnswer
    suspend fun gatewayQuotas(): List<LauncherQuotaAnswer>
}

private class HttpMachineManagementWireAdapter(
    private val http: HttpMachineManagement,
) : SpatialMachineManagementWire {
    override suspend fun reconnect(machineId: String) = http.reconnect(machineId)
    override suspend fun deploy(machineId: String) = http.deploy(machineId)
    override suspend fun rename(machineId: String, name: String): String = http.rename(machineId, name)
    override suspend fun remove(machineId: String): MachineRemoveResult = http.remove(machineId)
    override suspend fun herdr(machineId: String): HerdrState = http.herdr(machineId)
    override suspend fun startHerdr(machineId: String): HerdrState = http.startHerdr(machineId)
    override suspend fun launchers(machineId: String): List<AgentLauncher> = http.launchers(machineId)
    override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean): LauncherQuotaAnswer =
        http.launcherQuota(machineId, name, refresh)
    override suspend fun gatewayQuotas(): List<LauncherQuotaAnswer> = http.gatewayQuotas()
}

/**
 * Coordinates Wave 45 Native Machine Management inside the relaxed SpacePro Machines workbench:
 * - `reconnect`, `deploy`, feature-gated `rename` (`machine_rename`), 2-step feature-gated `remove`
 *   (`machine_remove`, respecting `restartRequired` and deferring live eviction to authoritative
 *   roster confirmation so federated `member_restart` removals never prematurely wipe a still-listed
 *   computer),
 * - `herdr` / `startHerdr`,
 * - `launchers`, per-launcher `launcherQuota`, and hub-wide `gatewayQuotas`,
 * with atomic lazy job registration under `hubStorageLock`, monotonic global request IDs with
 * bounded bookkeeping, direct live connection authority/capability checks at admission/dispatch/completion,
 * revocation isolation, bidirectional roster authority fencing, complete orphan pruning (including
 * `selectedMachineFilterId`), and localized Demo mode parity.
 */
internal class SpatialMachineManagementCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val liveConnectionStateLocked: () -> ConnectionState? = { activeLiveConnectionLocked()?.state?.value },
    private val liveServerFeaturesLocked: () -> Set<String>? = { activeLiveConnectionLocked()?.serverFeatures?.value },
    private val liveSocketGenerationLocked: () -> Long? = { activeLiveConnectionLocked()?.currentHello?.value?.generation },
    private val currentMachinesRosterAuthoritySeqLocked: () -> Long = { 0L },
    private val advanceMachinesRosterAuthoritySeqLocked: () -> Unit = {},
    private val onReconcileMachinesLocked: (SpatialUiState, List<Machine>) -> SpatialUiState = { current, machines ->
        current.copy(machines = machines)
    },
    private val onMachinesChanged: (Long) -> Unit = {},
    private val demoStringsProvider: () -> SpatialMachineDemoStrings = { SpatialMachineDemoStrings() },
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    @Volatile
    internal var wireOverride: SpatialMachineManagementWire? = null

    @Volatile
    internal var liveSocketGenerationOverrideForTest: (() -> Long?)? = null

    private fun currentLiveSocketGenerationLocked(): Long? =
        liveSocketGenerationOverrideForTest?.invoke() ?: liveSocketGenerationLocked()

    private var cachedLiveConnection: OkHttpHubConnection? = null
    private var cachedLiveWire: SpatialMachineManagementWire? = null

    // Strictly monotonic global request/confirmation/feedback IDs — never reset, so removed/completed entries
    // can be deleted cleanly from maps with zero risk of ID reuse and O(active) bounded memory.
    private var nextRequestId: Long = 0L
    private var renameDraftSeq: Long = 0L
    private var removeConfirmSeq: Long = 0L
    private var feedbackSeq: Long = 0L

    private fun newFeedbackLocked(
        noticeKind: SpatialMachineNoticeKind? = null,
        errorKind: SpatialMachineErrorKind? = null,
        detail: String? = null,
        owner: SpatialMachineFeedbackOwner = SpatialMachineFeedbackOwner.None,
    ): SpatialMachineFeedback = SpatialMachineFeedback(
        noticeKind = noticeKind,
        errorKind = errorKind,
        detail = detail,
        owner = owner,
        token = ++feedbackSeq,
    )

    private var activeGatewayQuotasReqId: Long? = null
    private var gatewayQuotasJob: Job? = null
    private var activeGatewayQuotasOwners: Map<String, String?> = emptyMap()
    private var cachedGatewayQuotasOwners: Map<String, String?> = emptyMap()
    private var gatewayQuotasHadFilteredMachines: Boolean = false

    private val activeHerdrReqByMachine = HashMap<String, Long>()
    private val herdrJobByMachine = HashMap<String, Job>()
    private val activeHerdrStartReqByMachine = HashMap<String, Long>()
    private val herdrStartJobByMachine = HashMap<String, Job>()

    private val activeLaunchersReqByMachine = HashMap<String, Long>()
    private val launchersJobByMachine = HashMap<String, Job>()

    private val activeQuotaReqByKey = HashMap<Pair<String, String>, Long>()
    private val quotaJobByKey = HashMap<Pair<String, String>, Job>()
    private val activeQuotaOwnersByKey = HashMap<Pair<String, String>, MutableMap<String, String?>>()

    private val activeReconnectReqByMachine = HashMap<String, Long>()
    private val reconnectJobByMachine = HashMap<String, Job>()
    private val dispatchedReconnectMachines = HashSet<String>()
    private val activeDeployReqByMachine = HashMap<String, Long>()
    private val deployJobByMachine = HashMap<String, Job>()
    private val dispatchedDeployMachines = HashSet<String>()

    private var activeRenameReqId: Long? = null
    private var renameJob: Job? = null
    private var activeRemoveReqId: Long? = null
    private var removeJob: Job? = null
    private var dispatchedRemoveTarget: Pair<String, String?>? = null
    private val pendingRemovalNoticeTargets = LinkedHashMap<String, String?>()

    // Live socket-generation fencing for destructive removals (P1-1):
    // destructive consent is bound to an authenticated Online socket generation and requires fresh
    // post-reconnect roster authority on that exact socket generation before admission or dispatch.
    private var readySocketGen: Long? = null
    private var freshRosterSocketGen: Long? = null
    private var eventStreamHelloSocketGen: Long? = null

    // Stateful Demo overlays (reset cleanly in clearLocked()).
    private val demoHerdrByMachine = HashMap<String, HerdrState>()
    private val demoRestartRequiredMachines = HashSet<String>()

    private val trackedJobsLock = Any()
    private val trackedJobsForTest = LinkedHashSet<Job>()

    internal fun trackedBookkeepingSizeForTest(): Int = synchronized(hubStorageLock) {
        activeHerdrReqByMachine.size +
            herdrJobByMachine.size +
            activeHerdrStartReqByMachine.size +
            herdrStartJobByMachine.size +
            activeLaunchersReqByMachine.size +
            launchersJobByMachine.size +
            activeQuotaReqByKey.size +
            quotaJobByKey.size +
            activeQuotaOwnersByKey.size +
            activeReconnectReqByMachine.size +
            reconnectJobByMachine.size +
            dispatchedReconnectMachines.size +
            activeDeployReqByMachine.size +
            deployJobByMachine.size +
            dispatchedDeployMachines.size +
            pendingRemovalNoticeTargets.size +
            (if (dispatchedRemoveTarget != null) 1 else 0) +
            (if (activeGatewayQuotasReqId != null) 1 else 0) +
            (if (gatewayQuotasJob != null) 1 else 0) +
            activeGatewayQuotasOwners.size +
            (if (activeRenameReqId != null) 1 else 0) +
            (if (renameJob != null) 1 else 0) +
            (if (activeRemoveReqId != null) 1 else 0) +
            (if (removeJob != null) 1 else 0)
    }

    internal fun activeTrackedJobsSnapshotForTest(): List<Job> =
        synchronized(trackedJobsLock) { trackedJobsForTest.toList() }

    /**
     * Creates a `CoroutineStart.LAZY` job tracked for tests without starting it yet, so callers
     * can register the job atomically under [hubStorageLock] before calling `job.start()` outside
     * the lock (eliminating any cancel/invalidation window before job registration).
     */
    private fun CoroutineScope.createLazyTrackedJob(
        block: suspend CoroutineScope.() -> Unit,
    ): Job = synchronized(trackedJobsLock) {
        val created = launch(ioDispatcher, start = CoroutineStart.LAZY, block = block)
        trackedJobsForTest.add(created)
        created.invokeOnCompletion {
            synchronized(trackedJobsLock) { trackedJobsForTest.remove(created) }
        }
        created
    }

    internal suspend fun awaitActiveJobsForTest() {
        while (true) {
            val snapshot = synchronized(trackedJobsLock) { trackedJobsForTest.toList() }
            if (snapshot.isEmpty()) break
            snapshot.forEach { it.join() }
        }
    }

    private fun isDemoLocked(): Boolean =
        activeDemoHubLocked() != null || state.value.workspaceMode == WorkspaceMode.Demo

    private fun isRevokedOrUnpairedLiveLocked(): Boolean {
        if (isDemoLocked()) return false
        val mode = state.value.workspaceMode
        return mode == WorkspaceMode.Unpaired ||
            (mode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Revoked ||
            liveConnectionStateLocked() == ConnectionState.Revoked
    }

    private fun currentHubFeaturesLocked(): Set<String> =
        if (isDemoLocked()) state.value.hubFeatures else (liveServerFeaturesLocked() ?: state.value.hubFeatures)

    private fun isLiveAuthorityValidLocked(
        hubGen: Long,
        conn: OkHttpHubConnection?,
    ): Boolean = currentGenLocked() == hubGen &&
        activeLiveConnectionLocked() === conn &&
        !isRevokedOrUnpairedLiveLocked()

    private fun isLiveOnlineLocked(overrideConnState: ConnectionState? = null): Boolean {
        if (isDemoLocked()) return true
        val mode = state.value.workspaceMode as? WorkspaceMode.Live ?: return false
        val effectiveUiState = overrideConnState ?: mode.connectionState
        if (effectiveUiState != ConnectionState.Online) return false
        val liveState = overrideConnState ?: liveConnectionStateLocked()
        return liveState == null || liveState == ConnectionState.Online
    }

    private fun isLiveDestructiveAuthorityValidLocked(
        hubGen: Long,
        conn: OkHttpHubConnection?,
        expectedSocketGen: Long?,
        overrideConnState: ConnectionState? = null,
    ): Boolean {
        if (!isLiveAuthorityValidLocked(hubGen, conn)) return false
        if (!isLiveOnlineLocked(overrideConnState)) return false
        val liveSockGen = currentLiveSocketGenerationLocked() ?: return false
        if (readySocketGen != liveSockGen || freshRosterSocketGen != liveSockGen) return false
        if (expectedSocketGen != null && expectedSocketGen != liveSockGen) return false
        return true
    }

    private fun invalidateRemovalConsentLocked(): Boolean {
        val mm = state.value.machineManagement
        val hadActiveRemoval = mm.removePrompt != null ||
            removeJob != null ||
            activeRemoveReqId != null ||
            dispatchedRemoveTarget != null ||
            mm.byMachine.values.any { it.removing }
        removeJob?.cancel(); removeJob = null
        activeRemoveReqId = null
        dispatchedRemoveTarget = null
        if (hadActiveRemoval) {
            removeConfirmSeq++
        }
        return hadActiveRemoval
    }

    /**
     * Called on WebSocket reconnect (`onReady`) under [hubStorageLock] before marking the new socket
     * generation ready: invalidates any prior destructive removal consent/job and requires fresh roster
     * authority on the replacement socket before admitting destructive removal again.
     */
    fun onSocketReconnectedLocked(
        expectedHubGen: Long,
        conn: OkHttpHubConnection?,
        readySockGen: Long? = null,
    ) {
        if (currentGenLocked() != expectedHubGen || activeLiveConnectionLocked() !== conn || isDemoLocked()) return
        val hadRemoval = invalidateRemovalConsentLocked()
        readySocketGen = null
        freshRosterSocketGen = null
        if (eventStreamHelloSocketGen != readySockGen) {
            eventStreamHelloSocketGen = null
        }
        val mm = state.value.machineManagement
        if (hadRemoval || mm.liveRemovalAuthorized) {
            state.update { current ->
                val curMm = current.machineManagement
                val nextBy = if (curMm.byMachine.values.any { it.removing }) {
                    curMm.byMachine.mapValues { (_, row) -> if (row.removing) row.copy(removing = false) else row }
                } else {
                    curMm.byMachine
                }
                current.copy(
                    machineManagement = curMm.copy(
                        liveRemovalAuthorized = false,
                        removePrompt = null,
                        byMachine = nextBy,
                    ),
                )
            }
        }
    }

    /** Marks [readySockGen] ready after reconnect invalidation completes. Caller MUST hold [hubStorageLock]. */
    fun markSocketReadyLocked(
        expectedHubGen: Long,
        conn: OkHttpHubConnection?,
        readySockGen: Long?,
    ) {
        if (currentGenLocked() != expectedHubGen || activeLiveConnectionLocked() !== conn || isDemoLocked()) return
        if (readySockGen == null || currentLiveSocketGenerationLocked() != readySockGen) return
        readySocketGen = readySockGen
    }

    /**
     * Observes `connection.currentHello` changes under [hubStorageLock]: drops destructive socket authority
     * and clears active removal consent whenever the authenticated socket closes or changes generation.
     */
    fun onSocketHelloChangedLocked(
        expectedHubGen: Long,
        conn: OkHttpHubConnection?,
        socketGen: Long?,
    ) {
        if (currentGenLocked() != expectedHubGen || activeLiveConnectionLocked() !== conn || isDemoLocked()) return
        val liveGen = currentLiveSocketGenerationLocked()
        if (socketGen != liveGen) return
        if (liveGen == null || readySocketGen != liveGen) {
            readySocketGen = null
            freshRosterSocketGen = null
            if (liveGen == null) {
                eventStreamHelloSocketGen = null
            }
            val hadRemoval = invalidateRemovalConsentLocked()
            val mm = state.value.machineManagement
            if (hadRemoval || mm.liveRemovalAuthorized) {
                state.update { current ->
                    val curMm = current.machineManagement
                    val nextBy = if (curMm.byMachine.values.any { it.removing }) {
                        curMm.byMachine.mapValues { (_, row) -> if (row.removing) row.copy(removing = false) else row }
                    } else {
                        curMm.byMachine
                    }
                    current.copy(
                        machineManagement = curMm.copy(
                            liveRemovalAuthorized = false,
                            removePrompt = null,
                            byMachine = nextBy,
                        ),
                    )
                }
            }
        }
    }

    /** Records that the FIFO event stream has delivered the authenticated [Hello] for [socketGen]. */
    fun onEventStreamHelloDeliveredLocked(
        expectedHubGen: Long,
        conn: OkHttpHubConnection?,
        socketGen: Long?,
    ) {
        if (currentGenLocked() != expectedHubGen || activeLiveConnectionLocked() !== conn || isDemoLocked()) return
        if (socketGen != null && currentLiveSocketGenerationLocked() == socketGen) {
            eventStreamHelloSocketGen = socketGen
        }
    }

    /**
     * Returns true iff the FIFO event stream has already delivered [Hello] for the active socket's
     * current generation, proving subsequent `MachinesEvent` frames originate from the current socket.
     */
    fun isEventStreamHelloCurrentForSocketLocked(
        expectedHubGen: Long,
        conn: OkHttpHubConnection?,
    ): Boolean {
        if (currentGenLocked() != expectedHubGen || activeLiveConnectionLocked() !== conn || isDemoLocked()) return false
        val liveGen = currentLiveSocketGenerationLocked() ?: return false
        return eventStreamHelloSocketGen == liveGen
    }

    internal data class ConnectionStateTransition(
        val clearRemovePrompt: Boolean,
        val liveRemovalAuthorized: Boolean,
    )

    /**
     * Prepares atomic connection-state reconciliation under [hubStorageLock]: any non-Online state immediately
     * invalidates open removal consent and cancels queued/in-flight removal; returning to Online only re-enables
     * removal when the authenticated socket generation still holds fresh roster authority.
     */
    fun prepareConnectionStateTransitionLocked(
        expectedHubGen: Long,
        conn: OkHttpHubConnection?,
        connState: ConnectionState,
    ): ConnectionStateTransition? {
        if (currentGenLocked() != expectedHubGen || activeLiveConnectionLocked() !== conn || isDemoLocked()) return null
        if (connState != ConnectionState.Online) {
            val liveGen = currentLiveSocketGenerationLocked()
            if (liveGen == null || readySocketGen != liveGen) {
                readySocketGen = null
                freshRosterSocketGen = null
                if (liveGen == null) eventStreamHelloSocketGen = null
            }
            val clearPrompt = invalidateRemovalConsentLocked()
            return ConnectionStateTransition(clearRemovePrompt = clearPrompt, liveRemovalAuthorized = false)
        }
        val authorized = isLiveDestructiveAuthorityValidLocked(
            hubGen = expectedHubGen,
            conn = conn,
            expectedSocketGen = null,
            overrideConnState = ConnectionState.Online,
        )
        return ConnectionStateTransition(clearRemovePrompt = false, liveRemovalAuthorized = authorized)
    }

    fun applyConnectionStateTransition(
        current: SpatialMachineManagementState,
        transition: ConnectionStateTransition?,
    ): SpatialMachineManagementState {
        if (transition == null) return current
        val nextBy = if (transition.clearRemovePrompt && current.byMachine.values.any { it.removing }) {
            current.byMachine.mapValues { (_, row) -> if (row.removing) row.copy(removing = false) else row }
        } else {
            current.byMachine
        }
        return current.copy(
            liveRemovalAuthorized = transition.liveRemovalAuthorized,
            removePrompt = if (transition.clearRemovePrompt) null else current.removePrompt,
            byMachine = nextBy,
        )
    }

    private fun activeWireLocked(): SpatialMachineManagementWire? {
        if (isRevokedOrUnpairedLiveLocked()) return null
        wireOverride?.let { return it }
        val conn = activeLiveConnectionLocked() ?: return null
        if (cachedLiveConnection !== conn || cachedLiveWire == null) {
            cachedLiveConnection = conn
            cachedLiveWire = HttpMachineManagementWireAdapter(HttpMachineManagement(conn))
        }
        return cachedLiveWire
    }

    private fun matchesExpectedOwner(machine: Machine, expectedManagerOwner: String?): Boolean {
        if (expectedManagerOwner == SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER) return true
        return SpatialMachineManagementModel.normalizeManagerOwner(machine.manager) ==
            SpatialMachineManagementModel.normalizeManagerOwner(expectedManagerOwner)
    }

    private fun detailRowForLocked(
        current: SpatialUiState,
        machineId: String,
    ): SpatialMachineDetailManagementState {
        val existing = current.machineManagement.byMachine[machineId]
        if (existing != null && existing.ownerTracked && existing.observedOnline != null) return existing
        val live = current.deduplicatedMachines.firstOrNull { it.id == machineId }
        val base = existing ?: SpatialMachineDetailManagementState()
        return if (live != null) {
            base.copy(
                observedManagerOwner = if (base.ownerTracked) {
                    base.observedManagerOwner
                } else {
                    SpatialMachineManagementModel.normalizeManagerOwner(live.manager)
                },
                ownerTracked = true,
                observedOnline = base.observedOnline ?: live.online,
            )
        } else {
            base
        }
    }

    private fun updateMachineLocked(
        machineId: String,
        transform: (SpatialMachineDetailManagementState) -> SpatialMachineDetailManagementState,
    ) {
        state.update { current ->
            val mm = current.machineManagement
            val prev = detailRowForLocked(current, machineId)
            val updated = transform(prev)
            val stamped = if (!updated.ownerTracked) {
                val live = current.deduplicatedMachines.firstOrNull { it.id == machineId }
                if (live != null) {
                    updated.copy(
                        observedManagerOwner = SpatialMachineManagementModel.normalizeManagerOwner(live.manager),
                        ownerTracked = true,
                    )
                } else {
                    updated
                }
            } else {
                updated
            }
            current.copy(
                machineManagement = mm.copy(
                    byMachine = mm.byMachine + (machineId to stamped),
                ),
            )
        }
    }

    /** Updates an existing management row only — never resurrects a pruned machine entry during cleanup. */
    private fun updateExistingMachineLocked(
        machineId: String,
        transform: (SpatialMachineDetailManagementState) -> SpatialMachineDetailManagementState,
    ) {
        state.update { current ->
            val mm = current.machineManagement
            val prev = mm.byMachine[machineId] ?: return@update current
            current.copy(
                machineManagement = mm.copy(
                    byMachine = mm.byMachine + (machineId to transform(prev)),
                ),
            )
        }
    }

    /**
     * Cancels all in-flight machine management jobs and removes all active request tracking entries
     * on hub teardown, hub switch, or `ConnectionState.Revoked`. Because `nextRequestId` is
     * strictly monotonic and never resets, cleared entries cannot be resurrected by late completions.
     */
    fun clearLocked() {
        gatewayQuotasJob?.cancel(); gatewayQuotasJob = null; activeGatewayQuotasReqId = null
        activeGatewayQuotasOwners = emptyMap()
        cachedGatewayQuotasOwners = emptyMap()
        gatewayQuotasHadFilteredMachines = false
        herdrJobByMachine.values.forEach { it.cancel() }; herdrJobByMachine.clear(); activeHerdrReqByMachine.clear()
        herdrStartJobByMachine.values.forEach { it.cancel() }; herdrStartJobByMachine.clear(); activeHerdrStartReqByMachine.clear()
        launchersJobByMachine.values.forEach { it.cancel() }; launchersJobByMachine.clear(); activeLaunchersReqByMachine.clear()
        quotaJobByKey.values.forEach { it.cancel() }; quotaJobByKey.clear(); activeQuotaReqByKey.clear(); activeQuotaOwnersByKey.clear()
        reconnectJobByMachine.values.forEach { it.cancel() }; reconnectJobByMachine.clear(); activeReconnectReqByMachine.clear(); dispatchedReconnectMachines.clear()
        deployJobByMachine.values.forEach { it.cancel() }; deployJobByMachine.clear(); activeDeployReqByMachine.clear()
        dispatchedDeployMachines.clear()
        renameJob?.cancel(); renameJob = null; activeRenameReqId = null; renameDraftSeq++
        removeJob?.cancel(); removeJob = null; activeRemoveReqId = null; dispatchedRemoveTarget = null
        pendingRemovalNoticeTargets.clear()
        removeConfirmSeq++
        readySocketGen = null
        freshRosterSocketGen = null
        eventStreamHelloSocketGen = null
        demoHerdrByMachine.clear()
        demoRestartRequiredMachines.clear()
        cachedLiveConnection = null
        cachedLiveWire = null
    }

    fun onHubFeaturesUpdatedLocked(expectedHubGen: Long, features: Set<String>) {
        if (currentGenLocked() != expectedHubGen) return
        if (isDemoLocked()) return
        val clearRename = !SpatialMachineManagementModel.canRename(isDemo = false, hubFeatures = features) &&
            (state.value.machineManagement.renameDraft != null || renameJob != null || activeRenameReqId != null)
        val clearRemove = !SpatialMachineManagementModel.canRemove(isDemo = false, hubFeatures = features) &&
            (state.value.machineManagement.removePrompt != null || removeJob != null || activeRemoveReqId != null)
        if (clearRename) {
            renameJob?.cancel(); renameJob = null; activeRenameReqId = null; renameDraftSeq++
        }
        if (clearRemove) {
            removeJob?.cancel(); removeJob = null; activeRemoveReqId = null; dispatchedRemoveTarget = null; removeConfirmSeq++
        }
        if (clearRename || clearRemove) {
            state.update { current ->
                val mm = current.machineManagement
                val nextBy = if (clearRemove) {
                    mm.byMachine.mapValues { (_, row) ->
                        if (row.removing) row.copy(removing = false) else row
                    }
                } else {
                    mm.byMachine
                }
                current.copy(
                    machineManagement = mm.copy(
                        renameDraft = if (clearRename) null else mm.renameDraft,
                        removePrompt = if (clearRemove) null else mm.removePrompt,
                        byMachine = nextBy,
                    ),
                )
            }
        }
    }

    private fun matchesRemoveTarget(machine: Machine, prompt: SpatialMachineRemovePrompt): Boolean =
        machine.displayName == prompt.displayName &&
            SpatialMachineManagementModel.normalizeManagerOwner(machine.manager) == prompt.managerOwner

    internal data class DeployStateUpdate(
        val observedActive: Boolean,
        val observedCompleted: Boolean,
        val ambiguousFailure: Boolean,
        val baselineError: String?,
        val feedback: SpatialMachineFeedback?,
        val updateFeedback: Boolean,
    )

    internal data class ReconnectStateUpdate(
        val observedOffline: Boolean,
        val dispatchRosterSeq: Long,
        val feedback: SpatialMachineFeedback?,
        val updateFeedback: Boolean,
    )

    private fun isNewDeployFailure(
        live: Machine,
        row: SpatialMachineDetailManagementState,
    ): Boolean {
        if (live.deploying || live.deployError.isNullOrBlank()) return false
        return row.deployObservedActive ||
            row.deployBaselineError == null ||
            live.deployError != row.deployBaselineError
    }

    /** Immutable pure delta produced by [prepareMachinesReconcileLocked] and applied inside a single atomic `state.update`. */
    internal data class MachinesReconcileDelta(
        val noOp: Boolean = false,
        val liveRemovalAuthorizedUpdate: Boolean? = null,
        val clearAllRemovingFlags: Boolean = false,
        val staleStateIds: Set<String> = emptySet(),
        val clearRename: Boolean = false,
        val clearRemove: Boolean = false,
        val clearFilter: Boolean = false,
        val resetRemovingId: String? = null,
        val offlineHerdrIds: Set<String> = emptySet(),
        val onlineReturnedIds: Set<String> = emptySet(),
        val observedOnlineById: Map<String, Boolean> = emptyMap(),
        val prunedQuotaKeysByMachine: Map<String, Set<String>> = emptyMap(),
        val deployStateUpdates: Map<String, DeployStateUpdate> = emptyMap(),
        val reconnectStateUpdates: Map<String, ReconnectStateUpdate> = emptyMap(),
        val staleNoticeOwnersByMachine: Map<String, Set<SpatialMachineFeedbackOwner>> = emptyMap(),
        val staleReconnectNoticeIds: Set<String> = emptySet(),
        val eventConfirmedDispatchedRemove: Boolean = false,
        val pendingRemovalsEmpty: Boolean = true,
        val clearPendingNoticeOnReassignmentOnly: Boolean = false,
        val publishRemovedNotice: Boolean = false,
        val nextRemovedNoticeToken: Long = 0L,
        val gatewayInFlightInvalidated: Boolean = false,
        val prunedGatewayEntries: Boolean = false,
        val invalidateFilteredGatewayCache: Boolean = false,
        val filteredGateways: List<LauncherQuotaAnswer> = emptyList(),
    )

    /**
     * Performs all one-shot side effects (job cancellations and request-map pruning) under [hubStorageLock]
     * and computes a pure [MachinesReconcileDelta] so callers can publish updated machines AND pruned
     * management state in a SINGLE atomic `state.update` emission.
     */
    internal fun prepareMachinesReconcileLocked(
        expectedHubGen: Long,
        curState: SpatialUiState,
        machines: List<Machine>,
        sourceSocketGen: Long? = null,
        isFromEventStream: Boolean = false,
        snapshotStartRosterSeq: Long? = null,
    ): MachinesReconcileDelta {
        if (currentGenLocked() != expectedHubGen) return MachinesReconcileDelta(noOp = true)
        val liveById = LinkedHashMap<String, Machine>(machines.size)
        for (row in machines) liveById.putIfAbsent(row.id, row)
        val liveIds = liveById.keys
        val mm = curState.machineManagement

        var invalidatedRemovalForUnprovenRoster = false
        val liveRemovalAuthorizedUpdate: Boolean? = if (!isDemoLocked()) {
            val currentLiveSockGen = currentLiveSocketGenerationLocked()
            // Strictly distinguish FIFO socket events (bound to eventStreamHelloSocketGen) from HTTP
            // snapshots (bound to explicit sourceSocketGen): an unattributed or old-socket roster
            // invalidates fresh destructive authority rather than inheriting a prior socket's freshness.
            val resolvedSourceSockGen = if (isFromEventStream) eventStreamHelloSocketGen else sourceSocketGen
            if (resolvedSourceSockGen != null &&
                resolvedSourceSockGen == readySocketGen &&
                currentLiveSockGen == resolvedSourceSockGen
            ) {
                freshRosterSocketGen = resolvedSourceSockGen
            } else {
                freshRosterSocketGen = null
                invalidatedRemovalForUnprovenRoster = invalidateRemovalConsentLocked()
            }
            val nextAuth = isLiveOnlineLocked() &&
                currentLiveSockGen != null &&
                readySocketGen == currentLiveSockGen &&
                freshRosterSocketGen == currentLiveSockGen
            if (nextAuth != mm.liveRemovalAuthorized) nextAuth else null
        } else {
            null
        }

        // Prune disappeared or owner-reassigned responders from all active launcher quota owner snapshots
        // so an intermediate disappearance + reappearance (ABA) can never admit a stale fallback response.
        if (activeQuotaOwnersByKey.isNotEmpty()) {
            for (ownersMap in activeQuotaOwnersByKey.values) {
                val it = ownersMap.entries.iterator()
                while (it.hasNext()) {
                    val (mid, owner) = it.next()
                    val live = liveById[mid]
                    if (live == null || SpatialMachineManagementModel.normalizeManagerOwner(live.manager) != owner) {
                        it.remove()
                    }
                }
            }
        }

        val reassignedIds = mm.byMachine.entries.mapNotNullTo(HashSet()) { (mid, row) ->
            val live = liveById[mid] ?: return@mapNotNullTo null
            if (row.ownerTracked &&
                row.observedManagerOwner != SpatialMachineManagementModel.normalizeManagerOwner(live.manager)
            ) {
                mid
            } else {
                null
            }
        }
        val activeTrackedIds = LinkedHashSet<String>().apply {
            addAll(mm.byMachine.keys)
            addAll(herdrJobByMachine.keys); addAll(activeHerdrReqByMachine.keys)
            addAll(herdrStartJobByMachine.keys); addAll(activeHerdrStartReqByMachine.keys)
            addAll(launchersJobByMachine.keys); addAll(activeLaunchersReqByMachine.keys)
            addAll(reconnectJobByMachine.keys); addAll(activeReconnectReqByMachine.keys); addAll(dispatchedReconnectMachines)
            addAll(deployJobByMachine.keys); addAll(activeDeployReqByMachine.keys)
            addAll(dispatchedDeployMachines)
            quotaJobByKey.keys.forEach { add(it.first) }
            activeQuotaReqByKey.keys.forEach { add(it.first) }
            activeQuotaOwnersByKey.keys.forEach { add(it.first) }
        }
        for (staleId in activeTrackedIds) {
            if (staleId !in liveIds || staleId in reassignedIds) {
                cancelJobsForMachineLocked(staleId)
            }
        }
        val staleStateIds = mm.byMachine.keys.filterTo(HashSet()) { it !in liveIds || it in reassignedIds }

        val renameTarget = mm.renameDraft
        val clearRename = renameTarget != null && (
            renameTarget.machineId !in liveIds ||
                renameTarget.machineId in reassignedIds ||
                SpatialMachineManagementModel.normalizeManagerOwner(liveById[renameTarget.machineId]?.manager) != renameTarget.managerOwner
            )
        if (clearRename) {
            renameJob?.cancel(); renameJob = null; activeRenameReqId = null; renameDraftSeq++
        }
        val removePromptTarget = mm.removePrompt
        val removeTargetLive = removePromptTarget?.let { liveById[it.machineId] }
        val eventConfirmedDispatchedRemove = dispatchedRemoveTarget != null && dispatchedRemoveTarget!!.first !in liveIds
        val clearRemove = invalidatedRemovalForUnprovenRoster || (
            removePromptTarget != null && (
                removeTargetLive == null || !matchesRemoveTarget(removeTargetLive, removePromptTarget)
                )
            )
        if (clearRemove || eventConfirmedDispatchedRemove) {
            removeJob?.cancel(); removeJob = null; activeRemoveReqId = null; dispatchedRemoveTarget = null; removeConfirmSeq++
        }
        val clearFilter = curState.selectedMachineFilterId?.let { it !in liveIds } == true
        val resolvedPendingIds = pendingRemovalNoticeTargets.entries.mapNotNull { (mid, owner) ->
            val live = liveById[mid]
            if (live == null || SpatialMachineManagementModel.normalizeManagerOwner(live.manager) != owner) mid else null
        }
        val confirmedDisappearedPending = resolvedPendingIds.any { it !in liveIds }
        if (resolvedPendingIds.isNotEmpty()) {
            for (mid in resolvedPendingIds) pendingRemovalNoticeTargets.remove(mid)
        }
        val pendingRemovalsEmpty = pendingRemovalNoticeTargets.isEmpty()
        val clearPendingNoticeOnReassignmentOnly = !eventConfirmedDispatchedRemove &&
            !confirmedDisappearedPending &&
            resolvedPendingIds.isNotEmpty() &&
            pendingRemovalsEmpty &&
            mm.globalFeedback?.noticeKind == SpatialMachineNoticeKind.RemovalRequested
        val publishRemovedNotice = eventConfirmedDispatchedRemove || (
            confirmedDisappearedPending &&
                pendingRemovalsEmpty &&
                mm.globalFeedback?.noticeKind == SpatialMachineNoticeKind.RemovalRequested
            )
        val gatewayInFlightInvalidated = activeGatewayQuotasReqId != null &&
            activeGatewayQuotasOwners.any { (mid, owner) ->
                val live = liveById[mid]
                live == null || SpatialMachineManagementModel.normalizeManagerOwner(live.manager) != owner
            }
        if (gatewayInFlightInvalidated) {
            gatewayQuotasJob?.cancel(); gatewayQuotasJob = null
            activeGatewayQuotasReqId = null
            activeGatewayQuotasOwners = emptyMap()
        }
        val reassignedGatewayIds = cachedGatewayQuotasOwners.entries.mapNotNullTo(HashSet()) { (mid, owner) ->
            val live = liveById[mid]
            if (live == null || SpatialMachineManagementModel.normalizeManagerOwner(live.manager) != owner) mid else null
        }
        val filteredGateways = mm.gatewayQuotas.gateways.filter { ans ->
            val mid = ans.machine?.trim()
            mid.isNullOrEmpty() || (mid in liveIds && mid !in reassignedIds && mid !in reassignedGatewayIds)
        }
        val prunedGatewayEntries = filteredGateways.size != mm.gatewayQuotas.gateways.size
        if (prunedGatewayEntries) {
            cachedGatewayQuotasOwners = filteredGateways.mapNotNull { ans ->
                val mid = ans.machine?.trim()?.takeIf(String::isNotEmpty) ?: return@mapNotNull null
                val live = liveById[mid] ?: return@mapNotNull null
                mid to SpatialMachineManagementModel.normalizeManagerOwner(live.manager)
            }.toMap()
        }
        val invalidateFilteredGatewayCache = gatewayQuotasHadFilteredMachines && liveIds.isNotEmpty() && mm.gatewayQuotas.loaded
        val offlineHerdrIds = LinkedHashSet<String>()
        val onlineReturnedIds = LinkedHashSet<String>()
        val observedOnlineById = LinkedHashMap<String, Boolean>()
        for ((mid, live) in liveById) {
            if (mid in reassignedIds) continue
            val row = mm.byMachine[mid]
            if (!live.online) {
                val removedHerdrJob = herdrJobByMachine.remove(mid)
                removedHerdrJob?.cancel()
                val removedHerdrReq = activeHerdrReqByMachine.remove(mid)
                val hadHerdrJob = removedHerdrJob != null || removedHerdrReq != null
                val removedHerdrStartJob = herdrStartJobByMachine.remove(mid)
                removedHerdrStartJob?.cancel()
                val removedHerdrStartReq = activeHerdrStartReqByMachine.remove(mid)
                val hadHerdrStartJob = removedHerdrStartJob != null || removedHerdrStartReq != null
                if (hadHerdrJob || hadHerdrStartJob || row?.herdr?.running == true || row?.herdrLoading == true || row?.herdrStarting == true) {
                    offlineHerdrIds.add(mid)
                }
                if (row != null && row.observedOnline != false) {
                    observedOnlineById[mid] = false
                }
            } else if (row != null && row.observedOnline == false) {
                // Computer transitioned offline -> online: invalidate stale offline runtime caches so expanded cards reload!
                herdrJobByMachine.remove(mid)?.cancel()
                activeHerdrReqByMachine.remove(mid)
                launchersJobByMachine.remove(mid)?.cancel()
                activeLaunchersReqByMachine.remove(mid)
                val qKeys = LinkedHashSet<Pair<String, String>>().apply {
                    quotaJobByKey.keys.filterTo(this) { it.first == mid }
                    activeQuotaReqByKey.keys.filterTo(this) { it.first == mid }
                    activeQuotaOwnersByKey.keys.filterTo(this) { it.first == mid }
                }
                for (k in qKeys) {
                    quotaJobByKey.remove(k)?.cancel()
                    activeQuotaReqByKey.remove(k)
                    activeQuotaOwnersByKey.remove(k)
                }
                onlineReturnedIds.add(mid)
                observedOnlineById[mid] = true
            }
        }
        val prunedQuotaKeysByMachine = LinkedHashMap<String, Set<String>>()
        val deployStateUpdates = LinkedHashMap<String, DeployStateUpdate>()
        val reconnectStateUpdates = LinkedHashMap<String, ReconnectStateUpdate>()
        val staleNoticeOwnersByMachine = LinkedHashMap<String, Set<SpatialMachineFeedbackOwner>>()
        val staleReconnectNoticeIds = HashSet<String>()
        for ((mid, row) in mm.byMachine) {
            if (mid !in liveIds || mid in reassignedIds) continue
            val live = liveById[mid] ?: continue
            if (mid !in onlineReturnedIds && row.quotaByLauncher.isNotEmpty()) {
                val invalidLauncherNames = row.quotaByLauncher.entries.mapNotNullTo(HashSet()) { (launcherName, qState) ->
                    val respId = qState.responderMachineId
                    if (qState.responderTracked && respId != null) {
                        val liveResp = liveById[respId]
                        if (liveResp == null ||
                            SpatialMachineManagementModel.normalizeManagerOwner(liveResp.manager) != qState.responderManagerOwner
                        ) {
                            launcherName
                        } else {
                            null
                        }
                    } else {
                        null
                    }
                }
                if (invalidLauncherNames.isNotEmpty()) {
                    prunedQuotaKeysByMachine[mid] = invalidLauncherNames
                }
            }
            val currentByOwner = row.normalizedFeedbackByOwner()
            val deployFeedback = currentByOwner[SpatialMachineFeedbackOwner.Deploy]
                ?: currentByOwner.values.firstOrNull {
                    it.noticeKind == SpatialMachineNoticeKind.DeployStarted || it.noticeKind == SpatialMachineNoticeKind.DeployCompleted
                }
            val deployNoticeKind = deployFeedback?.noticeKind
            val deployDispatchedForMid = mid in dispatchedDeployMachines
            val newDeployFail = isNewDeployFailure(live, row)
            if (live.deploying && (!row.deployObservedActive || row.deployObservedCompleted || row.deployAmbiguousFailure || row.deployBaselineError != null)) {
                if (!row.deploying || deployDispatchedForMid) {
                    val upgradedFeedback = row.deployAmbiguousFailure
                    deployStateUpdates[mid] = DeployStateUpdate(
                        observedActive = true,
                        observedCompleted = false,
                        ambiguousFailure = false,
                        baselineError = null,
                        feedback = if (upgradedFeedback) {
                            newFeedbackLocked(
                                noticeKind = SpatialMachineNoticeKind.DeployStarted,
                                owner = SpatialMachineFeedbackOwner.Deploy,
                            )
                        } else {
                            deployFeedback
                        },
                        updateFeedback = upgradedFeedback,
                    )
                }
            } else if (!live.deploying && row.deployObservedActive) {
                if (row.deploying && deployDispatchedForMid && live.deployError.isNullOrBlank()) {
                    // HTTP deploy POST was dispatched and is still awaiting ack after deploying=true->false completed.
                    deployStateUpdates[mid] = DeployStateUpdate(
                        observedActive = false,
                        observedCompleted = true,
                        ambiguousFailure = false,
                        baselineError = null,
                        feedback = deployFeedback,
                        updateFeedback = false,
                    )
                } else {
                    val nextDeployFeedback = when {
                        !live.deployError.isNullOrBlank() && deployFeedback != null -> null
                        live.deployError.isNullOrBlank() &&
                            (deployNoticeKind == SpatialMachineNoticeKind.DeployStarted || row.deployAmbiguousFailure) ->
                            newFeedbackLocked(
                                noticeKind = SpatialMachineNoticeKind.DeployCompleted,
                                owner = SpatialMachineFeedbackOwner.Deploy,
                            )
                        else -> deployFeedback
                    }
                    deployStateUpdates[mid] = DeployStateUpdate(
                        observedActive = false,
                        observedCompleted = false,
                        ambiguousFailure = false,
                        baselineError = null,
                        feedback = nextDeployFeedback,
                        updateFeedback = nextDeployFeedback != deployFeedback,
                    )
                }
            } else if (!live.deploying && newDeployFail && (row.deployObservedCompleted || row.deployAmbiguousFailure)) {
                val clearDeployFeedback = deployFeedback != null
                deployStateUpdates[mid] = DeployStateUpdate(
                    observedActive = false,
                    observedCompleted = false,
                    ambiguousFailure = false,
                    baselineError = null,
                    feedback = null,
                    updateFeedback = clearDeployFeedback,
                )
            } else if (!live.deploying && live.deployError.isNullOrBlank() && row.deployBaselineError != null) {
                deployStateUpdates[mid] = DeployStateUpdate(
                    observedActive = row.deployObservedActive,
                    observedCompleted = row.deployObservedCompleted,
                    ambiguousFailure = row.deployAmbiguousFailure,
                    baselineError = null,
                    feedback = deployFeedback,
                    updateFeedback = false,
                )
            }
            val reconnectFeedback = currentByOwner[SpatialMachineFeedbackOwner.Reconnect]
                ?: currentByOwner.values.firstOrNull {
                    it.noticeKind == SpatialMachineNoticeKind.Reconnecting || it.noticeKind == SpatialMachineNoticeKind.Reconnected
                }
            val reconnectDispatchedForMid = mid in dispatchedReconnectMachines
            val reconnectTrackingActive = reconnectDispatchedForMid ||
                row.reconnectDispatchRosterSeq > 0L ||
                reconnectFeedback?.noticeKind == SpatialMachineNoticeKind.Reconnecting
            val snapshotPredatesReconnect = snapshotStartRosterSeq != null &&
                row.reconnectDispatchRosterSeq > 0L &&
                snapshotStartRosterSeq < row.reconnectDispatchRosterSeq
            if (!snapshotPredatesReconnect && reconnectTrackingActive) {
                if (!live.online && !row.reconnectObservedOffline) {
                    reconnectStateUpdates[mid] = ReconnectStateUpdate(
                        observedOffline = true,
                        dispatchRosterSeq = row.reconnectDispatchRosterSeq,
                        feedback = reconnectFeedback,
                        updateFeedback = false,
                    )
                } else if (live.online && row.reconnectObservedOffline && !reconnectDispatchedForMid) {
                    reconnectStateUpdates[mid] = ReconnectStateUpdate(
                        observedOffline = false,
                        dispatchRosterSeq = 0L,
                        feedback = newFeedbackLocked(
                            noticeKind = SpatialMachineNoticeKind.Reconnected,
                            owner = SpatialMachineFeedbackOwner.Reconnect,
                        ),
                        updateFeedback = true,
                    )
                }
            }
            // Evaluate notice contradiction independently per owner against the FINAL computed feedback map!
            val deployUpdate = deployStateUpdates[mid]
            val reconnectUpdate = reconnectStateUpdates[mid]
            val effectiveByOwner = LinkedHashMap<SpatialMachineFeedbackOwner, SpatialMachineFeedback>(currentByOwner)
            if (deployUpdate?.updateFeedback == true) {
                val nextFb = deployUpdate.feedback
                if (nextFb == null) effectiveByOwner.remove(SpatialMachineFeedbackOwner.Deploy)
                else effectiveByOwner[SpatialMachineFeedbackOwner.Deploy] = nextFb
            }
            if (reconnectUpdate?.updateFeedback == true) {
                val nextFb = reconnectUpdate.feedback
                if (nextFb == null) effectiveByOwner.remove(SpatialMachineFeedbackOwner.Reconnect)
                else effectiveByOwner[SpatialMachineFeedbackOwner.Reconnect] = nextFb
            }
            val effectiveDeployRow = if (deployUpdate != null) {
                row.copy(
                    deployObservedActive = deployUpdate.observedActive,
                    deployObservedCompleted = deployUpdate.observedCompleted,
                    deployAmbiguousFailure = deployUpdate.ambiguousFailure,
                    deployBaselineError = deployUpdate.baselineError,
                )
            } else {
                row
            }
            val contradictedOwners = LinkedHashSet<SpatialMachineFeedbackOwner>()
            for ((ownerKey, fb) in effectiveByOwner) {
                val effectiveKind = fb.noticeKind ?: continue
                val contradicted = (effectiveKind == SpatialMachineNoticeKind.Reconnecting && live.online && !live.error.isNullOrBlank()) ||
                    (effectiveKind == SpatialMachineNoticeKind.Reconnected && !live.online) ||
                    (effectiveKind == SpatialMachineNoticeKind.DeployStarted && isNewDeployFailure(live, effectiveDeployRow)) ||
                    (effectiveKind == SpatialMachineNoticeKind.DeployCompleted && !live.deploying && !live.deployError.isNullOrBlank()) ||
                    (effectiveKind == SpatialMachineNoticeKind.HerdrStarted && !live.online)
                if (contradicted) {
                    contradictedOwners.add(ownerKey)
                    if (effectiveKind == SpatialMachineNoticeKind.Reconnecting ||
                        effectiveKind == SpatialMachineNoticeKind.Reconnected
                    ) {
                        staleReconnectNoticeIds.add(mid)
                    }
                }
            }
            if (contradictedOwners.isNotEmpty()) {
                staleNoticeOwnersByMachine[mid] = contradictedOwners
            }
        }
        val resetRemovingId = removePromptTarget?.machineId?.takeIf {
            clearRemove && it in liveIds && it !in reassignedIds && mm.byMachine[it]?.removing == true
        }
        val clearAllRemovingFlags = invalidatedRemovalForUnprovenRoster && mm.byMachine.values.any { it.removing }
        val hasChange = liveRemovalAuthorizedUpdate != null ||
            clearAllRemovingFlags ||
            staleStateIds.isNotEmpty() ||
            clearRename ||
            clearRemove ||
            clearFilter ||
            publishRemovedNotice ||
            clearPendingNoticeOnReassignmentOnly ||
            gatewayInFlightInvalidated ||
            prunedGatewayEntries ||
            invalidateFilteredGatewayCache ||
            offlineHerdrIds.isNotEmpty() ||
            onlineReturnedIds.isNotEmpty() ||
            observedOnlineById.isNotEmpty() ||
            prunedQuotaKeysByMachine.isNotEmpty() ||
            deployStateUpdates.isNotEmpty() ||
            reconnectStateUpdates.isNotEmpty() ||
            staleNoticeOwnersByMachine.isNotEmpty() ||
            resetRemovingId != null
        if (!hasChange) return MachinesReconcileDelta(noOp = true)
        val nextRemovedNoticeToken = if (eventConfirmedDispatchedRemove || publishRemovedNotice) ++feedbackSeq else 0L
        return MachinesReconcileDelta(
            noOp = false,
            liveRemovalAuthorizedUpdate = liveRemovalAuthorizedUpdate,
            clearAllRemovingFlags = clearAllRemovingFlags,
            staleStateIds = staleStateIds,
            clearRename = clearRename,
            clearRemove = clearRemove,
            clearFilter = clearFilter,
            resetRemovingId = resetRemovingId,
            offlineHerdrIds = offlineHerdrIds,
            onlineReturnedIds = onlineReturnedIds,
            observedOnlineById = observedOnlineById,
            prunedQuotaKeysByMachine = prunedQuotaKeysByMachine,
            deployStateUpdates = deployStateUpdates,
            reconnectStateUpdates = reconnectStateUpdates,
            staleNoticeOwnersByMachine = staleNoticeOwnersByMachine,
            staleReconnectNoticeIds = staleReconnectNoticeIds,
            eventConfirmedDispatchedRemove = eventConfirmedDispatchedRemove,
            pendingRemovalsEmpty = pendingRemovalsEmpty,
            clearPendingNoticeOnReassignmentOnly = clearPendingNoticeOnReassignmentOnly,
            publishRemovedNotice = publishRemovedNotice,
            nextRemovedNoticeToken = nextRemovedNoticeToken,
            gatewayInFlightInvalidated = gatewayInFlightInvalidated,
            prunedGatewayEntries = prunedGatewayEntries,
            invalidateFilteredGatewayCache = invalidateFilteredGatewayCache,
            filteredGateways = filteredGateways,
        )
    }

    /** Pure transform applying [delta] inside a single atomic `state.update`. */
    internal fun applyMachinesReconcileDelta(
        current: SpatialUiState,
        delta: MachinesReconcileDelta,
    ): SpatialUiState {
        if (delta.noOp) return current
        val curMm = current.machineManagement
        var nextBy = if (delta.staleStateIds.isEmpty()) curMm.byMachine else curMm.byMachine - delta.staleStateIds
        if (delta.clearAllRemovingFlags) {
            nextBy = nextBy.mapValues { (_, row) -> if (row.removing) row.copy(removing = false) else row }
        }
        if (delta.resetRemovingId != null && delta.resetRemovingId in nextBy) {
            nextBy = nextBy + (delta.resetRemovingId to nextBy.getValue(delta.resetRemovingId).copy(removing = false))
        }
        if (delta.offlineHerdrIds.isNotEmpty()) {
            for (mid in delta.offlineHerdrIds) {
                val row = nextBy[mid] ?: continue
                val nextHerdr = if (row.herdr?.running == true) null else row.herdr
                val herdrOwnersToClear = row.normalizedFeedbackByOwner()
                    .filterValues { it.noticeKind == SpatialMachineNoticeKind.HerdrStarted }
                    .keys
                val updatedRow = row.withoutFeedbackOwners(herdrOwnersToClear).copy(
                    herdr = nextHerdr,
                    herdrLoading = false,
                    herdrStarting = false,
                )
                nextBy = nextBy + (mid to updatedRow)
            }
        }
        if (delta.onlineReturnedIds.isNotEmpty()) {
            for (mid in delta.onlineReturnedIds) {
                val row = nextBy[mid] ?: continue
                nextBy = nextBy + (
                    mid to row.copy(
                        herdr = null,
                        herdrLoading = false,
                        herdrUnsupported = false,
                        herdrError = null,
                        herdrFailed = false,
                        launchers = emptyList(),
                        launchersLoaded = false,
                        launchersLoading = false,
                        launchersError = null,
                        launchersFailed = false,
                        quotaByLauncher = emptyMap(),
                        runtimeReloadGen = row.runtimeReloadGen + 1L,
                        observedOnline = true,
                    )
                    )
            }
        }
        if (delta.observedOnlineById.isNotEmpty()) {
            for ((mid, online) in delta.observedOnlineById) {
                val row = nextBy[mid] ?: continue
                if (row.observedOnline != online) {
                    nextBy = nextBy + (mid to row.copy(observedOnline = online))
                }
            }
        }
        if (delta.prunedQuotaKeysByMachine.isNotEmpty()) {
            for ((mid, invalidKeys) in delta.prunedQuotaKeysByMachine) {
                val row = nextBy[mid] ?: continue
                nextBy = nextBy + (mid to row.copy(quotaByLauncher = row.quotaByLauncher - invalidKeys))
            }
        }
        if (delta.deployStateUpdates.isNotEmpty()) {
            for ((mid, update) in delta.deployStateUpdates) {
                val row = nextBy[mid] ?: continue
                val withFb = if (update.updateFeedback) {
                    val cleaned = row.withoutFeedbackOwners(
                        row.normalizedFeedbackByOwner().filterValues {
                            it.owner == SpatialMachineFeedbackOwner.Deploy ||
                                it.noticeKind == SpatialMachineNoticeKind.DeployStarted ||
                                it.noticeKind == SpatialMachineNoticeKind.DeployCompleted
                        }.keys,
                    )
                    cleaned.withOwnerFeedback(SpatialMachineFeedbackOwner.Deploy, update.feedback)
                } else {
                    row
                }
                nextBy = nextBy + (
                    mid to withFb.copy(
                        deployObservedActive = update.observedActive,
                        deployObservedCompleted = update.observedCompleted,
                        deployAmbiguousFailure = update.ambiguousFailure,
                        deployBaselineError = update.baselineError,
                    )
                    )
            }
        }
        if (delta.reconnectStateUpdates.isNotEmpty()) {
            for ((mid, update) in delta.reconnectStateUpdates) {
                val row = nextBy[mid] ?: continue
                val withFb = if (update.updateFeedback) {
                    val cleaned = row.withoutFeedbackOwners(
                        row.normalizedFeedbackByOwner().filterValues {
                            it.owner == SpatialMachineFeedbackOwner.Reconnect ||
                                it.noticeKind == SpatialMachineNoticeKind.Reconnecting ||
                                it.noticeKind == SpatialMachineNoticeKind.Reconnected
                        }.keys,
                    )
                    cleaned.withOwnerFeedback(SpatialMachineFeedbackOwner.Reconnect, update.feedback)
                } else {
                    row
                }
                nextBy = nextBy + (
                    mid to withFb.copy(
                        reconnectObservedOffline = update.observedOffline,
                        reconnectDispatchRosterSeq = update.dispatchRosterSeq,
                    )
                    )
            }
        }
        if (delta.staleNoticeOwnersByMachine.isNotEmpty()) {
            for ((mid, ownersToClear) in delta.staleNoticeOwnersByMachine) {
                val row = nextBy[mid] ?: continue
                val clearReconnect = mid in delta.staleReconnectNoticeIds
                nextBy = nextBy + (
                    mid to row.withoutFeedbackOwners(ownersToClear).copy(
                        reconnectObservedOffline = if (clearReconnect) false else row.reconnectObservedOffline,
                        reconnectDispatchRosterSeq = if (clearReconnect) 0L else row.reconnectDispatchRosterSeq,
                    )
                    )
            }
        }
        val nextGlobalFeedback = when {
            delta.eventConfirmedDispatchedRemove && delta.pendingRemovalsEmpty ->
                SpatialMachineFeedback(
                    noticeKind = SpatialMachineNoticeKind.Removed,
                    owner = SpatialMachineFeedbackOwner.Remove,
                    token = delta.nextRemovedNoticeToken,
                )
            delta.eventConfirmedDispatchedRemove ->
                SpatialMachineFeedback(
                    noticeKind = SpatialMachineNoticeKind.RemovalRequested,
                    owner = SpatialMachineFeedbackOwner.Remove,
                    token = delta.nextRemovedNoticeToken,
                )
            delta.clearPendingNoticeOnReassignmentOnly -> null
            delta.publishRemovedNotice && curMm.globalFeedback?.noticeKind == SpatialMachineNoticeKind.RemovalRequested ->
                SpatialMachineFeedback(
                    noticeKind = SpatialMachineNoticeKind.Removed,
                    owner = SpatialMachineFeedbackOwner.Remove,
                    token = delta.nextRemovedNoticeToken,
                )
            else -> curMm.globalFeedback
        }
        val nextGatewayQuotas = if (delta.gatewayInFlightInvalidated || delta.prunedGatewayEntries || delta.invalidateFilteredGatewayCache) {
            curMm.gatewayQuotas.copy(
                loading = if (delta.gatewayInFlightInvalidated) false else curMm.gatewayQuotas.loading,
                loaded = false,
                gateways = if (delta.prunedGatewayEntries) delta.filteredGateways else curMm.gatewayQuotas.gateways,
            )
        } else {
            curMm.gatewayQuotas
        }
        return current.copy(
            selectedMachineFilterId = if (delta.clearFilter) null else current.selectedMachineFilterId,
            machineManagement = curMm.copy(
                liveRemovalAuthorized = delta.liveRemovalAuthorizedUpdate ?: curMm.liveRemovalAuthorized,
                byMachine = nextBy,
                renameDraft = if (delta.clearRename) null else curMm.renameDraft,
                removePrompt = if (delta.clearRemove) null else curMm.removePrompt,
                gatewayQuotas = nextGatewayQuotas,
                globalFeedback = nextGlobalFeedback,
            ),
        )
    }

    /**
     * Reconciles per-machine management drafts, prompts, in-flight jobs, and `selectedMachineFilterId`
     * whenever an authoritative roster arrives (`MachinesEvent` or accepted HTTP snapshot) under
     * [hubStorageLock].
     */
    fun onMachinesUpdatedLocked(
        expectedHubGen: Long,
        machines: List<Machine>,
        sourceSocketGen: Long? = null,
        isFromEventStream: Boolean = false,
        snapshotStartRosterSeq: Long? = null,
    ) {
        val delta = prepareMachinesReconcileLocked(
            expectedHubGen = expectedHubGen,
            curState = state.value,
            machines = machines,
            sourceSocketGen = sourceSocketGen,
            isFromEventStream = isFromEventStream,
            snapshotStartRosterSeq = snapshotStartRosterSeq,
        )
        if (!delta.noOp) {
            state.update { current -> applyMachinesReconcileDelta(current, delta) }
        }
    }

    private fun cancelJobsForMachineLocked(machineId: String) {
        herdrJobByMachine.remove(machineId)?.cancel()
        activeHerdrReqByMachine.remove(machineId)
        herdrStartJobByMachine.remove(machineId)?.cancel()
        activeHerdrStartReqByMachine.remove(machineId)
        launchersJobByMachine.remove(machineId)?.cancel()
        activeLaunchersReqByMachine.remove(machineId)
        reconnectJobByMachine.remove(machineId)?.cancel()
        activeReconnectReqByMachine.remove(machineId)
        dispatchedReconnectMachines.remove(machineId)
        deployJobByMachine.remove(machineId)?.cancel()
        activeDeployReqByMachine.remove(machineId)
        dispatchedDeployMachines.remove(machineId)
        val quotaKeys = LinkedHashSet<Pair<String, String>>().apply {
            quotaJobByKey.keys.filterTo(this) { it.first == machineId }
            activeQuotaReqByKey.keys.filterTo(this) { it.first == machineId }
            activeQuotaOwnersByKey.keys.filterTo(this) { it.first == machineId }
        }
        for (key in quotaKeys) {
            quotaJobByKey.remove(key)?.cancel()
            activeQuotaReqByKey.remove(key)
            activeQuotaOwnersByKey.remove(key)
        }
    }

    // ---- Runtime Inspection (Herdr + Launchers) ----

    fun loadMachineRuntime(
        machineId: String,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        loadHerdr(cleanId, forceRefresh = forceRefresh, expectedHubGen = expectedHubGen, expectedManagerOwner = expectedManagerOwner)
        loadLaunchers(cleanId, forceRefresh = forceRefresh, expectedHubGen = expectedHubGen, expectedManagerOwner = expectedManagerOwner)
    }

    fun loadHerdr(
        machineId: String,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (!matchesExpectedOwner(machine, expectedManagerOwner)) return
            val cur = state.value.machineManagement.forMachine(cleanId)
            if (!forceRefresh && (cur.herdrLoading || cur.herdr != null || cur.herdrUnsupported)) return
            if (isDemoLocked()) {
                val demoState = demoHerdrByMachine[cleanId] ?: SpatialMachineManagementModel.demoHerdr(machine)
                demoHerdrByMachine[cleanId] = demoState
                updateMachineLocked(cleanId) {
                    val base = if (!demoState.running) {
                        it.withoutFeedbackOwners(
                            it.normalizedFeedbackByOwner()
                                .filterValues { fb -> fb.noticeKind == SpatialMachineNoticeKind.HerdrStarted }
                                .keys,
                        )
                    } else {
                        it
                    }
                    base.copy(
                        herdr = demoState,
                        herdrLoading = false,
                        herdrUnsupported = false,
                        herdrError = null,
                        herdrFailed = false,
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            val expectedOwner = SpatialMachineManagementModel.normalizeManagerOwner(machine.manager)
            herdrJobByMachine.remove(cleanId)?.cancel()
            val reqId = ++nextRequestId
            activeHerdrReqByMachine[cleanId] = reqId
            updateMachineLocked(cleanId) {
                it.copy(herdrLoading = true, herdrError = null, herdrFailed = false, herdrUnsupported = false)
            }
            val created = scope.createLazyTrackedJob {
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        val latest = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            activeHerdrReqByMachine[cleanId] == reqId &&
                            latest != null &&
                            SpatialMachineManagementModel.normalizeManagerOwner(latest.manager) == expectedOwner
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.herdr(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        val latest = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            activeHerdrReqByMachine[cleanId] != reqId ||
                            latest == null ||
                            SpatialMachineManagementModel.normalizeManagerOwner(latest.manager) != expectedOwner
                        ) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { herdrState ->
                            val reconciledHerdr = if (!latest.online && herdrState.running) null else herdrState
                            updateMachineLocked(cleanId) {
                                val base = if (reconciledHerdr?.running != true) {
                                    it.withoutFeedbackOwners(
                                        it.normalizedFeedbackByOwner()
                                            .filterValues { fb -> fb.noticeKind == SpatialMachineNoticeKind.HerdrStarted }
                                            .keys,
                                    )
                                } else {
                                    it
                                }
                                base.copy(
                                    herdr = reconciledHerdr,
                                    herdrLoading = false,
                                    herdrUnsupported = false,
                                    herdrError = null,
                                    herdrFailed = false,
                                )
                            }
                        }.onFailure { failure ->
                            val unsupported = SpatialMachineManagementModel.isUnsupportedRoute(failure)
                            val (_, detail) = SpatialMachineManagementModel.classifyFailure(failure, treat404AsNotFound = false)
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    herdrLoading = false,
                                    herdrUnsupported = unsupported,
                                    herdrError = if (unsupported) null else detail,
                                    herdrFailed = !unsupported,
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && activeHerdrReqByMachine[cleanId] == reqId) {
                            activeHerdrReqByMachine.remove(cleanId)
                            herdrJobByMachine.remove(cleanId)
                            if (state.value.machineManagement.byMachine[cleanId]?.herdrLoading == true) {
                                updateExistingMachineLocked(cleanId) { it.copy(herdrLoading = false) }
                            }
                        }
                    }
                }
            }
            herdrJobByMachine[cleanId] = created
            created
        }
        jobToStart.start()
    }

    fun startHerdr(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (!matchesExpectedOwner(machine, expectedManagerOwner)) return
            val cur = state.value.machineManagement.forMachine(cleanId)
            if (cur.herdrStarting || cur.removing) return
            if (isDemoLocked()) {
                if (!machine.online) {
                    val fb = newFeedbackLocked(
                        errorKind = SpatialMachineErrorKind.Offline,
                        owner = SpatialMachineFeedbackOwner.Herdr,
                    )
                    updateMachineLocked(cleanId) {
                        it.withOwnerFeedback(SpatialMachineFeedbackOwner.Herdr, fb)
                    }
                    return
                }
                val prev = demoHerdrByMachine[cleanId] ?: SpatialMachineManagementModel.demoHerdr(machine)
                val next = prev.copy(running = true, known = true)
                demoHerdrByMachine[cleanId] = next
                val fb = newFeedbackLocked(
                    noticeKind = SpatialMachineNoticeKind.HerdrStarted,
                    owner = SpatialMachineFeedbackOwner.Herdr,
                )
                updateMachineLocked(cleanId) {
                    it.withOwnerFeedback(SpatialMachineFeedbackOwner.Herdr, fb).copy(
                        herdr = next,
                        herdrStarting = false,
                        herdrError = null,
                        herdrFailed = false,
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            if (!machine.online) {
                val fb = newFeedbackLocked(
                    errorKind = SpatialMachineErrorKind.Offline,
                    owner = SpatialMachineFeedbackOwner.Herdr,
                )
                updateMachineLocked(cleanId) {
                    it.withOwnerFeedback(SpatialMachineFeedbackOwner.Herdr, fb)
                }
                return
            }
            val scope = activeScopeLocked() ?: defaultScope
            val expectedOwner = SpatialMachineManagementModel.normalizeManagerOwner(machine.manager)
            herdrStartJobByMachine.remove(cleanId)?.cancel()
            val reqId = ++nextRequestId
            activeHerdrStartReqByMachine[cleanId] = reqId
            updateMachineLocked(cleanId) {
                it.withOwnerFeedback(SpatialMachineFeedbackOwner.Herdr, null).copy(
                    herdrStarting = true,
                    herdrError = null,
                    herdrFailed = false,
                )
            }
            val created = scope.createLazyTrackedJob {
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        val latest = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            activeHerdrStartReqByMachine[cleanId] == reqId &&
                            latest?.online == true &&
                            SpatialMachineManagementModel.normalizeManagerOwner(latest.manager) == expectedOwner &&
                            !state.value.machineManagement.forMachine(cleanId).removing
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.startHerdr(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        val latestMachine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            activeHerdrStartReqByMachine[cleanId] != reqId ||
                            latestMachine == null ||
                            SpatialMachineManagementModel.normalizeManagerOwner(latestMachine.manager) != expectedOwner
                        ) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { started ->
                            if (!latestMachine.online) {
                                // Authoritative roster marked computer offline while startHerdr was in flight:
                                // do not publish HerdrStarted or stale running=true state onto an offline computer.
                                updateMachineLocked(cleanId) {
                                    it.withoutFeedbackOwners(
                                        it.normalizedFeedbackByOwner()
                                            .filterValues { fb -> fb.noticeKind == SpatialMachineNoticeKind.HerdrStarted }
                                            .keys,
                                    ).copy(herdrStarting = false)
                                }
                                return@onSuccess
                            }
                            // Cancel & clear any lagging earlier GET /herdr so it cannot overwrite the freshly started state!
                            herdrJobByMachine.remove(cleanId)?.cancel()
                            activeHerdrReqByMachine.remove(cleanId)
                            val startedFb = if (started.running) {
                                newFeedbackLocked(
                                    noticeKind = SpatialMachineNoticeKind.HerdrStarted,
                                    owner = SpatialMachineFeedbackOwner.Herdr,
                                )
                            } else {
                                null
                            }
                            updateMachineLocked(cleanId) {
                                it.withOwnerFeedback(SpatialMachineFeedbackOwner.Herdr, startedFb).copy(
                                    herdr = started,
                                    herdrLoading = false,
                                    herdrStarting = false,
                                    herdrUnsupported = false,
                                    herdrError = null,
                                    herdrFailed = false,
                                )
                            }
                        }.onFailure { failure ->
                            val (kind, detail) = SpatialMachineManagementModel.classifyFailure(failure, treat404AsNotFound = false)
                            val errFb = newFeedbackLocked(
                                errorKind = kind,
                                detail = detail,
                                owner = SpatialMachineFeedbackOwner.Herdr,
                            )
                            updateMachineLocked(cleanId) {
                                it.withOwnerFeedback(SpatialMachineFeedbackOwner.Herdr, errFb).copy(
                                    herdrStarting = false,
                                    herdrUnsupported = kind == SpatialMachineErrorKind.Unsupported,
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && activeHerdrStartReqByMachine[cleanId] == reqId) {
                            activeHerdrStartReqByMachine.remove(cleanId)
                            herdrStartJobByMachine.remove(cleanId)
                            if (state.value.machineManagement.byMachine[cleanId]?.herdrStarting == true) {
                                updateExistingMachineLocked(cleanId) { it.copy(herdrStarting = false) }
                            }
                        }
                    }
                }
            }
            herdrStartJobByMachine[cleanId] = created
            created
        }
        jobToStart.start()
    }

    private fun launcherConfigKey(launcher: AgentLauncher): AgentLauncher =
        launcher.copy(health = null)

    fun loadLaunchers(
        machineId: String,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (!matchesExpectedOwner(machine, expectedManagerOwner)) return
            val cur = state.value.machineManagement.forMachine(cleanId)
            if (!forceRefresh && (cur.launchersLoading || cur.launchersLoaded)) return
            if (isDemoLocked()) {
                val demoList = SpatialMachineManagementModel.demoLaunchers(machine, demoStringsProvider())
                val prevByName = cur.launchers.associateBy { it.name }
                val unchangedNames = demoList.mapNotNullTo(HashSet(demoList.size)) { next ->
                    val prev = prevByName[next.name]
                    if (prev != null && launcherConfigKey(prev) == launcherConfigKey(next)) next.name else null
                }
                updateMachineLocked(cleanId) {
                    it.copy(
                        launchers = demoList,
                        launchersLoaded = true,
                        launchersLoading = false,
                        launchersError = null,
                        launchersFailed = false,
                        quotaByLauncher = it.quotaByLauncher.filterKeys { name -> name in unchangedNames },
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            val expectedOwner = SpatialMachineManagementModel.normalizeManagerOwner(machine.manager)
            launchersJobByMachine.remove(cleanId)?.cancel()
            val reqId = ++nextRequestId
            activeLaunchersReqByMachine[cleanId] = reqId
            updateMachineLocked(cleanId) {
                it.copy(launchersLoading = true, launchersError = null, launchersFailed = false)
            }
            val created = scope.createLazyTrackedJob {
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        val latest = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            activeLaunchersReqByMachine[cleanId] == reqId &&
                            latest != null &&
                            SpatialMachineManagementModel.normalizeManagerOwner(latest.manager) == expectedOwner
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.launchers(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        val latest = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            activeLaunchersReqByMachine[cleanId] != reqId ||
                            latest == null ||
                            SpatialMachineManagementModel.normalizeManagerOwner(latest.manager) != expectedOwner
                        ) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { list ->
                            val prevByName = state.value.machineManagement.forMachine(cleanId).launchers.associateBy { it.name }
                            val unchangedNames = list.mapNotNullTo(HashSet(list.size)) { next ->
                                val prev = prevByName[next.name]
                                if (prev != null && launcherConfigKey(prev) == launcherConfigKey(next)) next.name else null
                            }
                            val staleQuotaKeys = LinkedHashSet<Pair<String, String>>().apply {
                                quotaJobByKey.keys.filterTo(this) { it.first == cleanId && it.second !in unchangedNames }
                                activeQuotaReqByKey.keys.filterTo(this) { it.first == cleanId && it.second !in unchangedNames }
                                activeQuotaOwnersByKey.keys.filterTo(this) { it.first == cleanId && it.second !in unchangedNames }
                            }
                            for (key in staleQuotaKeys) {
                                quotaJobByKey.remove(key)?.cancel()
                                activeQuotaReqByKey.remove(key)
                                activeQuotaOwnersByKey.remove(key)
                            }
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    launchers = list,
                                    launchersLoaded = true,
                                    launchersLoading = false,
                                    launchersError = null,
                                    launchersFailed = false,
                                    quotaByLauncher = it.quotaByLauncher.filterKeys { name -> name in unchangedNames },
                                )
                            }
                        }.onFailure { failure ->
                            val (_, detail) = SpatialMachineManagementModel.classifyFailure(failure)
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    launchersLoading = false,
                                    launchersError = detail,
                                    launchersFailed = true,
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && activeLaunchersReqByMachine[cleanId] == reqId) {
                            activeLaunchersReqByMachine.remove(cleanId)
                            launchersJobByMachine.remove(cleanId)
                            if (state.value.machineManagement.byMachine[cleanId]?.launchersLoading == true) {
                                updateExistingMachineLocked(cleanId) { it.copy(launchersLoading = false) }
                            }
                        }
                    }
                }
            }
            launchersJobByMachine[cleanId] = created
            created
        }
        jobToStart.start()
    }

    fun loadLauncherQuota(
        machineId: String,
        launcherName: String,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) {
        val cleanId = machineId.trim()
        val cleanName = launcherName.trim()
        if (cleanId.isEmpty() || cleanName.isEmpty()) return
        val key = cleanId to cleanName
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (!matchesExpectedOwner(machine, expectedManagerOwner)) return
            val expectedOwner = SpatialMachineManagementModel.normalizeManagerOwner(machine.manager)
            val detail = state.value.machineManagement.forMachine(cleanId)
            val targetLauncher = detail.launchers.firstOrNull { it.name == cleanName }
            if (!detail.launchersLoaded || targetLauncher == null) return
            val expectedLauncherConfig = launcherConfigKey(targetLauncher)
            val existing = detail.quotaByLauncher[cleanName]
            if (!forceRefresh && existing?.loading == true) return
            if (isDemoLocked()) {
                val answer = SpatialMachineManagementModel.demoLauncherQuota(cleanId, cleanName, demoStringsProvider())
                updateMachineLocked(cleanId) { cur ->
                    cur.copy(
                        quotaByLauncher = cur.quotaByLauncher + (
                            cleanName to SpatialLauncherQuotaState(
                                loading = false,
                                answer = answer,
                                error = null,
                                failed = false,
                            )
                            ),
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            val admittedOwnersById = state.value.deduplicatedMachines.associateTo(HashMap()) { row ->
                row.id to SpatialMachineManagementModel.normalizeManagerOwner(row.manager)
            }
            quotaJobByKey.remove(key)?.cancel()
            val reqId = ++nextRequestId
            activeQuotaReqByKey[key] = reqId
            activeQuotaOwnersByKey[key] = admittedOwnersById
            updateMachineLocked(cleanId) { cur ->
                val prev = cur.quotaByLauncher[cleanName] ?: SpatialLauncherQuotaState()
                cur.copy(
                    quotaByLauncher = cur.quotaByLauncher + (cleanName to prev.copy(loading = true, error = null, failed = false)),
                )
            }
            val created = scope.createLazyTrackedJob {
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        val latest = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            activeQuotaReqByKey[key] == reqId &&
                            latest != null &&
                            SpatialMachineManagementModel.normalizeManagerOwner(latest.manager) == expectedOwner &&
                            state.value.machineManagement.forMachine(cleanId).let { d ->
                                d.launchersLoaded &&
                                    d.launchers.firstOrNull { it.name == cleanName }?.let(::launcherConfigKey) == expectedLauncherConfig
                            }
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.launcherQuota(cleanId, cleanName, refresh = forceRefresh) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        val latest = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            activeQuotaReqByKey[key] != reqId ||
                            latest == null ||
                            SpatialMachineManagementModel.normalizeManagerOwner(latest.manager) != expectedOwner
                        ) {
                            return@createLazyTrackedJob
                        }
                        val currentDetail = state.value.machineManagement.forMachine(cleanId)
                        if (!currentDetail.launchersLoaded ||
                            currentDetail.launchers.firstOrNull { it.name == cleanName }?.let(::launcherConfigKey) != expectedLauncherConfig
                        ) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { answer ->
                            val liveById = state.value.deduplicatedMachines.associateBy { it.id }
                            val continuousOwnersById = activeQuotaOwnersByKey[key]
                            val responderId = answer.machine?.trim()?.takeIf(String::isNotEmpty)
                            var responderOwner: String? = null
                            var responderTracked = false
                            if (responderId != null) {
                                val liveResponder = liveById[responderId]
                                val currentResponderOwner = liveResponder?.let {
                                    SpatialMachineManagementModel.normalizeManagerOwner(it.manager)
                                }
                                // Require continuous request-time ownership evidence (no intermediate disappearance/reassignment).
                                if (liveResponder == null ||
                                    continuousOwnersById == null ||
                                    responderId !in continuousOwnersById ||
                                    currentResponderOwner != continuousOwnersById[responderId]
                                ) {
                                    return@createLazyTrackedJob
                                }
                                responderOwner = currentResponderOwner
                                responderTracked = true
                            }
                            val answerErr = SpatialMachineManagementModel.redactErrorText(answer.error)
                            val isErrorOnly = answer.quota == null && !answer.unsupported
                            updateMachineLocked(cleanId) { cur ->
                                val prev = cur.quotaByLauncher[cleanName]
                                val keepCachedOnError = isErrorOnly && prev?.answer?.quota != null
                                val nextQuotaState = if (keepCachedOnError) {
                                    SpatialLauncherQuotaState(
                                        loading = false,
                                        answer = prev.answer,
                                        responderMachineId = prev.responderMachineId,
                                        responderManagerOwner = prev.responderManagerOwner,
                                        responderTracked = prev.responderTracked,
                                        error = answerErr,
                                        failed = true,
                                    )
                                } else {
                                    SpatialLauncherQuotaState(
                                        loading = false,
                                        answer = answer,
                                        responderMachineId = responderId,
                                        responderManagerOwner = responderOwner,
                                        responderTracked = responderTracked,
                                        error = if (answer.unsupported) null else answerErr,
                                        failed = isErrorOnly,
                                    )
                                }
                                cur.copy(quotaByLauncher = cur.quotaByLauncher + (cleanName to nextQuotaState))
                            }
                        }.onFailure { failure ->
                            val (_, detailErr) = SpatialMachineManagementModel.classifyFailure(failure, treat404AsNotFound = false)
                            updateMachineLocked(cleanId) { cur ->
                                val prev = cur.quotaByLauncher[cleanName]
                                val preservedQuotaAnswer = prev?.answer?.takeIf { it.quota != null }
                                cur.copy(
                                    quotaByLauncher = cur.quotaByLauncher + (
                                        cleanName to SpatialLauncherQuotaState(
                                            loading = false,
                                            answer = preservedQuotaAnswer,
                                            responderMachineId = if (preservedQuotaAnswer != null) prev.responderMachineId else null,
                                            responderManagerOwner = if (preservedQuotaAnswer != null) prev.responderManagerOwner else null,
                                            responderTracked = preservedQuotaAnswer != null && prev.responderTracked,
                                            error = detailErr,
                                            failed = true,
                                        )
                                        ),
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && activeQuotaReqByKey[key] == reqId) {
                            activeQuotaReqByKey.remove(key)
                            quotaJobByKey.remove(key)
                            activeQuotaOwnersByKey.remove(key)
                            val row = state.value.machineManagement.byMachine[cleanId]
                            val q = row?.quotaByLauncher?.get(cleanName)
                            if (q?.loading == true) {
                                updateExistingMachineLocked(cleanId) { cur ->
                                    val latest = cur.quotaByLauncher[cleanName] ?: return@updateExistingMachineLocked cur
                                    cur.copy(quotaByLauncher = cur.quotaByLauncher + (cleanName to latest.copy(loading = false)))
                                }
                            }
                        }
                    }
                }
            }
            quotaJobByKey[key] = created
            created
        }
        jobToStart.start()
    }

    // ---- Hub-wide Gateway Quotas ----

    fun toggleGatewayQuotas(expectedHubGen: Long? = null) {
        var shouldLoad = false
        var loadHubGen = 0L
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isRevokedOrUnpairedLiveLocked()) return
            loadHubGen = hubGen
            val cur = state.value.machineManagement.gatewayQuotas
            val nextExpanded = !cur.expanded
            state.update {
                it.copy(
                    machineManagement = it.machineManagement.copy(
                        gatewayQuotas = cur.copy(expanded = nextExpanded),
                    ),
                )
            }
            shouldLoad = nextExpanded && !cur.loaded && !cur.loading && !cur.unsupported
        }
        if (shouldLoad) {
            refreshGatewayQuotas(forceRefresh = false, expectedHubGen = loadHubGen)
        }
    }

    fun refreshGatewayQuotas(
        forceRefresh: Boolean = true,
        expectedHubGen: Long? = null,
    ) {
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val cur = state.value.machineManagement.gatewayQuotas
            if (!forceRefresh && (cur.loading || cur.loaded)) return
            if (isDemoLocked()) {
                val demoGateways = SpatialMachineManagementModel.demoGatewayQuotas(
                    state.value.deduplicatedMachines,
                    demoStringsProvider(),
                )
                state.update {
                    it.copy(
                        machineManagement = it.machineManagement.copy(
                            gatewayQuotas = it.machineManagement.gatewayQuotas.copy(
                                loading = false,
                                loaded = true,
                                unsupported = false,
                                gateways = demoGateways,
                                error = null,
                                failed = false,
                            ),
                        ),
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            gatewayQuotasJob?.cancel(); gatewayQuotasJob = null
            val reqId = ++nextRequestId
            activeGatewayQuotasReqId = reqId
            val admittedGatewayOwners = state.value.deduplicatedMachines.associate { row ->
                row.id to SpatialMachineManagementModel.normalizeManagerOwner(row.manager)
            }
            activeGatewayQuotasOwners = admittedGatewayOwners
            state.update {
                it.copy(
                    machineManagement = it.machineManagement.copy(
                        gatewayQuotas = it.machineManagement.gatewayQuotas.copy(
                            loading = true,
                            unsupported = false,
                            error = null,
                            failed = false,
                        ),
                    ),
                )
            }
            val created = scope.createLazyTrackedJob {
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        isLiveAuthorityValidLocked(hubGen, conn) && activeGatewayQuotasReqId == reqId
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.gatewayQuotas() }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (!isLiveAuthorityValidLocked(hubGen, conn) || activeGatewayQuotasReqId != reqId) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { answers ->
                            val liveById = state.value.deduplicatedMachines.associateBy { it.id }
                            // Require positive request-time ownership evidence for machine-specific answers so
                            // pre-hydration requests cannot be misattributed after subsequent reassignment; preserve hub-wide answers.
                            val filteredAnswers = answers.filter { ans ->
                                val mid = ans.machine?.trim()
                                if (mid.isNullOrEmpty()) {
                                    true
                                } else {
                                    val live = liveById[mid]
                                    live != null &&
                                        mid in admittedGatewayOwners &&
                                        SpatialMachineManagementModel.normalizeManagerOwner(live.manager) == admittedGatewayOwners[mid]
                                }
                            }
                            cachedGatewayQuotasOwners = filteredAnswers.mapNotNull { ans ->
                                val mid = ans.machine?.trim()?.takeIf(String::isNotEmpty) ?: return@mapNotNull null
                                mid to admittedGatewayOwners[mid]
                            }.toMap()
                            val droppedUnverified = filteredAnswers.size != answers.size
                            gatewayQuotasHadFilteredMachines = droppedUnverified
                            val cacheableLoaded = !droppedUnverified
                            state.update {
                                it.copy(
                                    machineManagement = it.machineManagement.copy(
                                        gatewayQuotas = it.machineManagement.gatewayQuotas.copy(
                                            loading = false,
                                            loaded = cacheableLoaded,
                                            unsupported = false,
                                            gateways = filteredAnswers,
                                            error = null,
                                            failed = false,
                                        ),
                                    ),
                                )
                            }
                        }.onFailure { failure ->
                            val unsupported = SpatialMachineManagementModel.isUnsupportedRoute(failure)
                            if (unsupported) {
                                cachedGatewayQuotasOwners = emptyMap()
                                gatewayQuotasHadFilteredMachines = false
                            }
                            val (_, detail) = SpatialMachineManagementModel.classifyFailure(failure, treat404AsNotFound = false)
                            state.update {
                                it.copy(
                                    machineManagement = it.machineManagement.copy(
                                        gatewayQuotas = it.machineManagement.gatewayQuotas.copy(
                                            loading = false,
                                            loaded = if (unsupported) false else it.machineManagement.gatewayQuotas.loaded,
                                            unsupported = unsupported,
                                            gateways = if (unsupported) emptyList() else it.machineManagement.gatewayQuotas.gateways,
                                            error = if (unsupported) null else detail,
                                            failed = !unsupported,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && activeGatewayQuotasReqId == reqId) {
                            activeGatewayQuotasReqId = null
                            gatewayQuotasJob = null
                            activeGatewayQuotasOwners = emptyMap()
                            if (state.value.machineManagement.gatewayQuotas.loading) {
                                state.update {
                                    it.copy(
                                        machineManagement = it.machineManagement.copy(
                                            gatewayQuotas = it.machineManagement.gatewayQuotas.copy(loading = false),
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            }
            gatewayQuotasJob = created
            created
        }
        jobToStart.start()
    }

    // ---- Lifecycle Actions: Reconnect, Deploy, Rename, 2-Step Remove ----

    fun reconnectMachine(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (!matchesExpectedOwner(machine, expectedManagerOwner)) return
            val expectedOwner = SpatialMachineManagementModel.normalizeManagerOwner(machine.manager)
            val cur = state.value.machineManagement.forMachine(cleanId)
            if (cur.reconnecting || cur.removing) return
            if (isDemoLocked()) {
                val wasOffline = !machine.online
                if (wasOffline) {
                    demoHerdrByMachine.remove(cleanId)
                }
                state.update { current ->
                    val nextMachines = current.machines.map { row ->
                        if (row.id == cleanId) row.copy(online = true, error = null) else row
                    }
                    onReconcileMachinesLocked(current, nextMachines)
                }
                val demoReconnectedFb = newFeedbackLocked(
                    noticeKind = SpatialMachineNoticeKind.Reconnected,
                    owner = SpatialMachineFeedbackOwner.Reconnect,
                )
                updateMachineLocked(cleanId) {
                    if (wasOffline) {
                        it.withOwnerFeedback(SpatialMachineFeedbackOwner.Reconnect, demoReconnectedFb).copy(
                            reconnecting = false,
                            reconnectObservedOffline = false,
                            herdr = null,
                            herdrUnsupported = false,
                            herdrError = null,
                            herdrFailed = false,
                            launchers = emptyList(),
                            launchersLoaded = false,
                            launchersError = null,
                            launchersFailed = false,
                            quotaByLauncher = emptyMap(),
                            runtimeReloadGen = it.runtimeReloadGen + 1L,
                            observedOnline = true,
                        )
                    } else {
                        it.withOwnerFeedback(SpatialMachineFeedbackOwner.Reconnect, demoReconnectedFb).copy(
                            reconnecting = false,
                            reconnectObservedOffline = false,
                            observedOnline = true,
                        )
                    }
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            reconnectJobByMachine.remove(cleanId)?.cancel()
            val reqId = ++nextRequestId
            activeReconnectReqByMachine[cleanId] = reqId
            updateMachineLocked(cleanId) {
                // Preserve independent deploy retry bookkeeping and feedback across concurrent reconnect initiation.
                it.withOwnerFeedback(SpatialMachineFeedbackOwner.Reconnect, null).copy(
                    reconnecting = true,
                    reconnectObservedOffline = false,
                    reconnectDispatchRosterSeq = 0L,
                )
            }
            val created = scope.createLazyTrackedJob {
                var succeeded = false
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        val latest = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        val ok = isLiveAuthorityValidLocked(hubGen, conn) &&
                            activeReconnectReqByMachine[cleanId] == reqId &&
                            latest != null &&
                            SpatialMachineManagementModel.normalizeManagerOwner(latest.manager) == expectedOwner &&
                            !state.value.machineManagement.forMachine(cleanId).removing
                        if (ok) {
                            // Fence pre-dispatch HTTP machine snapshots so an older offline snapshot
                            // finishing after dispatch cannot manufacture post-dispatch reconnect evidence.
                            advanceMachinesRosterAuthoritySeqLocked()
                            val dispatchRosterSeq = currentMachinesRosterAuthoritySeqLocked()
                            dispatchedReconnectMachines.add(cleanId)
                            val startedOffline = !latest.online
                            updateExistingMachineLocked(cleanId) {
                                it.copy(
                                    reconnectObservedOffline = startedOffline,
                                    reconnectDispatchRosterSeq = dispatchRosterSeq,
                                )
                            }
                        }
                        ok
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.reconnect(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        val latestMachine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            activeReconnectReqByMachine[cleanId] != reqId ||
                            latestMachine == null ||
                            SpatialMachineManagementModel.normalizeManagerOwner(latestMachine.manager) != expectedOwner
                        ) {
                            return@createLazyTrackedJob
                        }
                        dispatchedReconnectMachines.remove(cleanId)
                        res.onSuccess {
                            succeeded = true
                            val recFeedbackToken = ++feedbackSeq
                            updateMachineLocked(cleanId) {
                                // Require post-dispatch offline->online roster evidence before claiming Reconnected
                                // so reconnecting an already-online computer never reports success from pre-request state.
                                val confirmedRecovered = latestMachine.online && it.reconnectObservedOffline
                                val notice = if (confirmedRecovered) {
                                    SpatialMachineNoticeKind.Reconnected
                                } else {
                                    SpatialMachineNoticeKind.Reconnecting
                                }
                                val nextFb = SpatialMachineFeedback(
                                    noticeKind = notice,
                                    owner = SpatialMachineFeedbackOwner.Reconnect,
                                    token = recFeedbackToken,
                                )
                                it.withOwnerFeedback(SpatialMachineFeedbackOwner.Reconnect, nextFb).copy(
                                    reconnecting = false,
                                    reconnectObservedOffline = if (confirmedRecovered) false else it.reconnectObservedOffline,
                                    reconnectDispatchRosterSeq = if (confirmedRecovered) 0L else it.reconnectDispatchRosterSeq,
                                )
                            }
                        }.onFailure { failure ->
                            val (kind, detail) = SpatialMachineManagementModel.classifyFailure(failure)
                            val errFb = newFeedbackLocked(
                                errorKind = kind,
                                detail = detail,
                                owner = SpatialMachineFeedbackOwner.Reconnect,
                            )
                            updateMachineLocked(cleanId) {
                                it.withOwnerFeedback(SpatialMachineFeedbackOwner.Reconnect, errFb).copy(
                                    reconnecting = false,
                                    reconnectObservedOffline = false,
                                    reconnectDispatchRosterSeq = 0L,
                                )
                            }
                        }
                    }
                    if (succeeded && synchronized(hubStorageLock) { isLiveAuthorityValidLocked(hubGen, conn) }) {
                        onMachinesChanged(hubGen)
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && activeReconnectReqByMachine[cleanId] == reqId) {
                            activeReconnectReqByMachine.remove(cleanId)
                            reconnectJobByMachine.remove(cleanId)
                            dispatchedReconnectMachines.remove(cleanId)
                            if (state.value.machineManagement.byMachine[cleanId]?.reconnecting == true) {
                                updateExistingMachineLocked(cleanId) { it.copy(reconnecting = false) }
                            }
                        }
                    }
                }
            }
            reconnectJobByMachine[cleanId] = created
            created
        }
        jobToStart.start()
    }

    fun deployMachine(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (!matchesExpectedOwner(machine, expectedManagerOwner)) return
            val cur = state.value.machineManagement.forMachine(cleanId)
            if (cur.removing || !SpatialMachineManagementModel.canTriggerDeploy(machine, cur.deploying)) return
            if (isDemoLocked()) {
                state.update { current ->
                    val nextMachines = current.machines.map { row ->
                        if (row.id == cleanId) row.copy(deploying = false, deployError = null) else row
                    }
                    onReconcileMachinesLocked(current, nextMachines)
                }
                val demoDeployFb = newFeedbackLocked(
                    noticeKind = SpatialMachineNoticeKind.DeployCompleted,
                    owner = SpatialMachineFeedbackOwner.Deploy,
                )
                updateMachineLocked(cleanId) {
                    it.withOwnerFeedback(SpatialMachineFeedbackOwner.Deploy, demoDeployFb).copy(
                        deploying = false,
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            val expectedOwner = SpatialMachineManagementModel.normalizeManagerOwner(machine.manager)
            deployJobByMachine.remove(cleanId)?.cancel()
            val reqId = ++nextRequestId
            activeDeployReqByMachine[cleanId] = reqId
            updateMachineLocked(cleanId) {
                it.withOwnerFeedback(SpatialMachineFeedbackOwner.Deploy, null).copy(
                    deploying = true,
                    deployObservedActive = false,
                    deployObservedCompleted = false,
                    deployAmbiguousFailure = false,
                    deployBaselineError = null,
                )
            }
            val created = scope.createLazyTrackedJob {
                var succeeded = false
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        val latestMachine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        val ok = isLiveAuthorityValidLocked(hubGen, conn) &&
                            activeDeployReqByMachine[cleanId] == reqId &&
                            latestMachine != null &&
                            SpatialMachineManagementModel.normalizeManagerOwner(latestMachine.manager) == expectedOwner &&
                            !latestMachine.deploying &&
                            latestMachine.canDeploy != false &&
                            !state.value.machineManagement.forMachine(cleanId).removing
                        if (ok) {
                            val priorError = latestMachine.deployError?.takeIf(String::isNotBlank)
                            dispatchedDeployMachines.add(cleanId)
                            updateExistingMachineLocked(cleanId) {
                                it.copy(
                                    deployObservedActive = false,
                                    deployObservedCompleted = false,
                                    deployAmbiguousFailure = false,
                                    deployBaselineError = priorError,
                                )
                            }
                        }
                        ok
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.deploy(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        val latestMachine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            activeDeployReqByMachine[cleanId] != reqId ||
                            latestMachine == null ||
                            SpatialMachineManagementModel.normalizeManagerOwner(latestMachine.manager) != expectedOwner
                        ) {
                            return@createLazyTrackedJob
                        }
                        dispatchedDeployMachines.remove(cleanId)
                        res.onSuccess {
                            succeeded = true
                            val deployFeedbackToken = ++feedbackSeq
                            updateMachineLocked(cleanId) {
                                val alreadyFailed = isNewDeployFailure(latestMachine, it)
                                val observedActive = it.deployObservedActive || latestMachine.deploying
                                val completedDuringRequest = !alreadyFailed && !latestMachine.deploying && it.deployObservedCompleted
                                val nextDeployFb = when {
                                    alreadyFailed -> null
                                    completedDuringRequest -> SpatialMachineFeedback(
                                        noticeKind = SpatialMachineNoticeKind.DeployCompleted,
                                        owner = SpatialMachineFeedbackOwner.Deploy,
                                        token = deployFeedbackToken,
                                    )
                                    else -> SpatialMachineFeedback(
                                        noticeKind = SpatialMachineNoticeKind.DeployStarted,
                                        owner = SpatialMachineFeedbackOwner.Deploy,
                                        token = deployFeedbackToken,
                                    )
                                }
                                it.withOwnerFeedback(SpatialMachineFeedbackOwner.Deploy, nextDeployFb).copy(
                                    deploying = false,
                                    deployObservedActive = if (completedDuringRequest) false else observedActive,
                                    deployObservedCompleted = false,
                                    deployAmbiguousFailure = false,
                                    deployBaselineError = if (alreadyFailed || completedDuringRequest || observedActive) null else it.deployBaselineError,
                                )
                            }
                        }.onFailure { failure ->
                            val (kind, detail) = SpatialMachineManagementModel.classifyFailure(failure)
                            val ambiguousTransport = (failure as? HubFailure)?.kind in setOf(
                                HubError.Timeout,
                                HubError.NoNetwork,
                                HubError.Unreachable,
                                HubError.ConnectionRefused,
                                HubError.Transport,
                            )
                            val deployFeedbackToken = ++feedbackSeq
                            updateMachineLocked(cleanId) {
                                val alreadyFailedOnHub = isNewDeployFailure(latestMachine, it)
                                if (ambiguousTransport) {
                                    when {
                                        alreadyFailedOnHub -> it.withOwnerFeedback(SpatialMachineFeedbackOwner.Deploy, null).copy(
                                            deploying = false,
                                            deployObservedActive = false,
                                            deployObservedCompleted = false,
                                            deployAmbiguousFailure = false,
                                            deployBaselineError = null,
                                        )
                                        latestMachine.deploying -> it.withOwnerFeedback(
                                            SpatialMachineFeedbackOwner.Deploy,
                                            SpatialMachineFeedback(
                                                noticeKind = SpatialMachineNoticeKind.DeployStarted,
                                                owner = SpatialMachineFeedbackOwner.Deploy,
                                                token = deployFeedbackToken,
                                            ),
                                        ).copy(
                                            deploying = false,
                                            deployObservedActive = true,
                                            deployObservedCompleted = false,
                                            deployAmbiguousFailure = false,
                                            deployBaselineError = null,
                                        )
                                        it.deployObservedCompleted -> it.withOwnerFeedback(
                                            SpatialMachineFeedbackOwner.Deploy,
                                            SpatialMachineFeedback(
                                                noticeKind = SpatialMachineNoticeKind.DeployCompleted,
                                                owner = SpatialMachineFeedbackOwner.Deploy,
                                                token = deployFeedbackToken,
                                            ),
                                        ).copy(
                                            deploying = false,
                                            deployObservedActive = false,
                                            deployObservedCompleted = false,
                                            deployAmbiguousFailure = false,
                                            deployBaselineError = null,
                                        )
                                        else -> it.withOwnerFeedback(
                                            SpatialMachineFeedbackOwner.Deploy,
                                            SpatialMachineFeedback(
                                                errorKind = kind,
                                                detail = detail,
                                                owner = SpatialMachineFeedbackOwner.Deploy,
                                                token = deployFeedbackToken,
                                            ),
                                        ).copy(
                                            deploying = false,
                                            deployAmbiguousFailure = true,
                                        )
                                    }
                                } else {
                                    it.withOwnerFeedback(
                                        SpatialMachineFeedbackOwner.Deploy,
                                        SpatialMachineFeedback(
                                            errorKind = kind,
                                            detail = detail,
                                            owner = SpatialMachineFeedbackOwner.Deploy,
                                            token = deployFeedbackToken,
                                        ),
                                    ).copy(
                                        deploying = false,
                                        deployObservedActive = false,
                                        deployObservedCompleted = false,
                                        deployAmbiguousFailure = false,
                                        deployBaselineError = null,
                                    )
                                }
                            }
                        }
                    }
                    if (succeeded && synchronized(hubStorageLock) { isLiveAuthorityValidLocked(hubGen, conn) }) {
                        onMachinesChanged(hubGen)
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && activeDeployReqByMachine[cleanId] == reqId) {
                            activeDeployReqByMachine.remove(cleanId)
                            deployJobByMachine.remove(cleanId)
                            dispatchedDeployMachines.remove(cleanId)
                            if (state.value.machineManagement.byMachine[cleanId]?.deploying == true) {
                                updateExistingMachineLocked(cleanId) { it.copy(deploying = false) }
                            }
                        }
                    }
                }
            }
            deployJobByMachine[cleanId] = created
            created
        }
        jobToStart.start()
    }

    fun openRename(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isRevokedOrUnpairedLiveLocked()) return
            if (!SpatialMachineManagementModel.canRename(isDemoLocked(), currentHubFeaturesLocked())) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (!matchesExpectedOwner(machine, expectedManagerOwner)) return
            if (state.value.machineManagement.renameDraft?.saving == true) return
            if (state.value.machineManagement.forMachine(cleanId).removing) return
            if (state.value.machineManagement.removePrompt != null && state.value.machineManagement.removePrompt?.removing != true) {
                removeConfirmSeq++
            }
            val token = ++renameDraftSeq
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(
                        renameDraft = SpatialMachineRenameDraft(
                            machineId = cleanId,
                            draftName = machine.name,
                            managerOwner = SpatialMachineManagementModel.normalizeManagerOwner(machine.manager),
                            draftToken = token,
                        ),
                        removePrompt = if (current.machineManagement.removePrompt?.removing == true) {
                            current.machineManagement.removePrompt
                        } else {
                            null
                        },
                    ),
                )
            }
        }
    }

    fun updateRenameDraft(
        machineId: String,
        draftName: String,
        expectedDraftToken: Long? = null,
        expectedHubGen: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isRevokedOrUnpairedLiveLocked()) return
            val cur = state.value.machineManagement.renameDraft ?: return
            if (cur.machineId != machineId || cur.saving) return
            if (expectedDraftToken != null && cur.draftToken != expectedDraftToken) return
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(
                        renameDraft = cur.copy(
                            draftName = draftName,
                            errorKind = null,
                            errorDetail = null,
                        ),
                    ),
                )
            }
        }
    }

    fun closeRename(
        expectedDraftToken: Long? = null,
        expectedHubGen: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val cur = state.value.machineManagement.renameDraft ?: return
            if (cur.saving) return
            if (expectedDraftToken != null && cur.draftToken != expectedDraftToken) return
            renameDraftSeq++
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(renameDraft = null),
                )
            }
        }
    }

    fun submitRename(
        machineId: String,
        overrideName: String? = null,
        expectedDraftToken: Long? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val isDemo = isDemoLocked()
            if (!isDemo && isRevokedOrUnpairedLiveLocked()) return
            if (!SpatialMachineManagementModel.canRename(isDemo, currentHubFeaturesLocked())) return
            val curDraft = state.value.machineManagement.renameDraft
            if (curDraft == null || curDraft.machineId != cleanId || curDraft.saving) return
            if (expectedDraftToken != null && curDraft.draftToken != expectedDraftToken) return
            val activeDraftToken = curDraft.draftToken
            if (state.value.machineManagement.forMachine(cleanId).removing) return
            val targetMachine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            val expectedOwner = SpatialMachineManagementModel.normalizeManagerOwner(targetMachine.manager)
            if (curDraft.managerOwner != expectedOwner) {
                state.update { current ->
                    current.copy(machineManagement = current.machineManagement.copy(renameDraft = null))
                }
                return
            }
            val rawInput = overrideName ?: curDraft.draftName
            val validated = SpatialMachineManagementModel.validateRenameInput(rawInput)
            if (validated !is SpatialMachineRenameValidation.Valid) {
                state.update { current ->
                    current.copy(
                        machineManagement = current.machineManagement.copy(
                            renameDraft = curDraft.copy(
                                draftName = rawInput,
                                errorKind = SpatialMachineErrorKind.InvalidName,
                                errorDetail = null,
                            ),
                        ),
                    )
                }
                return
            }
            val normalizedName = validated.normalizedName
            if (isDemo) {
                advanceMachinesRosterAuthoritySeqLocked()
                val renamedFb = newFeedbackLocked(
                    noticeKind = SpatialMachineNoticeKind.Renamed,
                    owner = SpatialMachineFeedbackOwner.Rename,
                )
                state.update { current ->
                    val mm = current.machineManagement
                    val prev = detailRowForLocked(current, cleanId)
                    val nextMachines = current.machines.map { row ->
                        if (row.id == cleanId) row.copy(name = normalizedName) else row
                    }
                    val reconciled = onReconcileMachinesLocked(current, nextMachines)
                    reconciled.copy(
                        machineManagement = mm.copy(
                            renameDraft = null,
                            byMachine = mm.byMachine + (
                                cleanId to prev.withOwnerFeedback(SpatialMachineFeedbackOwner.Rename, renamedFb)
                                ),
                        ),
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            val startRosterAuthoritySeq = currentMachinesRosterAuthoritySeqLocked()
            renameJob?.cancel(); renameJob = null
            val reqId = ++nextRequestId
            activeRenameReqId = reqId
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(
                        renameDraft = curDraft.copy(
                            draftName = normalizedName,
                            saving = true,
                            errorKind = null,
                            errorDetail = null,
                        ),
                    ),
                )
            }
            val created = scope.createLazyTrackedJob {
                var succeeded = false
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        val draft = state.value.machineManagement.renameDraft
                        val latest = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            SpatialMachineManagementModel.canRename(isDemo = false, hubFeatures = currentHubFeaturesLocked()) &&
                            activeRenameReqId == reqId &&
                            draft != null &&
                            draft.machineId == cleanId &&
                            draft.draftToken == activeDraftToken &&
                            draft.managerOwner == expectedOwner &&
                            draft.saving &&
                            !state.value.machineManagement.forMachine(cleanId).removing &&
                            latest != null &&
                            SpatialMachineManagementModel.normalizeManagerOwner(latest.manager) == expectedOwner
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.rename(cleanId, normalizedName) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        val latest = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            activeRenameReqId != reqId ||
                            latest == null ||
                            SpatialMachineManagementModel.normalizeManagerOwner(latest.manager) != expectedOwner
                        ) {
                            return@createLazyTrackedJob
                        }
                        if (!SpatialMachineManagementModel.canRename(isDemo = false, hubFeatures = currentHubFeaturesLocked())) {
                            state.update { current ->
                                current.copy(
                                    machineManagement = current.machineManagement.copy(
                                        renameDraft = current.machineManagement.renameDraft?.takeUnless { it.machineId == cleanId },
                                    ),
                                )
                            }
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { serverName ->
                            succeeded = true
                            val canOptimisticallyApply = currentMachinesRosterAuthoritySeqLocked() == startRosterAuthoritySeq
                            if (canOptimisticallyApply) {
                                advanceMachinesRosterAuthoritySeqLocked()
                            }
                            val renamedFb = newFeedbackLocked(
                                noticeKind = SpatialMachineNoticeKind.Renamed,
                                owner = SpatialMachineFeedbackOwner.Rename,
                            )
                            state.update { current ->
                                val mm = current.machineManagement
                                val prev = detailRowForLocked(current, cleanId)
                                val base = if (canOptimisticallyApply) {
                                    val nextMachines = current.machines.map { row ->
                                        if (row.id == cleanId) row.copy(name = serverName) else row
                                    }
                                    onReconcileMachinesLocked(current, nextMachines)
                                } else {
                                    current
                                }
                                base.copy(
                                    machineManagement = mm.copy(
                                        renameDraft = null,
                                        byMachine = mm.byMachine + (
                                            cleanId to prev.withOwnerFeedback(SpatialMachineFeedbackOwner.Rename, renamedFb)
                                            ),
                                    ),
                                )
                            }
                        }.onFailure { failure ->
                            val (kind, detail) = SpatialMachineManagementModel.classifyFailure(failure)
                            state.update { current ->
                                val draft = current.machineManagement.renameDraft
                                current.copy(
                                    machineManagement = current.machineManagement.copy(
                                        renameDraft = draft?.takeIf { it.machineId == cleanId }?.copy(
                                            saving = false,
                                            errorKind = kind,
                                            errorDetail = detail,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                    if (succeeded && synchronized(hubStorageLock) { isLiveAuthorityValidLocked(hubGen, conn) }) {
                        onMachinesChanged(hubGen)
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && activeRenameReqId == reqId) {
                            activeRenameReqId = null
                            renameJob = null
                            val draft = state.value.machineManagement.renameDraft
                            if (draft?.machineId == cleanId && draft.saving) {
                                state.update { current ->
                                    current.copy(
                                        machineManagement = current.machineManagement.copy(
                                            renameDraft = draft.copy(saving = false),
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            }
            renameJob = created
            created
        }
        jobToStart.start()
    }

    fun openRemoveConfirm(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedManagerOwner: String? = SpatialMachineManagementModel.UNSPECIFIED_MANAGER_OWNER,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val isDemo = isDemoLocked()
            val conn = activeLiveConnectionLocked()
            if (!isDemo && !isLiveDestructiveAuthorityValidLocked(hubGen, conn, expectedSocketGen = null)) return
            if (!SpatialMachineManagementModel.canRemove(isDemo, currentHubFeaturesLocked())) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (!matchesExpectedOwner(machine, expectedManagerOwner)) return
            if (state.value.machineManagement.removePrompt?.removing == true) return
            if (state.value.machineManagement.forMachine(cleanId).removing) return
            if (state.value.machineManagement.renameDraft?.let { it.machineId == cleanId && it.saving } == true) return
            val socketGen = if (isDemo) null else currentLiveSocketGenerationLocked()
            val token = ++removeConfirmSeq
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(
                        removePrompt = SpatialMachineRemovePrompt(
                            machineId = cleanId,
                            displayName = machine.displayName,
                            managerOwner = SpatialMachineManagementModel.normalizeManagerOwner(machine.manager),
                            confirmToken = token,
                            socketGeneration = socketGen,
                        ),
                        renameDraft = if (current.machineManagement.renameDraft?.saving == true) {
                            current.machineManagement.renameDraft
                        } else {
                            null
                        },
                    ),
                )
            }
        }
    }

    fun closeRemoveConfirm(
        expectedConfirmToken: Long? = null,
        expectedHubGen: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val cur = state.value.machineManagement.removePrompt ?: return
            if (cur.removing) return
            if (expectedConfirmToken != null && cur.confirmToken != expectedConfirmToken) return
            removeConfirmSeq++
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(removePrompt = null),
                )
            }
        }
    }

    fun confirmRemove(
        machineId: String,
        expectedConfirmToken: Long,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val isDemo = isDemoLocked()
            val conn = activeLiveConnectionLocked()
            val prompt = state.value.machineManagement.removePrompt
            if (prompt == null || prompt.machineId != cleanId || prompt.confirmToken != expectedConfirmToken || prompt.removing) {
                return
            }
            if (!isDemo && !isLiveDestructiveAuthorityValidLocked(hubGen, conn, expectedSocketGen = prompt.socketGeneration)) {
                removeConfirmSeq++
                state.update { current ->
                    current.copy(
                        machineManagement = current.machineManagement.copy(
                            liveRemovalAuthorized = false,
                            removePrompt = null,
                        ),
                    )
                }
                return
            }
            if (!SpatialMachineManagementModel.canRemove(isDemo, currentHubFeaturesLocked())) return
            if (state.value.machineManagement.renameDraft?.let { it.machineId == cleanId && it.saving } == true) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (!matchesRemoveTarget(machine, prompt)) {
                removeConfirmSeq++
                state.update { current ->
                    current.copy(machineManagement = current.machineManagement.copy(removePrompt = null))
                }
                return
            }
            if (isDemo) {
                val restartRequired = machine.id in demoRestartRequiredMachines ||
                    machine.id.equals("studio", ignoreCase = true) ||
                    machine.id.equals("mac-studio", ignoreCase = true) ||
                    (state.value.deduplicatedMachines.size > 1 && state.value.deduplicatedMachines.firstOrNull()?.id == cleanId)
                applyRemoveSuccessLocked(
                    machineId = cleanId,
                    expectedOwner = prompt.managerOwner,
                    restartRequired = restartRequired,
                    evictLocally = true,
                )
                return
            }
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            removeJob?.cancel(); removeJob = null
            val reqId = ++nextRequestId
            activeRemoveReqId = reqId
            state.update { current ->
                val mm = current.machineManagement
                val prev = detailRowForLocked(current, cleanId)
                current.copy(
                    machineManagement = mm.copy(
                        removePrompt = prompt.copy(removing = true, errorKind = null, errorDetail = null),
                        byMachine = mm.byMachine + (
                            cleanId to prev.withOwnerFeedback(SpatialMachineFeedbackOwner.Remove, null).copy(removing = true)
                            ),
                    ),
                )
            }
            val created = scope.createLazyTrackedJob {
                var succeeded = false
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        val activePrompt = state.value.machineManagement.removePrompt
                        val ok = isLiveDestructiveAuthorityValidLocked(
                            hubGen = hubGen,
                            conn = conn,
                            expectedSocketGen = prompt.socketGeneration,
                        ) &&
                            SpatialMachineManagementModel.canRemove(isDemo = false, hubFeatures = currentHubFeaturesLocked()) &&
                            activeRemoveReqId == reqId &&
                            activePrompt != null &&
                            activePrompt.machineId == cleanId &&
                            activePrompt.confirmToken == expectedConfirmToken &&
                            activePrompt.socketGeneration == prompt.socketGeneration &&
                            activePrompt.removing &&
                            state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                                ?.let { matchesRemoveTarget(it, activePrompt) } == true
                        if (ok) {
                            dispatchedRemoveTarget = cleanId to prompt.managerOwner
                        }
                        ok
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.remove(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (!isLiveAuthorityValidLocked(hubGen, conn) || activeRemoveReqId != reqId) {
                            return@createLazyTrackedJob
                        }
                        dispatchedRemoveTarget = null
                        if (!SpatialMachineManagementModel.canRemove(isDemo = false, hubFeatures = currentHubFeaturesLocked())) {
                            removeConfirmSeq++
                            state.update { current ->
                                val mm = current.machineManagement
                                val nextBy = if (cleanId in mm.byMachine) {
                                    mm.byMachine + (cleanId to mm.byMachine.getValue(cleanId).copy(removing = false))
                                } else {
                                    mm.byMachine
                                }
                                current.copy(
                                    machineManagement = mm.copy(
                                        removePrompt = mm.removePrompt?.takeUnless { it.machineId == cleanId },
                                        byMachine = nextBy,
                                    ),
                                )
                            }
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { removeResult ->
                            succeeded = true
                            // Defer live destructive local eviction until authoritative roster confirmation:
                            // federated member_restart removals return restartRequired=false while keeping the computer listed.
                            applyRemoveSuccessLocked(
                                machineId = cleanId,
                                expectedOwner = prompt.managerOwner,
                                restartRequired = removeResult.restartRequired,
                                evictLocally = false,
                            )
                        }.onFailure { failure ->
                            val (kind, detail) = SpatialMachineManagementModel.classifyFailure(failure)
                            state.update { current ->
                                val mm = current.machineManagement
                                val nextBy = if (cleanId in mm.byMachine) {
                                    mm.byMachine + (cleanId to mm.byMachine.getValue(cleanId).copy(removing = false))
                                } else {
                                    mm.byMachine
                                }
                                current.copy(
                                    machineManagement = mm.copy(
                                        removePrompt = mm.removePrompt?.takeIf { it.machineId == cleanId }?.copy(
                                            removing = false,
                                            errorKind = kind,
                                            errorDetail = detail,
                                        ),
                                        byMachine = nextBy,
                                    ),
                                )
                            }
                        }
                    }
                    if (succeeded && synchronized(hubStorageLock) { isLiveAuthorityValidLocked(hubGen, conn) }) {
                        onMachinesChanged(hubGen)
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && activeRemoveReqId == reqId) {
                            activeRemoveReqId = null
                            removeJob = null
                            dispatchedRemoveTarget = null
                            val curMm = state.value.machineManagement
                            val needPromptReset = curMm.removePrompt?.machineId == cleanId && curMm.removePrompt.removing
                            val needRowReset = curMm.byMachine[cleanId]?.removing == true
                            if (needPromptReset || needRowReset) {
                                state.update { current ->
                                    val mm = current.machineManagement
                                    val nextBy = if (needRowReset && cleanId in mm.byMachine) {
                                        mm.byMachine + (cleanId to mm.byMachine.getValue(cleanId).copy(removing = false))
                                    } else {
                                        mm.byMachine
                                    }
                                    current.copy(
                                        machineManagement = mm.copy(
                                            removePrompt = if (needPromptReset) mm.removePrompt?.copy(removing = false) else mm.removePrompt,
                                            byMachine = nextBy,
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            }
            removeJob = created
            created
        }
        jobToStart.start()
    }

    private fun applyRemoveSuccessLocked(
        machineId: String,
        expectedOwner: String?,
        restartRequired: Boolean,
        evictLocally: Boolean,
    ) {
        removeConfirmSeq++
        if (restartRequired) {
            pendingRemovalNoticeTargets.remove(machineId)
            if (state.value.deduplicatedMachines.none { it.id == machineId }) {
                val restartGlobalFb = newFeedbackLocked(
                    noticeKind = SpatialMachineNoticeKind.RemovedRestartRequired,
                    owner = SpatialMachineFeedbackOwner.Remove,
                )
                state.update { current ->
                    val mm = current.machineManagement
                    current.copy(
                        machineManagement = mm.copy(
                            removePrompt = mm.removePrompt?.takeUnless { it.machineId == machineId },
                            globalFeedback = restartGlobalFb,
                        ),
                    )
                }
                return
            }
            // Keep the persistent restart warning exclusively in `restartRequired = true` (rendered as its own
            // dedicated non-dismissible card banner) rather than duplicating it into the dismissible feedback slot,
            // so it can never mask older preserved independent notices (such as `Reconnected`).
            state.update { current ->
                val mm = current.machineManagement
                val prev = detailRowForLocked(current, machineId)
                current.copy(
                    machineManagement = mm.copy(
                        removePrompt = null,
                        byMachine = mm.byMachine + (
                            machineId to prev.withOwnerFeedback(SpatialMachineFeedbackOwner.Remove, null).copy(
                                removing = false,
                                restartRequired = true,
                            )
                            ),
                    ),
                )
            }
        } else if (evictLocally) {
            pendingRemovalNoticeTargets.remove(machineId)
            advanceMachinesRosterAuthoritySeqLocked()
            cancelJobsForMachineLocked(machineId)
            if (state.value.machineManagement.renameDraft?.machineId == machineId) {
                renameJob?.cancel(); renameJob = null; activeRenameReqId = null
            }
            val removedFb = newFeedbackLocked(
                noticeKind = SpatialMachineNoticeKind.Removed,
                owner = SpatialMachineFeedbackOwner.Remove,
            )
            state.update { current ->
                val mm = current.machineManagement
                val base = onReconcileMachinesLocked(current, current.machines.filterNot { it.id == machineId })
                val clearSelection = base.selectedMachineFilterId == machineId
                base.copy(
                    selectedMachineFilterId = if (clearSelection) null else base.selectedMachineFilterId,
                    machineManagement = mm.copy(
                        removePrompt = mm.removePrompt?.takeUnless { it.machineId == machineId },
                        renameDraft = mm.renameDraft?.takeUnless { it.machineId == machineId },
                        byMachine = mm.byMachine - machineId,
                        globalFeedback = removedFb,
                    ),
                )
            }
        } else {
            // Live mode: clear pending removal prompt & busy state and publish an accurate pending
            // notice bound to owner identity while waiting for authoritative roster confirmation.
            pendingRemovalNoticeTargets[machineId] = expectedOwner
            val pendingFb = newFeedbackLocked(
                noticeKind = SpatialMachineNoticeKind.RemovalRequested,
                owner = SpatialMachineFeedbackOwner.Remove,
            )
            state.update { current ->
                val mm = current.machineManagement
                val nextBy = if (machineId in mm.byMachine) {
                    mm.byMachine + (machineId to mm.byMachine.getValue(machineId).copy(removing = false))
                } else {
                    mm.byMachine
                }
                current.copy(
                    machineManagement = mm.copy(
                        removePrompt = mm.removePrompt?.takeUnless { it.machineId == machineId },
                        byMachine = nextBy,
                        globalFeedback = pendingFb,
                    ),
                )
            }
        }
    }

    fun dismissMachineFeedback(
        machineId: String,
        expectedFeedbackToken: Long? = null,
        expectedHubGen: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val cur = state.value.machineManagement.byMachine[machineId] ?: return
            val activeFb = cur.feedback ?: return
            if (expectedFeedbackToken != null && activeFb.token != expectedFeedbackToken) return
            val dismissedOwner = activeFb.owner
            val clearDeployTracking = dismissedOwner == SpatialMachineFeedbackOwner.Deploy &&
                !cur.deploying &&
                machineId !in dispatchedDeployMachines
            val clearReconnectTracking = dismissedOwner == SpatialMachineFeedbackOwner.Reconnect &&
                !cur.reconnecting &&
                machineId !in dispatchedReconnectMachines
            updateExistingMachineLocked(machineId) {
                it.withOwnerFeedback(dismissedOwner, null).copy(
                    deployAmbiguousFailure = if (clearDeployTracking) false else it.deployAmbiguousFailure,
                    deployBaselineError = if (clearDeployTracking) null else it.deployBaselineError,
                    reconnectObservedOffline = if (clearReconnectTracking) false else it.reconnectObservedOffline,
                    reconnectDispatchRosterSeq = if (clearReconnectTracking) 0L else it.reconnectDispatchRosterSeq,
                )
            }
        }
    }

    fun dismissGlobalFeedback(
        expectedFeedbackToken: Long? = null,
        expectedHubGen: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val curGlobal = state.value.machineManagement.globalFeedback ?: return
            if (expectedFeedbackToken != null && curGlobal.token != expectedFeedbackToken) return
            pendingRemovalNoticeTargets.clear()
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(globalFeedback = null),
                )
            }
        }
    }
}
