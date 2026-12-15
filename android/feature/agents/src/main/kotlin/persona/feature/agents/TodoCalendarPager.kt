package persona.feature.agents

import androidx.compose.animation.core.Animatable
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.awaitFirstDown
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.ui.input.pointer.PointerEventPass
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.input.pointer.positionChange
import androidx.compose.ui.input.pointer.util.VelocityTracker
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.unit.LayoutDirection
import kotlinx.coroutines.launch
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.evaluateCalendarPagerSettle
import persona.core.domain.tasks.isInSystemBackEdgeZone
import kotlin.math.abs
import kotlin.math.roundToInt

/**
 * Finger-following horizontal pager for Day, Multi-Day / Week, and the Week Strip (#19237, iOS `TodoCalendarPager.swift`).
 *
 * Renders the current page at rest and materializes neighboring pages (-1, +1) only while a swipe is active so rest
 * composition stays light.
 *
 * System back gesture safety: touches starting within [Tokens.Space.Standard.xxl] (32dp) of EITHER the left or right
 * edge of the container are NEVER intercepted or consumed so Android's system back gesture always wins.
 */
@Composable
internal fun TodoCalendarPager(
    enabled: Boolean,
    onTurn: (Int) -> Unit,
    modifier: Modifier = Modifier,
    /** Key identifying the current page; changing it from outside resets any transient settle state. */
    pageKey: Any? = null,
    page: @Composable (offset: Int) -> Unit,
) {
    val density = LocalDensity.current
    val rtl = LocalLayoutDirection.current == LayoutDirection.Rtl
    val reduceMotion = PersonaTheme.reduceMotion
    val motion = PersonaTheme.motion
    val scope = rememberCoroutineScope()
    val currentEnabled by rememberUpdatedState(enabled)
    val currentOnTurn by rememberUpdatedState(onTurn)
    val currentReduceMotion by rememberUpdatedState(reduceMotion)
    val currentMotion by rememberUpdatedState(motion)

    val edgePx = with(density) { Tokens.Space.Standard.xxl.toPx() }
    val offsetAnim = remember { Animatable(0f) }
    var showNeighbors by remember { mutableStateOf(false) }
    var settling by remember { mutableStateOf(false) }

    LaunchedEffect(pageKey) {
        if (!settling) {
            offsetAnim.snapTo(0f)
            showNeighbors = false
        }
    }

    LaunchedEffect(enabled) {
        if (!enabled && (showNeighbors || offsetAnim.value != 0f) && !settling) {
            settling = true
            try {
                if (reduceMotion) offsetAnim.snapTo(0f)
                else offsetAnim.animateTo(0f, animationSpec = motion.enter())
            } finally {
                offsetAnim.snapTo(0f)
                showNeighbors = false
                settling = false
            }
        }
    }

    BoxWithConstraints(
        modifier
            .clipToBounds()
            .pointerInput(edgePx, rtl) {
                awaitEachGesture {
                    val down = awaitFirstDown(requireUnconsumed = false)
                    if (!currentEnabled || settling) return@awaitEachGesture
                    val widthPx = size.width.toFloat()
                    // Hard safety boundary: never intercept touches near the left or right screen edges.
                    if (isInSystemBackEdgeZone(down.position.x, widthPx, edgePx)) {
                        return@awaitEachGesture
                    }
                    val touchSlop = viewConfiguration.touchSlop
                    val tracker = VelocityTracker()
                    tracker.addPosition(down.uptimeMillis, down.position)
                    var totalDx = 0f
                    var totalDy = 0f
                    var lastClamped = 0f
                    var paging = false
                    var cancelled = false

                    while (true) {
                        val event = awaitPointerEvent(PointerEventPass.Main)
                        // Yield immediately to multi-touch (e.g., pinch-to-zoom on timeline).
                        if (event.changes.count { it.pressed } > 1) {
                            cancelled = true
                            break
                        }
                        val change = event.changes.firstOrNull { it.id == down.id } ?: break
                        if (!change.pressed) break
                        if (change.isConsumed || !currentEnabled) {
                            cancelled = true
                            break
                        }
                        val delta = change.positionChange()
                        totalDx += delta.x
                        totalDy += delta.y
                        tracker.addPosition(change.uptimeMillis, change.position)

                        if (!paging) {
                            if (abs(totalDy) > touchSlop && abs(totalDy) >= abs(totalDx)) {
                                // Vertical scroll owns this gesture.
                                return@awaitEachGesture
                            }
                            if (abs(totalDx) > touchSlop && abs(totalDx) > abs(totalDy)) {
                                paging = true
                                showNeighbors = true
                            }
                        }

                        if (paging) {
                            change.consume()
                            val slopAdjust = if (totalDx > 0f) touchSlop else -touchSlop
                            val clamped = (totalDx - slopAdjust).coerceIn(-widthPx, widthPx)
                            lastClamped = clamped
                            scope.launch { offsetAnim.snapTo(clamped) }
                        }
                    }

                    if (!paging) return@awaitEachGesture

                    val dragPx = lastClamped
                    val rawVelocity = runCatching { tracker.calculateVelocity().x }.getOrDefault(0f)
                    val logicalOffset = if (rtl) -dragPx else dragPx
                    val logicalVelocity = if (rtl) -rawVelocity else rawVelocity
                    val way = if (cancelled || !currentEnabled) 0 else evaluateCalendarPagerSettle(logicalOffset, logicalVelocity, widthPx)
                    val targetVisualPx = if (way == 0) 0f else (if (rtl) way else -way) * widthPx

                    settling = true
                    scope.launch {
                        try {
                            if (offsetAnim.value != dragPx) offsetAnim.snapTo(dragPx)
                            if (currentReduceMotion) {
                                offsetAnim.snapTo(targetVisualPx)
                            } else {
                                offsetAnim.animateTo(targetVisualPx, animationSpec = currentMotion.enter())
                            }
                            if (way != 0) currentOnTurn(way)
                        } finally {
                            offsetAnim.snapTo(0f)
                            showNeighbors = false
                            settling = false
                        }
                    }
                }
            },
    ) {
        val pageWidth = maxWidth
        val widthPx = constraints.maxWidth
        val currentOffsetPx = offsetAnim.value.roundToInt()

        if (showNeighbors) {
            val prevX = if (rtl) widthPx + currentOffsetPx else -widthPx + currentOffsetPx
            Box(
                Modifier
                    .width(pageWidth)
                    .fillMaxSize()
                    .offset { IntOffset(prevX, 0) }
                    .clearAndSetSemantics {},
            ) {
                page(-1)
            }
        }

        Box(
            Modifier
                .width(pageWidth)
                .fillMaxSize()
                .offset { IntOffset(currentOffsetPx, 0) },
        ) {
            page(0)
        }

        if (showNeighbors) {
            val nextX = if (rtl) -widthPx + currentOffsetPx else widthPx + currentOffsetPx
            Box(
                Modifier
                    .width(pageWidth)
                    .fillMaxSize()
                    .offset { IntOffset(nextX, 0) }
                    .clearAndSetSemantics {},
            ) {
                page(1)
            }
        }
    }
}
