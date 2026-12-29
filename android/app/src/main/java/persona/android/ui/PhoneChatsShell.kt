package persona.android.ui

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.gestures.detectDragGesturesAfterLongPress
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.GridItemSpan
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Rect
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.boundsInRoot
import androidx.compose.ui.layout.onGloballyPositioned
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.unit.LayoutDirection
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LifecycleEventEffect
import androidx.navigation3.runtime.NavKey
import kotlin.math.roundToInt
import persona.android.R
import persona.core.contracts.api.SidebarNavigationState
import persona.core.contracts.api.canonicalSidebarPageKey
import persona.core.designsystem.Haptic
import persona.core.designsystem.JHue
import persona.core.designsystem.JIcon
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.PhoneChatsChoiceOption
import persona.core.designsystem.PhoneChatsChoiceSheet
import persona.core.designsystem.PhoneChatsCircleTrigger
import persona.core.designsystem.PhoneChatsCountPill
import persona.core.designsystem.PhoneChatsPillAction
import persona.core.designsystem.PhoneChatsSearchField
import persona.core.designsystem.PhoneChatsTabItem
import persona.core.designsystem.PhoneChatsTabStrip
import persona.core.designsystem.PhoneChatsTokens
import persona.core.designsystem.SidebarIconColors
import persona.core.designsystem.Tokens
import persona.core.designsystem.hue
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.core.designsystem.rememberHaptics
import persona.core.domain.navigation.PhoneBarOrder
import persona.core.domain.navigation.PhoneChatScope
import persona.core.navigation.AgentsRoute
import persona.core.navigation.AppTab
import persona.core.navigation.AssistantRoute
import persona.core.navigation.CoreTasksRoute
import persona.core.navigation.InboxRoute
import persona.core.navigation.KnowledgeRoute
import persona.android.navigation.ShellPosition
import persona.android.navigation.SidebarPageRoots
import persona.android.navigation.SidebarRootHosts
import persona.android.navigation.assistantHomeTarget
import persona.android.navigation.replaceBackStack
import persona.core.contracts.SessionKey
import persona.core.navigation.ChatRoute
import persona.core.navigation.ConversationKind
import persona.core.navigation.InteractionRoute
import persona.core.navigation.LarkMessagesRoute
import persona.core.navigation.OverviewRoute
import persona.core.navigation.PersonalTodosRoute
import persona.core.navigation.PublishedPagesRoute
import persona.core.navigation.SidebarScheduleRoute
import persona.core.navigation.HomeTerminalRoute
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.consumeWindowInsets
import androidx.compose.foundation.layout.ime
import androidx.compose.foundation.layout.navigationBars
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.State
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.platform.LocalContext
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.designsystem.JPhoneHistoryOverlay
import persona.core.designsystem.JShellDrawer
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.LocalPhoneChatsEnabled
import persona.feature.assistant.AssistantSidebarAction
import persona.feature.assistant.AssistantSidebarHost
import persona.feature.assistant.LocalPhoneChatsResumeHost
import persona.feature.assistant.PhoneChatResumeController
import persona.feature.assistant.PhoneChatResumeStore
import persona.feature.assistant.PhoneChatsResumeHost

/**
 * Explicit target for restoring the embedded Assistant home when exiting **Chats first** (#49228):
 * distinguishes keeping the existing saveable conversation untouched from reopening Starter or a specific session.
 */
internal sealed interface RegularAssistantRestoreTarget {
    /** Leave the embedded Assistant home's current saveable conversation untouched. */
    data object KeepCurrent : RegularAssistantRestoreTarget
    /** Restore the blank/new-chat Starter screen. */
    data object Starter : RegularAssistantRestoreTarget
    /** Restore a specific embedded Assistant conversation key. */
    data class Conversation(val key: SessionKey) : RegularAssistantRestoreTarget
}

/**
 * Snapshot of the regular-layout navigation state captured before entering the **Chats first** trial so turning
 * the trial off restores the user's previous tab, per-tab stacks, Persona root host, and embedded assistant
 * state losslessly before resuming `ShellPosition` persistence (#49172, #49228).
 */
internal data class RegularShellNavigationSnapshot(
    val selectedTab: AppTab,
    val personaRoot: NavKey,
    val personaStack: List<NavKey>,
    val assistantStack: List<NavKey>,
    val agentsStack: List<NavKey>,
    val assistantTarget: RegularAssistantRestoreTarget,
)

internal fun regularAssistantSnapshotTarget(
    active: SessionKey?,
    starterInFront: Boolean,
): RegularAssistantRestoreTarget = when {
    active != null -> RegularAssistantRestoreTarget.Conversation(active)
    starterInFront -> RegularAssistantRestoreTarget.Starter
    else -> RegularAssistantRestoreTarget.KeepCurrent
}

/**
 * Pure transition action computed when compact-phone **Chats first** [enabled] changes.
 * Initial composition ([previousEnabled] == null) never overrides cold-start deep links.
 */
internal enum class PhoneChatsModeTransition {
    None,
    EnteredTrial,
    ExitedTrial,
}

internal fun resolvePhoneChatsModeTransition(
    previousEnabled: Boolean?,
    enabled: Boolean,
): PhoneChatsModeTransition = when {
    previousEnabled == null -> PhoneChatsModeTransition.None
    !previousEnabled && enabled -> PhoneChatsModeTransition.EnteredTrial
    previousEnabled && !enabled -> PhoneChatsModeTransition.ExitedTrial
    else -> PhoneChatsModeTransition.None
}

/**
 * Returns true only when the shell is stably in regular mode (not on the `true -> false` exit frame and not while
 * rollback restoration is in flight) so pre-trial snapshots are never overwritten with trial-mode state (#49228).
 */
internal fun shouldCaptureRegularNavigationSnapshot(
    seenEnabled: Boolean?,
    enabled: Boolean,
    persistencePaused: Boolean,
): Boolean = !enabled && !persistencePaused && seenEnabled != true

internal fun applyRegularAssistantRestore(
    target: RegularAssistantRestoreTarget,
    sidebar: AssistantSidebarHost,
    onSelectConversation: (SessionKey) -> Unit,
) {
    when (target) {
        RegularAssistantRestoreTarget.KeepCurrent -> Unit
        RegularAssistantRestoreTarget.Starter -> sidebar.action = AssistantSidebarAction.NewConversation
        is RegularAssistantRestoreTarget.Conversation -> onSelectConversation(target.key)
    }
}

/**
 * Restores a regular-layout navigation state when exiting the **Chats first** trial:
 * prefers the in-session [snapshot] captured before entering the trial, and falls back to persisted [savedPosition]
 * when the app was cold-started inside the trial. Non-home Persona routes (Agent drill-downs, Inbox-sourced chats,
 * or non-embedded assistant builds) are restored as navigation entries rather than forced into the embedded home.
 */
