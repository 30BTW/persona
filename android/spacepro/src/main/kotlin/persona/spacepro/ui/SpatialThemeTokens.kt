package persona.spacepro.ui

import androidx.annotation.DrawableRes
import androidx.annotation.StringRes
import androidx.compose.animation.EnterTransition
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.Spring
import androidx.compose.animation.core.spring
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.scaleOut
import androidx.compose.animation.slideInVertically
import androidx.compose.animation.slideOutVertically
import androidx.compose.foundation.background
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.ui.Alignment
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawWithCache
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.pico.spatial.ui.design.defaultColorScheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.IconButton
import com.pico.spatial.ui.design.IconButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.platform.HandController
import com.pico.spatial.ui.platform.HandControllerHapticType
import com.pico.spatial.ui.platform.LocalHandControllerHaptic
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import persona.core.contracts.AgentState
import persona.spacepro.R

/**
 * Calm visionOS -> PICO OS 6 Cloud Crystal spatial ergonomics tokens shared across every `:spacepro` container.
 * - Hit targets >= 60 dp (>= 56 dp minimum) for effortless eye-gaze + pinch comfort at ~1.75 m.
 * - Adjacent interactive spacing >= 16 dp; Approve vs Deny / destructive separation >= 24 dp.
 * - Concentric radii: outer WindowRadius (28 dp) - CardInset (12 dp) = CardRadius (16 dp).
 * - Calm micro-OLED typography: >= 17 sp Medium+ body, >= 14 sp Medium metadata.
 */
object SpatialTokens {
    val HitMin = 60.dp
    val CompactHitMin = 56.dp
    val GapMin = 16.dp
    val GapCozy = 12.dp
    val GapRelaxed = 20.dp
    val DestructiveGap = 24.dp
    val WindowRadius = 28.dp
    val CardInset = 12.dp
    val CardRadius = 16.dp
    val ControlRadius = 14.dp
    val PillRadius = 999.dp
    val MarkSize = 38.dp
    val ComposerInset = 8.dp
    val ReadingWidth = 780.dp
    val BodyFontSize = 17.sp
    val MetaFontSize = 14.sp
    val SubTitleFontSize = 18.sp
    val TitleFontSize = 22.sp
    val HeroTitleFontSize = 28.sp

    /** Side inset of a window's content below its title bar (the Remote Screen page and its Type bar). */
    val WindowContentInset = 24.dp

    /**
     * The voice orb's slot in the 540 x 520 dp volume layout (its focus and tap area), sized so the title,
     * transcript and buttons below it always fit.
     */
    val OrbSlot = 144.dp
    /**
     * Width, height and depth of the orb inside [OrbSlot]: the 3D `SpatialView` stage, or the flat gradient sphere
     * drawn instead when the 3D scene cannot load or the app runs off a PICO device.
     */
    val OrbStage = 132.dp
    /** Widest a pending-photo tile in the composer grows before its words wrap. */
    val PhotoTileMaxWidth = 560.dp
}

/**
 * Purposeful, calm spatial motion tokens matching Apple visionOS & PICO OS 6 spring physics.
 */
object SpatialMotion {
    val GentleSpring = spring<Float>(
        dampingRatio = Spring.DampingRatioNoBouncy,
        stiffness = Spring.StiffnessLow,
    )

    val SnappySpring = spring<Float>(
        dampingRatio = Spring.DampingRatioNoBouncy,
        stiffness = Spring.StiffnessMediumLow,
    )

    val OrnamentSlideSpring = spring<IntOffset>(
        dampingRatio = Spring.DampingRatioNoBouncy,
        stiffness = Spring.StiffnessMediumLow,
    )

    val OrnamentEnter: EnterTransition =
        fadeIn(animationSpec = tween(durationMillis = 220, easing = FastOutSlowInEasing)) +
            slideInVertically(initialOffsetY = { it / 2 }, animationSpec = OrnamentSlideSpring) +
            scaleIn(initialScale = 0.94f, animationSpec = SnappySpring)

