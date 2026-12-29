package persona.spacepro.voice

import android.content.Context
import android.content.ContextWrapper
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.spacepro.R
import persona.spacepro.state.VoiceCaptureStatus
import persona.spacepro.state.VoiceEngineSource
import persona.spacepro.state.VoiceMeterFrame
import persona.spacepro.state.VoiceOrbState

class VoiceV2FixesTest {
    @Test
    fun vadStopsWithNoSpeechAfterTheInitialTimeout() {
        val vad = EndOfSpeechVad(VoiceRmsMath.SPEECH_THRESHOLD)
        for (t in 0L until 5_000L step 100L) {
            // A sub-threshold blip is not speech onset and must not reset the initial timeout.
            val rms = if (t == 2_000L) 0.05f else 0f
            assertEquals("t=$t", EndOfSpeechDecision.Continue, vad.onFrame(rms, t))
        }
        assertEquals(EndOfSpeechDecision.StopNoSpeech, vad.onFrame(0f, 5_000L))
    }

    @Test
    fun vadWaitsForSpeechThenStopsAfterTrailingSilence() {
        val vad = EndOfSpeechVad(VoiceRmsMath.SPEECH_THRESHOLD)
        assertEquals(EndOfSpeechDecision.Continue, vad.onFrame(0.30f, 0L))
        assertEquals(EndOfSpeechDecision.Continue, vad.onFrame(0.42f, 1_000L))
        assertEquals(EndOfSpeechDecision.Continue, vad.onFrame(0.02f, 2_399L))
        assertEquals(EndOfSpeechDecision.StopAndSend, vad.onFrame(0.02f, 2_400L))
        // Terminal decisions stay sticky.
        assertEquals(EndOfSpeechDecision.StopAndSend, vad.onFrame(0.30f, 2_500L))
    }

    @Test
    fun vadDoesNotStopWhileSpeechContinues() {
        val vad = EndOfSpeechVad(VoiceRmsMath.SPEECH_THRESHOLD)
        var now = 0L
        while (now < 6_000L) {
            assertEquals("t=$now", EndOfSpeechDecision.Continue, vad.onFrame(0.25f, now))
            now += 20L
        }
        assertEquals(EndOfSpeechDecision.Continue, vad.onFrame(0.01f, 6_000L))
        assertEquals(EndOfSpeechDecision.StopAndSend, vad.onFrame(0.01f, 7_400L))
    }

    @Test
    fun vadCapsCaptureAtMaxDurationForSpeechAndSilence() {
        val speaking = EndOfSpeechVad(VoiceRmsMath.SPEECH_THRESHOLD)
        var now = 0L
        while (now < 20_000L) {
            assertEquals("t=$now", EndOfSpeechDecision.Continue, speaking.onFrame(0.30f, now))
            now += 20L
        }
        assertEquals(EndOfSpeechDecision.StopAndSend, speaking.onFrame(0.30f, 20_000L))

        val silent = EndOfSpeechVad(
            speechRmsThreshold = VoiceRmsMath.SPEECH_THRESHOLD,
            initialNoSpeechTimeoutMs = 30_000L,
            maxDurationMs = 20_000L,
        )
        assertEquals(EndOfSpeechDecision.Continue, silent.onFrame(0f, 0L))
        assertEquals(EndOfSpeechDecision.Continue, silent.onFrame(0f, 19_980L))
        assertEquals(EndOfSpeechDecision.StopNoSpeech, silent.onFrame(0f, 20_000L))
    }

    @Test
    fun vadHonorsCustomThresholdsAndNonFiniteRms() {
        val vad = EndOfSpeechVad(
            speechRmsThreshold = 0.30f,
            trailingSilenceMs = 600L,
            initialNoSpeechTimeoutMs = 1_000L,
            maxDurationMs = 10_000L,
        )
        assertEquals(EndOfSpeechDecision.Continue, vad.onFrame(Float.NaN, 0L))
        assertEquals(EndOfSpeechDecision.Continue, vad.onFrame(0.29f, 200L))
        assertEquals(EndOfSpeechDecision.Continue, vad.onFrame(0.31f, 500L))
        assertEquals(EndOfSpeechDecision.Continue, vad.onFrame(0.0f, 1_099L))
        assertEquals(EndOfSpeechDecision.StopAndSend, vad.onFrame(0.0f, 1_100L))
    }

