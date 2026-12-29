package persona.feature.assistant

import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConversationGroup
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JIcon
import persona.core.designsystem.JSearchField
import persona.core.designsystem.PersonaFace
import persona.core.designsystem.PersonaState
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.PhoneChatsCircleTrigger
import persona.core.designsystem.PhoneChatsPillAction
import persona.core.designsystem.PhoneChatsTokens
import persona.core.designsystem.Status
import persona.core.designsystem.SwipeAction
import persona.core.designsystem.SwipeTone
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.ConversationGroupSection
import persona.core.domain.conversationGroupOf
import persona.core.domain.partitionConversationsByGroup
import persona.core.navigation.MessageJumps

/**
 * Pure projection for the compact-phone **Chats first** full-screen history layer (#49077, aligned with iOS
 * `AssistantSidebarGroups.history` #43491 + custom conversation groups #48824).
 *
 * Sections appear in order:
 * 1. Main Chat (pinned header button, separate from the list sections)
 * 2. Pinned (never contains Main Chat or background supervisor; left swipe only unpins, never archives)
 * 3. Custom conversation groups (preserving order and color; omitted when empty; never swipe-archived)
 * 4. Chats (remaining ungrouped conversations in user order, with pending requests always reachable)
 */
internal data class PhoneHistoryProjection(
    val pinned: List<Session>,
    val customGroups: List<ConversationGroupSection<Session>>,
    val chats: List<Session>,
)

internal fun buildPhoneHistoryProjection(
    groups: ConversationGroups,
    includeTaskChats: Boolean = false,
): PhoneHistoryProjection {
    val background = groups.background
    val mainKey = groups.mainSession
    val pinned = groups.pinned.filter { session ->
        session.key != mainKey &&
            session.sessionId != background &&
            !session.archived &&
            !session.deleted &&
            !session.unlisted &&
            session.sessionId !in groups.externalDirections
    }
    val pinnedKeys = pinned.mapTo(HashSet()) { it.key }
    val eligibleUngroupedOrGrouped = groups.others.filter { session ->
        session.key != mainKey &&
            session.key !in pinnedKeys &&
            session.sessionId != background &&
            !session.archived &&
            !session.deleted &&
            !session.unlisted &&
            (includeTaskChats ||
                session.conversationStatus() == Status.NeedsYou ||
                automaticConversationOrigin(session.origin) != AssistantConversationOrigin.Task)
    }
    val definitions = groups.groupDefinitions
    return if (definitions.isEmpty()) {
        PhoneHistoryProjection(
            pinned = pinned,
            customGroups = emptyList(),
            chats = eligibleUngroupedOrGrouped,
        )
    } else {
        val partitioned = partitionConversationsByGroup(eligibleUngroupedOrGrouped, definitions, Session::tags)
        PhoneHistoryProjection(
            pinned = pinned,
            customGroups = partitioned.sections.filter { it.items.isNotEmpty() },
            chats = partitioned.ungrouped,
        )
    }
}

/**
 * Section classification for a history row in the Chats-first overlay, enforcing swipe-action safety:
 * - [Pinned]: trailing swipe offers **Unpin** only (never Archive).
 * - [Grouped]: custom group member — no trailing swipe-to-archive; long-press menu handles actions.
 * - [Chats]: ordinary ungrouped chat — trailing swipe offers Archive only when not pending an optimistic unpin.
 */
internal enum class PhoneHistorySection { Pinned, Grouped, Chats }

/**
 * Pure swipe-action resolver for Chats-first history rows:
 * - Pinned rows ONLY offer Unpin (never Archive).
 * - Optimistically unpinned rows (`pinPending == true`) cannot be archived from their temporary location.
 * - Custom group rows never offer swipe-to-archive.
 * - Main Chat, background supervisor, read-only, offline, unlisted, or leader rows expose no swipe action.
 */
