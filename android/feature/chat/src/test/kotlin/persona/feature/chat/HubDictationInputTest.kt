package persona.feature.chat

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.api.HubDictation
import persona.core.moduleapi.AudioBroker
import persona.core.moduleapi.AudioUse

class HubDictationInputTest {
    private class FakeHub : HubDictation {
        override val available = MutableStateFlow(true)
        val events = mutableListOf<String>()
        lateinit var listener: HubDictation.Listener
        override fun open(listener: HubDictation.Listener): HubDictation.Stream {
            this.listener = listener
            events += "open"
            return object : HubDictation.Stream {
                override fun send(pcm: ByteArray) { events += "audio ${pcm.size}" }
                override fun finish() { events += "finish" }
                override fun cancel() { events += "cancel" }
            }
        }
    }

    private class FakeMicrophone : DictationMicrophone {
        lateinit var audio: (ByteArray) -> Unit
        lateinit var end: (Boolean) -> Unit
        var stops = 0
        override fun start(onAudio: (ByteArray) -> Unit, onEnd: (broken: Boolean) -> Unit) { audio = onAudio; end = onEnd }
        override fun stop() { stops++ }
    }

    private class FakePhone(val listener: DictationSession.Listener) : DictationSession.Input {
        var starts = 0
        var stops = 0
        var closed = 0
        override fun start() { starts++ }
        override fun stop() { stops++ }
        override fun close() { closed++ }
    }

    private class Setup(scope: CoroutineScope, hub: Boolean = true, recognizer: Boolean = true) {
        val hub = FakeHub()
        val microphone = FakeMicrophone()
        val phones = mutableListOf<FakePhone>()
        val saved = mutableListOf<String>()
        val errors = mutableListOf<Boolean>()
        val session = DictationSession(scope, open = { listener ->
            openDictation(this.hub.takeIf { hub }, { microphone }, scope, listener,
                if (recognizer) { next -> FakePhone(next).also(phones::add) } else null)
        }, hasPermission = { true }, askPermission = {}, keep = saved::add, error = errors::add)
    }

    private fun TestScope.setup(hub: Boolean = true, recognizer: Boolean = true) = Setup(this, hub, recognizer)

    @Test fun theHubsWordsShowWhileListeningAndItsLastOnesAreKept() = runTest {
        val it = setup()
        it.session.tap()
        it.microphone.audio(ByteArray(4))
        it.hub.listener.interim("帮我"); runCurrent()
        assertEquals("帮我", it.session.heard)
        it.hub.listener.sentence("帮我 review"); it.hub.listener.interim("this"); runCurrent()
        assertEquals("帮我 review this", it.session.heard)
        it.session.tap()
        assertTrue(it.session.transcribing); assertEquals(1, it.microphone.stops)
        assertFalse("finish" in it.hub.events)
        // What the microphone still held goes before the end.
        it.microphone.audio(ByteArray(2)); it.microphone.end(false)
        assertEquals(listOf("open", "audio 4", "audio 2", "finish"), it.hub.events)
        advanceTimeBy(3_000) // Longer than the phone's recognizer gets.
        assertTrue(it.session.active)
        it.hub.listener.sentence("this PR"); it.hub.listener.ended(); runCurrent()
        assertEquals(listOf("帮我 review this PR"), it.saved)
        assertFalse(it.session.active); assertFalse(it.session.transcribing)
        assertTrue(it.phones.isEmpty()); assertTrue(it.errors.isEmpty())
    }

    @Test fun withoutTheHubThePhoneListensAsBefore() = runTest {
        val it = setup(hub = false)
        it.session.tap()
        assertEquals(1, it.phones.single().starts); assertTrue(it.hub.events.isEmpty())
        it.phones.single().listener.partial("words"); it.session.tap()
        assertFalse(it.session.transcribing)
        advanceTimeBy(1_501)
        assertEquals(listOf("words"), it.saved)
    }

