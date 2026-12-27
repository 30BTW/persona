package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.referentialEqualityPolicy
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.MetricRange
import persona.core.contracts.Session
import persona.spacepro.R
import persona.spacepro.state.GlanceLoad
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.SpatialComputerPairingModel
import persona.spacepro.state.SpatialMachineManagementModel
import persona.spacepro.state.SpatialPortPreviewModel
import persona.spacepro.state.SpatialUiState

@Composable
internal fun SpatialMachinesWorkbench(
    state: SpatialUiState,
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    onOpenComputerSessions: (machineId: String) -> Unit,
    onOpenRemoteScreen: (Machine) -> Unit,
    onStartQuickAgentOnMachine: (machineId: String) -> Unit,
    terminalPaneCallbacks: TerminalPaneCallbacks = TerminalPaneCallbacks(),
    worktreeCallbacks: WorktreeManagerCallbacks = WorktreeManagerCallbacks(),
    machineManagementCallbacks: MachineManagementCallbacks = MachineManagementCallbacks(),
    computerPairingCallbacks: ComputerPairingCallbacks = ComputerPairingCallbacks(),
    portPreviewCallbacks: PortPreviewCallbacks = PortPreviewCallbacks(),
    onLoadMachineHistory: (machineId: String, range: MetricRange, expectedHubGen: Long) -> Unit = { _, _, _ -> },
    onAttachHistoryTrend: (machineId: String) -> Long = { 0L },
    onDetachHistoryTrend: (machineId: String, consumerId: Long) -> Unit = { _, _ -> },
    onAttachMachinesWorkbench: () -> Long? = { null },
    onDetachMachinesWorkbench: (attachmentId: Long) -> Unit = {},
    modifier: Modifier = Modifier,
) {
    DisposableEffect(state.workspaceMode) {
        val attachmentId = onAttachMachinesWorkbench()
        onDispose {
            if (attachmentId != null) {
                onDetachMachinesWorkbench(attachmentId)
            }
        }
    }
    val palette = LocalSpatialPalette.current
    // P1-01(R24), P1-02(R25), P2-08(R25) & P2-06(R26): Defer ALL cold machine/session/interaction
    // projections inside `withContext(Dispatchers.Default)` when oversized so the UI thread never
    // builds a full machine index on a cold state!
    val machinesRefKey = WorkbenchRefIdentityKey(state.machines)
    val sessionsRefKey = WorkbenchRefIdentityKey(state.sessions)
    val interactionsRefKey = WorkbenchRefIdentityKey(state.pendingInteractions)
    val pendingRemovalsRefKey = WorkbenchRefIdentityKey(state.agentLifecycle.pendingRemovals)
    val pendingRenamesRefKey = WorkbenchRefIdentityKey(state.agentLifecycle.pendingRenames)
    val pinsRefKey = WorkbenchRefIdentityKey(state.agentLifecycle.pins.sessions)
    val machineLoadsRefKey = WorkbenchRefIdentityKey(state.hubParity.machineLoads)
    val incarnationRefKey = WorkbenchRefIdentityKey(state.computerPairing.pendingIncarnationById)
    val hubGen = state.computerPairing.hubGeneration
    val isOversizedWorkbench = state.machines.size > SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT ||
        state.sessions.size > SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT ||
        state.pendingInteractions.size > SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT
    var asyncCardsSnapshot by remember {
        mutableStateOf<AsyncMachineCardsSnapshot?>(null, referentialEqualityPolicy())
    }
    // P2-03(R33) & P2-03(R34): Track the most recently rendered projection across BOTH sync and async modes
    // (clearing stale async fallback when returning to sync) so repeated threshold crossings keep cards mounted!
    val lastRenderedCardsRef = remember { arrayOfNulls<AsyncMachineCardsSnapshot>(1) }
    val effectiveAsyncSnapshot = (asyncCardsSnapshot ?: lastRenderedCardsRef[0])?.takeIf { it.hubGen == hubGen }
    LaunchedEffect(
        machinesRefKey,
        sessionsRefKey,
        interactionsRefKey,
        pendingRemovalsRefKey,
        pendingRenamesRefKey,
        pinsRefKey,
        machineLoadsRefKey,
        incarnationRefKey,
        hubGen,
        isOversizedWorkbench,
    ) {
        if (isOversizedWorkbench) {
            val snapState = state
            val snapMachines = snapState.machines
            val snapSessions = snapState.sessions
            val snapInteractions = snapState.pendingInteractions
            val snapRemovals = snapState.agentLifecycle.pendingRemovals
            val snapRenames = snapState.agentLifecycle.pendingRenames
            val snapPins = snapState.agentLifecycle.pins.sessions
            val snapLoads = snapState.hubParity.machineLoads
            val snapIncarnations = snapState.computerPairing.pendingIncarnationById
            val built = withContext(Dispatchers.Default) {
                SpatialWorkbenchModel.buildMachineCards(
                    machines = snapState.deduplicatedMachines,
                    sessions = snapState.agentSessions,
                    parity = snapState.hubParity,
                    actionableCountBySession = snapState.actionableCountBySession,
                )
            }
            val builtSnap = AsyncMachineCardsSnapshot(
                machinesRef = snapMachines,
                sessionsRef = snapSessions,
                interactionsRef = snapInteractions,
                pendingRemovalsRef = snapRemovals,
                pendingRenamesRef = snapRenames,
                pinsRef = snapPins,
                machineLoadsRef = snapLoads,
                incarnationMapRef = snapIncarnations,
                hubGen = hubGen,
                cards = built,
            )
            lastRenderedCardsRef[0] = builtSnap
            asyncCardsSnapshot = builtSnap
        } else {
            asyncCardsSnapshot = null
        }
    }
    val cardsFresh = !isOversizedWorkbench || effectiveAsyncSnapshot?.let { snap ->
        snap.machinesRef === state.machines &&
            snap.sessionsRef === state.sessions &&
            snap.interactionsRef === state.pendingInteractions &&
            snap.pendingRemovalsRef === state.agentLifecycle.pendingRemovals &&
            snap.pendingRenamesRef === state.agentLifecycle.pendingRenames &&
            snap.pinsRef === state.agentLifecycle.pins.sessions &&
            snap.machineLoadsRef === state.hubParity.machineLoads &&
            snap.incarnationMapRef === state.computerPairing.pendingIncarnationById &&
            snap.hubGen == hubGen
    } == true
    val cards = if (isOversizedWorkbench) {
        effectiveAsyncSnapshot?.cards.orEmpty()
    } else {
        val syncBuilt = remember(
            machinesRefKey,
            sessionsRefKey,
            interactionsRefKey,
            pendingRemovalsRefKey,
            pendingRenamesRefKey,
            pinsRefKey,
            machineLoadsRefKey,
        ) {
            SpatialWorkbenchModel.buildMachineCards(
                machines = state.deduplicatedMachines,
                sessions = state.agentSessions,
                parity = state.hubParity,
                actionableCountBySession = state.actionableCountBySession,
            )
        }
        lastRenderedCardsRef[0] = AsyncMachineCardsSnapshot(
            machinesRef = state.machines,
            sessionsRef = state.sessions,
            interactionsRef = state.pendingInteractions,
            pendingRemovalsRef = state.agentLifecycle.pendingRemovals,
            pendingRenamesRef = state.agentLifecycle.pendingRenames,
            pinsRef = state.agentLifecycle.pins.sessions,
            machineLoadsRef = state.hubParity.machineLoads,
            incarnationMapRef = state.computerPairing.pendingIncarnationById,
            hubGen = hubGen,
            cards = syncBuilt,
        )
        syncBuilt
    }
    // P1-R3-08, P1-03, P1-05 & P1-04(R15) (R4): Consume the worker-built discovered-ports index in O(1);
    // use reference-identity effect keys (zero structural list equality in Compose!) and defer any cache
    // miss exceeding the strict fixed session+port budget to `Dispatchers.Default`!
    var portsWarmTick by remember { mutableIntStateOf(0) }
    val peekedPorts = if (portsWarmTick >= 0) state.peekDiscoveredPortsIndex() else null
    val needsAsyncPortsWarm = peekedPorts == null &&
        !SpatialPortPreviewModel.isWithinSyncIndexBudget(state.sessions)
    LaunchedEffect(
        WorkbenchRefIdentityKey(state.sessions),
        WorkbenchRefIdentityKey(state.agentLifecycle.pendingRemovals),
        needsAsyncPortsWarm,
    ) {
        if (needsAsyncPortsWarm) {
            withContext(Dispatchers.Default) {
                state.warmDiscoveredPortsIndex()
            }
            portsWarmTick += 1
        }
    }
    val discoveredPortsByMachine: Map<String, List<persona.core.contracts.ListeningPort>>
    val listedPortMapByMachine: Map<String, Map<Int, String?>>
    // P2-05(R21): Treat stale fallback projections during async index warming as presentation-only!
    val discoveredPortsInteractive: Boolean
    if (peekedPorts != null) {
        discoveredPortsByMachine = peekedPorts.byMachine
        listedPortMapByMachine = peekedPorts.listedPortMapByMachine
        discoveredPortsInteractive = true
    } else if (needsAsyncPortsWarm) {
        val fallback = state.lastKnownDiscoveredPortsIndex()
        discoveredPortsByMachine = fallback.byMachine
        listedPortMapByMachine = fallback.listedPortMapByMachine
        discoveredPortsInteractive = false
    } else {
        discoveredPortsByMachine = state.discoveredPortsByMachine
        listedPortMapByMachine = state.listedPortMapByMachine
        discoveredPortsInteractive = true
    }
    var expandedTerminalsMachineId by rememberSaveable { mutableStateOf<String?>(null) }
    var expandedWorktreesMachineId by rememberSaveable { mutableStateOf<String?>(null) }
    var expandedPortsMachineId by rememberSaveable(state.portPreview.hubGeneration) {
        mutableStateOf<String?>(null)
    }
    var expandedManagementMachineId by rememberSaveable(state.machineManagement.hubGeneration) {
        mutableStateOf<String?>(null)
    }
    val listState = rememberLazyListState()
    // P2-R3-02: Consume focus signals once and arbitrate preview vs pairing scrolls so workbench
    // remounts with retained state never replay historical scrolls or race competing effects.
    val previewFocusSeq = state.portPreview.focusRequestSeq
    val pairingPanelOpen = state.computerPairing.panelOpen
    val pairingSessionToken = state.computerPairing.sessionToken
    var lastConsumedPreviewFocusSeq by rememberSaveable(state.portPreview.hubGeneration) {
        mutableLongStateOf(previewFocusSeq)
    }
    var lastConsumedPairingToken by rememberSaveable(state.computerPairing.hubGeneration) {
        mutableLongStateOf(if (pairingPanelOpen) pairingSessionToken else -1L)
    }
    LaunchedEffect(previewFocusSeq, pairingPanelOpen, pairingSessionToken) {
        val newPreviewFocus = previewFocusSeq > lastConsumedPreviewFocusSeq && state.portPreview.activePreview != null
        val newPairingFocus = pairingPanelOpen && pairingSessionToken != lastConsumedPairingToken
        lastConsumedPreviewFocusSeq = previewFocusSeq
        if (pairingPanelOpen) {
            lastConsumedPairingToken = pairingSessionToken
        }
        when {
            newPairingFocus -> {
                val targetIndex = if (state.portPreview.activePreview != null) 1 else 0
                listState.animateScrollToItem(targetIndex)
            }
            newPreviewFocus -> {
                listState.animateScrollToItem(0)
            }
        }
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        WorkbenchActionToolbar(
            badge = badge,
            loading = loading,
            canOpenWeb = canOpenWeb,
            onRefresh = onRefresh,
            onOpenWebView = onOpenWebView,
        )

        SpatialGlobalMachineFeedbackBanner(
            feedback = state.machineManagement.globalFeedback,
            onDismiss = machineManagementCallbacks.onDismissGlobalFeedback,
        )

        LazyColumn(
            state = listState,
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(bottom = 140.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            if (state.portPreview.activePreview != null) {
                item(key = SpatialPortPreviewModel.ACTIVE_PREVIEW_DECK_LIST_KEY) {
                    SpatialActivePortPreviewDeck(
                        preview = state.portPreview.activePreview,
                        hubGeneration = state.portPreview.hubGeneration,
                        callbacks = portPreviewCallbacks,
                    )
                }
            }
            item(key = SpatialComputerPairingModel.ADD_COMPUTER_PANEL_LIST_KEY) {
                SpatialComputerPairingCard(
                    state = state,
                    callbacks = computerPairingCallbacks,
                )
            }
            item(key = SpatialMachineManagementModel.GATEWAY_QUOTAS_LIST_KEY) {
                SpatialGatewayQuotasSection(
                    quotas = state.machineManagement.gatewayQuotas,
                    enabled = SpatialMachineManagementModel.isManagementAvailable(state.workspaceMode),
                    onToggleExpanded = machineManagementCallbacks.onToggleGatewayQuotas,
                    onRefresh = machineManagementCallbacks.onRefreshGatewayQuotas,
                )
            }
            if (cards.isEmpty()) {
                item(key = SpatialMachineManagementModel.MACHINES_EMPTY_LIST_KEY) {
                    WorkbenchEmptyCard(message = stringResource(R.string.spacepro_machines_empty))
                }
            } else {
                items(cards, key = { SpatialMachineManagementModel.machineCardListKey(it.machine.id) }) { card ->
                val liveMachine = state.machineById[card.machine.id]
                val machine = if (cardsFresh && liveMachine != null) liveMachine else card.machine
                val cardActionsFresh = cardsFresh && liveMachine != null
    // P2-05(R27) & P2-02(R32): Preserve per-machine mounted drafts (e.g. terminal tab rename) across
    // unrelated roster or session updates whenever THIS computer's identity & incarnation match!
    val machineIdentityFresh = liveMachine != null && (!isOversizedWorkbench || effectiveAsyncSnapshot?.let { snap ->
        snap.hubGen == hubGen &&
            card.machine.id == liveMachine.id &&
            card.machine.manager == liveMachine.manager &&
            card.machine.pending == liveMachine.pending &&
            card.machine.online == liveMachine.online &&
            card.machine.name == liveMachine.name &&
            card.machine.displayName == liveMachine.displayName &&
            (!liveMachine.pending || snap.incarnationMapRef[liveMachine.id] == state.computerPairing.pendingIncarnationById[liveMachine.id])
    } == true)
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = if (machine.online) palette.cardSurface else palette.readingInset)
                        .padding(horizontal = 20.dp, vertical = 18.dp),
                    verticalArrangement = Arrangement.spacedBy(14.dp),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        StatusDot(
                            color = if (machine.online) palette.unreadDot else PicoTheme.colorScheme.labelQuaternary,
                            size = 11.dp,
                        )
                        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                            Text(
                                text = machine.displayName,
                                style = spatialSubtitleStyle(),
                                color = PicoTheme.colorScheme.labelPrimary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            // P2-05(R19): Never label a newly added never-connected pending computer as "Offline" (`onboarding.md:333`).
                            val statusLabel = stringResource(
                                when {
                                    machine.online -> R.string.spacepro_computer_online
                                    SpatialComputerPairingModel.isPendingNeverConnected(machine) ->
                                        R.string.spacepro_pair_computer_status_never_connected
                                    else -> R.string.spacepro_computer_offline
                                },
                            )
                            val detail = listOfNotNull(
                                statusLabel,
                                machine.os?.takeIf(String::isNotBlank),
                                stringResource(R.string.spacepro_machines_sessions_count, card.totalSessions).takeIf { card.totalSessions > 0 },
                            ).joinToString(" · ")
                            Text(
                                text = detail,
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        if (card.needsYouCount > 0) {
                            CountPill(count = card.needsYouCount, accent = palette.needsYouText)
                        }
                        if (card.workingCount > 0) {
                            CountPill(count = card.workingCount, accent = palette.workingText)
                        }
                    }

                    val metricsUnsupported = state.machineTelemetry.metricsUnsupported
                    val machineMetrics = if (metricsUnsupported) null else state.hubParity.machineMetrics[machine.id]
                    val machineHistory = if (metricsUnsupported) null else state.machineTelemetry.historyByMachine[machine.id]
                    if (machine.online && !metricsUnsupported && (card.cpuPercent != null || card.memoryPercent != null)) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            card.cpuPercent?.let { cpu ->
                                MachineMetricGauge(
                                    label = stringResource(R.string.spacepro_overview_cpu, "$cpu%"),
                                    percent = cpu,
                                    modifier = Modifier.weight(1f),
                                )
                            }
                            card.memoryPercent?.let { mem ->
                                MachineMetricGauge(
                                    label = stringResource(R.string.spacepro_overview_memory, "$mem%"),
                                    percent = mem,
                                    modifier = Modifier.weight(1f),
                                )
                            }
                        }
                    } else if (machine.online && machineMetrics == null) {
                        Text(
                            text = stringResource(
                                if (metricsUnsupported) R.string.spacepro_telemetry_history_unsupported
                                else R.string.spacepro_machines_no_metrics,
                            ),
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelTertiary,
                        )
                    }

                    if (cardActionsFresh && machine.online && (machineMetrics != null || machineHistory != null)) {
                        SpatialMachineTelemetryDetail(
                            machineId = machine.id,
                            metrics = machineMetrics,
                            history = machineHistory,
                            hubGeneration = state.machineTelemetry.hubGeneration,
                            onLoadHistory = onLoadMachineHistory,
                            onAttachHistoryTrend = onAttachHistoryTrend,
                            onDetachHistoryTrend = onDetachHistoryTrend,
                        )
                    }

                    val terminalsExpanded = expandedTerminalsMachineId == machine.id
                    val worktreesExpanded = expandedWorktreesMachineId == machine.id
                    val portsExpanded = expandedPortsMachineId == machine.id
                    val managementExpanded = expandedManagementMachineId == machine.id

                    if (machine.pending) {
                        SpatialPendingComputerConfirmBanner(
                            machine = machine,
                            state = state,
                            callbacks = computerPairingCallbacks,
                            actionsFresh = cardActionsFresh,
                        )
                    }

                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        val secondaryColors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        )
                        val readyOnline = cardActionsFresh && machine.online && !machine.pending
                        if (state.screenShareAllowed) {
                            Button(
                                onClick = { onOpenRemoteScreen(machine) },
                                enabled = readyOnline,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = if (readyOnline) {
                                    ButtonDefaults.buttonColors(containerColor = palette.accent, contentColor = Color.White)
                                } else {
                                    secondaryColors
                                },
                                leadingIcon = {
                                    SpatialLeadingIcon(
                                        drawableRes = R.drawable.ic_spacepro_screen,
                                        tint = if (readyOnline) Color.White else palette.secondaryInk,
                                    )
                                },
                            ) {
                                Text(stringResource(R.string.spacepro_open_remote_screen), style = spatialMetaStyle(), maxLines = 1)
                            }
                        }
                        Button(
                            onClick = { onOpenComputerSessions(machine.id) },
                            enabled = cardActionsFresh,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = secondaryColors,
                        ) {
                            Text(stringResource(R.string.spacepro_machines_view_sessions), style = spatialMetaStyle(), maxLines = 1)
                        }
                        if (readyOnline) {
                            Button(
                                onClick = { onStartQuickAgentOnMachine(machine.id) },
                                enabled = !state.startingQuickAgent,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = secondaryColors,
                            ) {
                                Text(stringResource(R.string.spacepro_machines_new_agent), style = spatialMetaStyle(), maxLines = 1)
                            }
                        }
                    }

                    // P1-02(R25): Suppress all mutable child sections (terminals, worktrees, ports, management)
                    // while an oversized asynchronous card projection is stale so old card A can never trigger
                    // Remove/Rename/terminal/worktree/port actions against replacement computer B!
                    if (machineIdentityFresh) {
                        SpatialMachineTerminalPanesSection(
                            machine = machine,
                            expanded = terminalsExpanded,
                            onToggleExpanded = {
                                if (cardActionsFresh) {
                                    expandedTerminalsMachineId = if (terminalsExpanded) null else machine.id
                                }
                            },
                            state = state,
                            actionsEnabled = cardActionsFresh,
                            callbacks = if (cardActionsFresh) terminalPaneCallbacks else TerminalPaneCallbacks(),
                        )

                        SpatialMachineWorktreesSection(
                            machine = machine,
                            expanded = worktreesExpanded,
                            onToggleExpanded = {
                                if (cardActionsFresh) {
                                    expandedWorktreesMachineId = if (worktreesExpanded) null else machine.id
                                }
                            },
                            state = state,
                            actionsEnabled = cardActionsFresh,
                            // P2-05(R30): Preserve worktree creation draft callback while machine identity
                            // is fresh so unrelated session/telemetry refreshes never silently drop input!
                            callbacks = if (cardActionsFresh) {
                                worktreeCallbacks
                            } else {
                                WorktreeManagerCallbacks(
                                    onUpdateCreateDraft = worktreeCallbacks.onUpdateCreateDraft,
                                )
                            },
                        )

                        SpatialMachinePortsSection(
                            machine = machine,
                            discoveredPorts = discoveredPortsByMachine[machine.id].orEmpty(),
                            listedPorts = listedPortMapByMachine[machine.id].orEmpty(),
                            discoveredPortsInteractive = discoveredPortsInteractive && cardActionsFresh,
                            actionsEnabled = cardActionsFresh,
                            expanded = portsExpanded,
                            onToggleExpanded = {
                                if (cardActionsFresh) {
                                    expandedPortsMachineId = if (portsExpanded) null else machine.id
                                }
                            },
                            state = state,
                            // P2-04(R29): Preserve draft-editing callbacks while machine identity is fresh so
                            // unrelated session/telemetry refreshes never silently drop typed custom-port text!
                            callbacks = if (cardActionsFresh) {
                                portPreviewCallbacks
                            } else {
                                PortPreviewCallbacks(
                                    onUpdateCustomPort = portPreviewCallbacks.onUpdateCustomPort,
                                    onUpdateCustomPath = portPreviewCallbacks.onUpdateCustomPath,
                                    onSetCustomSecure = portPreviewCallbacks.onSetCustomSecure,
                                )
                            },
                        )

                        SpatialMachineManagementSection(
                            machine = machine,
                            expanded = managementExpanded,
                            onToggleExpanded = {
                                if (cardActionsFresh) {
                                    expandedManagementMachineId = if (managementExpanded) null else machine.id
                                }
                            },
                            state = state,
                            actionsEnabled = cardActionsFresh,
                            // P2-05(R30): Preserve machine rename draft callback while machine identity is
                            // fresh while visibly disabling mutation actions until cards refresh!
                            callbacks = if (cardActionsFresh) {
                                machineManagementCallbacks
                            } else {
                                MachineManagementCallbacks(
                                    onUpdateRenameDraft = machineManagementCallbacks.onUpdateRenameDraft,
                                )
                            },
                        )
                    }
                }
            }
            }
        }
    }
}

