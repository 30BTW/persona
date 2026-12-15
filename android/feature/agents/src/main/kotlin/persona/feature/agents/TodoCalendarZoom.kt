package persona.feature.agents

import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.ContentTransform
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.scaleOut
import androidx.compose.animation.togetherWith
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.TransformOrigin
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.CalendarLevel

/**
 * Coordinates zoom transitions between calendar levels (Year <-> Month <-> Day/Multi-Day, #19237, iOS `CalendarZoom`).
 *
 * Zooming down (e.g., Year -> Month or Month -> Day) scales the incoming level up from its tapped pivot; zooming up
 * closes back into the parent level. Under Reduce Motion or non-hierarchical switches (tablet segmented bar / day-level
 * menu), degrades smoothly to a gentle cross-fade.
 */
@Stable
internal class CalendarZoomState {
    /** +1 zooming down (deeper), -1 zooming up (broader), 0 soft fade. */
    var direction by mutableIntStateOf(0)
    /** Normalized transform pivot (0..1, 0..1) inside the calendar viewport. */
    var pivot by mutableStateOf(TransformOrigin.Center)

    fun zoomDown(pivot: TransformOrigin = TransformOrigin.Center) {
        this.pivot = pivot
        this.direction = 1
    }

    fun zoomUp(pivot: TransformOrigin = TransformOrigin.Center) {
        this.pivot = pivot
        this.direction = -1
    }

    fun fade() {
        this.pivot = TransformOrigin.Center
        this.direction = 0
    }
}

@Composable
internal fun rememberCalendarZoomState(): CalendarZoomState = remember { CalendarZoomState() }

private const val ZoomInInitialScale = 0.90f
private const val ZoomOutTargetScale = 1.08f

/**
 * Animates transitions between [level]s using token-backed motion specs.
 * Respects [PersonaTheme.reduceMotion] by degrading to a soft fade.
 */
@Composable
internal fun TodoCalendarZoomContainer(
    level: CalendarLevel,
    zoom: CalendarZoomState,
    modifier: Modifier = Modifier,
    content: @Composable (CalendarLevel) -> Unit,
) {
    val reduceMotion = PersonaTheme.reduceMotion
    val motion = PersonaTheme.motion
    LaunchedEffect(level) {
        // Consume any one-shot hierarchical zoom once committed so subsequent non-hierarchical switches fade cleanly.
        zoom.fade()
    }
    AnimatedContent(
        targetState = level,
        modifier = modifier,
        transitionSpec = {
            calendarLevelTransition(
                direction = if (reduceMotion) 0 else zoom.direction,
                pivot = zoom.pivot,
                motion = motion,
            )
        },
        label = "todo-calendar-level-zoom",
    ) { targetLevel ->
        content(targetLevel)
    }
}

private fun calendarLevelTransition(
    direction: Int,
    pivot: TransformOrigin,
    motion: persona.core.designsystem.PersonaMotion,
): ContentTransform {
    return when {
        direction > 0 -> {
            // Zooming down: incoming grows out from pivot, outgoing expands slightly as it fades away.
            (scaleIn(initialScale = ZoomInInitialScale, transformOrigin = pivot, animationSpec = motion.enter()) +
                fadeIn(animationSpec = motion.enter())) togetherWith
                (scaleOut(targetScale = ZoomOutTargetScale, transformOrigin = pivot, animationSpec = motion.enter()) +
                    fadeOut(animationSpec = motion.enter()))
        }
        direction < 0 -> {
            // Zooming up: incoming settles down from slightly larger, outgoing shrinks back into pivot.
            (scaleIn(initialScale = ZoomOutTargetScale, transformOrigin = pivot, animationSpec = motion.enter()) +
                fadeIn(animationSpec = motion.enter())) togetherWith
                (scaleOut(targetScale = ZoomInInitialScale, transformOrigin = pivot, animationSpec = motion.enter()) +
                    fadeOut(animationSpec = motion.enter()))
        }
        else -> {
            // Soft fade for Reduce Motion or direct segmented / day-level switches.
            fadeIn(animationSpec = motion.enter()) togetherWith fadeOut(animationSpec = motion.enter())
        }
    }
}