internal fun restoreRegularNavigationState(
    snapshot: RegularShellNavigationSnapshot?,
    savedPosition: ShellPosition,
    embeddedAssistant: Boolean,
    conversationKind: (SessionKey) -> ConversationKind?,
    hosts: SidebarRootHosts,
    pageRoots: SidebarPageRoots,
    assistantStack: MutableList<NavKey>,
    agentsStack: MutableList<NavKey>,
    stacks: MutableMap<AppTab, MutableList<NavKey>>,
    onShowHost: (NavKey, List<NavKey>) -> Unit,
    onSelectTab: (AppTab) -> Unit,
    onRestoreAssistant: (RegularAssistantRestoreTarget) -> Unit,
) {
    if (snapshot != null) {
        val restoredAssistant = snapshot.assistantStack.ifEmpty { listOf(AssistantRoute) }
        replaceBackStack(assistantStack, restoredAssistant)
        val restoredAgents = snapshot.agentsStack.ifEmpty { listOf(AgentsRoute) }
        replaceBackStack(agentsStack, restoredAgents)
        if (snapshot.personaRoot == AssistantRoute) {
            hosts.showConversation()
            stacks[AppTab.Persona] = assistantStack
            pageRoots.adoptVisible(AssistantRoute)
        } else {
            val hostEntries = snapshot.personaStack.ifEmpty { listOf(snapshot.personaRoot) }
            onShowHost(snapshot.personaRoot, hostEntries)
            pageRoots.adoptVisible(snapshot.personaRoot)
        }
        onRestoreAssistant(snapshot.assistantTarget)
        onSelectTab(snapshot.selectedTab)
        return
    }
    // Cold-started in trial and then switched off: reconstruct regular stacks from persisted ShellPosition,
    // classifying any saved Persona ChatRoute with assistantHomeTarget so Inbox-sourced or Agent drill-down
    // routes remain navigation entries instead of hijacking the embedded Assistant home (#49228).
    val savedPersonaChat = savedPosition.chats[AppTab.Persona]
    val embeddedHomeKey = savedPersonaChat?.let { assistantHomeTarget(it, embeddedAssistant, conversationKind) }
    val personaRoutes = buildList<NavKey> {
        add(AssistantRoute)
        if (savedPersonaChat != null && embeddedHomeKey == null) add(savedPersonaChat)
    }
    replaceBackStack(assistantStack, personaRoutes)
    val agentsRoutes = buildList<NavKey> {
        add(AgentsRoute)
        savedPosition.chats[AppTab.Agents]?.let(::add)
    }
    replaceBackStack(agentsStack, agentsRoutes)
    hosts.showConversation()
    stacks[AppTab.Persona] = assistantStack
    pageRoots.adoptVisible(AssistantRoute)
    val assistantTarget = embeddedHomeKey?.let(RegularAssistantRestoreTarget::Conversation)
        ?: RegularAssistantRestoreTarget.KeepCurrent
    onRestoreAssistant(assistantTarget)
    onSelectTab(savedPosition.tab)
}

/** Compact-phone Chats-first shell runtime extracted from PersonaShell to keep Root.kt within the Compose budget. */
@Stable
internal class PhoneChatsShellRuntime(
    val active: State<Boolean>,
    val resume: PhoneChatResumeController,
    val editor: PhoneBarEditorState,
    val moreShown: MutableState<Boolean>,
    val persistencePaused: MutableState<Boolean>,
    val regularSnapshot: MutableState<RegularShellNavigationSnapshot?>,
    val seenEnabled: MutableState<Boolean?>,
) {
    val enabled: Boolean get() = active.value
    val suppressesShellPositionWrites: Boolean
        get() = active.value || persistencePaused.value || seenEnabled.value == true
}

@Composable
internal fun rememberPhoneChatsShellRuntime(regular: Boolean, agentConsole: Boolean): PhoneChatsShellRuntime {
    val context = LocalContext.current
    val pref = LocalAppStyleStore.current?.phoneChats?.collectAsState()?.value == true
    val active = rememberUpdatedState(!regular && !agentConsole && pref)
    val store = remember(context) { PhoneChatResumeStore(context) }
    val resume = remember(store) { PhoneChatResumeController(store) }
    val editor = remember { PhoneBarEditorState() }
    val moreShown = rememberSaveable { mutableStateOf(false) }
    val persistencePaused = remember { mutableStateOf(false) }
    val regularSnapshot = remember { mutableStateOf<RegularShellNavigationSnapshot?>(null) }
    val seenEnabled = remember { mutableStateOf<Boolean?>(null) }
    return remember(active, resume, editor, moreShown, persistencePaused, regularSnapshot, seenEnabled) {
        PhoneChatsShellRuntime(active, resume, editor, moreShown, persistencePaused, regularSnapshot, seenEnabled)
    }
}

@Composable
internal fun PhoneChatsModeController(
    runtime: PhoneChatsShellRuntime,
    enabled: Boolean,
    automation: Boolean,
    demo: Boolean,
    sidebar: AssistantSidebarHost,
    captureRegularNavigation: () -> RegularShellNavigationSnapshot,
    restoreRegularNavigation: (RegularShellNavigationSnapshot?) -> Unit,
    onSelectTab: (AppTab) -> Unit,
) {
    // Keep the regular-layout navigation snapshot fresh only when stably in regular mode. On the true -> false
    // exit composition frame, seenEnabled is still true so the pre-trial snapshot is preserved intact for rollback.
    if (shouldCaptureRegularNavigationSnapshot(runtime.seenEnabled.value, enabled, runtime.persistencePaused.value)) {
        runtime.regularSnapshot.value = captureRegularNavigation()
    }
    LaunchedEffect(enabled) {
        val transition = resolvePhoneChatsModeTransition(runtime.seenEnabled.value, enabled)
        when (transition) {
            PhoneChatsModeTransition.None -> {
                runtime.seenEnabled.value = enabled
            }
            PhoneChatsModeTransition.EnteredTrial -> {
                runtime.seenEnabled.value = true
                runtime.moreShown.value = false
                if (sidebar.opened.value) sidebar.opened.value = false
                onSelectTab(AppTab.Persona)
            }
            PhoneChatsModeTransition.ExitedTrial -> {
                runtime.persistencePaused.value = true
                try {
                    runtime.moreShown.value = false
                    runtime.editor.cancel()
                    if (sidebar.opened.value) sidebar.opened.value = false
                    if (!automation && !demo) {
                        restoreRegularNavigation(runtime.regularSnapshot.value)
                    }
                    runtime.seenEnabled.value = false
                } finally {
                    runtime.persistencePaused.value = false
                }
            }
        }
    }
}

