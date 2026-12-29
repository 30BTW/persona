package persona.spacepro

import android.content.Context
import android.content.ContextWrapper
import android.media.AudioManager
import java.io.File
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.currentTime
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.NotifyEvent
import persona.core.contracts.api.ConnectionState
import persona.core.domain.answer.AnswerAction
import persona.spacepro.headset.HeadsetAppTarget
import persona.spacepro.headset.HeadsetLocalActionBackend
import persona.spacepro.headset.HeadsetLocalActionRegistry
import persona.spacepro.headset.HeadsetMediaAction
import persona.spacepro.headset.HeadsetPhoneTool
import persona.spacepro.headset.HeadsetScreenshot
import persona.spacepro.headset.HeadsetSettingsSection
import persona.spacepro.headset.HeadsetStatusSnapshot
import persona.spacepro.headset.HeadsetToolSwitches
import persona.spacepro.headset.HeadsetVolumeScale
import persona.spacepro.platform.WearingStateReport
import persona.spacepro.state.SpatialResidentAssistantCoordinator
import persona.spacepro.state.SpatialResidentDevice
import persona.spacepro.state.SpatialResidentHost
import persona.spacepro.state.SpatialResidentPrefs
import persona.spacepro.state.SpatialResidentWindows
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.VoiceCaptureStatus
import persona.spacepro.state.VoiceOrbState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.ui.PopupItem
import persona.spacepro.ui.PopupResponse
import persona.spacepro.voice.MicAudioSource
import persona.spacepro.voice.MicBlockReason
import persona.spacepro.voice.MicPlan
import persona.spacepro.voice.MicPlanScheduler
import persona.spacepro.voice.MicSituation
import persona.spacepro.voice.MicSituationProbe
import persona.spacepro.voice.SpaceProVoiceEngine
import persona.spacepro.voice.VoiceAudioFocusBridge
import persona.spacepro.voice.micBlockErrorCode
import persona.spacepro.voice.micCaptureCandidates
import persona.spacepro.voice.voiceErrorTextRes

/** The joins between the resident assistant's parts: who receives a sentence, a pinch, and a wear change. */
@OptIn(ExperimentalCoroutinesApi::class)
class SpatialResidentAssistantTest {
    private class Backend : HeadsetLocalActionBackend {
        var volume = 20
        val changes = mutableListOf<Int>()
        override suspend fun readStatus() = HeadsetStatusSnapshot(batteryPercent = 80)
        override suspend fun setMediaVolume(percent: Int) { volume = percent; changes += percent }
        override suspend fun readMediaVolume(): Int = volume
        override suspend fun setBrightness(percent: Int): Unit = throw UnsupportedOperationException("no permission")
        override suspend fun readBrightness(): Int? = null
        override suspend fun launchApp(target: HeadsetAppTarget) = Unit
        override suspend fun readForegroundApp(): HeadsetAppTarget? = null
        override suspend fun launchStreaming() = Unit
        override suspend fun readStreamingActive(): Boolean? = null
        override suspend fun mediaControl(action: HeadsetMediaAction) = Unit
        override suspend fun readPlaybackState(): String? = null
        override suspend fun startTimer(durationSeconds: Long, label: String?): String? = null
        override suspend fun readActiveTimerEndsAtMs(): Long? = null
        override suspend fun readLatestScreenshot(): HeadsetScreenshot? = null
        override suspend fun openSettings(section: HeadsetSettingsSection) = Unit
        override suspend fun readOpenSettingsSection(): HeadsetSettingsSection? = null
    }

    private class Prefs(var anchor: Boolean = true, var tools: HeadsetToolSwitches = HeadsetToolSwitches()) : SpatialResidentPrefs {
        override fun anchorEnabled() = anchor
        override fun setAnchorEnabled(enabled: Boolean) { anchor = enabled }
        var bootStart = false
        override fun bootStartEnabled() = bootStart
        override fun setBootStartEnabled(enabled: Boolean) { bootStart = enabled }
        override fun toolSwitches() = tools
        override fun setToolSwitches(switches: HeadsetToolSwitches) { tools = switches }
    }

