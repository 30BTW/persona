package persona.core.designsystem

import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.gestures.detectDragGesturesAfterLongPress
import androidx.compose.foundation.combinedClickable
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.layout.boundsInRoot
import androidx.compose.ui.layout.onGloballyPositioned
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon

/**
 * Shared design tokens and ambient state for the opt-in compact-phone **Chats first** trial (#49077, aligned with
 * iOS `Theme.PhoneChats` #42803 / #43491).
 */
object PhoneChatsTokens {
    val inset: Dp = Tokens.Space.l + Tokens.Space.xs
    val restingFieldHeight: Dp = Tokens.MinTouch.android + Tokens.Space.xs
    val tabBarHeight: Dp = Tokens.MinTouch.android + Tokens.Space.s
    val tabPillWidth: Dp = Tokens.Size.box64
    val tabPillHeight: Dp = Tokens.Size.slimBar - Tokens.Space.xs
    val tabIconSize: Dp = Tokens.Size.iconS
    val cardHeight: Dp = Tokens.Size.box120
    val cardGap: Dp = Tokens.Space.m
    val cardRadius: Dp = Tokens.Radius.panel
    val cardIconSize: Dp = Tokens.Size.wellXS
    val historyLead: Dp = Tokens.Size.slimBar + Tokens.Space.s
    val historyStrokeHeight: Dp = Tokens.Size.lineMedium
    val historyTopStrokeWidth: Dp = Tokens.Size.iconXS
    val historyBottomStrokeWidth: Dp = Tokens.Size.markXS
    val historyStrokeGap: Dp = Tokens.Space.sm
    val snapDistance: Dp = Tokens.MinTouch.android
    const val historyTravelFraction: Float = 0.68f
    const val historyScrimAlpha: Float = 0.96f
    const val editingDimAlpha: Float = 0.58f
}

/**
 * True while the compact-phone **Chats first** trial is active on the current window (compact phone width AND
 * `AppStyleStore.phoneChats == true`, never regular/tablet/foldable or Space Pro).
 */
val LocalPhoneChatsEnabled = compositionLocalOf { false }

/**
 * Two-stroke history icon matching iOS `HistoryMark` (`apple/Persona/DesignSystem/PhoneChats.swift`), used in the
 * Chats-first top bar, More page header, and Settings › Labs preview thumbnail.
 */
@Composable
fun PhoneHistoryMark(
    modifier: Modifier = Modifier,
    tint: Color = PersonaTheme.palette.ink,
    roomy: Boolean = false,
) {
    val gap = if (roomy) Tokens.Space.s else PhoneChatsTokens.historyStrokeGap
    val topWidth = if (roomy) Tokens.Size.iconS else PhoneChatsTokens.historyTopStrokeWidth
    val bottomWidth = if (roomy) PhoneChatsTokens.historyBottomStrokeWidth + Tokens.Space.xxs else PhoneChatsTokens.historyBottomStrokeWidth
    Column(
        modifier = modifier.clearAndSetSemantics {},
        verticalArrangement = Arrangement.spacedBy(gap),
        horizontalAlignment = Alignment.Start,
    ) {
        Box(Modifier.width(topWidth).height(PhoneChatsTokens.historyStrokeHeight).clip(CircleShape).background(tint))
        Box(Modifier.width(bottomWidth).height(PhoneChatsTokens.historyStrokeHeight).clip(CircleShape).background(tint))
    }
}

/**
 * Shared resting field surface for the Chats-first More search bar so its horizontal inset, corner radius, and
 * resting height align with the chat composer baseline (`PhoneChatsTokens.restingFieldHeight`).
 */
