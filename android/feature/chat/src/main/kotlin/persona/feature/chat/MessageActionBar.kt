package persona.feature.chat

import androidx.compose.foundation.LocalIndication
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.awaitFirstDown
import androidx.compose.foundation.gestures.waitForUpOrCancellation
import androidx.compose.foundation.indication
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.text.selection.DisableSelection
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.onClick
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import kotlinx.coroutines.delay
import persona.core.contracts.Item
import persona.core.designsystem.InterfaceContent
import persona.core.designsystem.JIcon
import persona.core.designsystem.JSheet
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.clipDrawing
import persona.core.designsystem.currentLocale
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.core.designsystem.rememberCopy
import persona.core.designsystem.stableAlpha
import persona.core.domain.rewind.Rewind

/** How long the Copy button holds its checkmark before returning to the copy glyph (#5411). */
internal const val COPY_FEEDBACK_MILLIS = 1_500L

/** Quiet tint alpha for sent user-bubble quick actions at rest so they stay subordinate to the bubble. */
private const val USER_ACTION_BAR_ALPHA = 0.78f

/** The live turn's latest answer id while the turn is still running (null once settled or waiting on the user). */
internal val LocalLiveAnswerId = staticCompositionLocalOf<String?> { null }

/** Quick actions rendered in compact message footer bars (aligned with web MessageActions / ReplyBar, #5411). */
internal enum class QuickAction { Copy, Quote, Edit, Fork, More }

/**
 * Whether a completed AI reply renders its compact bottom action bar.
 * Hidden while streaming, while the turn is still live, for blank text, during multi-select forwarding or in-place
 * text selection, inside share-card captures, or when no [MessageMenuState] host is attached.
 */
internal fun replyBarVisible(
    target: MessageTarget,
    streaming: Boolean,
    liveAnswerId: String?,
    picking: Boolean,
    selecting: Boolean,
    inPicture: Boolean,
    hasMenu: Boolean,
): Boolean = hasMenu &&
    !inPicture &&
    !streaming &&
    (liveAnswerId == null || target.id != liveAnswerId) &&
    !picking &&
    !selecting &&
    target.text.isNotBlank()

/** Ordered quick actions under a completed AI reply: Copy, Quote (when writable), Fork (when forkable), More. */
internal fun replyQuickActions(
    target: MessageTarget,
    canQuote: Boolean,
    canFork: Boolean,
): List<QuickAction> {
    if (target.text.isBlank()) return emptyList()
    return buildList {
        add(QuickAction.Copy)
        if (canQuote) add(QuickAction.Quote)
        if (canFork && Rewind.forkable(target.canonicalId)) add(QuickAction.Fork)
        add(QuickAction.More)
    }
}

/**
 * Whether a sent user bubble is eligible to show or toggle a compact bottom action bar.
 * Outbox/unsent/held bubbles (`pending != null` or `!menuEnabled`) are never eligible.
 */
internal fun userBubbleCanShowActionBar(
    target: MessageTarget,
    menuEnabled: Boolean,
    streaming: Boolean,
    picking: Boolean,
    selecting: Boolean,
    inPicture: Boolean,
    hasMenu: Boolean,
): Boolean = hasMenu &&
    menuEnabled &&
    target.pending == null &&
    !streaming &&
    !picking &&
    !selecting &&
    !inPicture &&
    target.text.isNotBlank()

/** Latest sent user bubble pins its action bar; historical sent user bubbles reveal it when toggled open. */
internal fun userBubbleActionBarVisible(
    canShow: Boolean,
    isLatest: Boolean,
    expanded: Boolean,
): Boolean = canShow && (isLatest || expanded)

/** Ordered quick actions under a sent user bubble: Copy, Quote (when writable), Edit (when writable), More. */
internal fun userQuickActions(
    target: MessageTarget,
    canQuote: Boolean,
    canEdit: Boolean,
): List<QuickAction> {
    if (target.text.isBlank() || target.pending != null) return emptyList()
    return buildList {
        add(QuickAction.Copy)
        if (canQuote) add(QuickAction.Quote)
        if (canEdit) add(QuickAction.Edit)
        add(QuickAction.More)
    }
}

/** Whether historical user bubble [id] currently has its quick action bar expanded. */
@Composable
internal fun rememberUserBubbleActionsExpanded(menu: MessageMenuState?, id: String): Boolean {
    if (menu == null || id.isBlank()) return false
    val expanded by remember(menu, id) { derivedStateOf { menu.expandedUserBubbleId == id } }
    return expanded
}

/**
 * Merged footer under a completed AI reply (#5411): compact low-contrast action buttons on the left (Copy with 1.5s
 * checkmark, Quote when writable, Fork when forkable, More) and timestamp + usage summary on the right.
 * Falls back to the plain [ReplyUsageFooter] when no [MessageMenuState] host is attached.
 */