    private class Windows : SpatialResidentWindows {
        val log = mutableListOf<String>()
        override fun openAnchor(context: Context) = log.add("anchor")
        override fun closeAnchor(context: Context) { log += "-anchor" }
        override fun openCard(context: Context, item: PopupItem) = log.add("card:${item.id}")
        override fun closeCard(context: Context) { log += "-card" }
        override fun openCommandBar(context: Context) = log.add("bar")
        override fun closeCommandBar(context: Context) { log += "-bar" }
    }

    private class Host : SpatialResidentHost {
        val prompts = mutableListOf<String>()
        val answers = mutableListOf<Triple<String, AnswerAction, Boolean>>()
        val voice = mutableListOf<String>()
        var microphoneFree = true
        var overviewOpened = 0
        override fun hubGen() = 7L
        override fun startVoice(context: Context, handsFreeAutoStop: Boolean) = microphoneFree.also { if (it) voice += "start" }
        override fun stopVoiceAndSend() { voice += "stop" }
        override fun cancelVoice() { voice += "cancel" }
        override fun dispatchPrompt(text: String, hubGen: Long?) = prompts.add(text)
        override fun resolve(interaction: Interaction, action: AnswerAction, hubGen: Long, spoken: Boolean) {
            answers += Triple(interaction.id, action, spoken)
        }
        override suspend fun fetchPending(hubGen: Long): List<Interaction>? = null
        override fun reconnectHub() = Unit
        override fun openOverview(context: Context) { overviewOpened += 1 }
        override fun openPendingWork(context: Context, item: PopupItem?) = Unit
    }

