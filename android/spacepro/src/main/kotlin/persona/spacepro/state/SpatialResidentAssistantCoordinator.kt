package persona.spacepro.state

import android.content.Context
import android.os.Build
import android.util.Log
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonObject
import persona.core.contracts.Interaction
import persona.core.contracts.api.ConnectionState
import persona.core.domain.answer.AnswerAction
import persona.core.hub.HubPhoneToolsTransport
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.R
import persona.spacepro.headset.HeadsetActionResult
import persona.spacepro.headset.HeadsetLocalActionRegistry
import persona.spacepro.headset.HeadsetLocalCommand
import persona.spacepro.headset.HeadsetLocalCommandMatcher
import persona.spacepro.headset.HeadsetPhoneTool
import persona.spacepro.headset.HeadsetPhoneToolsBridge
import persona.spacepro.headset.HeadsetToolSwitches
import persona.spacepro.platform.BacklogPresentation
import persona.spacepro.platform.HeadsetPendingCard
import persona.spacepro.platform.PendingCardKind
import persona.spacepro.platform.SpatialHubListener
import persona.spacepro.platform.SpatialHubService
import persona.spacepro.platform.WearingStateReport
import persona.spacepro.ui.ConfirmationMethod
import persona.spacepro.ui.PopupCommandResult
import persona.spacepro.ui.PopupItem
import persona.spacepro.ui.PopupRejectionReason
import persona.spacepro.ui.PopupResponse
import persona.spacepro.ui.PopupRouterState
import persona.spacepro.ui.PopupSource
import persona.spacepro.ui.PopupVoiceCommand
import persona.spacepro.ui.SpatialCommandBarController
import persona.spacepro.ui.SpatialCommandBarState
import persona.spacepro.ui.SpatialPopupCardRouter
import persona.spacepro.ui.isL2Interaction
import persona.spacepro.voice.BargeInController
import persona.spacepro.voice.MicSituation
import persona.spacepro.voice.OfficeActionLevel
import persona.spacepro.voice.OfficeCommand
import persona.spacepro.voice.OfficeState
import persona.spacepro.voice.ResidentWakeDevice
import persona.spacepro.voice.VoiceCueSpec
import persona.spacepro.voice.VoiceCues
import persona.spacepro.voice.WhisperOfficeModeController
import persona.spacepro.voice.defaultMicSituation
import persona.spacepro.voice.greeting.WakeGreetingPlayResult
import persona.spacepro.voice.greeting.WakeVoiceConfig
import persona.spacepro.voice.kws.WakePhraseCheck
import persona.spacepro.voice.kws.WakePhraseProblem
import persona.spacepro.voice.voiceErrorTextRes

/** Everything the resident windows draw; kept out of [SpatialUiState] so a card never recomposes the cockpit. */
internal data class SpatialResidentState(
    val router: PopupRouterState = PopupRouterState(),
    val bar: SpatialCommandBarState = SpatialCommandBarState(),
    /** Cached cards are on screen while the connection is being checked; their buttons stay disabled. */
    val checking: Boolean = false,
    /** A spoken instruction waits for its three-second undo window. */
    val undoPending: Boolean = false,
    val anchorEnabled: Boolean = true,
    /** The connection service starts after the headset restarts or the app updates. */
    val bootStartEnabled: Boolean = false,
    val tools: HeadsetToolSwitches = HeadsetToolSwitches(),
    val wakeConfig: WakeVoiceConfig = WakeVoiceConfig(wakeWordEnabled = false),
    /** The wake-word recorder is really running, not merely switched on. */
    val wakeListening: Boolean = false,
    /** The system muted the wake recorder. It stays off until the headset is put on again or the person retries. */
    val wakeSilenced: Boolean = false,
    val wakeBlock: WakeBlock? = null,
    /** Why the phrase being typed in settings cannot be used, in the person's language. */
    val wakePhraseError: String? = null,
    /** The wake word was heard and the greeting is still playing; recording has not begun. */
    val wakeGreeting: Boolean = false,
)

/** Opens and closes the resident window containers. */
internal interface SpatialResidentWindows {
    fun openAnchor(context: Context): Boolean
    fun closeAnchor(context: Context)
    fun openCard(context: Context, item: PopupItem): Boolean
    fun closeCard(context: Context)
    fun openCommandBar(context: Context): Boolean
    fun closeCommandBar(context: Context)
}

/** What the resident assistant needs from the rest of the app. */
internal interface SpatialResidentHost {
    fun hubGen(): Long

    /** [handsFreeAutoStop]: nobody holds a button, so the recording ends and sends itself when the speech ends. */
    fun startVoice(context: Context, handsFreeAutoStop: Boolean = false): Boolean
    fun stopVoiceAndSend()
    fun cancelVoice()
    fun dispatchPrompt(text: String, hubGen: Long?): Boolean
    fun resolve(interaction: Interaction, action: AnswerAction, hubGen: Long, spoken: Boolean)

