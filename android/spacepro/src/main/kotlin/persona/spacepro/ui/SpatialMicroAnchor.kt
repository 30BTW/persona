package persona.spacepro.ui

import android.os.SystemClock
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.delay
import persona.spacepro.state.MicroAnchorAgentState
import persona.spacepro.state.MicroAnchorMicState
import persona.spacepro.state.MicroAnchorState

/** Visible micro anchor dimensions (the outer touch target is at least [MICRO_ANCHOR_MIN_TOUCH_TARGET_DP] dp tall). */
const val MICRO_ANCHOR_WIDTH_DP = 160
const val MICRO_ANCHOR_HEIGHT_DP = 48
const val MICRO_ANCHOR_MIN_TOUCH_TARGET_DP = 60
const val MICRO_ANCHOR_UNDO_WINDOW_MS = 3_000L

private val AnchorPendingOrange = Color(0xFFE8890C)

/**
 * Resident side micro anchor (160 x 48 dp visible, >= 60 dp transparent hit area) with a static, non-breathing status
 * dot, pending count, and a microphone indicator driven by real audio frames. Holding the anchor speaks; after a
 * command is sent, [undoLabel] shows the 3 s undo strip.
 */
@Composable
fun SpatialMicroAnchor(
    state: MicroAnchorState,
    onHoldStart: () -> Unit,
    onHoldEnd: (heldMs: Long) -> Unit,
    modifier: Modifier = Modifier,
    onHoldCancel: () -> Unit = {},
    undoLabel: String? = null,
    onUndo: () -> Unit = {},
    onUndoExpired: () -> Unit = {},
    contentDescription: String = "",
) {
    val palette = LocalSpatialPalette.current
    val currentOnHoldStart by rememberUpdatedState(onHoldStart)
    val currentOnHoldEnd by rememberUpdatedState(onHoldEnd)
    val currentOnHoldCancel by rememberUpdatedState(onHoldCancel)
    var pressed by remember { mutableStateOf(false) }

    LaunchedEffect(undoLabel) {
        if (undoLabel != null) {
            delay(MICRO_ANCHOR_UNDO_WINDOW_MS)
            onUndoExpired()
        }
    }

    Column(
        modifier = modifier.width(MICRO_ANCHOR_WIDTH_DP.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Box(
            modifier = Modifier
                .width(MICRO_ANCHOR_WIDTH_DP.dp)
                .defaultMinSize(
                    minWidth = MICRO_ANCHOR_MIN_TOUCH_TARGET_DP.dp,
                    minHeight = MICRO_ANCHOR_MIN_TOUCH_TARGET_DP.dp,
                )
                .semantics {
                    if (contentDescription.isNotEmpty()) this.contentDescription = contentDescription
                }
                .pointerInput(Unit) {
                    detectTapGestures(
                        onPress = {
                            pressed = true
                            val startedAt = SystemClock.elapsedRealtime()
                            currentOnHoldStart()
                            val released = tryAwaitRelease()
                            pressed = false
                            if (released) {
                                currentOnHoldEnd(SystemClock.elapsedRealtime() - startedAt)
                            } else {
                                currentOnHoldCancel()
                            }
                        },
                    )
                },
            contentAlignment = Alignment.Center,
        ) {
            Row(
                modifier = Modifier
                    .width(MICRO_ANCHOR_WIDTH_DP.dp)
                    .height(MICRO_ANCHOR_HEIGHT_DP.dp)
                    .clip(RoundedCornerShape(MICRO_ANCHOR_HEIGHT_DP.dp / 2))
                    .background(if (pressed) palette.selectedSurface else palette.windowGlass)
                    .padding(horizontal = 12.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                AnchorDot(
                    state = state.agentState,
                    color = when (state.agentState) {
                        MicroAnchorAgentState.Idle -> palette.tertiaryInk
                        MicroAnchorAgentState.Working -> palette.accent
                        MicroAnchorAgentState.Pending -> AnchorPendingOrange
                        MicroAnchorAgentState.Disconnected -> palette.tertiaryInk
                    },
                    modifier = Modifier.size(14.dp),
                )
                if (state.pendingCount > 0) {
                    Text(
                        text = state.pendingCount.toString(),
                        style = spatialSubtitleStyle(),
                        color = palette.primaryInk,
                        maxLines = 1,
                    )
                }
                Spacer(Modifier.weight(1f))
                AnchorMic(
                    state = state.micState,
                    activeColor = palette.positiveText,
                    mutedColor = palette.tertiaryInk,
                    dangerColor = palette.dangerAccent,
                    modifier = Modifier.size(18.dp),
                )
            }
        }
        if (undoLabel != null) {
            Row(
                modifier = Modifier
                    .padding(top = 4.dp)
                    .width(MICRO_ANCHOR_WIDTH_DP.dp)
                    .height(36.dp)
                    .clip(RoundedCornerShape(18.dp))
                    .background(palette.cautionContainer)
                    .clickable(role = Role.Button, onClick = onUndo)
                    .padding(horizontal = 12.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.Center,
            ) {
                Text(
                    text = undoLabel,
                    style = spatialBodyStyle(),
                    color = palette.cautionText,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

@Composable
private fun AnchorDot(
    state: MicroAnchorAgentState,
    color: Color,
    modifier: Modifier = Modifier,
) {
    if (state == MicroAnchorAgentState.Disconnected) {
        Canvas(modifier = modifier) {
            drawCircle(
                color = color,
                radius = size.minDimension / 2f - 1.dp.toPx(),
                style = Stroke(width = 1.5.dp.toPx()),
            )
        }
    } else {
        Canvas(modifier = modifier) {
            drawCircle(color = color, radius = size.minDimension / 2f)
        }
    }
}

@Composable
private fun AnchorMic(
    state: MicroAnchorMicState,
    activeColor: Color,
    mutedColor: Color,
    dangerColor: Color,
    modifier: Modifier = Modifier,
) {
    val color = when (state) {
        MicroAnchorMicState.Off -> mutedColor
        MicroAnchorMicState.Live -> activeColor
        MicroAnchorMicState.Silenced -> dangerColor
    }
    Canvas(modifier = modifier) {
        val w = size.width
        val h = size.height
        drawRoundRect(
            color = color,
            topLeft = Offset(w * 0.34f, h * 0.05f),
            size = Size(w * 0.32f, h * 0.52f),
            cornerRadius = CornerRadius(w * 0.16f, w * 0.16f),
        )
        drawArc(
            color = color,
            startAngle = 0f,
            sweepAngle = 180f,
            useCenter = false,
            topLeft = Offset(w * 0.2f, h * 0.26f),
            size = Size(w * 0.6f, h * 0.46f),
            style = Stroke(width = 1.5.dp.toPx()),
        )
        drawLine(
            color = color,
            start = Offset(w * 0.5f, h * 0.72f),
            end = Offset(w * 0.5f, h * 0.9f),
            strokeWidth = 1.5.dp.toPx(),
        )
        if (state == MicroAnchorMicState.Silenced) {
            drawLine(
                color = dangerColor,
                start = Offset(w * 0.1f, h * 0.9f),
                end = Offset(w * 0.9f, h * 0.1f),
                strokeWidth = 2.dp.toPx(),
            )
        }
    }
}
