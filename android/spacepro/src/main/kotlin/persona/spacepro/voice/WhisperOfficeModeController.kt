package persona.spacepro.voice

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * The caller must supply the action level from an exact command/action registration. This
 * controller deliberately has no substring intent matcher: a transcript is data, not authority
 * to approve or send externally.
 */
enum class OfficeActionLevel {
    /** A registered local action that can run immediately for the ~390 ms feedback target. */
    LOCAL_REVERSIBLE,

    /** A reversible assistant instruction that waits in the three-second undo window. */
    L1_REVERSIBLE,

    /** An approval, external message, or any other gesture-confirmed action. */
    L2_GESTURE_ONLY,
}

enum class OfficeBlockReason {
    MEETING_ACTIVE,
    MAC_MEETING_ACTIVE,
    L2_REQUIRES_GESTURE,
}

data class OfficeCommand(
    val text: String,
    val level: OfficeActionLevel,
)

sealed interface OfficeState {
    data object Idle : OfficeState
    data class Holding(val startedAtMs: Long) : OfficeState
    data object Recognizing : OfficeState

    data class PendingUndo(
        val commandId: Long,
        val command: OfficeCommand,
        val createdAtMs: Long,
        val sendAtMs: Long,
    ) : OfficeState

    data class Sent(
        val commandId: Long,
        val command: OfficeCommand,
        val sentAtMs: Long,
    ) : OfficeState

    data class Cancelled(val commandId: Long? = null) : OfficeState

    data class Blocked(
        val text: String,
        val reason: OfficeBlockReason,
    ) : OfficeState
}

/**
 * Push-to-talk state machine for quiet office use.
 *
 * Hold starts only after an explicit anchor/key press. Release moves to recognition and never
 * uses VAD endpointing. Local reversible actions execute immediately; L1 instructions wait for
 * exactly 3,000 ms and can be undone once; L2 is hard-blocked and cannot be dispatched by a timer.
 *
 * Time is injected so the countdown boundary and cancellation behavior are deterministic in JVM
 * tests. The host calls [dispatchDue] at the deadline (or periodically while the undo bar shows).
 */
