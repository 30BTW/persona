package persona.spacepro.state

import java.time.Instant
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.Hello
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionEvent
import persona.core.contracts.InteractionReansweredEvent
import persona.core.contracts.InteractionResolvedEvent
import persona.core.contracts.ItemsEvent
import persona.core.contracts.MachinesEvent
import persona.core.contracts.MessageSendStateEvent
import persona.core.contracts.NotifyEvent
import persona.core.contracts.Pong
import persona.core.contracts.SavedPromptsEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsEvent
import persona.core.contracts.StarredMessagesEvent
import persona.core.contracts.TerminalControlEvent
import persona.core.contracts.TerminalEvent
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TerminalTransport
import persona.core.hub.HubTerminalTransport
import persona.core.hub.HttpInboxAssistantTransport
import persona.core.hub.HttpMessageTransport
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.ui.PopupDecision
import persona.spacepro.ui.SpatialPopupCardRouter

/**
 * Dispatches hub [ServerEvent] frames into [SpatialUiState] and coordinates coalesced live-snapshot
 * and parity refreshes under `runtime.hubStorageLock` while respecting hub generation fencing.
 */
internal class SpatialServerEventDispatcher(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val onApplyTerminalEvent: (TerminalEvent, Long?) -> Unit,
    private val onApplyTerminalControlEvent: (TerminalControlEvent, Long?) -> Unit,
    private val onEventStreamHello: (Hello, Long?) -> Unit,
    private val onEventStreamHelloDeliveredLocked: (Hello, Long, OkHttpHubConnection?) -> Unit = { _, _, _ -> },
    private val onValidatedEventStreamSocketGenLocked: (Long, OkHttpHubConnection) -> Long? = { _, conn ->
        conn.currentHello.value?.generation
    },
    private val onEventStreamPong: (String?, Long?) -> Unit,
    private val onEnsureTerminalPreview: (SessionKey, Long?, Boolean) -> Unit,
    private val onRefreshLiveSnapshot: suspend (
        hubGen: Long,
        connection: OkHttpHubConnection,
        hubScope: HubScope,
        childScope: CoroutineScope,
        chatTransport: ChatTransport,
        messageTransport: HttpMessageTransport,
        terminalTransport: TerminalTransport,
        inboxTransport: HttpInboxAssistantTransport,
    ) -> Unit,
    private val onRefreshHubParity: (hubGen: Long, connection: OkHttpHubConnection, childScope: CoroutineScope) -> Unit,
    private val onActiveAssistantChanged: () -> Unit,
    private val onSavedPromptsEvent: (manager: String?, hubGen: Long) -> Unit,
    private val onStarredMessagesEvent: (manager: String?, hubGen: Long) -> Unit,
    private val onHubUpdateEvent: (update: persona.core.contracts.api.HubUpdateStatus, redacted: Boolean, hubGen: Long) -> Unit,
    private val onManagersEvent: (hubGen: Long) -> Unit = {},
    private val onExtensionOperationEvent: (event: persona.core.contracts.ExtensionOperationEvent, hubGen: Long) -> Unit = { _, _ -> },
    private val onPrepareMachinesManagementReconcileLocked: (
        hubGen: Long,
        current: SpatialUiState,
        machines: List<persona.core.contracts.Machine>,
        eventSocketGen: Long?,
        prebuiltIndex: SpatialMachineIndexHolder,
    ) -> ((SpatialUiState) -> SpatialUiState) = { _, _, _, _, _ -> { st -> st } },
    private val onReconcileSessionsLocked: (incoming: List<Session>, complete: Boolean, machineId: String?) -> List<SessionKey>,
    private val onReconcileModelsAfterSessionsMergedLocked: (incoming: List<Session>, removedKeys: List<SessionKey>) -> Unit = { _, _ -> },
    private val onVisibilityChanged: () -> Unit,
    private val onLiveSessionActivity: (hubGen: Long) -> Unit,
    private val onMessageDeliveredOrKeptLocked: (SessionKey, String) -> Unit,
    private val onFindPromotedStubTerminalsLocked: (previousSessions: List<Session>) -> List<SessionKey>,
    private val onCloseSubwindowIfInspecting: (expectedHubGen: Long, sessionKey: SessionKey) -> Unit,
    private val onCancelItemsAutoRetryLocked: (SessionKey) -> Unit,
    private val onCancelPagingForSessionLocked: (SessionKey) -> Unit = {},
    private val onReconcileEchoedItemsLocked: (SessionKey, List<persona.core.contracts.Item>) -> Unit,
    private val onUpdatePendingInteraction: (
        interactionId: String,
        replacement: Interaction?,
        expectedHubGen: Long,
        expectedHubScope: HubScope,
        chatTransport: ChatTransport?,
        childScope: CoroutineScope,
        reloadResolvedSession: Boolean,
    ) -> Unit,
    /** Notified for every generation-current `NotifyEvent` (the event is never silently dropped). */
    private val onNotifyEvent: ((NotifyEvent, Long) -> Unit)? = null,
    /** Optional observer of the resident popup router's decisions. */
    private val onPopupDecision: ((PopupDecision, Long) -> Unit)? = null,
    /** Resident spatial popup state machine fed by interactions and hub `NotifyEvent` frames. */
    internal val popupRouter: SpatialPopupCardRouter = SpatialPopupCardRouter(),
    private val nowMillis: () -> Long = { System.currentTimeMillis() },
) {
    private var eventCollectorJob: Job? = null
    private var wsSnapshotRefreshJob: Job? = null
    private var wsParityRefreshJob: Job? = null

    /**
     * Caller MUST hold `runtime.hubStorageLock`. Cancels coalesced refresh jobs and the event collector
     * in exact teardown order (`wsSnapshotRefreshJob -> wsParityRefreshJob -> eventCollectorJob`).
     */
    fun cancelForTeardownLocked() {
        wsSnapshotRefreshJob?.cancel()
        wsSnapshotRefreshJob = null
        wsParityRefreshJob?.cancel()
        wsParityRefreshJob = null
        eventCollectorJob?.cancel()
        eventCollectorJob = null
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun attachHubCollectorsLocked(
        connection: HubConnection,
        hubGen: Long,
        activeScope: CoroutineScope,
        chatTransport: ChatTransport,
        hubScope: HubScope,
    ) {
        eventCollectorJob?.cancel()
        // UNDISPATCHED registers the SharedFlow subscriber synchronously BEFORE connection.connect() runs,
        // guaranteeing Socket 1's initial Hello frame is never missed on fast loopback links.
        eventCollectorJob = activeScope.launch(start = CoroutineStart.UNDISPATCHED) {
            connection.events.collect { event ->
                if (!runtime.isCurrentHubGen(hubGen)) return@collect
                applyServerEvent(
                    event = event,
                    hubGen = hubGen,
                    hubScope = hubScope,
                    chatTransport = chatTransport,
                    activeScope = activeScope,
                    liveConnection = connection as? OkHttpHubConnection,
                )
            }
        }
    }

    @Volatile
    internal var liveConnectionStateOverrideForTest: ((OkHttpHubConnection) -> persona.core.contracts.api.ConnectionState)? = null

    fun applyServerEventForTest(
        event: ServerEvent,
        expectedHubGen: Long? = null,
        liveConnectionOverride: OkHttpHubConnection? = null,
    ) {
        val hubGen: Long
        val hubScope: HubScope
        val transport: ChatTransport?
        val activeScope: CoroutineScope
        val liveConn: OkHttpHubConnection?
        synchronized(runtime.hubStorageLock) {
            hubGen = expectedHubGen ?: runtime.lifecycleGen
            hubScope = runtime.activeHubScope ?: HubScope("test-hub", "gen-$hubGen")
            transport = runtime.activeChatTransport
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            liveConn = liveConnectionOverride ?: runtime.activeLiveConnection
        }
        applyServerEvent(
            event = event,
            hubGen = hubGen,
            hubScope = hubScope,
            chatTransport = transport,
            activeScope = activeScope,
            liveConnection = liveConn,
        )
    }

    private fun applyServerEvent(
        event: ServerEvent,
        hubGen: Long,
        hubScope: HubScope,
        chatTransport: ChatTransport?,
        activeScope: CoroutineScope,
        liveConnection: OkHttpHubConnection?,
    ) {
        if (!runtime.isCurrentHubGen(hubGen)) return
        when (event) {
            is MachinesEvent -> {
                // P2-08(R22): Build the immutable MachineIndex ONCE OFF-LOCK before entering `hubStorageLock`
                // and share it across Pairing, PortPreview, Management, Telemetry, and Remote Screen!
                val prebuiltMachineIndex = SpatialMachineIndexHolder.of(event.machines)
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return
                    val isRevokedLive = (state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState ==
                        persona.core.contracts.api.ConnectionState.Revoked
                    var validatedEventSocketGen: Long? = null
                    if (liveConnection != null) {
                        val liveConnState = liveConnectionStateOverrideForTest?.invoke(liveConnection) ?: liveConnection.state.value
                        if (runtime.activeLiveConnection !== liveConnection ||
                            liveConnState == persona.core.contracts.api.ConnectionState.Revoked ||
                            isRevokedLive
                        ) {
                            return
                        }
                        // P1-06: Capture validated FIFO Hello socket generation ONCE and pass it directly through
                        // reconciliation instead of re-reading live `currentHello` later!
                        validatedEventSocketGen = onValidatedEventStreamSocketGenLocked(hubGen, liveConnection) ?: return
                    } else if (runtime.activeDemoHub == null && isRevokedLive) {
                        return
                    }
                    val applyManagementReconcile = onPrepareMachinesManagementReconcileLocked(
                        hubGen,
                        state.value,
                        event.machines,
                        validatedEventSocketGen,
                        prebuiltMachineIndex,
                    )
                    // P2-02: Never drop the event AFTER preparation has already performed coordinator mutations;
                    // validatedEventSocketGen was captured once prior to preparation, so atomic state commit
                    // always matches internal coordinator state while stale-socket events still never gain
                    // newer-socket freshness authority.
                    runtime.machinesEventSeq += 1L
                    runtime.machinesRosterAuthoritySeq += 1L
                    state.update { current ->
                        // P1-03(R17) & P2-08(R22): Attach shared off-lock prebuilt machine index atomically!
                        val withMachines = runtime.reconcileMachinesForRemoteScreenLocked(
                            current = current,
                            machines = event.machines,
                            prebuiltIndex = prebuiltMachineIndex,
                        )
                        applyManagementReconcile(withMachines)
                    }
                }
            }
            is SessionsEvent -> {
                var assistantManagerChanged = false
                var confirmedRemovals: List<SessionKey> = emptyList()
                var promotedTerminalKeys: List<SessionKey> = emptyList()
                // P2-08(R24) & P2-06(R25): For oversized session events (existing, incoming, combined > 64,
                // or total port count > 64), build effective rows, merged session list, search-stub filtering,
                // assistant-session projection, discovered-ports index, and normalized provenance records
                // completely OFF-LOCK in a CAS loop!
                val isOversized = synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return
                    val curSessions = state.value.sessions
                    val curSize = curSessions.size
                    val incSize = event.sessions.size
                    if (curSize > SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT ||
                        incSize > SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT ||
                        (curSize + incSize) > SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT
                    ) {
                        true
                    } else {
                        // P2-09(R27): Count combined retained + incoming ports so 40 retained + 40 incoming
                        // ports take the off-lock worker path instead of publishing an empty holder!
                        var totalPorts = 0
                        for (s in curSessions) {
                            totalPorts += s.ports?.size ?: 0
                            if (totalPorts > SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_PORT_LIMIT) break
                        }
                        if (totalPorts <= SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_PORT_LIMIT) {
                            for (s in event.sessions) {
                                totalPorts += s.ports?.size ?: 0
                                if (totalPorts > SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_PORT_LIMIT) break
                            }
                        }
                        totalPorts > SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_PORT_LIMIT
                    }
                }
                if (isOversized) {
                    while (true) {
                        val snap = synchronized(runtime.hubStorageLock) {
                            if (runtime.lifecycleGen != hubGen) return
                            val cur = state.value
                            val overrides = if (runtime.activeDemoHub != null && runtime.demoSessionOverrides.isNotEmpty()) {
                                HashMap(runtime.demoSessionOverrides)
                            } else {
                                emptyMap()
                            }
                            val stubs = if (runtime.searchOpenedSessions.isNotEmpty()) {
                                LinkedHashMap(runtime.searchOpenedSessions)
                            } else {
                                emptyMap()
                            }
                            val (obsMgr, obsEpoch, invalidated) = runtime.snapshotDefaultOwnershipForSessionsEventLocked()
                            val explicitInv = runtime.defaultManagerDiscovery != null && invalidated
                            Triple(
                                Triple(cur.sessions, cur.agentLifecycle.pendingRemovals, overrides),
                                stubs,
                                Triple(obsMgr, obsEpoch, invalidated to explicitInv),
                            )
                        }
                        val snapSessions = snap.first.first
                        val snapRemovals = snap.first.second
                        val snapOverrides = snap.first.third
                        val snapStubs = snap.second
                        val (obsMgr, obsEpoch, invPair) = snap.third
                        val effectiveSessions = if (snapOverrides.isNotEmpty()) {
                            val byKey = LinkedHashMap<SessionKey, Session>(event.sessions.size + snapOverrides.size)
                            for (row in event.sessions) byKey[row.key] = row
                            for ((key, row) in snapOverrides) {
                                if (key.machineId == event.machineId) {
                                    if (row.archived || row.deleted) byKey.remove(key) else byKey[key] = row
                                }
                            }
                            byKey.values.toList()
                        } else {
                            event.sessions
                        }
                        val others = snapSessions.filterNot { it.machineId == event.machineId }
                        val baseCombined = others + effectiveSessions
                        val incomingKeys = if (snapStubs.isNotEmpty()) {
                            effectiveSessions.mapTo(HashSet(effectiveSessions.size)) { it.key }
                        } else {
                            emptySet()
                        }
                        val combined = if (snapStubs.isEmpty()) {
                            baseCombined
                        } else {
                            val presentKeys = baseCombined.mapTo(HashSet(baseCombined.size)) { it.key }
                            val missingStubs = snapStubs.values.filter { it.key !in incomingKeys && it.key !in presentKeys }
                            if (missingStubs.isEmpty()) baseCombined else baseCombined + missingStubs
                        }
                        val builtPortsHolder = SpatialDiscoveredPortsHolder.of(combined, snapRemovals)
                        val builtAssistantSessions = SpatialUiProjectionMemo.buildAssistantSessions(combined)
                        val provenanceBatch = runtime.prepareSessionsProvenanceOffLock(
                            machineId = event.machineId,
                            effectiveSessions = effectiveSessions,
                            obsMgr = obsMgr,
                            obsEpoch = obsEpoch,
                            invalidated = invPair.first,
                            explicitInvalidated = invPair.second,
                        )
                        val committed = synchronized(runtime.hubStorageLock) {
                            if (runtime.lifecycleGen != hubGen) return
                            val cur = state.value
                            val (nowObsMgr, nowObsEpoch, nowInv) = runtime.snapshotDefaultOwnershipForSessionsEventLocked()
                            val nowExplicitInv = runtime.defaultManagerDiscovery != null && nowInv
                            val overridesUnchanged = (runtime.activeDemoHub == null || runtime.demoSessionOverrides.isEmpty()) == snapOverrides.isEmpty() &&
                                (snapOverrides.isEmpty() || runtime.demoSessionOverrides == snapOverrides)
                            val stubsUnchanged = runtime.searchOpenedSessions.size == snapStubs.size &&
                                (snapStubs.isEmpty() || runtime.searchOpenedSessions == snapStubs)
                            if (cur.sessions !== snapSessions ||
                                cur.agentLifecycle.pendingRemovals !== snapRemovals ||
                                !overridesUnchanged ||
                                !stubsUnchanged ||
                                nowObsMgr != obsMgr ||
                                nowObsEpoch != obsEpoch ||
                                nowInv != invPair.first ||
                                nowExplicitInv != invPair.second
                            ) {
                                false
                            } else {
                                val previousSessions = cur.sessions
                                runtime.commitPreparedSessionsProvenanceLocked(provenanceBatch)
                                val prevManager = SpatialServerEventProjection.normalizeManager(cur.activeAssistantSession?.manager)
                                confirmedRemovals = onReconcileSessionsLocked(effectiveSessions, false, event.machineId)
                                if (confirmedRemovals.isNotEmpty()) {
                                    confirmedRemovals.forEach { runtime.searchOpenedSessions.remove(it) }
                                }
                                if (incomingKeys.isNotEmpty()) {
                                    incomingKeys.forEach { runtime.searchOpenedSessions.remove(it) }
                                }
                                cur.projectionMemo.putAssistantSessions(combined, builtAssistantSessions)
                                state.update { current ->
                                    current.copy(
                                        sessionsMutationSeq = current.sessionsMutationSeq + 1L,
                                        sessions = combined,
                                        discoveredPortsHolder = builtPortsHolder,
                                    )
                                }
                                onReconcileModelsAfterSessionsMergedLocked(effectiveSessions, confirmedRemovals)
                                promotedTerminalKeys = onFindPromotedStubTerminalsLocked(previousSessions)
                                val nextManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                                assistantManagerChanged = prevManager != nextManager
                                true
                            }
                        }
                        if (committed) break
                    }
                } else {
                    synchronized(runtime.hubStorageLock) {
                        if (runtime.lifecycleGen != hubGen) return
                        val effectiveSessions = if (runtime.activeDemoHub != null && runtime.demoSessionOverrides.isNotEmpty()) {
                            val byKey = LinkedHashMap<SessionKey, Session>(event.sessions.size + runtime.demoSessionOverrides.size)
                            for (row in event.sessions) byKey[row.key] = row
                            for ((key, row) in runtime.demoSessionOverrides) {
                                if (key.machineId == event.machineId) {
                                    if (row.archived || row.deleted) byKey.remove(key) else byKey[key] = row
                                }
                            }
                            byKey.values.toList()
                        } else {
                            event.sessions
                        }
                        val previousSessions = state.value.sessions
                        runtime.recordSessionsEventLocked(event.machineId, effectiveSessions)
                        val prevManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                        confirmedRemovals = onReconcileSessionsLocked(effectiveSessions, false, event.machineId)
                        if (confirmedRemovals.isNotEmpty()) {
                            confirmedRemovals.forEach { runtime.searchOpenedSessions.remove(it) }
                        }
                        state.update { current ->
                            val combined = runtime.mergeMachineSessionsEventLocked(current.sessions, event.machineId, effectiveSessions)
                            val portsHolder = if (SpatialPortPreviewModel.isWithinSyncIndexBudget(combined)) {
                                SpatialDiscoveredPortsHolder.of(combined, current.agentLifecycle.pendingRemovals)
                            } else {
                                SpatialDiscoveredPortsHolder.Empty
                            }
                            current.copy(
                                sessionsMutationSeq = current.sessionsMutationSeq + 1L,
                                sessions = combined,
                                discoveredPortsHolder = portsHolder,
                            )
                        }
                        onReconcileModelsAfterSessionsMergedLocked(effectiveSessions, confirmedRemovals)
                        promotedTerminalKeys = onFindPromotedStubTerminalsLocked(previousSessions)
                        val nextManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                        assistantManagerChanged = prevManager != nextManager
                    }
                }
                confirmedRemovals.forEach { onCloseSubwindowIfInspecting(hubGen, it) }
                if (runtime.isCurrentHubGen(hubGen)) {
                    promotedTerminalKeys.forEach { key -> onEnsureTerminalPreview(key, hubGen, true) }
                }
                if (assistantManagerChanged) onActiveAssistantChanged()
                onVisibilityChanged()
                onLiveSessionActivity(hubGen)
            }
            is SessionRowEvent -> {
                var assistantManagerChanged = false
                var confirmedRemovals: List<SessionKey> = emptyList()
                var promotedTerminalKeys: List<SessionKey> = emptyList()
                var deferredPortsTarget: Pair<List<Session>, Set<SessionKey>>? = null
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return
                    val previousSessions = state.value.sessions
                    runtime.recordSessionRowEventLocked(event.session)
                    val prevManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                    runtime.searchOpenedSessions.remove(event.session.key)
                    state.update { current ->
                        val nextSessions = SpatialServerEventProjection.upsertSessionRow(current.sessions, event.session)
                        if (nextSessions === current.sessions) {
                            deferredPortsTarget = null
                            current
                        } else {
                            // P2-08(R22): Keep lock-held indexing strictly within the <= 64 budget;
                            // build oversized discovered-ports projections OFF-LOCK and revalidate!
                            val portsHolder = if (SpatialPortPreviewModel.isWithinSyncIndexBudget(nextSessions)) {
                                deferredPortsTarget = null
                                SpatialDiscoveredPortsHolder.of(nextSessions, current.agentLifecycle.pendingRemovals)
                            } else {
                                deferredPortsTarget = nextSessions to current.agentLifecycle.pendingRemovals
                                current.discoveredPortsHolder
                            }
                            current.copy(
                                sessionsMutationSeq = current.sessionsMutationSeq + 1L,
                                sessions = nextSessions,
                                discoveredPortsHolder = portsHolder,
                            )
                        }
                    }
                    confirmedRemovals = onReconcileSessionsLocked(listOf(event.session), false, null)
                    onReconcileModelsAfterSessionsMergedLocked(listOf(event.session), confirmedRemovals)
                    promotedTerminalKeys = onFindPromotedStubTerminalsLocked(previousSessions)
                    val nextManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                    assistantManagerChanged = prevManager != nextManager
                }
                deferredPortsTarget?.let { (targetSessions, targetRemovals) ->
                    val builtPortsHolder = SpatialDiscoveredPortsHolder.of(targetSessions, targetRemovals)
                    synchronized(runtime.hubStorageLock) {
                        if (runtime.lifecycleGen == hubGen) {
                            val current = state.value
                            if (current.sessions === targetSessions &&
                                current.agentLifecycle.pendingRemovals === targetRemovals
                            ) {
                                current.attachDiscoveredPortsIndex(builtPortsHolder)
                            }
                        }
                    }
                }
                confirmedRemovals.forEach { onCloseSubwindowIfInspecting(hubGen, it) }
                if (runtime.isCurrentHubGen(hubGen)) {
                    promotedTerminalKeys.forEach { key -> onEnsureTerminalPreview(key, hubGen, true) }
                }
                if (assistantManagerChanged) onActiveAssistantChanged()
                onVisibilityChanged()
                onLiveSessionActivity(hubGen)
            }
            is ItemsEvent -> {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return
                    val key = SessionKey(event.machineId, event.sessionId)
                    val authoritativeBacklog = event.backlog && !event.fallback
                    if (authoritativeBacklog) {
                        onCancelItemsAutoRetryLocked(key)
                    }
                    var epochChanged = false
                    state.update { current ->
                        if (authoritativeBacklog) {
                            val previousItems = current.itemsBySession[key].orEmpty()
                            val result = SpatialTranscriptPagingModel.applyLiveBacklogLoadState(
                                prev = current.itemsLoadBySession[key],
                                existingItems = previousItems,
                                event = event,
                            )
                            epochChanged = result.historyEpochChanged
                            val nextOptimistic = if (epochChanged) {
                                val removedEchoedIds = collectRemovedEchoedClientIds(previousItems, result.items)
                                pruneDeliveredOptimisticMessages(current.optimisticMessages, key, removedEchoedIds)
                            } else {
                                current.optimisticMessages
                            }
                            current.copy(
                                itemsBySession = current.itemsBySession + (key to result.items),
                                itemsLoadBySession = current.itemsLoadBySession + (key to result.loadState),
                                optimisticMessages = nextOptimistic,
                            )
                        } else {
                            val merged = SpatialParityCodecs.mergeSessionItems(current.itemsBySession[key].orEmpty(), event.items)
                            current.copy(
                                itemsBySession = current.itemsBySession + (key to merged),
                            )
                        }
                    }
                    if (epochChanged) {
                        onCancelPagingForSessionLocked(key)
                    }
                    onReconcileEchoedItemsLocked(key, event.items)
                }
                if (event.items.isNotEmpty()) onLiveSessionActivity(hubGen)
            }
            is MessageSendStateEvent -> synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != hubGen) return
                val normalized = event.state.trim().lowercase()
                if (event.clientMessageId.isNotBlank() && (normalized == "delivered" || normalized == "kept")) {
                    onMessageDeliveredOrKeptLocked(
                        SessionKey(event.machineId, event.sessionId),
                        event.clientMessageId,
                    )
                }
                state.update { current ->
                    val nextOptimistic = SpatialServerEventProjection.applyMessageSendState(current.optimisticMessages, event)
                    if (nextOptimistic === current.optimisticMessages) current
                    else current.copy(optimisticMessages = nextOptimistic)
                }
            }
            is TodoSendStateEvent -> {
                var shouldRefresh = false
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return
                    val (nextMutating, refresh) = SpatialServerEventProjection.applyTodoSendState(state.value.mutatingTodoIds, event)
                    shouldRefresh = refresh
                    if (nextMutating != state.value.mutatingTodoIds) {
                        state.update { it.copy(mutatingTodoIds = nextMutating) }
                    }
                }
                if (shouldRefresh && liveConnection != null) {
                    scheduleCoalescedParityRefresh(hubGen, liveConnection, activeScope)
                }
            }
            is InteractionEvent -> {
                val now = nowMillis()
                val decision = popupRouter.onInteractionEvent(
                    event.interaction,
                    nowMs = now,
                    suppression = popupSuppressionAt(now),
                )
                onPopupDecision?.invoke(decision, hubGen)
                onUpdatePendingInteraction(
                    event.interaction.id,
                    event.interaction,
                    hubGen,
                    hubScope,
                    chatTransport,
                    activeScope,
                    false,
                )
            }
            is InteractionResolvedEvent -> {
                popupRouter.onInteractionResolved(event.id, nowMs = nowMillis())
                onUpdatePendingInteraction(
                    event.id,
                    null,
                    hubGen,
                    hubScope,
                    chatTransport,
                    activeScope,
                    false,
                )
            }
            is InteractionReansweredEvent -> synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != hubGen) return
                runtime.recordInteractionReansweredLocked()
                state.update { current -> SpatialServerEventProjection.applyInteractionReanswered(current, event) }
            }
            is Hello -> {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen == hubGen) {
                        onEventStreamHelloDeliveredLocked(event, hubGen, liveConnection)
                    }
                }
                onEventStreamHello(event, hubGen)
            }
            is Pong -> onEventStreamPong(event.id, hubGen)
            is TerminalEvent -> onApplyTerminalEvent(event, hubGen)
            is TerminalControlEvent -> onApplyTerminalControlEvent(event, hubGen)
            is SavedPromptsEvent -> onSavedPromptsEvent(event.manager, hubGen)
            is StarredMessagesEvent -> onStarredMessagesEvent(event.manager, hubGen)
            is persona.core.contracts.HubUpdateEvent -> onHubUpdateEvent(event.update, event.redacted, hubGen)
            is NotifyEvent -> {
                val now = nowMillis()
                val decision = popupRouter.onNotifyEvent(
                    event = event,
                    nowMs = now,
                    pendingInteractions = state.value.pendingInteractions,
                    suppression = popupSuppressionAt(now),
                )
                onNotifyEvent?.invoke(event, hubGen)
                onPopupDecision?.invoke(decision, hubGen)
            }
            is persona.core.contracts.ManagersEvent -> onManagersEvent(hubGen)
            is persona.core.contracts.ExtensionOperationEvent -> onExtensionOperationEvent(event, hubGen)
            else -> {
                if (liveConnection == null) return
                when (SpatialServerEventProjection.classifyRefreshSignal(event)) {
                    ServerEventRefreshSignal.LiveSnapshot ->
                        scheduleCoalescedLiveSnapshotRefresh(hubGen, liveConnection, activeScope)
                    ServerEventRefreshSignal.HubParity ->
                        scheduleCoalescedParityRefresh(hubGen, liveConnection, activeScope)
                    ServerEventRefreshSignal.SavedPrompts ->
                        onSavedPromptsEvent(null, hubGen)
                    ServerEventRefreshSignal.StarredMessages ->
                        onStarredMessagesEvent(null, hubGen)
                    ServerEventRefreshSignal.None -> Unit
                }
            }
        }
    }

    private fun popupSuppressionAt(nowMs: Long): PopupSuppression =
        SpatialNotificationsCoordinator.popupSuppression(
            settings = state.value.serverSettings,
            now = Instant.ofEpochMilli(nowMs),
        )

    private fun scheduleCoalescedLiveSnapshotRefresh(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
    ) {
        synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return
            val chat = runtime.activeChatTransport ?: return
            val msg = runtime.activeMessageTransport as? HttpMessageTransport ?: return
            val inbox = runtime.activeInboxTransport as? HttpInboxAssistantTransport ?: return
            val terminal = runtime.activeTerminalTransport as? HubTerminalTransport ?: return
            val scopeObj = runtime.activeHubScope ?: return
            wsSnapshotRefreshJob?.cancel()
            wsSnapshotRefreshJob = childScope.launch {
                delay(WS_REFRESH_COALESCE_MS)
                onRefreshLiveSnapshot(
                    hubGen,
                    connection,
                    scopeObj,
                    childScope,
                    chat,
                    msg,
                    terminal,
                    inbox,
                )
            }
        }
    }

    private fun scheduleCoalescedParityRefresh(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
    ) {
        synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return
            wsParityRefreshJob?.cancel()
            wsParityRefreshJob = childScope.launch {
                delay(WS_REFRESH_COALESCE_MS)
                onRefreshHubParity(hubGen, connection, childScope)
            }
        }
    }

    companion object {
        private const val WS_REFRESH_COALESCE_MS = 250L
    }
}