    val OrnamentExit: ExitTransition =
        fadeOut(animationSpec = tween(durationMillis = 180, easing = FastOutSlowInEasing)) +
            slideOutVertically(targetOffsetY = { it / 2 }, animationSpec = OrnamentSlideSpring) +
            scaleOut(targetScale = 0.94f, animationSpec = SnappySpring)
}

fun Modifier.spatialHitTarget(): Modifier =
    defaultMinSize(minWidth = SpatialTokens.HitMin, minHeight = SpatialTokens.HitMin)

fun Modifier.spatialCompactHitTarget(): Modifier =
    defaultMinSize(minWidth = SpatialTokens.CompactHitMin, minHeight = SpatialTokens.CompactHitMin)

fun Modifier.spatialIconTarget(): Modifier =
    size(SpatialTokens.HitMin)

/** Native window material supplies the background blur. Only chrome carries a reflected edge. */
internal enum class SpatialGlass(val fill: Color, val reflection: Float, val elevation: Dp) {
    Window(Color(0xC7E9EEF1), .76f, 0.dp),
    Sidebar(Color(0xB9EAF0F2), .64f, 0.dp),
    Control(Color(0xDCE9EEF0), .75f, 0.dp),
    Floating(Color(0xEAEDF2F3), .96f, 4.dp),
}

/** A diagonal light expressed in surface coordinates keeps the lower edge clear on tall and wide panels. */
internal fun reflectionEnd(size: Size): Offset {
    val x = .55f / size.width
    val y = 1f / size.height
    val lengthSquared = x * x + y * y
    return Offset(x / lengthSquared, y / lengthSquared)
}

internal const val ReflectionFade = .82f

internal fun Modifier.glassCardSurface(
    layer: SpatialGlass = SpatialGlass.Control,
    radius: Dp = SpatialTokens.CardRadius,
): Modifier {
    val shape = RoundedCornerShape(radius)
    val lifted = if (layer.elevation > 0.dp) shadow(
        elevation = layer.elevation, shape = shape, clip = false,
        ambientColor = Color(0x332A363C), spotColor = Color(0x382A363C),
    ) else this
    return lifted.clip(shape).background(layer.fill).drawWithCache {
        val stroke = 1.5.dp.toPx().coerceAtMost(size.minDimension)
        if (stroke <= 0f) return@drawWithCache onDrawBehind {}
        val radiusPx = radius.toPx().coerceAtMost(size.minDimension / 2f)
        val inset = stroke / 2f
        val lightEnd = reflectionEnd(size)
        val edge = Brush.linearGradient(
            0f to Color.White.copy(alpha = layer.reflection),
            .32f to Color.White.copy(alpha = layer.reflection * .65f),
            ReflectionFade to Color.White.copy(alpha = 0f),
            start = Offset.Zero, end = lightEnd,
        )
        val wash = Brush.linearGradient(
            colors = listOf(Color.White.copy(alpha = layer.reflection * .24f), Color.White.copy(alpha = 0f)),
            start = Offset.Zero, end = lightEnd * .6f,
        )
        onDrawBehind {
            drawRect(wash)
            drawRoundRect(
                brush = edge, topLeft = Offset(inset, inset),
                size = Size(size.width - stroke, size.height - stroke),
                cornerRadius = CornerRadius((radiusPx - inset).coerceAtLeast(0f)),
                style = Stroke(stroke),
            )
        }
    }
}

internal fun Modifier.readingSurface(fill: Color = SpatialAccents.ReadingSurface, radius: Dp = SpatialTokens.CardRadius): Modifier {
    val shape = RoundedCornerShape(radius)
    return clip(shape).background(fill)
}