internal fun resolvePhoneHistorySwipe(
    session: Session,
    section: PhoneHistorySection,
    mainSession: SessionKey?,
    backgroundId: String?,
    isLeader: Boolean,
    hubConnected: Boolean,
    pinsSupported: Boolean,
    pinPending: Boolean,
    groupWritePending: Boolean,
    unpinLabel: String,
    archiveLabel: String,
    onUnpin: (() -> Unit)?,
    onArchive: (() -> Unit)?,
): SwipeAction? {
    if (!hubConnected || session.unlisted || session.archived || session.deleted || session.isSideChat) return null
    if (session.key == mainSession || (!backgroundId.isNullOrBlank() && session.sessionId == backgroundId)) return null
    if (pinPending || groupWritePending) return null
    return when (section) {
        PhoneHistorySection.Pinned -> {
            if (!pinsSupported || onUnpin == null) null
            else SwipeAction(unpinLabel, PersonaIcons.pin, Status.Working, onUnpin, tone = SwipeTone.Accent)
        }
        PhoneHistorySection.Grouped -> null
        PhoneHistorySection.Chats -> {
            if (isLeader || onArchive == null) null
            else SwipeAction(archiveLabel, PersonaIcons.archive, Status.Working, onArchive, tone = SwipeTone.Accent)
        }
    }
}

