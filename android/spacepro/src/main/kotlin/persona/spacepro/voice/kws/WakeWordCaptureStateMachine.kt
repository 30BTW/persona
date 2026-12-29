package persona.spacepro.voice.kws

/** Observable lifecycle of wake-word capture. */
enum class WakeWordCaptureState {
    STOPPED,
    LISTENING,
    PAUSED_FOR_ACTIVE_CAPTURE,
    SILENCED,
    ERROR,
    CLOSED,
}

/**
 * Deterministic capture arbitration shared by the Android loop and JVM tests.
 *
 * System silence is a sticky fuse: [start] cannot clear it. The user or integration must call
 * [retryAfterSilence] explicitly. Losing foreground/recording permission only stops the current
 * attempt; it never starts a reconnect loop.
 */
class WakeWordCaptureStateMachine {
    @Volatile
    var state: WakeWordCaptureState = WakeWordCaptureState.STOPPED
        private set

    var activeCapturePauseCount: Int = 0
        private set

    var silenceFuseTripped: Boolean = false
        private set

    private var resumeAfterActiveCapture = false

    val isListening: Boolean get() = state == WakeWordCaptureState.LISTENING

    /** @return true when audio capture may be created. */
    fun start(canListen: Boolean): Boolean {
        if (state == WakeWordCaptureState.CLOSED || state == WakeWordCaptureState.SILENCED) {
            return false
        }
        if (!canListen) {
            state = WakeWordCaptureState.STOPPED
            resumeAfterActiveCapture = false
            return false
        }
        if (activeCapturePauseCount > 0) {
            resumeAfterActiveCapture = true
            state = WakeWordCaptureState.PAUSED_FOR_ACTIVE_CAPTURE
            return false
        }
        state = WakeWordCaptureState.LISTENING
        return true
    }

    /**
     * Adds one active-capture lease. Pauses are counted so overlapping dictation/PTT callers do
     * not resume wake capture while the other still owns the microphone.
     *
     * @return true when the current recorder must be stopped.
     */
    fun pauseForActiveCapture(): Boolean {
        if (state == WakeWordCaptureState.CLOSED || state == WakeWordCaptureState.SILENCED) {
            return false
        }
        activeCapturePauseCount++
        if (state == WakeWordCaptureState.LISTENING) {
            resumeAfterActiveCapture = true
            state = WakeWordCaptureState.PAUSED_FOR_ACTIVE_CAPTURE
            return true
        }
        if (state == WakeWordCaptureState.PAUSED_FOR_ACTIVE_CAPTURE) return true
        state = WakeWordCaptureState.PAUSED_FOR_ACTIVE_CAPTURE
        return false
    }

    /**
     * Releases one active-capture lease.
     *
     * @return true when wake capture may be recreated immediately. This happens only when the
     * pause interrupted an actively listening session and [canListen] is still true.
     */
    fun resumeAfterActiveCapture(canListen: Boolean): Boolean {
        if (activeCapturePauseCount > 0) activeCapturePauseCount--
        if (activeCapturePauseCount > 0) return false
        if (state == WakeWordCaptureState.CLOSED || state == WakeWordCaptureState.SILENCED) {
            resumeAfterActiveCapture = false
            return false
        }

        val shouldResume = resumeAfterActiveCapture
        resumeAfterActiveCapture = false
        if (!shouldResume) {
            if (state == WakeWordCaptureState.PAUSED_FOR_ACTIVE_CAPTURE) {
                state = WakeWordCaptureState.STOPPED
            }
            return false
        }
        if (!canListen) {
            state = WakeWordCaptureState.STOPPED
            return false
        }
        state = WakeWordCaptureState.LISTENING
        return true
    }

    /** @return true when the recorder must stop because the app is no longer allowed to listen. */
    fun onCanListenChanged(canListen: Boolean): Boolean {
        if (canListen || state != WakeWordCaptureState.LISTENING) return false
        state = WakeWordCaptureState.STOPPED
        resumeAfterActiveCapture = false
        return true
    }

    /** Trips the sticky client-silenced fuse. @return true on the first transition. */
    fun onClientSilenced(): Boolean {
        if (state == WakeWordCaptureState.CLOSED || state == WakeWordCaptureState.SILENCED) {
            return false
        }
        silenceFuseTripped = true
        resumeAfterActiveCapture = false
        state = WakeWordCaptureState.SILENCED
        return true
    }

    fun onCaptureError(): Boolean {
        if (state == WakeWordCaptureState.CLOSED ||
            state == WakeWordCaptureState.SILENCED ||
            state == WakeWordCaptureState.ERROR
        ) {
            return false
        }
        state = WakeWordCaptureState.ERROR
        resumeAfterActiveCapture = false
        return true
    }

    fun stop() {
        if (state == WakeWordCaptureState.CLOSED || state == WakeWordCaptureState.SILENCED) return
        state = WakeWordCaptureState.STOPPED
        resumeAfterActiveCapture = false
    }

    /** Explicit user/system retry after the explanation for client silencing was shown. */
    fun retryAfterSilence(canListen: Boolean): Boolean {
        if (!silenceFuseTripped || state == WakeWordCaptureState.CLOSED) return false
        silenceFuseTripped = false
        state = WakeWordCaptureState.STOPPED
        return start(canListen)
    }

    fun close() {
        state = WakeWordCaptureState.CLOSED
        activeCapturePauseCount = 0
        resumeAfterActiveCapture = false
    }
}