/** PICO owns the gaze hover. Hardware-keyboard focus stays visible independently. */
@Composable
internal fun Modifier.spatialControlFocus(radius: Dp = SpatialTokens.ControlRadius): Modifier {
    var focused by remember { mutableStateOf(false) }
    return onFocusChanged { focused = it.isFocused }
        .then(if (focused) Modifier.border(2.dp, SpatialAccents.FocusInk, RoundedCornerShape(radius)) else Modifier)
}

@Composable
internal fun SpatialSecondaryIconButton(
    onClick: () -> Unit,
    modifier: Modifier,
    content: @Composable () -> Unit,
) {
    IconButton(
        onClick = onClick,
        modifier = modifier.spatialControlFocus(SpatialTokens.PillRadius),
        colors = IconButtonDefaults.iconButtonColors(
            containerColor = SpatialAccents.ReadingInset,
            contentColor = PicoTheme.colorScheme.labelPrimary,
        ),
        content = content,
    )
}

@Composable
fun SpatialLeadingIcon(
    @DrawableRes drawableRes: Int,
    contentDescription: String? = null,
    tint: Color = Color.Unspecified,
) {
    if (tint == Color.Unspecified) {
        Icon(
            painter = painterResource(drawableRes),
            contentDescription = contentDescription,
            modifier = Modifier.size(20.dp),
        )
    } else {
        Icon(
            painter = painterResource(drawableRes),
            contentDescription = contentDescription,
            modifier = Modifier.size(20.dp),
            tint = tint,
        )
    }
}

@Composable
fun spatialBodyStyle(): TextStyle = PicoTheme.typography.bodyLargeMultiline.copy(
    fontSize = SpatialTokens.BodyFontSize,
    fontWeight = FontWeight.Medium,
    lineHeight = 25.sp,
)

@Composable
fun spatialMetaStyle(): TextStyle = PicoTheme.typography.labelMedium.copy(
    fontSize = SpatialTokens.MetaFontSize,
    fontWeight = FontWeight.Medium,
)

@Composable
fun spatialSubtitleStyle(): TextStyle = PicoTheme.typography.titleMedium.copy(
    fontSize = SpatialTokens.SubTitleFontSize,
    fontWeight = FontWeight.SemiBold,
)

@Composable
fun spatialTitleStyle(): TextStyle = PicoTheme.typography.titleLarge.copy(
    fontSize = SpatialTokens.TitleFontSize,
    fontWeight = FontWeight.SemiBold,
)

@Composable
fun spatialHeroTitleStyle(): TextStyle = PicoTheme.typography.titleLarge.copy(
    fontSize = SpatialTokens.HeroTitleFontSize,
    fontWeight = FontWeight.SemiBold,
    lineHeight = 34.sp,
)

/** The native window supplies the blur. A white tint stabilizes text over changing surroundings. */
object SpatialAccents {
    val ReadingSurface = Color.White
    val ReadingInset = Color(0xFFF3F5F6)
    val FocusInk = Color(0xFF315F72)
    val TabIndicator = Color(0xFF41454B)
    val SelectedSurface = Color(0xDEFFFFFF)
    val DividerInk = Color(0x171A1C20)
    val UserBubbleSurface = Color(0xFFDDE7F1)
    val AttentionAmber = Color(0xFF80500A)
    val AttentionAmberContainer = Color(0xFFFFF5E3)
    val WorkingGreen = Color(0xFF23634C)
    val WorkingGreenContainer = Color(0x1623634C)
    val ConnectedEmeraldText = WorkingGreen
    val UnreadBlue = Color(0xFF285885)
    val UnreadBlueContainer = Color(0x16285885)
    val SpeechTeal = Color(0xFF24695F)
    val FrostedGlass = Color(0xFFB7C7CC)
    val TerminalSurface = Color(0xFFF1F2F3)
    val TerminalText = Color(0xFF20242A)
    val TerminalPrompt = Color(0xFF245D50)
    val DangerRed = Color(0xFFA33332)
    val DangerContainer = Color(0xFFFFEEEE)