@Composable
fun PhoneChatsSearchField(
    value: String,
    onValueChange: (String) -> Unit,
    placeholder: String,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val shape = RoundedCornerShape(PhoneChatsTokens.restingFieldHeight / 2)
    val clearLabel = stringResource(R.string.designsystem_search_clear)
    Row(
        modifier = modifier
            .fillMaxWidth()
            .heightIn(min = PhoneChatsTokens.restingFieldHeight)
            .clip(shape)
            .background(palette.surface)
            .border(Tokens.Size.hairline, palette.line, shape)
            .padding(horizontal = Tokens.Space.m),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JIcon(
            icon = PersonaIcons.search,
            contentDescription = null,
            size = Tokens.Size.iconXS,
            tint = palette.ink3,
        )
        Box(Modifier.weight(1f), contentAlignment = Alignment.CenterStart) {
            if (value.isEmpty()) {
                Text(
                    text = placeholder,
                    style = PersonaTheme.type.body,
                    color = palette.ink3,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            BasicTextField(
                value = value,
                onValueChange = onValueChange,
                singleLine = true,
                textStyle = PersonaTheme.type.body.copy(color = palette.ink),
                cursorBrush = SolidColor(palette.accent),
                modifier = Modifier.fillMaxWidth(),
            )
        }
        if (value.isNotEmpty()) {
            Box(
                modifier = Modifier
                    .size(Tokens.Size.icon)
                    .clip(CircleShape)
                    .combinedClickable(role = Role.Button, onClick = { onValueChange("") })
                    .semantics { contentDescription = clearLabel },
                contentAlignment = Alignment.Center,
            ) {
                JIcon(
                    icon = PersonaIcons.clear,
                    contentDescription = null,
                    size = Tokens.Size.badge,
                    tint = palette.ink3,
                    selected = true,
                )
            }
        }
    }
}

/** One tab item rendered inside [PhoneChatsTabStrip]. */
@Immutable
data class PhoneChatsTabItem(
    val id: String,
    val title: String,
    val icon: PhIcon,
    val badge: Int = 0,
    val selected: Boolean = false,
    val movable: Boolean = false,
    val spokenLabel: String = title,
    val testTag: String = "phone-tab-$id",
)

/** Compact count pill rendered inside Chats-first shortcut surfaces without duplicating badge ownership. */
@Composable
fun PhoneChatsCountPill(
    count: Int,
    modifier: Modifier = Modifier,
) {
    if (count <= 0) return
    val palette = PersonaTheme.palette
    val text = if (count > 99) "99+" else count.toString()
    Box(
        modifier = modifier
            .heightIn(min = Tokens.Size.badge)
            .widthIn(min = Tokens.Size.badge)
            .clip(CircleShape)
            .background(palette.needsYou.dot)
            .border(Tokens.Size.lineMedium, palette.background, CircleShape)
            .padding(horizontal = Tokens.Space.xs),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = text,
            style = PersonaTheme.type.micro.copy(fontWeight = androidx.compose.ui.text.font.FontWeight.Bold),
            color = palette.needsYou.onDot,
            maxLines = 1,
        )
    }
}

/**
 * Custom bottom shortcut strip for the opt-in compact-phone **Chats first** trial (#49077).
 *
 * Fixed ends (`Chats` on the leading edge, `More` on the trailing edge) frame up to 4 editable shortcuts in the
 * middle. Every slot preserves a full 48dp touch target, never stacks a second alert badge on `More`, and exposes
 * complete TalkBack announcements including exact counts and waiting work.
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
fun PhoneChatsTabStrip(
    items: List<PhoneChatsTabItem>,
    editing: Boolean,
    liftedId: String?,
    onSelect: (PhoneChatsTabItem) -> Unit,
    modifier: Modifier = Modifier,
    onLongPress: ((PhoneChatsTabItem) -> Unit)? = null,
    onDragStart: ((PhoneChatsTabItem, Offset) -> Unit)? = null,
    onDragMove: ((Offset) -> Unit)? = null,
    onDragEnd: ((cancelled: Boolean) -> Unit)? = null,
) {
    val palette = PersonaTheme.palette
    val reduceMotion = PersonaTheme.reduceMotion
    val pillColor = if (PersonaTheme.darkTheme) Tokens.Common.Dark.Fill.well else Tokens.Common.Light.Fill.well
    val latestOnDragStart = rememberUpdatedState(onDragStart)
    val latestOnDragMove = rememberUpdatedState(onDragMove)
    val latestOnDragEnd = rememberUpdatedState(onDragEnd)
    Column(
        modifier = modifier
            .fillMaxWidth()
            .background(palette.background)
            .navigationBarsPadding(),
    ) {
        JDivider()
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = PhoneChatsTokens.tabBarHeight)
                .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs),
            horizontalArrangement = Arrangement.SpaceEvenly,
            verticalAlignment = Alignment.CenterVertically,
        ) {
            items.forEach { item ->
                key(item.id) {
                val isSelected = item.selected && !editing
                val hiddenByLift = liftedId == item.id
                val targetAlpha = when {
                    hiddenByLift -> 0f
                    editing && !item.movable -> PhoneChatsTokens.editingDimAlpha
                    else -> 1f
                }
                val alpha by animateFloatAsState(
                    targetValue = targetAlpha,
                    animationSpec = tween(if (reduceMotion) Tokens.Motion.reduced else Tokens.Motion.Conceal.duration),
                    label = "phone-tab-alpha-${item.id}",
                )
                val iconTint = when {
                    isSelected -> palette.accent
                    editing && item.movable -> palette.ink
                    else -> palette.ink2
                }
                var tabRootOrigin by remember(item.id) { mutableStateOf(Offset.Zero) }
                val latestItem = rememberUpdatedState(item)
                val dragModifier = if (item.movable && onDragStart != null && onDragMove != null && onDragEnd != null) {
                    Modifier.pointerInput(item.id) {
                        var pointerRoot = Offset.Zero
                        detectDragGesturesAfterLongPress(
                            onDragStart = { localOffset ->
                                pointerRoot = tabRootOrigin + localOffset
                                latestOnDragStart.value?.invoke(latestItem.value, pointerRoot)
                            },
                            onDrag = { change, dragAmount ->
                                change.consume()
                                pointerRoot += dragAmount
                                latestOnDragMove.value?.invoke(pointerRoot)
                            },
                            onDragEnd = { latestOnDragEnd.value?.invoke(false) },
                            onDragCancel = { latestOnDragEnd.value?.invoke(true) },
                        )
                    }
                } else {
                    Modifier
                }
                Box(
                    modifier = Modifier
                        .weight(1f)
                        .heightIn(min = Tokens.MinTouch.android)
                        .testTag(item.testTag)
                        .onGloballyPositioned { coords ->
                            val bounds = coords.boundsInRoot()
                            tabRootOrigin = Offset(bounds.left, bounds.top)
                        }
                        .graphicsLayer { this.alpha = alpha }
                        .clip(CircleShape)
                        .then(dragModifier)
                        .combinedClickable(
                            enabled = !hiddenByLift && (!editing || item.movable),
                            role = Role.Tab,
                            onClick = { onSelect(item) },
                            onLongClick = onLongPress?.takeIf { item.movable && onDragStart == null }?.let { handler -> { handler(item) } },
                        )
                        .semantics(mergeDescendants = true) {
                            contentDescription = item.spokenLabel
                            selected = isSelected
                        },
                    contentAlignment = Alignment.Center,
                ) {
                    Box(
                        modifier = Modifier
                            .size(width = PhoneChatsTokens.tabPillWidth, height = PhoneChatsTokens.tabPillHeight)
                            .clip(CircleShape)
                            .then(if (isSelected) Modifier.background(pillColor) else Modifier),
                        contentAlignment = Alignment.Center,
                    ) {
                        JIcon(
                            icon = item.icon,
                            contentDescription = null,
                            size = PhoneChatsTokens.tabIconSize,
                            tint = iconTint,
                            selected = isSelected,
                        )
                    }
                    // Counts stay on the destinations that own them; More never draws a second alert mark.
                    if (!editing && item.badge > 0 && item.id != "more") {
                        PhoneChatsCountPill(
                            count = item.badge,
                            modifier = Modifier
                                .align(Alignment.TopEnd)
                                .padding(end = Tokens.Space.xs),
                        )
                    }
                }
                }
            }
        }
    }
}

/**
 * Full-screen history overlay host for compact-phone **Chats first** (#49077): slides and fades the full-width
 * history layer over a **stationary** chat page without shifting or relayouting the underlying transcript.
 *
 * Respects Android system back gestures (`dragEnabled` only at root while closed, yielding swipe-row drags while
 * open) and Reduce Motion (instant reveal without translation).
 */
@Composable
fun JPhoneHistoryOverlay(
    opened: Boolean,
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
    dragEnabled: Boolean = false,
    onOpen: () -> Unit = {},
    history: @Composable () -> Unit,
    content: @Composable () -> Unit,
) {
    val drag = rememberPhoneDrawerDrag(opened, onOpen, onDismiss, dragEnabled)
    val live = drag.live
    val progress = if (live) 0f else drag.progress
    val palette = PersonaTheme.palette
    val density = LocalDensity.current
    val reduceMotion = PersonaTheme.reduceMotion
    BoxWithConstraints(modifier.fillMaxSize().then(drag.modifier)) {
        val travelPx = with(density) { (maxWidth * PhoneChatsTokens.historyTravelFraction).toPx() }
        val leadPx = with(density) { PhoneChatsTokens.historyLead.toPx() }
        drag.widthPx = travelPx
        val showHistory = opened || live || progress > 0f
        HardwareShortcutHost(Modifier.fillMaxSize()) {
            // The chat page stays completely stationary beneath the history layer.
            Box(
                Modifier
                    .fillMaxSize()
                    .then(if (opened) Modifier.clearAndSetSemantics {} else Modifier),
            ) {
                content()
            }
            if (showHistory) {
                val layerModifier = if (live) {
                    Modifier.graphicsLayer {
                        val p = drag.progress
                        alpha = p
                        translationX = if (reduceMotion) 0f else -(1f - p) * leadPx
                    }
                } else {
                    Modifier.graphicsLayer {
                        alpha = progress
                        translationX = if (reduceMotion) 0f else -(1f - progress) * leadPx
                    }
                }
                Box(
                    Modifier
                        .fillMaxSize()
                        .testTag("phone-chats-history-overlay")
                        .then(layerModifier)
                        .background(palette.background.copy(alpha = PhoneChatsTokens.historyScrimAlpha))
                        .pointerInput(Unit) {},
                ) {
                    CompositionLocalProvider(
                        LocalHomeDrawer provides (PersonaTheme.style == AppStyle.Glass),
                        LocalSidebarSurface provides true,
                    ) {
                        Box(
                            Modifier
                                .fillMaxSize()
                                .statusBarsPadding()
                                .navigationBarsPadding(),
                        ) {
                            history()
                        }
                    }
                }
            }
        }
    }
}

/**
 * Shared tap surface for Chats-first More header/edit actions and history triggers, preserving 48dp touch targets
 * and pill styling using design-system tokens.
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
fun PhoneChatsPillAction(
    text: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    primary: Boolean = false,
    enabled: Boolean = true,
    icon: PhIcon? = null,
) {
    val palette = PersonaTheme.palette
    val fg = when {
        !enabled -> palette.ink3
        primary -> palette.onAction
        else -> palette.ink2
    }
    Row(
        modifier = modifier
            .heightIn(min = Tokens.MinTouch.android)
            .clip(CircleShape)
            .then(if (primary) Modifier.background(palette.action) else Modifier)
            .combinedClickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = Tokens.Space.l, vertical = Tokens.Space.s),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        if (icon != null) {
            JIcon(icon, contentDescription = null, size = Tokens.Size.iconXS, tint = fg)
        }
        Text(
            text = text,
            style = if (primary) PersonaTheme.type.headline else PersonaTheme.type.body,
            color = fg,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/**
 * Shared circular icon trigger for Chats-first More & History headers with full 48dp touch target.
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
fun PhoneChatsCircleTrigger(
    contentDescription: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    icon: PhIcon? = null,
    historyMark: Boolean = false,
    waitingDot: Boolean = false,
    raised: Boolean = true,
) {
    val palette = PersonaTheme.palette
    val surface = if (raised && PersonaTheme.style == AppStyle.Glass) {
        Modifier.floatingSurface(CircleShape)
    } else if (raised) {
        Modifier.background(palette.surface).border(Tokens.Size.hairline, palette.line, CircleShape)
    } else {
        Modifier
    }
    Box(
        modifier = modifier
            .size(Tokens.MinTouch.android)
            .clip(CircleShape)
            .then(surface)
            .combinedClickable(role = Role.Button, onClick = onClick)
            .semantics { this.contentDescription = contentDescription },
        contentAlignment = Alignment.Center,
    ) {
        if (historyMark) {
            PhoneHistoryMark(tint = palette.ink)
        } else if (icon != null) {
            JIcon(icon, contentDescription = null, size = Tokens.Size.icon, tint = palette.ink)
        }
        if (waitingDot) {
            JStatusDot(
                Status.NeedsYou,
                Modifier.align(Alignment.TopEnd).padding(Tokens.Space.xs),
                breathes = false,
            )
        }
    }
}

/**
 * One option row inside [PhoneChatsChoiceSheet] for compact-phone Chats-first shortcut editing.
 */
@Immutable
data class PhoneChatsChoiceOption(
    val label: String,
    val icon: PhIcon,
    val onSelect: () -> Unit,
    val separatorBefore: Boolean = false,
)

/**
 * Bottom sheet presenting shortcut adjustment options (`Move Left`, `Move Right`, `Return to More`, `Edit Tab Bar`)
 * using design-system `JSheet` and tokens.
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
fun PhoneChatsChoiceSheet(
    title: String,
    options: List<PhoneChatsChoiceOption>,
    onDismiss: () -> Unit,
) {
    val palette = PersonaTheme.palette
    JSheet(onDismiss = onDismiss, title = title) {
        Column(Modifier.fillMaxWidth()) {
            options.forEach { option ->
                if (option.separatorBefore) JDivider(Modifier.padding(vertical = Tokens.Space.xs))
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .heightIn(min = Tokens.MinTouch.android)
                        .clip(PersonaTheme.shapes.controlShape)
                        .combinedClickable(role = Role.Button, onClick = { onDismiss(); option.onSelect() })
                        .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m),
                ) {
                    JIcon(option.icon, contentDescription = null, size = Tokens.Size.iconXS, tint = palette.ink)
                    Text(
                        text = option.label,
                        style = PersonaTheme.type.body,
                        color = palette.ink,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
    }
}

