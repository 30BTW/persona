package persona.spacepro.voice.kws

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File

class WakeWordKwsTest {
    @Test
    fun defaultWakePhrasesCompileAgainstBundledTokens() {
        val compiler = compiler()
        val result = compiler.compileBuiltInPhrases()

        assertTrue(result.errors.joinToString(separator = "\n") { it.message }, result.isSuccess)
        assertEquals(ChineseWakePhraseCompiler.DEFAULT_WAKE_PHRASES.size, result.phrases.size)

        val keywords = result.requireKeywordsText()
        assertTrue(keywords.contains("@你好派森"))
        assertTrue(keywords.contains("@小派小派"))
        assertTrue(keywords.contains("@小P"))
        assertTrue(keywords.contains("@你好助手"))
        assertTrue(keywords.contains("@小派"))
        assertTrue(keywords.contains("@Hey_Persona"))
        assertTrue(keywords.lineSequence().filter(String::isNotBlank).all { line ->
            line.contains(Regex(" :1\\.50 #0\\.25 @"))
        })
    }

    @Test
    fun numberedSyllablesAndExplicitInitialFinalTokensProduceTheSameLine() {
        val compiler = compiler()

        val tokensForm = compiler.compilePhrase("小派", pronunciation = "x iao3 p ai4")
        val syllablesForm = compiler.compilePhrase("小派", pronunciation = "xiao3 pai4")

        assertTrue(tokensForm.errors.joinToString { it.message }, tokensForm.isSuccess)
        assertTrue(syllablesForm.errors.joinToString { it.message }, syllablesForm.isSuccess)
        assertEquals(
            tokensForm.phrases.single().tokens,
            syllablesForm.phrases.single().tokens,
        )
        assertTrue(tokensForm.phrases.single().line.endsWith("@小派"))
    }

    @Test
    fun lowercaseInitialBeatsUppercaseLetterTokenInBundledVocabulary() {
        val compiler = compiler()
        val result = compiler.compilePhrase("助理")

        assertTrue(result.errors.joinToString { it.message }, result.isSuccess)
        val tokens = result.phrases.single().tokens
        assertEquals(listOf("zh", "ù", "l", "ǐ"), tokens)
    }

    @Test
    fun unknownPinyinTokenAndUnmappedCharacterAreStructuredFailures() {
        val compiler = compiler()

        val badPinyin = compiler.compilePhrase("测试", pronunciation = "x iao3 zz9")
        assertFalse(badPinyin.isSuccess)
        assertNull(badPinyin.keywordsText)
        assertTrue(
            badPinyin.errors.any {
                it.reason == WakePhraseCompileFailureReason.UNKNOWN_PINYIN_TOKEN &&
                    it.token == "zz9"
            },
        )

        val badCharacter = compiler.compilePhrase("龘")
        assertFalse(badCharacter.isSuccess)
        assertNull(badCharacter.keywordsText)
        assertTrue(
            badCharacter.errors.any {
                it.reason == WakePhraseCompileFailureReason.UNKNOWN_CHARACTER &&
                    it.position == 0
            },
        )
    }

    @Test
    fun invalidPerPhraseScoresRejectTheWholeFile() {
        val compiler = compiler()

        val badThreshold = compiler.compilePhrase(
            display = "小派",
            triggerThreshold = 1.5f,
        )
        assertFalse(badThreshold.isSuccess)
        assertTrue(
            badThreshold.errors.any {
                it.reason == WakePhraseCompileFailureReason.INVALID_TRIGGER_THRESHOLD
            },
        )

        val badBoost = compiler.compilePhrase(display = "小派", boostScore = 0f)
        assertFalse(badBoost.isSuccess)
        assertTrue(
            badBoost.errors.any { it.reason == WakePhraseCompileFailureReason.INVALID_BOOST_SCORE },
        )
    }

    @Test
    fun cooldownGateAcceptsAtBoundaryAndCanBeReset() {
        val gate = WakeWordCooldownGate(cooldownMs = 1_500L)

        assertTrue(gate.tryAccept(nowMs = 10_000L))
        assertFalse(gate.tryAccept(nowMs = 10_000L))
        assertFalse(gate.tryAccept(nowMs = 11_499L))
        assertTrue(gate.tryAccept(nowMs = 11_500L))

        gate.reset()
        assertTrue(gate.tryAccept(nowMs = 11_500L))
    }