    /** The user bubble's blue at full strength; the volumetric orb's idle shell. */
    val UserBlue = Color(0xFF3B82F6)

    /** A lighter amber the orb glows towards while it hears speech. */
    val HighlightAmber = Color(0xFFFCD34D)

    /** The orb when voice cannot work here (no hub). */
    val UnavailableGrey = Color(0xFF9CA3AF)

    /** The orb when voice is unavailable for another reason (no speech service, microphone refused). */
    val UnavailableAmber = Color(0xFFB8A27A)
}

internal val spatialWindowColors = defaultColorScheme(
    labelPrimary = Color(0xFF191B1F),
    labelSecondary = Color(0xFF41454B),
    labelTertiary = Color(0xFF545A61),
    labelQuaternary = Color(0xFF636970),
    labelPrimaryLight = Color.White,
    fillPrimary = Color(0xFF26292D),
    fillSecondary = Color(0x14000000),
    fillTertiary = Color(0x0C000000),
    dividerLine = SpatialAccents.DividerInk,
)

/** Pair color with the adjacent status label, without animating each visible row. */
@Composable
fun StatusDot(color: Color, size: Dp = 10.dp) {
    Box(modifier = Modifier.size(size).clip(CircleShape).background(color))
}

@Composable
fun SessionMark(@DrawableRes icon: Int, modifier: Modifier = Modifier) {
    Box(
        modifier.size(SpatialTokens.MarkSize).clip(RoundedCornerShape(SpatialTokens.GapCozy))
            .background(PicoTheme.colorScheme.fillSecondary),
        contentAlignment = Alignment.Center,
    ) {
        SpatialLeadingIcon(icon, tint = PicoTheme.colorScheme.labelSecondary)
    }
}

@Composable
fun SpatialSegment(label: String, selected: Boolean, onClick: () -> Unit) {
    Box(
        modifier = Modifier.spatialCompactHitTarget()
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(if (selected) SpatialAccents.ReadingSurface else Color.Transparent)
            .spatialControlFocus(SpatialTokens.PillRadius)
            .spatialHoverEffect()
            .selectable(selected = selected, role = Role.Tab, onClick = onClick)
            .padding(horizontal = SpatialTokens.GapMin),
        contentAlignment = Alignment.Center,
    ) {
        Text(label, style = spatialMetaStyle(),
            color = if (selected) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelSecondary,
            maxLines = 1)
        if (selected) {
            Box(
                Modifier.align(Alignment.BottomCenter).padding(bottom = 6.dp)
                    .size(width = 16.dp, height = 3.dp)
                    .background(SpatialAccents.TabIndicator, CircleShape),
            )
        }
    }
}

@Composable
fun agentStateColor(state: AgentState): Color = when (state) {
    AgentState.NeedsYou -> SpatialAccents.AttentionAmber
    AgentState.Working -> SpatialAccents.WorkingGreen
    AgentState.Unread -> SpatialAccents.UnreadBlue
    AgentState.Idle -> PicoTheme.colorScheme.labelTertiary
    AgentState.Offline -> PicoTheme.colorScheme.labelQuaternary
    AgentState.Unknown -> PicoTheme.colorScheme.labelQuaternary
}

@StringRes
fun agentStateLabelRes(state: AgentState): Int = when (state) {
    AgentState.NeedsYou -> R.string.spacepro_state_needs_you
    AgentState.Working -> R.string.spacepro_state_working
    AgentState.Unread -> R.string.spacepro_state_unread
    AgentState.Idle -> R.string.spacepro_state_seen
    AgentState.Offline -> R.string.spacepro_state_offline
    AgentState.Unknown -> R.string.spacepro_state_unknown
}

@Composable
fun interactionKindLabel(kind: String): String = stringResource(
    when (kind) {
        "permission" -> R.string.spacepro_request_kind_permission
        "plan" -> R.string.spacepro_request_kind_plan
        "question" -> R.string.spacepro_request_kind_question
        "screen" -> R.string.spacepro_request_kind_screen
        else -> R.string.spacepro_request_kind_other
    },
)