    @Test fun aHubThatFailsBeforeAWordHandsTheMicrophoneToThePhone() = runTest {
        val it = setup()
        it.session.hold()
        it.hub.listener.failed(); runCurrent()
        assertTrue("The microphone is still taken", it.phones.isEmpty()); assertEquals(1, it.microphone.stops)
        it.microphone.end(false); runCurrent()
        assertEquals(1, it.phones.single().starts); assertTrue(it.session.holding)
        it.phones.single().listener.partial("said again"); it.session.release(false)
        assertEquals(1, it.phones.single().stops); assertFalse(it.session.transcribing)
        it.phones.single().listener.result("said again")
        assertEquals(listOf("said again"), it.saved); assertTrue(it.errors.isEmpty())
    }

    @Test fun aHubThatFailsLaterKeepsItsWordsBeforeThePhones() = runTest {
        val it = setup()
        it.session.tap()
        it.hub.listener.sentence("first part"); it.hub.listener.failed(); it.microphone.end(false); runCurrent()
        assertTrue(it.session.listening); assertEquals(1, it.phones.single().starts)
        it.phones.single().listener.partial("second part"); it.session.tap(); it.phones.single().listener.result("second part")
        assertEquals(listOf("first part second part"), it.saved)
    }

    @Test fun aFailureAfterTheStopKeepsWhatWasHeardOrSaysNothingCame() = runTest {
        val words = setup()
        words.session.tap(); words.hub.listener.interim("half a"); runCurrent()
        words.session.tap(); words.microphone.end(false); words.hub.listener.failed(); runCurrent()
        assertEquals(listOf("half a"), words.saved); assertTrue(words.errors.isEmpty()); assertTrue(words.phones.isEmpty())

        val nothing = setup()
        nothing.session.tap(); nothing.session.tap(); nothing.microphone.end(false); nothing.hub.listener.failed(); runCurrent()
        assertTrue(nothing.saved.isEmpty()); assertEquals(listOf(false), nothing.errors)
    }

    @Test fun aHubThatNeverAnswersTheStopIsNotWaitedForForever() = runTest {
        val it = setup()
        it.session.tap(); it.session.tap(); it.microphone.end(false)
        advanceTimeBy(6_001)
        assertFalse(it.session.active); assertEquals(listOf(false), it.errors); assertEquals("cancel", it.hub.events.last())
    }

    @Test fun silenceIsNotAnError() = runTest {
        val it = setup()
        it.session.tap(); it.session.tap(); it.microphone.end(false); it.hub.listener.ended(); runCurrent()
        assertFalse(it.session.active); assertTrue(it.saved.isEmpty()); assertTrue(it.errors.isEmpty())
    }

    @Test fun cancellingDropsTheWordsAndTellsTheHub() = runTest {
        val it = setup()
        it.session.hold(); it.hub.listener.interim("never mind"); runCurrent()
        it.session.release(true)
        assertEquals("cancel", it.hub.events.last()); assertEquals(1, it.microphone.stops)
        it.hub.listener.sentence("late"); it.microphone.end(false); runCurrent()
        assertTrue(it.saved.isEmpty()); assertTrue(it.phones.isEmpty()); assertFalse(it.session.active)
    }

    @Test fun aBrokenMicrophoneFallsBackOrEndsWithAnError() = runTest {
        val it = setup()
        it.session.tap(); it.microphone.end(true); runCurrent()
        assertEquals("cancel", it.hub.events.last()); assertEquals(1, it.phones.single().starts)
        it.session.finish(false)

        val alone = setup(recognizer = false)
        alone.session.tap(); alone.hub.listener.sentence("kept"); alone.hub.listener.failed(); alone.microphone.end(false); runCurrent()
        assertEquals(listOf("kept"), alone.saved); assertEquals(listOf(false), alone.errors)
    }

    @Test fun dictationPausesPlaybackButNeverTakesTheAudioFromAMeetingOrACall() {
        val broker = AudioBroker.withoutSystem()
        var lost = 0
        val _ = broker.request("player", AudioUse.Playback) { lost++ }
        val grant = broker.forDictation()
        assertNotNull(grant); assertEquals(1, lost)
        grant!!.release(); assertNull(broker.held)
        for (use in listOf(AudioUse.Recording, AudioUse.Conversation, AudioUse.Call)) {
            val other = broker.request("module", use) { lost++ }
            assertNull(broker.forDictation()); assertEquals("module" to use, broker.held)
            other!!.release()
        }
        assertEquals(1, lost)
    }
}