    private class Rig(scope: TestScope, pending: List<Interaction>, prefs: Prefs = Prefs()) {
        val context: Context = ContextWrapper(null)
        val ui = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Online),
                pendingInteractions = pending,
            ),
        )
        val host = Host()
        val windows = Windows()
        val backend = Backend()
        val frames = mutableListOf<JsonObject>()
        val resident = SpatialResidentAssistantCoordinator(
            scope = scope.backgroundScope,
            uiState = ui,
            host = host,
            windows = windows,
            clock = { BASE_MS + scope.currentTime },
            frameSink = { frames.add(it) },
        )

        init {
            resident.attachDevice(
                SpatialResidentDevice(
                    context = context,
                    registry = HeadsetLocalActionRegistry(backend),
                    supportedTools = setOf(HeadsetPhoneTool.Status, HeadsetPhoneTool.VolumeSet),
                    prefs = prefs,
                    text = { id, args -> "$id ${args.joinToString()}" },
                ),
            )
            resident.onForegroundChanged(true)
        }

        fun frame(type: String) = frames.filter { it["type"].toString() == "\"$type\"" }.map { it.toString() }
    }

    private fun permission(id: String = "card-1") = Interaction(
        id = id, machineId = "m1", sessionId = "s1", kind = "permission", summary = "Run it?", toolName = "Bash",
        createdAt = CREATED_AT,
    )

    private fun TestScope.shownCard(card: Interaction = permission()): Rig {
        val rig = Rig(this, listOf(card))
        val _ = rig.resident.router.onInteractionEvent(card, BASE_MS)
        rig.resident.reportCardDrawn(card.id)
        runCurrent()
        return rig
    }

    // ---- Approval safety ----

    @Test
    fun speakingApprovalNeverAnswersAnL2CardNorReachesTheAssistant() = runTest {
        val rig = shownCard()
        for (phrase in listOf("同意", "好的", "approve", "OK")) { // i18n-ignore: on-device speech phrase
            assertTrue(rig.resident.onVoiceUtterance(phrase, 7L))
        }
        runCurrent()
        assertTrue(rig.host.answers.isEmpty())
        assertTrue("passing it on would let the assistant take it as consent", rig.host.prompts.isEmpty())
        assertEquals("card-1", rig.resident.router.state.activeCard?.item?.id)
    }

    @Test
    fun speakingApprovalIsAlsoRefusedWhenTheL2CardIsPendingButNotOnScreen() = runTest {
        val rig = Rig(this, listOf(permission()))
        assertTrue(rig.resident.onVoiceUtterance("同意", 7L)) // i18n-ignore: on-device speech phrase
        runCurrent()
        assertTrue(rig.host.answers.isEmpty())
        assertTrue(rig.host.prompts.isEmpty())
    }

    @Test
    fun pinchApprovesOnceAndVoiceMayOnlyDeny() = runTest {
        val pinched = shownCard()
        pinched.resident.respondToCard("card-1", PopupResponse.Approve)
        pinched.resident.respondToCard("card-1", PopupResponse.Approve)
        runCurrent()
        assertEquals(listOf(Triple("card-1", AnswerAction.Allow, false)), pinched.host.answers)

        val spoken = shownCard()
        assertTrue(spoken.resident.onVoiceUtterance("拒绝", 7L)) // i18n-ignore: on-device speech phrase
        runCurrent()
        assertEquals(listOf(Triple("card-1", AnswerAction.Deny, true)), spoken.host.answers)
        assertTrue(spoken.host.prompts.isEmpty())
    }

    @Test
    fun anApprovalThatDidNotGoThroughBringsTheCardBack() = runTest {
        val rig = shownCard()
        rig.resident.respondToCard("card-1", PopupResponse.Approve)
        runCurrent()
        assertNull(rig.resident.router.state.activeCard)
        advanceTimeBy(6_001)
        runCurrent()
        assertEquals("card-1", rig.resident.router.state.activeCard?.item?.id)
    }

    @Test
    fun buttonsDoNothingWhileCachedCardsAreBeingChecked() = runTest {
        val rig = shownCard()
        rig.resident.onLocalCacheChecking(emptyList(), disabled = true)
        rig.resident.respondToCard("card-1", PopupResponse.Approve)
        runCurrent()
        assertTrue(rig.host.answers.isEmpty())
        rig.resident.onLocalCacheInteractive()
        rig.resident.respondToCard("card-1", PopupResponse.Approve)
        runCurrent()
        assertEquals(1, rig.host.answers.size)
    }

    // ---- One sentence, one destination ----

    @Test
    fun anExactLocalCommandRunsOnTheHeadsetAndIsNotSentToTheHub() = runTest {
        val rig = Rig(this, emptyList())
        assertTrue(rig.resident.onVoiceUtterance("音量调到45", 7L)) // i18n-ignore: on-device speech phrase
        runCurrent()
        assertEquals(listOf(45), rig.backend.changes)
        assertTrue(rig.host.prompts.isEmpty())
        assertTrue(rig.resident.state.value.bar.reply.contains("45%"))
    }

    @Test
    fun aSentenceThatOnlyContainsALocalCommandGoesToTheHubOnce() = runTest {
        val rig = Rig(this, emptyList())
        val sentence = "音量调到45然后告诉小王" // i18n-ignore: on-device speech phrase
        assertTrue(rig.resident.onVoiceUtterance(sentence, 7L))
        runCurrent()
        assertTrue(rig.backend.changes.isEmpty())
        assertEquals(listOf(sentence), rig.host.prompts)
    }

    @Test
    fun aHeldInstructionWaitsThreeSecondsAndIsSentExactlyOnce() = runTest {
        val rig = Rig(this, emptyList())
        rig.hold()
        assertTrue(rig.resident.onVoiceUtterance("Summarize my day", 7L))
        assertTrue(rig.resident.state.value.undoPending)
        advanceTimeBy(2_900)
        runCurrent()
        assertTrue(rig.host.prompts.isEmpty())
        advanceTimeBy(5_000)
        runCurrent()
        assertEquals(listOf("Summarize my day"), rig.host.prompts)
        assertFalse(rig.resident.state.value.undoPending)
    }

    @Test
    fun undoInsideTheWindowSendsNothing() = runTest {
        val rig = Rig(this, emptyList())
        rig.hold()
        assertTrue(rig.resident.onVoiceUtterance("Summarize my day", 7L))
        advanceTimeBy(2_000)
        rig.resident.undoPendingCommand()
        advanceTimeBy(10_000)
        runCurrent()
        assertTrue(rig.host.prompts.isEmpty())
    }

    @Test
    fun aHeldLocalCommandRunsAtOnceWithoutTheUndoWindow() = runTest {
        val rig = Rig(this, emptyList())
        rig.hold()
        assertTrue(rig.resident.onVoiceUtterance("音量调到30", 7L)) // i18n-ignore: on-device speech phrase
        runCurrent()
        assertEquals(listOf(30), rig.backend.changes)
        advanceTimeBy(10_000)
        runCurrent()
        assertEquals(listOf(30), rig.backend.changes)
        assertTrue(rig.host.prompts.isEmpty())
    }

    private fun Rig.hold() {
        resident.onHoldStart(context)
        resident.onHoldEnd(context, heldMs = 900)
        assertEquals(listOf("start", "stop"), host.voice)
    }

    @Test
    fun aShortPinchOpensOverviewAndKeepsNoRecording() = runTest {
        val rig = Rig(this, emptyList())
        rig.resident.onHoldStart(rig.context)
        rig.resident.onHoldEnd(rig.context, heldMs = 120)
        assertEquals(listOf("start", "cancel"), rig.host.voice)
        assertEquals(1, rig.host.overviewOpened)
        assertFalse(rig.resident.state.value.bar.visible)
    }

    @Test
    fun anUnheardSentenceFreesPushToTalkAgain() = runTest {
        val rig = Rig(this, emptyList())
        rig.hold()
        advanceTimeBy(3_001)
        runCurrent()
        rig.resident.onHoldStart(rig.context)
        assertEquals(listOf("start", "stop", "cancel", "start"), rig.host.voice)
    }

    @Test
    fun aSilencedMicrophoneEndsTheHoldWithAReasonAndSendsNothing() = runTest {
        val rig = Rig(this, emptyList())
        runCurrent()
        rig.resident.onHoldStart(rig.context)
        rig.ui.value = rig.ui.value.copy(
            voiceState = VoiceOrbState(status = VoiceCaptureStatus.Error, errorMessage = "mic_blocked_occupied", finalTranscript = "half"),
        )
        runCurrent()
        assertTrue(rig.resident.state.value.bar.reply.startsWith("${R.string.spacepro_voice_error_occupied}"))
        rig.resident.onHoldEnd(rig.context, heldMs = 900)
        advanceTimeBy(10_000)
        assertEquals(listOf("start"), rig.host.voice)
        assertTrue(rig.host.prompts.isEmpty())
    }

    // ---- Frames for the hub's alert arbitration ----

    @Test
    fun aDrawnCardIsReportedAndRepeatedWhenTheLeaseArrivesLater() = runTest {
        val rig = Rig(this, listOf(permission()))
        val _ = rig.resident.router.onInteractionEvent(permission(), BASE_MS)
        runCurrent()
        assertTrue("opening a window is not showing it", rig.frame("interaction_seen").isEmpty())
        rig.resident.reportCardDrawn("card-1")
        runCurrent()
        assertEquals(listOf(SHOWN_FRAME), rig.frame("interaction_seen"))

        val _ = rig.resident.router.onNotifyEvent(
            NotifyEvent(kind = "interaction", machineId = "m1", sessionId = "s1", interactionId = "card-1", deliveryId = "d1"),
            BASE_MS + 5, listOf(permission()),
        )
        runCurrent()
        assertEquals(listOf(SHOWN_FRAME, SHOWN_FRAME), rig.frame("interaction_seen"))
    }

    @Test
    fun aCardThatNeverAppearedStaysSilentSoThePhoneRings() = runTest {
        val rig = Rig(this, listOf(permission()))
        val _ = rig.resident.router.onInteractionEvent(permission(), BASE_MS)
        advanceTimeBy(5_000)
        runCurrent()
        assertTrue("deferred would end the hub's hold without ringing anything", rig.frame("interaction_seen").isEmpty())
    }

    @Test
    fun aTodoDecisionIsReportedUnderTheHubsCardId() = runTest {
        val rig = Rig(this, emptyList())
        val _ = rig.resident.router.onNotifyEvent(
            NotifyEvent(kind = "assistant", machineId = "m1", sessionId = "s1", title = "Decide", todoId = "td_1", deliveryId = "d1"),
            BASE_MS,
        )
        rig.resident.reportCardDrawn("todo-ask:td_1")
        runCurrent()
        assertEquals(
            listOf("""{"type":"interaction_seen","interaction_id":"todo-ask:td_1","surface":"headset_card","engagement":"shown"}"""),
            rig.frame("interaction_seen"),
        )
    }

    @Test
    fun wearFramesMatchTheHubAndNeverPromiseAHiddenHeadset() = runTest {
        val rig = Rig(this, emptyList())
        rig.resident.onWearingState(WearingStateReport("on_head", canPresent = true, seq = 1))
        runCurrent()
        assertEquals(WEARING_FRAME, rig.frame("wearing_state").last().replace(Regex("\"seq\":\\d+"), "\"seq\":$BASE_MS"))

        rig.resident.onAnchorVisible(false)
        runCurrent()
        assertTrue(rig.frame("wearing_state").last().contains("\"can_present\":false"))
        rig.resident.onAnchorVisible(true)
        // The service restarted, so its own counter is back at the start.
        rig.resident.onWearingState(WearingStateReport("on_head", canPresent = true, seq = 1))
        runCurrent()
        val seqs = rig.frame("wearing_state").map { Regex("\"seq\":(\\d+)").find(it)!!.groupValues[1].toLong() }
        assertEquals(seqs.sorted().distinct(), seqs)
        assertTrue(rig.frame("wearing_state").last().contains("\"can_present\":true"))
    }

    // ---- Microphone ----

    @Test
    fun aSharedMicrophoneNeverFallsBackToTheExclusiveSource() {
        val shared = MicPlanScheduler().plan(MicSituation(otherVoipCapture = true))
        assertEquals(MicAudioSource.VOICE_RECOGNITION, shared.source)
        assertFalse(shared.privacySensitive)
        assertFalse(shared.hardwareAec)
        assertEquals(listOf(shared), micCaptureCandidates(shared))
        assertTrue(micCaptureCandidates(MicPlan.blocked(MicBlockReason.OFF_HEAD)).isEmpty())
        val quiet = MicPlanScheduler().plan(MicSituation())
        assertTrue(micCaptureCandidates(quiet).drop(1).all { it.source == MicAudioSource.VOICE_RECOGNITION })
    }

    @Test
    fun anotherRecordingOrACallCountsAsSharedUse() {
        assertFalse(MicSituationProbe.concurrentCapture(AudioManager.MODE_NORMAL, 0))
        assertTrue(MicSituationProbe.concurrentCapture(AudioManager.MODE_NORMAL, 1))
        assertTrue(MicSituationProbe.concurrentCapture(AudioManager.MODE_IN_COMMUNICATION, 0))
        assertTrue(MicSituationProbe.concurrentCapture(AudioManager.MODE_IN_CALL, 0))
    }

    @Test
    fun aSilencedRecordingStopsReleasesFocusAndNeverSendsItself() = runTest {
        val abandoned = mutableListOf<Any>()
        val sent = mutableListOf<String>()
        var latest = VoiceOrbState()
        val engine = SpaceProVoiceEngine(
            scope = this,
            onStateChanged = { latest = it },
            onAutoSendTranscript = { sent += it },
            audioFocusBridge = object : VoiceAudioFocusBridge {
                override fun requestDuckingVoiceFocus(context: Context, onFocusLost: () -> Unit): Any = "tok"
                override fun abandonFocus(context: Context, token: Any) { abandoned += token }
                override fun detectPrimaryInputRoute(context: Context) = "built_in_mic"
            },
        )
        engine.seedListeningStateForTest(
            state = VoiceOrbState(status = VoiceCaptureStatus.Listening, isListening = true, partialTranscript = "half a sentence"),
            focusContext = ContextWrapper(null),
            focusToken = "tok",
        )
        engine.haltSilencedCaptureForTest(MicBlockReason.CLIENT_SILENCED)
        engine.stop(autoSend = true)
        runCurrent()
        assertEquals(VoiceCaptureStatus.Error, latest.status)
        assertFalse(latest.isListening)
        assertEquals("mic_blocked_occupied", latest.errorMessage)
        assertEquals("half a sentence", latest.finalTranscript)
        assertEquals(listOf<Any>("tok"), abandoned)
        assertTrue(sent.isEmpty())
    }

    @Test
    fun everyBlockReasonHasItsOwnSentence() {
        MicBlockReason.entries.forEach { reason ->
            assertFalse("$reason", voiceErrorTextRes(micBlockErrorCode(reason)) == R.string.spacepro_voice_error_generic)
        }
    }

    @Test
    fun noServiceDeclaresTheMicrophoneType() {
        val manifest = File("src/main/AndroidManifest.xml").readText()
        val types = Regex("foregroundServiceType=\"([^\"]*)\"").findAll(manifest).map { it.groupValues[1] }.toList()
        assertTrue(types.isNotEmpty())
        assertTrue("$types", types.none { "microphone" in it })
        assertFalse("FOREGROUND_SERVICE_MICROPHONE" in manifest)
    }

    @Test
    fun connectingAtStartupIsOffUntilSwitchedOn() = runTest {
        val prefs = Prefs()
        val rig = Rig(this, emptyList(), prefs)
        assertFalse(rig.resident.state.value.bootStartEnabled)
        rig.resident.setBootStartEnabled(true)
        assertTrue(prefs.bootStart && rig.resident.state.value.bootStartEnabled)
        rig.resident.setBootStartEnabled(false)
        assertFalse(prefs.bootStart || rig.resident.state.value.bootStartEnabled)
    }

    // ---- Headset tools ----

    @Test
    fun headsetToolsStartOffAndOnlyRealOnesCanBeSwitchedOn() = runTest {
        val rig = Rig(this, emptyList())
        assertFalse(rig.resident.state.value.tools.masterEnabled)
        assertTrue(rig.resident.state.value.tools.enabledTools.isEmpty())
        rig.resident.setToolsMaster(true)
        rig.resident.setTool(HeadsetPhoneTool.VolumeSet, true)
        rig.resident.setTool(HeadsetPhoneTool.ScreenshotLatest, true)
        assertEquals(setOf(HeadsetPhoneTool.VolumeSet), rig.resident.state.value.tools.enabledTools)
    }

    @Test
    fun volumeReadsBackTheRequestOnlyWhileItsStepIsStillSet() {
        val step = HeadsetVolumeScale.stepFor(45, 15)
        assertEquals(7, step)
        assertEquals(45, HeadsetVolumeScale.percentFor(step, 15, 45 to step))
        assertEquals(53, HeadsetVolumeScale.percentFor(8, 15, 45 to step))
        assertNull(HeadsetVolumeScale.percentFor(0, 0, null))
    }

    companion object {
        private const val BASE_MS = 1_800_000_000_000L
        private const val CREATED_AT = "2026-12-29T08:00:00.123456789Z"

        /** The same literals are fed to the hub by `TestXRHeadsetFirst`. */
        private const val SHOWN_FRAME =
            """{"type":"interaction_seen","interaction_id":"card-1","created_at":"$CREATED_AT","surface":"headset_card","engagement":"shown"}"""
        private const val WEARING_FRAME =
            """{"type":"wearing_state","state":"on_head","can_present":true,"seq":$BASE_MS,"ttl_ms":45000,"source":"screen"}"""
    }
}