/**
 * Full-screen conversation history layer for the compact-phone **Chats first** trial (#49077).
 *
 * Renders over a stationary chat transcript (hosted by `JPhoneHistoryOverlay`) with:
 * - Top row: Main Chat button + Settings + Close
 * - Scrollable list: optional assistant switcher, Pinned, collapsible custom conversation groups (preserving
 *   order and colors), Chats, or inline search results
 * - Bottom row: New Chat button + inline Search field sharing the Chats-first resting baseline
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
internal fun PhoneChatsHistoryContent(
    query: String,
    onQuery: (String) -> Unit,
    groups: ConversationGroups,
    active: SessionKey?,
    hasMain: Boolean,
    hubConnected: Boolean,
    includeTaskChats: Boolean,
    isPinPending: (String) -> Boolean,
    onMain: () -> Unit,
    onOpen: (SessionKey) -> Unit,
    onNew: () -> Unit,
    onSettings: () -> Unit,
    onClose: () -> Unit,
    onCopy: (Session) -> Unit,
    onArchive: ((Session) -> Unit)?,
    onDelete: ((Session) -> Unit)?,
    canDelete: (Session) -> Boolean,
    onPin: ((Session) -> Unit)?,
    onRename: ((Session) -> Unit)?,
    onEditTags: ((Session) -> Unit)?,
    onDiagnostics: ((Session) -> Unit)?,
    onEnd: ((Session) -> Unit)?,
    archivedCount: Int,
    onArchived: (() -> Unit)?,
    found: List<FoundChat>?,
    searchPartial: Boolean,
    groupController: SidebarConversationGroupController?,
    switcher: AssistantSwitcherSlot?,
) {
    val palette = PersonaTheme.palette
    val context = LocalContext.current
    val foldStore = remember(context) { SidebarFoldStore(context) }
    val tagGroupsFoldState = rememberTagGroupsFoldState(foldStore)
    val groupActions = groupController?.let { controller ->
        SidebarGroupActions(
            pending = controller.busy,
            onMoveChat = controller::moveChatToGroup,
            onRename = { from, to ->
                controller.renameGroup(from, to) { confirmedFrom, confirmedTo ->
                    tagGroupsFoldState.onRenamed(confirmedFrom, confirmedTo)
                }
            },
            onRecolor = controller::recolorGroup,
            onMove = controller::moveGroup,
            onUngroup = controller::ungroup,
        )
    }
    val canEditGroups = groups.conversationGroupsEditable && groupActions != null
    val groupDefinitions = groups.groupDefinitions
    var groupMenu by remember { mutableStateOf<ConversationGroup?>(null) }
    var groupEditor by remember { mutableStateOf<ConversationGroupEditorTarget?>(null) }
    var moveToGroupChat by remember { mutableStateOf<Session?>(null) }
    val projection = remember(groups, includeTaskChats) { buildPhoneHistoryProjection(groups, includeTaskChats) }
    val unpinLabel = stringResource(R.string.assistant_unpin_conversation)
    val archiveLabel = stringResource(R.string.assistant_archive)
    val mainSelected = active != null && active == groups.mainSession

    @Composable
    fun HistoryConversationItem(
        session: Session,
        section: PhoneHistorySection,
        position: GroupPosition,
        displayedGroupTag: String? = null,
        said: androidx.compose.ui.text.AnnotatedString? = null,
        openAction: () -> Unit = { onOpen(session.key) },
    ) {
        val isLeader = !session.archived && session.sessionId in groups.leaderIds
        val builtIn = session.sessionId == groups.background
        val isPinned = section == PhoneHistorySection.Pinned || session.sessionId in groups.pinnedIds
        val pinPending = isPinPending(session.sessionId)
        val groupWritePending = groupActions?.pending == true
        val canMutate = hubConnected && !builtIn && !session.unlisted && !session.archived && !session.deleted &&
            !pinPending && !groupWritePending
        val canGroup = canMutate && canEditGroups && (!isLeader || groups.directionsGroupable)
        val currentGroup = if (canGroup && !isPinned) conversationGroupOf(session.tags, groupDefinitions) else null
        val swipe = resolvePhoneHistorySwipe(
            session = session,
            section = section,
            mainSession = groups.mainSession,
            backgroundId = groups.background,
            isLeader = isLeader,
            hubConnected = hubConnected,
            pinsSupported = groups.conversationPinsSupported,
            pinPending = pinPending,
            groupWritePending = groupWritePending,
            unpinLabel = unpinLabel,
            archiveLabel = archiveLabel,
            onUnpin = onPin?.takeIf { canMutate && isPinned }?.let { action -> { action(session) } },
            onArchive = onArchive?.takeIf { canMutate && !isPinned }?.let { action -> { action(session) } },
        )
        ConversationRow(
            session = session,
            selected = session.key == active,
            position = position,
            displayedGroupTag = displayedGroupTag,
            onOpen = openAction,
            onEnd = onEnd?.takeIf { canMutate }?.let { action -> { action(session) } },
            onCopy = { onCopy(session) },
            onArchive = onArchive?.takeIf { canMutate && !isPinned }?.let { action -> { action(session) } },
            onDelete = onDelete?.takeIf { canMutate && canDelete(session) }?.let { action -> { action(session) } },
            onRename = onRename?.takeIf { canMutate }?.let { action -> { action(session) } },
            onEditTags = onEditTags?.takeIf { canMutate }?.let { action -> { action(session) } },
            onDiagnostics = onDiagnostics?.let { action -> { action(session) } },
            pinned = isPinned,
            onPin = onPin?.takeIf { canMutate && groups.conversationPinsSupported }?.let { action -> { action(session) } },
            leader = isLeader,
            onNewGroup = if (canGroup) ({ groupEditor = ConversationGroupEditorTarget.New(session) }) else null,
            onMoveToGroup = if (canGroup && groupDefinitions.isNotEmpty()) ({ moveToGroupChat = session }) else null,
            onRemoveFromGroup = if (canGroup && currentGroup != null) ({
                groupActions?.onMoveChat?.invoke(session, "", null)
            }) else null,
            named = if (isLeader) groups.names[session.sessionId] else null,
            said = said,
            compact = true,
            swipeOverride = swipe,
            useSwipeOverride = true,
        )
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(horizontal = PhoneChatsTokens.inset)
            .testTag("phone-chats-history"),
    ) {
        // Top row: Main Chat button + Settings + Close
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(top = Tokens.Space.s, bottom = Tokens.Space.s),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Row(
                modifier = Modifier
                    .weight(1f)
                    .clip(PersonaTheme.shapes.controlShape)
                    .combinedClickable(role = Role.Button, onClick = onMain)
                    .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.s)
                    .testTag("phone-history-main")
                    .semantics(mergeDescendants = true) { selected = mainSelected },
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                PersonaFace(PersonaState.Idle, size = Tokens.Size.icon)
                Text(
                    text = stringResource(R.string.assistant_main_chat),
                    style = PersonaTheme.type.headline,
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f, fill = false),
                )
                if (mainSelected) {
                    JIcon(PersonaIcons.done, contentDescription = null, size = Tokens.Size.iconXS, tint = palette.accent)
                }
            }
            PhoneChatsCircleTrigger(
                contentDescription = stringResource(R.string.assistant_info_settings),
                onClick = onSettings,
                icon = PersonaIcons.settings,
                raised = false,
                modifier = Modifier.testTag("phone-history-settings"),
            )
            PhoneChatsCircleTrigger(
                contentDescription = stringResource(persona.core.designsystem.R.string.designsystem_close),
                onClick = onClose,
                icon = PersonaIcons.close,
                raised = false,
                modifier = Modifier.testTag("phone-history-close"),
            )
        }

        // Scrollable history sections
        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            if (switcher != null) {
                item(key = "history-switcher") {
                    switcher(Modifier.padding(bottom = Tokens.Space.s), null) {}
                }
            }
            if (query.isNotBlank()) {
                val results = (found.orEmpty()).filter { row ->
                    row.session.key != groups.mainSession &&
                        row.session.sessionId != groups.background &&
                        row.session.sessionId !in groups.externalDirections
                }
                if (searchPartial) {
                    item(key = "history-search-partial") {
                        Text(
                            text = stringResource(R.string.assistant_search_partial),
                            style = PersonaTheme.type.caption,
                            color = palette.ink3,
                            modifier = Modifier.padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs),
                        )
                    }
                }
                if (results.isEmpty()) {
                    item(key = "history-search-empty") {
                        JEmptyState(
                            stringResource(R.string.assistant_no_match),
                            stringResource(R.string.assistant_no_match_detail),
                        )
                    }
                } else {
                    itemsIndexed(results, key = { _, row -> "history-found-${row.session.key.path}" }) { index, row ->
                        val isPinned = row.session.sessionId in groups.pinnedIds
                        val currentGroup = if (!isPinned) conversationGroupOf(row.session.tags, groupDefinitions) else null
                        val section = when {
                            isPinned -> PhoneHistorySection.Pinned
                            currentGroup != null -> PhoneHistorySection.Grouped
                            else -> PhoneHistorySection.Chats
                        }
                        HistoryConversationItem(
                            session = row.session,
                            section = section,
                            position = GroupPosition.of(index, results.size),
                            displayedGroupTag = currentGroup,
                            said = row.hit?.let(::markedSnippet),
                            openAction = {
                                row.hit?.let { MessageJumps.request(row.session.machineId, row.session.sessionId, it.itemId) }
                                onOpen(row.session.key)
                            },
                        )
                    }
                }
            } else {
                if (projection.pinned.isNotEmpty()) {
                    item(key = "history-pinned-head") {
                        PhoneHistorySectionHeading(stringResource(R.string.assistant_pinned), Modifier.testTag("phone-history-pinned-heading"))
                    }
                    itemsIndexed(projection.pinned, key = { _, s -> "history-pinned-${s.key.path}" }) { index, session ->
                        HistoryConversationItem(
                            session = session,
                            section = PhoneHistorySection.Pinned,
                            position = GroupPosition.of(index, projection.pinned.size),
                        )
                    }
                }
                if (projection.customGroups.isNotEmpty()) {
                    sidebarTagGroupsSection(
                        sections = projection.customGroups,
                        foldState = tagGroupsFoldState,
                        active = active,
                        shadeConversations = true,
                        counts = groups.counts,
                        narrowDrawer = true,
                        editable = canEditGroups,
                        pinnedKeys = groups.pinnedKeys,
                        conversationHome = { null },
                        onEditGroup = { group -> groupEditor = ConversationGroupEditorTarget.Edit(group.tag) },
                        onGroupMenu = { group -> groupMenu = group },
                        row = { session, pos, _, tag ->
                            HistoryConversationItem(
                                session = session,
                                section = PhoneHistorySection.Grouped,
                                position = pos,
                                displayedGroupTag = tag,
                            )
                        },
                    )
                }
                if (projection.chats.isNotEmpty()) {
                    item(key = "history-chats-head") {
                        PhoneHistorySectionHeading(
                            stringResource(R.string.assistant_conversation_list),
                            Modifier
                                .padding(top = if (projection.pinned.isNotEmpty() || projection.customGroups.isNotEmpty()) Tokens.Space.m else Tokens.Space.flush)
                                .testTag("phone-history-chats-heading"),
                        )
                    }
                    itemsIndexed(projection.chats, key = { _, s -> "history-chat-${s.key.path}" }) { index, session ->
                        HistoryConversationItem(
                            session = session,
                            section = PhoneHistorySection.Chats,
                            position = GroupPosition.of(index, projection.chats.size),
                        )
                    }
                }
                if (archivedCount > 0 && onArchived != null) {
                    item(key = "history-archived") {
                        val label = stringResource(R.string.assistant_archived_count, archivedCount)
                        NarrowSidebarUtilityRow(label, PersonaIcons.archive, onArchived, Modifier.testTag("phone-history-archived"))
                    }
                }
                if (projection.pinned.isEmpty() && projection.customGroups.isEmpty() && projection.chats.isEmpty() && !hasMain) {
                    item(key = "history-empty") {
                        JEmptyState(
                            stringResource(R.string.assistant_empty_title),
                            stringResource(R.string.assistant_empty_detail),
                        )
                    }
                }
            }
        }

        // Bottom row: New Chat + inline Search
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(vertical = Tokens.Space.s),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            PhoneChatsPillAction(
                text = stringResource(R.string.assistant_new_conversation),
                onClick = onNew,
                icon = PersonaIcons.compose,
                modifier = Modifier.testTag("phone-history-new"),
            )
            JSearchField(
                query = query,
                onQueryChange = onQuery,
                placeholder = stringResource(R.string.assistant_search_chats),
                modifier = Modifier.weight(1f).testTag("phone-history-search"),
            )
        }
    }

    // Reuse existing group action sheets & dialogs so custom group actions work identically to the standard sidebar.
    if (canEditGroups && groupActions != null) {
        groupMenu?.let { targetGroup ->
            val idx = groupDefinitions.indexOfFirst { it.tag == targetGroup.tag }
            ConversationGroupMenuSheet(
                group = targetGroup,
                groups = groupDefinitions,
                onDismiss = { groupMenu = null },
                onEdit = { groupEditor = ConversationGroupEditorTarget.Edit(targetGroup.tag) },
                onMoveUp = { if (idx > 0) groupActions.onMove(targetGroup.tag, idx - 1) },
                onMoveDown = { if (idx in 0 until groupDefinitions.lastIndex) groupActions.onMove(targetGroup.tag, idx + 1) },
                onUngroup = { groupActions.onUngroup(targetGroup.tag) },
            )
        }
        moveToGroupChat?.let { targetChat ->
            val currentTag = if (targetChat.sessionId in groups.pinnedIds) null
                else conversationGroupOf(targetChat.tags, groupDefinitions)
            MoveToConversationGroupSheet(
                sessionTitle = targetChat.conversationTitle(conversationWords()),
                groups = groupDefinitions,
                currentGroupTag = currentTag,
                onDismiss = { moveToGroupChat = null },
                onSelectGroup = { destination -> groupActions.onMoveChat(targetChat, destination, null) },
                onNewGroup = { groupEditor = ConversationGroupEditorTarget.New(targetChat) },
            )
        }
        groupEditor?.let { target ->
            ConversationGroupEditorSheet(
                target = target,
                groups = groupDefinitions,
                conversations = (groups.pinned + groups.others).distinctBy { it.key },
                pending = groupActions.pending,
                onDismiss = { groupEditor = null },
                onCreate = { chat, name, color -> groupActions.onMoveChat(chat, name, color) },
                onRename = { from, to -> groupActions.onRename(from, to) },
                onRecolor = { tag, color -> groupActions.onRecolor(tag, color) },
                onMove = { tag, toIndex -> groupActions.onMove(tag, toIndex) },
                onUngroup = { tag -> groupActions.onUngroup(tag) },
            )
        }
    }
}

@Composable
private fun PhoneHistorySectionHeading(
    title: String,
    modifier: Modifier = Modifier,
) {
    Text(
        text = title,
        style = PersonaTheme.type.headline,
        color = PersonaTheme.palette.ink,
        maxLines = 1,
        overflow = TextOverflow.Ellipsis,
        modifier = modifier
            .fillMaxWidth()
            .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs)
            .semantics { heading() },
    )
}
