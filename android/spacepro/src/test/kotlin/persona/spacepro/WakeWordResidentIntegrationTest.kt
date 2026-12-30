package persona.spacepro

import android.content.Context
import android.content.ContextWrapper
import java.io.File
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.currentTime
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConnectionState
import persona.core.domain.answer.AnswerAction
import persona.spacepro.headset.HeadsetAppTarget
import persona.spacepro.headset.HeadsetLocalActionBackend
import persona.spacepro.headset.HeadsetLocalActionRegistry
import persona.spacepro.headset.HeadsetMediaAction
import persona.spacepro.headset.HeadsetScreenshot
import persona.spacepro.headset.HeadsetSettingsSection
import persona.spacepro.headset.HeadsetStatusSnapshot
import persona.spacepro.headset.HeadsetToolSwitches
import persona.spacepro.platform.WearingStateReport
import persona.spacepro.state.SpatialResidentAssistantCoordinator
import persona.spacepro.state.SpatialResidentDevice
import persona.spacepro.state.SpatialResidentHost
import persona.spacepro.state.SpatialResidentPrefs
import persona.spacepro.state.SpatialResidentWindows
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.VoiceCaptureStatus
import persona.spacepro.state.VoiceOrbState
import persona.spacepro.state.WakeBlock
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.ui.PopupItem
import persona.spacepro.voice.MicSituationProbe
import persona.spacepro.voice.ResidentWakeDevice
import persona.spacepro.voice.WakeMicrophone
import persona.spacepro.voice.WakeWordLoopEvents
import persona.spacepro.voice.greeting.CachedGreetingEngine
import persona.spacepro.voice.greeting.ControllerWakeGreetingBargeIn
import persona.spacepro.voice.greeting.InMemoryWakeVoicePreferenceStore
import persona.spacepro.voice.greeting.OfflineGreetingEngine
import persona.spacepro.voice.greeting.WakeGreetingPlayer
import persona.spacepro.voice.greeting.WakeGreetingSource
import persona.spacepro.voice.greeting.WakeVoiceConfig
import persona.spacepro.voice.greeting.WakeVoicePreferences
import persona.spacepro.voice.kws.ChineseWakePhraseCompiler
import persona.spacepro.voice.kws.WakeWordCaptureStateMachine
import persona.spacepro.voice.kws.WakeWordLoop