@Composable
internal fun PhoneChatsShellHost(
    runtime: PhoneChatsShellRuntime,
    session: ShellSession,
    currentAssistant: persona.core.contracts.api.CurrentAssistant,
    hubFeatures: Set<String>,
    modulePlaces: Set<kotlin.reflect.KClass<out NavKey>>,
    healthModuleOn: Boolean,
    homeTerminalEnabled: Boolean,
    publishedPagesEnabled: Boolean,
    showLarkMessages: Boolean,
    todosSupported: Boolean,
    badges: Map<AppTab, Int>,
    agentNeeds: Int,
    inboxUnread: Int,
    todoCount: Int,
    othersWaiting: Boolean,
    topPages: List<ShellSidebarPage>,
    selected: AppTab,
    visible: NavKey?,
    visibleRoot: NavKey,
    personaStackSize: Int,
    agentsStackSize: Int,
    assistantStackSize: Int,
    regular: Boolean,
    merged: Boolean,
    settingsOpened: Boolean,
    automation: Boolean,
    captureRegularNavigation: () -> RegularShellNavigationSnapshot,
    restoreRegularNavigation: (RegularShellNavigationSnapshot?) -> Unit,
    onSelectTab: (AppTab) -> Unit,
    sidebar: AssistantSidebarHost,
    onDismissSidebar: () -> Unit,
    onShowAssistantHome: () -> Unit,
    onSelectAgents: () -> Unit,
    onSidebarDestination: (NavKey) -> Unit,
    onOpenSettings: () -> Unit,
    sharedSidebar: @Composable (String, (() -> Unit)?) -> Unit,
    mergedSidebarKey: String,
    content: @Composable () -> Unit,
) {
    val enabled = runtime.enabled
    PhoneChatsModeController(
        runtime = runtime,
        enabled = enabled,
        automation = automation,
        demo = session.demo != null,
        sidebar = sidebar,
        captureRegularNavigation = captureRegularNavigation,
        restoreRegularNavigation = restoreRegularNavigation,
        onSelectTab = onSelectTab,
    )
    val scope = remember(session.identity, currentAssistant.id) {
        PhoneChatScope(session.identity, currentAssistant.id)
    }
    val resumeHost = remember(enabled, scope, runtime.resume) {
        if (enabled) PhoneChatsResumeHost(scope, runtime.resume) else null
    }
    val sidebarNavState = session.sidebarNavigation?.state?.collectAsStateWithLifecycle()?.value
        ?: SidebarNavigationState()
    val tasksRouting = shellTasksRouting(currentAssistant, hubFeatures, session)
    val catalog = if (enabled) {
        buildPhoneBarCatalog(
            scope = scope,
            savedBar = runtime.resume.bar,
            assistantBadge = badges[AppTab.Persona] ?: 0,
            agentNeeds = agentNeeds,
            inboxUnread = inboxUnread,
            todoCount = todoCount,
            showTodos = todosSupported,
            showPersonalTodos = tasksRouting.personalTodosAvailable,
            showSchedule = session.demo == null,
            showKnowledge = session.knowledge != null && (KnowledgeRoute::class in modulePlaces),
            showHealth = session.demo == null && healthModuleOn,
            showHomeTerminal = homeTerminalEnabled,
            showPublishedPages = publishedPagesEnabled,
            showLarkMessages = showLarkMessages,
            topPages = topPages,
            navigation = sidebarNavState,
        )
    } else null
    LaunchedEffect(enabled, scope) { if (enabled) runtime.resume.bind(scope) }
    LaunchedEffect(catalog) { if (catalog != null) runtime.editor.update(catalog) }

    val moreShown = runtime.moreShown.value
    val selectedTabId = when {
        moreShown -> PhoneBarOrder.MORE_ID
        selected == AppTab.Agents -> PhoneBarOrder.AGENTS_ID
        visible == OverviewRoute -> "home"
        visible == InboxRoute -> "inbox"
        visible == CoreTasksRoute -> "tasks"
        visible == PersonalTodosRoute -> "todos"
        visible == SidebarScheduleRoute -> "routines"
        visible == KnowledgeRoute -> "kb"
        visible == PublishedPagesRoute -> "published"
        visible == LarkMessagesRoute -> "messages"
        visible is HomeTerminalRoute -> "terminal"
        visible == AssistantRoute && sidebar.healthInFront -> "health"
        visible != null -> topPages.firstOrNull { it.destination == visible }?.item?.key?.let(::canonicalSidebarPageKey)
            ?: PhoneBarOrder.ASSISTANT_ID
        else -> PhoneBarOrder.ASSISTANT_ID
    }
    val density = LocalDensity.current
    val softKeyboardOpen = WindowInsets.ime.getBottom(density) >
        WindowInsets.navigationBars.getBottom(density) + (Tokens.MinTouch.android.value * density.density)
    val barVisible = enabled && !settingsOpened && !sidebar.opened.value && !softKeyboardOpen && (
        moreShown ||
            (selected == AppTab.Persona && personaStackSize <= 1) ||
            (selected == AppTab.Agents && agentsStackSize <= 1)
        )
    val openCard: (PhoneMoreCard) -> Unit = { card ->
        onDismissSidebar()
        when (val target = card.target) {
            PhoneMoreCard.Target.Chats -> {
                runtime.moreShown.value = false
                onShowAssistantHome()
            }
            PhoneMoreCard.Target.Agents -> {
                runtime.moreShown.value = false
                onSelectAgents()
            }
            PhoneMoreCard.Target.More -> runtime.moreShown.value = true
            PhoneMoreCard.Target.Health -> {
                runtime.moreShown.value = false
                onShowAssistantHome()
                sidebar.action = AssistantSidebarAction.Health
            }
            is PhoneMoreCard.Target.Place -> {
                runtime.moreShown.value = false
                onSidebarDestination(target.route)
            }
        }
    }
    BackHandler(enabled && moreShown && !runtime.editor.editing) { runtime.moreShown.value = false }
    CompositionLocalProvider(
        LocalPhoneChatsEnabled provides enabled,
        LocalPhoneChatsResumeHost provides resumeHost,
    ) {
        val shellBody: @Composable () -> Unit = {
            Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                Column(Modifier.fillMaxSize()) {
                    Box(
                        Modifier
                            .weight(1f)
                            .fillMaxWidth()
                            .then(if (barVisible) Modifier.consumeWindowInsets(WindowInsets.navigationBars) else Modifier),
                    ) {
                        content()
                        if (enabled && moreShown) {
                            PhoneMoreScreen(
                                editor = runtime.editor,
                                controller = runtime.resume,
                                waitingDot = othersWaiting,
                                onOpenHistory = { sidebar.opened.value = true },
                                onOpenSettings = onOpenSettings,
                                onOpenCard = openCard,
                            )
                        }
                    }
                    if (barVisible) {
                        PhoneChatsBottomBar(
                            editor = runtime.editor,
                            selectedTabId = selectedTabId,
                            onSelectCard = openCard,
                            onEnterMoreForBarEdit = { if (!runtime.moreShown.value) runtime.moreShown.value = true },
                        )
                    }
                }
                // Floating drag preview when dragging a shortcut from the bottom bar outside the More grid.
                if (enabled && !moreShown) {
                    val lifted = runtime.editor.draggingCard
                    if (lifted != null) {
                        PhoneBarDraggedOverlay(card = lifted, dragOffset = runtime.editor.dragOffset)
                    }
                }
            }
        }
        if (enabled) {
            JPhoneHistoryOverlay(
                opened = sidebar.opened.value,
                onDismiss = { sidebar.opened.value = false },
                dragEnabled = !runtime.editor.editing && (moreShown || (selected == AppTab.Persona && personaStackSize <= 1)),
                onOpen = { sidebar.opened.value = true },
                history = { sharedSidebar("phone-chats-history", null) },
                content = shellBody,
            )
        } else {
            JShellDrawer(
                sidebar.opened.value && (!merged || !regular),
                onDismiss = { sidebar.opened.value = false },
                dragEnabled = !regular && (if (merged) visible == visibleRoot else selected == AppTab.Persona && assistantStackSize <= 1),
                onOpen = { sidebar.opened.value = true },
                drawer = { if (!merged || !regular) sharedSidebar(if (merged) mergedSidebarKey else "shared-sidebar", null) },
                content = shellBody,
            )
        }
    }
}