    @Test
    fun deviceRecognizerUnavailableMapsToItsOwnGuidanceString() {
        assertEquals(
            R.string.spacepro_voice_error_device_recognizer_unavailable,
            voiceErrorTextRes(DEVICE_RECOGNIZER_UNAVAILABLE),
        )
        assertNotEquals(
            R.string.spacepro_voice_error_generic,
            voiceErrorTextRes(DEVICE_RECOGNIZER_UNAVAILABLE),
        )
        assertNotEquals(
            voiceErrorTextRes(DEVICE_RECOGNIZER_UNAVAILABLE),
            voiceErrorTextRes("mic_blocked_occupied"),
        )
    }

    @Test
    fun fallbackWithoutConfiguredHubReportsDeviceRecognizerUnavailable() = runTest {
        var latest = VoiceOrbState()
        val meter = mutableListOf<VoiceMeterFrame>()
        val engine = SpaceProVoiceEngine(
            scope = this,
            onStateChanged = { latest = it },
            onAutoSendTranscript = {},
            onMeterChanged = { meter += it },
            hubDictationProvider = { null },
            audioFocusBridge = object : VoiceAudioFocusBridge {
                override fun requestDuckingVoiceFocus(context: Context, onFocusLost: () -> Unit): Any = "tok"
                override fun abandonFocus(context: Context, token: Any) = Unit
                override fun detectPrimaryInputRoute(context: Context): String = "built_in_mic"
            },
        )
        engine.seedListeningStateForTest(
            state = VoiceOrbState(
                status = VoiceCaptureStatus.Listening,
                isListening = true,
                speechRecognizerAvailable = true,
                engineSource = VoiceEngineSource.DeviceRecognizer,
            ),
            captureToken = 7L,
        )
        engine.enterMicOnlyFallbackForTest(ContextWrapper(null))

        assertEquals(VoiceCaptureStatus.Error, latest.status)
        assertFalse(latest.isListening)
        assertEquals(DEVICE_RECOGNIZER_UNAVAILABLE, latest.errorMessage)
        assertEquals(VoiceEngineSource.None, latest.engineSource)
        assertEquals(7L, latest.captureToken)
        assertEquals(VoiceMeterFrame.Silent, meter.last())
    }

    @Test
    fun startKeepsSourceCompatibilityAndAcceptsHandsFreeAutoStop() = runTest {
        val engine = SpaceProVoiceEngine(
            scope = this,
            onStateChanged = {},
            onAutoSendTranscript = {},
            audioFocusBridge = object : VoiceAudioFocusBridge {
                override fun requestDuckingVoiceFocus(context: Context, onFocusLost: () -> Unit): Any = "tok"
                override fun abandonFocus(context: Context, token: Any) = Unit
                override fun detectPrimaryInputRoute(context: Context): String = "built_in_mic"
            },
        )
        val context = ContextWrapper(null)
        // isStillValid = false returns before touching Android services or the microphone.
        engine.start(context = context, languageTag = "zh-CN", isStillValid = { false })
        engine.start(
            context = context,
            languageTag = "zh-CN",
            captureToken = 1L,
            isStillValid = { false },
            handsFreeAutoStop = true,
        )

        val startWithBoolean = SpaceProVoiceEngine::class.java.methods.firstOrNull { method ->
            method.name == "start" && method.parameterCount == 6
        }
        assertTrue("expected start() to accept handsFreeAutoStop: Boolean", startWithBoolean != null)
        assertTrue(startWithBoolean!!.parameterTypes[5] == Boolean::class.javaPrimitiveType)
    }
}
