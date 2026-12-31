package persona.feature.chat

import android.view.accessibility.AccessibilityManager
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.input.pointer.PointerEventPass
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.onGloballyPositioned
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.onClick
import androidx.compose.ui.semantics.semantics
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.currentStateAsState
import kotlinx.coroutines.delay
import persona.core.designsystem.JDialog

/**
 * Holds a question's cancellation control briefly after it is laid out and after the app resumes. A card settling into
 * the footer must not consume a touch aimed at the previous layout and turn it into an answer the owner never chose.
 * Recomposition and a refreshed request with the same id keep the current window. A key press and a screen reader's double
 * tap keep their direct path, and the control's appearance and enabled state never change.
 *
 * Any other press through accessibility may be nobody's: services that dismiss start-up ads press whatever reads "Skip" as
 * soon as it shows, with no touch to hold back (#50669). It is ignored while the card settles and only [asking] after that.
 */
@Stable
internal class QuestionCancellationTapGuard(private val exploringByTouch: () -> Boolean) {
    var placed by mutableStateOf(false)
        private set
    var armed by mutableStateOf(false)
        private set
    /** The owner is asked whether the press was theirs; nothing is sent until they say so. */
    var asking by mutableStateOf(false)
        private set

    fun onPlaced() { placed = true }
    fun updateArmed(value: Boolean) { armed = value }

    /** Whether a press through accessibility cancels right away. */
    fun pressedByService(): Boolean = exploringByTouch().also { if (!it && armed) asking = true }
    fun answered() { asking = false }
}

@Composable
internal fun rememberQuestionCancellationTapGuard(requestId: String): QuestionCancellationTapGuard {
    val accessibility = LocalContext.current.getSystemService(AccessibilityManager::class.java)
    val guard = remember(requestId) { QuestionCancellationTapGuard { accessibility?.isTouchExplorationEnabled == true } }
    val lifecycleState by LocalLifecycleOwner.current.lifecycle.currentStateAsState()
    LaunchedEffect(guard, guard.placed, lifecycleState) {
        guard.updateArmed(false)
        if (guard.placed && lifecycleState.isAtLeast(Lifecycle.State.RESUMED)) {
            delay(QUESTION_CANCELLATION_TAP_GUARD_MS)
            guard.updateArmed(true)
        }
    }
    return guard
}

/**
 * Asks about a press that came with no touch ([QuestionCancellationTapGuard.asking]), beside the control it guards. Once that
 * control is not [enabled] (answered, sending, expired) there is nothing left to ask, then or when it comes back.
 */
@Composable
internal fun QuestionCancellationConfirmation(guard: QuestionCancellationTapGuard, enabled: Boolean, question: String, onCancel: () -> Unit) {
    SideEffect { if (!enabled) guard.answered() }
    if (enabled && guard.asking) JDialog(guard::answered, stringResource(R.string.chat_to_decide), question,
        confirm = stringResource(R.string.chat_question_close) to { guard.answered(); onCancel() }, destructive = true)
}

/**
 * Consume this control's touches at the parent pass while held, before its clickable modifier can accept them. [onCancel] is
 * the control's own click, which this modifier's click action stands in for when the press comes through accessibility. A
 * control that is not [enabled] gets no such action.
 */
internal fun Modifier.questionCancellationTapGuard(guard: QuestionCancellationTapGuard, enabled: Boolean, onCancel: () -> Unit): Modifier =
    onGloballyPositioned { guard.onPlaced() }.pointerInput(guard) {
        awaitPointerEventScope {
            while (true) {
                val event = awaitPointerEvent(PointerEventPass.Initial)
                if (!guard.armed) event.changes.forEach { it.consume() }
            }
        }
    }.then(if (!enabled) Modifier else Modifier.semantics {
        val cancel = { if (guard.pressedByService()) onCancel(); true }
        onClick(action = cancel)
    })

private const val QUESTION_CANCELLATION_TAP_GUARD_MS = 450L