    /** Reads the pending cards over the existing connection and publishes them; null when it did not answer. */
    suspend fun fetchPending(hubGen: Long): List<Interaction>?
    fun reconnectHub()
    fun openOverview(context: Context)
    fun openPendingWork(context: Context, item: PopupItem?)
}

/** Persistence of the headset-local choices: the side anchor, connecting at startup and the tools the hub may call. */
internal interface SpatialResidentPrefs {
    fun anchorEnabled(): Boolean
    fun setAnchorEnabled(enabled: Boolean)
    fun bootStartEnabled(): Boolean
    fun setBootStartEnabled(enabled: Boolean)
    fun toolSwitches(): HeadsetToolSwitches
    fun setToolSwitches(switches: HeadsetToolSwitches)
}

/** Device services that exist only once the app process is up; absent in JVM tests unless a test supplies them. */
internal class SpatialResidentDevice(
    val context: Context,
    val registry: HeadsetLocalActionRegistry,
    val supportedTools: Set<HeadsetPhoneTool>,
    val prefs: SpatialResidentPrefs,
    val playCue: (VoiceCueSpec) -> Unit = {},
    val wake: ResidentWakeDevice? = null,
    val text: (id: Int, args: Array<out Any>) -> String,
)

/**
 * Joins the resident headset assistant: side anchor, pop-up cards, command bar, wear lifecycle, hub alert arbitration,
 * push-to-talk, hands-free wake and the headset's own tools.
 *
 * One spoken sentence has exactly one destination, decided in [onVoiceUtterance]: the card in front of the user, then
 * an exact local command, then the hub. Approving an L2 card is never one of them; the hub enforces the same rule.
 * A sentence spoken after the wake word takes the same path as a held one, including the undo window.
 *
 * Locking: [router] calls back while holding its own monitor, so nothing here may take another lock or call the hub from
 * inside a router callback; such work is launched on [scope] instead. [scope] must run one task at a time in order,
 * because frames about the same card or wear state are only correct in the order they happened.
 */
