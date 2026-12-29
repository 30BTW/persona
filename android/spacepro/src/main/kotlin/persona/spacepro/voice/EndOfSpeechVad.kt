package persona.spacepro.voice

/** Decision returned by [EndOfSpeechVad] after each audio frame. */
enum class EndOfSpeechDecision {
    /** Keep recording. */
    Continue,

    /** Speech was heard and has been followed by enough trailing silence, or the capture hit its duration cap. */
    StopAndSend,

    /** No speech arrived before the initial timeout, or the capture hit its duration cap without any speech. */
    StopNoSpeech,
}

/**
 * Pure Kotlin end-of-speech detector for hands-free capture, where the user has no hold/release gesture to end the
 * recording.
 *
 * Feed it one normalized RMS level and its monotonic timestamp per audio frame. The first frame establishes the origin.
 * The state machine:
 * - waits for speech onset (`rms >= speechRmsThreshold`);
 * - returns [EndOfSpeechDecision.StopAndSend] once speech has occurred and was followed by [trailingSilenceMs] of
 *   silence;
 * - returns [EndOfSpeechDecision.StopNoSpeech] when no speech starts within [initialNoSpeechTimeoutMs];
 * - caps every capture at [maxDurationMs] so a noisy room cannot record forever.
 *
 * Once a terminal decision is returned, later frames repeat it so callers cannot miss the transition.
 */
class EndOfSpeechVad(
    private val speechRmsThreshold: Float,
    private val trailingSilenceMs: Long = DEFAULT_TRAILING_SILENCE_MS,
    private val initialNoSpeechTimeoutMs: Long = DEFAULT_INITIAL_NO_SPEECH_TIMEOUT_MS,
    private val maxDurationMs: Long = DEFAULT_MAX_DURATION_MS,
) {
    private var startedAtMs: Long = 0L
    private var hasStarted: Boolean = false
    private var lastSpeechAtMs: Long = 0L
    private var speechStarted: Boolean = false
    private var terminalDecision: EndOfSpeechDecision? = null

    fun onFrame(rms: Float, nowMs: Long): EndOfSpeechDecision {
        terminalDecision?.let { return it }
        if (!hasStarted) {
            hasStarted = true
            startedAtMs = nowMs
        }
        val elapsedMs = (nowMs - startedAtMs).coerceAtLeast(0L)
        val isSpeech = rms.isFinite() && rms >= speechRmsThreshold
        if (isSpeech) {
            speechStarted = true
            lastSpeechAtMs = nowMs
        }

        if (elapsedMs >= maxDurationMs) {
            return finish(if (speechStarted) EndOfSpeechDecision.StopAndSend else EndOfSpeechDecision.StopNoSpeech)
        }
        if (speechStarted) {
            val silentForMs = (nowMs - lastSpeechAtMs).coerceAtLeast(0L)
            if (!isSpeech && silentForMs >= trailingSilenceMs) {
                return finish(EndOfSpeechDecision.StopAndSend)
            }
        } else if (elapsedMs >= initialNoSpeechTimeoutMs) {
            return finish(EndOfSpeechDecision.StopNoSpeech)
        }
        return EndOfSpeechDecision.Continue
    }

    private fun finish(decision: EndOfSpeechDecision): EndOfSpeechDecision {
        terminalDecision = decision
        return decision
    }

    companion object {
        const val DEFAULT_TRAILING_SILENCE_MS: Long = 1_400L
        const val DEFAULT_INITIAL_NO_SPEECH_TIMEOUT_MS: Long = 5_000L
        const val DEFAULT_MAX_DURATION_MS: Long = 20_000L
    }
}