class WhisperOfficeModeController(
    private val clock: () -> Long = { System.nanoTime() / NANOS_PER_MILLI },
    private val onSend: (OfficeCommand) -> Unit = {},
) {
    private val lock = Any()
    private val _state = MutableStateFlow<OfficeState>(OfficeState.Idle)
    val state: StateFlow<OfficeState> = _state.asStateFlow()

    private var nextCommandId = 1L
    private var gestureOnly = false
    private var gestureBlockReason = OfficeBlockReason.MEETING_ACTIVE

    val undoWindowMs: Long get() = UNDO_WINDOW_MS

    fun isGestureOnly(): Boolean = synchronized(lock) { gestureOnly }

    /** Mac/headset meeting reporting fails closed for new hold-to-talk sessions. */
    fun setGestureOnly(
        enabled: Boolean,
        reason: OfficeBlockReason = OfficeBlockReason.MEETING_ACTIVE,
    ): Boolean {
        var cancelled = false
        synchronized(lock) {
            gestureOnly = enabled
            if (enabled) gestureBlockReason = reason
            if (enabled && (_state.value is OfficeState.Holding || _state.value is OfficeState.Recognizing)) {
                _state.value = OfficeState.Blocked(
                    text = "",
                    reason = reason,
                )
                cancelled = true
            }
        }
        return cancelled
    }

    fun beginHold(nowMs: Long = clock()): Boolean = synchronized(lock) {
        if (gestureOnly) {
            _state.value = OfficeState.Blocked("", gestureBlockReason)
            return@synchronized false
        }
        when (_state.value) {
            is OfficeState.Holding,
            OfficeState.Recognizing,
            is OfficeState.PendingUndo,
            -> false

            OfficeState.Idle,
            is OfficeState.Sent,
            is OfficeState.Cancelled,
            is OfficeState.Blocked,
            -> {
                _state.value = OfficeState.Holding(nowMs)
                true
            }
        }
    }

    /** Release ends capture immediately; there is no silence/VAD waiting path. */
    fun releaseHold(): Boolean = synchronized(lock) {
        if (_state.value !is OfficeState.Holding) return@synchronized false
        _state.value = OfficeState.Recognizing
        true
    }

    fun cancelHold(): Boolean = synchronized(lock) {
        when (_state.value) {
            is OfficeState.Holding,
            OfficeState.Recognizing,
            -> {
                _state.value = OfficeState.Cancelled()
                true
            }

            else -> false
        }
    }

    /**
     * Supplies the exact command produced after release and recognition. Blank text never sends.
     * L2 is intercepted here even if the caller erroneously asks to send it later.
     */
    fun onFinalCommand(command: OfficeCommand, nowMs: Long = clock()): OfficeState {
        var toSend: OfficeCommand? = null
        var nextState: OfficeState
        synchronized(lock) {
            if (_state.value !is OfficeState.Recognizing) return _state.value
            if (command.text.isBlank()) {
                nextState = OfficeState.Cancelled()
                _state.value = nextState
                return nextState
            }
            when (command.level) {
                OfficeActionLevel.L2_GESTURE_ONLY -> {
                    nextState = OfficeState.Blocked(
                        text = command.text,
                        reason = OfficeBlockReason.L2_REQUIRES_GESTURE,
                    )
                }

                OfficeActionLevel.L1_REVERSIBLE -> {
                    val id = nextCommandId++
                    nextState = OfficeState.PendingUndo(
                        commandId = id,
                        command = command,
                        createdAtMs = nowMs,
                        sendAtMs = nowMs + UNDO_WINDOW_MS,
                    )
                }

                OfficeActionLevel.LOCAL_REVERSIBLE -> {
                    val id = nextCommandId++
                    nextState = OfficeState.Sent(
                        commandId = id,
                        command = command,
                        sentAtMs = nowMs,
                    )
                    toSend = command
                }
            }
            _state.value = nextState
        }
        toSend?.let(onSend)
        return nextState
    }

    /** Returns the still-pending command while inside the undo window, without sending it. */
    fun pendingCommand(): OfficeCommand? = synchronized(lock) {
        (_state.value as? OfficeState.PendingUndo)?.command
    }

    fun remainingUndoMs(nowMs: Long = clock()): Long = synchronized(lock) {
        val pending = _state.value as? OfficeState.PendingUndo ?: return@synchronized 0L
        (pending.sendAtMs - nowMs).coerceAtLeast(0L)
    }

    /** Cancels before dispatch. Once dispatched, undo returns false. */
    fun undoPending(): OfficeCommand? = synchronized(lock) {
        val pending = _state.value as? OfficeState.PendingUndo ?: return@synchronized null
        _state.value = OfficeState.Cancelled(pending.commandId)
        pending.command
    }

    /**
     * Dispatches at now >= sendAtMs. Exactly one call can dispatch a given command. At 2,999 ms
     * it remains cancellable; at exactly 3,000 ms it is due.
     */
    fun dispatchDue(nowMs: Long = clock()): OfficeCommand? {
        var toSend: OfficeCommand? = null
        synchronized(lock) {
            val pending = _state.value as? OfficeState.PendingUndo ?: return null
            if (nowMs < pending.sendAtMs) return null
            _state.value = OfficeState.Sent(
                commandId = pending.commandId,
                command = pending.command,
                sentAtMs = nowMs,
            )
            toSend = pending.command
        }
        toSend?.let(onSend)
        return toSend
    }

    fun dismissBlocked() = synchronized(lock) {
        if (_state.value is OfficeState.Blocked) _state.value = OfficeState.Idle
    }

    fun currentState(): OfficeState = _state.value

    private companion object {
        const val UNDO_WINDOW_MS = 3_000L
        const val NANOS_PER_MILLI = 1_000_000L
    }
}