/** Formats large token counts compactly (e.g. 12.4K, 1.8M, 10.4B) for calm spatial summaries. */
fun formatCompactTokens(tokens: Long): String = when {
    tokens >= 1_000_000_000L -> String.format(java.util.Locale.US, "%.1fB", tokens / 1_000_000_000.0)
    tokens >= 1_000_000L -> String.format(java.util.Locale.US, "%.1fM", tokens / 1_000_000.0)
    tokens >= 1_000L -> String.format(java.util.Locale.US, "%.1fK", tokens / 1_000.0)
    else -> tokens.toString()
}

/**
 * Crisp 6DoF controller tactile confirmation for explicit high-intent actions
 * (Needs You Approve / Voice Orb Send). Never invoked on hover (zero hover buzz).
 */
@Composable
fun rememberSpatialConfirmHaptic(): () -> Unit {
    val haptic = LocalHandControllerHaptic.current
    return remember(haptic) {
        {
            try {
                haptic.feedback(HandControllerHapticType.Press, HandController.Right)
                haptic.feedback(HandControllerHapticType.Press, HandController.Left)
            } catch (_: Throwable) {
                // Non-spatial preview hosts without controller haptics degrade silently.
            }
        }
    }
}

/** Maps canonical core/hub error codes (or fallback text) to localized string resources. */
@Composable
fun localizedNotice(raw: String): String {
    val trimmed = raw.trim()
    val resId = coreOrHubErrorRes(trimmed.lowercase())
    return if (resId != null) stringResource(resId) else trimmed
}

@StringRes
private fun coreOrHubErrorRes(lower: String): Int? = when (lower) {
    "core_err_start_rejected" -> R.string.spacepro_err_core_start_rejected
    "core_err_api_no_gpu" -> R.string.spacepro_err_core_api_no_gpu
    "core_err_api_overloaded" -> R.string.spacepro_err_core_api_overloaded
    "core_err_api_login" -> R.string.spacepro_err_core_api_login
    "core_err_api_rate_limited" -> R.string.spacepro_err_core_api_rate_limited
    "core_err_api_timeout" -> R.string.spacepro_err_core_api_timeout
    "core_err_api_connection" -> R.string.spacepro_err_core_api_connection
    "core_err_api_bad_request" -> R.string.spacepro_err_core_api_bad_request
    "core_err_api_unavailable" -> R.string.spacepro_err_core_api_unavailable
    "core_err_api_failed" -> R.string.spacepro_err_core_api_failed
    "core_err_request_expired" -> R.string.spacepro_err_core_request_expired
    "hub_err_connection_refused" -> R.string.spacepro_err_hub_connection_refused
    "hub_err_address_not_found" -> R.string.spacepro_err_hub_address_not_found
    "hub_err_unreachable" -> R.string.spacepro_err_hub_unreachable
    "hub_err_timeout" -> R.string.spacepro_err_hub_timeout
    "hub_err_certificate_mismatch" -> R.string.spacepro_err_hub_certificate_mismatch
    "hub_err_pairing_expired" -> R.string.spacepro_err_hub_pairing_expired
    "hub_err_hub_mismatch" -> R.string.spacepro_err_hub_hub_mismatch
    "hub_err_tls_required" -> R.string.spacepro_err_hub_tls_required
    "hub_err_incompatible" -> R.string.spacepro_err_hub_incompatible
    "hub_err_local_network_permission" -> R.string.spacepro_err_hub_local_network_permission
    "hub_err_no_network" -> R.string.spacepro_err_hub_no_network
    "hub_err_rate_limited" -> R.string.spacepro_err_hub_rate_limited
    "hub_err_access_rejected" -> R.string.spacepro_err_hub_access_rejected
    "hub_err_server" -> R.string.spacepro_err_hub_server
    "hub_err_protocol" -> R.string.spacepro_err_hub_protocol
    "hub_err_transport" -> R.string.spacepro_err_hub_transport
    "hub_err_sender_invalid" -> R.string.spacepro_err_sender_invalid
    "hub_err_edited_text_invalid" -> R.string.spacepro_err_edited_text_invalid
    "hub_err_unknown" -> R.string.spacepro_err_hub_unknown
    "hub_err_computer_offline" -> R.string.spacepro_err_hub_computer_offline
    "hub_err_computer_reconnecting" -> R.string.spacepro_err_hub_computer_reconnecting
    else -> null
}