    @Test
    fun activeCapturePausesAreCountedAndResumeOnlyAfterTheLastLease() {
        val stateMachine = WakeWordCaptureStateMachine()
        assertTrue(stateMachine.start(canListen = true))
        assertEquals(WakeWordCaptureState.LISTENING, stateMachine.state)

        assertTrue(stateMachine.pauseForActiveCapture())
        assertTrue(stateMachine.pauseForActiveCapture())
        assertEquals(2, stateMachine.activeCapturePauseCount)
        assertEquals(WakeWordCaptureState.PAUSED_FOR_ACTIVE_CAPTURE, stateMachine.state)

        assertFalse(stateMachine.resumeAfterActiveCapture(canListen = true))
        assertEquals(WakeWordCaptureState.PAUSED_FOR_ACTIVE_CAPTURE, stateMachine.state)
        assertTrue(stateMachine.resumeAfterActiveCapture(canListen = true))
        assertEquals(WakeWordCaptureState.LISTENING, stateMachine.state)
    }

    @Test
    fun resumeDoesNotStartWhenListeningIsNoLongerAllowed() {
        val stateMachine = WakeWordCaptureStateMachine()
        assertTrue(stateMachine.start(canListen = true))
        assertTrue(stateMachine.pauseForActiveCapture())

        assertFalse(stateMachine.resumeAfterActiveCapture(canListen = false))
        assertEquals(WakeWordCaptureState.STOPPED, stateMachine.state)
        assertFalse(stateMachine.isListening)
    }

    @Test
    fun pauseWhileIdleDoesNotAutoStartOnResume() {
        val stateMachine = WakeWordCaptureStateMachine()

        stateMachine.pauseForActiveCapture()
        assertFalse(stateMachine.resumeAfterActiveCapture(canListen = true))
        assertEquals(WakeWordCaptureState.STOPPED, stateMachine.state)
    }

    @Test
    fun losingCanListenStopsTheCurrentAttemptWithoutAutoRestart() {
        val stateMachine = WakeWordCaptureStateMachine()
        assertTrue(stateMachine.start(canListen = true))

        assertTrue(stateMachine.onCanListenChanged(canListen = false))
        assertEquals(WakeWordCaptureState.STOPPED, stateMachine.state)
        assertFalse(stateMachine.onCanListenChanged(canListen = false))
    }

    @Test
    fun clientSilenceIsStickyAndOnlyExplicitRetryClearsTheFuse() {
        val stateMachine = WakeWordCaptureStateMachine()
        assertTrue(stateMachine.start(canListen = true))

        assertTrue(stateMachine.onClientSilenced())
        assertFalse(stateMachine.onClientSilenced())
        assertEquals(WakeWordCaptureState.SILENCED, stateMachine.state)
        assertTrue(stateMachine.silenceFuseTripped)

        assertFalse(stateMachine.start(canListen = true))
        assertEquals(WakeWordCaptureState.SILENCED, stateMachine.state)

        assertTrue(stateMachine.retryAfterSilence(canListen = true))
        assertEquals(WakeWordCaptureState.LISTENING, stateMachine.state)
        assertFalse(stateMachine.silenceFuseTripped)
    }

    @Test
    fun closeIsTerminal() {
        val stateMachine = WakeWordCaptureStateMachine()
        assertTrue(stateMachine.start(canListen = true))
        stateMachine.close()

        assertEquals(WakeWordCaptureState.CLOSED, stateMachine.state)
        assertFalse(stateMachine.pauseForActiveCapture())
        assertFalse(stateMachine.resumeAfterActiveCapture(canListen = true))
        assertFalse(stateMachine.start(canListen = true))
    }

    private fun compiler(): ChineseWakePhraseCompiler =
        ChineseWakePhraseCompiler(readTokensText())

    private fun readTokensText(): String {
        val relativeModelDir = "src/main/assets/kws/wenetspeech-3.3m"
        var directory: File? = File(System.getProperty("user.dir") ?: ".").canonicalFile
        while (directory != null) {
            val direct = File(directory, "$relativeModelDir/tokens.txt")
            val fromRepoRoot = File(
                directory,
                "android/spacepro/$relativeModelDir/tokens.txt",
            )
            val tokens = when {
                direct.isFile -> direct
                fromRepoRoot.isFile -> fromRepoRoot
                else -> null
            }
            if (tokens != null) return tokens.readText()
            directory = directory.parentFile
        }
        val stream = javaClass.classLoader?.getResourceAsStream("kws/wenetspeech-3.3m/tokens.txt")
            ?: error(
                "Could not locate $relativeModelDir/tokens.txt or test resource kws/wenetspeech-3.3m/tokens.txt from " +
                    System.getProperty("user.dir"),
            )
        return stream.bufferedReader().use { it.readText() }
    }
}
