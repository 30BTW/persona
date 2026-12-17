package persona.spacepro.state

import android.content.Context
import android.view.View
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import okhttp3.OkHttpClient
import okhttp3.Request
import persona.core.contracts.CoreText
import persona.core.contracts.CoreTextFailure
import persona.core.contracts.Endpoint
import persona.core.contracts.HubScope
import persona.core.contracts.ImageLimits
import persona.core.contracts.ImageLimitsTable
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionEvent
import persona.core.contracts.InteractionReansweredEvent
import persona.core.contracts.InteractionResolvedEvent
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.MachinesEvent
import persona.core.contracts.MessageSendStateEvent
import persona.core.contracts.MetricSample
import persona.core.contracts.Resolution
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionReviewRequest
import persona.core.contracts.SessionReviewStateResponse
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsEvent
import persona.core.contracts.TerminalEvent
import persona.core.contracts.Todo
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ComposerOperationException
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.PairingStage
import persona.core.contracts.api.SshHostKey
import persona.core.contracts.api.TunnelException
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxFolded
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.ResolveOutcome
import persona.core.contracts.api.ReviewApi
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TerminalSize
import persona.core.contracts.api.TerminalTransport
import persona.core.contracts.api.UsageDay
import persona.core.demo.DemoHub
import persona.core.demo.fromAssets
import persona.core.domain.ServerWordedRefusalCodes
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerContext
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.OutboundSenderRules
import persona.core.domain.tasks.SessionReviewPresentation
import persona.core.hub.HttpAgentCreationService
import persona.core.hub.HttpAgentOperations
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HttpChatComposerService
import persona.core.hub.HttpExtensionManagement
import persona.core.hub.HttpInboxAssistantTransport
import persona.core.hub.HttpMachineMetricsApi
import persona.core.hub.HttpMessageTransport
import persona.core.hub.HttpReviewApi
import persona.core.hub.HttpTasksApi
import persona.core.hub.HubChatTransport
import persona.core.hub.HubConnectionConfig
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubNetwork
import persona.core.hub.HubPairingClient
import persona.core.hub.PairedHub
import persona.core.hub.endpointKey
import persona.core.hub.HubTerminalTransport
import persona.core.hub.HubUrlSigner
import persona.core.hub.HubWebViewAuth
import persona.core.hub.OkHttpHubConnection
import persona.core.terminal.ScrollbackGrid
import persona.core.terminal.TerminalText
import persona.spacepro.BuildConfig
import persona.spacepro.R
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.pairing.ParsedPairingInput
import persona.spacepro.pairing.QrPairingScanActivity
import persona.spacepro.pairing.SpaceProPasswordLogin
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoAttachmentReducer
import persona.spacepro.photo.PhotoCaptureActivity
import persona.spacepro.photo.PhotoEvent
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.photo.PhotoMessage
import persona.spacepro.photo.PhotoSizingPolicy
import persona.spacepro.photo.PhotoStager
import persona.spacepro.photo.PhotoState
import persona.spacepro.photo.SendGate
import persona.spacepro.platform.LaunchActivity
import persona.spacepro.remote.HubScreenPage
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.tunnel.SpaceProSshTunnel
import persona.spacepro.tunnel.SpaceProTunnelStore
import persona.spacepro.tunnel.SshTunnelForm
import persona.spacepro.ui.NativeSpatialWorkbenchDestinations
import persona.spacepro.ui.SpatialDictationHold
import persona.spacepro.ui.SpatialImageCache
import persona.spacepro.voice.HubDictationConfig
import persona.spacepro.voice.ImeVoiceTriggerOutcome
import persona.spacepro.voice.PicoImeVoiceBridge
import persona.spacepro.voice.SpaceProVoiceEngine
import persona.spacepro.voice.VoiceOrbState as RecognitionState
import java.io.File
import java.net.URLEncoder
import java.nio.charset.StandardCharsets
import java.time.Instant
import java.time.ZoneId
import java.util.Locale
import java.util.UUID
import java.util.concurrent.TimeUnit

/**
 * Single state holder coordinating Persona's native PICO Space Pro multi-window cockpit.
 * Reuses Persona's real `:core:contracts`, `:core:domain`, `:core:hub`, `:core:demo`, and `:core:terminal`.
 */