@Composable
internal fun ReplyActionFooter(
    item: Item,
    target: MessageTarget,
    streaming: Boolean,
    usage: ReplyUsageView?,
) {
    val menu = LocalChatRowActions.current?.menu
    val liveAnswerId = LocalLiveAnswerId.current
    val inPicture = LocalInPicture.current
    val picking = menu?.forwardPick?.selected != null
    val selecting = rememberSelecting(menu, target.id)
    val showBar = replyBarVisible(target, streaming, liveAnswerId, picking, selecting, inPicture, menu != null)
    if (!showBar) {
        if (menu == null && usage != null && !streaming && (liveAnswerId == null || item.id != liveAnswerId) && !inPicture) {
            ReplyUsageFooter(item, usage)
        }
        return
    }
    val activeMenu = menu ?: return
    val actions = remember(target, activeMenu.quote != null, activeMenu.fork != null) {
        replyQuickActions(target, canQuote = activeMenu.quote != null, canFork = activeMenu.fork != null)
    }
    if (actions.isEmpty()) return
    var usageOpen by remember(item.id) { mutableStateOf(false) }
    val locale = currentLocale
    val time = remember(item.ts, locale) { item.ts?.let { userBubbleTime(it, locale) } }
    DisableSelection {
        InterfaceContent {
            Row(
                Modifier
                    .fillMaxWidth()
                    .padding(top = Tokens.Space.xs)
                    .testTag("reply-action-bar-${target.id}"),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                QuickActionRow(
                    actions = actions,
                    target = target,
                    menu = activeMenu,
                    subtle = false,
                    tagPrefix = "reply-action-${target.id}",
                )
                if (time != null || usage != null) {
                    Spacer(Modifier.width(Tokens.Space.s))
                    Row(
                        Modifier.weight(1f),
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.sm, Alignment.End),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        if (time != null) {
                            Text(
                                time,
                                style = PersonaTheme.type.micro,
                                color = PersonaTheme.palette.ink3,
                                maxLines = 1,
                                softWrap = false,
                            )
                        }
                        if (usage != null) {
                            Text(
                                usage.label,
                                Modifier
                                    .weight(1f, fill = false)
                                    .clickable(role = Role.Button, onClickLabel = usage.actionLabel) { usageOpen = true },
                                style = PersonaTheme.type.micro,
                                color = PersonaTheme.palette.ink3,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
            }
        }
    }
    if (usageOpen && usage != null) {
        JSheet(onDismiss = { usageOpen = false }, scrollable = true) { ReplyUsageDetails(usage.lines) }
    }
}

/** Right-aligned compact quick action row under a sent user bubble (#5411, #18238). */
@Composable
internal fun UserBubbleActionBar(
    target: MessageTarget,
    menu: MessageMenuState,
) {
    val eligibility = menu.editEligibility?.invoke(target)
    val canEdit = eligibility?.showEditAction ?: (menu.edit != null)
    val editEnabled = eligibility?.let { it.canEditInPlace || it.isEditAsNew } ?: true
    val editAsNew = eligibility?.isEditAsNew == true
    val actions = remember(target, menu.quote != null, canEdit) {
        userQuickActions(target, canQuote = menu.quote != null, canEdit = canEdit)
    }
    if (actions.isEmpty()) return
    DisableSelection {
        InterfaceContent {
            QuickActionRow(
                actions = actions,
                target = target,
                menu = menu,
                subtle = true,
                tagPrefix = "user-action-${target.id}",
                editEnabled = editEnabled,
                editAsNew = editAsNew,
                modifier = Modifier.testTag("user-action-bar-${target.id}"),
            )
        }
    }
}

@Composable
private fun QuickActionRow(
    actions: List<QuickAction>,
    target: MessageTarget,
    menu: MessageMenuState,
    subtle: Boolean,
    tagPrefix: String,
    editEnabled: Boolean = true,
    editAsNew: Boolean = false,
    modifier: Modifier = Modifier,
) {
    val copy = rememberCopy()
    var copied by remember(target.id) { mutableStateOf(false) }
    var copiedTick by remember(target.id) { mutableIntStateOf(0) }
    LaunchedEffect(copiedTick) {
        if (copiedTick == 0) return@LaunchedEffect
        delay(COPY_FEEDBACK_MILLIS)
        copied = false
    }
    Row(
        modifier = modifier,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.flush),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        for (action in actions) {
            val isCopied = action == QuickAction.Copy && copied
            val icon = quickActionIcon(action, isCopied)
            val label = stringResource(quickActionLabel(action, isCopied, editAsNew = editAsNew))
            val actionEnabled = action != QuickAction.Edit || editEnabled
            val tint = if (isCopied) PersonaTheme.palette.positive else PersonaTheme.palette.ink3
            val iconAlpha = when {
                !actionEnabled -> 0.35f
                subtle && !isCopied -> USER_ACTION_BAR_ALPHA
                else -> 1f
            }
            QuickActionIconButton(
                icon = icon,
                label = label,
                tint = tint,
                alpha = iconAlpha,
                enabled = actionEnabled,
                tag = "$tagPrefix-${action.name.lowercase()}",
                onClick = {
                    when (action) {
                        QuickAction.Copy -> if (copy(target.text, "")) {
                            copied = true
                            copiedTick++
                        }
                        QuickAction.Quote -> menu.quote?.invoke(target)
                        QuickAction.Edit -> menu.editTarget?.invoke(target) ?: menu.edit?.invoke(target.editText)
                        QuickAction.Fork -> menu.fork?.invoke(target.canonicalId)
                        QuickAction.More -> menu.open(target)
                    }
                },
            )
        }
    }
}

@Composable
private fun QuickActionIconButton(
    icon: PhIcon,
    label: String,
    tint: androidx.compose.ui.graphics.Color,
    alpha: Float,
    tag: String,
    enabled: Boolean = true,
    onClick: () -> Unit,
) {
    val interaction = remember { MutableInteractionSource() }
    // Keep the 32dp visual circle and compact row height while guaranteeing Android's 48dp minimum touch target
    // horizontally (non-overlapping Tokens.MinTouch.android width) and vertically (unclipped clickable expansion; DS-06).
    Box(
        Modifier
            .width(Tokens.MinTouch.android)
            .height(Tokens.Space.Standard.xxl)
            .clickable(
                interactionSource = interaction,
                indication = null,
                enabled = enabled,
                role = Role.Button,
                onClickLabel = label,
                onClick = onClick,
            )
            .semantics { contentDescription = label }
            .testTag(tag),
        contentAlignment = Alignment.Center,
    ) {
        Box(
            Modifier
                .size(Tokens.Space.Standard.xxl)
                .clipDrawing(CircleShape)
                .indication(interaction, LocalIndication.current),
            contentAlignment = Alignment.Center,
        ) {
            JIcon(
                icon = icon,
                contentDescription = null,
                modifier = Modifier.stableAlpha(alpha),
                size = Tokens.Size.markS,
                tint = tint,
                decorative = true,
            )
        }
    }
}

private fun quickActionIcon(action: QuickAction, copied: Boolean): PhIcon = when (action) {
    QuickAction.Copy -> if (copied) PersonaIcons.done else PersonaIcons.copy
    QuickAction.Quote -> PersonaIcons.quote
    QuickAction.Edit -> PersonaIcons.edit
    QuickAction.Fork -> PersonaIcons.forkChat
    QuickAction.More -> PersonaIcons.more
}

private fun quickActionLabel(action: QuickAction, copied: Boolean, editAsNew: Boolean = false): Int = when (action) {
    QuickAction.Copy -> if (copied) R.string.chat_menu_copied else R.string.chat_menu_copy
    QuickAction.Quote -> R.string.chat_menu_quote
    QuickAction.Edit -> if (editAsNew) R.string.chat_menu_edit_as_new else R.string.chat_menu_edit
    QuickAction.Fork -> R.string.chat_menu_fork
    QuickAction.More -> R.string.chat_menu_more_actions
}

/**
 * Short tap on a historical sent user bubble toggles its compact action bar without stealing link clicks,
 * BubbleFold buttons, long presses (MessageMenu), swipe-to-quote, or scrolling.
 */
@Composable
internal fun Modifier.onUserBubbleTap(
    enabled: Boolean,
    key: Any?,
    onTap: () -> Unit,
): Modifier {
    if (!enabled) return this
    val linkMenu = LocalChatLinkMenu.current
    val currentOnTap by rememberUpdatedState(onTap)
    val actionLabel = stringResource(R.string.chat_menu_more_actions)
    return this
        .semantics {
            onClick(label = actionLabel) {
                currentOnTap()
                true
            }
        }
        .pointerInput(key, linkMenu) {
            awaitEachGesture {
                awaitFirstDown(requireUnconsumed = true)
                val up = withTimeoutOrNull(viewConfiguration.longPressTimeoutMillis) {
                    waitForUpOrCancellation()
                } ?: return@awaitEachGesture
                if (!up.isConsumed && linkMenu?.isPressingLink != true && linkMenu?.target == null) {
                    up.consume()
                    currentOnTap()
                }
            }
        }
}
