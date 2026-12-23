package persona.spacepro.state

import android.content.Context
import android.net.Network
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import persona.core.contracts.Endpoint
import persona.core.contracts.HubScope
import persona.core.contracts.InboxFolderBy
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.MetricSample
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.PairingStage
import persona.core.contracts.api.SshHostKey
import persona.core.demo.DemoHub
import persona.core.demo.fromAssets
import persona.core.hub.HttpChatComposerService
import persona.core.hub.HttpExtensionManagement
import persona.core.hub.HttpInboxActionsTransport
import persona.core.hub.HttpInboxAssistantTransport
import persona.core.hub.HttpMessageTransport
import persona.core.hub.HttpReviewApi
import persona.core.hub.HttpTasksApi
import persona.core.hub.HubChatTransport
import persona.core.hub.HubConnectionConfig
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubNetwork
import persona.core.hub.HubPairingClient
import persona.core.hub.HubTerminalTransport
import persona.core.hub.HubUrlSigner
import persona.core.hub.HubWebViewAuth
import persona.core.hub.OkHttpHubConnection
import persona.core.hub.PairedHub
import persona.spacepro.BuildConfig
import persona.spacepro.R
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.pairing.ParsedPairingInput
import persona.spacepro.pairing.SpaceProPasswordLogin
import persona.spacepro.platform.SpatialNetworkClassifier
import persona.spacepro.platform.SpatialNetworkSnapshotProvider
import persona.spacepro.platform.SpatialSystemConnectivityMonitor
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.tunnel.SpaceProSshTunnel
import persona.spacepro.ui.SpatialImageCache
import java.time.Instant
import java.time.ZoneId
import java.util.UUID
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong

/**
 * Coordinates local hub discovery, QR/link/password pairing, SSH tunnel routing, Demo & Live Hub
 * activation/teardown, snapshot reconciliation, and secure hub credential persistence.
 *
 * Lock ordering invariant: ALWAYS acquires `runtime.hubStorageLock` before `runtime.terminalGridsLock`.
 */