@Composable
private fun PhoneBarDraggedOverlay(
    card: PhoneMoreCard,
    dragOffset: Offset,
) {
    val palette = PersonaTheme.palette
    val density = LocalDensity.current
    val halfWidth = with(density) { (Tokens.Size.box150 / 2).toPx() }
    val halfHeight = with(density) { (PhoneChatsTokens.cardHeight / 2).toPx() }
    Box(
        modifier = Modifier
            .offset {
                IntOffset(
                    (dragOffset.x - halfWidth).roundToInt(),
                    (dragOffset.y - halfHeight).roundToInt(),
                )
            }
            .size(width = Tokens.Size.box150, height = PhoneChatsTokens.cardHeight)
            .clip(RoundedCornerShape(PhoneChatsTokens.cardRadius))
            .background(palette.surface)
            .border(Tokens.Size.lineMedium, palette.accent, RoundedCornerShape(PhoneChatsTokens.cardRadius))
            .padding(PhoneChatsTokens.inset),
    ) {
        Text(
            text = card.title,
            style = PersonaTheme.type.headline,
            color = palette.ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        JIcon(
            icon = card.icon,
            contentDescription = null,
            size = PhoneChatsTokens.cardIconSize,
            tint = palette.hue(card.hue).dot,
            modifier = Modifier.align(Alignment.BottomStart),
        )
    }
}

/** One destination card in the compact-phone **Chats first** More grid and bottom shortcut bar (#49077). */
@Immutable
internal data class PhoneMoreCard(
    val id: String,
    val title: String,
    val icon: PhIcon,
    val hue: JHue,
    val count: Int = 0,
    val needs: Boolean = false,
    val target: Target,
    val putAway: Boolean = false,
) {
    sealed interface Target {
        data object Chats : Target
        data object Agents : Target
        data object More : Target
        data object Health : Target
        data class Place(val route: NavKey) : Target
    }
}

/** Snapshot of all destinations available to the Chats-first More grid and bottom shortcut bar. */
@Immutable
internal data class PhoneBarCatalog(
    val scope: PhoneChatScope,
    val main: List<PhoneMoreCard>,
    val away: List<PhoneMoreCard>,
    val initial: PhoneBarOrder,
    val chats: PhoneMoreCard,
    val more: PhoneMoreCard,
) {
    val byId: Map<String, PhoneMoreCard> = (main + away).associateBy { it.id }

    fun project(
        draft: PhoneBarOrder?,
        dragCardId: String?,
        dragSlot: Int?,
        query: String,
    ): Projection {
        val order = draft ?: initial
        val visible = order.visible.toMutableList()
        val full = visible.size >= PhoneBarOrder.CAPACITY
        if (dragCardId != null) {
            visible.removeAll { it == dragCardId }
            if (dragSlot != null) {
                visible.add(dragSlot.coerceIn(0, visible.size), dragCardId)
            }
        }
        val middle = visible.mapNotNull { byId[it] }
        val tabs = buildList(middle.size + 2) {
            add(chats)
            addAll(middle)
            add(more)
        }
        val visibleSet = visible.toSet()
        val mainRemainder = main.filterNot { it.id in visibleSet }
        val awayRemainder = away.filterNot { it.id in visibleSet }
        val waitingInMore = (mainRemainder + awayRemainder).any { it.needs && it.count > 0 }
        return Projection(
            main = matchingPhoneMoreCards(mainRemainder, query),
            away = matchingPhoneMoreCards(awayRemainder, query),
            tabs = tabs,
            full = full,
            waitingInMore = waitingInMore,
        )
    }

    @Immutable
    data class Projection(
        val main: List<PhoneMoreCard>,
        val away: List<PhoneMoreCard>,
        val tabs: List<PhoneMoreCard>,
        val full: Boolean,
        val waitingInMore: Boolean,
    )
}

internal fun matchingPhoneMoreCards(cards: List<PhoneMoreCard>, query: String): List<PhoneMoreCard> {
    val words = query.trim().split(Regex("\\s+")).filter { it.isNotEmpty() }
    if (words.isEmpty()) return cards
    return cards.filter { card ->
        words.all { word -> card.title.contains(word, ignoreCase = true) }
    }
}

/**
 * Transactional editor for the compact-phone **Chats first** bottom shortcut bar (aligned with iOS `PhoneBarEditor`
 * in #43491):
 * - Supports both long-press drag (grid -> strip, reorder on strip, pull up to return) and tap-based controls.
 * - Changes stay in a local [draft] until [confirm] (Done) commits them to [PhoneChatResumeController].
 * - [cancel] (Cancel, Back, backgrounding/interruption, or switching pairing/assistant) discards unsaved edits.
 */
@Stable
internal class PhoneBarEditorState {
    var catalog: PhoneBarCatalog? by mutableStateOf(null)
        private set

    var editing: Boolean by mutableStateOf(false)
        private set

    var draft: PhoneBarOrder? by mutableStateOf(null)
        private set

    var query: String by mutableStateOf("")

    var adjusting: PhoneMoreCard? by mutableStateOf(null)

    var quickUnpinning: PhoneMoreCard? by mutableStateOf(null)

    var draggingCard: PhoneMoreCard? by mutableStateOf(null)
        private set

    var dragFromBar: Boolean by mutableStateOf(false)
        private set

    var dragOffset: Offset by mutableStateOf(Offset.Zero)
        private set

    var dragSlot: Int? by mutableStateOf(null)
        private set

    var stripBounds: Rect by mutableStateOf(Rect.Zero)

    internal var startedEditingFromDrag = false
        private set

    val projection: PhoneBarCatalog.Projection?
        get() = catalog?.project(draft, draggingCard?.id, dragSlot, query)

    fun update(next: PhoneBarCatalog) {
        val switched = catalog?.scope != next.scope
        if (switched || catalog?.initial != next.initial) {
            reset()
        }
        catalog = next
        if (switched) query = ""
    }

    fun startEdit() {
        val current = catalog ?: return
        if (editing) return
        draft = current.initial
        editing = true
        query = ""
        adjusting = null
        quickUnpinning = null
    }

    fun cancel() {
        reset()
    }

    fun confirm(controller: PhoneChatResumeController): Boolean {
        val current = catalog ?: run { reset(); return false }
        val activeDraft = draft ?: run { reset(); return false }
        if (draggingCard != null) {
            reset()
            return false
        }
        if (activeDraft != current.initial) {
            controller.saveBar(activeDraft.all, current.scope)
        }
        reset()
        return true
    }

    /** Immediately removes a shortcut from the bar outside edit mode (quick menu action). */
    fun quickUnpin(card: PhoneMoreCard, controller: PhoneChatResumeController): Boolean {
        if (editing) return false
        val current = catalog ?: return false
        if (!current.initial.canMove(card.id)) return false
        val updated = current.initial.placed(card.id, null) ?: return false
        controller.saveBar(updated.all, current.scope)
        quickUnpinning = null
        return true
    }

    fun canMove(card: PhoneMoreCard): Boolean = catalog?.initial?.canMove(card.id) == true

    fun choose(card: PhoneMoreCard): Boolean {
        val activeDraft = draft ?: return false
        if (!canMove(card)) return false
        if (card.id in activeDraft.visible) {
            adjusting = card
            return true
        }
        val placed = activeDraft.placed(card.id, activeDraft.visible.size) ?: return false
        draft = placed
        return true
    }

    fun canStep(card: PhoneMoreCard, delta: Int): Boolean {
        val visible = draft?.visible ?: return false
        val index = visible.indexOf(card.id)
        return index >= 0 && (index + delta) in visible.indices
    }

    fun step(card: PhoneMoreCard, delta: Int): Boolean {
        val activeDraft = draft ?: return false
        val index = activeDraft.visible.indexOf(card.id)
        if (index < 0) return false
        val target = index + delta
        if (target !in activeDraft.visible.indices) return false
        val placed = activeDraft.placed(card.id, target) ?: return false
        draft = placed
        return true
    }

    fun removeFromBar(card: PhoneMoreCard): Boolean {
        val activeDraft = draft ?: return false
        val placed = activeDraft.placed(card.id, null) ?: return false
        draft = placed
        if (adjusting?.id == card.id) adjusting = null
        return true
    }

    fun beginDrag(card: PhoneMoreCard, fromBar: Boolean, rootPosition: Offset) {
        val current = catalog ?: return
        if (!current.initial.canMove(card.id)) return
        if (!fromBar && (draft ?: current.initial).visible.size >= PhoneBarOrder.CAPACITY) return
        startedEditingFromDrag = !editing
        if (!editing) startEdit()
        draggingCard = card
        dragFromBar = fromBar
        dragOffset = rootPosition
        dragSlot = draft?.visible?.indexOf(card.id)?.takeIf { it >= 0 }
    }

    fun updateDrag(rootPosition: Offset, snapDistancePx: Float, rtl: Boolean) {
        val card = draggingCard ?: return
        val activeDraft = draft ?: return
        dragOffset = rootPosition
        val strip = stripBounds
        if (strip.width <= 0f) return
        val others = activeDraft.visible.count { it != card.id }
        val cellWidth = (strip.width / (others + 3).coerceAtLeast(3))
        dragSlot = PhoneBarOrder.slotAt(
            x = rootPosition.x,
            y = rootPosition.y,
            stripLeft = strip.left,
            stripTop = strip.top,
            stripRight = strip.right,
            stripBottom = strip.bottom,
            snapDistance = snapDistancePx,
            cellWidth = cellWidth,
            others = others,
            rtl = rtl,
        )
    }

    fun endDrag(cancelled: Boolean) {
        val card = draggingCard ?: return
        val current = catalog
        val activeDraft = draft
        if (!cancelled && activeDraft != null) {
            val targetSlot = dragSlot
            val next = if (targetSlot != null) {
                activeDraft.placed(card.id, targetSlot)
            } else if (dragFromBar) {
                activeDraft.placed(card.id, null)
            } else {
                null
            }
            if (next != null) draft = next
        }
        draggingCard = null
        dragSlot = null
        dragFromBar = false
        if (startedEditingFromDrag && (cancelled || draft == current?.initial)) {
            editing = false
            draft = null
        }
        startedEditingFromDrag = false
    }

    private fun reset() {
        editing = false
        draft = null
        adjusting = null
        quickUnpinning = null
        draggingCard = null
        dragSlot = null
        dragFromBar = false
        startedEditingFromDrag = false
    }
}

/**
 * Builds the [PhoneBarCatalog] from the shell's live destinations without mutating shared sidebar preferences.
 * Agents is always included directly in More (unless explicitly omitted), matching iOS `PhoneBarCatalog`.
 */
@Composable
internal fun buildPhoneBarCatalog(
    scope: PhoneChatScope,
    savedBar: List<String>?,
    assistantBadge: Int,
    agentNeeds: Int,
    inboxUnread: Int,
    todoCount: Int,
    showTodos: Boolean,
    showPersonalTodos: Boolean,
    showSchedule: Boolean,
    showKnowledge: Boolean,
    showHealth: Boolean,
    showHomeTerminal: Boolean,
    showPublishedPages: Boolean,
    showLarkMessages: Boolean,
    topPages: List<ShellSidebarPage>,
    navigation: SidebarNavigationState,
): PhoneBarCatalog {
    val omitted = navigation.sidebarOmitted.mapTo(HashSet()) { canonicalSidebarPageKey(it) }
    val hidden = navigation.prefs.hidden.mapTo(HashSet()) { canonicalSidebarPageKey(it) }
    val main = mutableListOf<PhoneMoreCard>()
    val away = mutableListOf<PhoneMoreCard>()
    fun register(card: PhoneMoreCard) {
        val canonical = canonicalSidebarPageKey(card.id)
        if (canonical in omitted) return
        if (canonical in hidden) away += card.copy(putAway = true) else main += card
    }
    // Agents is always directly reachable in More unless explicitly omitted.
    register(
        PhoneMoreCard(
            id = PhoneBarOrder.AGENTS_ID,
            title = stringResource(R.string.app_tab_agents),
            icon = PersonaIcons.agents,
            hue = JHue.Indigo,
            count = agentNeeds,
            needs = true,
            target = PhoneMoreCard.Target.Agents,
        ),
    )
    register(
        PhoneMoreCard(
            id = "home",
            title = stringResource(persona.feature.assistant.R.string.assistant_overview_title),
            icon = PersonaIcons.home,
            hue = SidebarIconColors.builtinHue("home") ?: JHue.Amber,
            target = PhoneMoreCard.Target.Place(OverviewRoute),
        ),
    )
    register(
        PhoneMoreCard(
            id = "inbox",
            title = stringResource(persona.feature.assistant.R.string.assistant_origin_inbox),
            icon = PersonaIcons.inbox,
            hue = SidebarIconColors.builtinHue("inbox") ?: JHue.Orange,
            count = inboxUnread,
            needs = true,
            target = PhoneMoreCard.Target.Place(InboxRoute),
        ),
    )
    if (showTodos) {
        register(
            PhoneMoreCard(
                id = "tasks",
                title = stringResource(persona.feature.assistant.R.string.assistant_tasks),
                icon = PersonaIcons.goal,
                hue = SidebarIconColors.builtinHue("tasks") ?: JHue.Pink,
                count = todoCount,
                needs = true,
                target = PhoneMoreCard.Target.Place(CoreTasksRoute),
            ),
        )
        if (showPersonalTodos) {
            register(
                PhoneMoreCard(
                    id = "todos",
                    title = stringResource(persona.feature.assistant.R.string.assistant_personal_todos),
                    icon = PersonaIcons.todo,
                    hue = SidebarIconColors.builtinHue("todos") ?: JHue.Teal,
                    target = PhoneMoreCard.Target.Place(PersonalTodosRoute),
                ),
            )
        }
    }
    if (showSchedule) {
        register(
            PhoneMoreCard(
                id = "routines",
                title = stringResource(persona.feature.assistant.R.string.assistant_info_schedule),
                icon = PersonaIcons.schedule,
                hue = SidebarIconColors.builtinHue("routines") ?: JHue.Purple,
                target = PhoneMoreCard.Target.Place(SidebarScheduleRoute),
            ),
        )
    }
    if (showKnowledge) {
        register(
            PhoneMoreCard(
                id = "kb",
                title = stringResource(persona.feature.assistant.R.string.assistant_info_knowledge),
                icon = PersonaIcons.knowledge,
                hue = SidebarIconColors.builtinHue("kb") ?: JHue.Indigo,
                target = PhoneMoreCard.Target.Place(KnowledgeRoute),
            ),
        )
    }
    if (showHealth) {
        register(
            PhoneMoreCard(
                id = "health",
                title = stringResource(persona.feature.assistant.R.string.assistant_health),
                icon = PersonaIcons.health,
                hue = SidebarIconColors.builtinHue("health") ?: JHue.Pink,
                target = PhoneMoreCard.Target.Health,
            ),
        )
    }
    if (showHomeTerminal) {
        register(
            PhoneMoreCard(
                id = "terminal",
                title = stringResource(persona.feature.assistant.R.string.assistant_terminal),
                icon = PersonaIcons.terminal,
                hue = SidebarIconColors.builtinHue("terminal") ?: JHue.Gray,
                target = PhoneMoreCard.Target.Place(HomeTerminalRoute()),
            ),
        )
    }
    if (showPublishedPages) {
        register(
            PhoneMoreCard(
                id = "published",
                title = stringResource(persona.core.designsystem.R.string.designsystem_web_publishing_page_title),
                icon = PersonaIcons.servedPage,
                hue = SidebarIconColors.builtinHue("published") ?: JHue.Blue,
                target = PhoneMoreCard.Target.Place(PublishedPagesRoute),
            ),
        )
    }
    topPages.forEach { page ->
        val id = canonicalSidebarPageKey(page.item.key)
        if (id == PhoneBarOrder.MESSAGES_ID && !showLarkMessages) return@forEach
        register(
            PhoneMoreCard(
                id = id,
                title = page.item.label,
                icon = page.item.icon,
                hue = page.item.iconHue ?: SidebarIconColors.builtinHue(id) ?: JHue.Teal,
                count = page.item.badge,
                needs = false,
                target = PhoneMoreCard.Target.Place(page.destination),
            ),
        )
    }
    val available = (main + away).mapTo(HashSet()) { it.id }
    val defaultOrder = savedBar ?: listOf("agents", "inbox", "tasks").filter { it in available }
    val initial = PhoneBarOrder.create(defaultOrder, available, messages = showLarkMessages)
    val chatsCard = PhoneMoreCard(
        id = PhoneBarOrder.ASSISTANT_ID,
        title = stringResource(R.string.app_phone_chats_tab_chats),
        icon = PersonaIcons.conversation,
        hue = JHue.Blue,
        count = assistantBadge,
        needs = true,
        target = PhoneMoreCard.Target.Chats,
    )
    val moreCard = PhoneMoreCard(
        id = PhoneBarOrder.MORE_ID,
        title = stringResource(R.string.app_phone_chats_tab_more),
        icon = PersonaIcons.allMachines,
        hue = JHue.Gray,
        target = PhoneMoreCard.Target.More,
    )
    return PhoneBarCatalog(
        scope = scope,
        main = main,
        away = away,
        initial = initial,
        chats = chatsCard,
        more = moreCard,
    )
}

/**
 * Renders the **Chats first** bottom shortcut strip with TalkBack labels, drag-bounds measurement, and quick
 * unpin / transactional edit tap handling.
 */
@Composable
internal fun PhoneChatsBottomBar(
    editor: PhoneBarEditorState,
    selectedTabId: String,
    onSelectCard: (PhoneMoreCard) -> Unit,
    modifier: Modifier = Modifier,
    onEnterMoreForBarEdit: () -> Unit = {},
) {
    val projection = editor.projection ?: return
    val waitingSpoken = stringResource(R.string.app_phone_chats_waiting_in_more)
    val editingSpoken = stringResource(R.string.app_phone_chats_tab_editing)
    val resources = androidx.compose.ui.platform.LocalResources.current
    val items = projection.tabs.map { card ->
        val spokenParts = buildList {
            add(card.title)
            if (card.id == PhoneBarOrder.MORE_ID && projection.waitingInMore) {
                add(waitingSpoken)
            } else if (card.count > 0) {
                if (card.needs) {
                    add(resources.getString(R.string.app_phone_chats_tab_needs_count, card.count))
                } else {
                    add(card.count.toString())
                }
            }
            if (editor.editing && editor.canMove(card)) {
                add(editingSpoken)
            }
        }
        PhoneChatsTabItem(
            id = card.id,
            title = card.title,
            icon = card.icon,
            badge = if (card.needs) card.count else 0,
            selected = card.id == selectedTabId,
            movable = editor.canMove(card),
            spokenLabel = spokenParts.joinToString(", "),
            testTag = "phone-tab-${card.id}",
        )
    }
    val density = LocalDensity.current
    val rtl = LocalLayoutDirection.current == LayoutDirection.Rtl
    val snapDistancePx = with(density) { PhoneChatsTokens.snapDistance.toPx() }
    val haptics = rememberHaptics()
    var barDragMoved by remember { mutableStateOf(false) }
    var barDragOrigin by remember { mutableStateOf(Offset.Zero) }
    val barDragMoveSlopPx = with(density) { Tokens.Space.s.toPx() }
    PhoneChatsTabStrip(
        items = items,
        editing = editor.editing,
        liftedId = editor.draggingCard?.id,
        onSelect = { item ->
            val card = projection.tabs.firstOrNull { it.id == item.id } ?: return@PhoneChatsTabStrip
            if (editor.editing) {
                if (editor.canMove(card)) editor.choose(card)
            } else {
                onSelectCard(card)
            }
        },
        onLongPress = { item ->
            val card = projection.tabs.firstOrNull { it.id == item.id } ?: return@PhoneChatsTabStrip
            if (!editor.editing && editor.canMove(card)) {
                editor.quickUnpinning = card
            }
        },
        onDragStart = { item, rootOffset ->
            val card = projection.tabs.firstOrNull { it.id == item.id } ?: return@PhoneChatsTabStrip
            if (editor.canMove(card)) {
                barDragMoved = false
                barDragOrigin = rootOffset
                haptics(Haptic.Tap)
                editor.beginDrag(card, fromBar = true, rootPosition = rootOffset)
            }
        },
        onDragMove = { rootOffset ->
            if (!barDragMoved) {
                val dx = rootOffset.x - barDragOrigin.x
                val dy = rootOffset.y - barDragOrigin.y
                if (kotlin.math.hypot(dx.toDouble(), dy.toDouble()) > barDragMoveSlopPx) {
                    barDragMoved = true
                }
            }
            editor.updateDrag(rootOffset, snapDistancePx, rtl)
        },
        onDragEnd = { cancelled ->
            val dragged = editor.draggingCard
            val wasEditingBeforeDrag = !editor.startedEditingFromDrag
            if (!cancelled && !barDragMoved && !wasEditingBeforeDrag && dragged != null) {
                // Stationary long-press outside edit mode opens the quick Return to More / Edit sheet.
                editor.endDrag(cancelled = true)
                onEnterMoreForBarEdit()
                editor.quickUnpinning = dragged
            } else {
                editor.endDrag(cancelled = cancelled)
                if (!cancelled && barDragMoved) {
                    if (editor.editing) onEnterMoreForBarEdit()
                    haptics(Haptic.Tap)
                }
            }
            barDragMoved = false
        },
        modifier = modifier.onGloballyPositioned { coords ->
            editor.stripBounds = coords.boundsInRoot()
        },
    )
}

/**
 * Full-screen **More** page for compact-phone **Chats first** (#49077):
 * - Top controls: two-stroke history button + Settings (or Cancel / Done while editing)
 * - Two-column card grid (with Put Away section when present) supporting long-press drag and tap-based editing
 * - Bottom resting Search field sharing `PhoneChatsTokens.restingFieldHeight` with the chat composer
 * - Interruption / backgrounding discards unsaved edit drafts automatically
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
internal fun PhoneMoreScreen(
    editor: PhoneBarEditorState,
    controller: PhoneChatResumeController,
    waitingDot: Boolean,
    onOpenHistory: () -> Unit,
    onOpenSettings: () -> Unit,
    onOpenCard: (PhoneMoreCard) -> Unit,
    modifier: Modifier = Modifier,
) {
    val projection = editor.projection ?: return
    val palette = PersonaTheme.palette
    val haptics = rememberHaptics()
    val density = LocalDensity.current
    val rtl = LocalLayoutDirection.current == LayoutDirection.Rtl
    val snapDistancePx = with(density) { PhoneChatsTokens.snapDistance.toPx() }

    // Cancel unsaved bar edits when the app backgrounds or is interrupted.
    LifecycleEventEffect(Lifecycle.Event.ON_STOP) {
        if (editor.editing) editor.cancel()
    }
    BackHandler(enabled = editor.editing) {
        editor.cancel()
    }
    LaunchedEffect(editor.catalog?.scope) {
        // Scope change cancels any stale draft via editor.update.
    }

    Box(modifier.fillMaxSize().background(palette.background).statusBarsPadding().testTag("phone-more-page")) {
        Column(Modifier.fillMaxSize()) {
            // Top bar: Cancel / Done while editing, otherwise History + Settings
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = PhoneChatsTokens.inset, vertical = Tokens.Space.s),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                if (editor.editing) {
                    PhoneChatsPillAction(
                        text = stringResource(R.string.app_cancel),
                        onClick = { editor.cancel() },
                        modifier = Modifier.testTag("phone-bar-cancel"),
                    )
                    PhoneChatsPillAction(
                        text = stringResource(R.string.app_phone_chats_more_done),
                        onClick = {
                            if (editor.confirm(controller)) haptics(Haptic.Tap)
                        },
                        primary = true,
                        enabled = editor.draggingCard == null,
                        modifier = Modifier.testTag("phone-bar-done"),
                    )
                } else {
                    PhoneChatsCircleTrigger(
                        contentDescription = stringResource(R.string.app_phone_chats_history_button),
                        onClick = onOpenHistory,
                        historyMark = true,
                        waitingDot = waitingDot,
                        modifier = Modifier.testTag("more-sidebar-button"),
                    )
                    PhoneChatsCircleTrigger(
                        contentDescription = stringResource(R.string.app_tab_settings),
                        onClick = onOpenSettings,
                        icon = PersonaIcons.settings,
                        raised = true,
                        modifier = Modifier.testTag("more-settings"),
                    )
                }
            }

            // Two-column card grid
            LazyVerticalGrid(
                columns = GridCells.Fixed(2),
                modifier = Modifier.weight(1f).fillMaxWidth(),
                contentPadding = PaddingValues(horizontal = PhoneChatsTokens.inset, vertical = Tokens.Space.s),
                horizontalArrangement = Arrangement.spacedBy(PhoneChatsTokens.cardGap),
                verticalArrangement = Arrangement.spacedBy(PhoneChatsTokens.cardGap),
            ) {
                items(projection.main, key = { it.id }) { card ->
                    PhoneMoreTileCard(
                        card = card,
                        editor = editor,
                        snapDistancePx = snapDistancePx,
                        rtl = rtl,
                        onOpen = {
                            if (editor.editing) {
                                if (editor.choose(card)) haptics(Haptic.Tap)
                            } else {
                                onOpenCard(card)
                            }
                        },
                        onAddViaA11y = {
                            if (!editor.editing) editor.startEdit()
                            if (editor.choose(card)) haptics(Haptic.Tap)
                        },
                    )
                }
                if (projection.away.isNotEmpty()) {
                    item(key = "more-put-away-head", span = { GridItemSpan(2) }) {
                        Text(
                            text = stringResource(R.string.app_phone_chats_more_put_away),
                            style = PersonaTheme.type.caption,
                            color = palette.ink3,
                            modifier = Modifier
                                .padding(top = Tokens.Space.s)
                                .semantics { heading() },
                        )
                    }
                    items(projection.away, key = { "away-${it.id}" }) { card ->
                        PhoneMoreTileCard(
                            card = card,
                            editor = editor,
                            snapDistancePx = snapDistancePx,
                            rtl = rtl,
                            onOpen = {
                                if (editor.editing) {
                                    if (editor.choose(card)) haptics(Haptic.Tap)
                                } else {
                                    onOpenCard(card)
                                }
                            },
                            onAddViaA11y = {
                                if (!editor.editing) editor.startEdit()
                                if (editor.choose(card)) haptics(Haptic.Tap)
                            },
                        )
                    }
                }
                if (projection.main.isEmpty() && projection.away.isEmpty() && editor.query.isNotBlank()) {
                    item(key = "more-search-empty", span = { GridItemSpan(2) }) {
                        Text(
                            text = stringResource(R.string.app_phone_chats_more_no_results, editor.query),
                            style = PersonaTheme.type.body,
                            color = palette.ink3,
                            textAlign = TextAlign.Center,
                            modifier = Modifier.fillMaxWidth().padding(top = Tokens.Space.xl),
                        )
                    }
                }
                if (!editor.editing && editor.query.isBlank()) {
                    item(key = "more-edit-button", span = { GridItemSpan(2) }) {
                        Box(Modifier.fillMaxWidth().padding(top = Tokens.Space.s), contentAlignment = Alignment.Center) {
                            PhoneChatsPillAction(
                                text = stringResource(R.string.app_phone_chats_more_edit),
                                onClick = { editor.startEdit() },
                                icon = PersonaIcons.edit,
                                modifier = Modifier.testTag("phone-bar-edit"),
                            )
                        }
                    }
                }
            }

            // Bottom resting footer: edit hint while editing, resting search field otherwise (aligned with composer baseline)
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = PhoneChatsTokens.inset, vertical = Tokens.Space.s),
                contentAlignment = Alignment.Center,
            ) {
                if (editor.editing) {
                    Text(
                        text = stringResource(
                            if (projection.full) R.string.app_phone_chats_bar_full_hint
                            else R.string.app_phone_chats_bar_edit_hint,
                        ),
                        style = PersonaTheme.type.caption,
                        color = palette.ink3,
                        textAlign = TextAlign.Center,
                        modifier = Modifier
                            .fillMaxWidth()
                            .heightIn(min = PhoneChatsTokens.restingFieldHeight)
                            .testTag("phone-bar-edit-hint"),
                    )
                } else {
                    PhoneChatsSearchField(
                        value = editor.query,
                        onValueChange = { editor.query = it },
                        placeholder = stringResource(R.string.app_phone_chats_more_search),
                        modifier = Modifier.testTag("more-search"),
                    )
                }
            }
        }

        // Lifted drag preview overlay
        editor.draggingCard?.let { lifted ->
            val halfWidth = with(density) { (Tokens.Size.box150 / 2).toPx() }
            val halfHeight = with(density) { (PhoneChatsTokens.cardHeight / 2).toPx() }
            Box(
                modifier = Modifier
                    .offset {
                        IntOffset(
                            (editor.dragOffset.x - halfWidth).roundToInt(),
                            (editor.dragOffset.y - halfHeight).roundToInt(),
                        )
                    }
                    .size(width = Tokens.Size.box150, height = PhoneChatsTokens.cardHeight)
                    .clip(RoundedCornerShape(PhoneChatsTokens.cardRadius))
                    .background(palette.surface)
                    .border(Tokens.Size.lineMedium, palette.accent, RoundedCornerShape(PhoneChatsTokens.cardRadius))
                    .padding(PhoneChatsTokens.inset),
            ) {
                Text(
                    text = lifted.title,
                    style = PersonaTheme.type.headline,
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                JIcon(
                    icon = lifted.icon,
                    contentDescription = null,
                    size = PhoneChatsTokens.cardIconSize,
                    tint = palette.hue(lifted.hue).dot,
                    modifier = Modifier.align(Alignment.BottomStart),
                )
            }
        }
    }

    // Tap-based shortcut adjustment sheet while editing (Move Left, Move Right, Return to More)
    editor.adjusting?.let { card ->
        val leftDelta = if (rtl) 1 else -1
        val rightDelta = if (rtl) -1 else 1
        val options = buildList {
            if (editor.canStep(card, leftDelta)) {
                add(
                    PhoneChatsChoiceOption(
                        label = stringResource(R.string.app_phone_chats_move_left),
                        icon = PersonaIcons.back,
                        onSelect = {
                            if (editor.step(card, leftDelta)) haptics(Haptic.Tap)
                            editor.adjusting = null
                        },
                    ),
                )
            }
            if (editor.canStep(card, rightDelta)) {
                add(
                    PhoneChatsChoiceOption(
                        label = stringResource(R.string.app_phone_chats_move_right),
                        icon = PersonaIcons.forward,
                        onSelect = {
                            if (editor.step(card, rightDelta)) haptics(Haptic.Tap)
                            editor.adjusting = null
                        },
                    ),
                )
            }
            add(
                PhoneChatsChoiceOption(
                    label = stringResource(R.string.app_phone_chats_return_to_more),
                    icon = PersonaIcons.close,
                    separatorBefore = isNotEmpty(),
                    onSelect = {
                        if (editor.removeFromBar(card)) haptics(Haptic.Tap)
                    },
                ),
            )
        }
        PhoneChatsChoiceSheet(
            title = card.title,
            options = options,
            onDismiss = { editor.adjusting = null },
        )
    }

    // Quick long-press menu on a bottom shortcut outside edit mode
    editor.quickUnpinning?.let { card ->
        PhoneChatsChoiceSheet(
            title = card.title,
            onDismiss = { editor.quickUnpinning = null },
            options = listOf(
                PhoneChatsChoiceOption(
                    label = stringResource(R.string.app_phone_chats_return_to_more),
                    icon = PersonaIcons.close,
                    onSelect = {
                        if (editor.quickUnpin(card, controller)) haptics(Haptic.Tap)
                    },
                ),
                PhoneChatsChoiceOption(
                    label = stringResource(R.string.app_phone_chats_more_edit),
                    icon = PersonaIcons.edit,
                    separatorBefore = true,
                    onSelect = {
                        editor.quickUnpinning = null
                        editor.startEdit()
                    },
                ),
            ),
        )
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun PhoneMoreTileCard(
    card: PhoneMoreCard,
    editor: PhoneBarEditorState,
    snapDistancePx: Float,
    rtl: Boolean,
    onOpen: () -> Unit,
    onAddViaA11y: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val shape = RoundedCornerShape(PhoneChatsTokens.cardRadius)
    val projection = editor.projection
    val canMove = editor.canMove(card)
    val isFull = projection?.full == true
    val disabledInEdit = editor.editing && (isFull || !canMove)
    var cardRootOrigin by remember { mutableStateOf(Offset.Zero) }
    val addLabel = stringResource(R.string.app_phone_chats_pin_to_bar)
    val needsCountLabel = if (card.count > 0 && card.needs) {
        stringResource(R.string.app_phone_chats_tab_needs_count, card.count)
    } else if (card.count > 0) {
        card.count.toString()
    } else {
        ""
    }
    val latestCard = rememberUpdatedState(card)
    val latestSnap = rememberUpdatedState(snapDistancePx)
    val latestRtl = rememberUpdatedState(rtl)
    val dragModifier = if (canMove) {
        Modifier.pointerInput(card.id) {
            var pointerRoot = Offset.Zero
            detectDragGesturesAfterLongPress(
                onDragStart = { localOffset ->
                    pointerRoot = cardRootOrigin + localOffset
                    editor.beginDrag(latestCard.value, fromBar = false, rootPosition = pointerRoot)
                },
                onDrag = { change, dragAmount ->
                    change.consume()
                    pointerRoot += dragAmount
                    editor.updateDrag(pointerRoot, latestSnap.value, latestRtl.value)
                },
                onDragEnd = { editor.endDrag(cancelled = false) },
                onDragCancel = { editor.endDrag(cancelled = true) },
            )
        }
    } else {
        Modifier
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = PhoneChatsTokens.cardHeight)
            .testTag("more-card-${card.id}")
            .onGloballyPositioned { coords ->
                val bounds = coords.boundsInRoot()
                cardRootOrigin = Offset(bounds.left, bounds.top)
            }
            .clip(shape)
            .background(palette.surface)
            .border(
                if (editor.editing && canMove && !isFull) Tokens.Size.line else Tokens.Size.hairline,
                if (editor.editing && canMove && !isFull) palette.accent else palette.line,
                shape,
            )
            .then(dragModifier)
            .combinedClickable(
                enabled = !disabledInEdit,
                role = Role.Button,
                onClick = onOpen,
                onLongClick = if (!editor.editing && canMove) ({ editor.startEdit() }) else null,
            )
            .padding(PhoneChatsTokens.inset)
            .semantics(mergeDescendants = true) {
                contentDescription = card.title
                if (editor.editing && canMove && !isFull) {
                    stateDescription = addLabel
                } else if (needsCountLabel.isNotEmpty()) {
                    stateDescription = needsCountLabel
                }
                if (!editor.editing && canMove && !isFull) {
                    customActions = listOf(
                        CustomAccessibilityAction(addLabel) {
                            onAddViaA11y()
                            true
                        },
                    )
                }
            },
        verticalArrangement = Arrangement.SpaceBetween,
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.Top,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text(
                text = card.title,
                style = PersonaTheme.type.headline,
                color = if (disabledInEdit) palette.ink3 else palette.ink,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (card.needs && card.count > 0) {
                PhoneChatsCountPill(card.count)
            }
        }
        Spacer(Modifier.height(Tokens.Space.m))
        JIcon(
            icon = card.icon,
            contentDescription = null,
            size = PhoneChatsTokens.cardIconSize,
            tint = if (disabledInEdit) palette.ink3 else palette.hue(card.hue).dot,
        )
    }
}