/**
 * Hands-free wake from the wake word to the sentence and back. The phrase compiler, greeting player and capture state
 * machine are the real ones; only the microphone, the speakers and the rest of the app are replaced.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class WakeWordResidentIntegrationTest {
    private class Loop(
        val keywords: String?,
        val events: WakeWordLoopEvents,
        private val log: MutableList<String>,
    ) : WakeWordLoop {
        private val machine = WakeWordCaptureStateMachine()
        private var announced = false
        var closed = false
        val listening get() = machine.isListening
        override val audioSessionId get() = 9.takeIf { listening }

        override fun start() = machine.start(events.canListen()).also { announce() }
        override fun pauseForActiveCapture() {
            log += "pause"
            val _ = machine.pauseForActiveCapture()
            announce()
        }
        override fun resumeAfterActiveCapture() {
            log += "resume"
            val _ = machine.resumeAfterActiveCapture(events.canListen())
            announce()
        }
        override fun stop() {
            machine.stop()
            announce()
        }
        override fun retryAfterSilence() = machine.retryAfterSilence(events.canListen()).also { announce() }
        override fun close() {
            closed = true
            machine.close()
            announce()
        }
        fun silence() {
            assertTrue(machine.onClientSilenced())
            events.onSilenced()
            announce()
        }
        private fun announce() {
            if (announced != listening) {
                announced = listening
                events.onListeningChanged(announced)
            }
        }
    }

    private class Microphone : WakeMicrophone {
        var permitted = true
        var free = true
            set(value) {
                field = value
                changed()
            }
        private var changed: () -> Unit = {}
        override fun isPermitted() = permitted
        override fun isFree(ownSessionId: Int?) = free
        override fun watch(onChanged: () -> Unit) { changed = onChanged }
    }

    private class Speech(private val log: MutableList<String>) : OfflineGreetingEngine {
        var finish: (Boolean) -> Unit = {}
        override fun start(text: String, onReady: () -> Unit, onFinished: (Boolean) -> Unit): Boolean {
            log += "say:$text"
            finish = onFinished
            onReady()
            return true
        }
        override fun stop() = Unit
    }

    private class Source : WakeGreetingSource {
        val prefetched = mutableListOf<String>()
        override fun findCached(text: String): File? = null
        override fun invalidate(file: File) = Unit
        override fun prefetch(text: String) { prefetched += text }
    }

    private class Host(private val ui: MutableStateFlow<SpatialUiState>, private val log: MutableList<String>) : SpatialResidentHost {
        val prompts = mutableListOf<String>()
        val answers = mutableListOf<AnswerAction>()
        var microphoneFree = true
        var onStop: () -> Unit = {}
        override fun hubGen() = 7L
        override fun startVoice(context: Context, handsFreeAutoStop: Boolean): Boolean {
            if (!microphoneFree) return false
            log += "record:handsFree=$handsFreeAutoStop"
            voice(VoiceOrbState(status = VoiceCaptureStatus.Listening, isListening = true))
            return true
        }
        override fun stopVoiceAndSend() {
            log += "send"
            onStop()
        }
        override fun cancelVoice() {
            log += "cancel"
            voice(VoiceOrbState())
        }
        fun voice(next: VoiceOrbState) { ui.value = ui.value.copy(voiceState = next) }
        override fun dispatchPrompt(text: String, hubGen: Long?) = prompts.add(text)
        override fun resolve(interaction: Interaction, action: AnswerAction, hubGen: Long, spoken: Boolean) { answers += action }
        override suspend fun fetchPending(hubGen: Long): List<Interaction>? = null
        override fun reconnectHub() = Unit
        override fun openOverview(context: Context) = Unit
        override fun openPendingWork(context: Context, item: PopupItem?) = Unit
    }

    private class Rig(
        private val scope: TestScope,
        config: WakeVoiceConfig = WakeVoiceConfig(),
        pending: List<Interaction> = emptyList(),
        refuseCustomKeywords: Boolean = false,
    ) {
        val log = mutableListOf<String>()
        val context: Context = ContextWrapper(null)
        val ui = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Online),
                pendingInteractions = pending,
            ),
        )
        val host = Host(ui, log)
        val store = InMemoryWakeVoicePreferenceStore(config)
        val microphone = Microphone()
        val source = Source()
        val speeches = mutableListOf<Speech>()
        val loops = mutableListOf<Loop>()
        val resident = SpatialResidentAssistantCoordinator(
            scope = scope.backgroundScope,
            uiState = ui,
            host = host,
            windows = object : SpatialResidentWindows {
                override fun openAnchor(context: Context) = true
                override fun closeAnchor(context: Context) = Unit
                override fun openCard(context: Context, item: PopupItem) = true
                override fun closeCard(context: Context) = Unit
                override fun openCommandBar(context: Context) = log.add("bar")
                override fun closeCommandBar(context: Context) { log += "-bar" }
            },
            clock = { BASE_MS + scope.currentTime },
            frameSink = { true },
        )

        init {
            resident.attachDevice(
                SpatialResidentDevice(
                    context = context,
                    registry = HeadsetLocalActionRegistry(NoBackend),
                    supportedTools = emptySet(),
                    prefs = object : SpatialResidentPrefs {
                        override fun anchorEnabled() = true
                        override fun setAnchorEnabled(enabled: Boolean) = Unit
                        override fun bootStartEnabled() = false
                        override fun setBootStartEnabled(enabled: Boolean) = Unit
                        override fun toolSwitches() = HeadsetToolSwitches()
                        override fun setToolSwitches(switches: HeadsetToolSwitches) = Unit
                    },
                    text = { id, args -> "$id ${args.joinToString()}" },
                    wake = ResidentWakeDevice(
                        preferences = WakeVoicePreferences(store),
                        microphone = microphone,
                        greeting = WakeGreetingPlayer(
                            source = source,
                            scope = scope.backgroundScope,
                            bargeIn = ControllerWakeGreetingBargeIn(resident.bargeIn),
                            fallbackCue = { log += "cue" },
                            cachedEngineFactory = { error("nothing is cached") as CachedGreetingEngine },
                            offlineEngineFactory = { Speech(log).also { speeches += it } },
                        ),
                        greetingSource = source,
                        compiler = { ChineseWakePhraseCompiler(readTokensText()) },
                        createLoop = { keywords, events ->
                            if (keywords != null && refuseCustomKeywords) throw UnsatisfiedLinkError("refused")
                            Loop(keywords, events, log).also { loops += it }
                        },
                    ),
                ),
            )
            resident.onForegroundChanged(true)
            wear()
            resident.onAnchorVisible(true)
            settle()
        }

        val loop get() = loops.last()
        val state get() = resident.state.value
        fun settle() = scope.runCurrent()
        fun wear(state: String = "on_head") = resident.onWearingState(WearingStateReport(state, canPresent = true, seq = 1))
        fun wake() {
            assertTrue("the wake word can only be heard while listening", loop.listening)
            loop.events.onWake()
            assertFalse("the microphone is free before anything else happens", loop.listening)
            settle()
        }

        /** The engine ends a recording, then hands the sentence over with the capture already cleared. */
        fun hear(sentence: String) {
            host.voice(VoiceOrbState())
            assertTrue(resident.onVoiceUtterance(sentence, 7L))
            settle()
        }
    }

    // ---- From the wake word to the sentence and back ----

    @Test
    fun theWakeWordGreetsThenRecordsHandsFreeThenListensAgain() = runTest {
        val rig = Rig(this, WakeVoiceConfig(greetingText = "在呢，你说")) // i18n-ignore: spoken greeting
        assertTrue(rig.state.wakeListening)
        rig.wake()
        assertEquals(listOf("pause", "bar", "say:在呢，你说"), rig.log) // i18n-ignore: spoken greeting
        assertTrue(rig.state.wakeGreeting)
        assertTrue(rig.state.bar.visible)

        rig.speeches.single().finish(true)
        rig.speeches.single().finish(true)
        rig.settle()
        assertEquals(listOf("record:handsFree=true"), rig.log.drop(3))
        assertFalse(rig.state.wakeGreeting)
        assertFalse(rig.loop.listening)

        rig.hear("Summarize my day")
        assertEquals("resume", rig.log.last())
        assertTrue(rig.loop.listening)
        assertTrue("a sentence after the wake word can be undone like a held one", rig.state.undoPending)
        assertTrue(rig.host.prompts.isEmpty())
        advanceTimeBy(4_000)
        rig.settle()
        assertEquals(listOf("Summarize my day"), rig.host.prompts)
        assertEquals(1, rig.log.count { it.startsWith("record") })
    }

    @Test
    fun withoutAGreetingRecordingStartsAtOnce() = runTest {
        val rig = Rig(this, WakeVoiceConfig(greetingEnabled = false))
        rig.wake()
        assertEquals(listOf("pause", "bar", "record:handsFree=true"), rig.log)
        assertTrue(rig.speeches.isEmpty())
    }

    @Test
    fun aGreetingThatCannotBeSpokenStillLeadsToOneRecording() = runTest {
        val rig = Rig(this)
        rig.wake()
        advanceTimeBy(10_000)
        rig.settle()
        assertEquals(1, rig.log.count { it == "cue" })
        assertEquals(1, rig.log.count { it.startsWith("record") })
    }

    @Test
    fun silenceAfterTheWakeWordEndsWithAHintAndListensAgain() = runTest {
        val rig = Rig(this, WakeVoiceConfig(greetingEnabled = false))
        rig.wake()
        rig.host.voice(VoiceOrbState())
        advanceTimeBy(500)
        rig.settle()
        assertTrue(rig.state.bar.reply.startsWith("${R.string.spacepro_resident_wake_not_heard}"))
        assertTrue(rig.loop.listening)
        assertTrue(rig.host.prompts.isEmpty())
        rig.wake()
        assertEquals("the next wake word works", 2, rig.log.count { it.startsWith("record") })
    }

    @Test
    fun aRecognizerThatFinishesByItselfStillDeliversTheSentence() = runTest {
        val rig = Rig(this, WakeVoiceConfig(greetingEnabled = false))
        rig.wake()
        rig.host.onStop = { rig.hear("Call it a day") }
        rig.host.voice(VoiceOrbState(finalTranscript = "Call it a day"))
        advanceTimeBy(4_000)
        rig.settle()
        assertEquals(listOf("Call it a day"), rig.host.prompts)
    }

    @Test
    fun aFailedOrRefusedRecordingListensAgain() = runTest {
        val rig = Rig(this, WakeVoiceConfig(greetingEnabled = false))
        rig.wake()
        rig.host.voice(VoiceOrbState(status = VoiceCaptureStatus.Error, errorMessage = "mic_blocked_occupied"))
        rig.settle()
        assertTrue(rig.state.bar.reply.startsWith("${R.string.spacepro_voice_error_occupied}"))
        assertTrue(rig.loop.listening)

        rig.host.microphoneFree = false
        rig.wake()
        assertTrue(rig.state.bar.reply.startsWith("${R.string.spacepro_resident_mic_busy}"))
        assertTrue(rig.loop.listening)
    }

    @Test
    fun aStuckRecordingIsGivenUp() = runTest {
        val rig = Rig(this, WakeVoiceConfig(greetingEnabled = false))
        rig.wake()
        advanceTimeBy(25_001)
        rig.settle()
        assertEquals("cancel", rig.log.last { it == "cancel" || it.startsWith("record") })
        assertTrue(rig.loop.listening)
    }

    // ---- Who has the microphone ----

    @Test
    fun holdingTheAnchorPausesTheWakeWordUntilTheSentenceIsDone() = runTest {
        val rig = Rig(this)
        rig.resident.onHoldStart(rig.context)
        assertEquals(listOf("pause", "bar", "record:handsFree=false"), rig.log)
        rig.settle()
        rig.resident.onHoldEnd(rig.context, heldMs = 900)
        rig.settle()
        assertFalse(rig.loop.listening)
        rig.hear("Summarize my day")
        assertTrue(rig.loop.listening)
        assertEquals(1, rig.log.count { it == "pause" })
        assertEquals(1, rig.log.count { it == "resume" })

        advanceTimeBy(4_000)
        rig.settle()
        rig.resident.onHoldStart(rig.context)
        rig.resident.onHoldEnd(rig.context, heldMs = 100)
        assertTrue("a short pinch gives the microphone straight back", rig.loop.listening)
    }

    @Test
    fun aHoldDuringTheGreetingTakesOverAndRecordsOnlyOnce() = runTest {
        val rig = Rig(this)
        rig.wake()
        rig.resident.onHoldStart(rig.context)
        rig.speeches.single().finish(true)
        advanceTimeBy(1_000)
        rig.settle()
        assertEquals(listOf("record:handsFree=false"), rig.log.filter { it.startsWith("record") })
        assertFalse(rig.loop.listening)
        assertFalse(rig.state.wakeGreeting)
    }

    @Test
    fun dictationInAConversationPausesTheWakeWord() = runTest {
        val rig = Rig(this)
        rig.ui.value = rig.ui.value.copy(activeDictationSessionKey = SessionKey("m1", "s1"))
        rig.settle()
        assertFalse(rig.loop.listening)
        rig.ui.value = rig.ui.value.copy(activeDictationSessionKey = null)
        rig.settle()
        assertTrue(rig.loop.listening)
    }

    @Test
    fun nothingListensWhileTakenOffHiddenMutedOrSwitchedOff() = runTest {
        val rig = Rig(this)
        rig.wear("off_head")
        assertFalse(rig.loop.listening)
        assertEquals(WakeBlock.NotPresent, rig.state.wakeBlock)
        rig.wear()
        assertTrue(rig.loop.listening)

        rig.resident.onAnchorVisible(false)
        assertFalse(rig.loop.listening)
        rig.resident.onAnchorVisible(true)
        assertTrue(rig.loop.listening)
        rig.resident.onAnchorVisible(null)
        assertFalse(rig.loop.listening)
        rig.resident.onAnchorVisible(true)

        rig.microphone.free = false
        assertFalse(rig.loop.listening)
        assertEquals(WakeBlock.MicrophoneInUse, rig.state.wakeBlock)
        rig.microphone.free = true
        assertTrue(rig.loop.listening)

        val old = rig.loop
        rig.resident.setWakeWordEnabled(false)
        assertTrue("switching off also releases the engine", old.closed)
        assertFalse(rig.state.wakeListening)
        assertFalse(rig.store.read().wakeWordEnabled)
        rig.resident.setWakeWordEnabled(true)
        rig.settle()
        assertTrue(rig.loop.listening)
    }

    @Test
    fun takingTheHeadsetOffEndsAHandsFreeRecording() = runTest {
        val rig = Rig(this, WakeVoiceConfig(greetingEnabled = false))
        rig.wake()
        rig.wear("off_head")
        rig.settle()
        assertTrue("cancel" in rig.log)
        assertFalse(rig.state.bar.visible)
        assertFalse(rig.loop.listening)
    }

    @Test
    fun systemSilenceStaysOffUntilARetryOrTheHeadsetComesBack() = runTest {
        val rig = Rig(this)
        rig.loop.silence()
        assertTrue(rig.state.wakeSilenced)
        rig.microphone.free = false
        rig.microphone.free = true
        assertFalse("no automatic reconnect", rig.loop.listening)
        rig.resident.retryWakeListening()
        assertTrue(rig.loop.listening)
        assertFalse(rig.state.wakeSilenced)

        rig.loop.silence()
        rig.resident.onAnchorVisible(false)
        rig.resident.onAnchorVisible(true)
        assertTrue(rig.loop.listening)
    }

    @Test
    fun personasOwnWakeRecorderIsNotAnotherApp() {
        assertEquals(0, MicSituationProbe.foreignRecordings(listOf(9), 9))
        assertEquals(1, MicSituationProbe.foreignRecordings(listOf(9, 12), 9))
        assertEquals("a closed wake recorder never hides a foreign one", 1, MicSituationProbe.foreignRecordings(listOf(12), 9))
        assertEquals(0, MicSituationProbe.foreignToWake(listOf(0), 9))
        assertEquals(1, MicSituationProbe.foreignToWake(listOf(12), null))
    }

    // ---- Settings ----

    @Test
    fun anUnusablePhraseIsRefusedAndAUsableOneReloadsTheEngine() = runTest {
        val rig = Rig(this)
        val first = rig.loop
        assertTrue(first.keywords!!.contains("@小派小派")) // i18n-ignore: spoken wake phrase
        for ((phrase, error) in listOf(
            "小爨爨" to R.string.spacepro_resident_wake_phrase_unknown_character, // i18n-ignore: spoken wake phrase
            "小" to R.string.spacepro_resident_wake_phrase_short, // i18n-ignore: spoken wake phrase
            "zzz9" to R.string.spacepro_resident_wake_phrase_unknown_reading,
            "  " to R.string.spacepro_resident_wake_phrase_empty,
        )) {
            assertFalse(phrase, rig.resident.saveWakePhrase(phrase))
            assertTrue("$phrase: ${rig.state.wakePhraseError}", rig.state.wakePhraseError!!.startsWith("$error"))
            assertEquals("小派小派", rig.store.read().wakePhrase) // i18n-ignore: spoken wake phrase
        }
        assertEquals(1, rig.loops.size)

        assertTrue(rig.resident.saveWakePhrase("你好助手")) // i18n-ignore: spoken wake phrase
        rig.settle()
        assertNull(rig.state.wakePhraseError)
        assertEquals("你好助手", rig.store.read().wakePhrase) // i18n-ignore: spoken wake phrase
        assertEquals("你好助手", rig.state.wakeConfig.wakePhrase) // i18n-ignore: spoken wake phrase
        assertTrue(first.closed)
        assertEquals(2, rig.loops.size)
        assertTrue(rig.loop.keywords!!.contains("@你好助手")) // i18n-ignore: spoken wake phrase
        assertTrue(rig.loop.listening)

        first.events.onWake()
        rig.settle()
        assertTrue("a replaced engine is no longer heard", rig.loop.listening)
    }

    @Test
    fun pinyinWithTonesIsAnAlternativeToCharacters() = runTest {
        val rig = Rig(this)
        assertTrue(rig.resident.saveWakePhrase("xiao3 ai4"))
        rig.settle()
        assertTrue(rig.loop.keywords!!, rig.loop.keywords!!.contains("@xiao3_ai4"))
    }

    @Test
    fun anEngineThatRefusesTheCustomWordsFallsBackToTheBundledOnes() = runTest {
        val rig = Rig(this, refuseCustomKeywords = true)
        assertNull(rig.loop.keywords)
        assertTrue(rig.state.wakeListening)
    }

    @Test
    fun theGreetingIsCleanedSavedPrefetchedAndCanBePreviewed() = runTest {
        val rig = Rig(this)
        rig.source.prefetched.clear()
        assertTrue(rig.resident.saveWakeGreeting("  Hello\nthere " + "x".repeat(60)))
        val saved = rig.store.read().greetingText
        assertEquals(40, saved.length)
        assertTrue(saved.startsWith("Hellothere"))
        assertEquals(saved, rig.state.wakeConfig.greetingText)
        assertEquals(listOf(saved), rig.source.prefetched)
        assertFalse(rig.resident.saveWakeGreeting(" \n "))
        assertEquals(saved, rig.store.read().greetingText)

        rig.resident.previewWakeGreeting("Try this")
        assertEquals("say:Try this", rig.log.last())
        assertFalse("a greeting may contain the wake word", rig.loop.listening)
        assertEquals("a preview saves nothing", saved, rig.store.read().greetingText)
        rig.speeches.last().finish(true)
        rig.settle()
        assertTrue(rig.loop.listening)
        assertTrue("a preview never records", rig.log.none { it.startsWith("record") })
    }

    // ---- Approval safety ----

    @Test
    fun approvingByVoiceAfterTheWakeWordNeverAnswersAnL2Card() = runTest {
        val card = Interaction(
            id = "card-1", machineId = "m1", sessionId = "s1", kind = "permission", summary = "Run it?", toolName = "Bash",
            createdAt = "2026-12-29T08:00:00Z",
        )
        val rig = Rig(this, WakeVoiceConfig(greetingEnabled = false), pending = listOf(card))
        val _ = rig.resident.router.onInteractionEvent(card, BASE_MS)
        rig.resident.reportCardDrawn(card.id)
        rig.settle()
        for (phrase in listOf("同意", "好的", "approve")) { // i18n-ignore: on-device speech phrase
            rig.wake()
            rig.hear(phrase)
            assertTrue(rig.state.bar.reply.startsWith("${R.string.spacepro_resident_pinch_to_approve}"))
        }
        advanceTimeBy(5_000)
        rig.settle()
        assertTrue(rig.host.answers.isEmpty())
        assertTrue("passing it on would let the assistant take it as consent", rig.host.prompts.isEmpty())
        assertNotNull(rig.resident.router.state.activeCard)
        assertTrue(rig.loop.listening)
    }

    private object NoBackend : HeadsetLocalActionBackend {
        override suspend fun readStatus() = HeadsetStatusSnapshot(batteryPercent = 80)
        override suspend fun setMediaVolume(percent: Int) = Unit
        override suspend fun readMediaVolume(): Int? = null
        override suspend fun setBrightness(percent: Int) = Unit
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

    private companion object {
        const val BASE_MS = 1_800_000_000_000L
        val TOKENS = File("src/main/assets/kws/wenetspeech-3.3m/tokens.txt")

        fun readTokensText(): String {
            if (TOKENS.isFile) return TOKENS.readText()
            val stream = WakeWordResidentIntegrationTest::class.java.classLoader
                ?.getResourceAsStream("kws/wenetspeech-3.3m/tokens.txt")
                ?: error("Missing kws/wenetspeech-3.3m/tokens.txt test fixture")
            return stream.bufferedReader().use { it.readText() }
        }
    }
}