class SpatialAppController(
    private val scope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.IO),
) {
    private val _state = MutableStateFlow(SpatialUiState())
    val state: StateFlow<SpatialUiState> = _state.asStateFlow()

    @Volatile
    private var appContext: Context? = null

    private var activeDemoHub: DemoHub? = null
    @Volatile private var activeLiveConnection: OkHttpHubConnection? = null
    @Volatile private var activeWebViewAuth: HubWebViewAuth? = null
    @Volatile private var activeUrlSigner: HubUrlSigner? = null
    private var activeChatTransport: ChatTransport? = null
    private var activeMessageTransport: MessageTransport? = null
    /** Uploads headset photos to the session's computer; live hubs only (Demo has no upload path). */
    @Volatile private var activeComposerService: ChatComposerService? = null
    /** The hub's hello `image_limits` table; photo coordinator picks the session agent's row, as the phone does. */
    @Volatile private var activeImageLimits: () -> ImageLimitsTable = { ImageLimitsTable.Standard }
    @Volatile private var activeTerminalTransport: HubTerminalTransport? = null
    private var activeInboxTransport: InboxAssistantTransport? = null
    private var activeTasksApi: TasksApi? = null
    @Volatile private var activeReviewApi: ReviewApi? = null
    /** Injectable override for deterministic unit tests of SpacePro independent session reviews. */
    internal var reviewApiOverride: ReviewApi? = null
    private var activeExtensionManagement: HttpExtensionManagement? = null
    @Volatile private var activeHubScope: HubScope? = null
    private var activeHubId: String? = null
    private var activeHubUrl: String? = null
    private var activeCandidates: List<String> = emptyList()
    private var activeToken: String? = null
    private var activeFingerprint: String? = null
    private var activeSystemOrigins: Set<String> = emptySet()
    private var hubJob: Job? = null
    @Volatile private var hubCoroutineScope: CoroutineScope? = null
    private var pendingExternalPairing: ParsedPairingInput? = null
    private var localProbeJob: Job? = null
    private var eventCollectorJob: Job? = null
    private var noticeCollectorJob: Job? = null
    private var connectionStateJob: Job? = null
    private var routeStateJob: Job? = null
    private var featureStateJob: Job? = null
    private var tunnelStatusJob: Job? = null
    private var wsSnapshotRefreshJob: Job? = null
    private var wsParityRefreshJob: Job? = null
    private val terminalGridsLock = Any()
    private val hubStorageLock = Any()
    private val pairing = PairingJobs(hubStorageLock)
    /** The headset's SSH tunnel: its route and device key, and the tunnels pairing and the live connection go through. */
    private val sshTunnel = SpaceProSshTunnel().also { tunnel -> tunnel.onRouteChanged = { applySshRoute() } }
    /** Settings › Connection › SSH tunnel, with the tunnel's status. */
    val sshTunnelView: Flow<SshTunnelForm> get() = sshTunnel.view
    // Monotonic hub-lifecycle generation guarded by hubStorageLock (lock order: hubStorageLock -> terminalGridsLock).
    private var lifecycleGen: Long = 0L
    private val subscribedSessions = mutableSetOf<SessionKey>()
    private val activeTerminalSessions = mutableSetOf<SessionKey>()
    /** Reference count per session key so multiple detached windows for the same session don't drop subscriptions. */
    private val detachedAgentWindows = mutableMapOf<SessionKey, Int>()

    private val retryOpIds = mutableMapOf<SessionKey, Pair<String, String>>()
    private val itemsAutoRetryJobs = mutableMapOf<SessionKey, Job>()
    private val itemsAutoRetryAttempts = mutableMapOf<SessionKey, Int>()
    /** Bounded backoff delays (ms) for `/items` tail-load recovery (#22336); injectable for fast deterministic tests. */
    internal var itemsAutoRetryDelaysMs: LongArray = ITEMS_AUTO_RETRY_DELAYS_MS

    private val localProbeHttp: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(2_500, TimeUnit.MILLISECONDS)
            .readTimeout(2_500, TimeUnit.MILLISECONDS)
            .followRedirects(false)
            .followSslRedirects(false)
            .build()
    }

    private val parityCoordinator = SpatialParityCoordinator(
        hubStorageLock = hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { lifecycleGen },
        activeScopeLocked = { hubCoroutineScope },
        activeLiveConnectionLocked = { activeLiveConnection },
        activeDemoHubLocked = { activeDemoHub },
        activeChatTransportLocked = { activeChatTransport },
        activeInboxTransportLocked = { activeInboxTransport },
        activeTasksApiLocked = { activeTasksApi },
        activeExtensionManagementLocked = { activeExtensionManagement },
        activeTokenLocked = { activeToken },
        activeHubUrlLocked = { activeHubUrl },
        isCurrentHubGen = ::isCurrentHubGen,
        isCurrentLiveConnection = ::isCurrentLiveConnection,
        onSelectAssistantSession = ::selectAssistantSession,
    )

    private val knowledgeAndFilesCoordinator = SpatialKnowledgeAndFilesCoordinator(
        hubStorageLock = hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { lifecycleGen },
        activeScopeLocked = { hubCoroutineScope },
        activeLiveConnectionLocked = { activeLiveConnection },
        activeDemoHubLocked = { activeDemoHub },
        activeHubScopeLocked = { activeHubScope },
        activeTokenLocked = { activeToken },
        activeHubUrlLocked = { activeHubUrl },
        isCurrentLiveConnection = ::isCurrentLiveConnection,
    )

    private val dictationCoordinator = SpatialDictationCoordinator(
        scope = scope,
        state = _state,
        getAppContext = { appContext },
        setAppContext = { appContext = it },
        hubDictationConfigProvider = ::currentHubDictationConfig,
        onSendMessage = ::sendMessage,
        onDispatchVoicePrompt = ::dispatchVoicePrompt,
        onInterruptSession = ::interruptSession,
    )

    /** High-frequency (~30 Hz) microphone meter stream isolated from [state] to avoid full-tree recompositions. */
    val voiceMeter: StateFlow<VoiceMeterFrame> get() = dictationCoordinator.voiceMeter

    private val photoCoordinator = SpatialPhotoCoordinator(
        state = _state,
        defaultScope = scope,
        activeScopeProvider = { hubCoroutineScope },
        activeHubScopeProvider = { activeHubScope },
        activeComposerProvider = { activeComposerService },
        activeImageLimitsProvider = { activeImageLimits() },
    )

    /** Turns a capture into the JPEG that goes up; replaced in tests, which cannot decode images. */
    internal var photoStager: suspend (File, ImageLimits) -> File
        get() = photoCoordinator.photoStager
        set(value) { photoCoordinator.photoStager = value }

    private val approvalCoordinator = SpatialApprovalAndReviewCoordinator(
        hubStorageLock = hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { lifecycleGen },
        activeScopeLocked = { hubCoroutineScope },
        activeHubScopeLocked = { activeHubScope },
        activeChatTransportLocked = { activeChatTransport },
        activeReviewApiLocked = { reviewApiOverride ?: activeReviewApi },
        onInteractionResolved = { interactionId, fallbackKey, hubGen, hubScope, transport, activeScope ->
            updatePendingInteraction(
                interactionId = interactionId,
                fallbackSessionKey = fallbackKey,
                expectedHubGen = hubGen,
                expectedHubScope = hubScope,
                chatTransport = transport,
                childScope = activeScope,
                reloadResolvedSession = true,
            )
        },
    )

    private val terminalCoordinator = SpatialTerminalCoordinator(
        hubStorageLock = hubStorageLock,
        terminalGridsLock = terminalGridsLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { lifecycleGen },
        activeScopeLocked = { hubCoroutineScope },
        activeHubScopeLocked = { activeHubScope },
        activeTerminalTransportLocked = { activeTerminalTransport },
        isTerminalInUseLocked = ::isTerminalInUseLocked,
        isTerminalTrackedLocked = { key -> key in activeTerminalSessions },
        markTerminalTrackedLocked = { key -> activeTerminalSessions += key },
        subscribeTerminalIfStillTracked = { hubGen, transport, sessionKey ->
            subscribeTerminalIfStillTracked(
                hubGen = hubGen,
                connection = null,
                terminalTransport = transport,
                sessionKey = sessionKey,
            )
        },
    )

    private fun currentHubDictationConfig(): HubDictationConfig? = synchronized(hubStorageLock) {
        if (!_state.value.dictationSettings.shouldUseHub) return@synchronized null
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

    fun bootstrap(context: Context) {
        val app = context.applicationContext
        appContext = app
        val savedLang = SpatialLocale.loadSavedSelection(app)
        val savedAppearance = SpatialAppearance.fromPrefKey(SpatialLocale.loadAppearanceKey(app))
        val savedCollapsed = SpatialLocale.loadSidebarCollapsed(app)
        val savedWorkspace = SpatialWorkspacePrefs.load(app)
        _state.update {
            it.copy(
                selectedLanguageTag = savedLang,
                spatialAppearance = savedAppearance,
                sidebarCollapsed = savedCollapsed,
                savedWorkspace = savedWorkspace,
            )
        }
        val captures = File(app.cacheDir, PhotoCaptureActivity.CAPTURE_DIRECTORY)
        scope.launch(Dispatchers.IO) { sweepPhotoCaptures(captures) }
        sshTunnel.attach(SpaceProTunnelStore(app))
        val restored = restoreSavedHubIfPresent(app)
        if (!restored) {
            probeLocalMacHub()
        }
    }

    fun selectPrimaryDestination(destination: PrimaryDestination) {
        if (_state.value.subwindowMode is SubwindowMode.AgentInspector) closeSubwindow()
        _state.update {
            it.copy(
                primaryDestination = destination,
                settingsOpen = false,
                activeWebDestination = null,
                forceWebParity = false,
            )
        }
    }

    fun openHubWebDestination(destination: HubWebDestination?, forceWeb: Boolean = false) {
        _state.update {
            it.copy(
                activeWebDestination = destination,
                forceWebParity = forceWeb,
                settingsOpen = false,
            )
        }
        if (destination != null && !forceWeb && destination in NativeSpatialWorkbenchDestinations) {
            if (destination == HubWebDestination.Knowledge) {
                knowledgeAndFilesCoordinator.refreshKnowledge()
            } else {
                refreshHubParity()
            }
        }
    }

    fun selectKnowledgeKind(kind: persona.core.contracts.api.KnowledgeKind) =
        knowledgeAndFilesCoordinator.selectKnowledgeKind(kind)

    fun refreshKnowledge() = knowledgeAndFilesCoordinator.refreshKnowledge()

    fun updateKnowledgeSearch(query: String) =
        knowledgeAndFilesCoordinator.updateKnowledgeSearch(query)

    fun openKnowledgeEntry(kind: persona.core.contracts.api.KnowledgeKind, id: String) =
        knowledgeAndFilesCoordinator.openKnowledgeEntry(kind, id)

    fun closeKnowledgeEntry() = knowledgeAndFilesCoordinator.closeKnowledgeEntry()

    fun refreshSessionFiles(sessionKey: SessionKey) =
        knowledgeAndFilesCoordinator.refreshSessionFiles(sessionKey)

    fun toggleSessionFileDiff(sessionKey: SessionKey, path: String, staged: Boolean) =
        knowledgeAndFilesCoordinator.toggleSessionFileDiff(sessionKey, path, staged)

    /** Refreshes Hub parity snapshot (Inbox, To-dos, Machine loads, Usage, Extensions) for native workbenches. */
    fun refreshHubParity() = parityCoordinator.refreshHubParity()

    /** Marks an Inbox item done or reopens it with optimistic feedback and error rollback on Live hubs. */
    fun setInboxItemDone(itemId: String, done: Boolean) = parityCoordinator.setInboxItemDone(itemId, done)

    /** Creates a new To-do item from the native spatial To-dos workbench. */
    fun createTodo(title: String) = parityCoordinator.createTodo(title)

    /** Completes or reopens a To-do with optimistic feedback and error rollback on Live hubs. */
    fun setTodoDone(todoId: String, done: Boolean) = parityCoordinator.setTodoDone(todoId, done)

    /** Retries a failed task To-do on the Live hub. */
    fun retryTodoTask(todoId: String) = parityCoordinator.retryTodoTask(todoId)

    /** Starts a fresh Assistant conversation via the Hub (or DemoHub) and switches straight into it. */
    fun createNewAssistantChat() = parityCoordinator.createNewAssistantChat()

    /** Loads full bytes for a lazy chat image item through the active [ChatTransport], guarded by hub generation. */
    suspend fun loadChatImage(sessionKey: SessionKey, itemId: String): ByteArray? =
        parityCoordinator.loadChatImage(sessionKey, itemId)

    /** Searches assistant chat history via the active Hub (or Demo fallback) for Quick Switcher live hits. */
    suspend fun searchAssistantChats(
        query: String,
        limit: Int = 20,
    ): List<persona.core.contracts.api.AssistantSearchResult> =
        parityCoordinator.searchAssistantChats(query, limit)

    fun openSettings(section: SettingsSection = SettingsSection.Connection) {
        if (_state.value.subwindowMode is SubwindowMode.AgentInspector) closeSubwindow()
        _state.update { it.copy(settingsOpen = true, settingsSection = section, activeWebDestination = null) }
    }

    fun closeSettings() {
        _state.update { it.copy(settingsOpen = false) }
    }

    fun openQuickSwitcher() {
        _state.update { if (it.quickSwitcherAvailable) it.copy(quickSwitcherOpen = true) else it }
    }

    fun closeQuickSwitcher() {
        _state.update { if (it.quickSwitcherOpen) it.copy(quickSwitcherOpen = false) else it }
    }

    fun toggleQuickSwitcher() {
        _state.update { if (it.quickSwitcherAvailable) it.copy(quickSwitcherOpen = !it.quickSwitcherOpen) else it }
    }

    /** Switches the main cockpit to Agents filtered for [machineId] (e.g., from a Remote Screen window). */
    fun focusComputerAgents(machineId: String) {
        if (machineId.isBlank()) return
        if (_state.value.subwindowMode != SubwindowMode.None) closeSubwindow()
        _state.update {
            it.copy(
                primaryDestination = PrimaryDestination.Agents,
                selectedMachineFilterId = machineId,
                settingsOpen = false,
                activeWebDestination = null,
                forceWebParity = false,
                quickSwitcherOpen = false,
            )
        }
    }

    /** Reopens previously saved companion windows and per-hub desk preferences still valid in live state. */
    fun restoreSavedWorkspace(context: Context): Boolean {
        val current = _state.value
        val resolved = SpatialWorkspacePrefs.resolveAvailable(current.savedWorkspace, current) ?: return false
        resolved.normalizedDetachedKeys.forEach { key -> popOutAgentWindow(context, key) }
        resolved.remoteScreenMachineId?.let { id ->
            current.machines.firstOrNull { it.id == id && it.online }?.let { machine ->
                openRemoteScreenWindow(context, machine)
            }
        }
        if (resolved.overviewOpen) {
            if (current.overviewWindowOpen) PicoOsHooks.recallOverviewWindow(context)
            else PicoOsHooks.openOverviewWindow(context)
        }
        resolved.activeAssistantSessionKey?.let(::selectAssistantSession)
        resolved.selectedMachineId?.let(::selectMachineFilter)
        resolved.agentFilter?.let(::selectAgentFilter)
        resolved.sidebarCollapsed?.let { collapsed ->
            _state.update { it.copy(sidebarCollapsed = collapsed) }
        }
        closeQuickSwitcher()
        return true
    }

    private fun currentWorkspaceHubIdLocked(): String? =
        activeHubId ?: if (activeDemoHub != null) DEMO_WORKSPACE_HUB_ID else null

    private fun recordWorkspaceUpdate(
        context: Context? = appContext,
        transform: (SpatialWorkspaceSnapshot) -> SpatialWorkspaceSnapshot,
    ) {
        val hubId = synchronized(hubStorageLock) { currentWorkspaceHubIdLocked() }
        var nextSnapshot: SpatialWorkspaceSnapshot? = null
        _state.update { current ->
            val updated = transform(current.savedWorkspace ?: SpatialWorkspaceSnapshot())
                .takeIf { it.hasAnyPreference }
            nextSnapshot = updated
            current.copy(savedWorkspace = updated)
        }
        val targetContext = context ?: return
        SpatialWorkspacePrefs.save(targetContext, nextSnapshot ?: SpatialWorkspaceSnapshot(), hubId = hubId)
    }

    /**
     * Dismisses the topmost spatial modal/detail layer (Quick Switcher -> Subwindow -> Settings -> Secondary WebView)
     * for hardware keyboard `Esc` and 6DoF controller Back interception without terminating the main cockpit window.
     */
    fun handleBackNavigation(): Boolean {
        val current = _state.value
        if (current.quickSwitcherOpen) {
            closeQuickSwitcher()
            return true
        }
        if (current.subwindowMode != SubwindowMode.None) {
            closeSubwindow()
            return true
        }
        if (current.settingsOpen) {
            closeSettings()
            return true
        }
        if (current.activeWebDestination != null) {
            openHubWebDestination(null)
            return true
        }
        return false
    }

    fun selectSettingsSection(section: SettingsSection) {
        _state.update { it.copy(settingsSection = section) }
    }

    fun reconnectHub() {
        synchronized(hubStorageLock) { activeLiveConnection }?.reconnect()
    }

    fun openManualPairingSettings() {
        _state.update { it.copy(settingsOpen = true, settingsSection = SettingsSection.Connection, activeWebDestination = null) }
    }

    fun updatePairingLinkInput(value: String) {
        _state.update { it.copy(pairingLinkInput = value, pairingStatus = PairingStatus.Idle) }
    }

    fun updatePairingTokenInput(value: String) {
        _state.update { it.copy(pairingTokenInput = value, pairingStatus = PairingStatus.Idle) }
    }

    fun setLanguageSelection(context: Context, tag: String) {
        SpatialLocale.saveSelection(context, tag)
        _state.update { it.copy(selectedLanguageTag = tag) }
        if (_state.value.workspaceMode == WorkspaceMode.Demo) {
            enterDemo(SpatialLocale.wrapContext(context, tag))
        }
    }

    /** Dismisses the strip on screen: the banner when there is one (a camera notice behind it stays), else the camera notice or approval receipt. */
    fun dismissBannerNotice() {
        synchronized(hubStorageLock) {
            var clearedReceipt = false
            _state.update { current ->
                val next = current.withShownNoticeDismissed()
                if (current.approvalReceipt != null && next.approvalReceipt == null) {
                    clearedReceipt = true
                }
                next
            }
            if (clearedReceipt) approvalCoordinator.advanceReceiptSeqLocked()
        }
    }

    /** Dismisses only the approval receipt strip (used by detached windows that do not show the cockpit photo strip). */
    fun dismissApprovalReceipt() {
        synchronized(hubStorageLock) {
            approvalCoordinator.advanceReceiptSeqLocked()
            _state.update { it.copy(approvalReceipt = null) }
        }
    }

    /**
     * Probes `http://127.0.0.1:18660/api/v1/health` on cold start (or manual retry) when unpaired so Space Pro
     * surfaces a calm 1-tap "Local Mac Hub Detected" state instead of an empty form.
     */
    fun probeLocalMacHub(endpoint: String = DEFAULT_LOCAL_HUB_URL) {
        val normalized = PairingInputParser.normalizeUrl(endpoint)
            ?.takeIf(PairingInputParser::isLoopbackUrl)
            ?: return
        val expectedGen = synchronized(hubStorageLock) {
            if (_state.value.workspaceMode is WorkspaceMode.Live) return
            localProbeJob?.cancel()
            lifecycleGen
        }
        _state.update { current ->
            current.copy(
                localHubProbe = current.localHubProbe.copy(
                    probing = true,
                    endpoint = normalized,
                    lastError = null,
                ),
            )
        }
        val launched = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                val req = Request.Builder().url("$normalized/api/v1/health").get().build()
                localProbeHttp.newCall(req).execute().use { resp ->
                    if (!resp.isSuccessful) {
                        throw IllegalStateException("http_${resp.code}")
                    }
                    val bodyText = resp.body?.string().orEmpty()
                    parseLocalHealthPayload(normalized, bodyText)
                }
            }
            synchronized(hubStorageLock) {
                if (!isActive || lifecycleGen != expectedGen) return@launch
                if (_state.value.workspaceMode is WorkspaceMode.Live) return@launch
                val nextProbe = result.getOrElse { err ->
                    LocalHubProbeState(
                        probing = false,
                        detected = false,
                        endpoint = normalized,
                        lastError = formatUserFacingError(err, _state.value.selectedLanguageTag),
                    )
                }
                _state.update { it.copy(localHubProbe = nextProbe) }
            }
        }
        synchronized(hubStorageLock) {
            if (lifecycleGen == expectedGen) {
                localProbeJob = launched
            } else {
                launched.cancel()
            }
        }
    }

    /**
     * 1-tap action from the "Local Mac Hub Detected" card:
     * - If a durable token is already stored, restores and connects immediately.
     * - If the user already entered a pairing link or token, connects immediately against the local Mac Hub.
     * - Otherwise opens Connection settings pre-filled with `http://127.0.0.1:18660` and refreshes the health probe.
     */
    fun connectDetectedLocalHub(context: Context) {
        val app = context.applicationContext
        appContext = app
        if (restoreSavedHubIfPresent(app)) {
            _state.update { it.copy(settingsOpen = false, activeWebDestination = null) }
            return
        }
        val current = _state.value
        val link = current.pairingLinkInput.trim()
        val token = current.pairingTokenInput.trim()
        val probeEndpoint = current.localHubProbe.endpoint.ifBlank { DEFAULT_LOCAL_HUB_URL }
        if (link.isNotEmpty() && PairingInputParser.parse(link, token) != null) {
            pairFromInputs(app, link, token)
            return
        }
        if (token.isNotEmpty()) {
            pairFromInputs(app, probeEndpoint, token)
            return
        }
        _state.update {
            it.copy(
                pairingLinkInput = it.pairingLinkInput.ifBlank { probeEndpoint },
                settingsOpen = true,
                settingsSection = SettingsSection.Connection,
                activeWebDestination = null,
            )
        }
        probeLocalMacHub(probeEndpoint)
    }

    /** Called only after LaunchActivity has consumed the one-use file in this app's private cache. */
    internal fun pairFromPrivateHandoff(context: Context, link: String) {
        val parsed = PairingInputParser.parse(link)
        if (parsed == null || !PairingInputParser.isSilentAutoPairAllowed(parsed, explicitAutoPair = true)) {
            _state.update { it.copy(autoPairingInProgress = false, pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        val app = context.applicationContext
        appContext = app
        pairWithParsed(context = app, parsed = parsed, isAutoPair = true)
    }

    /**
     * Starts OPAQUE browser-assisted RFC 7636 PKCE password login for a remote HTTPS Persona Hub.
     * Callback `persona://password-login?state=...&code=...` completes inside [LaunchActivity].
     */
    fun startPasswordLogin(context: Context, hubAddress: String) {
        val app = context.applicationContext
        appContext = app
        if (SpaceProPasswordLogin.normalizeHttpsHubAddress(hubAddress) == null) {
            _state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_https_address")) }
            return
        }
        startPairing(app, isAutoPair = false, passwordLogin = true) {
            SpaceProPasswordLogin.login(app, hubAddress)
        }
    }

    fun selectAssistantSession(sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            val previous = _state.value.selectedAssistantSessionKey
            _state.update {
                it.copy(
                    selectedAssistantSessionKey = sessionKey,
                    settingsOpen = false,
                    activeWebDestination = null,
                )
            }
            buildCleanupDeltaLocked(
                candidateKeys = if (previous != null && previous != sessionKey) listOf(previous) else emptyList(),
                subscribeKey = sessionKey,
            )
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        recordWorkspaceUpdate { it.copy(activeAssistantSessionKey = sessionKey) }
    }

    /** Opens an assistant conversation returned by Hub chat search, adding a lightweight row if archived/unlisted. */
    fun openAssistantSearchResult(
        sessionKey: SessionKey,
        title: String,
        updatedAt: String? = null,
    ) {
        if (sessionKey.machineId.isBlank() || sessionKey.sessionId.isBlank()) return
        _state.update { current ->
            if (current.sessions.any { it.key == sessionKey }) {
                current.copy(primaryDestination = PrimaryDestination.Assistant)
            } else {
                val stub = Session(
                    machineId = sessionKey.machineId,
                    sessionId = sessionKey.sessionId,
                    title = title,
                    status = "idle",
                    assistant = true,
                    updatedAt = updatedAt,
                )
                current.copy(
                    primaryDestination = PrimaryDestination.Assistant,
                    sessions = current.sessions + stub,
                )
            }
        }
        selectAssistantSession(sessionKey)
    }

    fun selectMachineFilter(machineId: String?) {
        if (_state.value.subwindowMode is SubwindowMode.AgentInspector) closeSubwindow()
        _state.update { it.copy(selectedMachineFilterId = machineId) }
        recordWorkspaceUpdate { it.copy(selectedMachineId = machineId) }
    }

    fun selectAgentFilter(filter: AgentQuickFilter) {
        _state.update { it.copy(agentFilter = filter) }
        recordWorkspaceUpdate { it.copy(agentFilter = filter) }
    }

    fun updateDraft(sessionKey: SessionKey, draft: String) {
        _state.update { current ->
            current.copy(drafts = current.drafts + (sessionKey to draft))
        }
    }

    fun toggleToolGroupExpanded(groupId: String) {
        _state.update { current ->
            val updated = if (groupId in current.expandedToolGroups) {
                current.expandedToolGroups - groupId
            } else {
                current.expandedToolGroups + groupId
            }
            current.copy(expandedToolGroups = updated)
        }
    }

    fun markPlanReviewed(interactionId: String) {
        _state.update { it.copy(reviewedPlanIds = it.reviewedPlanIds + interactionId) }
    }

    private fun subwindowSessionKey(state: SpatialUiState): SessionKey? = when (val mode = state.subwindowMode) {
        is SubwindowMode.AgentInspector -> mode.sessionKey
        is SubwindowMode.NeedsYouReviewer -> mode.interactionId?.let { id ->
            state.pendingInteractions.firstOrNull { it.id == id }?.sessionKey
        }
        SubwindowMode.None, SubwindowMode.PicoHooks -> null
    }

    fun openAgentInSubwindow(sessionKey: SessionKey, tab: SubwindowTab = SubwindowTab.Chat) {
        val delta = synchronized(hubStorageLock) {
            val previous = subwindowSessionKey(_state.value)
            _state.update {
                it.copy(
                    primaryDestination = PrimaryDestination.Agents,
                    activeWebDestination = null,
                    settingsOpen = false,
                    selectedAgentSessionKey = sessionKey,
                    subwindowMode = SubwindowMode.AgentInspector(sessionKey, tab),
                )
            }
            buildCleanupDeltaLocked(
                candidateKeys = listOfNotNull(previous),
                subscribeKey = sessionKey,
            )
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        if (tab == SubwindowTab.Terminal) ensureTerminalPreview(sessionKey)
        if (tab == SubwindowTab.Changes) knowledgeAndFilesCoordinator.refreshSessionFiles(sessionKey)
    }

    fun switchSubwindowTab(tab: SubwindowTab) {
        val sessionKey: SessionKey
        val delta = synchronized(hubStorageLock) {
            val mode = _state.value.subwindowMode as? SubwindowMode.AgentInspector ?: return
            if (mode.tab == tab) return
            sessionKey = mode.sessionKey
            _state.update { it.copy(subwindowMode = mode.copy(tab = tab)) }
            buildCleanupDeltaLocked(listOf(sessionKey))
        }
        dispatchWireDelta(delta)
        if (tab == SubwindowTab.Terminal) ensureTerminalPreview(sessionKey)
        if (tab == SubwindowTab.Changes) knowledgeAndFilesCoordinator.refreshSessionFiles(sessionKey)
    }

    fun closeSubwindow() {
        val delta = synchronized(hubStorageLock) {
            val closingKey = subwindowSessionKey(_state.value)
            _state.update { it.copy(subwindowMode = SubwindowMode.None) }
            buildCleanupDeltaLocked(listOfNotNull(closingKey))
        }
        dispatchWireDelta(delta)
    }

    /** Matches visionOS Needs You behavior: jumps to oldest pending interaction, or cycles to the next one. */
    fun reviewNextNeedsYou() {
        var nextKeyToLoad: SessionKey? = null
        val delta = synchronized(hubStorageLock) {
            val closingKey = subwindowSessionKey(_state.value)
            val pending = _state.value.actionableInteractions
            if (pending.isEmpty()) {
                _state.update { it.copy(subwindowMode = SubwindowMode.NeedsYouReviewer(null)) }
                buildCleanupDeltaLocked(listOfNotNull(closingKey))
            } else {
                val currentId = (_state.value.subwindowMode as? SubwindowMode.NeedsYouReviewer)?.interactionId
                val currentIdx = pending.indexOfFirst { it.id == currentId }
                val next = if (currentIdx >= 0 && pending.size > 1) {
                    pending[(currentIdx + 1) % pending.size]
                } else {
                    pending.first()
                }
                _state.update {
                    it.copy(
                        selectedAgentSessionKey = next.sessionKey,
                        subwindowMode = SubwindowMode.NeedsYouReviewer(next.id),
                    )
                }
                nextKeyToLoad = next.sessionKey
                // buildCleanupDeltaLocked drops unused terminal streams even when closingKey == next.sessionKey.
                buildCleanupDeltaLocked(
                    candidateKeys = listOfNotNull(closingKey),
                    subscribeKey = next.sessionKey,
                )
            }
        }
        dispatchWireDelta(delta)
        nextKeyToLoad?.let(::loadSessionItems)
    }

    fun popOutAgentWindow(context: Context, sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            _state.update {
                it.copy(
                    selectedAgentSessionKey = sessionKey,
                    poppedAgentWindowKey = sessionKey,
                )
            }
            buildCleanupDeltaLocked(emptyList(), subscribeKey = sessionKey)
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        ensureTerminalPreview(sessionKey)
        recordWorkspaceUpdate(context) { snap ->
            val merged = (listOf(sessionKey) + snap.normalizedDetachedKeys.filterNot { it == sessionKey })
                .take(SpatialWorkspaceSnapshot.MAX_DETACHED_AGENTS)
            snap.copy(detachedAgentKey = merged.firstOrNull(), detachedAgentKeys = merged)
        }
        PicoOsHooks.openDetachedAgentWindow(context, sessionKey.machineId, sessionKey.sessionId)
    }

    fun attachDetachedAgentWindow(sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            synchronized(terminalGridsLock) {
                detachedAgentWindows[sessionKey] = (detachedAgentWindows[sessionKey] ?: 0) + 1
            }
            buildCleanupDeltaLocked(emptyList(), subscribeKey = sessionKey)
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        ensureTerminalPreview(sessionKey)
    }

    fun detachAgentWindow(sessionKey: SessionKey) {
        val delta = synchronized(hubStorageLock) {
            synchronized(terminalGridsLock) {
                val remaining = (detachedAgentWindows[sessionKey] ?: 0) - 1
                if (remaining > 0) detachedAgentWindows[sessionKey] = remaining
                else detachedAgentWindows.remove(sessionKey)
            }
            buildCleanupDeltaLocked(listOf(sessionKey))
        }
        dispatchWireDelta(delta)
    }

    fun openRemoteScreenWindow(context: Context, machine: Machine) {
        synchronized(hubStorageLock) {
            val currentState = _state.value
            val isDemo = currentState.workspaceMode == WorkspaceMode.Demo
            val existing = currentState.remoteScreenTargets[machine.id]
            val webAccess = resolveHubWebAccessLocked()
            val liveUrl = webAccess?.hubUrl ?: activeLiveConnection?.route?.value?.endpoint?.url ?: activeHubUrl
            val isSystemTrusted = webAccess?.systemTrusted
                ?: RemoteScreenTargets.systemTrusted(activeFingerprint, liveUrl, activeSystemOrigins)
            val target = RemoteScreenTarget(
                machineId = machine.id,
                machineName = machine.displayName,
                hubUrl = liveUrl,
                bearerToken = activeToken,
                hubFingerprint = webAccess?.hubFingerprint ?: activeFingerprint,
                systemTrusted = isSystemTrusted,
                demoMode = isDemo,
                viewOnly = existing?.viewOnly ?: true,
                phase = existing?.phase ?: ScreenPhase.Unknown,
                os = RemoteScreenTargets.osOf(machine),
            )
            _state.update { current ->
                current.copy(
                    remoteScreenTargets = current.remoteScreenTargets + (machine.id to target),
                    activeRemoteScreenMachineId = machine.id,
                )
            }
        }
        recordWorkspaceUpdate(context) { it.copy(remoteScreenMachineId = machine.id) }
        PicoOsHooks.openDetachedRemoteScreenWindow(context, machine.id)
    }

    fun toggleRemoteScreenViewOnly(machineId: String? = null) {
        _state.update { current ->
            val target = if (machineId == null) current.remoteScreenTarget else current.remoteScreenTargetFor(machineId)
            if (target == null) return@update current
            val updated = target.copy(viewOnly = !target.viewOnly)
            current.copy(remoteScreenTargets = current.remoteScreenTargets + (target.machineId to updated))
        }
    }

    /** The Remote Screen page's phase for [machineId]; never creates a target for a machine this client doesn't know. */
    fun setRemoteScreenPhase(machineId: String, phase: ScreenPhase) {
        _state.update { current -> RemoteScreenTargets.withPhase(current, machineId, phase) }
    }

    // ---- Spatial Layout & Appearance Controls ----

    fun toggleSidebarCollapsed(context: Context? = null) {
        val nextCollapsed = !_state.value.sidebarCollapsed
        _state.update { it.copy(sidebarCollapsed = nextCollapsed) }
        val app = (context ?: appContext)?.applicationContext
        if (app != null) {
            SpatialLocale.saveSidebarCollapsed(app, nextCollapsed)
        }
        recordWorkspaceUpdate(app) { it.copy(sidebarCollapsed = nextCollapsed) }
    }

    fun setSpatialAppearance(context: Context, appearance: SpatialAppearance) {
        SpatialLocale.saveAppearanceKey(context.applicationContext, appearance.prefKey)
        _state.update { it.copy(spatialAppearance = appearance) }
    }

    // ---- Lightweight WeChat / Persona-Aligned Inline Dictation & 3D Voice Orb Controls ----

    /** Starts inline dictation inside [sessionKey]'s composer (tap or hold-to-talk), restoring draft on cancel. */
    fun startInlineDictation(context: Context, sessionKey: SessionKey, hostView: View? = null) =
        dictationCoordinator.startInlineDictation(context, sessionKey, hostView)

    /** Stops inline dictation: keeps joined words in draft when [sendNow] is false, or sends immediately when true. */
    fun stopInlineDictation(sendNow: Boolean = false) = dictationCoordinator.stopInlineDictation(sendNow)

    /** Cancels inline dictation and restores the exact pre-dictation draft untouched. */
    fun cancelInlineDictation() = dictationCoordinator.cancelInlineDictation()

    fun startVoiceListening(context: Context) = dictationCoordinator.startVoiceListening(context)

    fun stopVoiceListening(autoSend: Boolean = false) = dictationCoordinator.stopVoiceListening(autoSend)

    fun toggleVoiceListening(context: Context) = dictationCoordinator.toggleVoiceListening(context)

    /** Zero-arg compatibility overload delegating to the real AudioRecord engine when bootstrapped. */
    fun toggleVoiceListening() = dictationCoordinator.toggleVoiceListening()

    fun cancelVoiceListening() = dictationCoordinator.cancelVoiceListening()

    fun clearVoiceTranscript() = dictationCoordinator.clearVoiceTranscript()

    fun requestRecordAudioPermission(context: Context) = dictationCoordinator.requestRecordAudioPermission(context)

    fun onRecordAudioPermissionResult(context: Context, granted: Boolean) =
        dictationCoordinator.onRecordAudioPermissionResult(context, granted)

    fun onVoicePermissionResult(context: Context, granted: Boolean) =
        dictationCoordinator.onRecordAudioPermissionResult(context, granted)

    fun sendVoiceTranscript() = dictationCoordinator.sendVoiceTranscript()

    fun interruptVoiceOrAssistant() = dictationCoordinator.interruptVoiceOrAssistant()

    fun dispatchQuickVoicePrompt(context: Context, prompt: String) =
        dictationCoordinator.dispatchQuickVoicePrompt(prompt)

    /**
     * Sends [prompt] to the Assistant; false when there is no Assistant conversation to send it to yet. The spoken
     * words go on their own: a photo waiting in the composer, and the typed draft, stay where they are. When nothing
     * can be sent, the words wait in an empty composer field so they are not lost; a typed draft is never replaced.
     */
    fun dispatchVoicePrompt(prompt: String): Boolean {
        val text = prompt.trim()
        if (text.isEmpty()) return false
        synchronized(hubStorageLock) {
            val target = _state.value.activeAssistantSession?.key
            if (target == null || activeMessageTransport == null || activeHubScope == null) {
                _state.update { current ->
                    val fillKey = target?.takeIf { current.drafts[it].isNullOrBlank() }
                    current.copy(
                        primaryDestination = PrimaryDestination.Assistant,
                        activeWebDestination = null,
                        drafts = if (fillKey == null) current.drafts else current.drafts + (fillKey to text),
                        voiceState = current.voiceState.copy(status = VoiceCaptureStatus.Idle, isListening = false),
                        voiceOrb = RecognitionState.Unavailable(RecognitionState.Reason.NotConnected),
                        bannerNotice = appContext?.getString(R.string.spacepro_voice_orb_not_connected),
                    )
                }
                return false
            }
            _state.update { it.copy(primaryDestination = PrimaryDestination.Assistant, activeWebDestination = null) }
            return submitMessage(target, text, withComposer = false) == SubmitResult.Sent
        }
    }

    // ---- Agent Interrupt & Live Hub Parity Actions ----

    /** Read the launchers for the selected computer only when its picker is open. */
    suspend fun quickAgentLaunchers(machineId: String): List<AgentLauncher> {
        val service = synchronized(hubStorageLock) {
            val connection = checkNotNull(activeLiveConnection)
            val generation = lifecycleGen
            HttpAgentCreationService(
                scope = checkNotNull(activeHubId),
                baseUrl = checkNotNull(connection.route.value?.endpoint?.url ?: activeHubUrl),
                token = checkNotNull(activeToken),
                client = connection.http.client,
                isCurrent = { isCurrentLiveConnection(generation, connection) },
            )
        }
        return service.launchers(machineId)
    }

    fun startQuickAgentSession(
        machineId: String? = null,
        agent: String = "claude",
        cwd: String? = null,
        launcherName: String? = null,
    ) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val hubId: String?
        val token: String?
        val baseUrl: String?
        val activeScope: CoroutineScope
        val targetMachineId: String?
        val existingCwd: String?
        synchronized(hubStorageLock) {
            hubGen = lifecycleGen
            connection = activeLiveConnection
            hubId = activeHubId
            token = activeToken
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrl
            activeScope = hubCoroutineScope ?: scope
            val current = _state.value
            if (current.startingQuickAgent) return
            targetMachineId = machineId?.takeIf(String::isNotBlank)
                ?: current.selectedMachineFilterId
                ?: current.machines.firstOrNull { it.online }?.id
                ?: current.machines.firstOrNull()?.id
            existingCwd = cwd?.takeIf(String::isNotBlank)
                ?: current.agentSessions
                    .firstOrNull { it.machineId == targetMachineId && it.cwd.isNotBlank() }
                    ?.cwd
            if (connection != null && hubId != null && token != null && baseUrl != null && targetMachineId != null) {
                _state.update { it.copy(startingQuickAgent = true) }
            }
        }
        if (connection == null || hubId == null || token == null || baseUrl == null || targetMachineId == null) {
            val demoState = _state.value.takeIf { it.workspaceMode == WorkspaceMode.Demo }
            val existingDemo = demoState?.agentSessions?.firstOrNull()?.key
            if (existingDemo != null) {
                openAgentInSubwindow(existingDemo, SubwindowTab.Chat)
            }
            return
        }

        val normalizedAgent = normalizeQuickAgentId(agent)

        activeScope.launch(Dispatchers.IO) {
            try {
                val creator = HttpAgentCreationService(
                    scope = hubId,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                )
                val matchedLauncher = launcherName ?: creator.launchers(targetMachineId).firstOrNull { launcher ->
                    launcher.name.equals(normalizedAgent, ignoreCase = true) ||
                        launcher.agentType.equals(normalizedAgent, ignoreCase = true)
                }?.name ?: normalizedAgent

                val targetCwd = existingCwd ?: runCatching {
                    val dirs = creator.directories(targetMachineId, "")
                    dirs.recent.firstOrNull { it.path.isNotBlank() }?.path
                        ?: dirs.entries.firstOrNull { it.isGit && it.path.isNotBlank() }?.path
                        ?: dirs.path.takeIf(String::isNotBlank)
                }.getOrNull() ?: "~"

                val result = creator.start(
                    request = AgentStartRequest(
                        machineId = targetMachineId,
                        cwd = targetCwd,
                        launcher = matchedLauncher,
                        agentType = normalizedAgent,
                        async = true,
                    ),
                    operationId = UUID.randomUUID().toString(),
                )
                var createdKey: SessionKey? = null
                synchronized(hubStorageLock) {
                    if (!isCurrentLiveConnection(hubGen, connection)) return@launch
                    when (result) {
                        is AgentStartResult.Created -> {
                            val session = if (result.session.machineId.isBlank()) {
                                result.session.copy(machineId = targetMachineId)
                            } else {
                                result.session
                            }
                            createdKey = session.key
                            _state.update { current ->
                                val others = current.sessions.filterNot { it.key == session.key }
                                current.copy(
                                    sessions = listOf(session) + others,
                                    primaryDestination = PrimaryDestination.Agents,
                                    selectedAgentSessionKey = session.key,
                                    startingQuickAgent = false,
                                )
                            }
                        }
                        is AgentStartResult.Rejected -> {
                            _state.update {
                                it.copy(
                                    startingQuickAgent = false,
                                    bannerNotice = formatCoreText(result.message, it.selectedLanguageTag),
                                )
                            }
                        }
                        AgentStartResult.Pending, AgentStartResult.Unknown -> {
                            _state.update { it.copy(startingQuickAgent = false) }
                        }
                    }
                }
                createdKey?.let { key ->
                    openAgentInSubwindow(key, SubwindowTab.Chat)
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (err: Exception) {
                synchronized(hubStorageLock) {
                    if (isCurrentLiveConnection(hubGen, connection)) {
                        _state.update {
                            it.copy(
                                startingQuickAgent = false,
                                bannerNotice = formatUserFacingError(err, it.selectedLanguageTag),
                            )
                        }
                    }
                }
            }
        }
    }

    fun interruptSession(sessionKey: SessionKey) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val hubId: String?
        val token: String?
        val baseUrl: String?
        val activeScope: CoroutineScope
        val isDemo: Boolean
        synchronized(hubStorageLock) {
            hubGen = lifecycleGen
            connection = activeLiveConnection
            hubId = activeHubId
            token = activeToken
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrl
            activeScope = hubCoroutineScope ?: scope
            isDemo = activeDemoHub != null
        }
        if (connection != null && hubId != null && token != null && baseUrl != null) {
            activeScope.launch(Dispatchers.IO) {
                val ops = HttpAgentOperations(
                    scope = hubId,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                )
                runCatching { ops.interruptSession(sessionKey) }.onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (isCurrentLiveConnection(hubGen, connection)) {
                            _state.update { it.copy(bannerNotice = formatUserFacingError(err, it.selectedLanguageTag)) }
                        }
                    }
                }
            }
            return
        }
        if (isDemo) {
            sendTerminalKeys(sessionKey, listOf("ctrl+c"), "")
        }
    }

    /** The Overview glance window reports whether it is open, so the cockpit offers to bring it back instead of a second one. */
    fun setOverviewWindowOpen(open: Boolean) {
        _state.update { if (it.overviewWindowOpen == open) it else it.copy(overviewWindowOpen = open) }
        recordWorkspaceUpdate { it.copy(overviewOpen = open) }
    }

    // ---- Demo & Pairing Lifecycle ----

    fun enterDemo(context: Context) {
        val app = context.applicationContext
        appContext = app
        val demoGen: Long
        val childScope: CoroutineScope
        val previousResources: Pair<DemoHub?, OkHttpHubConnection?>
        synchronized(hubStorageLock) {
            previousResources = teardownActiveHubLocked(cancelPairing = true)
            demoGen = lifecycleGen
            childScope = createHubCoroutineScopeLocked()
        }
        cancelVoiceListening()
        previousResources.first?.close()
        previousResources.second?.close()
        val localizedContext = SpatialLocale.wrapContext(context)
        childScope.launch {
            val demo = DemoHub.fromAssets(localizedContext, childScope)
            val attached = synchronized(hubStorageLock) {
                if (lifecycleGen != demoGen) {
                    false
                } else {
                    activeDemoHub = demo
                    activeChatTransport = demo
                    activeMessageTransport = demo
                    activeHubScope = demo.hubScope
                    activeHubId = null
                    activeHubUrl = null
                    activeCandidates = emptyList()
                    activeToken = null
                    activeFingerprint = null
                    activeSystemOrigins = emptySet()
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
            val sessions = runCatching { demo.sessions() }.getOrDefault(emptyList())
            val interactions = runCatching { demo.interactions() }.getOrDefault(emptyList())
            val demoInbox = runCatching { parseInboxItems(demo.inbox()) }.getOrDefault(emptyList())
            val demoNow = Instant.now()
            val demoZone = ZoneId.systemDefault()
            val demoToday = demoNow.atZone(demoZone).toLocalDate()
            val demoTodos = listOf(
                Todo(
                    id = "demo-todo-1",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_review_pr),
                    dueDate = demoToday.toString(),
                    priority = "high",
                    stage = "review",
                    createdAt = demoNow.minusSeconds(3_600L).toString(),
                    updatedAt = demoNow.minusSeconds(1_200L).toString(),
                ),
                Todo(
                    id = "demo-todo-2",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_verify_build),
                    dueDate = demoToday.plusDays(1).toString(),
                    stage = "verify",
                    createdAt = demoNow.minusSeconds(7_200L).toString(),
                    updatedAt = demoNow.minusSeconds(3_600L).toString(),
                ),
                Todo(
                    id = "demo-todo-3",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_ship_notes),
                    doneAt = demoNow.minusSeconds(86_400L).toString(),
                    createdAt = demoNow.minusSeconds(172_800L).toString(),
                    updatedAt = demoNow.minusSeconds(86_400L).toString(),
                ),
            )
            val demoLoads = machines.filter { it.online }.mapIndexed { index, machine ->
                machine.id to MetricSample(
                    t = demoNow.epochSecond,
                    cpu = if (index == 0) 34.0 else 61.0,
                    memUsed = if (index == 0) 18L * 1024L * 1024L * 1024L else 12L * 1024L * 1024L * 1024L,
                    memTotal = 32L * 1024L * 1024L * 1024L,
                )
            }.toMap()
            val initialAssistant = sessions.firstOrNull { it.assistant && it.sessionId == mainId }
                ?: sessions.firstOrNull { it.assistant }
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

            val savedDemoWorkspace = appContext?.let { SpatialWorkspacePrefs.load(it, DEMO_WORKSPACE_HUB_ID) }
            synchronized(hubStorageLock) {
                if (lifecycleGen != demoGen || activeDemoHub !== demo) return@launch
                _state.update { current ->
                    SpatialUiState(
                        workspaceMode = WorkspaceMode.Demo,
                        primaryDestination = current.primaryDestination,
                        selectedLanguageTag = current.selectedLanguageTag,
                        spatialAppearance = current.spatialAppearance,
                        sidebarCollapsed = savedDemoWorkspace?.sidebarCollapsed ?: current.sidebarCollapsed,
                        overviewWindowOpen = current.overviewWindowOpen,
                        savedWorkspace = savedDemoWorkspace,
                        machines = machines,
                        sessions = sessions,
                        mainAssistantSessionId = mainId,
                        selectedAssistantSessionKey = initialAssistant?.key,
                        selectedAgentSessionKey = initialAgent?.key,
                        pendingInteractions = interactions,
                        remoteScreenTargets = initialScreen?.let { mapOf(it.machineId to it) }.orEmpty(),
                        remoteScreenCredentials = RemoteScreenTargets.demoCredentials,
                        activeRemoteScreenMachineId = initialScreen?.machineId,
                        hubParity = HubParitySnapshot(
                            inboxItems = demoInbox,
                            todos = demoTodos,
                            tokenUsage = SpatialParityCodecs.demoTokenUsage(demoToday),
                            extensions = SpatialParityCodecs.demoExtensions(),
                            subscriptions = SpatialParityCodecs.demoSubscriptions(),
                            machineLoads = demoLoads,
                        ),
                        knowledge = SpatialKnowledgeState(
                            selectedKind = persona.core.contracts.api.KnowledgeKind.Projects,
                            entries = SpatialKnowledgeFilesModel.demoEntries(persona.core.contracts.api.KnowledgeKind.Projects),
                        ),
                    )
                }
                attachHubCollectorsLocked(
                    connection = demo,
                    hubGen = demoGen,
                    activeScope = childScope,
                    chatTransport = demo,
                    hubScope = demo.hubScope,
                )
                noticeCollectorJob?.cancel()
                noticeCollectorJob = childScope.launch {
                    demo.notices.collect { note ->
                        synchronized(hubStorageLock) {
                            if (lifecycleGen != demoGen || activeDemoHub !== demo) return@collect
                            _state.update { it.copy(bannerNotice = note) }
                        }
                    }
                }
            }

            initialAssistant?.key?.let { key ->
                loadSessionItemsFor(key, demoGen, demo, demo.hubScope, childScope)
            }
            initialAgent?.key?.let { key ->
                loadSessionItemsFor(key, demoGen, demo, demo.hubScope, childScope)
                ensureTerminalPreview(key)
            }

            if (isCurrentHubGen(demoGen)) {
                demo.reconnect()
            }
        }
    }

    fun exitDemo() {
        val previousResources = synchronized(hubStorageLock) {
            val resources = teardownActiveHubLocked(cancelPairing = true)
            _state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    spatialAppearance = it.spatialAppearance,
                    sidebarCollapsed = it.sidebarCollapsed,
                    overviewWindowOpen = it.overviewWindowOpen,
                    savedWorkspace = null,
                    workspaceMode = WorkspaceMode.Unpaired,
                )
            }
            resources
        }
        cancelVoiceListening()
        previousResources.first?.close()
        previousResources.second?.close()
        probeLocalMacHub()
    }

    fun onQrPairingScanned(context: Context, scannedText: String) {
        val parsed = PairingInputParser.parse(scannedText)
        if (parsed == null) {
            _state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        val app = context.applicationContext
        appContext = app
        synchronized(hubStorageLock) {
            if (queueReplacementIfPaired(parsed, SecureHubStore.hasStoredHub(app))) return
            pairWithParsed(context = app, parsed = parsed, isAutoPair = false)
        }
    }

    /** Keep the exact request being confirmed stable and keep its one-use code out of the UI. */
    internal fun queueReplacementIfPaired(parsed: ParsedPairingInput, hasStoredHub: Boolean): Boolean =
        synchronized(hubStorageLock) {
            if (!hasStoredHub && _state.value.workspaceMode !is WorkspaceMode.Live) return@synchronized false
            if (pendingExternalPairing == null) {
                pendingExternalPairing = parsed
                _state.update {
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
        synchronized(hubStorageLock) {
            val parsed = pendingExternalPairing ?: return
            pairWithParsed(context.applicationContext, parsed, isAutoPair = false)
        }
    }

    fun dismissPendingPairLink() {
        synchronized(hubStorageLock) {
            pendingExternalPairing = null
            _state.update { it.copy(pendingPairLinkConfirmation = null) }
        }
    }

    fun pairFromInputs(
        context: Context,
        rawLink: String = _state.value.pairingLinkInput,
        manualToken: String = _state.value.pairingTokenInput,
    ) {
        val app = context.applicationContext
        appContext = app
        val parsed = PairingInputParser.parse(rawLink, manualToken)
        if (parsed == null) {
            _state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_input")) }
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
        synchronized(hubStorageLock) {
            dismissPendingPairLink()
            pairing.start(scope) { attempt ->
                pairing.whileCurrent(attempt) {
                    _state.update {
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
                        _state.update { it.copy(pairingStatus = PairingStatus.Failed(formatPairingFailure(error, it.selectedLanguageTag))) }
                    }
                } finally {
                    pairing.whileCurrent(attempt) {
                        _state.update { it.copy(autoPairingInProgress = false) }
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
            val allowedUrls = pairedHubUrls(paired, SecureHubStore.load(context), isLoopbackInitiated)
            if (allowedUrls.isEmpty()) {
                _state.update {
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
                _state.update {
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
        cancelVoiceListening()
        activation.previousResources.first?.close()
        activation.previousResources.second?.close()
        if (isCurrentLiveConnection(activation.generation, activation.connection)) {
            activation.connection.reconnect()
        }
    }

    /** Pairs at the link's addresses, or through the SSH tunnel when they do not answer ([SpaceProSshTunnel.pair]). */
    private suspend fun pairThroughWay(parsed: ParsedPairingInput, attempt: Job): PairedHub = sshTunnel.pair(
        addresses = listOf(parsed.url) + parsed.alternates,
        loopbackLink = PairingInputParser.isLoopbackPairing(parsed),
        onTunnel = {
            pairing.whileCurrent(attempt) {
                _state.update { it.copy(pairingStatus = PairingStatus.Connecting(SSH_TUNNEL_STAGE)) }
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
                _state.update { it.copy(pairingStatus = PairingStatus.Connecting(progress.stage.name)) }
            }
        }
    }

    fun loadSshKey() {
        scope.launch { sshTunnel.loadKey() }
    }

    fun editSshTunnel(
        host: String? = null,
        port: String? = null,
        user: String? = null,
        targetHost: String? = null,
        targetPort: String? = null,
    ) = sshTunnel.edit(host, port, user, targetHost, targetPort)

    fun setSshAlways(on: Boolean) {
        scope.launch { val _ = sshTunnel.setAlways(on) }
    }

    /** [trust]: the server key the user confirmed after the first test showed it. */
    fun testAndSaveSshTunnel(trust: SshHostKey? = null) {
        scope.launch { val _ = sshTunnel.testAndSave(trust) }
    }

    fun dismissSshQuestion() = sshTunnel.dismissQuestion()

    fun deleteSshTunnel() {
        scope.launch { val _ = sshTunnel.delete() }
    }

    /** A saved, switched or removed route reaches the live connection, which picks its way again when that may change. */
    private fun applySshRoute() {
        val (connection, tunnels) = synchronized(hubStorageLock) {
            val connection = activeLiveConnection ?: return
            val hubId = activeHubId ?: return
            val address = activeHubUrl ?: return
            connection to sshTunnel.tunnelsFor(hubId, address)
        }
        connection.updateTunnels(tunnels)
    }

    fun disconnectHub(context: Context) {
        val app = context.applicationContext
        appContext = app
        var previousHubId: String? = null
        val previousResources = synchronized(hubStorageLock) {
            previousHubId = activeHubId
            val resources = teardownActiveHubLocked(cancelPairing = true)
            clearPersistedHub(app)
            _state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    spatialAppearance = it.spatialAppearance,
                    sidebarCollapsed = it.sidebarCollapsed,
                    overviewWindowOpen = it.overviewWindowOpen,
                    savedWorkspace = null,
                    workspaceMode = WorkspaceMode.Unpaired,
                )
            }
            resources
        }
        cancelVoiceListening()
        previousResources.first?.close()
        previousResources.second?.close()
        // Unpaired: its tunnel is not started early next time, and its last failure goes.
        previousHubId?.let { sshTunnel.ways.close(it) }
        probeLocalMacHub()
    }

    fun sendMessage(sessionKey: SessionKey, rawText: String) {
        val _ = submitMessage(sessionKey, rawText)
    }

    /**
     * A quick-prompt chip: sends its fixed words on their own, leaving the composer's draft and photos untouched, so a
     * photo still on its way neither blocks the chip nor rides along with it.
     */
    fun sendQuickPrompt(sessionKey: SessionKey, prompt: String) {
        val _ = submitMessage(sessionKey, prompt, withComposer = false)
    }

    /** Why [submitMessage] did or did not send, so no hub is never confused with a photo still on its way. */
    internal enum class SubmitResult { Sent, NoHub, NothingToSend, PhotosNotReady }

    /**
     * Sends the typed words with the conversation's ready photos. The photos' paths ride in an `<attached_images>`
     * block, as the phone writes. With [withComposer] false only [rawText] goes (a voice or quick prompt): the
     * composer's draft and photos are neither sent nor cleared.
     */
    internal fun submitMessage(sessionKey: SessionKey, rawText: String, withComposer: Boolean = true): SubmitResult {
        val words = rawText.trim()
        val hubGen: Long
        val transport: MessageTransport
        val chatTransport: ChatTransport?
        val hubScope: HubScope
        val activeScope: CoroutineScope
        val clientMsgId: String
        val text: String
        val sentPhotos: List<PendingPhoto>
        val sentIds: Set<String>
        synchronized(hubStorageLock) {
            transport = activeMessageTransport ?: return SubmitResult.NoHub
            hubScope = activeHubScope ?: return SubmitResult.NoHub
            chatTransport = activeChatTransport
            activeScope = hubCoroutineScope ?: scope
            hubGen = lifecycleGen
            val photos = if (withComposer) _state.value.pendingPhotos[sessionKey].orEmpty() else emptyList()
            when (PhotoMessage.canSend(words, photos)) {
                SendGate.Ready -> Unit
                SendGate.Empty -> return SubmitResult.NothingToSend
                SendGate.PhotosNotReady -> return SubmitResult.PhotosNotReady
            }
            sentPhotos = photos.filter { it.state is PhotoState.Ready }
            sentIds = sentPhotos.map { it.id }.toSet()
            val photoPaths = sentPhotos.mapNotNull { (it.state as? PhotoState.Ready)?.remotePath }
            text = if (photoPaths.isEmpty()) words else PhotoMessage.compose(words, photoPaths, photoCoordinator.photoOnlyWords)

            // Reuse the same opId/clientMessageId when retrying an identical restored draft after NoReceipt. Only the
            // composer's own sends read or write the saved id: a voice or quick prompt neither reuses nor overwrites it,
            // so resending the restored draft after one still goes out under its original id.
            clientMsgId = synchronized(terminalGridsLock) {
                val saved = if (withComposer) retryOpIds[sessionKey] else null
                if (saved != null && saved.first == text) {
                    saved.second
                } else {
                    UUID.randomUUID().toString()
                }
            }
            val optimistic = OptimisticMessage(
                clientMessageId = clientMsgId,
                text = PhotoMessage.shown(text).text,
                status = OptimisticStatus.Processing,
                photoPaths = photoPaths,
            )
            // Super Rule 5: immediate local feedback ("Processing") before network scheduling or model output.
            _state.update { current ->
                val prevList = current.optimisticMessages[sessionKey].orEmpty()
                    .filterNot { it.clientMessageId == clientMsgId }
                val leftPhotos = current.pendingPhotos[sessionKey].orEmpty().filterNot { it.id in sentIds }
                current.copy(
                    drafts = if (withComposer) current.drafts + (sessionKey to "") else current.drafts,
                    optimisticMessages = current.optimisticMessages + (sessionKey to (prevList + optimistic)),
                    pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, leftPhotos),
                    // Still this message's until the hub answers: they hold the composer's photo slot meanwhile.
                    sendingPhotos = current.sendingPhotos.withPhotos(
                        sessionKey,
                        current.sendingPhotos[sessionKey].orEmpty() + sentPhotos,
                    ),
                )
            }
        }

        activeScope.launch {
            val result = runCatching {
                transport.send(
                    MessageRequest(
                        scope = hubScope,
                        session = sessionKey,
                        text = text,
                        clientMessageId = clientMsgId,
                        opId = clientMsgId,
                    ),
                )
            }.getOrElse { err ->
                if (err is CancellationException) throw err
                MessageTransportResult.HubError(
                    error = formatUserFacingError(err, _state.value.selectedLanguageTag),
                    retryable = true,
                )
            }
            var shouldReload = false
            synchronized(hubStorageLock) {
                if (lifecycleGen != hubGen || activeHubScope !== hubScope) {
                    // The workspace was replaced while sending; its photos are of no further use.
                    sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                    return@launch
                }
                _state.update { current ->
                    val left = current.sendingPhotos[sessionKey].orEmpty().filterNot { it.id in sentIds }
                    current.copy(sendingPhotos = current.sendingPhotos.withPhotos(sessionKey, left))
                }
                when (result) {
                    MessageTransportResult.Accepted, MessageTransportResult.Kept -> {
                        forgetRetryOpId(sessionKey, withComposer)
                        sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                        _state.update { current ->
                            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Delivered) else it
                            }
                            current.copy(optimisticMessages = current.optimisticMessages + (sessionKey to updated))
                        }
                        shouldReload = true
                    }
                    MessageTransportResult.Held -> {
                        forgetRetryOpId(sessionKey, withComposer)
                        sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                        _state.update { current ->
                            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Held) else it
                            }
                            current.copy(optimisticMessages = current.optimisticMessages + (sessionKey to updated))
                        }
                        shouldReload = true
                    }
                    MessageTransportResult.NoReceipt, MessageTransportResult.NotSent -> {
                        // Preserve retryOpIds on both NoReceipt and offline NotSent so retries stay idempotent.
                        if (withComposer) synchronized(terminalGridsLock) { retryOpIds[sessionKey] = text to clientMsgId }
                        val code = if (result == MessageTransportResult.NoReceipt) "no_receipt" else "not_sent"
                        restoreUnsent(sessionKey, clientMsgId, code, words, sentPhotos)
                    }
                    else -> {
                        forgetRetryOpId(sessionKey, withComposer)
                        val reason = (result as? MessageTransportResult.HubError)?.error
                        restoreUnsent(sessionKey, clientMsgId, reason, words, sentPhotos)
                    }
                }
            }
            if (shouldReload && chatTransport != null) {
                loadSessionItemsFor(sessionKey, hubGen, chatTransport, hubScope, activeScope)
            }
        }
        return SubmitResult.Sent
    }

    private fun forgetRetryOpId(sessionKey: SessionKey, withComposer: Boolean) {
        if (withComposer) synchronized(terminalGridsLock) { val _ = retryOpIds.remove(sessionKey) }
    }

    /**
     * A message that did not get through: its bubble turns Failed, the typed [words] (never the composed text with its
     * image block) go back into the field, and its photos come back as ready. They are already on the computer, so
     * sending again does not upload them twice.
     */
    private fun restoreUnsent(
        sessionKey: SessionKey,
        clientMsgId: String,
        error: String?,
        words: String,
        photos: List<PendingPhoto>,
    ) {
        _state.update { current ->
            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Failed, error = error) else it
            }
            val restoredDraft = current.drafts[sessionKey].orEmpty().ifEmpty { words }
            val held = current.pendingPhotos[sessionKey].orEmpty()
            val restoredPhotos = photos.filterNot { photo -> held.any { it.id == photo.id } } + held
            current.copy(
                drafts = current.drafts + (sessionKey to restoredDraft),
                optimisticMessages = current.optimisticMessages + (sessionKey to updated),
                pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, restoredPhotos),
            )
        }
    }

    /**
     * The composer's camera button: takes a photo for [sessionKey] through [PhotoCaptureActivity]. Demo mode has no
     * computer to send it to, so it only explains that.
     */
    fun attachPhoto(context: Context, sessionKey: SessionKey) = photoCoordinator.attachPhoto(context, sessionKey)

    /** Adds a Capturing tile and returns its id, or null when no photo can be taken now (Demo, offline, no room). */
    internal fun beginPhotoCapture(sessionKey: SessionKey): String? = photoCoordinator.beginPhotoCapture(sessionKey)

    /** The camera wrote [file] for [photoId]: stage it as a JPEG and send it to the session's computer. */
    fun onPhotoCaptured(sessionKey: SessionKey, photoId: String, file: File) =
        photoCoordinator.onPhotoCaptured(sessionKey, photoId, file)

    internal suspend fun uploadStagedPhoto(sessionKey: SessionKey, photoId: String, staged: File) =
        photoCoordinator.uploadStagedPhoto(sessionKey, photoId, staged)

    /** The capture did not produce a photo: Cancelled drops the tile silently; anything else stays as a Failed tile. */
    fun onPhotoCaptureFailed(sessionKey: SessionKey, photoId: String, reason: PhotoFailure) =
        photoCoordinator.onPhotoCaptureFailed(sessionKey, photoId, reason)

    fun removePendingPhoto(sessionKey: SessionKey, photoId: String) =
        photoCoordinator.removePendingPhoto(sessionKey, photoId)

    /** The tile's Retry: sends a kept photo again, or opens the camera again when there is nothing to send. */
    fun retryPendingPhoto(context: Context, sessionKey: SessionKey, photoId: String) =
        photoCoordinator.retryPendingPhoto(context, sessionKey, photoId)

    internal fun sweepPhotoCaptures(
        directory: File,
        sweptBefore: Long = System.currentTimeMillis() - SpatialPhotoCoordinator.CAPTURE_SWEEP_GRACE_MILLIS,
    ) = photoCoordinator.sweepPhotoCaptures(directory, sweptBefore)

    /** Wires live transports without a hub connection, so the composer's send and photo paths run on the JVM. */
    internal fun installLiveTransportsForTest(
        hubScope: HubScope,
        transport: MessageTransport,
        composer: ChatComposerService?,
        workspaceMode: WorkspaceMode = WorkspaceMode.Live("https://hub.example.com", hubScope.hubId, ConnectionState.Online),
        imageLimits: ImageLimitsTable = ImageLimitsTable.Standard,
        sessions: List<Session> = emptyList(),
        chatTransport: ChatTransport? = null,
        inboxTransport: InboxAssistantTransport? = null,
        tasksApi: TasksApi? = null,
        hubParity: HubParitySnapshot? = null,
    ) {
        synchronized(hubStorageLock) {
            activeHubScope = hubScope
            activeMessageTransport = transport
            activeComposerService = composer
            if (chatTransport != null) activeChatTransport = chatTransport
            if (inboxTransport != null) activeInboxTransport = inboxTransport
            if (tasksApi != null) activeTasksApi = tasksApi
            activeImageLimits = { imageLimits }
            itemsAutoRetryJobs.values.forEach { it.cancel() }
            itemsAutoRetryJobs.clear()
            itemsAutoRetryAttempts.clear()
            approvalCoordinator.clearResolvingCountsLocked()
        }
        _state.update { current ->
            current.copy(
                workspaceMode = workspaceMode,
                sessions = sessions,
                resolvingInteractionIds = emptySet(),
                interactionAckResetGenerations = emptyMap(),
                hubParity = hubParity ?: current.hubParity,
            )
        }
    }

    fun toggleSessionReviewPicker(sessionKey: SessionKey) = approvalCoordinator.toggleSessionReviewPicker(sessionKey)

    fun openSessionReviewPicker(sessionKey: SessionKey) = approvalCoordinator.openSessionReviewPicker(sessionKey)

    fun closeSessionReviewPicker(sessionKey: SessionKey) = approvalCoordinator.closeSessionReviewPicker(sessionKey)

    /** Refreshes `GET /api/v1/sessions/{mid}/{sid}/review` strictly scoped to [sessionKey], clearing any prior error. */
    fun refreshSessionReview(sessionKey: SessionKey) = approvalCoordinator.refreshSessionReview(sessionKey)

    /** Starts an independent review strictly scoped to [sessionKey], never polluting another session's `running` state. */
    fun startSessionReview(sessionKey: SessionKey, request: SessionReviewRequest = SessionReviewRequest()) =
        approvalCoordinator.startSessionReview(sessionKey, request)

    fun resolveInteraction(
        interaction: Interaction,
        action: AnswerAction,
        draft: AnswerDraft = AnswerDraft(),
    ) = approvalCoordinator.resolveInteraction(interaction, action, draft)

    fun sendTerminalKeys(sessionKey: SessionKey, keys: List<String>, text: String = "") =
        terminalCoordinator.sendTerminalKeys(sessionKey, keys, text)

    /**
     * The terminal panel measured itself at [size]: remember it for later subscribes and, when it differs from the
     * grid the panel was drawn at, ask the hub to resize the terminal (`terminal_input` with `control`, #21529).
     * Demo terminals redraw their sample at the new width.
     */
    fun setTerminalViewport(sessionKey: SessionKey, role: TerminalPanelRole, size: TerminalSize) =
        terminalCoordinator.setTerminalViewport(sessionKey, role, size)

    /** A terminal panel left the screen; the session's next panel, if any, takes over the size. */
    fun releaseTerminalViewport(sessionKey: SessionKey, role: TerminalPanelRole) =
        terminalCoordinator.releaseTerminalViewport(sessionKey, role)

    fun handleIncomingCommand(context: Context, command: PicoOsHooks.ResolvedIntentCommand) {
        when (command) {
            PicoOsHooks.ResolvedIntentCommand.OpenAssistant -> selectPrimaryDestination(PrimaryDestination.Assistant)
            PicoOsHooks.ResolvedIntentCommand.OpenAgents -> selectPrimaryDestination(PrimaryDestination.Agents)
            PicoOsHooks.ResolvedIntentCommand.ReviewNeedsYou -> reviewNextNeedsYou()
            PicoOsHooks.ResolvedIntentCommand.StartQrPairing -> QrPairingScanActivity.launch(context)
            PicoOsHooks.ResolvedIntentCommand.StartVoiceInput -> {
                PicoOsHooks.openVoiceOrbWindow(context)
                startVoiceListening(context)
            }
            PicoOsHooks.ResolvedIntentCommand.EnterDemo -> enterDemo(context)
            is PicoOsHooks.ResolvedIntentCommand.PairLink -> onQrPairingScanned(context, command.link)
            is PicoOsHooks.ResolvedIntentCommand.OpenAgentWindow -> {
                val target = if (!command.machineId.isNullOrBlank() && !command.sessionId.isNullOrBlank()) {
                    SessionKey(command.machineId, command.sessionId)
                } else {
                    _state.value.agentSessions.firstOrNull()?.key
                }
                if (target != null) popOutAgentWindow(context, target)
            }
            is PicoOsHooks.ResolvedIntentCommand.OpenRemoteScreen -> {
                val requestedId = command.machineId?.trim()?.takeIf(String::isNotEmpty)
                // Never falls back to a different machine when an explicit machineId is unknown; without one, the
                // computer already chosen comes first.
                val machine = RemoteScreenTargets.machineForRequest(_state.value, requestedId)
                val boundId = requestedId ?: _state.value.activeRemoteScreenMachineId
                when {
                    machine != null -> openRemoteScreenWindow(context, machine)
                    // Cold start: the hub reconnect has not delivered machines yet. Open the window bound to the
                    // requested (or already chosen) machine; it hydrates its target once that machine appears (#21529).
                    boundId != null -> PicoOsHooks.openDetachedRemoteScreenWindow(context, boundId)
                }
            }
        }
    }

    private fun isCurrentHubGen(hubGen: Long): Boolean = synchronized(hubStorageLock) {
        lifecycleGen == hubGen
    }

    private fun isCurrentLiveConnection(hubGen: Long, connection: OkHttpHubConnection): Boolean = synchronized(hubStorageLock) {
        lifecycleGen == hubGen && activeLiveConnection === connection
    }

    fun loadSessionItems(sessionKey: SessionKey) {
        val hubGen: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            transport = activeChatTransport ?: return
            hubScope = activeHubScope ?: return
            activeScope = hubCoroutineScope ?: scope
            hubGen = lifecycleGen
        }
        loadSessionItemsFor(
            sessionKey = sessionKey,
            hubGen = hubGen,
            transport = transport,
            hubScope = hubScope,
            activeScope = activeScope,
        )
    }

    fun retrySessionItems(sessionKey: SessionKey) {
        val hubGen: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (_state.value.itemsLoadBySession[sessionKey]?.retrying == true) return
            transport = activeChatTransport ?: return
            hubScope = activeHubScope ?: return
            activeScope = hubCoroutineScope ?: scope
            hubGen = lifecycleGen
            itemsAutoRetryJobs.remove(sessionKey)?.cancel()
            itemsAutoRetryAttempts.remove(sessionKey)
            _state.update { current ->
                val prev = current.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                current.copy(
                    itemsLoadBySession = current.itemsLoadBySession + (
                        sessionKey to prev.copy(retrying = true, autoRetryPending = false)
                    ),
                )
            }
        }
        loadSessionItemsFor(
            sessionKey = sessionKey,
            hubGen = hubGen,
            transport = transport,
            hubScope = hubScope,
            activeScope = activeScope,
            fromRetry = true,
        )
    }

    private fun loadSessionItemsFor(
        sessionKey: SessionKey,
        hubGen: Long,
        transport: ChatTransport,
        hubScope: HubScope,
        activeScope: CoroutineScope,
        fromRetry: Boolean = false,
    ) {
        activeScope.launch {
            try {
                val response = transport.items(sessionKey, ItemsQuery())
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@launch
                    val prevLoad = _state.value.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                    if (!response.fallback) {
                        itemsAutoRetryJobs.remove(sessionKey)?.cancel()
                        itemsAutoRetryAttempts.remove(sessionKey)
                    }
                    val fallbackRetryArmed = if (response.fallback && prevLoad.errorKind != ItemsErrorKind.Unavailable) {
                        armSpatialItemsAutoRetryLocked(sessionKey, hubGen, transport, hubScope, activeScope)
                    } else {
                        if (response.fallback) itemsAutoRetryJobs.remove(sessionKey)?.cancel()
                        false
                    }
                    _state.update { current ->
                        val merged = mergeSessionItems(current.itemsBySession[sessionKey].orEmpty(), response.items)
                        val nextLoad = if (response.fallback) {
                            prevLoad.copy(partial = true, retrying = false, autoRetryPending = fallbackRetryArmed)
                        } else {
                            SessionItemsLoadState(
                                anchored = true,
                                partial = false,
                                errorKind = null,
                                errorMessage = null,
                                retrying = false,
                                autoRetryPending = false,
                            )
                        }
                        current.copy(
                            itemsBySession = current.itemsBySession + (sessionKey to merged),
                            itemsLoadBySession = current.itemsLoadBySession + (sessionKey to nextLoad),
                        )
                    }
                }
            } catch (cancelled: CancellationException) {
                if (fromRetry) {
                    synchronized(hubStorageLock) {
                        if (lifecycleGen == hubGen && activeHubScope === hubScope) {
                            _state.update { current ->
                                val prev = current.itemsLoadBySession[sessionKey] ?: return@update current
                                current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to prev.copy(retrying = false)))
                            }
                        }
                    }
                }
                throw cancelled
            } catch (err: Exception) {
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@launch
                    val existingItems = _state.value.itemsBySession[sessionKey].orEmpty()
                    val prevLoad = _state.value.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                    val needsRecovery = existingItems.isEmpty() || !prevLoad.anchored
                    if (!needsRecovery) {
                        if (fromRetry) {
                            _state.update { current ->
                                current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to prevLoad.copy(retrying = false)))
                            }
                        }
                        return@launch
                    }
                    val (kind, retryable) = classifySpatialItemsError(err)
                    val canScheduleAuto = if (retryable) {
                        armSpatialItemsAutoRetryLocked(sessionKey, hubGen, transport, hubScope, activeScope)
                    } else {
                        itemsAutoRetryJobs.remove(sessionKey)?.cancel()
                        false
                    }
                    val nextLoad = prevLoad.copy(
                        errorKind = kind,
                        errorMessage = formatUserFacingError(err, _state.value.selectedLanguageTag),
                        retrying = false,
                        autoRetryPending = canScheduleAuto,
                    )
                    _state.update { current ->
                        current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to nextLoad))
                    }
                }
            }
        }
    }

    /** Holding [hubStorageLock]: schedules the next bounded `/items` recovery attempt, or returns false once budget is exhausted. */
    private fun armSpatialItemsAutoRetryLocked(
        sessionKey: SessionKey,
        hubGen: Long,
        transport: ChatTransport,
        hubScope: HubScope,
        activeScope: CoroutineScope,
    ): Boolean {
        val current = _state.value
        val hasActiveSelection = synchronized(terminalGridsLock) {
            current.selectedAssistantSessionKey != null ||
                current.subwindowMode != SubwindowMode.None ||
                detachedAgentWindows.isNotEmpty()
        }
        if (hasActiveSelection && !synchronized(terminalGridsLock) { isSessionInUseLocked(current, sessionKey) }) {
            itemsAutoRetryJobs.remove(sessionKey)?.cancel()
            itemsAutoRetryAttempts.remove(sessionKey)
            return false
        }
        val attempts = itemsAutoRetryAttempts[sessionKey] ?: 0
        if (attempts >= itemsAutoRetryDelaysMs.size) {
            itemsAutoRetryJobs.remove(sessionKey)?.cancel()
            return false
        }
        if (itemsAutoRetryJobs[sessionKey]?.isActive == true) return true
        val delayMs = itemsAutoRetryDelaysMs[attempts]
        itemsAutoRetryJobs[sessionKey] = activeScope.launch {
            delay(delayMs)
            val selfJob = currentCoroutineContext()[Job]
            val runNow = synchronized(hubStorageLock) {
                if (itemsAutoRetryJobs[sessionKey] === selfJob) {
                    itemsAutoRetryJobs.remove(sessionKey)
                }
                if (lifecycleGen != hubGen || activeHubScope !== hubScope) return@synchronized false
                val load = _state.value.itemsLoadBySession[sessionKey]
                val count = itemsAutoRetryAttempts[sessionKey] ?: 0
                val needsRecovery = load != null && !load.anchored &&
                    (load.errorKind != null || load.partial) &&
                    load.errorKind != ItemsErrorKind.Unavailable
                if (!needsRecovery || load.retrying || count >= itemsAutoRetryDelaysMs.size) {
                    if (load != null && load.autoRetryPending) {
                        _state.update { current ->
                            current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to load.copy(autoRetryPending = false)))
                        }
                    }
                    return@synchronized false
                }
                itemsAutoRetryAttempts[sessionKey] = count + 1
                _state.update { current ->
                    current.copy(
                        itemsLoadBySession = current.itemsLoadBySession + (
                            sessionKey to load.copy(retrying = true, autoRetryPending = false)
                        ),
                    )
                }
                true
            }
            if (runNow) {
                loadSessionItemsFor(
                    sessionKey = sessionKey,
                    hubGen = hubGen,
                    transport = transport,
                    hubScope = hubScope,
                    activeScope = activeScope,
                    fromRetry = true,
                )
            }
        }
        return true
    }

    internal fun activeItemsAutoRetryCountForTest(): Int = synchronized(hubStorageLock) { itemsAutoRetryJobs.size }

    private data class SubscriptionWireDelta(
        val hubGen: Long,
        val connection: OkHttpHubConnection?,
        val terminalTransport: HubTerminalTransport?,
        val subscribeSessions: List<SessionKey> = emptyList(),
        val unsubscribeSessions: List<SessionKey> = emptyList(),
        val unsubscribeTerminals: List<SessionKey> = emptyList(),
    )

    private fun isSessionInUseLocked(state: SpatialUiState, sessionKey: SessionKey): Boolean {
        val usedByAssistant = state.selectedAssistantSessionKey == sessionKey
        val usedByInspector = (state.subwindowMode as? SubwindowMode.AgentInspector)?.sessionKey == sessionKey
        val usedByReviewer = subwindowSessionKey(state) == sessionKey
        val usedByDetached = (detachedAgentWindows[sessionKey] ?: 0) > 0
        return usedByAssistant || usedByInspector || usedByReviewer || usedByDetached
    }

    private fun isTerminalInUseLocked(state: SpatialUiState, sessionKey: SessionKey): Boolean {
        val inspector = state.subwindowMode as? SubwindowMode.AgentInspector
        val usedByInspector = inspector?.sessionKey == sessionKey && inspector.tab == SubwindowTab.Terminal
        val usedByDetached = (detachedAgentWindows[sessionKey] ?: 0) > 0
        return usedByInspector || usedByDetached
    }

    private fun buildCleanupDeltaLocked(
        candidateKeys: Collection<SessionKey>,
        subscribeKey: SessionKey? = null,
    ): SubscriptionWireDelta {
        val current = _state.value
        val unsubTerms = mutableListOf<SessionKey>()
        val unsubSess = mutableListOf<SessionKey>()
        val subSess = mutableListOf<SessionKey>()
        synchronized(terminalGridsLock) {
            for (key in candidateKeys.distinct()) {
                if (!isTerminalInUseLocked(current, key) && activeTerminalSessions.remove(key)) {
                    unsubTerms += key
                }
                if (!isSessionInUseLocked(current, key)) {
                    if (subscribedSessions.remove(key)) {
                        unsubSess += key
                    }
                    itemsAutoRetryJobs.remove(key)?.cancel()
                    itemsAutoRetryAttempts.remove(key)
                    val prevLoad = _state.value.itemsLoadBySession[key]
                    if (prevLoad != null && prevLoad.autoRetryPending) {
                        _state.update { state ->
                            val cur = state.itemsLoadBySession[key] ?: return@update state
                            state.copy(itemsLoadBySession = state.itemsLoadBySession + (key to cur.copy(autoRetryPending = false)))
                        }
                    }
                }
            }
            if (subscribeKey != null) {
                subscribedSessions += subscribeKey
                subSess += subscribeKey
            }
        }
        return SubscriptionWireDelta(
            hubGen = lifecycleGen,
            connection = activeLiveConnection,
            terminalTransport = activeTerminalTransport,
            subscribeSessions = subSess,
            unsubscribeSessions = unsubSess,
            unsubscribeTerminals = unsubTerms,
        )
    }

    private fun dispatchWireDelta(delta: SubscriptionWireDelta) {
        val terminal = delta.terminalTransport
        if (terminal != null) {
            delta.unsubscribeTerminals.forEach { key ->
                unsubscribeTerminalIfUntracked(terminal, key, delta.hubGen)
            }
        }
        val conn = delta.connection
        if (conn != null) {
            delta.unsubscribeSessions.forEach { key ->
                sendSessionUnsubscribeIfUntracked(conn, key, delta.hubGen)
            }
            delta.subscribeSessions.forEach { key ->
                sendSessionSubscribeIfStillTracked(conn, key, delta.hubGen)
            }
        }
    }

    internal fun buildSessionSubscribePayload(sessionKey: SessionKey): JsonObject {
        val state = _state.value
        val anchored = state.itemsLoadBySession[sessionKey]?.anchored == true
        val highestSeq = if (anchored) state.itemsBySession[sessionKey]?.lastOrNull()?.seq else null
        return buildJsonObject {
            put("type", "subscribe")
            put("machine_id", sessionKey.machineId)
            put("session_id", sessionKey.sessionId)
            if (highestSeq != null && highestSeq > 0L) {
                put("since_seq", highestSeq)
            }
        }
    }

    private fun sendSessionSubscribe(connection: OkHttpHubConnection, sessionKey: SessionKey) {
        connection.send(buildSessionSubscribePayload(sessionKey))
    }

    private fun sendSessionUnsubscribe(connection: OkHttpHubConnection, sessionKey: SessionKey) {
        connection.send(
            buildJsonObject {
                put("type", "unsubscribe")
                put("machine_id", sessionKey.machineId)
                put("session_id", sessionKey.sessionId)
            },
        )
    }

    /**
     * Lock-free wire dispatch with double-checked reconciliation: checks connection + [isTracked] == [wantTracked]
     * under locks, executes [perform] off-lock, then re-checks atomically and runs [compensate] if tracking flipped
     * while the connection stayed live.
     */
    private inline fun <T> reconcileWireAction(
        isSameConn: () -> Boolean,
        isTracked: () -> Boolean,
        wantTracked: Boolean,
        perform: () -> T,
        compensate: () -> Unit,
        fallback: T,
    ): T {
        val okBefore = synchronized(hubStorageLock) {
            isSameConn() && synchronized(terminalGridsLock) { isTracked() == wantTracked }
        }
        if (!okBefore) return fallback
        val result = perform()
        val flipped = synchronized(hubStorageLock) {
            isSameConn() && synchronized(terminalGridsLock) { isTracked() != wantTracked }
        }
        if (flipped) {
            compensate()
            return fallback
        }
        return result
    }

    private fun sendSessionSubscribeIfStillTracked(
        connection: OkHttpHubConnection,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) = reconcileWireAction(
        isSameConn = { (expectedHubGen == null || lifecycleGen == expectedHubGen) && activeLiveConnection === connection },
        isTracked = { sessionKey in subscribedSessions },
        wantTracked = true,
        perform = { sendSessionSubscribe(connection, sessionKey) },
        compensate = { sendSessionUnsubscribe(connection, sessionKey) },
        fallback = Unit,
    )

    private fun sendSessionUnsubscribeIfUntracked(
        connection: OkHttpHubConnection,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) = reconcileWireAction(
        isSameConn = { (expectedHubGen == null || lifecycleGen == expectedHubGen) && activeLiveConnection === connection },
        isTracked = { sessionKey in subscribedSessions },
        wantTracked = false,
        perform = { sendSessionUnsubscribe(connection, sessionKey) },
        compensate = { sendSessionSubscribe(connection, sessionKey) },
        fallback = Unit,
    )

    private fun subscribeTerminalIfStillTracked(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        terminalTransport: TerminalTransport,
        sessionKey: SessionKey,
    ): Boolean = reconcileWireAction(
        isSameConn = {
            lifecycleGen == hubGen &&
                (connection == null || activeLiveConnection === connection) &&
                activeTerminalTransport === terminalTransport
        },
        isTracked = { sessionKey in activeTerminalSessions },
        wantTracked = true,
        perform = { terminalCoordinator.subscribeAtCurrentSize(terminalTransport, sessionKey) },
        compensate = { terminalTransport.unsubscribe(sessionKey) },
        fallback = false,
    )

    private fun unsubscribeTerminalIfUntracked(
        terminalTransport: HubTerminalTransport,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) = reconcileWireAction(
        isSameConn = { (expectedHubGen == null || lifecycleGen == expectedHubGen) && activeTerminalTransport === terminalTransport },
        isTracked = { sessionKey in activeTerminalSessions },
        wantTracked = false,
        perform = { terminalTransport.unsubscribe(sessionKey) },
        compensate = { terminalCoordinator.subscribeAtCurrentSize(terminalTransport, sessionKey) },
        fallback = Unit,
    )

    private fun updatePendingInteraction(
        interactionId: String,
        replacement: Interaction? = null,
        fallbackSessionKey: SessionKey? = null,
        expectedHubGen: Long? = null,
        expectedHubScope: HubScope? = null,
        chatTransport: ChatTransport? = null,
        childScope: CoroutineScope? = null,
        reloadResolvedSession: Boolean = false,
    ) {
        var keyToLoadNext: SessionKey? = null
        var keyToReloadResolved: SessionKey? = null
        var reviewKeyToRefresh: SessionKey? = null
        val delta = synchronized(hubStorageLock) {
            if (expectedHubGen != null && lifecycleGen != expectedHubGen) return
            if (expectedHubScope != null && activeHubScope !== expectedHubScope) return
            var removedSessionKey: SessionKey? = null
            var previousSubwindowKey: SessionKey? = null
            var nextSubwindowKey: SessionKey? = null
            var reviewerAdvanced = false
            _state.update { current ->
                val removed = current.pendingInteractions.firstOrNull { it.id == interactionId }
                removedSessionKey = removed?.sessionKey
                val reviewAffectedKey = when {
                    replacement?.isSessionReview == true -> replacement.sessionKey
                    removed?.isSessionReview == true -> removed.sessionKey
                    else -> null
                }
                if (reviewAffectedKey != null && current.sessionReviews[reviewAffectedKey]?.status?.running == true) {
                    reviewKeyToRefresh = reviewAffectedKey
                }
                previousSubwindowKey = subwindowSessionKey(current)
                val remaining = current.pendingInteractions.filterNot { it.id == interactionId }
                val pending = if (replacement == null) remaining else remaining + replacement
                val updated = current.withPendingInteractions(pending)
                nextSubwindowKey = subwindowSessionKey(updated)
                reviewerAdvanced = current.subwindowMode is SubwindowMode.NeedsYouReviewer &&
                    (updated.subwindowMode != current.subwindowMode || previousSubwindowKey != nextSubwindowKey)
                updated
            }
            val departedKeys = buildSet {
                removedSessionKey?.let(::add)
                fallbackSessionKey?.let(::add)
                previousSubwindowKey?.let(::add)
            }
            val nextKey = nextSubwindowKey
            val subscribeNext = if (reviewerAdvanced && nextKey != null && nextKey != previousSubwindowKey) nextKey else null
            keyToLoadNext = subscribeNext
            val computedDelta = buildCleanupDeltaLocked(
                candidateKeys = departedKeys,
                subscribeKey = subscribeNext,
            )
            val resolvedKey = removedSessionKey ?: fallbackSessionKey
            if (reloadResolvedSession && resolvedKey != null && resolvedKey != subscribeNext) {
                val stillRelevant = synchronized(terminalGridsLock) {
                    isSessionInUseLocked(_state.value, resolvedKey)
                }
                if (stillRelevant) {
                    keyToReloadResolved = resolvedKey
                }
            }
            computedDelta
        }
        dispatchWireDelta(delta)
        keyToLoadNext?.let { nextKey ->
            if (expectedHubGen != null && expectedHubScope != null && chatTransport != null && childScope != null) {
                loadSessionItemsFor(nextKey, expectedHubGen, chatTransport, expectedHubScope, childScope)
            } else {
                loadSessionItems(nextKey)
            }
        }
        keyToReloadResolved?.let { resolvedKey ->
            if (expectedHubGen != null && expectedHubScope != null && chatTransport != null && childScope != null) {
                loadSessionItemsFor(resolvedKey, expectedHubGen, chatTransport, expectedHubScope, childScope)
            } else {
                loadSessionItems(resolvedKey)
            }
        }
        reviewKeyToRefresh?.let(::refreshSessionReview)
    }

    private fun ensureTerminalPreview(sessionKey: SessionKey) = terminalCoordinator.ensureTerminalPreview(sessionKey)

    internal fun applyTerminalEvent(event: TerminalEvent, expectedHubGen: Long? = null) =
        terminalCoordinator.applyTerminalEvent(event, expectedHubGen)

    private fun createHubCoroutineScopeLocked(): CoroutineScope {
        hubJob?.cancel()
        val childJob = SupervisorJob(scope.coroutineContext[Job])
        val childScope = CoroutineScope(scope.coroutineContext + childJob)
        hubJob = childJob
        hubCoroutineScope = childScope
        return childScope
    }

    /**
     * Resolves authenticated WebView access for the active live Hub.
     * When paired over local loopback with a self-signed TLS port (`https://127.0.0.1:18662`) and an allowed
     * loopback HTTP endpoint (`http://127.0.0.1:18660`) is present, prefers loopback HTTP for WebView so
     * embedded web UI WebSockets (`ws://127.0.0.1:18660/api/v1/ws`) work without self-signed WSS failures.
     */
    /**
     * Mints or reuses a dedicated, revocable WebView session via `POST /api/v1/auth/pair-codes` +
     * `POST /api/v1/auth/tokens` (`kind: "web"`) so embedded WebViews never receive the long-lived
     * device token in any URL. Falls back to same-origin in-memory bootstrap on older hubs.
     */
    suspend fun prepareWebViewSession(
        hubUrl: String,
        fallbackToken: String,
        forceRefresh: Boolean = false,
    ): HubWebViewAuth.WebViewAuthSession? {
        val trimmedToken = fallbackToken.trim().takeIf(String::isNotEmpty) ?: return null
        val webAuth = synchronized(hubStorageLock) { activeWebViewAuth }
        return if (webAuth != null) {
            webAuth.prepareSession(hubUrl, trimmedToken, forceRefresh = forceRefresh)
        } else {
            HubWebViewAuth.WebViewAuthSession(token = trimmedToken, tokenId = null, isDedicatedWebToken = false)
        }
    }

    /** Mints a short-lived single-resource signed URL via `POST /api/v1/auth/url-sign` when advertised by the hub. */
    suspend fun signHubResourceUrl(target: String, fresh: Boolean = false): String? =
        synchronized(hubStorageLock) { activeUrlSigner }?.signOrNull(target, fresh = fresh)

    private fun resolveHubWebAccessLocked(): HubWebAccess? {
        val token = activeToken?.takeIf(String::isNotBlank) ?: return null
        val liveUrl = activeLiveConnection?.route?.value?.endpoint?.url ?: activeHubUrl ?: return null
        return resolveHubWebAccess(
            liveUrl = liveUrl,
            allAllowedUrls = (listOfNotNull(activeHubUrl) + activeCandidates).distinct(),
            token = token,
            fingerprint = activeFingerprint,
            systemOrigins = activeSystemOrigins,
        )
    }

    private data class LiveHubActivation(
        val generation: Long,
        val connection: OkHttpHubConnection,
        val previousResources: Pair<DemoHub?, OkHttpHubConnection?>,
    )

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
        val allowedUrls = filterAllowedHubUrls(address, candidates)
        if (allowedUrls.isEmpty()) {
            _state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_hub_endpoint")) }
            return null
        }
        val activeAddress = allowedUrls.first()
        val previousResources = teardownActiveHubLocked(cancelPairing = false)
        val hubGen = lifecycleGen
        val childScope = createHubCoroutineScopeLocked()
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
            tunnels = sshTunnel.tunnelsFor(hubId, activeAddress),
        )
        lateinit var chatTransport: HubChatTransport
        lateinit var messageTransport: HttpMessageTransport
        lateinit var terminalTransport: HubTerminalTransport
        lateinit var inboxTransport: HttpInboxAssistantTransport
        val connection = OkHttpHubConnection(
            config = config,
            initialNetwork = HubNetwork(id = "spacepro", available = true),
            onReady = { conn ->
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
        inboxTransport = HttpInboxAssistantTransport(hubId, connection) { isCurrentLiveConnection(hubGen, connection) }
        val tasksApi = HttpTasksApi(connection)
        val extensionMgmt = HttpExtensionManagement(connection, flowOf(true))
        // The public constructor brings the 10-minute file timeouts, `upload_attachment` gating and the single
        // `unknown dest` retry with it. Sending still goes through [messageTransport]; this only uploads photos.
        val composerService = HttpChatComposerService(
            hubScope,
            messageTransport,
            connection,
            token,
            onRetryDelivery = { _, _, _, _ -> },
            // The connection itself records an expired pairing and the Settings connection row reports it.
            onPairingExpired = {},
            isCurrent = { activeHubScope === hubScope },
        )

        activeLiveConnection = connection
        activeWebViewAuth = HubWebViewAuth(connection)
        activeUrlSigner = HubUrlSigner(connection)
        activeChatTransport = chatTransport
        activeMessageTransport = messageTransport
        activeComposerService = composerService
        activeImageLimits = { connection.imageLimits.value }
        activeTerminalTransport = terminalTransport
        activeInboxTransport = inboxTransport
        activeTasksApi = tasksApi
        activeReviewApi = HttpReviewApi(connection) { isCurrentLiveConnection(hubGen, connection) }
        activeExtensionManagement = extensionMgmt
        activeHubScope = hubScope
        activeHubId = hubId
        activeHubUrl = activeAddress
        activeCandidates = allowedUrls.drop(1)
        activeToken = token
        activeFingerprint = fingerprint
        activeSystemOrigins = systemOrigins

        val initialWebAccess = resolveHubWebAccessLocked()
        val savedHubWorkspace = appContext?.let { SpatialWorkspacePrefs.load(it, hubId) }

        _state.update { current ->
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live(activeAddress, hubId, ConnectionState.Connecting),
                primaryDestination = if (landOnAssistant) PrimaryDestination.Assistant else current.primaryDestination,
                selectedLanguageTag = current.selectedLanguageTag,
                spatialAppearance = current.spatialAppearance,
                sidebarCollapsed = savedHubWorkspace?.sidebarCollapsed ?: current.sidebarCollapsed,
                overviewWindowOpen = current.overviewWindowOpen,
                savedWorkspace = savedHubWorkspace,
                hubWebAccess = initialWebAccess,
                localHubProbe = current.localHubProbe.copy(probing = false),
                remoteScreenCredentials = RemoteScreenTargets.credentialsFor(activeAddress, token, fingerprint, systemOrigins),
            )
        }

        attachHubCollectorsLocked(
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
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@collect
                    val refreshedWeb = resolveHubWebAccessLocked()
                    _state.update { current ->
                        val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                        val liveUrl = connection.route.value?.endpoint?.url ?: mode.hubAddress
                        if (connState == ConnectionState.Online) {
                            reviewsToRefresh = current.sessionReviews.entries
                                .filter { (_, st) -> st.status?.running == true || st.error != null || st.pickerOpen }
                                .map { it.key }
                        }
                        current.copy(
                            workspaceMode = mode.copy(hubAddress = liveUrl, connectionState = connState),
                            hubWebAccess = refreshedWeb,
                            remoteScreenCredentials = RemoteScreenTargets.credentialsFor(liveUrl, token, fingerprint, systemOrigins),
                        )
                    }
                }
                reviewsToRefresh.forEach(::refreshSessionReview)
            }
        }
        featureStateJob?.cancel()
        featureStateJob = childScope.launch {
            connection.serverFeatures.collect { features ->
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@collect
                    _state.update { it.copy(hubFeatures = features) }
                }
            }
        }
        tunnelStatusJob?.cancel()
        tunnelStatusJob = childScope.launch {
            combine(connection.state, connection.tunnel) { connState, tunnel -> (connState == ConnectionState.Online) to (tunnel != null) }
                .collect { (online, routed) ->
                    synchronized(hubStorageLock) {
                        if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@collect
                        sshTunnel.show(hubId, online, routed)
                    }
                }
        }
        sshTunnel.show(hubId)
        routeStateJob?.cancel()
        routeStateJob = childScope.launch {
            connection.route.collect { route ->
                val url = route?.endpoint?.url ?: return@collect
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen || activeLiveConnection !== connection) return@collect
                    val refreshedWeb = resolveHubWebAccessLocked()
                    _state.update { current ->
                        val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                        current.copy(
                            workspaceMode = mode.copy(hubAddress = url),
                            hubWebAccess = refreshedWeb,
                            remoteScreenCredentials = RemoteScreenTargets.credentialsFor(url, token, fingerprint, systemOrigins),
                        )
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

    private data class SnapshotReconcileResult(
        val newlySelectedAssistant: SessionKey?,
        val departedSubscriptions: SubscriptionWireDelta?,
        val reviewerChanged: Boolean,
        val nextReviewerKey: SessionKey?,
        val sessionsToSubscribe: List<SessionKey>,
        val terminalsToResubscribe: List<SessionKey>,
    )

    private fun reconcileLiveSnapshotLocked(
        machines: List<Machine>?,
        sessions: List<Session>?,
        interactions: List<Interaction>?,
        mainAssistantId: String? = null,
    ): SnapshotReconcileResult {
        var newlySelectedAssistant: SessionKey? = null
        var departedReviewerKey: SessionKey? = null
        var nextReviewerKey: SessionKey? = null
        var reviewerChanged = false
        val effectiveMainId = mainAssistantId?.takeIf(String::isNotBlank) ?: _state.value.mainAssistantSessionId
        val initialAssistant = sessions?.firstOrNull { it.assistant && it.sessionId == effectiveMainId }
            ?: sessions?.firstOrNull { it.assistant }
        _state.update { current ->
            val selected = current.selectedAssistantSessionKey ?: initialAssistant?.key
            newlySelectedAssistant = selected.takeIf { current.selectedAssistantSessionKey == null }
            val refreshed = current.copy(
                machines = machines ?: current.machines,
                sessions = sessions ?: current.sessions,
                mainAssistantSessionId = mainAssistantId?.takeIf(String::isNotBlank) ?: current.mainAssistantSessionId,
                selectedAssistantSessionKey = selected,
            )
            val updated = if (interactions == null) refreshed else refreshed.withPendingInteractions(interactions)
            val previousKey = subwindowSessionKey(current)
            nextReviewerKey = subwindowSessionKey(updated)
            reviewerChanged = interactions != null && current.subwindowMode is SubwindowMode.NeedsYouReviewer &&
                (updated.subwindowMode != current.subwindowMode || previousKey != nextReviewerKey)
            departedReviewerKey = previousKey?.takeIf { reviewerChanged && it != nextReviewerKey }
            updated
        }
        val departed = departedReviewerKey?.let { buildCleanupDeltaLocked(listOf(it)) }
        val subPair = synchronized(terminalGridsLock) {
            newlySelectedAssistant?.let { subscribedSessions += it }
            if (reviewerChanged) {
                nextReviewerKey?.let { subscribedSessions += it }
            }
            subscribedSessions.toList() to activeTerminalSessions.toList()
        }
        return SnapshotReconcileResult(
            newlySelectedAssistant = newlySelectedAssistant,
            departedSubscriptions = departed,
            reviewerChanged = reviewerChanged,
            nextReviewerKey = nextReviewerKey,
            sessionsToSubscribe = subPair.first,
            terminalsToResubscribe = subPair.second,
        )
    }

    private suspend fun refreshLiveSnapshot(
        hubGen: Long,
        connection: OkHttpHubConnection,
        hubScope: HubScope,
        childScope: CoroutineScope,
        chatTransport: ChatTransport,
        messageTransport: HttpMessageTransport,
        terminalTransport: HubTerminalTransport,
        inboxTransport: HttpInboxAssistantTransport,
    ) {
        if (!isCurrentLiveConnection(hubGen, connection)) return
        // Parallel snapshot hydration cuts reconnect latency up to 4x vs sequential fetches.
        val (machines, sessions, interactions, assistantInfo) = coroutineScope {
            val m = async { runCatching { chatTransport.machines() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val s = async { runCatching { chatTransport.sessions() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val i = async { runCatching { chatTransport.interactions() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val a = async { runCatching { inboxTransport.assistant() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            Quadruple(m.await(), s.await(), i.await(), a.await())
        }
        val mainAssistantId: String? = (assistantInfo?.get("main") as? JsonPrimitive)?.contentOrNull
        val dictationSettings: HubDictationSettings? = assistantInfo?.let(::parseHubDictationSettings)
        val reconciled = synchronized(hubStorageLock) {
            if (lifecycleGen != hubGen || activeLiveConnection !== connection) return
            if (dictationSettings != null) {
                _state.update { it.copy(dictationSettings = dictationSettings) }
            }
            reconcileLiveSnapshotLocked(
                machines = machines,
                sessions = sessions,
                interactions = interactions,
                mainAssistantId = mainAssistantId,
            )
        }
        if (!isCurrentLiveConnection(hubGen, connection)) return
        messageTransport.onReady()
        reconciled.departedSubscriptions?.let(::dispatchWireDelta)
        reconciled.newlySelectedAssistant?.let { key ->
            loadSessionItemsFor(
                sessionKey = key,
                hubGen = hubGen,
                transport = chatTransport,
                hubScope = hubScope,
                activeScope = childScope,
            )
        }
        if (reconciled.reviewerChanged) {
            reconciled.nextReviewerKey?.let { key ->
                loadSessionItemsFor(
                    sessionKey = key,
                    hubGen = hubGen,
                    transport = chatTransport,
                    hubScope = hubScope,
                    activeScope = childScope,
                )
            }
        }
        // Re-subscribe only sessions/terminals still tracked under hubStorageLock -> terminalGridsLock.
        val alreadyLoading = buildSet {
            reconciled.newlySelectedAssistant?.let(::add)
            if (reconciled.reviewerChanged) reconciled.nextReviewerKey?.let(::add)
        }
        reconciled.sessionsToSubscribe.forEach { key ->
            if (!isCurrentLiveConnection(hubGen, connection)) return
            sendSessionSubscribeIfStillTracked(connection, key, hubGen)
            val needsReconnectRecovery = synchronized(hubStorageLock) {
                lifecycleGen == hubGen && activeHubScope === hubScope &&
                    key !in alreadyLoading &&
                    _state.value.itemsLoadBySession[key]?.anchored != true &&
                    _state.value.itemsLoadBySession[key]?.errorKind != ItemsErrorKind.Unavailable
            }
            if (needsReconnectRecovery) {
                loadSessionItemsFor(
                    sessionKey = key,
                    hubGen = hubGen,
                    transport = chatTransport,
                    hubScope = hubScope,
                    activeScope = childScope,
                )
            }
        }
        reconciled.terminalsToResubscribe.forEach { key ->
            if (!isCurrentLiveConnection(hubGen, connection)) return
            subscribeTerminalIfStillTracked(
                hubGen = hubGen,
                connection = connection,
                terminalTransport = terminalTransport,
                sessionKey = key,
            )
        }
        refreshHubParityFor(hubGen, connection, childScope)
    }

    private fun refreshHubParityFor(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
    ) = parityCoordinator.refreshHubParityFor(hubGen, connection, childScope)

    private fun attachHubCollectorsLocked(
        connection: HubConnection,
        hubGen: Long,
        activeScope: CoroutineScope,
        chatTransport: ChatTransport,
        hubScope: HubScope,
    ) {
        eventCollectorJob?.cancel()
        eventCollectorJob = activeScope.launch {
            connection.events.collect { event ->
                if (!isCurrentHubGen(hubGen)) return@collect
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

    internal fun applyServerEventForTest(event: ServerEvent, expectedHubGen: Long? = null) {
        val hubGen: Long
        val hubScope: HubScope
        val transport: ChatTransport?
        val activeScope: CoroutineScope
        val liveConn: OkHttpHubConnection?
        synchronized(hubStorageLock) {
            hubGen = expectedHubGen ?: lifecycleGen
            hubScope = activeHubScope ?: HubScope("test-hub", "gen-$hubGen")
            transport = activeChatTransport
            activeScope = hubCoroutineScope ?: scope
            liveConn = activeLiveConnection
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
        if (!isCurrentHubGen(hubGen)) return
        when (event) {
            is MachinesEvent -> synchronized(hubStorageLock) {
                if (lifecycleGen != hubGen) return
                _state.update { it.copy(machines = event.machines) }
            }
            is SessionsEvent -> synchronized(hubStorageLock) {
                if (lifecycleGen != hubGen) return
                _state.update { current ->
                    val others = current.sessions.filterNot { it.machineId == event.machineId }
                    current.copy(sessions = others + event.sessions)
                }
            }
            is SessionRowEvent -> synchronized(hubStorageLock) {
                if (lifecycleGen != hubGen) return
                _state.update { current ->
                    val nextSessions = SpatialServerEventProjection.upsertSessionRow(current.sessions, event.session)
                    if (nextSessions === current.sessions) current else current.copy(sessions = nextSessions)
                }
            }
            is ItemsEvent -> synchronized(hubStorageLock) {
                if (lifecycleGen != hubGen) return
                val key = SessionKey(event.machineId, event.sessionId)
                val authoritativeBacklog = event.backlog && !event.fallback
                if (authoritativeBacklog) {
                    itemsAutoRetryJobs.remove(key)?.cancel()
                    itemsAutoRetryAttempts.remove(key)
                }
                _state.update { current ->
                    val merged = mergeSessionItems(current.itemsBySession[key].orEmpty(), event.items)
                    val nextLoads = if (authoritativeBacklog) {
                        current.itemsLoadBySession + (
                            key to SessionItemsLoadState(
                                anchored = true,
                                partial = false,
                                errorKind = null,
                                errorMessage = null,
                                retrying = false,
                                autoRetryPending = false,
                            )
                        )
                    } else {
                        // Incremental WS push must NEVER clear an unanchored `/items` error or mark anchored.
                        current.itemsLoadBySession
                    }
                    current.copy(
                        itemsBySession = current.itemsBySession + (key to merged),
                        itemsLoadBySession = nextLoads,
                    )
                }
            }
            is MessageSendStateEvent -> synchronized(hubStorageLock) {
                if (lifecycleGen != hubGen) return
                _state.update { current ->
                    val nextOptimistic = SpatialServerEventProjection.applyMessageSendState(current.optimisticMessages, event)
                    if (nextOptimistic === current.optimisticMessages) current
                    else current.copy(optimisticMessages = nextOptimistic)
                }
            }
            is TodoSendStateEvent -> {
                var shouldRefresh = false
                synchronized(hubStorageLock) {
                    if (lifecycleGen != hubGen) return
                    val (nextMutating, refresh) = SpatialServerEventProjection.applyTodoSendState(_state.value.mutatingTodoIds, event)
                    shouldRefresh = refresh
                    if (nextMutating != _state.value.mutatingTodoIds) {
                        _state.update { it.copy(mutatingTodoIds = nextMutating) }
                    }
                }
                if (shouldRefresh && liveConnection != null) {
                    scheduleCoalescedParityRefresh(hubGen, liveConnection, activeScope)
                }
            }
            is InteractionEvent -> updatePendingInteraction(
                interactionId = event.interaction.id,
                replacement = event.interaction,
                expectedHubGen = hubGen,
                expectedHubScope = hubScope,
                chatTransport = chatTransport,
                childScope = activeScope,
            )
            is InteractionResolvedEvent -> updatePendingInteraction(
                interactionId = event.id,
                expectedHubGen = hubGen,
                expectedHubScope = hubScope,
                chatTransport = chatTransport,
                childScope = activeScope,
                reloadResolvedSession = false,
            )
            is InteractionReansweredEvent -> synchronized(hubStorageLock) {
                if (lifecycleGen != hubGen) return
                _state.update { current -> SpatialServerEventProjection.applyInteractionReanswered(current, event) }
            }
            is TerminalEvent -> applyTerminalEvent(event, expectedHubGen = hubGen)
            else -> {
                if (liveConnection == null) return
                when (SpatialServerEventProjection.classifyRefreshSignal(event)) {
                    ServerEventRefreshSignal.LiveSnapshot ->
                        scheduleCoalescedLiveSnapshotRefresh(hubGen, liveConnection, activeScope)
                    ServerEventRefreshSignal.HubParity ->
                        scheduleCoalescedParityRefresh(hubGen, liveConnection, activeScope)
                    ServerEventRefreshSignal.None -> Unit
                }
            }
        }
    }

    private fun scheduleCoalescedLiveSnapshotRefresh(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
    ) {
        synchronized(hubStorageLock) {
            if (lifecycleGen != hubGen || activeLiveConnection !== connection) return
            val chat = activeChatTransport ?: return
            val msg = activeMessageTransport as? HttpMessageTransport ?: return
            val inbox = activeInboxTransport as? HttpInboxAssistantTransport ?: return
            val terminal = activeTerminalTransport ?: return
            val scopeObj = activeHubScope ?: return
            wsSnapshotRefreshJob?.cancel()
            wsSnapshotRefreshJob = childScope.launch {
                delay(WS_REFRESH_COALESCE_MS)
                refreshLiveSnapshot(
                    hubGen = hubGen,
                    connection = connection,
                    chatTransport = chat,
                    messageTransport = msg,
                    inboxTransport = inbox,
                    terminalTransport = terminal,
                    hubScope = scopeObj,
                    childScope = childScope,
                )
            }
        }
    }

    private fun scheduleCoalescedParityRefresh(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
    ) {
        synchronized(hubStorageLock) {
            if (lifecycleGen != hubGen || activeLiveConnection !== connection) return
            wsParityRefreshJob?.cancel()
            wsParityRefreshJob = childScope.launch {
                delay(WS_REFRESH_COALESCE_MS)
                refreshHubParityFor(hubGen, connection, childScope)
            }
        }
    }

    private fun teardownActiveHubLocked(cancelPairing: Boolean = true): Pair<DemoHub?, OkHttpHubConnection?> {
        pendingExternalPairing = null
        lifecycleGen += 1
        if (cancelPairing) pairing.cancel()
        localProbeJob?.cancel()
        localProbeJob = null
        wsSnapshotRefreshJob?.cancel()
        wsSnapshotRefreshJob = null
        wsParityRefreshJob?.cancel()
        wsParityRefreshJob = null
        parityCoordinator.clearLocked()
        eventCollectorJob?.cancel()
        noticeCollectorJob?.cancel()
        connectionStateJob?.cancel()
        routeStateJob?.cancel()
        featureStateJob?.cancel()
        tunnelStatusJob?.cancel()
        hubJob?.cancel()
        tunnelStatusJob = null
        sshTunnel.show(null)
        eventCollectorJob = null
        noticeCollectorJob = null
        connectionStateJob = null
        routeStateJob = null
        featureStateJob = null
        hubJob = null
        hubCoroutineScope = null
        val previousDemo = activeDemoHub
        activeDemoHub = null
        // Clear decoded chat images so prior hub media never persists in RAM across disconnect/switch/demo exit.
        SpatialImageCache.clear()
        // The rebuilt workspace starts with an empty composer: drop the photos this one was holding or sending.
        (_state.value.pendingPhotos.values.flatten() + _state.value.sendingPhotos.values.flatten())
            .forEach(photoCoordinator::deleteLocalPhoto)
        val previousLive = activeLiveConnection
        activeLiveConnection = null
        activeWebViewAuth = null
        activeUrlSigner = null
        activeChatTransport = null
        activeMessageTransport = null
        activeComposerService = null
        activeImageLimits = { ImageLimitsTable.Standard }
        activeTerminalTransport = null
        activeInboxTransport = null
        activeTasksApi = null
        activeReviewApi = null
        approvalCoordinator.clearForTeardownLocked()
        knowledgeAndFilesCoordinator.clearLocked()
        activeExtensionManagement = null
        activeHubScope = null
        activeHubId = null
        activeHubUrl = null
        activeCandidates = emptyList()
        activeToken = null
        activeFingerprint = null
        activeSystemOrigins = emptySet()
        itemsAutoRetryJobs.values.forEach { it.cancel() }
        itemsAutoRetryJobs.clear()
        itemsAutoRetryAttempts.clear()
        _state.update {
            it.copy(
                approvalReceipt = null,
                hubFeatures = emptySet(),
                sessionReviews = emptyMap(),
                knowledge = SpatialKnowledgeState(),
                sessionFilesBySession = emptyMap(),
                resolvingInteractionIds = emptySet(),
                interactionAckResetGenerations = emptyMap(),
            )
        }
        synchronized(terminalGridsLock) {
            terminalCoordinator.clearGridsLocked()
            subscribedSessions.clear()
            activeTerminalSessions.clear()
            retryOpIds.clear()
        }
        return previousDemo to previousLive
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

    private fun restoreSavedHubIfPresent(context: Context): Boolean {
        val activation = synchronized(hubStorageLock) {
            if (activeLiveConnection != null || activeDemoHub != null || pairing.hasAttempt) return activeLiveConnection != null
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
        cancelVoiceListening()
        activation.previousResources.first?.close()
        activation.previousResources.second?.close()
        if (isCurrentLiveConnection(activation.generation, activation.connection)) {
            activation.connection.reconnect()
        }
        return true
    }

    internal fun activeTerminalSessionsSnapshot(): Set<SessionKey> =
        synchronized(terminalGridsLock) { activeTerminalSessions.toSet() }

    internal fun subscribedSessionsSnapshot(): Set<SessionKey> =
        synchronized(terminalGridsLock) { subscribedSessions.toSet() }

    internal fun currentLifecycleGenForTest(): Long =
        synchronized(hubStorageLock) { lifecycleGen }

    internal fun seedTestStateForTest(
        state: SpatialUiState,
        subscribed: Set<SessionKey> = emptySet(),
        activeTerminals: Set<SessionKey> = emptySet(),
    ) {
        synchronized(hubStorageLock) {
            _state.value = state
            synchronized(terminalGridsLock) {
                subscribedSessions.clear()
                subscribedSessions += subscribed
                activeTerminalSessions.clear()
                activeTerminalSessions += activeTerminals
            }
        }
    }

    internal fun simulateInlineDictationForTest(sessionKey: SessionKey, baseDraft: String, voice: VoiceOrbState) =
        dictationCoordinator.simulateInlineDictationForTest(sessionKey, baseDraft, voice)

    internal fun applyInteractionResolvedForTest(interactionId: String) {
        updatePendingInteraction(interactionId = interactionId)
    }

    internal fun reconcileLiveSnapshotForTest(
        machines: List<Machine>? = null,
        sessions: List<Session>? = null,
        interactions: List<Interaction>? = null,
        mainAssistantId: String? = null,
    ) {
        synchronized(hubStorageLock) {
            reconcileLiveSnapshotLocked(
                machines = machines,
                sessions = sessions,
                interactions = interactions,
                mainAssistantId = mainAssistantId,
            )
        }
    }

    companion object {
        private const val WS_REFRESH_COALESCE_MS = 250L
        internal const val DEMO_WORKSPACE_HUB_ID = "demo"
        const val DEFAULT_LOCAL_HUB_URL = SpatialHubEndpoints.DEFAULT_LOCAL_HUB_URL
        /** Pairing's stage while it goes through the SSH tunnel. */
        internal const val SSH_TUNNEL_STAGE = SpatialErrorFormatting.SSH_TUNNEL_STAGE
        /** Pairing failed in the SSH tunnel; [localizedPairingError] points at the tunnel's section. */
        internal const val SSH_TUNNEL_FAILED = SpatialErrorFormatting.SSH_TUNNEL_FAILED
        internal val ITEMS_AUTO_RETRY_DELAYS_MS = SpatialErrorFormatting.ITEMS_AUTO_RETRY_DELAYS_MS

        val shared: SpatialAppController = SpatialAppController()

        private data class Quadruple<A, B, C, D>(val a: A, val b: B, val c: C, val d: D)

        internal fun mergeSessionItems(existing: List<Item>, incoming: List<Item>): List<Item> =
            SpatialParityCodecs.mergeSessionItems(existing, incoming)

        internal fun parseHubDictationSettings(assistantJson: JsonObject): HubDictationSettings =
            SpatialParityCodecs.parseHubDictationSettings(assistantJson)

        internal fun filterAllowedHubUrls(address: String, candidates: List<String> = emptyList()): List<String> =
            SpatialHubEndpoints.filterAllowedHubUrls(address, candidates)

        internal fun pairedHubUrls(paired: PairedHub, previous: SecureHubStore.StoredHub?, loopback: Boolean): List<String> =
            SpatialHubEndpoints.pairedHubUrls(paired, previous, loopback)

        internal fun prioritizeLoopbackUrls(urls: List<String>): List<String> =
            SpatialHubEndpoints.prioritizeLoopbackUrls(urls)

        internal fun resolveHubWebAccess(
            liveUrl: String,
            allAllowedUrls: List<String>,
            token: String,
            fingerprint: String?,
            systemOrigins: Set<String>,
        ): HubWebAccess? = SpatialHubEndpoints.resolveHubWebAccess(liveUrl, allAllowedUrls, token, fingerprint, systemOrigins)

        fun buildAuthenticatedWebUrl(access: HubWebAccess, path: String): String? =
            SpatialHubEndpoints.buildAuthenticatedWebUrl(access, path)

        internal fun parseLocalHealthPayload(endpoint: String, bodyText: String): LocalHubProbeState =
            SpatialHubEndpoints.parseLocalHealthPayload(endpoint, bodyText)

        internal fun parseInboxItems(root: JsonObject): List<InboxItemSummary> =
            SpatialParityCodecs.parseInboxItems(root)

        internal fun parseDirectionSummaries(root: JsonObject): List<DirectionSummary> =
            SpatialParityCodecs.parseDirectionSummaries(root)

        internal fun summarizeTokenUsage(days: List<UsageDay>, activeWindowsCount: Int = 0): TokenUsageSummary =
            SpatialParityCodecs.summarizeTokenUsage(days, activeWindowsCount)

        internal fun normalizeQuickAgentId(rawAgent: String): String =
            SpatialParityCodecs.normalizeQuickAgentId(rawAgent)

        internal fun buildApprovalReceipt(
            interaction: Interaction,
            submitted: Resolution,
            outcome: ResolveOutcome,
        ): SpatialApprovalReceipt? = SpatialParityCodecs.buildApprovalReceipt(interaction, submitted, outcome)

        internal fun formatCoreText(text: CoreText, languageTag: String = ""): String =
            SpatialErrorFormatting.formatCoreText(text, languageTag)

        internal fun formatPairingFailure(error: Throwable, languageTag: String = ""): String =
            SpatialErrorFormatting.formatPairingFailure(error, languageTag)

        internal fun formatUserFacingError(error: Throwable, languageTag: String = ""): String =
            SpatialErrorFormatting.formatUserFacingError(error, languageTag)

        internal fun classifySpatialItemsError(error: Throwable): Pair<ItemsErrorKind, Boolean> =
            SpatialErrorFormatting.classifySpatialItemsError(error)
    }
}