/** Maps core pairing, OPAQUE password-login, and network/TLS errors to friendly localized copy. */
@Composable
fun localizedPairingError(rawCode: String): String {
    val lower = rawCode.trim().lowercase()
    coreOrHubErrorRes(lower)?.let { return stringResource(it) }
    return when {
        lower == "invalid_input" -> stringResource(R.string.spacepro_settings_pair_invalid)
        lower == "invalid_https_address" -> stringResource(R.string.spacepro_pair_error_https_required)
        lower == "invalid_hub_endpoint" -> stringResource(R.string.spacepro_pair_error_invalid_endpoint)
        lower == "secure_storage_unavailable" -> stringResource(R.string.spacepro_pair_error_storage_unavailable)
        lower == "password_login_in_progress" -> stringResource(R.string.spacepro_pair_error_password_in_progress)
        lower == "password_login_unavailable" -> stringResource(R.string.spacepro_pair_error_password_unavailable)
        lower == "password_login_disabled" -> stringResource(R.string.spacepro_pair_error_password_disabled)
        lower == "password_login_invalid_code" -> stringResource(R.string.spacepro_pair_error_password_invalid_code)
        lower == "password_login_expired" -> stringResource(R.string.spacepro_pair_error_password_expired)
        lower == "password_login_certificate" -> stringResource(R.string.spacepro_pair_error_password_cert)
        lower == "password_login_protocol" -> stringResource(R.string.spacepro_pair_error_password_protocol)
        lower.startsWith("password_login_") -> stringResource(R.string.spacepro_pair_error_password_failed)
        lower.contains("timeout") || lower.contains("timed out") ->
            stringResource(R.string.spacepro_pair_error_timeout)
        lower.contains("ssl") || lower.contains("tls") || lower.contains("certificate") || lower.contains("pin") ->
            stringResource(R.string.spacepro_pair_error_tls)
        lower.contains("401") || lower.contains("403") || lower.contains("unauthorized") || lower.contains("invalid token") ->
            stringResource(R.string.spacepro_pair_error_unauthorized)
        lower.contains("connect") || lower.contains("unknownhost") || lower.contains("refused") || lower.contains("unreachable") || lower.contains("route to host") || lower.contains("socket") ->
            stringResource(R.string.spacepro_pair_error_unreachable)
        else -> stringResource(R.string.spacepro_settings_pair_failed, rawCode)
    }
}

/** Maps core SpaceProVoiceEngine error codes to localized user-facing copy (never raw snake_case). */
@Composable
fun localizedVoiceError(rawCode: String?): String = when (rawCode) {
    "record_audio_permission_required" -> stringResource(R.string.spacepro_voice_error_permission_required)
    "record_audio_permission_denied" -> stringResource(R.string.spacepro_voice_error_permission_denied)
    "audio_record_init_failed" -> stringResource(R.string.spacepro_voice_error_mic_init)
    "audio_record_failed" -> stringResource(R.string.spacepro_voice_error_mic_read)
    null, "" -> stringResource(R.string.spacepro_voice_error_generic)
    else -> if (rawCode.all { it.isLowerCase() || it.isDigit() || it == '_' }) {
        stringResource(R.string.spacepro_voice_error_generic)
    } else {
        rawCode
    }
}
