package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.delay

/** Minimal translucent voice command bar: 480 x 120 dp, sends on speech end, collapses 4 s after the reply. */
const val SPATIAL_COMMAND_BAR_WIDTH_DP = 480
const val SPATIAL_COMMAND_BAR_HEIGHT_DP = 120
const val SPATIAL_COMMAND_BAR_AUTO_COLLAPSE_MS = 4_000L
const val SPATIAL_UNDO_WINDOW_MS = 3_000L

enum class SpatialCommandBarPhase { Hidden, Listening, Sending, Result }

data class SpatialCommandBarState(
    val visible: Boolean = false,
    val transcript: String = "",
    val reply: String = "",
    val phase: SpatialCommandBarPhase = SpatialCommandBarPhase.Hidden,
    val undoText: String? = null,
    val undoDeadlineMs: Long? = null,
    val collapseDeadlineMs: Long? = null,
)

/**
 * Pure state machine for the minimal command bar:
 * - [begin] shows the bar and starts listening; [finishSpeech] sends immediately when speech ends (no manual Send);
 * - [showResult] displays the one-line reply and arms the 3 s undo strip and the 4 s auto-collapse;
 * - [undo] only works inside the 3 s window; [tick] expires the undo strip at 3 s and hides the bar at 4 s;
 * - [expand] hands off to the full Agent window (long reports / history never grow this bar).
 */
class SpatialCommandBarController(
    private val onSend: (String) -> Unit = {},
    private val onUndo: (String) -> Unit = {},
    private val onExpand: () -> Unit = {},
) {
    var state: SpatialCommandBarState = SpatialCommandBarState()
        private set

    fun begin(nowMs: Long) {
        state = SpatialCommandBarState(
            visible = true,
            phase = SpatialCommandBarPhase.Listening,
            collapseDeadlineMs = null,
        )
    }

    fun updateTranscript(text: String) {
        if (!state.visible || state.phase != SpatialCommandBarPhase.Listening) return
        state = state.copy(transcript = text)
    }

    /** Speech ended: submit the trimmed transcript right away; blank speech just closes the bar. */
    fun finishSpeech(nowMs: Long): Boolean {
        if (!state.visible || state.phase != SpatialCommandBarPhase.Listening) return false
        val text = state.transcript.trim()
        if (text.isEmpty()) {
            state = SpatialCommandBarState()
            return false
        }
        state = state.copy(
            transcript = text,
            phase = SpatialCommandBarPhase.Sending,
            collapseDeadlineMs = nowMs + SPATIAL_COMMAND_BAR_AUTO_COLLAPSE_MS,
        )
        onSend(text)
        return true
    }

    fun showResult(
        reply: String,
        nowMs: Long,
        undoable: Boolean = false,
        undoText: String? = null,
    ) {
        val deadline = nowMs + SPATIAL_COMMAND_BAR_AUTO_COLLAPSE_MS
        state = state.copy(
            visible = true,
            phase = SpatialCommandBarPhase.Result,
            reply = reply,
            undoText = if (undoable) (undoText ?: reply) else null,
            undoDeadlineMs = if (undoable) nowMs + SPATIAL_UNDO_WINDOW_MS else null,
            collapseDeadlineMs = deadline,
        )
    }

    /** Undoes the just-sent reversible command only while the 3 s window is open. */
    fun undo(nowMs: Long): Boolean {
        val deadline = state.undoDeadlineMs ?: return false
        if (nowMs > deadline) return false
        val text = state.undoText ?: return false
        state = state.copy(undoText = null, undoDeadlineMs = null, phase = SpatialCommandBarPhase.Result, reply = "")
        onUndo(text)
        return true
    }

    fun expand() {
        onExpand()
    }

    fun dismiss() {
        state = SpatialCommandBarState()
    }

    fun tick(nowMs: Long): SpatialCommandBarState {
        var next = state
        val undoDeadline = next.undoDeadlineMs
        if (undoDeadline != null && nowMs >= undoDeadline) {
            next = next.copy(undoText = null, undoDeadlineMs = null)
        }
        val collapseDeadline = next.collapseDeadlineMs
        if (next.visible && next.phase != SpatialCommandBarPhase.Listening &&
            collapseDeadline != null && nowMs >= collapseDeadline
        ) {
            next = SpatialCommandBarState()
        }
        state = next
        return next
    }
}

/**
 * Minimal translucent command bar (480 x 120 dp) shown in front of the user when voice is invoked. Displays only the
 * recognised text, one-line reply and undo / expand controls; [onAutoCollapse] fires 4 s after the reply.
 */
@Composable
fun SpatialCommandBar(
    state: SpatialCommandBarState,
    onExpand: () -> Unit,
    onUndo: () -> Unit,
    modifier: Modifier = Modifier,
    onAutoCollapse: () -> Unit = {},
    phaseLabel: String = "",
    expandLabel: String = "Expand",
    undoLabel: String = "Undo",
) {
    if (!state.visible) return
    val palette = LocalSpatialPalette.current
    LaunchedEffect(state.visible, state.phase, state.collapseDeadlineMs) {
        val deadline = state.collapseDeadlineMs
        if (state.phase != SpatialCommandBarPhase.Listening && deadline != null) {
            val remaining = (deadline - System.currentTimeMillis()).coerceAtLeast(0L)
            delay(remaining)
            onAutoCollapse()
        }
    }
    Column(
        modifier = modifier
            .width(SPATIAL_COMMAND_BAR_WIDTH_DP.dp)
            .height(SPATIAL_COMMAND_BAR_HEIGHT_DP.dp)
            .clip(RoundedCornerShape(24.dp))
            .background(palette.floatingGlass.copy(alpha = 0.82f))
            .padding(horizontal = 20.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = if (state.reply.isNotEmpty()) state.reply else state.transcript,
            style = spatialSubtitleStyle(),
            color = palette.primaryInk,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.fillMaxWidth(),
        )
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Text(
                text = phaseLabel,
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                maxLines = 1,
            )
            Spacer(Modifier.weight(1f))
            if (state.undoText != null) {
                Text(
                    text = undoLabel,
                    style = spatialBodyStyle(),
                    color = palette.accentFill,
                    maxLines = 1,
                    modifier = Modifier.clickable(role = Role.Button, onClick = onUndo),
                )
            }
            Text(
                text = expandLabel,
                style = spatialBodyStyle(),
                color = palette.strongAccentInk,
                maxLines = 1,
                modifier = Modifier.clickable(role = Role.Button, onClick = onExpand),
            )
        }
    }
}