@Composable
private fun MachineMetricGauge(
    label: String,
    percent: Int,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val fill = when (GlanceLoad.of(percent)) {
        GlanceLoad.High -> palette.dangerAccent
        GlanceLoad.Raised -> palette.workingDot
        GlanceLoad.Normal -> palette.accent
    }
    Column(modifier = modifier, verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Text(text = label, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary, maxLines = 1)
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .height(8.dp)
                .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                .background(palette.controlFill),
        ) {
            Box(
                modifier = Modifier
                    .fillMaxWidth((percent.coerceIn(0, 100) / 100f).coerceAtLeast(0.02f))
                    .height(8.dp)
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(fill),
            )
        }
    }
}

/** O(1) reference-identity wrapper so `LaunchedEffect` never compares large collections structurally on the UI thread (`P1-04(R15)`). */
private class WorkbenchRefIdentityKey(private val ref: Any) {
    override fun equals(other: Any?): Boolean = other is WorkbenchRefIdentityKey && other.ref === ref
    override fun hashCode(): Int = System.identityHashCode(ref)
}

/** Snapshot-bound asynchronous card projection ensuring stale cards never pair with replacement incarnations (`P1-01(R24)`, `P2-08(R25)`). */
private class AsyncMachineCardsSnapshot(
    val machinesRef: List<Machine>,
    val sessionsRef: List<Session>,
    val interactionsRef: List<Interaction>,
    val pendingRemovalsRef: Any,
    val pendingRenamesRef: Any,
    val pinsRef: Any,
    val machineLoadsRef: Any,
    val incarnationMapRef: Map<String, Long>,
    val hubGen: Long,
    val cards: List<MachineWorkbenchCardModel>,
)