internal class SpatialResidentAssistantCoordinator(
    private val scope: CoroutineScope,
    private val uiState: StateFlow<SpatialUiState>,
    private val host: SpatialResidentHost,
    private val windows: SpatialResidentWindows,
    private val clock: () -> Long = System::currentTimeMillis,
    /** Tests read the frames here; the app always uses the current hub connection. */
    private val frameSink: ((JsonObject) -> Boolean)? = null,
) : SpatialResidentHubLink, SpatialHubListener {
    private val _state = MutableStateFlow(SpatialResidentState())
    val state: StateFlow<SpatialResidentState> = _state.asStateFlow()

    val router: SpatialPopupCardRouter = SpatialPopupCardRouter(
        openWindow = { item -> device?.let { windows.openCard(it.context, item) } ?: false },
        onFirstFrameShownReceipt = { item -> later { sendReceipt(item, SpatialResidentFrames.Engagement.Shown) } },
        onDegrade = { item, reason -> logW("card_degraded kind=${item.kind} reason=$reason") },
        onCardHidden = { _, _ -> later { closeCardWindowIfIdle() } },
        onResponded = { item, response, method -> later { onCardResponse(item, response, method) } },
        onStateChanged = { next ->
            _state.update { it.copy(router = next) }
            ensureTicker()
        },
    )

    private val barLock = Any()
    private val bar = SpatialCommandBarController()
    private val office = WhisperOfficeModeController(clock = clock, onSend = ::runOfficeCommand)

    private val wake = SpatialResidentWakeController(scope, publish = { change -> _state.update(change) }, onWake = ::onWakeWord)

    /** Interrupts whatever Persona is playing: a cue or the wake greeting. */
    val bargeIn = BargeInController(
        clock = clock,
        onInterrupt = {
            cueStopper()
            wake.stopGreeting()
        },
    )

    @Volatile
    var cueStopper: () -> Unit = {}

    @Volatile
    private var device: SpatialResidentDevice? = null

    @Volatile
    private var hub: HubAttachment? = null

    @Volatile
    private var lastWearReport: WearingStateReport? = null
    private var lastWearSeq = 0L

    /** Whether the open anchor window is really visible; null while it is not open. */
    @Volatile
    private var anchorVisible: Boolean? = null

    @Volatile
    private var foreground = false

    @Volatile
    private var heldHubGen: Long? = null
    private var recognitionTimeout: Job? = null
    private var ticker: Job? = null

    /** Makes "is this turn still wanted" and "start recording" one step; a hold may take over from another thread. */
    private val wakeTurnLock = Any()

    @Volatile
    private var wakeTurn: WakeTurn? = null

    /** One wake word heard, from the greeting to the end of the sentence after it. */
    private class WakeTurn {
        @Volatile
        var capturing = false
        var timeout: Job? = null
    }

    private class HubAttachment(
        val connection: OkHttpHubConnection,
        val deviceId: String?,
        val hubGen: Long,
        val bridge: HeadsetPhoneToolsBridge?,
        val transport: HubPhoneToolsTransport,
    ) {
        @Volatile
        var announcedTools = false
    }

    // ---- Lifecycle ----

    /** Called once from the application after bootstrap. Nothing here records audio or starts a microphone service. */
    fun attachDevice(next: SpatialResidentDevice) {
        device = next
        _state.update {
            it.copy(
                anchorEnabled = next.prefs.anchorEnabled(),
                bootStartEnabled = next.prefs.bootStartEnabled(),
                tools = next.prefs.toolSwitches().limitedTo(next.supportedTools),
            )
        }
        SpatialHubService.listener = this
        next.wake?.let(wake::attach)
        applyPresence()
        later {
            uiState.map { it.isHubOnline() }.distinctUntilChanged().collect { online ->
                if (online) {
                    showResidentSurfaces()
                    wake.prefetchGreeting()
                }
            }
        }
        later {
            // A card answered elsewhere may never produce a resolved event on this socket. The delay lets an interaction
            // that is on its way into the state arrive before its card is judged gone.
            uiState.map { state -> state.pendingInteractions.mapTo(HashSet()) { it.id } }.distinctUntilChanged()
                .collectLatest {
                    delay(RECONCILE_DELAY_MS)
                    val _ = router.reconcile(uiState.value.pendingInteractions.mapTo(HashSet()) { it.id }, clock())
                }
        }
        later {
            uiState.map { it.voiceState to it.activeDictationSessionKey }.distinctUntilChanged().collect { (voice, _) ->
                onVoiceState(voice)
                refreshWake()
            }
        }
    }

    fun onForegroundChanged(isForeground: Boolean) {
        if (foreground != isForeground) {
            foreground = isForeground
            applyPresence()
        }
        if (isForeground) showResidentSurfaces()
        // The microphone permission may have changed while another window was in front.
        wake.recheck()
    }

    private fun showResidentSurfaces() {
        val current = device ?: return
        if (!foreground || !uiState.value.isHubOnline()) return
        try {
            SpatialHubService.start(current.context)
        } catch (failure: RuntimeException) {
            // Android refuses a foreground service start when the app has just left the foreground; the next one retries.
            logW("resident_service_refused error=${failure.javaClass.simpleName}")
        }
        if (_state.value.anchorEnabled) {
            val _ = windows.openAnchor(current.context)
        }
    }

    fun setAnchorEnabled(enabled: Boolean) {
        val current = device ?: return
        current.prefs.setAnchorEnabled(enabled)
        _state.update { it.copy(anchorEnabled = enabled) }
        if (enabled) {
            val _ = windows.openAnchor(current.context)
        } else {
            windows.closeAnchor(current.context)
        }
        refreshWake()
    }

    fun setBootStartEnabled(enabled: Boolean) {
        val prefs = device?.prefs ?: return
        prefs.setBootStartEnabled(enabled)
        _state.update { it.copy(bootStartEnabled = prefs.bootStartEnabled()) }
    }

    /**
     * The anchor window's real visibility, or null once it is closed. An open anchor that stops being visible means another
     * app went immersive, and cards then belong on the phone. A closed one says nothing: the other windows still count.
     */
    fun onAnchorVisible(visible: Boolean?) {
        if (anchorVisible == visible) return
        anchorVisible = visible
        applyPresence()
    }

    /** Whether a card could really appear now. Persona cannot open a window over another app from the background. */
    private fun canShowCards(): Boolean = anchorVisible ?: foreground

    private fun applyPresence() {
        val _ = router.setAnchorVisible(canShowCards() && lastWearReport?.state != OFF_HEAD, clock())
        refreshWake()
        later(::sendWearing)
    }

    // ---- Hub link ----

    override fun onConnectionCreated(
        connection: OkHttpHubConnection,
        deviceId: String?,
        hubGen: Long,
        hubScope: CoroutineScope,
    ) {
        val transport = HubPhoneToolsTransport(connection)
        val bridge = device?.registry?.let { HeadsetPhoneToolsBridge(it, transport, _state.value.tools) }
        if (bridge != null) connection.phoneMessageHandler = transport::accept
        hub = HubAttachment(connection, deviceId?.takeIf(String::isNotBlank), hubGen, bridge, transport)
        if (bridge != null) {
            val _ = hubScope.launch { bridge.serveCalls() }
        }
    }

    override fun onSocketReady(connection: OkHttpHubConnection, hubGen: Long) {
        val attachment = hub?.takeIf { it.connection === connection && it.hubGen == hubGen } ?: return
        attachment.transport.discardPending()
        attachment.announcedTools = false
        later {
            sendWearing()
            announceTools(attachment)
        }
    }

    override fun onSnapshotReady(hubGen: Long) {
        if (hub?.hubGen != hubGen) return
        SpatialHubService.cardsAligned(pendingCards(uiState.value.pendingInteractions))
    }

    private fun send(frame: JsonObject): Boolean =
        frameSink?.invoke(frame) ?: hub?.connection?.send(frame) ?: false

    /**
     * Registers the headset's tools only while the user has them switched on. Registering an empty list would still list
     * the headset as a phone, so it is sent once, to withdraw tools this socket announced before.
     */
    private fun announceTools(attachment: HubAttachment) {
        val bridge = attachment.bridge ?: return
        val deviceId = attachment.deviceId ?: return
        val hasTools = bridge.enabledSpecs().isNotEmpty()
        if (!hasTools && !attachment.announcedTools) return
        if (bridge.register(deviceId, Build.MODEL ?: "PICO")) attachment.announcedTools = hasTools
    }

    fun setToolsMaster(enabled: Boolean) = changeTools { it.withMaster(enabled) }

    fun setTool(tool: HeadsetPhoneTool, enabled: Boolean) = changeTools { it.withTool(tool, enabled) }

    fun supportedTools(): Set<HeadsetPhoneTool> = device?.supportedTools.orEmpty()

    private fun changeTools(change: (HeadsetToolSwitches) -> HeadsetToolSwitches) {
        val current = device ?: return
        val next = change(_state.value.tools).limitedTo(current.supportedTools)
        current.prefs.setToolSwitches(next)
        _state.update { it.copy(tools = next) }
        val attachment = hub ?: return
        val bridge = attachment.bridge ?: return
        val _ = bridge.setMasterEnabled(next.masterEnabled)
        for (tool in HeadsetPhoneTool.entries) {
            val _ = bridge.setToolEnabled(tool, tool in next.enabledTools)
        }
        later { announceTools(attachment) }
    }

    // ---- Wear lifecycle (SpatialHubService) ----

    override fun onWearingState(report: WearingStateReport) {
        lastWearReport = report
        applyPresence()
    }

    override fun onWearingHeartbeat(report: WearingStateReport) {
        lastWearReport = report
        refreshWake()
        later(::sendWearing)
    }

    /**
     * Publishes the newest report. Its own counter restarts with the service, while the hub drops anything older than what
     * it already saw from this device, so the sequence sent is wall-clock based and only ever grows.
     */
    private fun sendWearing() {
        val report = lastWearReport ?: return
        lastWearSeq = maxOf(lastWearSeq + 1L, clock())
        val _ = send(SpatialResidentFrames.wearingState(report, lastWearSeq, report.canPresent && canShowCards()))
    }

    override fun onLocalCacheChecking(cards: List<HeadsetPendingCard>, disabled: Boolean) {
        _state.update { it.copy(checking = disabled) }
    }

    override fun onLocalCacheInteractive() {
        _state.update { it.copy(checking = false) }
    }

    override fun onProbeRequested(timeoutMs: Long) {
        val hubGen = host.hubGen()
        later {
            // The service times the probe itself; a late answer still aligns the cards instead of being thrown away.
            val pending = host.fetchPending(hubGen)
            if (pending == null) SpatialHubService.probeFailed() else SpatialHubService.cardsAligned(pendingCards(pending))
        }
    }

    override fun onRebuildRequested(reason: String) {
        // onSnapshotReady aligns the cards once the new socket has them.
        later { host.reconnectHub() }
    }

    override fun onPendingCards(presentation: BacklogPresentation) {
        when (presentation) {
            is BacklogPresentation.Individual -> {
                val byId = uiState.value.pendingInteractions.associateBy { it.id }
                presentation.cards.mapNotNull { byId[it.id] }.forEach { interaction ->
                    val _ = router.onInteractionEvent(interaction, clock())
                }
            }
            is BacklogPresentation.Summary -> {
                val _ = router.showBacklogSummary(presentation.summary.totalCount, clock())
            }
        }
    }

    override fun onReleaseLocalReminders() = applyPresence()

    private fun pendingCards(interactions: List<Interaction>): List<HeadsetPendingCard> = interactions
        .filterNot { it.isDisplayMirror || it.isSupervisorHeld }
        .map { HeadsetPendingCard(id = it.id, kind = PendingCardKind.Decision) }

    // ---- Cards ----

    fun reportCardDrawn(itemId: String) {
        val _ = router.reportFirstFrameShown(itemId, clock())
    }

    /** A pinch on the card's own button. */
    fun respondToCard(itemId: String, response: PopupResponse) {
        if (_state.value.checking) return
        val _ = router.respond(response, ConfirmationMethod.Pinch, clock(), itemId)
    }

    fun openCard(context: Context, item: PopupItem) {
        later { sendReceipt(item, SpatialResidentFrames.Engagement.Engaged) }
        val _ = router.resolveItem(item.id, clock())
        host.openPendingWork(context, item.takeIf { it.kind != SpatialPopupCardRouter.BACKLOG_SUMMARY_KIND })
    }

    private fun closeCardWindowIfIdle() {
        // A replacement card reuses the window; closing it first would race the reopen.
        if (router.state.activeCard == null) device?.let { windows.closeCard(it.context) }
    }

    private fun sendReceipt(item: PopupItem, engagement: SpatialResidentFrames.Engagement) {
        if (item.acceptsReceipt) {
            val _ = send(SpatialResidentFrames.interactionSeen(item, engagement))
        }
    }

    private fun onCardResponse(item: PopupItem, response: PopupResponse, method: ConfirmationMethod) {
        val spoken = method == ConfirmationMethod.Voice
        val interaction = item.takeIf { it.source == PopupSource.Interaction }
            ?.let { shown -> uiState.value.pendingInteractions.firstOrNull { it.id == shown.id } }
        val action = when (response) {
            PopupResponse.Approve -> AnswerAction.Allow.takeIf { item.approvable && !spoken }
            PopupResponse.Deny -> denyAction(interaction)
            PopupResponse.Dismiss, PopupResponse.Snooze -> null
        }
        if (interaction != null && action != null) {
            host.resolve(interaction, action, host.hubGen(), spoken)
            if (action == AnswerAction.Allow) showNotice(R.string.spacepro_resident_approval_sent)
            later { showAgainIfStillPending(interaction) }
        } else if (response == PopupResponse.Approve) {
            showNotice(R.string.spacepro_resident_card_over)
        } else {
            // The user has seen it and chose not to answer now, so the phone does not need to ring for it.
            sendReceipt(item, SpatialResidentFrames.Engagement.Deferred)
        }
    }

    /** The card closes on the pinch, before the hub answered. If the answer did not arrive the card must come back. */
    private suspend fun showAgainIfStillPending(interaction: Interaction) {
        delay(ANSWER_CONFIRM_MS)
        val current = uiState.value
        if (interaction.id in current.resolvingInteractionIds) return
        val pending = current.pendingInteractions.firstOrNull { it.id == interaction.id } ?: return
        val _ = router.onInteractionEvent(pending, clock())
    }

    private fun denyAction(interaction: Interaction?): AnswerAction? = when (interaction?.kind) {
        "permission" -> AnswerAction.Deny
        "plan" -> AnswerAction.Reject
        else -> null
    }

    // ---- Push to talk and the command bar ----

    fun micSituation(context: Context): MicSituation = defaultMicSituation(context, wake.audioSessionId).copy(
        offHead = lastWearReport?.state == OFF_HEAD,
        meetingActive = office.isGestureOnly(),
    )

    fun onHoldStart(context: Context) {
        val _ = endWakeTurn()
        val _ = bargeIn.onGestureInterrupt()
        router.noteUserAction(clock())
        if (!office.beginHold()) {
            if (office.isGestureOnly()) showNotice(R.string.spacepro_voice_error_meeting)
            return
        }
        // Before the recording starts, so the wake recorder has already let go of the microphone.
        refreshWake()
        heldHubGen = host.hubGen()
        updateBar { begin(clock()) }
        if (!host.startVoice(context)) {
            val _ = office.cancelHold()
            showNotice(R.string.spacepro_resident_mic_busy)
            refreshWake()
        }
    }

    fun onHoldEnd(context: Context, heldMs: Long) {
        if (heldMs < TAP_MAX_MS) {
            onHoldCancel()
            host.openOverview(context)
            return
        }
        if (!office.releaseHold()) return
        host.stopVoiceAndSend()
        recognitionTimeout?.cancel()
        recognitionTimeout = scope.launch {
            delay(RECOGNITION_TIMEOUT_MS)
            if (office.cancelHold()) {
                host.cancelVoice()
                showNotice(R.string.spacepro_resident_not_heard)
                refreshWake()
            }
        }
    }

    fun onHoldCancel() {
        if (!office.cancelHold()) return
        host.cancelVoice()
        updateBar { dismiss() }
        refreshWake()
    }

    fun undoPendingCommand() {
        if (office.undoPending() == null) return
        play(VoiceCues.CANCEL)
        showNotice(R.string.spacepro_resident_undone)
    }

    fun expandCommandBar(context: Context) {
        // Nobody holds a button after a wake word, so without the bar nothing would show that recording goes on.
        val _ = endWakeTurn()
        dismissCommandBar()
        host.openPendingWork(context, null)
    }

    fun dismissCommandBar() {
        // The bar may hide on its own timer, but never while its undo button is the only way to stop a send.
        if (office.currentState() is OfficeState.PendingUndo) return
        updateBar { dismiss() }
    }

    private fun onVoiceState(voice: VoiceOrbState) {
        val turn = wakeTurn
        // During the greeting nothing is being recorded yet; a state seen now belongs to an earlier recording.
        if (turn != null && !turn.capturing) return
        when (office.currentState()) {
            is OfficeState.Holding, OfficeState.Recognizing -> Unit
            else -> return
        }
        if (voice.status == VoiceCaptureStatus.Error || voice.status == VoiceCaptureStatus.PermissionRequired) {
            recognitionTimeout?.cancel()
            wakeTurn = null
            turn?.timeout?.cancel()
            val _ = office.cancelHold()
            // Otherwise granting the permission would open the microphone long after the hold ended.
            if (voice.status == VoiceCaptureStatus.PermissionRequired) host.cancelVoice()
            play(VoiceCues.MICROPHONE_OCCUPIED)
            showNotice(voiceErrorTextRes(voice.errorMessage))
            return
        }
        updateBar { updateTranscript(voice.activeTranscript) }
        if (turn != null) followWakeCapture(turn)
    }

    // ---- Hands-free wake ----

    /** Unattended listening needs a headset known to be worn, and a visible anchor that shows Persona is there. */
    private fun wakePresent(): Boolean =
        lastWearReport?.state == ON_HEAD && anchorVisible == true && _state.value.anchorEnabled && !office.isGestureOnly()

    private fun isCapturing(): Boolean {
        val ui = uiState.value
        return office.isCapturing() || ui.voiceState.isListening || ui.activeDictationSessionKey != null ||
            ui.voiceState.status == VoiceCaptureStatus.Processing
    }

    private fun WhisperOfficeModeController.isCapturing(): Boolean =
        currentState().let { it is OfficeState.Holding || it == OfficeState.Recognizing }

    /** Reports who uses the microphone now. Safe to call at any time and from any thread. */
    private fun refreshWake() {
        val present = wakePresent()
        if ((!present || !wake.config.wakeWordEnabled) && endWakeTurn()) updateBar { dismiss() }
        wake.update(present, isCapturing())
    }

    /** The wake recorder has already stopped. Greets, then records one sentence. */
    private fun onWakeWord() {
        val turn = synchronized(wakeTurnLock) {
            if (!wakePresent() || isCapturing() || !office.beginHold()) null else WakeTurn().also { wakeTurn = it }
        }
        wake.hitHandled(wakePresent(), isCapturing())
        if (turn == null) return
        router.noteUserAction(clock())
        heldHubGen = host.hubGen()
        _state.update { it.copy(wakeGreeting = true) }
        updateBar { begin(clock()) }
        wake.greet { result ->
            later {
                // The cue is still sounding when it is reported; recording it would count as the start of speech.
                if (result == WakeGreetingPlayResult.FALLBACK_CUE) delay(CUE_SETTLE_MS)
                startWakeCapture(turn)
            }
        }
    }

    private fun startWakeCapture(turn: WakeTurn) {
        val context = device?.context ?: return
        val started = synchronized(wakeTurnLock) {
            if (wakeTurn !== turn || turn.capturing) return
            turn.capturing = true
            host.startVoice(context, handsFreeAutoStop = true)
        }
        _state.update { it.copy(wakeGreeting = false) }
        if (!started) {
            finishWakeTurn(turn, R.string.spacepro_resident_mic_busy, cancelVoice = false)
            return
        }
        turn.timeout = scope.launch {
            delay(WAKE_CAPTURE_TIMEOUT_MS)
            finishWakeTurn(turn, R.string.spacepro_resident_wake_not_heard)
        }
        // A recording that was refused at once has already reported it.
        onVoiceState(uiState.value.voiceState)
        refreshWake()
    }

    /** Nobody releases a button here, so the end of the sentence is read from the voice engine. */
    private fun followWakeCapture(turn: WakeTurn) {
        val ui = uiState.value
        val voice = ui.voiceState
        when {
            // Dictation in a conversation took the microphone; that recording is not this turn's to stop.
            ui.activeDictationSessionKey != null -> if (endWakeTurn(turn, cancelVoice = false)) updateBar { dismiss() }
            voice.isListening -> Unit
            voice.status == VoiceCaptureStatus.Processing -> {
                val _ = office.releaseHold()
            }
            else -> {
                val _ = office.releaseHold()
                // The recognizer can finish on its own before the silence is noticed; its text then still waits here.
                if (voice.activeTranscript.isNotBlank()) host.stopVoiceAndSend()
                later {
                    // The engine reports idle just before it hands over the sentence.
                    delay(WAKE_SETTLE_MS)
                    finishWakeTurn(turn, R.string.spacepro_resident_wake_not_heard)
                }
            }
        }
    }

    private fun finishWakeTurn(turn: WakeTurn, notice: Int, cancelVoice: Boolean = true) {
        if (!endWakeTurn(turn, cancelVoice)) return
        showNotice(notice)
        refreshWake()
    }

    /** Ends the wake turn without a word. False when there was none, or [only] is no longer the current one. */
    private fun endWakeTurn(only: WakeTurn? = null, cancelVoice: Boolean = true): Boolean {
        val turn = synchronized(wakeTurnLock) {
            val current = wakeTurn ?: return false
            if (only != null && current !== only) return false
            wakeTurn = null
            val _ = office.cancelHold()
            if (current.capturing && cancelVoice) host.cancelVoice()
            current
        }
        turn.timeout?.cancel()
        _state.update { it.copy(wakeGreeting = false) }
        if (!turn.capturing) wake.stopGreeting()
        return true
    }

    fun setWakeWordEnabled(enabled: Boolean) {
        wake.setEnabled(enabled)
        refreshWake()
    }

    fun setWakeGreetingEnabled(enabled: Boolean) = wake.setGreetingEnabled(enabled)

    /** Tells the settings page what is wrong with [phrase] while it is typed; null clears the message. */
    fun checkWakePhrase(phrase: String?) = showWakePhraseCheck(phrase?.let(wake::check))

    /** Returns false, and keeps the old phrase, when [phrase] cannot be used. */
    fun saveWakePhrase(phrase: String): Boolean {
        val checked = wake.savePhrase(phrase)
        showWakePhraseCheck(checked)
        return checked is WakePhraseCheck.Accepted
    }

    fun saveWakeGreeting(text: String): Boolean = wake.saveGreeting(text)

    fun previewWakeGreeting(text: String) = wake.previewGreeting(text)

    fun retryWakeListening() = wake.retry()

    private fun showWakePhraseCheck(checked: WakePhraseCheck?) {
        val error = (checked as? WakePhraseCheck.Rejected)?.let { rejected ->
            when (rejected.problem) {
                WakePhraseProblem.Empty -> string(R.string.spacepro_resident_wake_phrase_empty)
                WakePhraseProblem.TooShort -> string(R.string.spacepro_resident_wake_phrase_short)
                WakePhraseProblem.UnknownCharacter ->
                    string(R.string.spacepro_resident_wake_phrase_unknown_character, rejected.detail)
                WakePhraseProblem.UnknownReading ->
                    string(R.string.spacepro_resident_wake_phrase_unknown_reading, rejected.detail)
                WakePhraseProblem.Invalid -> string(R.string.spacepro_resident_wake_phrase_invalid)
            }
        }
        _state.update { it.copy(wakePhraseError = error) }
    }

    /**
     * Routes one finished sentence. Returns whether it was handled; exactly one of the card, the headset and the hub
     * receives it.
     */
    fun onVoiceUtterance(text: String, hubGen: Long?): Boolean {
        val sentence = text.trim()
        if (sentence.isEmpty()) return false
        recognitionTimeout?.cancel()
        synchronized(wakeTurnLock) {
            wakeTurn?.takeIf { it.capturing }?.let { turn ->
                wakeTurn = null
                turn.timeout?.cancel()
                val _ = office.releaseHold()
            }
        }
        return try {
            routeUtterance(sentence, hubGen)
        } finally {
            refreshWake()
        }
    }

    private fun routeUtterance(sentence: String, hubGen: Long?): Boolean {
        val held = office.currentState() == OfficeState.Recognizing
        if (answerCardByVoice(sentence)) {
            if (held) {
                val _ = office.cancelHold()
            }
            return true
        }
        val command = HeadsetLocalCommandMatcher.match(sentence)?.takeIf { device != null }
        if (held) {
            heldHubGen = hubGen ?: heldHubGen
            val level = if (command != null) OfficeActionLevel.LOCAL_REVERSIBLE else OfficeActionLevel.L1_REVERSIBLE
            val next = office.onFinalCommand(OfficeCommand(sentence, level))
            if (next is OfficeState.PendingUndo) {
                play(VoiceCues.UNDO_AVAILABLE)
                val sending = string(R.string.spacepro_resident_sending, sentence)
                updateBar { showResult(sending, clock(), undoable = true, undoText = sentence) }
                ensureTicker()
            }
            return true
        }
        if (command != null) {
            runLocal(command, sentence)
            return true
        }
        return host.dispatchPrompt(sentence, hubGen)
    }

    /**
     * Answers the card in front of the user when [sentence] is exactly one of its phrases. A bare "approve" while an L2
     * card is pending is consumed here with a hint: passing it on would let the assistant take it as consent.
     */
    private fun answerCardByVoice(sentence: String): Boolean {
        val phrase = SpatialPopupCardRouter.parsePopupVoiceCommand(sentence)
        if (phrase == PopupVoiceCommand.Unrecognized) return false
        val active = router.state.activeCard?.item
        if (phrase == PopupVoiceCommand.Approve) {
            val needsPinch = active?.l2 == true || router.state.pendingItems.any { it.l2 } ||
                uiState.value.pendingInteractions.any(::isL2Interaction)
            if (needsPinch) {
                showNotice(R.string.spacepro_resident_pinch_to_approve)
                return true
            }
            return false
        }
        if (active == null || _state.value.checking) return false
        return when (val result = router.handleVoiceCommand(sentence, clock())) {
            is PopupCommandResult.Executed -> {
                play(VoiceCues.LOCAL_CONFIRM)
                showNotice(
                    if (result.response == PopupResponse.Deny && denyActionFor(result.item)) {
                        R.string.spacepro_resident_denied
                    } else {
                        R.string.spacepro_resident_put_aside
                    },
                )
                true
            }
            is PopupCommandResult.Rejected -> {
                showNotice(
                    if (result.reason == PopupRejectionReason.L2RequiresPinch) {
                        R.string.spacepro_resident_pinch_to_approve
                    } else {
                        R.string.spacepro_resident_card_over
                    },
                )
                true
            }
            PopupCommandResult.Unrecognized -> false
        }
    }

    private fun denyActionFor(item: PopupItem): Boolean = item.kind == "permission" || item.kind == "plan"

    /** [office] decides when a held sentence runs: local commands at once, everything else after the undo window. */
    private fun runOfficeCommand(command: OfficeCommand) {
        when (command.level) {
            OfficeActionLevel.LOCAL_REVERSIBLE ->
                HeadsetLocalCommandMatcher.match(command.text)?.let { runLocal(it, command.text) }
            OfficeActionLevel.L1_REVERSIBLE -> {
                val sent = host.dispatchPrompt(command.text, heldHubGen)
                if (sent) play(VoiceCues.HUB_CONFIRM)
                showNotice(if (sent) R.string.spacepro_resident_sent else R.string.spacepro_resident_not_sent)
            }
            OfficeActionLevel.L2_GESTURE_ONLY -> Unit
        }
    }

    private fun runLocal(command: HeadsetLocalCommand, sentence: String) {
        val registry = device?.registry ?: return
        later {
            val result = registry.executeLocal(command)
            if (!result.isError) play(VoiceCues.LOCAL_CONFIRM)
            showText(localResultText(sentence, result))
        }
    }

    private fun localResultText(sentence: String, result: HeadsetActionResult): String {
        val readback = result.readback
        return when {
            result.isError -> string(R.string.spacepro_resident_local_failed, sentence)
            !result.verified -> string(R.string.spacepro_resident_local_unverified, sentence)
            readback != null -> string(R.string.spacepro_resident_local_value, sentence, readback)
            else -> string(R.string.spacepro_resident_local_done, sentence)
        }
    }

    private fun showNotice(id: Int) = showText(string(id))

    private fun showText(text: String) {
        updateBar { showResult(text, clock()) }
        ensureTicker()
    }

    private fun string(id: Int, vararg args: Any): String = device?.text?.invoke(id, args).orEmpty()

    private fun play(cue: VoiceCueSpec) {
        device?.playCue?.invoke(cue)
    }

    private fun updateBar(change: SpatialCommandBarController.() -> Unit) {
        val opened: Boolean
        val closed: Boolean
        synchronized(barLock) {
            val wasVisible = _state.value.bar.visible
            bar.change()
            val next = bar.state
            _state.update { it.copy(bar = next, undoPending = office.currentState() is OfficeState.PendingUndo) }
            opened = next.visible && !wasVisible
            closed = !next.visible && wasVisible
        }
        val current = device ?: return
        if (opened) {
            val _ = windows.openCommandBar(current.context)
        } else if (closed) {
            windows.closeCommandBar(current.context)
        }
    }

    // ---- Timers ----

    /** Runs only while something can time out, so an idle headset has no periodic work from here. */
    private fun ensureTicker() {
        if (device == null) return
        synchronized(this) {
            if (ticker != null) return
            ticker = scope.launch {
                while (true) {
                    // Giving up the slot and deciding to stop are one step, or work arriving in between would never tick.
                    val wait = synchronized(this@SpatialResidentAssistantCoordinator) {
                        nextTickDelayMs().also { if (it == null) ticker = null }
                    } ?: break
                    delay(wait)
                    tick()
                }
            }
        }
    }

    internal fun nextTickDelayMs(): Long? {
        val cards = router.state
        return when {
            cards.activeCard != null || _state.value.bar.visible || office.currentState() is OfficeState.PendingUndo ->
                ACTIVE_TICK_MS
            cards.queue.isNotEmpty() || cards.deferred.isNotEmpty() -> DEFERRED_TICK_MS
            else -> null
        }
    }

    internal fun tick() {
        val now = clock()
        val _ = office.dispatchDue(now)
        val suppression = SpatialNotificationsCoordinator.popupSuppression(
            settings = uiState.value.serverSettings,
            now = java.time.Instant.ofEpochMilli(now),
        )
        val _ = router.tick(now, suppression)
        if (_state.value.bar.visible) updateBar { val _ = tick(now) }
    }

    private fun later(block: suspend () -> Unit) {
        val _ = scope.launch { block() }
    }

    private fun logW(message: String) {
        val _ = runCatching { Log.w(TAG, message) }
    }

    private fun SpatialUiState.isHubOnline(): Boolean =
        (workspaceMode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Online

    private companion object {
        const val TAG = "PersonaResident"
        const val OFF_HEAD = "off_head"
        const val ON_HEAD = "on_head"
        const val TAP_MAX_MS = 300L

        /** The engine waits 1.8 s for the last words after release; past this the sentence is not coming. */
        const val RECOGNITION_TIMEOUT_MS = 3_000L

        /** Longer than the engine's own 20 s cap plus its wait for the last words; only a stuck engine reaches it. */
        const val WAKE_CAPTURE_TIMEOUT_MS = 25_000L
        const val WAKE_SETTLE_MS = 400L
        const val CUE_SETTLE_MS = 200L
        const val RECONCILE_DELAY_MS = 1_500L
        const val ANSWER_CONFIRM_MS = 6_000L
        const val ACTIVE_TICK_MS = 250L
        const val DEFERRED_TICK_MS = 5_000L
    }
}

/** Keeps a saved switch from announcing a tool this build cannot perform. */
internal fun HeadsetToolSwitches.limitedTo(supported: Set<HeadsetPhoneTool>): HeadsetToolSwitches =
    copy(enabledTools = enabledTools intersect supported)