internal class SpatialConnectionCoordinator(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val sshTunnel: SpaceProSshTunnel,
    private val photoCoordinator: SpatialPhotoCoordinator,
    private val approvalCoordinator: SpatialApprovalAndReviewCoordinator,
    private val terminalCoordinator: SpatialTerminalCoordinator,
    private val parityCoordinator: SpatialParityCoordinator,
    private val knowledgeAndFilesCoordinator: SpatialKnowledgeAndFilesCoordinator,
    private val knowledgeCoordinator: SpatialKnowledgeCoordinator? = null,
    private val extensionsCoordinator: SpatialExtensionsCoordinator? = null,
    private val extensionMarketsCoordinator: SpatialExtensionMarketsCoordinator? = null,
    private val todosCoordinator: SpatialTodosCoordinator? = null,
    private val inboxCoordinator: SpatialInboxCoordinator? = null,
    private val sessionGitWriteCoordinator: SpatialSessionGitWriteCoordinator? = null,
    private val transcriptMutationsCoordinator: SpatialTranscriptMutationsCoordinator? = null,
    private val assistantThreadsCoordinator: SpatialAssistantThreadsCoordinator? = null,
    private val assistantMemoryCoordinator: SpatialAssistantMemoryCoordinator? = null,
    private val assistantRoutinesCoordinator: SpatialAssistantRoutinesCoordinator? = null,
    private val assistantModelsCoordinator: SpatialAssistantModelsCoordinator? = null,
    private val assistantGovernanceCoordinator: SpatialAssistantGovernanceCoordinator? = null,
    private val defaultManagerDiscovery: SpatialDefaultManagerDiscovery? = null,
    private val savedPromptsCoordinator: SpatialSavedPromptsCoordinator,
    private val starredMessagesCoordinator: SpatialStarredMessagesCoordinator,
    private val agentLifecycleCoordinator: SpatialAgentLifecycleCoordinator,
    private val agentModesCoordinator: SpatialAgentModesCoordinator,
    private val terminalPanesCoordinator: SpatialTerminalPanesCoordinator,
    private val worktreesCoordinator: SpatialWorktreesCoordinator? = null,
    private val swarmBoardCoordinator: SpatialSwarmBoardCoordinator,
    private val machineMetricsCoordinator: SpatialMachineMetricsCoordinator,
    private val machineManagementCoordinator: SpatialMachineManagementCoordinator? = null,
    private val serverSettingsCoordinator: SpatialServerSettingsCoordinator,
    private val messageSendCoordinator: SpatialMessageSendCoordinator,
    private val sessionStreamCoordinator: SpatialSessionStreamCoordinator,
    private val onPrepareCancelVoiceLocked: () -> Long,
    private val onFinalizeCancelVoice: (Long) -> Unit,
    private val onEnsureTerminalPreview: (SessionKey, Long?, Boolean) -> Unit,
    private val onRefreshSessionReview: (SessionKey) -> Unit,
) {
    private val pairing = PairingJobs(runtime.hubStorageLock)
    private var pendingExternalPairing: ParsedPairingInput? = null
    private var localProbeJob: Job? = null
    private var noticeCollectorJob: Job? = null
    private var connectionStateJob: Job? = null
    private var socketHelloJob: Job? = null
    private var routeStateJob: Job? = null
    private var featureStateJob: Job? = null
    private var tunnelStatusJob: Job? = null
    private var snapshotRefreshJob: Job? = null
    private var beforeImageRecheckJob: Job? = null
    private var deferredClearGuardRecheckJob: Job? = null
    private var deferredClearGuardInFlight: Boolean = false
    private var deferredClearGuardRetryCount: Int = 0
    private var deferredClearGuardTrackedEpoch: Long = -1L
    private var snapshotSeq: Long = 0L
    @Volatile
    internal var beforeImageRecheckDelayMsForTest: Long = SpatialHubRuntime.BEFORE_IMAGE_GUARD_TTL_MS + 50L
    @Volatile
    internal var deferredClearGuardRetryDelaysMsForTest: List<Long> = listOf(0L, 2_000L, 8_000L)
    @Volatile
    internal var onDeferredClearGuardRecheckForTest: ((Long) -> Unit)? = null
    @Volatile
    internal var liveSnapshotRefreshOverrideForTest: (suspend (Long) -> Boolean)? = null

    init {
        // R50-P2-10 / R51-P2-8 / R52-P1-4: When default-manager ownership re-establishes for a manager with a
        // deferred ownerless clear guard, schedule a bounded, deduplicated snapshot refresh with backoff WITHOUT
        // consuming the deferred marker until a matching non-invalidated snapshot commits (preventing infinite loops
        // if /sessions fails repeatedly with HTTP 500 while parity discovery succeeds!).
        defaultManagerDiscovery?.addOwnershipObservedObserver { observedGen, observedMgr ->
            if (runtime.lifecycleGen != observedGen) return@addOwnershipObservedObserver
            if (runtime.activeLiveConnection == null &&
                onDeferredClearGuardRecheckForTest == null &&
                liveSnapshotRefreshOverrideForTest == null
            ) return@addOwnershipObservedObserver
            if (!runtime.hasDeferredInvalidatedClearGuardForManagerLocked(observedMgr)) return@addOwnershipObservedObserver
            val epoch = runtime.deferredInvalidatedClearGuardEpochLocked()
            if (deferredClearGuardTrackedEpoch != epoch) {
                deferredClearGuardTrackedEpoch = epoch
                deferredClearGuardRetryCount = 0
            }
            if (deferredClearGuardInFlight || deferredClearGuardRecheckJob?.isActive == true) {
                return@addOwnershipObservedObserver
            }
            val delays = deferredClearGuardRetryDelaysMsForTest
            if (deferredClearGuardRetryCount >= delays.size) {
                return@addOwnershipObservedObserver
            }
            val delayMs = delays[deferredClearGuardRetryCount]
            deferredClearGuardRetryCount += 1
            val hook = onDeferredClearGuardRecheckForTest
            if (hook != null) {
                hook(observedGen)
            } else {
                deferredClearGuardInFlight = true
                deferredClearGuardRecheckJob?.cancel()
                val recheckJob = (runtime.hubCoroutineScope ?: defaultScope).launch(start = kotlinx.coroutines.CoroutineStart.LAZY) {
                    if (delayMs > 0L) delay(delayMs)
                    val shouldRun = synchronized(runtime.hubStorageLock) {
                        runtime.lifecycleGen == observedGen &&
                            (runtime.activeLiveConnection != null || liveSnapshotRefreshOverrideForTest != null) &&
                            runtime.hasDeferredInvalidatedClearGuardForManagerLocked(observedMgr)
                    }
                    if (shouldRun) {
                        val done = CompletableDeferred<Boolean>()
                        requestLiveSnapshotRefresh(expectedHubGen = observedGen) { ok ->
                            done.complete(ok)
                        }
                        done.await()
                    }
                }
                deferredClearGuardRecheckJob = recheckJob
                recheckJob.invokeOnCompletion {
                    synchronized(runtime.hubStorageLock) {
                        if (deferredClearGuardRecheckJob === recheckJob) {
                            deferredClearGuardRecheckJob = null
                            deferredClearGuardInFlight = false
                        }
                    }
                }
                recheckJob.start()
            }
        }
    }
    // Dedicated leaf locks/mutex keep main-thread lifecycle & connectivity callbacks completely off hubStorageLock.
    // Strict acyclic lock order: networkApplyMutex -> hubStorageLock -> networkRefreshLock; foregroundApplyLock is leaf.
    private val foregroundApplyLock = Any()
    private val networkRefreshLock = Any()
    private val networkApplyMutex = Mutex()
    private var networkRefreshJob: Job? = null
    private val networkRefreshSeq = AtomicLong(0L)
    @Volatile
    private var lastKnownNetwork: HubNetwork = HubNetwork(
        id = SpatialNetworkClassifier.FALLBACK_NETWORK_ID,
        available = true,
    )
    @Volatile
    private var lastKnownForeground: Boolean = true
    private val systemNetworkCallbackRegistered = AtomicBoolean(false)
    private val defaultSnapshotProvider = SpatialNetworkSnapshotProvider(SpatialSystemConnectivityMonitor::snapshotNetworkFor)
    @Volatile internal var networkSnapshotProvider: SpatialNetworkSnapshotProvider = defaultSnapshotProvider
    @Volatile internal var networkRefreshDispatcher: CoroutineDispatcher = Dispatchers.IO
    @Volatile internal var networkUpdateSinkForTest: ((HubNetwork) -> Unit)? = null
    @Volatile internal var foregroundUpdateSinkForTest: ((Boolean, Boolean) -> Unit)? = null
    @Volatile internal var activeConnectionIdentityOverrideForTest: (() -> Any?)? = null

    private val localProbeHttp: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(2_500, TimeUnit.MILLISECONDS)
            .readTimeout(2_500, TimeUnit.MILLISECONDS)
            .followRedirects(false)
            .followSslRedirects(false)
            .build()
    }

    private data class Quadruple<A, B, C, D>(val a: A, val b: B, val c: C, val d: D)

    private data class SessionsFetchBaselines(
        val fullSnapshotOrderSeq: Long,
        val startEventSeq: Long,
        val startLocalPickSeqs: Map<SessionKey, Long>,
        val startMs: Long,
        val startObservedDefaultManager: String?,
        val startObservedDefaultEpoch: Long,
        val startDefaultOwnershipInvalidated: Boolean,
    )

    internal data class TeardownResources(
        val demoHub: DemoHub?,
        val liveConnection: OkHttpHubConnection?,
        val voiceCutoffToken: Long,
    )

    private data class LiveHubActivation(
        val generation: Long,
        val connection: OkHttpHubConnection,
        val previousResources: TeardownResources,
    )

    internal data class SnapshotReconcileResult(
        val newlySelectedAssistant: SessionKey?,
        val departedSubscriptions: SubscriptionWireDelta?,
        val reviewerChanged: Boolean,
        val nextReviewerKey: SessionKey?,
        val sessionsToSubscribe: List<SessionKey>,
        val terminalsToResubscribe: List<SessionKey>,
        val confirmedRemovalKeys: List<SessionKey> = emptyList(),
        val promotedTerminalKeys: List<SessionKey> = emptyList(),
        val applied: Boolean = true,
    )

    fun reconnectHub() {
        refreshSystemNetwork()
        runtime.activeLiveConnection?.reconnect()
    }

    fun setSystemNetworkCallbackRegistered(registered: Boolean) {
        systemNetworkCallbackRegistered.set(registered)
    }

    val isSystemNetworkCallbackRegistered: Boolean
        get() = systemNetworkCallbackRegistered.get()

    fun onAppForegroundChanged(foreground: Boolean, wake: Boolean) {
        val connection = synchronized(foregroundApplyLock) {
            lastKnownForeground = foreground
            val conn = runtime.activeLiveConnection
            conn?.setForeground(foreground)
            conn
        }
        foregroundUpdateSinkForTest?.invoke(foreground, wake)
        if (wake) {
            connection?.onWake()
        }
    }

    fun refreshSystemNetwork(lostNetwork: Network? = null) {
        val app = runtime.appContext
        val provider = networkSnapshotProvider
        if (app == null && provider === defaultSnapshotProvider) return
        val dispatcher = networkRefreshDispatcher
        val seq = synchronized(networkRefreshLock) {
            networkRefreshJob?.cancel()
            networkRefreshJob = null
            networkRefreshSeq.incrementAndGet()
        }
        val launched = defaultScope.launch(dispatcher) {
            val (expectedGen, expectedConn, expectedIdentity) = synchronized(runtime.hubStorageLock) {
                if (networkRefreshSeq.get() != seq) return@launch
                Triple(
                    runtime.lifecycleGen,
                    runtime.activeLiveConnection,
                    activeConnectionIdentityOverrideForTest?.invoke() ?: runtime.activeLiveConnection,
                )
            }
            val candidates = expectedConn?.allCandidates()?.map { it.url }.orEmpty()
            val snapshot = runCatching { provider.capture(app, candidates, lostNetwork) }
                .onFailure { if (it is CancellationException) throw it }
                .getOrNull()
                ?: return@launch
            currentCoroutineContext().ensureActive()
            // Serialize commit + OkHttpHubConnection.updateNetwork outside hubStorageLock so a preempted
            // stale refresh can never overwrite a fresher snapshot on the socket.
            networkApplyMutex.withLock {
                val targetConn = synchronized(runtime.hubStorageLock) {
                    if (!isActive || networkRefreshSeq.get() != seq || runtime.lifecycleGen != expectedGen) {
                        return@withLock
                    }
                    val currentIdentity = activeConnectionIdentityOverrideForTest?.invoke() ?: runtime.activeLiveConnection
                    if (expectedIdentity != null && currentIdentity !== expectedIdentity) {
                        return@withLock
                    }
                    lastKnownNetwork = snapshot
                    runtime.activeLiveConnection?.takeIf { it === expectedConn }
                }
                networkUpdateSinkForTest?.invoke(snapshot)
                targetConn?.updateNetwork(snapshot)
            }
        }
        synchronized(networkRefreshLock) {
            if (networkRefreshSeq.get() == seq) {
                networkRefreshJob = launched
            } else {
                launched.cancel()
            }
        }
    }

    internal fun lastKnownNetworkForTest(): HubNetwork = lastKnownNetwork
    internal fun lastKnownForegroundForTest(): Boolean = lastKnownForeground
    internal fun networkRefreshJobForTest(): Job? = synchronized(networkRefreshLock) { networkRefreshJob }
    internal fun advanceNetworkRefreshSeqForTest(): Long = networkRefreshSeq.incrementAndGet()
    internal fun advanceLifecycleGenForTest(): Long = synchronized(runtime.hubStorageLock) {
        runtime.lifecycleGen += 1L
        runtime.lifecycleGen
    }

    /**
     * R53-P2-14: Resets bounded deferred clear-guard retry state on WebSocket reconnect so a previously exhausted
     * retry window never suppresses post-reconnect ownership recovery. Caller MUST hold [runtime.hubStorageLock].
     */
    internal fun resetDeferredClearGuardRetryOnReconnectLocked(hubGen: Long) {
        if (runtime.lifecycleGen != hubGen) return
        deferredClearGuardRecheckJob?.cancel()
        deferredClearGuardRecheckJob = null
        deferredClearGuardInFlight = false
        deferredClearGuardRetryCount = 0
        deferredClearGuardTrackedEpoch = -1L
    }

    /**
     * R53-P2-15: Ensures a bounded post-TTL snapshot refresh is armed when a temporarily absent session returns via
     * WebSocket before [SpatialHubRuntime.BEFORE_IMAGE_GUARD_TTL_MS] with a stale pre-clear pick. Caller MUST hold
     * [runtime.hubStorageLock].
     */
    internal fun scheduleBeforeImageRecheckIfNeededLocked(hubGen: Long) {
        if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection == null) return
        if (beforeImageRecheckJob?.isActive == true) return
        val childScope = runtime.hubCoroutineScope ?: defaultScope
        val delayMs = beforeImageRecheckDelayMsForTest
        beforeImageRecheckJob = childScope.launch {
            delay(delayMs)
            requestLiveSnapshotRefresh(expectedHubGen = hubGen)
        }
    }

    fun requestLiveSnapshotRefresh(
        expectedHubGen: Long? = null,
        onComplete: ((Boolean) -> Unit)? = null,
    ) {
        val completedOnce = AtomicBoolean(false)
        val notifyOnce: (Boolean) -> Unit = { ok ->
            if (completedOnce.compareAndSet(false, true)) {
                onComplete?.invoke(ok)
            }
        }
        val launched = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return@synchronized false
            val hubGen = runtime.lifecycleGen
            val isRevokedLive = (state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Revoked ||
                runtime.activeLiveConnection?.state?.value == ConnectionState.Revoked
            if (isRevokedLive) return@synchronized false
            val childScope = runtime.hubCoroutineScope ?: defaultScope
            val overrideRefresh = liveSnapshotRefreshOverrideForTest
            val connection = runtime.activeLiveConnection
            val hubScope = runtime.activeHubScope
            val chatTransport = runtime.activeChatTransport
            val messageTransport = runtime.activeMessageTransport as? HttpMessageTransport
            val terminalTransport = runtime.activeTerminalTransport as? HubTerminalTransport
            val inboxTransport = runtime.activeInboxTransport as? HttpInboxAssistantTransport
            if (overrideRefresh == null && (
                    connection == null ||
                        hubScope == null ||
                        chatTransport == null ||
                        messageTransport == null ||
                        terminalTransport == null ||
                        inboxTransport == null
                    )
            ) {
                return@synchronized false
            }
            snapshotRefreshJob?.cancel()
            // R54-P2-10: Share the single production coroutine launcher and `invokeOnCompletion` guard across both
            // live transport fetches and test-injected fetch overrides!
            val job = childScope.launch {
                var succeeded = false
                try {
                    succeeded = if (overrideRefresh != null) {
                        overrideRefresh(hubGen)
                    } else {
                        refreshLiveSnapshot(
                            hubGen = hubGen,
                            connection = connection!!,
                            hubScope = hubScope!!,
                            childScope = childScope,
                            chatTransport = chatTransport!!,
                            messageTransport = messageTransport!!,
                            terminalTransport = terminalTransport!!,
                            inboxTransport = inboxTransport!!,
                        )
                    }
                } finally {
                    notifyOnce(succeeded)
                }
            }
            // R53-P2-13: Guarantee `onComplete` fires even if `job` is canceled BEFORE entering its coroutine body,
            // so `deferredClearGuardRecheckJob`'s `done.await()` can never hang and wedge `deferredClearGuardInFlight`!
            job.invokeOnCompletion {
                notifyOnce(false)
            }
            snapshotRefreshJob = job
            true
        }
        if (!launched) {
            notifyOnce(false)
        }
    }

    suspend fun prepareWebViewSession(
        hubUrl: String,
        fallbackToken: String,
        forceRefresh: Boolean = false,
    ): HubWebViewAuth.WebViewAuthSession? {
        val trimmedToken = fallbackToken.trim().takeIf(String::isNotEmpty) ?: return null
        val webAuth = synchronized(runtime.hubStorageLock) { runtime.activeWebViewAuth }
        return if (webAuth != null) {
            webAuth.prepareSession(hubUrl, trimmedToken, forceRefresh = forceRefresh)
        } else {
            HubWebViewAuth.WebViewAuthSession(token = trimmedToken, tokenId = null, isDedicatedWebToken = false)
        }
    }

    suspend fun signHubResourceUrl(target: String, fresh: Boolean = false): String? =
        synchronized(runtime.hubStorageLock) { runtime.activeUrlSigner }?.signOrNull(target, fresh = fresh)

    fun probeLocalMacHub(endpoint: String = SpatialAppController.DEFAULT_LOCAL_HUB_URL) {
        val normalized = PairingInputParser.normalizeUrl(endpoint)
            ?.takeIf(PairingInputParser::isLoopbackUrl)
            ?: return
        val expectedGen = synchronized(runtime.hubStorageLock) {
            if (state.value.workspaceMode is WorkspaceMode.Live) return
            localProbeJob?.cancel()
            runtime.lifecycleGen
        }
        state.update { current ->
            current.copy(
                localHubProbe = current.localHubProbe.copy(
                    probing = true,
                    endpoint = normalized,
                    lastError = null,
                ),
            )
        }
        val launched = defaultScope.launch(Dispatchers.IO) {
            val result = runCatching {
                val req = Request.Builder().url("$normalized/api/v1/health").get().build()
                localProbeHttp.newCall(req).execute().use { resp ->
                    if (!resp.isSuccessful) {
                        throw IllegalStateException("http_${resp.code}")
                    }
                    val bodyText = resp.body?.string().orEmpty()
                    SpatialHubEndpoints.parseLocalHealthPayload(normalized, bodyText)
                }
            }
            synchronized(runtime.hubStorageLock) {
                if (!isActive || runtime.lifecycleGen != expectedGen) return@launch
                if (state.value.workspaceMode is WorkspaceMode.Live) return@launch
                val nextProbe = result.getOrElse { err ->
                    LocalHubProbeState(
                        probing = false,
                        detected = false,
                        endpoint = normalized,
                        lastError = SpatialErrorFormatting.formatUserFacingError(err, state.value.selectedLanguageTag),
                    )
                }
                state.update { it.copy(localHubProbe = nextProbe) }
            }
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen == expectedGen) {
                localProbeJob = launched
            } else {
                launched.cancel()
            }
        }
    }

    fun connectDetectedLocalHub(context: Context) {
        val app = context.applicationContext
        runtime.appContext = app
        if (restoreSavedHubIfPresent(app)) {
            state.update { it.copy(settingsOpen = false, activeWebDestination = null) }
            return
        }
        val current = state.value
        val link = current.pairingLinkInput.trim()
        val token = current.pairingTokenInput.trim()
        val probeEndpoint = current.localHubProbe.endpoint.ifBlank { SpatialAppController.DEFAULT_LOCAL_HUB_URL }
        if (link.isNotEmpty() && PairingInputParser.parse(link, token) != null) {
            pairFromInputs(app, link, token)
            return
        }
        if (token.isNotEmpty()) {
            pairFromInputs(app, probeEndpoint, token)
            return
        }
        state.update {
            it.copy(
                pairingLinkInput = it.pairingLinkInput.ifBlank { probeEndpoint },
                settingsOpen = true,
                settingsSection = SettingsSection.Connection,
                activeWebDestination = null,
            )
        }
        probeLocalMacHub(probeEndpoint)
    }

    fun pairFromPrivateHandoff(context: Context, link: String) {
        val parsed = PairingInputParser.parse(link)
        if (parsed == null || !PairingInputParser.isSilentAutoPairAllowed(parsed, explicitAutoPair = true)) {
            state.update { it.copy(autoPairingInProgress = false, pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        val app = context.applicationContext
        runtime.appContext = app
        pairWithParsed(context = app, parsed = parsed, isAutoPair = true)
    }

    fun startPasswordLogin(context: Context, hubAddress: String) {
        val app = context.applicationContext
        runtime.appContext = app
        if (SpaceProPasswordLogin.normalizeHttpsHubAddress(hubAddress) == null) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_https_address")) }
            return
        }
        startPairing(app, isAutoPair = false, passwordLogin = true) {
            SpaceProPasswordLogin.login(app, hubAddress)
        }
    }

    fun enterDemo(context: Context, relocalizingDemo: Boolean = false) {
        val app = context.applicationContext
        runtime.appContext = app
        val demoGen: Long
        val demoSessionGens: Set<Long>
        val childScope: CoroutineScope
        val previousResources: TeardownResources
        synchronized(runtime.hubStorageLock) {
            val preservedDemoGens = if (relocalizingDemo &&
                (state.value.workspaceMode == WorkspaceMode.Demo || runtime.activeDemoSessionGens.isNotEmpty())
            ) {
                runtime.activeDemoSessionGens.ifEmpty { setOf(runtime.lifecycleGen) }
            } else {
                emptySet()
            }
            val preservedDemoDrafts = if (preservedDemoGens.isNotEmpty()) {
                (runtime.pendingRelocalizedDemoDrafts + state.value.drafts.filterValues { it.isNotEmpty() })
            } else {
                emptyMap()
            }
            val preservedDemoPreset = if (preservedDemoGens.isNotEmpty()) {
                state.value.activeDeskPreset ?: runtime.pendingRelocalizedDemoPreset
            } else {
                null
            }
            previousResources = teardownActiveHubLocked(
                cancelPairing = true,
                preserveFocusEpochs = preservedDemoGens.isNotEmpty(),
            )
            demoGen = runtime.lifecycleGen
            demoSessionGens = preservedDemoGens + demoGen
            runtime.activeDemoSessionGens = demoSessionGens
            runtime.pendingRelocalizedDemoDrafts = preservedDemoDrafts
            runtime.pendingRelocalizedDemoPreset = preservedDemoPreset
            childScope = runtime.createHubCoroutineScopeLocked(defaultScope)
        }
        onFinalizeCancelVoice(previousResources.voiceCutoffToken)
        previousResources.demoHub?.close()
        previousResources.liveConnection?.close()
        val localizedContext = SpatialLocale.wrapContext(context)
        childScope.launch {
            val demo = DemoHub.fromAssets(localizedContext, childScope)
            val demoReplyText = localizedContext.getString(R.string.spacepro_demo_synthetic_reply)
            val demoTransport = SpaceProDemoTransport(
                delegate = demo,
                hubStorageLock = runtime.hubStorageLock,
                syntheticItems = runtime.demoSyntheticItems,
                demoSessionOverrides = runtime.demoSessionOverrides,
                state = state,
                replyText = demoReplyText,
            )
            val attached = synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != demoGen) {
                    false
                } else {
                    runtime.activeDemoHub = demo
                    runtime.activeChatTransport = demoTransport
                    runtime.activeMessageTransport = demoTransport
                    runtime.activeHubScope = demo.hubScope
                    runtime.activeHubId = null
                    runtime.activeHubUrl = null
                    runtime.activeCandidates = emptyList()
                    runtime.activeToken = null
                    runtime.activeFingerprint = null
                    runtime.activeSystemOrigins = emptySet()
                    true
                }
            }
            if (!attached) {
                demo.close()
                return@launch
            }

            val assistantInfo = runCatching { demo.assistant() }.getOrNull()
            val mainId = (assistantInfo?.get("main") as? JsonPrimitive)?.contentOrNull
            val machines = runCatching { demo.machines() }.getOrDefault(emptyList())
            val rawSessions = runCatching { demo.sessions() }.getOrDefault(emptyList())
            val demoNow = Instant.now()
            val demoWorkGroupName = localizedContext.getString(R.string.spacepro_assistant_threads_demo_group_work)
            val demoReadingGroupName = localizedContext.getString(R.string.spacepro_assistant_threads_demo_group_reading)
            val demoEnrichedOverrides = LinkedHashMap<SessionKey, Session>()
            var nonMainAssistantIdx = 0
            val demoPinnedIds = mutableListOf<String>()
            val baseSessions = rawSessions.map { s ->
                val baseCaps = s.capabilities ?: persona.core.contracts.SessionCapabilities(
                    read = true,
                    send = true,
                    interrupt = true,
                    approve = true,
                    terminal = true,
                    attach = true,
                )
                when {
                    s.assistant && s.sessionId != mainId -> {
                        val idx = nonMainAssistantIdx++
                        val groupTag = if (idx == 0) demoWorkGroupName else demoReadingGroupName
                        val existingTags = s.tags.orEmpty()
                        val tagged = if (groupTag in existingTags) existingTags else existingTags + groupTag
                        if (idx == 0) demoPinnedIds += s.sessionId
                        val enriched = s.copy(tags = tagged)
                        demoEnrichedOverrides[enriched.key] = enriched
                        enriched
                    }
                    !s.assistant && s.sessionId == "a1f3c2d4-0000-4000-8000-000000000002" -> {
                        val enriched = s.copy(
                            capabilities = baseCaps.copy(queueEdit = true, queueSendNow = true),
                            queued = listOf(localizedContext.getString(R.string.spacepro_demo_queued_prompt)),
                            undelivered = listOf(
                                persona.core.contracts.HeldAgentMessage(
                                    id = "demo-kept-1",
                                    text = localizedContext.getString(R.string.spacepro_demo_undelivered_prompt),
                                    state = "failed",
                                    error = localizedContext.getString(R.string.spacepro_demo_undelivered_error),
                                    at = demoNow.minusSeconds(240L).toString(),
                                ),
                            ),
                        )
                        demoEnrichedOverrides[enriched.key] = enriched
                        enriched
                    }
                    !s.assistant && (
                        s.sessionId == "a1f3c2d4-0000-4000-8000-000000000006" ||
                            s.sessionId == "a1f3c2d4-0000-4000-8000-00000000000a"
                        ) -> {
                        val enriched = s.copy(
                            capabilities = baseCaps.copy(
                                rewind = true,
                                rewindCode = true,
                                editInPlace = true,
                            ),
                        )
                        demoEnrichedOverrides[enriched.key] = enriched
                        enriched
                    }
                    else -> s
                }
            }
            val demoAssistantMachineId = baseSessions.firstOrNull { it.assistant }?.machineId
                ?: machines.firstOrNull()?.id
                ?: "demo-mac"
            val demoSyntheticSeedItems = LinkedHashMap<SessionKey, MutableList<Item>>()
            val sessions = if (nonMainAssistantIdx == 0) {
                val syntheticSecondary = Session(
                    machineId = demoAssistantMachineId,
                    sessionId = "demo-assistant-spatial-notes",
                    title = localizedContext.getString(R.string.spacepro_assistant_threads_demo_secondary_title),
                    status = "idle",
                    state = "idle",
                    assistant = true,
                    agent = "claude",
                    launcher = "claude",
                    tags = listOf(demoWorkGroupName),
                    updatedAt = demoNow.minusSeconds(1_800L).toString(),
                    startedByPersona = true,
                    rev = 1,
                )
                demoPinnedIds += syntheticSecondary.sessionId
                demoEnrichedOverrides[syntheticSecondary.key] = syntheticSecondary
                demoSyntheticSeedItems[syntheticSecondary.key] = mutableListOf(
                    Item(
                        id = "${syntheticSecondary.sessionId}-1#0",
                        seq = 1,
                        ts = demoNow.minusSeconds(1_800L).toString(),
                        role = "assistant",
                        kind = "text",
                        text = localizedContext.getString(R.string.spacepro_assistant_threads_demo_secondary_body),
                    ),
                )
                baseSessions + syntheticSecondary
            } else {
                baseSessions
            }
            val demoArchivedAssistant = Session(
                machineId = demoAssistantMachineId,
                sessionId = "demo-assistant-archived-1",
                title = localizedContext.getString(R.string.spacepro_assistant_threads_demo_archived_title),
                status = "idle",
                state = "idle",
                assistant = true,
                archived = true,
                archiveChangedAt = demoNow.minusSeconds(86_400L).toString(),
                agent = "claude",
                launcher = "claude",
                tags = listOf(demoReadingGroupName),
                updatedAt = demoNow.minusSeconds(86_400L).toString(),
                startedByPersona = true,
                rev = 1,
            )
            demoSyntheticSeedItems[demoArchivedAssistant.key] = mutableListOf(
                Item(
                    id = "${demoArchivedAssistant.sessionId}-1#0",
                    seq = 1,
                    ts = demoNow.minusSeconds(86_400L).toString(),
                    role = "assistant",
                    kind = "text",
                    text = localizedContext.getString(R.string.spacepro_assistant_threads_demo_archived_body),
                ),
            )
            val demoAssistantThreads = SpatialAssistantThreadsModel.seedDemoState(
                hubGen = demoGen,
                mainSessionId = mainId,
                pinnedIds = demoPinnedIds,
                workGroupName = demoWorkGroupName,
                readingGroupName = demoReadingGroupName,
                archivedSession = demoArchivedAssistant,
            )
            val demoAssistantMemorySeed = SpatialAssistantMemoryModel.buildDemoSeed(
                hubGeneration = demoGen,
                copy = SpatialAssistantMemoryDemoCopy(
                    notesText = localizedContext.getString(R.string.spacepro_memory_demo_notes),
                    memoryFile1Title = localizedContext.getString(R.string.spacepro_memory_demo_mem1_title),
                    memoryFile1Body = localizedContext.getString(R.string.spacepro_memory_demo_mem1_body),
                    memoryFile2Title = localizedContext.getString(R.string.spacepro_memory_demo_mem2_title),
                    memoryFile2Body = localizedContext.getString(R.string.spacepro_memory_demo_mem2_body),
                    dreamSummary = localizedContext.getString(R.string.spacepro_memory_demo_dream_summary),
                    place1Name = localizedContext.getString(R.string.spacepro_memory_demo_place1_name),
                    place1Address = localizedContext.getString(R.string.spacepro_memory_demo_place1_addr),
                    place2Name = localizedContext.getString(R.string.spacepro_memory_demo_place2_name),
                    place2Address = localizedContext.getString(R.string.spacepro_memory_demo_place2_addr),
                    space1Title = localizedContext.getString(R.string.spacepro_memory_demo_space1_title),
                    space1Description = localizedContext.getString(R.string.spacepro_memory_demo_space1_desc),
                    space1HumanNote = localizedContext.getString(R.string.spacepro_memory_demo_space1_note),
                    space1ManagedSummary = localizedContext.getString(R.string.spacepro_memory_demo_space1_managed),
                    space2Title = localizedContext.getString(R.string.spacepro_memory_demo_space2_title),
                    space2Description = localizedContext.getString(R.string.spacepro_memory_demo_space2_desc),
                    space2HumanNote = localizedContext.getString(R.string.spacepro_memory_demo_space2_note),
                    spaceKindTitle = localizedContext.getString(R.string.spacepro_memory_spaces_title),
                    readingKindTitle = demoReadingGroupName,
                ),
            )
            val demoAssistantRoutines = SpatialAssistantRoutinesModel.buildDemoState(
                hubGeneration = demoGen,
                demoMachineId = machines.firstOrNull()?.id ?: "demo-mac-studio",
                demoAssistantSessionId = mainId.orEmpty().ifBlank { "demo-main" },
                copy = SpatialAssistantRoutinesDemoCopy(
                    task1Title = localizedContext.getString(R.string.spacepro_routines_demo_task1_title),
                    task1Prompt = localizedContext.getString(R.string.spacepro_routines_demo_task1_prompt),
                    task1StateNote = localizedContext.getString(R.string.spacepro_routines_demo_task1_note),
                    task1TagDaily = localizedContext.getString(R.string.spacepro_routines_demo_tag_daily),
                    task1TagBrief = localizedContext.getString(R.string.spacepro_routines_demo_tag_brief),
                    task2Title = localizedContext.getString(R.string.spacepro_routines_demo_task2_title),
                    task2Prompt = localizedContext.getString(R.string.spacepro_routines_demo_task2_prompt),
                    task2TagDev = localizedContext.getString(R.string.spacepro_routines_demo_tag_dev),
                    task3Title = localizedContext.getString(R.string.spacepro_routines_demo_task3_title),
                    task3Prompt = localizedContext.getString(R.string.spacepro_routines_demo_task3_prompt),
                    task3CronText = localizedContext.getString(R.string.spacepro_routines_demo_task3_cron),
                    run1Summary = localizedContext.getString(R.string.spacepro_routines_demo_run1_summary),
                    run3Error = localizedContext.getString(R.string.spacepro_routines_demo_run3_error),
                    watch1Title = localizedContext.getString(R.string.spacepro_routines_demo_watch1_title),
                    watch1Source = localizedContext.getString(R.string.spacepro_routines_demo_watch1_source),
                    watch1Detail = localizedContext.getString(R.string.spacepro_routines_demo_watch1_detail),
                    watch1Match = localizedContext.getString(R.string.spacepro_routines_demo_watch1_match),
                    watch1ActionLabel = localizedContext.getString(R.string.spacepro_routines_watch_action_wake),
                    watch1Lifecycle = localizedContext.getString(R.string.spacepro_routines_demo_lifecycle_repeat),
                    watch1Status = localizedContext.getString(R.string.spacepro_routines_watch_status_active),
                    watch2Title = localizedContext.getString(R.string.spacepro_routines_demo_watch2_title),
                    watch2Source = localizedContext.getString(R.string.spacepro_routines_demo_watch2_source),
                    watch2Detail = localizedContext.getString(R.string.spacepro_routines_demo_watch2_detail),
                    watch2Match = localizedContext.getString(R.string.spacepro_routines_demo_watch2_match),
                    watch2ActionLabel = localizedContext.getString(R.string.spacepro_routines_watch_action_notify),
                    watch2Lifecycle = localizedContext.getString(R.string.spacepro_routines_demo_lifecycle_repeat),
                    watch2Status = localizedContext.getString(R.string.spacepro_routines_watch_status_paused),
                    watch3Title = localizedContext.getString(R.string.spacepro_routines_demo_watch3_title),
                    watch3Source = localizedContext.getString(R.string.spacepro_routines_demo_watch3_source),
                    watch3Detail = localizedContext.getString(R.string.spacepro_routines_demo_watch3_detail),
                    watch3Match = localizedContext.getString(R.string.spacepro_routines_demo_watch3_match),
                    watch3ActionLabel = localizedContext.getString(R.string.spacepro_routines_watch_action_notify),
                    watch3Lifecycle = localizedContext.getString(R.string.spacepro_routines_demo_lifecycle_once),
                    watch3Status = localizedContext.getString(R.string.spacepro_routines_watch_status_completed),
                ),
            )
            val interactions = runCatching { demo.interactions() }.getOrDefault(emptyList())
            val rawDemoInbox = runCatching { SpatialParityCodecs.parseInboxItems(demo.inbox()) }.getOrDefault(emptyList())
            val demoInbox = enrichDemoInboxItems(rawDemoInbox, localizedContext, demoNow)
            val demoZone = ZoneId.systemDefault()
            val demoToday = demoNow.atZone(demoZone).toLocalDate()
            val demoTodos = listOf(
                Todo(
                    id = "demo-todo-1",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_review_pr),
                    notes = localizedContext.getString(R.string.spacepro_demo_todo_review_pr_notes),
                    dueDate = demoToday.toString(),
                    priority = "high",
                    stage = "review",
                    ask = persona.core.contracts.TodoAsk(
                        outcome = "decide",
                        askedAt = demoNow.minusSeconds(1_800L).toString(),
                        question = localizedContext.getString(R.string.spacepro_demo_todo_review_pr_ask),
                        options = listOf(
                            persona.core.contracts.generated.TodoDecisionOption(
                                label = localizedContext.getString(R.string.spacepro_demo_todo_opt_approve_merge),
                            ),
                            persona.core.contracts.generated.TodoDecisionOption(
                                label = localizedContext.getString(R.string.spacepro_demo_todo_opt_request_bench),
                            ),
                        ),
                    ),
                    createdAt = demoNow.minusSeconds(3_600L).toString(),
                    updatedAt = demoNow.minusSeconds(1_200L).toString(),
                ),
                Todo(
                    id = "demo-todo-2",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_verify_build),
                    notes = localizedContext.getString(R.string.spacepro_demo_todo_verify_build_notes),
                    dueDate = demoToday.plusDays(1).toString(),
                    stage = "verify",
                    ask = persona.core.contracts.TodoAsk(
                        outcome = "decide",
                        askedAt = demoNow.minusSeconds(2_400L).toString(),
                        question = localizedContext.getString(R.string.spacepro_demo_todo_verify_build_ask),
                        options = listOf(
                            persona.core.contracts.generated.TodoDecisionOption(
                                label = localizedContext.getString(R.string.spacepro_demo_todo_opt_ship_beta),
                            ),
                            persona.core.contracts.generated.TodoDecisionOption(
                                label = localizedContext.getString(R.string.spacepro_demo_todo_opt_hold_ci),
                            ),
                        ),
                    ),
                    createdAt = demoNow.minusSeconds(7_200L).toString(),
                    updatedAt = demoNow.minusSeconds(3_600L).toString(),
                ),
                Todo(
                    id = "demo-todo-4",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_watch_release),
                    notes = localizedContext.getString(R.string.spacepro_demo_todo_watch_release_notes),
                    dueDate = demoToday.plusDays(2).toString(),
                    priority = "low",
                    wait = persona.core.contracts.generated.TodoWait(
                        kind = persona.core.contracts.generated.TodoWaitKind.ExternalEvent,
                        waitingOn = "release-ci",
                        reason = localizedContext.getString(R.string.spacepro_demo_todo_watch_release_reason),
                        watch = persona.core.contracts.generated.TodoWaitWatch(
                            parkAt = demoNow.minusSeconds(900L).toString(),
                            machine = "mac-studio",
                            command = "gh run watch --exit-status",
                            intervalS = 300,
                            timeoutS = 60,
                            trigger = persona.core.contracts.generated.TodoWaitWatchTrigger.ExitCode,
                            exitCode = 0,
                            risk = persona.core.contracts.generated.TodoWaitWatchRisk.Low,
                            observation = persona.core.contracts.generated.TodoWaitWatchObservation(
                                checkedAt = demoNow.minusSeconds(300L).toString(),
                                result = persona.core.contracts.generated.TodoWaitWatchResult(
                                    exitCode = 1,
                                    summary = "2/3 workflows green",
                                ),
                                hit = false,
                            ),
                        ),
                    ),
                    createdAt = demoNow.minusSeconds(5_400L).toString(),
                    updatedAt = demoNow.minusSeconds(600L).toString(),
                ),
                Todo(
                    id = "demo-todo-3",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_ship_notes),
                    doneAt = demoNow.minusSeconds(86_400L).toString(),
                    createdAt = demoNow.minusSeconds(172_800L).toString(),
                    updatedAt = demoNow.minusSeconds(86_400L).toString(),
                ),
            )
            val demoMachineMetrics = SpatialMachineTelemetryModel.demoMetrics(machines, demoNow)
            val demoLoads = demoMachineMetrics.mapNotNull { (id, metrics) -> metrics.latest?.let { id to it } }.toMap()
            val initialAssistant = sessions.firstOrNull { it.assistant && it.sessionId == mainId }
                ?: sessions.firstOrNull { it.assistant }
            val demoAssistantModels = SpatialAssistantModelsModel.demoInitialState(
                hubGeneration = demoGen,
                activeSession = initialAssistant,
                isMainSession = initialAssistant == null || initialAssistant.sessionId == mainId,
                copy = SpatialAssistantModelsModel.DemoCopy(
                    unavailableReason = localizedContext.getString(R.string.spacepro_models_demo_unavailable_reason),
                    superviseName = localizedContext.getString(R.string.spacepro_models_demo_supervise_name),
                    superviseDesc = localizedContext.getString(R.string.spacepro_models_demo_supervise_desc),
                    writeName = localizedContext.getString(R.string.spacepro_models_demo_write_name),
                    writeDesc = localizedContext.getString(R.string.spacepro_models_demo_write_desc),
                    reviewName = localizedContext.getString(R.string.spacepro_models_demo_review_name),
                    reviewDesc = localizedContext.getString(R.string.spacepro_models_demo_review_desc),
                    stepComputerTitle = localizedContext.getString(R.string.spacepro_models_demo_step_computer_title),
                    stepComputerDetail = localizedContext.getString(R.string.spacepro_models_demo_step_computer_detail),
                    stepLauncherTitle = localizedContext.getString(R.string.spacepro_models_demo_step_launcher_title),
                    stepModelTitle = localizedContext.getString(R.string.spacepro_models_demo_step_model_title),
                    stepFirstChatTitle = localizedContext.getString(R.string.spacepro_models_demo_step_first_chat_title),
                ),
            )
            val demoAssistantGovernance = SpatialAssistantGovernanceModel.demoInitialState(
                hubGeneration = demoGen,
                activeSession = initialAssistant,
                copy = SpatialAssistantGovernanceModel.DemoCopy(
                    standing1Quote = localizedContext.getString(R.string.spacepro_gov_demo_standing1_quote),
                    standing2Quote = localizedContext.getString(R.string.spacepro_gov_demo_standing2_quote),
                    standing2Topic = localizedContext.getString(R.string.spacepro_gov_demo_standing2_topic),
                    skill1Desc = localizedContext.getString(R.string.spacepro_gov_demo_skill1_desc),
                    skill2Desc = localizedContext.getString(R.string.spacepro_gov_demo_skill2_desc),
                    skill3Desc = localizedContext.getString(R.string.spacepro_gov_demo_skill3_desc),
                    demoSkillBodyFmt = localizedContext.getString(R.string.spacepro_gov_demo_skill_body_fmt),
                    demoSkillRefFmt = localizedContext.getString(R.string.spacepro_gov_demo_skill_ref_fmt),
                ),
            )
            val demoAssistantItems = initialAssistant?.key?.let { key ->
                runCatching { demo.items(key, persona.core.contracts.api.ItemsQuery()).items }.getOrNull()
            }.orEmpty()
            initialAssistant?.key?.let { key ->
                val minSeq = demoAssistantItems.minOfOrNull { it.seq } ?: 0
                if (minSeq >= 3) {
                    val olderTs = demoNow.minusSeconds(21_600L).toString()
                    val fullReportText = localizedContext.getString(R.string.spacepro_demo_older_report_full)
                    val previewReportText = localizedContext.getString(R.string.spacepro_demo_older_report_preview)
                    val reportId = "demo-older-report-1"
                    val fullBytes = fullReportText.toByteArray(Charsets.UTF_8).size.coerceAtLeast(previewReportText.length + 512)
                    val olderUser = Item(
                        id = "demo-older-user-1",
                        seq = minSeq - 2,
                        ts = olderTs,
                        role = "user",
                        kind = "text",
                        text = localizedContext.getString(R.string.spacepro_demo_older_user_prompt),
                    )
                    val truncatedReport = Item(
                        id = reportId,
                        seq = minSeq - 1,
                        ts = demoNow.minusSeconds(21_540L).toString(),
                        role = "assistant",
                        kind = "text",
                        text = previewReportText,
                        fullSize = fullBytes,
                    )
                    val fullReport = truncatedReport.copy(text = fullReportText, fullSize = null)
                    demoTransport.registerOlderOverlay(
                        sessionKey = key,
                        olderItems = listOf(olderUser, truncatedReport),
                        fullItemsById = mapOf(reportId to fullReport),
                    )
                }
            }
            val demoStarred = SpatialStarredMessagesModel.seedDemoState(
                session = initialAssistant,
                items = demoAssistantItems,
                speakerFallback = localizedContext.getString(R.string.spacepro_app_name),
            )
            val initialAgent = sessions.firstOrNull { !it.assistant }
            val initialScreen = machines.firstOrNull()?.let { m ->
                RemoteScreenTarget(
                    machineId = m.id,
                    machineName = m.displayName,
                    demoMode = true,
                    viewOnly = true,
                    os = RemoteScreenTargets.osOf(m),
                )
            }

            val savedDemoWorkspace = runtime.appContext?.let {
                SpatialWorkspacePrefs.load(it, SpatialAppController.DEMO_WORKSPACE_HUB_ID)
            }
            // Custom presets persist on disk per Persona server (and Demo workspace bucket) just like
            // savedWorkspace, and are unloaded from active UI state on disconnect/teardown so they never leak.
            val savedDemoCustomPresets = runtime.appContext?.let {
                SpatialWorkspacePrefs.loadCustomPresets(it, SpatialAppController.DEMO_WORKSPACE_HUB_ID)
            }.orEmpty()
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != demoGen || runtime.activeDemoHub !== demo) return@launch
                runtime.demoSessionOverrides.clear()
                runtime.demoSessionOverrides.putAll(demoEnrichedOverrides)
                runtime.demoSyntheticItems.clear()
                runtime.demoSyntheticItems.putAll(demoSyntheticSeedItems)
                assistantMemoryCoordinator?.seedDemoSpaceMdLocked(demoAssistantMemorySeed.spaceMdBySlug)
                val survivingKeys = sessions.mapTo(HashSet()) { it.key }
                val pendingDemoDrafts = runtime.pendingRelocalizedDemoDrafts
                val restoredDemoPreset = runtime.pendingRelocalizedDemoPreset
                val preserveRelocalizedState = demoSessionGens.size > 1
                runtime.pendingRelocalizedDemoDrafts = emptyMap()
                runtime.pendingRelocalizedDemoPreset = null
                state.update { current ->
                    val restoredDrafts = if (preserveRelocalizedState) {
                        (pendingDemoDrafts + current.drafts.filterValues { it.isNotEmpty() })
                            .filterKeys { it in survivingKeys }
                    } else {
                        emptyMap()
                    }
                    SpatialUiState(
                        workspaceMode = WorkspaceMode.Demo,
                        demoSessionGens = demoSessionGens,
                        primaryDestination = current.primaryDestination,
                        selectedLanguageTag = current.selectedLanguageTag,
                        spatialAppearance = current.spatialAppearance,
                        spatialTypographyScale = current.spatialTypographyScale,
                        sidebarCollapsed = savedDemoWorkspace?.sidebarCollapsed ?: current.sidebarCollapsed,
                        overviewWindowOpen = current.overviewWindowOpen,
                        overviewExcludedByFocus = runtime.overviewExcludedByFocus,
                        overviewFocusEpoch = runtime.overviewFocusEpoch,
                        detachedFocusEpoch = sessionStreamCoordinator.detachedFocusEpochLocked(),
                        remoteScreenFocusEpoch = runtime.remoteScreenFocusEpoch,
                        savedWorkspace = savedDemoWorkspace,
                        activeDeskPreset = restoredDemoPreset,
                        customDeskPresets = savedDemoCustomPresets,
                        activeCustomDeskPresetId = null,
                        machines = machines,
                        sessions = sessions,
                        mainAssistantSessionId = mainId,
                        selectedAssistantSessionKey = initialAssistant?.key,
                        selectedAgentSessionKey = initialAgent?.key,
                        drafts = restoredDrafts,
                        pendingInteractions = interactions,
                        remoteScreenTargets = initialScreen?.let { mapOf(it.machineId to it) }.orEmpty(),
                        remoteScreenCredentials = RemoteScreenTargets.demoCredentials,
                        activeRemoteScreenMachineId = runtime.restoreActiveRemoteScreenAfterRelocalizationLocked(
                            onlineIds = machines.asSequence().filter { it.online }.map { it.id }.toHashSet(),
                        ),
                        remoteScreenRouteEpoch = runtime.remoteScreenRouteEpoch,
                        swarmBoard = SpatialSwarmBoardState(hubGeneration = demoGen),
                        serverSettings = SpatialServerSettingsState(hubGeneration = demoGen),
                        assistantThreads = demoAssistantThreads,
                        assistantMemory = demoAssistantMemorySeed.state,
                        assistantRoutines = demoAssistantRoutines,
                        assistantModels = demoAssistantModels,
                        assistantGovernance = demoAssistantGovernance,
                        hubParity = HubParitySnapshot(
                            inboxItems = demoInbox,
                            todos = demoTodos,
                            todoClosedCursors = listOf(
                                persona.core.contracts.api.TodoHistoryCursor(manager = null, cursor = "demo-page-1"),
                            ),
                            tokenUsage = SpatialParityCodecs.demoTokenUsage(demoToday),
                            extensions = SpatialParityCodecs.demoExtensions(localizedContext),
                            extensionsAuthoritative = true,
                            extensionsCanInstall = true,
                            extensionsMarketsEnabled = true,
                            subscriptions = SpatialParityCodecs.demoSubscriptions(),
                            machineLoads = demoLoads,
                            machineMetrics = demoMachineMetrics,
                        ),
                        inboxWorkbench = SpatialInboxWorkbenchState(
                            foldersEnabled = true,
                            folders = SpatialInboxModel.mergedFolders(emptyList(), demoInbox),
                            mutes = SpatialInboxModel.demoInitialMutes(demoNow),
                            personalTodoSections = SpatialInboxModel.demoPersonalTodoSections,
                            personalTodoSectionsLoaded = true,
                            personalTodoSectionsByManager = mapOf("" to SpatialInboxModel.demoPersonalTodoSections),
                            personalTodoSectionsLoadedManagers = setOf(""),
                        ),
                        machineTelemetry = SpatialMachineTelemetryState(hubGeneration = demoGen),
                        machineManagement = SpatialMachineManagementState(hubGeneration = demoGen),
                        knowledge = SpatialKnowledgeWriteModel.demoEntries(KnowledgeKind.Projects).let { demoProjects ->
                            SpatialKnowledgeState(
                                selectedKind = KnowledgeKind.Projects,
                                entries = demoProjects,
                                availableTags = SpatialKnowledgeWriteModel.demoTags(demoProjects),
                            )
                        },
                        savedPrompts = SpatialSavedPromptsState(
                            prompts = SpatialSavedPromptsModel.demoPrompts(localizedContext),
                            supported = true,
                        ),
                        starredMessages = demoStarred,
                        agentLifecycle = SpatialAgentLifecycleState(
                            prefsLoaded = true,
                            archivesSupported = true,
                            archivedSessions = SpatialAgentLifecycleModel.demoArchivedSessions(machines, localizedContext),
                            archivesLoaded = true,
                        ),
                        terminalPanes = SpatialTerminalPanesState(
                            available = true,
                            homeSpaceAvailable = true,
                            openInFolderAvailable = true,
                            newSpaceAvailable = true,
                            canWrite = true,
                        ),
                    )
                }
                swarmBoardCoordinator.seedDemoSummariesLocked()
                sessionStreamCoordinator.attachHubCollectorsLocked(
                    connection = demo,
                    hubGen = demoGen,
                    activeScope = childScope,
                    chatTransport = demoTransport,
                    hubScope = demo.hubScope,
                )
                noticeCollectorJob?.cancel()
                noticeCollectorJob = childScope.launch {
                    demo.notices.collect { note ->
                        synchronized(runtime.hubStorageLock) {
                            if (runtime.lifecycleGen != demoGen || runtime.activeDemoHub !== demo) return@collect
                            state.update { it.copy(bannerNotice = note) }
                        }
                    }
                }
            }

            initialAssistant?.key?.let { key ->
                sessionStreamCoordinator.loadSessionItemsFor(key, demoGen, demoTransport, demo.hubScope, childScope)
            }
            initialAgent?.key?.let { key ->
                sessionStreamCoordinator.loadSessionItemsFor(key, demoGen, demoTransport, demo.hubScope, childScope)
                onEnsureTerminalPreview(key, demoGen, false)
            }

            if (runtime.isCurrentHubGen(demoGen)) {
                demo.reconnect()
            }
        }
    }

    fun exitDemo() {
        val previousResources = synchronized(runtime.hubStorageLock) {
            val resources = teardownActiveHubLocked(cancelPairing = true)
            state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    spatialAppearance = it.spatialAppearance,
                    spatialTypographyScale = it.spatialTypographyScale,
                    sidebarCollapsed = it.sidebarCollapsed,
                    overviewWindowOpen = it.overviewWindowOpen,
                    overviewExcludedByFocus = runtime.overviewExcludedByFocus,
                    overviewFocusEpoch = runtime.overviewFocusEpoch,
                    detachedFocusEpoch = sessionStreamCoordinator.detachedFocusEpochLocked(),
                    remoteScreenFocusEpoch = runtime.remoteScreenFocusEpoch,
                    savedWorkspace = null,
                    customDeskPresets = emptyList(),
                    activeCustomDeskPresetId = null,
                    workspaceMode = WorkspaceMode.Unpaired,
                    swarmBoard = SpatialSwarmBoardState(hubGeneration = runtime.lifecycleGen),
                    machineTelemetry = SpatialMachineTelemetryState(hubGeneration = runtime.lifecycleGen),
                    machineManagement = SpatialMachineManagementState(hubGeneration = runtime.lifecycleGen),
                    serverSettings = SpatialServerSettingsState(hubGeneration = runtime.lifecycleGen),
                    assistantThreads = SpatialAssistantThreadsState(hubGeneration = runtime.lifecycleGen),
                    assistantMemory = SpatialAssistantMemoryState(hubGeneration = runtime.lifecycleGen),
                    assistantRoutines = SpatialAssistantRoutinesState(hubGeneration = runtime.lifecycleGen),
                    assistantModels = SpatialAssistantModelsState(hubGeneration = runtime.lifecycleGen),
                    assistantGovernance = SpatialAssistantGovernanceState(hubGeneration = runtime.lifecycleGen),
                )
            }
            resources
        }
        onFinalizeCancelVoice(previousResources.voiceCutoffToken)
        previousResources.demoHub?.close()
        previousResources.liveConnection?.close()
        probeLocalMacHub()
    }

    fun onQrPairingScanned(context: Context, scannedText: String) {
        val parsed = PairingInputParser.parse(scannedText)
        if (parsed == null) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        val app = context.applicationContext
        runtime.appContext = app
        synchronized(runtime.hubStorageLock) {
            if (queueReplacementIfPaired(parsed, SecureHubStore.hasStoredHub(app))) return
            pairWithParsed(context = app, parsed = parsed, isAutoPair = false)
        }
    }

    fun queueReplacementIfPaired(parsed: ParsedPairingInput, hasStoredHub: Boolean): Boolean =
        synchronized(runtime.hubStorageLock) {
            if (!hasStoredHub && state.value.workspaceMode !is WorkspaceMode.Live) return@synchronized false
            if (pendingExternalPairing == null) {
                pendingExternalPairing = parsed
                state.update {
                    it.copy(
                        pendingPairLinkConfirmation = parsed.url,
                        settingsOpen = true,
                        settingsSection = SettingsSection.Connection,
                        pairingStatus = PairingStatus.Idle,
                    )
                }
            }
            true
        }

    fun confirmPendingPairLink(context: Context) {
        synchronized(runtime.hubStorageLock) {
            val parsed = pendingExternalPairing ?: return
            pairWithParsed(context.applicationContext, parsed, isAutoPair = false)
        }
    }

    fun dismissPendingPairLink() {
        synchronized(runtime.hubStorageLock) {
            pendingExternalPairing = null
            state.update { it.copy(pendingPairLinkConfirmation = null) }
        }
    }

    fun pairFromInputs(
        context: Context,
        rawLink: String = state.value.pairingLinkInput,
        manualToken: String = state.value.pairingTokenInput,
    ) {
        val app = context.applicationContext
        runtime.appContext = app
        val parsed = PairingInputParser.parse(rawLink, manualToken)
        if (parsed == null) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        pairWithParsed(context = app, parsed = parsed, isAutoPair = false)
    }

    private fun pairWithParsed(
        context: Context,
        parsed: ParsedPairingInput,
        isAutoPair: Boolean,
    ) {
        startPairing(context, isAutoPair, passwordLogin = false) { parsed }
    }

    private fun startPairing(
        context: Context,
        isAutoPair: Boolean,
        passwordLogin: Boolean,
        resolveInput: suspend () -> ParsedPairingInput,
    ) {
        val stage = when {
            passwordLogin -> "password_login"
            isAutoPair -> "auto_pair"
            else -> "probe"
        }
        synchronized(runtime.hubStorageLock) {
            dismissPendingPairLink()
            pairing.start(defaultScope) { attempt ->
                pairing.whileCurrent(attempt) {
                    state.update {
                        it.copy(
                            autoPairingInProgress = isAutoPair,
                            settingsOpen = if (isAutoPair) false else it.settingsOpen,
                            activeWebDestination = if (isAutoPair) null else it.activeWebDestination,
                            pairingStatus = PairingStatus.Connecting(stage),
                        )
                    }
                } ?: return@start
                try {
                    val parsed = resolveInput()
                    currentCoroutineContext().ensureActive()
                    completePairingWithParsed(context, parsed, attempt, isAutoPair)
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (error: Exception) {
                    pairing.whileCurrent(attempt) {
                        state.update {
                            it.copy(
                                pairingStatus = PairingStatus.Failed(
                                    SpatialErrorFormatting.formatPairingFailure(error, it.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                } finally {
                    pairing.whileCurrent(attempt) {
                        state.update { it.copy(autoPairingInProgress = false) }
                    }
                }
            }
        }
    }

    private suspend fun completePairingWithParsed(
        context: Context,
        parsed: ParsedPairingInput,
        attempt: Job,
        isAutoPair: Boolean,
    ) {
        val isLoopbackInitiated = PairingInputParser.isLoopbackPairing(parsed)
        val paired = pairThroughWay(parsed, attempt)
        val activation = pairing.whileCurrent(attempt) {
            val allowedUrls = SpatialHubEndpoints.pairedHubUrls(paired, SecureHubStore.load(context), isLoopbackInitiated)
            if (allowedUrls.isEmpty()) {
                state.update {
                    it.copy(
                        autoPairingInProgress = false,
                        pairingStatus = PairingStatus.Failed("invalid_hub_endpoint"),
                    )
                }
                return@whileCurrent null
            }
            val primaryAddress = allowedUrls.first()
            val filteredCandidates = allowedUrls.drop(1)
            val persisted = persistPairedHub(
                context = context,
                hubId = paired.hubId,
                address = primaryAddress,
                token = paired.token,
                fingerprint = paired.fingerprint,
                deviceId = paired.deviceId,
                candidates = filteredCandidates,
                systemOrigins = paired.systemOrigins,
            )
            if (!persisted) {
                state.update {
                    it.copy(
                        autoPairingInProgress = false,
                        pairingStatus = PairingStatus.Failed("secure_storage_unavailable"),
                    )
                }
                return@whileCurrent null
            }
            connectLiveHubLocked(
                hubId = paired.hubId,
                address = primaryAddress,
                token = paired.token,
                fingerprint = paired.fingerprint,
                deviceId = paired.deviceId,
                candidates = filteredCandidates,
                systemOrigins = paired.systemOrigins,
                landOnAssistant = isAutoPair,
            )
        } ?: return
        onFinalizeCancelVoice(activation.previousResources.voiceCutoffToken)
        activation.previousResources.demoHub?.close()
        activation.previousResources.liveConnection?.close()
        activateLiveConnectionIfCurrent(activation)
    }

    private suspend fun pairThroughWay(parsed: ParsedPairingInput, attempt: Job): PairedHub = sshTunnel.pair(
        addresses = listOf(parsed.url) + parsed.alternates,
        loopbackLink = PairingInputParser.isLoopbackPairing(parsed),
        onTunnel = {
            pairing.whileCurrent(attempt) {
                state.update { it.copy(pairingStatus = PairingStatus.Connecting(SpatialAppController.SSH_TUNNEL_STAGE)) }
            }
        },
    ) { addresses, onStage -> redeemPairing(parsed, addresses, attempt, onStage) }

    private suspend fun redeemPairing(
        parsed: ParsedPairingInput,
        addresses: List<String>,
        attempt: Job,
        onStage: (PairingStage) -> Unit,
    ): PairedHub = HubPairingClient(
        expectedHubId = parsed.hubId,
        fingerprint = parsed.fingerprint,
        addresses = addresses,
        version = BuildConfig.VERSION_NAME,
        systemOrigins = parsed.systemOrigins,
    ).use { client ->
        client.pair(
            token = parsed.token,
            deviceName = SpaceProSshTunnel.DEVICE_NAME,
            deviceId = parsed.deviceId,
        ) { progress ->
            onStage(progress.stage)
            pairing.whileCurrent(attempt) {
                state.update { it.copy(pairingStatus = PairingStatus.Connecting(progress.stage.name)) }
            }
        }
    }

    fun applySshRoute() {
        val (connection, tunnels) = synchronized(runtime.hubStorageLock) {
            val connection = runtime.activeLiveConnection ?: return
            val hubId = runtime.activeHubId ?: return
            val address = runtime.activeHubUrl ?: return
            connection to sshTunnel.tunnelsFor(hubId, address)
        }
        connection.updateTunnels(tunnels)
    }

    fun disconnectHub(context: Context) {
        val app = context.applicationContext
        runtime.appContext = app
        var previousHubId: String? = null
        val previousResources = synchronized(runtime.hubStorageLock) {
            previousHubId = runtime.activeHubId
            val resources = teardownActiveHubLocked(cancelPairing = true)
            clearPersistedHub(app)
            state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    spatialAppearance = it.spatialAppearance,
                    spatialTypographyScale = it.spatialTypographyScale,
                    sidebarCollapsed = it.sidebarCollapsed,
                    overviewWindowOpen = it.overviewWindowOpen,
                    overviewExcludedByFocus = runtime.overviewExcludedByFocus,
                    overviewFocusEpoch = runtime.overviewFocusEpoch,
                    detachedFocusEpoch = sessionStreamCoordinator.detachedFocusEpochLocked(),
                    remoteScreenFocusEpoch = runtime.remoteScreenFocusEpoch,
                    savedWorkspace = null,
                    customDeskPresets = emptyList(),
                    activeCustomDeskPresetId = null,
                    workspaceMode = WorkspaceMode.Unpaired,
                    swarmBoard = SpatialSwarmBoardState(hubGeneration = runtime.lifecycleGen),
                    machineTelemetry = SpatialMachineTelemetryState(hubGeneration = runtime.lifecycleGen),
                    machineManagement = SpatialMachineManagementState(hubGeneration = runtime.lifecycleGen),
                    serverSettings = SpatialServerSettingsState(hubGeneration = runtime.lifecycleGen),
                    assistantThreads = SpatialAssistantThreadsState(hubGeneration = runtime.lifecycleGen),
                    assistantMemory = SpatialAssistantMemoryState(hubGeneration = runtime.lifecycleGen),
                    assistantRoutines = SpatialAssistantRoutinesState(hubGeneration = runtime.lifecycleGen),
                    assistantModels = SpatialAssistantModelsState(hubGeneration = runtime.lifecycleGen),
                    assistantGovernance = SpatialAssistantGovernanceState(hubGeneration = runtime.lifecycleGen),
                )
            }
            resources
        }
        onFinalizeCancelVoice(previousResources.voiceCutoffToken)
        previousResources.demoHub?.close()
        previousResources.liveConnection?.close()
        previousHubId?.let { sshTunnel.ways.close(it) }
        probeLocalMacHub()
    }

    private fun connectLiveHubLocked(
        hubId: String,
        address: String,
        token: String,
        fingerprint: String?,
        deviceId: String?,
        candidates: List<String> = emptyList(),
        systemOrigins: Set<String> = emptySet(),
        landOnAssistant: Boolean = false,
    ): LiveHubActivation? {
        val allowedUrls = SpatialHubEndpoints.filterAllowedHubUrls(address, candidates)
        if (allowedUrls.isEmpty()) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_hub_endpoint")) }
            return null
        }
        val activeAddress = allowedUrls.first()
        val previousResources = teardownActiveHubLocked(cancelPairing = false)
        val hubGen = runtime.lifecycleGen
        val childScope = runtime.createHubCoroutineScopeLocked(defaultScope)
        val hubScope = HubScope(hubId, UUID.randomUUID().toString())
        val endpoints = allowedUrls.map { Endpoint(it, if (PairingInputParser.isLoopbackUrl(it)) "lan" else "manual") }
        val config = HubConnectionConfig(
            hubId = hubId,
            fingerprint = fingerprint,
            token = token,
            endpoints = endpoints,
            version = BuildConfig.VERSION_NAME,
            systemOrigins = systemOrigins,
            deviceId = deviceId,
            // R21-P1-7 / R34-P1-2: Subscribe to hub `managers` roster pushes and `extension_operations` lifecycle
            // events so remote default-manager changes or remote uninstalls immediately invalidate local trust authority!
            clientFeatures = setOf("managers", "extension_operations"),
            tunnels = sshTunnel.tunnelsFor(hubId, activeAddress),
        )
        lateinit var chatTransport: HubChatTransport
        lateinit var messageTransport: HttpMessageTransport
        lateinit var terminalTransport: HubTerminalTransport
        lateinit var inboxTransport: HttpInboxAssistantTransport
        val connection = OkHttpHubConnection(
            config = config,
            initialNetwork = lastKnownNetwork,
            onReady = { conn ->
                // Reset any stale prior-socket grants ONCE while preserving terminals already subscribed on this
                // exact socket generation, and immediately resubscribe remaining tracked terminals BEFORE HTTP
                // hydration starts so slow HTTP calls or the 8s onReady timeout never strand terminal streams.
                val readySockGen = conn.currentHello.value?.generation
                terminalCoordinator.onSocketReconnectReset(hubGen, preserveSocketGen = readySockGen)
                for (key in sessionStreamCoordinator.trackedTerminalsSnapshot()) {
                    if (!runtime.isCurrentLiveConnection(hubGen, conn)) break
                    if (terminalCoordinator.isSubscribedOnCurrentSocket(key)) continue
                    sessionStreamCoordinator.subscribeTerminalIfStillTracked(
                        hubGen = hubGen,
                        connection = conn,
                        terminalTransport = terminalTransport,
                        sessionKey = key,
                        isReconnect = true,
                    )
                }
                swarmBoardCoordinator.onHubReconnected(hubGen)
                // R21-P1-7 / R30-P1-1 / R31-P1-1: Advance extension listing authority generation on reconnect so any
                // pre-disconnect listing completing later cannot restore extensionsAuthoritative=true!
                synchronized(runtime.hubStorageLock) {
                    if (runtime.isCurrentLiveConnection(hubGen, conn)) {
                        parityCoordinator.invalidateExtensionsAuthorityLocked()
                        // R50-P1-2: Extension operation events are not replayed across reconnects; clear historical
                        // alias mappings on reconnect so missed uninstall+reinstall cannot misclassify a new package!
                        extensionsCoordinator?.clearRenamedAliasesOnReconnectLocked(hubGen)
                        // R56-P1-5: Invalidate undispatched uninstall consent (including concrete detail prompts!)
                        // on actual socket reconnect so missed operation events cannot let stale consent delete a
                        // replaced installation, while keeping ordinary ManagersEvent roster notifications distinct!
                        extensionMarketsCoordinator?.onSocketReconnectedLocked(hubGen)
                        // Wave 45 P1-1: Invalidate live destructive computer removal consent on socket reconnect
                        // until fresh roster authority is observed on the replacement socket generation.
                        machineManagementCoordinator?.onSocketReconnectedLocked(hubGen, conn, readySockGen)
                        // R53-P2-14: Reset bounded deferred clear-guard retry budget across WebSocket reconnect!
                        resetDeferredClearGuardRetryOnReconnectLocked(hubGen)
                    }
                }
                assistantGovernanceCoordinator?.onManagersRosterInvalidated(hubGen)
                assistantModelsCoordinator?.onManagersRosterInvalidated(hubGen)
                extensionMarketsCoordinator?.onManagersRosterInvalidated(hubGen)
                extensionsCoordinator?.onManagersRosterInvalidated(hubGen)
                // R55-P1-1 / R56-P1-2: Publish socket readiness to extension coordinators ONLY AFTER reconnect and
                // roster invalidation have completed so detail writes and uninstalls cannot start in the startup window!
                synchronized(runtime.hubStorageLock) {
                    if (runtime.isCurrentLiveConnection(hubGen, conn) && conn.currentHello.value?.generation == readySockGen) {
                        extensionsCoordinator?.markSocketReadyLocked(hubGen, conn, readySockGen)
                        extensionMarketsCoordinator?.markSocketReadyLocked(hubGen, conn, readySockGen)
                        machineManagementCoordinator?.markSocketReadyLocked(hubGen, conn, readySockGen)
                    }
                }
                refreshLiveSnapshot(
                    hubGen = hubGen,
                    connection = conn,
                    hubScope = hubScope,
                    childScope = childScope,
                    chatTransport = chatTransport,
                    messageTransport = messageTransport,
                    terminalTransport = terminalTransport,
                    inboxTransport = inboxTransport,
                )
            },
            connectOnCreation = false,
            ways = sshTunnel.ways,
        )
        chatTransport = HubChatTransport(connection)
        messageTransport = HttpMessageTransport(hubScope, connection, childScope)
        terminalTransport = HubTerminalTransport(connection)
        inboxTransport = HttpInboxAssistantTransport(hubId, connection) { runtime.isCurrentLiveConnection(hubGen, connection) }
        val inboxActionsTransport = HttpInboxActionsTransport(
            client = connection.http.client,
            endpoint = { (connection.route.value?.endpoint?.url ?: throw HubFailure(HubError.NoNetwork)).toHttpUrl() },
            token = token,
            isCurrent = { runtime.isCurrentLiveConnection(hubGen, connection) },
        )
        val tasksApi = HttpTasksApi(connection)
        val extensionMgmt = HttpExtensionManagement(connection, flowOf(true))
        val composerService = HttpChatComposerService(
            hubScope,
            messageTransport,
            connection,
            token,
            onRetryDelivery = { _, _, _, _ -> },
            onPairingExpired = {},
            isCurrent = { runtime.activeHubScope === hubScope },
        )

        runtime.activeLiveConnection = connection
        runtime.activeWebViewAuth = HubWebViewAuth(connection)
        runtime.activeUrlSigner = HubUrlSigner(connection)
        runtime.activeChatTransport = chatTransport
        runtime.activeMessageTransport = messageTransport
        runtime.activeComposerService = composerService
        runtime.activeImageLimits = { connection.imageLimits.value }
        runtime.activeTerminalTransport = terminalTransport
        runtime.activeInboxTransport = inboxTransport
        runtime.activeInboxActionsTransport = inboxActionsTransport
        runtime.activeTasksApi = tasksApi
        runtime.activeReviewApi = HttpReviewApi(connection) { runtime.isCurrentLiveConnection(hubGen, connection) }
        runtime.activeExtensionManagement = extensionMgmt
        runtime.activeHubScope = hubScope
        runtime.activeHubId = hubId
        runtime.activeHubUrl = activeAddress
        runtime.activeCandidates = allowedUrls.drop(1)
        runtime.activeToken = token
        runtime.activeDeviceId = deviceId
        runtime.activeFingerprint = fingerprint
        runtime.activeSystemOrigins = systemOrigins

        val initialWebAccess = runtime.resolveHubWebAccessLocked()
        val savedHubWorkspace = runtime.appContext?.let { SpatialWorkspacePrefs.load(it, hubId) }
        val savedHubCustomPresets = runtime.appContext?.let {
            SpatialWorkspacePrefs.loadCustomPresets(it, hubId)
        }.orEmpty()

        state.update { current ->
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live(activeAddress, hubId, ConnectionState.Connecting),
                primaryDestination = if (landOnAssistant) PrimaryDestination.Assistant else current.primaryDestination,
                selectedLanguageTag = current.selectedLanguageTag,
                spatialAppearance = current.spatialAppearance,
                spatialTypographyScale = current.spatialTypographyScale,
                sidebarCollapsed = savedHubWorkspace?.sidebarCollapsed ?: current.sidebarCollapsed,
                overviewWindowOpen = current.overviewWindowOpen,
                overviewExcludedByFocus = runtime.overviewExcludedByFocus,
                overviewFocusEpoch = runtime.overviewFocusEpoch,
                detachedFocusEpoch = sessionStreamCoordinator.detachedFocusEpochLocked(),
                savedWorkspace = savedHubWorkspace,
                activeDeskPreset = null,
                customDeskPresets = savedHubCustomPresets,
                activeCustomDeskPresetId = null,
                hubWebAccess = initialWebAccess,
                localHubProbe = current.localHubProbe.copy(probing = false),
                remoteScreenCredentials = RemoteScreenTargets.credentialsFor(initialWebAccess, activeAddress, token, fingerprint, systemOrigins),
                remoteScreenFocusEpoch = runtime.remoteScreenFocusEpoch,
                swarmBoard = SpatialSwarmBoardState(hubGeneration = hubGen),
                machineTelemetry = SpatialMachineTelemetryState(hubGeneration = hubGen),
                machineManagement = SpatialMachineManagementState(hubGeneration = hubGen),
                serverSettings = SpatialServerSettingsState(hubGeneration = hubGen),
            )
        }

        sessionStreamCoordinator.attachHubCollectorsLocked(
            connection = connection,
            hubGen = hubGen,
            activeScope = childScope,
            chatTransport = chatTransport,
            hubScope = hubScope,
        )
        connectionStateJob?.cancel()
        connectionStateJob = childScope.launch {
            connection.state.collect { connState ->
                var reviewsToRefresh = emptyList<SessionKey>()
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return@collect
                    val revoked = connState == ConnectionState.Revoked
                    if (revoked) {
                        invalidateOnLiveRevocationLocked()
                    }
                    // R31-P1-1: Advance listing-specific authority generation on connection loss so any in-flight
                    // pre-disconnect listing cannot restore extensionsAuthoritative=true when it later finishes!
                    if (connState != ConnectionState.Online) {
                        parityCoordinator.invalidateExtensionsAuthorityLocked()
                    }
                    val machineMgmtConnTransition = if (!revoked) {
                        machineManagementCoordinator?.prepareConnectionStateTransitionLocked(hubGen, connection, connState)
                    } else {
                        null
                    }
                    val refreshedWeb = runtime.resolveHubWebAccessLocked()
                    state.update { current ->
                        val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                        val liveUrl = connection.route.value?.endpoint?.url ?: mode.hubAddress
                        if (connState == ConnectionState.Online) {
                            reviewsToRefresh = current.sessionReviews.entries
                                .filter { (_, st) -> st.status?.running == true || st.error != null || st.pickerOpen }
                                .map { it.key }
                        }
                        val updatedCreds = RemoteScreenTargets.credentialsFor(refreshedWeb, liveUrl, token, fingerprint, systemOrigins)
                        val updatedTargets = RemoteScreenTargets.rehydrateForRoute(
                            targets = current.remoteScreenTargets,
                            credentials = updatedCreds,
                        )
                        runtime.invalidateRemoteScreenPhasesForRouteChangeLocked(
                            previousTargets = current.remoteScreenTargets,
                            updatedTargets = updatedTargets,
                            previousCredentials = current.remoteScreenCredentials,
                            updatedCredentials = updatedCreds,
                        )
                        current.copy(
                            workspaceMode = mode.copy(hubAddress = liveUrl, connectionState = connState),
                            hubWebAccess = refreshedWeb,
                            remoteScreenCredentials = updatedCreds,
                            remoteScreenTargets = updatedTargets,
                            remoteScreenRouteEpoch = runtime.remoteScreenRouteEpoch,
                            // R30-P1-1: Invalidate installed-extension authority whenever the hub connection drops or reconnects.
                            hubParity = if (connState != ConnectionState.Online && current.hubParity.extensionsAuthoritative) {
                                current.hubParity.copy(extensionsAuthoritative = false)
                            } else {
                                current.hubParity
                            },
                            serverSettings = if (revoked) SpatialServerSettingsState(hubGeneration = hubGen) else current.serverSettings,
                            machineManagement = if (revoked) {
                                SpatialMachineManagementState(hubGeneration = hubGen)
                            } else {
                                machineManagementCoordinator?.applyConnectionStateTransition(
                                    current.machineManagement,
                                    machineMgmtConnTransition,
                                ) ?: current.machineManagement
                            },
                        )
                    }
                }
                reviewsToRefresh.forEach(onRefreshSessionReview)
            }
        }
        featureStateJob?.cancel()
        featureStateJob = childScope.launch {
            connection.serverFeatures.collect { features ->
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return@collect
                    state.update { it.copy(hubFeatures = features) }
                    machineManagementCoordinator?.onHubFeaturesUpdatedLocked(hubGen, features)
                }
                starredMessagesCoordinator.onHubFeaturesChanged()
                agentLifecycleCoordinator.onHubFeaturesChanged(features, hubGen)
                terminalPanesCoordinator.onHubFeaturesChanged(features, hubGen)
            }
        }
        tunnelStatusJob?.cancel()
        tunnelStatusJob = childScope.launch {
            combine(connection.state, connection.tunnel) { connState, tunnel -> (connState == ConnectionState.Online) to (tunnel != null) }
                .collect { (online, routed) ->
                    synchronized(runtime.hubStorageLock) {
                        if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return@collect
                        sshTunnel.show(hubId, online, routed)
                    }
                }
        }
        sshTunnel.show(hubId)
        socketHelloJob?.cancel()
        socketHelloJob = childScope.launch {
            connection.currentHello.collect { hello ->
                synchronized(runtime.hubStorageLock) {
                    if (runtime.isCurrentLiveConnection(hubGen, connection)) {
                        extensionsCoordinator?.onSocketHelloChangedLocked(hubGen, connection, hello?.generation)
                        extensionMarketsCoordinator?.onSocketHelloChangedLocked(hubGen, connection, hello?.generation)
                        machineManagementCoordinator?.onSocketHelloChangedLocked(hubGen, connection, hello?.generation)
                    }
                }
                // Reset terminal grants ONLY when the underlying socket actually drops (`hello == null`),
                // never on temporary slow-ping `Connecting` degradation of the same live socket.
                if (hello == null) {
                    terminalCoordinator.onSocketReconnectReset(hubGen, onlyIfDisconnected = true)
                }
            }
        }
        routeStateJob?.cancel()
        routeStateJob = childScope.launch {
            connection.route.collect { route ->
                val url = route?.endpoint?.url
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return@collect
                    serverSettingsCoordinator.onHubRouteChangedLocked(hubGen)
                    if (url != null) {
                        agentModesCoordinator.onHubRouteChangedLocked(hubGen, url)
                        val refreshedWeb = runtime.resolveHubWebAccessLocked()
                        val updatedCredentials = RemoteScreenTargets.credentialsFor(refreshedWeb, url, token, fingerprint, systemOrigins)
                        state.update { current ->
                            val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                            val updatedTargets = RemoteScreenTargets.rehydrateForRoute(
                                targets = current.remoteScreenTargets,
                                credentials = updatedCredentials,
                            )
                            runtime.invalidateRemoteScreenPhasesForRouteChangeLocked(
                                previousTargets = current.remoteScreenTargets,
                                updatedTargets = updatedTargets,
                                previousCredentials = current.remoteScreenCredentials,
                                updatedCredentials = updatedCredentials,
                            )
                            current.copy(
                                workspaceMode = mode.copy(hubAddress = url),
                                hubWebAccess = refreshedWeb,
                                remoteScreenCredentials = updatedCredentials,
                                remoteScreenTargets = updatedTargets,
                                remoteScreenRouteEpoch = runtime.remoteScreenRouteEpoch,
                            )
                        }
                    }
                }
            }
        }
        return LiveHubActivation(
            generation = hubGen,
            connection = connection,
            previousResources = previousResources,
        )
    }

    internal fun currentSnapshotSeqForTest(): Long = synchronized(runtime.hubStorageLock) { snapshotSeq }

    /**
     * Invalidates in-flight snapshot authority, cancels pending snapshot refreshes, and clears
     * server-settings & machine-management caches/jobs when a live connection transitions to
     * `ConnectionState.Revoked`. Caller MUST hold [runtime.hubStorageLock].
     */
    internal fun invalidateOnLiveRevocationLocked() {
        snapshotSeq += 1L
        snapshotRefreshJob?.cancel()
        snapshotRefreshJob = null
        parityCoordinator.invalidateOnLiveRevocationLocked()
        machineMetricsCoordinator.invalidateOnLiveRevocationLocked()
        serverSettingsCoordinator.clearLocked()
        machineManagementCoordinator?.clearLocked()
    }

    /**
     * Canonical production acceptance gate for an HTTP snapshot's machines list under [runtime.hubStorageLock]:
     * rejects older snapshot machines whenever a newer live `MachinesEvent`, accepted snapshot, or local mutation
     * has already advanced `machinesEventSeq` or `machinesRosterAuthoritySeq`.
     */
    internal fun acceptSnapshotMachinesLocked(
        machines: List<Machine>?,
        startMachinesEventSeq: Long?,
        startRosterAuthoritySeq: Long?,
    ): List<Machine>? {
        val eventsMatch = startMachinesEventSeq == null || runtime.machinesEventSeq == startMachinesEventSeq
        val rosterMatch = startRosterAuthoritySeq == null || runtime.machinesRosterAuthoritySeq == startRosterAuthoritySeq
        return if (eventsMatch && rosterMatch) machines else null
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun reconcileLiveSnapshotLocked(
        machines: List<Machine>?,
        sessions: List<Session>?,
        interactions: List<Interaction>?,
        mainAssistantId: String? = null,
        expectedSnapshotSeq: Long? = null,
        sourceSocketGen: Long? = null,
        snapshotStartRosterSeq: Long? = null,
    ): SnapshotReconcileResult {
        val isRevokedLive = (state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Revoked ||
            runtime.activeLiveConnection?.state?.value == ConnectionState.Revoked
        if (isRevokedLive || (expectedSnapshotSeq != null && snapshotSeq != expectedSnapshotSeq)) {
            return SnapshotReconcileResult(
                newlySelectedAssistant = null,
                departedSubscriptions = null,
                reviewerChanged = false,
                nextReviewerKey = null,
                sessionsToSubscribe = emptyList(),
                terminalsToResubscribe = emptyList(),
                confirmedRemovalKeys = emptyList(),
                promotedTerminalKeys = emptyList(),
                applied = false,
            )
        }
        var newlySelectedAssistant: SessionKey? = null
        var departedReviewerKey: SessionKey? = null
        var nextReviewerKey: SessionKey? = null
        var reviewerChanged = false
        val previousSessions = state.value.sessions
        // Reconcile against RAW authoritative Hub sessions first so preserved Starred stubs cannot mask removals (P1-#5).
        val confirmedRemovals = if (sessions != null) {
            agentModesCoordinator.reconcileSessionsLocked(sessions, complete = true)
            agentLifecycleCoordinator.reconcileSessionsLocked(sessions, complete = true)
        } else {
            emptyList()
        }
        if (confirmedRemovals.isNotEmpty()) {
            confirmedRemovals.forEach { runtime.searchOpenedSessions.remove(it) }
        }
        val mergedSessions = sessions?.let { runtime.mergePreservedSearchSessionsLocked(it) }
        val effectiveMainId = mainAssistantId?.takeIf(String::isNotBlank) ?: state.value.mainAssistantSessionId
        val initialAssistant = mergedSessions?.firstOrNull { it.assistant && it.sessionId == effectiveMainId }
            ?: mergedSessions?.firstOrNull { it.assistant }
        val managementReconcileDelta = if (machines != null) {
            runtime.machinesRosterAuthoritySeq += 1L
            machineManagementCoordinator?.prepareMachinesReconcileLocked(
                expectedHubGen = runtime.lifecycleGen,
                curState = state.value,
                machines = machines,
                sourceSocketGen = sourceSocketGen,
                isFromEventStream = false,
                snapshotStartRosterSeq = snapshotStartRosterSeq,
            )
        } else {
            null
        }
        val telemetryReconcileDelta = if (machines != null) {
            machineMetricsCoordinator.prepareMachinesReconcileLocked(
                expectedHubGen = runtime.lifecycleGen,
                current = state.value,
                machines = machines,
            )
        } else {
            null
        }
        state.update { current ->
            val selected = current.selectedAssistantSessionKey ?: initialAssistant?.key
            newlySelectedAssistant = selected.takeIf { current.selectedAssistantSessionKey == null }
            val withMachines = if (machines != null) {
                val remoteReconciled = runtime.reconcileMachinesForRemoteScreenLocked(current, machines)
                val mgmtReconciled = if (managementReconcileDelta != null && machineManagementCoordinator != null) {
                    machineManagementCoordinator.applyMachinesReconcileDelta(remoteReconciled, managementReconcileDelta)
                } else {
                    remoteReconciled
                }
                if (telemetryReconcileDelta != null) {
                    machineMetricsCoordinator.applyMachinesReconcileDelta(mgmtReconciled, telemetryReconcileDelta)
                } else {
                    mgmtReconciled
                }
            } else {
                current
            }
            val refreshed = withMachines.copy(
                sessions = mergedSessions ?: withMachines.sessions,
                mainAssistantSessionId = mainAssistantId?.takeIf(String::isNotBlank) ?: withMachines.mainAssistantSessionId,
                selectedAssistantSessionKey = selected,
            )
            val updated = if (interactions == null) refreshed else refreshed.withPendingInteractions(interactions)
            val previousKey = sessionStreamCoordinator.subwindowSessionKey(current)
            nextReviewerKey = sessionStreamCoordinator.subwindowSessionKey(updated)
            reviewerChanged = interactions != null && current.subwindowMode is SubwindowMode.NeedsYouReviewer &&
                (updated.subwindowMode != current.subwindowMode || previousKey != nextReviewerKey)
            departedReviewerKey = previousKey?.takeIf { reviewerChanged && it != nextReviewerKey }
            updated
        }
        val departed = departedReviewerKey?.let { sessionStreamCoordinator.buildCleanupDeltaLocked(listOf(it)) }
        val promotedTerminals = if (sessions != null) {
            sessionStreamCoordinator.findPromotedStubTerminalsLocked(previousSessions)
        } else {
            emptyList()
        }
        val subPair = synchronized(runtime.terminalGridsLock) {
            sessionStreamCoordinator.snapshotAndTrackReconnectLocked(
                newlySelectedAssistant = newlySelectedAssistant,
                reviewerChanged = reviewerChanged,
                nextReviewerKey = nextReviewerKey,
            )
        }
        return SnapshotReconcileResult(
            newlySelectedAssistant = newlySelectedAssistant,
            departedSubscriptions = departed,
            reviewerChanged = reviewerChanged,
            nextReviewerKey = nextReviewerKey,
            sessionsToSubscribe = subPair.first,
            terminalsToResubscribe = subPair.second,
            confirmedRemovalKeys = confirmedRemovals,
            promotedTerminalKeys = promotedTerminals,
        )
    }

    suspend fun refreshLiveSnapshot(
        hubGen: Long,
        connection: OkHttpHubConnection,
        hubScope: HubScope,
        childScope: CoroutineScope,
        chatTransport: ChatTransport,
        messageTransport: HttpMessageTransport,
        terminalTransport: persona.core.contracts.api.TerminalTransport,
        inboxTransport: HttpInboxAssistantTransport,
        driftRetryAttempt: Int = 0,
    ): Boolean {
        val fetchSnapshotSeq: Long
        val startMachinesSeq: Long
        val startRosterAuthoritySeq: Long
        val startInteractionsSeq: Long
        synchronized(runtime.hubStorageLock) {
            val isRevokedLive = connection.state.value == ConnectionState.Revoked ||
                (state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Revoked
            if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection || isRevokedLive) return false
            snapshotSeq += 1L
            fetchSnapshotSeq = snapshotSeq
            startMachinesSeq = runtime.machinesEventSeq
            startRosterAuthoritySeq = runtime.machinesRosterAuthoritySeq
            startInteractionsSeq = runtime.interactionsEventSeq
        }
        val startMachinesSocketGen = connection.currentHello.value?.generation
        // Parallel snapshot hydration cuts reconnect latency up to 4x vs sequential fetches.
        // R30-P2-8: Capture full-session fetch order & baselines INSIDE the sessions child immediately before dispatch!
        val (machines, sessionsFetch, interactions, assistantInfo) = coroutineScope {
            val m = async { runCatching { chatTransport.machines() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val s = async {
                val baselines = synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection || snapshotSeq != fetchSnapshotSeq) {
                        null
                    } else {
                        val discovery = defaultManagerDiscovery
                        val startHasObserved = discovery == null || discovery.hasObservedLocked(hubGen)
                        val startInvalidated = discovery != null && (!startHasObserved || discovery.isOwnershipInvalidatedLocked(hubGen))
                        val startObservedMgr = if (!startInvalidated) discovery?.observedManagerLocked(hubGen) else null
                        val startObservedEpoch = discovery?.ownerEstablishedSeqLocked(hubGen) ?: 0L
                        SessionsFetchBaselines(
                            fullSnapshotOrderSeq = runtime.nextFullSessionsSnapshotStartSeqLocked(),
                            startEventSeq = runtime.sessionsEventSeq,
                            startLocalPickSeqs = runtime.snapshotLocalCommittedPickSeqsLocked(),
                            startMs = runtime.nowMs(),
                            startObservedDefaultManager = startObservedMgr,
                            startObservedDefaultEpoch = startObservedEpoch,
                            startDefaultOwnershipInvalidated = startInvalidated,
                        )
                    }
                } ?: return@async null
                val raw = runCatching { chatTransport.sessions() }.onFailure { if (it is CancellationException) throw it }.getOrNull()
                Pair(baselines, raw)
            }
            val i = async { runCatching { chatTransport.interactions() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val a = async { runCatching { inboxTransport.assistant() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            Quadruple(m.await(), s.await(), i.await(), a.await())
        }
        val sessions = sessionsFetch?.second
        val sessionBaselines = sessionsFetch?.first
        val startFullSessionsOrderSeq = sessionBaselines?.fullSnapshotOrderSeq ?: 0L
        val startEventSeq = sessionBaselines?.startEventSeq ?: 0L
        val startLocalPickSeqs = sessionBaselines?.startLocalPickSeqs ?: emptyMap()
        val startFullSessionsMs = sessionBaselines?.startMs ?: runtime.nowMs()
        val startObservedDefaultMgr = sessionBaselines?.startObservedDefaultManager
        val startObservedDefaultEpoch = sessionBaselines?.startObservedDefaultEpoch ?: 0L
        val startDefaultInvalidated = sessionBaselines?.startDefaultOwnershipInvalidated ?: false
        val mainAssistantId: String? = (assistantInfo?.get("main") as? JsonPrimitive)?.contentOrNull
        val dictationSettings: HubDictationSettings? = assistantInfo?.let(SpatialParityCodecs::parseHubDictationSettings)
        var needDriftRetry = false
        var sessionsReconciled = false
        var scheduleBeforeImageRecheck = false
        val reconciled = synchronized(runtime.hubStorageLock) {
            val isRevokedLive = connection.state.value == ConnectionState.Revoked ||
                (state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Revoked
            if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection || isRevokedLive) return false
            // Drop stale overlapping or revoked snapshot fetch when authority has advanced.
            if (snapshotSeq != fetchSnapshotSeq) return false
            if (dictationSettings != null) {
                state.update { it.copy(dictationSettings = dictationSettings) }
            }
            // Replay any concurrent WebSocket session/interaction deltas onto the HTTP snapshot AND preserve
            // any newer locally committed HTTP model-pick/restore writes not superseded by WS (R21-P2-7).
            val protectedBeforeImageKeys = HashSet<SessionKey>()
            val expiredClearGuardKeys = HashSet<SessionKey>()
            val retainedClearGuardKeys = HashSet<SessionKey>()
            val wsOnlyConvergedClearKeys = HashSet<SessionKey>()
            val authoritativeSessions = sessions?.let { raw ->
                val replayed = runtime.replaySessionsSinceLocked(raw, startEventSeq)
                if (replayed == null) {
                    needDriftRetry = true
                    null
                } else {
                    val discovery = defaultManagerDiscovery
                    val hasObservedDefault = discovery == null || discovery.hasObservedLocked(hubGen)
                    val observedDefaultMgr = if (hasObservedDefault) discovery?.observedManagerLocked(hubGen) else null
                    val observedDefaultEpoch = discovery?.ownerEstablishedSeqLocked(hubGen) ?: 0L
                    val defaultInvalidated = discovery != null && (!hasObservedDefault || discovery.isOwnershipInvalidatedLocked(hubGen))
                    runtime.overlayUnreplayedLocalModelPicksLocked(
                        replayed = replayed,
                        startLocalPickSeqs = startLocalPickSeqs,
                        observedDefaultManager = observedDefaultMgr,
                        observedDefaultEpoch = observedDefaultEpoch,
                        defaultOwnershipInvalidated = defaultInvalidated,
                        fullSnapshotStartSeq = startFullSessionsOrderSeq,
                        protectedBeforeImageKeysOut = protectedBeforeImageKeys,
                        fullSnapshotStartMs = startFullSessionsMs,
                        expiredClearGuardKeysOut = expiredClearGuardKeys,
                        retainedClearGuardKeysOut = retainedClearGuardKeys,
                        rawSnapshot = raw,
                        wsOnlyConvergedClearKeysOut = wsOnlyConvergedClearKeys,
                        rawFetchStartObservedDefaultManager = startObservedDefaultMgr,
                        rawFetchStartObservedDefaultEpoch = startObservedDefaultEpoch,
                        rawFetchStartDefaultOwnershipInvalidated = startDefaultInvalidated,
                        fullSnapshotStartEventSeq = startEventSeq,
                    )
                }
            }
            if (authoritativeSessions != null) {
                if (protectedBeforeImageKeys.isNotEmpty() || retainedClearGuardKeys.isNotEmpty()) {
                    scheduleBeforeImageRecheck = true
                } else {
                    beforeImageRecheckJob?.cancel()
                    beforeImageRecheckJob = null
                }
            }
            val authoritativeInteractions = interactions?.let { raw ->
                val replayed = runtime.replayInteractionsSinceLocked(raw, startInteractionsSeq)
                if (replayed == null) needDriftRetry = true
                replayed
            }
            sessionsReconciled = authoritativeSessions != null
            // Skip older HTTP machines list if a newer live MachinesEvent, snapshot, or local mutation already committed while the fetch was in flight.
            val authoritativeMachines = acceptSnapshotMachinesLocked(
                machines = machines,
                startMachinesEventSeq = startMachinesSeq,
                startRosterAuthoritySeq = startRosterAuthoritySeq,
            )
            val previousSessionKeys = state.value.sessions.mapTo(HashSet(state.value.sessions.size)) { it.key }
            val result = reconcileLiveSnapshotLocked(
                machines = authoritativeMachines,
                sessions = authoritativeSessions,
                interactions = authoritativeInteractions,
                mainAssistantId = mainAssistantId,
                expectedSnapshotSeq = fetchSnapshotSeq,
                sourceSocketGen = startMachinesSocketGen,
                snapshotStartRosterSeq = startRosterAuthoritySeq,
            )
            if (!result.applied) return false
            // R31-P2-13 / R37-P2-15: Record per-session full-snapshot coverage ONLY for sessions actually converged in
            // authoritativeSessions OR confirmed removed (excluding stale before-image rows protected locally)!
            if (authoritativeSessions != null) {
                val postReconcileKeys = state.value.sessions.mapTo(HashSet(state.value.sessions.size)) { it.key }
                val coveredKeys = HashSet<SessionKey>(authoritativeSessions.size + result.confirmedRemovalKeys.size + previousSessionKeys.size)
                authoritativeSessions.forEach {
                    if (it.key !in protectedBeforeImageKeys) coveredKeys += it.key
                }
                coveredKeys.addAll(result.confirmedRemovalKeys)
                previousSessionKeys.forEach { prevKey ->
                    if (prevKey !in postReconcileKeys) coveredKeys += prevKey
                }
                runtime.recordFullSessionsSnapshotCommittedLocked(startFullSessionsOrderSeq, coveredKeys)
                runtime.observeAuthoritativeSessionsSnapshotLocked(authoritativeSessions, coveredKeys)
                assistantModelsCoordinator?.onAuthoritativeSessionsSnapshotCommittedLocked(
                    hubGen = hubGen,
                    sessions = authoritativeSessions,
                    coveredKeys = coveredKeys,
                    isStaleRetiredPreClearPick = runtime::isPickStaleAgainstClearLocked,
                    onClearConvergedLocked = { key ->
                        // R56-P2-7: When a full snapshot only converged via WS replay over a still-stale raw HTTP
                        // row within TTL, retain the clear guard + retired picks until raw HTTP itself converges!
                        if (key in wsOnlyConvergedClearKeys) {
                            runtime.clearRetiredBeforeImagePicksForWsConvergenceLocked(key)
                        } else {
                            runtime.clearRetiredBeforeImagePicksLocked(key)
                        }
                    },
                    expiredClearGuardKeys = expiredClearGuardKeys,
                )
            }
            result
        }
        if (!runtime.isCurrentLiveConnection(hubGen, connection)) return false
        reconciled.confirmedRemovalKeys.forEach { key ->
            sessionStreamCoordinator.closeSubwindowIfInspecting(hubGen, key)
        }
        messageTransport.onReady()
        reconciled.departedSubscriptions?.let(sessionStreamCoordinator::dispatchWireDelta)
        reconciled.newlySelectedAssistant?.let { key ->
            sessionStreamCoordinator.loadSessionItemsFor(
                sessionKey = key,
                hubGen = hubGen,
                transport = chatTransport,
                hubScope = hubScope,
                activeScope = childScope,
            )
        }
        if (reconciled.reviewerChanged) {
            reconciled.nextReviewerKey?.let { key ->
                sessionStreamCoordinator.loadSessionItemsFor(
                    sessionKey = key,
                    hubGen = hubGen,
                    transport = chatTransport,
                    hubScope = hubScope,
                    activeScope = childScope,
                )
            }
        }
        val alreadyLoading = buildSet {
            reconciled.newlySelectedAssistant?.let(::add)
            if (reconciled.reviewerChanged) reconciled.nextReviewerKey?.let(::add)
        }
        reconciled.sessionsToSubscribe.forEach { key ->
            if (!runtime.isCurrentLiveConnection(hubGen, connection)) return false
            sessionStreamCoordinator.sendSessionSubscribeIfStillTracked(connection, key, hubGen)
            val needsReconnectRecovery = synchronized(runtime.hubStorageLock) {
                runtime.lifecycleGen == hubGen && runtime.activeHubScope === hubScope &&
                    key !in alreadyLoading &&
                    state.value.itemsLoadBySession[key]?.anchored != true &&
                    state.value.itemsLoadBySession[key]?.errorKind != ItemsErrorKind.Unavailable
            }
            if (needsReconnectRecovery) {
                sessionStreamCoordinator.loadSessionItemsFor(
                    sessionKey = key,
                    hubGen = hubGen,
                    transport = chatTransport,
                    hubScope = hubScope,
                    activeScope = childScope,
                )
            }
        }
        reconciled.terminalsToResubscribe.forEach { key ->
            if (!runtime.isCurrentLiveConnection(hubGen, connection)) return false
            if (terminalCoordinator.isSubscribedOnCurrentSocket(key)) return@forEach
            sessionStreamCoordinator.subscribeTerminalIfStillTracked(
                hubGen = hubGen,
                connection = connection,
                terminalTransport = terminalTransport,
                sessionKey = key,
                isReconnect = false,
            )
        }
        reconciled.promotedTerminalKeys.forEach { key ->
            if (!runtime.isCurrentLiveConnection(hubGen, connection)) return false
            onEnsureTerminalPreview(key, hubGen, true)
        }
        parityCoordinator.refreshHubParityFor(hubGen, connection, childScope)
        savedPromptsCoordinator.refreshSavedPrompts()
        starredMessagesCoordinator.refreshStarredOnReconnect()
        agentLifecycleCoordinator.refreshPreferences()
        swarmBoardCoordinator.reconcileVisibility()
        swarmBoardCoordinator.reprobeVisibleSessions(hubGen, force = false)
        if (needDriftRetry && driftRetryAttempt < 1) {
            return refreshLiveSnapshot(
                hubGen = hubGen,
                connection = connection,
                hubScope = hubScope,
                childScope = childScope,
                chatTransport = chatTransport,
                messageTransport = messageTransport,
                terminalTransport = terminalTransport,
                inboxTransport = inboxTransport,
                driftRetryAttempt = driftRetryAttempt + 1,
            )
        }
        if (scheduleBeforeImageRecheck) {
            // R40-P2-14: Schedule one coalesced post-TTL snapshot re-check whenever a before-image guard suppressed
            // an HTTP row so genuine coalesced remote reversals (`unpinned A -> pin A -> remote unpin A`) converge!
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen == hubGen &&
                    runtime.activeLiveConnection === connection &&
                    beforeImageRecheckJob?.isActive != true
                ) {
                    val delayMs = beforeImageRecheckDelayMsForTest.coerceAtLeast(1L)
                    beforeImageRecheckJob = childScope.launch {
                        delay(delayMs)
                        requestLiveSnapshotRefresh(expectedHubGen = hubGen)
                    }
                }
            }
        }
        return sessionsReconciled
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun teardownActiveHubLocked(
        cancelPairing: Boolean = true,
        preserveFocusEpochs: Boolean = false,
    ): TeardownResources {
        pendingExternalPairing = null
        runtime.lifecycleGen += 1
        runtime.activeDemoSessionGens = emptySet()
        runtime.pendingRelocalizedDemoDrafts = emptyMap()
        runtime.pendingRelocalizedDemoPreset = null
        val voiceCutoffToken = onPrepareCancelVoiceLocked()
        if (cancelPairing) pairing.cancel()
        localProbeJob?.cancel()
        localProbeJob = null
        sessionStreamCoordinator.clearForTeardownLocked(preserveFocusEpoch = preserveFocusEpochs)
        parityCoordinator.clearLocked()
        noticeCollectorJob?.cancel()
        connectionStateJob?.cancel()
        socketHelloJob?.cancel()
        routeStateJob?.cancel()
        featureStateJob?.cancel()
        tunnelStatusJob?.cancel()
        snapshotRefreshJob?.cancel()
        snapshotRefreshJob = null
        beforeImageRecheckJob?.cancel()
        beforeImageRecheckJob = null
        deferredClearGuardRecheckJob?.cancel()
        deferredClearGuardRecheckJob = null
        deferredClearGuardInFlight = false
        deferredClearGuardRetryCount = 0
        deferredClearGuardTrackedEpoch = -1L
        snapshotSeq += 1L
        synchronized(networkRefreshLock) {
            networkRefreshJob?.cancel()
            networkRefreshJob = null
            networkRefreshSeq.incrementAndGet()
        }
        runtime.cancelHubScopeLocked()
        tunnelStatusJob = null
        sshTunnel.show(null)
        noticeCollectorJob = null
        connectionStateJob = null
        socketHelloJob = null
        routeStateJob = null
        featureStateJob = null
        // Clear decoded chat images so prior hub media never persists in RAM across disconnect/switch/demo exit.
        SpatialImageCache.clear()
        // Drop photos held, in-flight, or deferred from the replaced workspace.
        (state.value.pendingPhotos.values.flatten() + state.value.sendingPhotos.values.flatten())
            .forEach(photoCoordinator::deleteLocalPhoto)
        messageSendCoordinator.clearDeferredRestoresLocked()
        val previousResources = runtime.clearHandlesForTeardownLocked(preserveFocusEpochs = preserveFocusEpochs)
        approvalCoordinator.clearForTeardownLocked()
        knowledgeAndFilesCoordinator.clearLocked()
        knowledgeCoordinator?.clearLocked()
        extensionsCoordinator?.clearLocked()
        extensionMarketsCoordinator?.clearLocked()
        todosCoordinator?.clearLocked()
        inboxCoordinator?.clearLocked()
        sessionGitWriteCoordinator?.clearLocked()
        transcriptMutationsCoordinator?.clearLocked()
        assistantThreadsCoordinator?.clearLocked()
        assistantMemoryCoordinator?.clearLocked()
        assistantRoutinesCoordinator?.clearLocked()
        assistantModelsCoordinator?.clearLocked()
        assistantGovernanceCoordinator?.clearLocked()
        savedPromptsCoordinator.clearLocked()
        starredMessagesCoordinator.clearLocked()
        agentLifecycleCoordinator.clearLocked()
        agentModesCoordinator.clearLocked()
        terminalPanesCoordinator.clearLocked()
        worktreesCoordinator?.clearLocked()
        swarmBoardCoordinator.clearLocked()
        machineMetricsCoordinator.clearLocked()
        machineManagementCoordinator?.clearLocked()
        serverSettingsCoordinator.clearLocked()
        state.update {
            it.copy(
                demoSessionGens = emptySet(),
                machines = emptyList(),
                sessions = emptyList(),
                mainAssistantSessionId = null,
                selectedAssistantSessionKey = null,
                selectedAgentSessionKey = null,
                selectedMachineFilterId = null,
                drafts = emptyMap(),
                activeDictationOwner = null,
                itemsBySession = emptyMap(),
                itemsLoadBySession = emptyMap(),
                pendingInteractions = emptyList(),
                terminalSnapshots = emptyMap(),
                subwindowMode = SubwindowMode.None,
                poppedAgentWindowKey = null,
                savedWorkspace = null,
                hubParity = HubParitySnapshot(extensionsAuthoritative = false),
                remoteScreenTargets = emptyMap(),
                remoteScreenCredentials = null,
                activeRemoteScreenMachineId = null,
                approvalReceipt = null,
                hubFeatures = emptySet(),
                sessionReviews = emptyMap(),
                secondOpinions = emptyMap(),
                savedPrompts = SpatialSavedPromptsState(),
                starredMessages = SpatialStarredMessagesState(),
                highlightedMessageTarget = null,
                agentLifecycle = SpatialAgentLifecycleState(),
                agentModes = SpatialAgentModesState(),
                terminalPanes = SpatialTerminalPanesState(),
                worktrees = SpatialWorktreesState(),
                swarmBoard = SpatialSwarmBoardState(hubGeneration = runtime.lifecycleGen),
                machineTelemetry = SpatialMachineTelemetryState(hubGeneration = runtime.lifecycleGen),
                machineManagement = SpatialMachineManagementState(hubGeneration = runtime.lifecycleGen),
                activeDeskPreset = null,
                customDeskPresets = emptyList(),
                activeCustomDeskPresetId = null,
                serverSettings = SpatialServerSettingsState(hubGeneration = runtime.lifecycleGen),
                assistantThreads = SpatialAssistantThreadsState(hubGeneration = runtime.lifecycleGen),
                assistantMemory = SpatialAssistantMemoryState(hubGeneration = runtime.lifecycleGen),
                assistantRoutines = SpatialAssistantRoutinesState(hubGeneration = runtime.lifecycleGen),
                assistantModels = SpatialAssistantModelsState(hubGeneration = runtime.lifecycleGen),
                assistantGovernance = SpatialAssistantGovernanceState(hubGeneration = runtime.lifecycleGen),
                inboxThreads = emptyMap(),
                inboxDoneHistory = emptyList(),
                inboxDoneHistoryLoading = false,
                inboxWorkbench = SpatialInboxWorkbenchState(),
                knowledge = SpatialKnowledgeState(),
                extensions = SpatialExtensionsState(),
                extensionMarkets = SpatialExtensionMarketsState(),
                todosWorkbench = SpatialTodosWorkbenchState(),
                sessionFilesBySession = emptyMap(),
                transcriptMutationsBySession = emptyMap(),
                resolvingInteractionIds = emptySet(),
                interactionAckResetGenerations = emptyMap(),
            )
        }
        synchronized(runtime.terminalGridsLock) {
            terminalCoordinator.clearGridsLocked()
            sessionStreamCoordinator.clearTrackedSessionsLocked()
            messageSendCoordinator.clearRetryOpIdsLocked()
        }
        return TeardownResources(
            demoHub = previousResources.first,
            liveConnection = previousResources.second,
            voiceCutoffToken = voiceCutoffToken,
        )
    }

    private fun enrichDemoInboxItems(
        items: List<InboxItemSummary>,
        localizedContext: Context,
        now: Instant,
    ): List<InboxItemSummary> {
        var openIdx = 0
        return items.map { item ->
            if (item.done) return@map item
            val idx = openIdx++
            val senderLabel = item.sender?.takeIf(String::isNotBlank) ?: item.source
            when (idx) {
                0 -> item.copy(
                    version = item.version ?: "demo-v1",
                    folder = item.folder ?: "engineering/reviews",
                    folderBy = item.folderBy ?: InboxFolderBy.MODEL,
                    suggestion = item.suggestion ?: InboxSuggestion(
                        version = 1L,
                        kind = "reply",
                        text = localizedContext.getString(R.string.spacepro_demo_inbox_suggestion_text),
                        note = localizedContext.getString(R.string.spacepro_demo_inbox_suggestion_note),
                        at = now.minusSeconds(300L).toString(),
                    ),
                    muteOptions = item.muteOptions.ifEmpty {
                        listOf(
                            SpatialInboxMuteOption(tag = "repo", value = "nwverse/persona", name = "nwverse/persona"),
                            SpatialInboxMuteOption(tag = "sender", value = senderLabel, name = senderLabel),
                        )
                    },
                )
                1 -> item.copy(
                    version = item.version ?: "demo-v1",
                    folder = item.folder ?: "ops/releases",
                    folderBy = item.folderBy ?: InboxFolderBy.USER,
                    muteOptions = item.muteOptions.ifEmpty {
                        listOf(
                            SpatialInboxMuteOption(tag = "chat", value = item.title, name = item.title),
                            SpatialInboxMuteOption(tag = "sender", value = senderLabel, name = senderLabel),
                        )
                    },
                )
                else -> item.copy(
                    version = item.version ?: "demo-v1",
                    muteOptions = item.muteOptions.ifEmpty {
                        listOf(SpatialInboxMuteOption(tag = "sender", value = senderLabel, name = senderLabel))
                    },
                )
            }
        }
    }

    private fun persistPairedHub(
        context: Context,
        hubId: String,
        address: String,
        token: String,
        fingerprint: String?,
        deviceId: String?,
        candidates: List<String> = emptyList(),
        systemOrigins: Set<String> = emptySet(),
    ): Boolean = SecureHubStore.save(
        context,
        SecureHubStore.StoredHub(
            hubId = hubId,
            address = address,
            token = token,
            fingerprint = fingerprint,
            deviceId = deviceId,
            candidates = candidates,
            systemOrigins = systemOrigins,
        ),
    )

    private fun clearPersistedHub(context: Context) {
        SecureHubStore.clear(context)
    }

    fun restoreSavedHubIfPresent(context: Context): Boolean {
        val activation = synchronized(runtime.hubStorageLock) {
            if (runtime.activeLiveConnection != null || runtime.activeDemoHub != null || pairing.hasAttempt) {
                return runtime.activeLiveConnection != null
            }
            val stored = SecureHubStore.load(context) ?: return false
            connectLiveHubLocked(
                hubId = stored.hubId,
                address = stored.address,
                token = stored.token,
                fingerprint = stored.fingerprint,
                deviceId = stored.deviceId,
                candidates = stored.candidates,
                systemOrigins = stored.systemOrigins,
            ) ?: return false
        }
        onFinalizeCancelVoice(activation.previousResources.voiceCutoffToken)
        activation.previousResources.demoHub?.close()
        activation.previousResources.liveConnection?.close()
        activateLiveConnectionIfCurrent(activation)
        return true
    }

    private fun activateLiveConnectionIfCurrent(activation: LiveHubActivation) {
        if (!runtime.isCurrentLiveConnection(activation.generation, activation.connection)) return
        // Apply current foreground atomically under foregroundApplyLock so concurrent main-thread
        // onAppForegroundChanged updates can never be overwritten by a stale read.
        val stillCurrent = synchronized(foregroundApplyLock) {
            if (runtime.activeLiveConnection !== activation.connection) {
                false
            } else {
                activation.connection.setForeground(lastKnownForeground)
                true
            }
        }
        if (!stillCurrent || !runtime.isCurrentLiveConnection(activation.generation, activation.connection)) return
        activation.connection.reconnect()
        refreshSystemNetwork()
    }
}

/**
 * Wraps [DemoHub] so locally forked or restored Demo Agent sessions support transcript hydration and
 * interactive message sending without failing with `demo_missing` (strictly local to SpacePro Demo mode).
 */
internal class SpaceProDemoTransport(
    private val delegate: DemoHub,
    private val hubStorageLock: Any,
    private val syntheticItems: MutableMap<SessionKey, MutableList<Item>>,
    private val demoSessionOverrides: MutableMap<SessionKey, Session> = HashMap(),
    private val state: MutableStateFlow<SpatialUiState>,
    private val replyText: String,
) : ChatTransport by delegate, MessageTransport by delegate {
    private data class DemoOlderOverlay(
        val olderItems: List<Item>,
        val fullItemsById: Map<String, Item>,
    )

    private val seenClientMessageIds = HashMap<String, Unit>()
    private val olderOverlays = HashMap<SessionKey, DemoOlderOverlay>()

    override suspend fun sessions(): List<Session> {
        val base = delegate.sessions()
        return synchronized(hubStorageLock) {
            if (demoSessionOverrides.isEmpty()) return@synchronized base
            val byKey = LinkedHashMap<SessionKey, Session>(base.size + demoSessionOverrides.size)
            for (row in base) byKey[row.key] = row
            for ((key, row) in demoSessionOverrides) {
                if (row.archived || row.deleted) byKey.remove(key) else byKey[key] = row
            }
            byKey.values.toList()
        }
    }

    fun registerOlderOverlay(
        sessionKey: SessionKey,
        olderItems: List<Item>,
        fullItemsById: Map<String, Item>,
    ) {
        synchronized(hubStorageLock) {
            olderOverlays[sessionKey] = DemoOlderOverlay(
                olderItems = olderItems.sortedBy { it.seq },
                fullItemsById = fullItemsById,
            )
        }
    }

    override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse {
        val (local, overlay) = synchronized(hubStorageLock) {
            syntheticItems[session]?.toList() to olderOverlays[session]
        }
        if (local == null) {
            if (overlay == null) return delegate.items(session, query)
            val before = query.beforeSeq
            if (before != null) {
                val matchedOlder = overlay.olderItems.filter { it.seq < before }
                val delegateResp = delegate.items(session, query)
                val combined = SpatialParityCodecs.mergeSessionItems(matchedOlder, delegateResp.items)
                return ItemsResponse(
                    items = combined,
                    history = delegateResp.history,
                    fromSeq = combined.firstOrNull()?.seq ?: delegateResp.fromSeq,
                    toSeq = combined.lastOrNull()?.seq ?: delegateResp.toSeq,
                    hasMore = delegateResp.hasMore,
                    moreAfter = delegateResp.moreAfter,
                )
            }
            val resp = delegate.items(session, query)
            val tailQuery = query.afterSeq == null && query.fromSeq == null
            if (tailQuery && overlay.olderItems.isNotEmpty()) {
                val minTailSeq = resp.fromSeq ?: resp.items.minOfOrNull { it.seq }
                if (minTailSeq != null && overlay.olderItems.any { it.seq < minTailSeq }) {
                    return resp.copy(
                        hasMore = true,
                        fromSeq = minTailSeq,
                    )
                }
            }
            return resp
        }
        val before = query.beforeSeq
        val after = query.afterSeq
        val from = query.fromSeq
        val through = query.throughSeq
        val matches = local.filter {
            (before == null || it.seq < before) &&
                (after == null || it.seq > after) &&
                (from == null || (through != null && it.seq in from..through))
        }
        val forward = query.afterSeq != null || query.fromSeq != null
        val selected = if (forward) matches.take(50) else matches.takeLast(50)
        return ItemsResponse(
            items = selected,
            history = "demo-local",
            fromSeq = query.afterSeq ?: selected.firstOrNull()?.seq,
            toSeq = selected.lastOrNull()?.seq ?: query.afterSeq,
            hasMore = !forward && matches.size > selected.size,
            moreAfter = forward && matches.size > selected.size,
        )
    }

    override suspend fun fullItem(session: SessionKey, itemId: String): Item {
        val (local, overlayFull) = synchronized(hubStorageLock) {
            syntheticItems[session]?.firstOrNull { it.id == itemId } to olderOverlays[session]?.fullItemsById?.get(itemId)
        }
        return local ?: overlayFull ?: delegate.fullItem(session, itemId)
    }

    override suspend fun send(request: MessageRequest): MessageTransportResult {
        val localResult = synchronized(hubStorageLock) {
            val list = syntheticItems[request.session] ?: return@synchronized null
            if (request.text.isBlank() || request.clientMessageId.isBlank()) {
                return@synchronized MessageTransportResult.HubError(
                    code = "invalid_request",
                    delivered = "no",
                    error = "Empty message",
                )
            }
            if (seenClientMessageIds.put(request.clientMessageId, Unit) != null) {
                return@synchronized MessageTransportResult.Accepted
            }
            val prevSeq = list.lastOrNull()?.seq ?: 0
            val now = Instant.now().toString()
            val userItem = Item(
                id = request.clientMessageId,
                seq = prevSeq + 1,
                ts = now,
                role = "user",
                kind = "text",
                text = request.text,
            )
            val replyItem = Item(
                id = UUID.randomUUID().toString(),
                seq = prevSeq + 2,
                ts = now,
                role = "assistant",
                kind = "text",
                text = replyText,
            )
            list.add(userItem)
            list.add(replyItem)
            val updatedList = list.toList()
            state.update { current ->
                current.copy(
                    itemsBySession = current.itemsBySession + (request.session to updatedList),
                    sessions = current.sessions.map { row ->
                        if (row.key == request.session) {
                            row.copy(updatedAt = now, lastText = replyText, status = "done")
                        } else {
                            row
                        }
                    },
                )
            }
            MessageTransportResult.Accepted
        }
        return localResult ?: delegate.send(request)
    }
}
