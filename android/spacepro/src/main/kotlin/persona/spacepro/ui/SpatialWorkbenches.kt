package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import persona.core.contracts.AgentState
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoState
import persona.core.contracts.state
import persona.spacepro.R
import persona.spacepro.state.GlanceDue
import persona.spacepro.state.GlanceLoad
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.OverviewGlance
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import java.time.Instant
import java.time.ZoneId
import kotlin.math.roundToInt

/** High-frequency daily destinations rendered natively in Cloud Crystal instead of embedded WebViews. */
val NativeSpatialWorkbenchDestinations: Set<HubWebDestination> = setOf(
    HubWebDestination.Inbox,
    HubWebDestination.Todos,
    HubWebDestination.Machines,
    HubWebDestination.TokenUsage,
    HubWebDestination.Extensions,
    HubWebDestination.Knowledge,
)

enum class InboxWorkbenchFilter { Open, Done, All }

enum class TodosWorkbenchFilter { Open, Waiting, Done }

data class MachineWorkbenchCardModel(
    val machine: Machine,
    val cpuPercent: Int?,
    val memoryPercent: Int?,
    val totalSessions: Int,
    val needsYouCount: Int,
    val workingCount: Int,
)

/**
 * Pure Kotlin projection, filtering, and ordering for native Space Pro workbenches (JVM-testable).
 * Reuses canonical [OverviewGlance] / [TodoState] / [GlanceLoad] rules without inventing new status semantics.
 */
object SpatialWorkbenchModel {
    fun filterInbox(items: List<InboxItemSummary>, filter: InboxWorkbenchFilter): List<InboxItemSummary> {
        val filtered = when (filter) {
            InboxWorkbenchFilter.Open -> items.filterNot { it.done }
            InboxWorkbenchFilter.Done -> items.filter { it.done }
            InboxWorkbenchFilter.All -> items
        }
        return filtered.sortedWith(
            compareBy<InboxItemSummary>(
                { it.done },
                { inboxUrgencyRank(it) },
                { !it.unread },
            ),
        )
    }

    private fun inboxUrgencyRank(item: InboxItemSummary): Int = when (item.linkedProgressState) {
        "waiting_on_you" -> 0
        "stuck" -> 1
        "done_for_review" -> 2
        "working" -> 3
        else -> 4
    }

    fun isTodoWaiting(
        todo: Todo,
        sessionLookup: (SessionKey) -> Session?,
    ): Boolean {
        if (todo.isDone) return false
        return todo.ask != null ||
            todo.decisionReview != null ||
            !todo.startError.isNullOrBlank() ||
            todo.state(sessionLookup) == TodoState.NeedsYou
    }

    fun filterAndSortTodos(
        todos: List<Todo>,
        filter: TodosWorkbenchFilter,
        sessionsByKey: Map<SessionKey, Session>,
        now: Instant = Instant.now(),
        zone: ZoneId = ZoneId.systemDefault(),
    ): List<Todo> {
        val lookup: (SessionKey) -> Session? = { key -> sessionsByKey[key] }
        val filtered = when (filter) {
            TodosWorkbenchFilter.Open -> todos.filterNot { it.isDone }
            TodosWorkbenchFilter.Waiting -> todos.filter { isTodoWaiting(it, lookup) }
            TodosWorkbenchFilter.Done -> todos.filter { it.isDone }
        }
        if (filter == TodosWorkbenchFilter.Done) {
            return filtered.sortedByDescending { it.done?.toEpochMilli() ?: Long.MIN_VALUE }
        }
        val today = now.atZone(zone).toLocalDate()
        return filtered.sortedWith(
            compareBy<Todo>(
                { !isTodoWaiting(it, lookup) },
                { todoDueRank(it, today, zone) },
                { if (it.priority == "high") 0 else 1 },
                { if (it.activeAgents.isNotEmpty()) 0 else 1 },
            ).thenByDescending { it.updated?.toEpochMilli() ?: it.created?.toEpochMilli() ?: 0L },
        )
    }

    private fun todoDueRank(todo: Todo, today: java.time.LocalDate, zone: ZoneId): Int {
        val day = OverviewGlance.dueDay(todo, zone) ?: return 4
        return when (OverviewGlance.dueOf(day, today)) {
            GlanceDue.Overdue -> 0
            GlanceDue.Today -> 1
            GlanceDue.Soon -> 2
            GlanceDue.Later -> 3
        }
    }

    fun buildMachineCards(
        machines: List<Machine>,
        sessions: List<Session>,
        parity: HubParitySnapshot,
    ): List<MachineWorkbenchCardModel> {
        val agentSessionsByMachine = sessions
            .filterNot { it.assistant }
            .groupBy { it.machineId }
        return machines.map { machine ->
            val machineSessions = agentSessionsByMachine[machine.id].orEmpty()
            val sample = parity.machineLoads[machine.id]?.takeIf { machine.online }
            val memPercent = if (sample?.memUsed != null && sample.memTotal != null && sample.memTotal!! > 0L) {
                ((sample.memUsed!! * 100.0) / sample.memTotal!!).roundToInt().coerceIn(0, 100)
            } else {
                null
            }
            MachineWorkbenchCardModel(
                machine = machine,
                cpuPercent = sample?.cpu?.roundToInt()?.coerceIn(0, 100),
                memoryPercent = memPercent,
                totalSessions = machineSessions.size,
                needsYouCount = machineSessions.count { it.foldedState == AgentState.NeedsYou },
                workingCount = machineSessions.count { it.foldedState == AgentState.Working },
            )
        }.sortedWith(
            compareByDescending<MachineWorkbenchCardModel> { it.machine.online }
                .thenByDescending { it.needsYouCount }
                .thenByDescending { it.workingCount }
                .thenBy { it.machine.displayName.lowercase() },
        )
    }
}

/**
 * Native Cloud Crystal spatial workbench pane for Inbox, To-dos, and Computers.
 * Replaces WebView streaming for daily workflows while preserving a 1-pinch Web View escape hatch when Live.
 * Avoids repeating the `MainCockpitWindow` TitleBar title (zero dual stacked headers).
 */
@Composable
fun SpatialWorkbenchPane(
    destination: HubWebDestination,
    state: SpatialUiState,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    onToggleInboxDone: (itemId: String, done: Boolean) -> Unit,
    onCreateTodo: (title: String) -> Unit,
    onToggleTodoDone: (todoId: String, done: Boolean) -> Unit,
    onRetryTodo: (todoId: String) -> Unit,
    onOpenAgentSession: (SessionKey) -> Unit,
    onOpenComputerSessions: (machineId: String) -> Unit,
    onOpenRemoteScreen: (Machine) -> Unit,
    onStartQuickAgentOnMachine: (machineId: String) -> Unit,
    onSelectKnowledgeKind: (persona.core.contracts.api.KnowledgeKind) -> Unit = {},
    onRefreshKnowledge: () -> Unit = {},
    onKnowledgeSearchChange: (String) -> Unit = {},
    onOpenKnowledgeEntry: (persona.core.contracts.api.KnowledgeKind, String) -> Unit = { _, _ -> },
    onCloseKnowledgeEntry: () -> Unit = {},
    modifier: Modifier = Modifier,
) {
    val canOpenWeb = state.hubWebAccess != null && state.workspaceMode is WorkspaceMode.Live
    val badge = workspaceBadgeMeta(state, destination)
    Column(
        modifier = modifier
            .fillMaxSize()
            .padding(start = 24.dp, end = 24.dp, bottom = 12.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        when (destination) {
            HubWebDestination.Inbox -> SpatialInboxWorkbench(
                items = state.hubParity.inboxItems,
                mutatingIds = state.mutatingInboxIds,
                badge = badge,
                loading = state.hubParity.loading,
                canOpenWeb = canOpenWeb,
                onRefresh = onRefresh,
                onOpenWebView = onOpenWebView,
                onToggleDone = onToggleInboxDone,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            HubWebDestination.Todos -> SpatialTodosWorkbench(
                todos = state.hubParity.todos,
                sessions = state.sessions,
                mutatingIds = state.mutatingTodoIds,
                creating = state.creatingTodo,
                badge = badge,
                loading = state.hubParity.loading,
                canOpenWeb = canOpenWeb,
                onRefresh = onRefresh,
                onOpenWebView = onOpenWebView,
                onCreateTodo = onCreateTodo,
                onToggleDone = onToggleTodoDone,
                onRetryTodo = onRetryTodo,
                onOpenAgentSession = onOpenAgentSession,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            HubWebDestination.Machines -> SpatialMachinesWorkbench(
                state = state,
                badge = badge,
                loading = state.hubParity.loading,
                canOpenWeb = canOpenWeb,
                onRefresh = onRefresh,
                onOpenWebView = onOpenWebView,
                onOpenComputerSessions = onOpenComputerSessions,
                onOpenRemoteScreen = onOpenRemoteScreen,
                onStartQuickAgentOnMachine = onStartQuickAgentOnMachine,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            HubWebDestination.TokenUsage -> SpatialTokenUsageWorkbench(
                usage = state.hubParity.tokenUsage,
                badge = badge,
                loading = state.hubParity.loading,
                canOpenWeb = canOpenWeb,
                onRefresh = onRefresh,
                onOpenWebView = onOpenWebView,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            HubWebDestination.Extensions -> SpatialExtensionsWorkbench(
                extensions = state.hubParity.extensions,
                subscriptions = state.hubParity.subscriptions,
                badge = badge,
                loading = state.hubParity.loading,
                canOpenWeb = canOpenWeb,
                onRefresh = onRefresh,
                onOpenWebView = onOpenWebView,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            HubWebDestination.Knowledge -> SpatialKnowledgeWorkbench(
                knowledge = state.knowledge,
                badge = badge,
                canOpenWeb = canOpenWeb,
                onSelectKind = onSelectKnowledgeKind,
                onRefresh = onRefreshKnowledge,
                onSearchQueryChange = onKnowledgeSearchChange,
                onOpenEntry = onOpenKnowledgeEntry,
                onCloseEntry = onCloseKnowledgeEntry,
                onOpenWebView = onOpenWebView,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            else -> Unit
        }
    }
}

@Composable
internal fun WorkbenchActionToolbar(
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    leading: @Composable () -> Unit = {},
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Box(modifier = Modifier.weight(1f), contentAlignment = Alignment.CenterStart) {
            leading()
        }
        if (!badge.isNullOrBlank()) {
            Text(
                text = badge,
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.needsYouText,
                modifier = Modifier
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(palette.selectedSurface)
                    .padding(horizontal = 12.dp, vertical = 5.dp),
            )
        }
        SpatialSecondaryIconButton(
            onClick = onRefresh,
            enabled = !loading,
            modifier = Modifier.spatialCompactHitTarget(),
        ) {
            Icon(
                painter = painterResource(R.drawable.ic_spacepro_refresh),
                contentDescription = stringResource(R.string.spacepro_workbench_refresh),
                modifier = Modifier.size(20.dp),
            )
        }
        if (canOpenWeb) {
            Button(
                onClick = onOpenWebView,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_workbench_web_view),
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
internal fun WorkbenchFilterRow(
    labels: List<Pair<String, Boolean>>,
    onSelectIndex: (Int) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Row(
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        labels.forEachIndexed { index, (label, selected) ->
            Button(
                onClick = { onSelectIndex(index) },
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = if (selected) {
                    ButtonDefaults.buttonColors(
                        containerColor = palette.accent,
                        contentColor = Color.White,
                    )
                } else {
                    ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    )
                },
            ) {
                Text(text = label, style = spatialMetaStyle(), maxLines = 1)
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialInboxWorkbench(
    items: List<InboxItemSummary>,
    mutatingIds: Set<String>,
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    onToggleDone: (itemId: String, done: Boolean) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var filter by rememberSaveable { mutableStateOf(InboxWorkbenchFilter.Open) }
    val visible = remember(items, filter) { SpatialWorkbenchModel.filterInbox(items, filter) }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        WorkbenchActionToolbar(
            badge = badge,
            loading = loading,
            canOpenWeb = canOpenWeb,
            onRefresh = onRefresh,
            onOpenWebView = onOpenWebView,
        ) {
            WorkbenchFilterRow(
                labels = listOf(
                    stringResource(R.string.spacepro_inbox_filter_open) to (filter == InboxWorkbenchFilter.Open),
                    stringResource(R.string.spacepro_inbox_filter_done) to (filter == InboxWorkbenchFilter.Done),
                    stringResource(R.string.spacepro_inbox_filter_all) to (filter == InboxWorkbenchFilter.All),
                ),
                onSelectIndex = { idx ->
                    filter = when (idx) {
                        0 -> InboxWorkbenchFilter.Open
                        1 -> InboxWorkbenchFilter.Done
                        else -> InboxWorkbenchFilter.All
                    }
                },
            )
        }

        if (visible.isEmpty()) {
            WorkbenchEmptyCard(
                message = stringResource(
                    if (filter == InboxWorkbenchFilter.Done) R.string.spacepro_inbox_empty_done
                    else R.string.spacepro_inbox_empty_open,
                ),
            )
            return
        }

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(bottom = 84.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            items(visible, key = { it.id }) { item ->
                val busy = item.id in mutatingIds
                val progressColor = when (item.linkedProgressState) {
                    "waiting_on_you" -> palette.needsYouText
                    "stuck" -> palette.dangerAccent
                    "done_for_review" -> palette.positiveText
                    "working" -> palette.workingText
                    else -> PicoTheme.colorScheme.labelSecondary
                }
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = if (item.unread && !item.done) palette.cardSurface else palette.readingInset)
                        .padding(horizontal = 20.dp, vertical = 16.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        if (item.unread && !item.done) {
                            StatusDot(color = palette.unreadDot, size = 9.dp)
                        }
                        Text(
                            text = item.title,
                            style = spatialSubtitleStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f),
                        )
                        Button(
                            onClick = {
                                confirmHaptic()
                                playSound(if (item.done) SpatialSoundCue.On else SpatialSoundCue.Success)
                                onToggleDone(item.id, !item.done)
                            },
                            enabled = !busy,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.controlFill,
                                contentColor = palette.primaryInk,
                            ),
                        ) {
                            Text(
                                text = stringResource(
                                    if (item.done) R.string.spacepro_inbox_reopen else R.string.spacepro_inbox_mark_done,
                                ),
                                style = spatialMetaStyle(),
                                maxLines = 1,
                            )
                        }
                    }

                    if (item.preview.isNotBlank()) {
                        Text(
                            text = item.preview,
                            style = spatialBodyStyle(),
                            color = PicoTheme.colorScheme.labelSecondary,
                            maxLines = 3,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }

                    if (!item.linkedStatusLine.isNullOrBlank()) {
                        Text(
                            text = listOfNotNull(
                                item.linkedLeaderName?.takeIf(String::isNotBlank),
                                item.linkedStatusLine.takeIf(String::isNotBlank),
                            ).joinToString(" · "),
                            style = spatialMetaStyle(),
                            color = progressColor,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }

                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        val meta = listOfNotNull(
                            item.source.takeIf(String::isNotBlank),
                            item.sender?.takeIf(String::isNotBlank),
                        ).joinToString(" · ")
                        if (meta.isNotBlank()) {
                            Text(
                                text = meta,
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelTertiary,
                                maxLines = 1,
                            )
                        }
                        if (item.unread && !item.done) {
                            WorkbenchTag(stringResource(R.string.spacepro_inbox_unread), palette.positiveText)
                        }
                        when (item.threadState) {
                            "merged" -> WorkbenchTag(stringResource(R.string.spacepro_inbox_thread_merged), palette.positiveText)
                            "closed" -> WorkbenchTag(stringResource(R.string.spacepro_inbox_thread_closed), PicoTheme.colorScheme.labelSecondary)
                        }
                        if (item.now == "done_superseded" || item.doneBy == "superseded") {
                            WorkbenchTag(stringResource(R.string.spacepro_inbox_done_superseded), PicoTheme.colorScheme.labelTertiary)
                        } else if (item.now == "done_aged_out" || item.doneBy == "aged_out") {
                            WorkbenchTag(stringResource(R.string.spacepro_inbox_done_aged_out), PicoTheme.colorScheme.labelTertiary)
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialTodosWorkbench(
    todos: List<Todo>,
    sessions: List<Session>,
    mutatingIds: Set<String>,
    creating: Boolean,
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    onCreateTodo: (title: String) -> Unit,
    onToggleDone: (todoId: String, done: Boolean) -> Unit,
    onRetryTodo: (todoId: String) -> Unit,
    onOpenAgentSession: (SessionKey) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var filter by rememberSaveable { mutableStateOf(TodosWorkbenchFilter.Open) }
    var draftTitle by rememberSaveable { mutableStateOf("") }
    val sessionsByKey = remember(sessions) { sessions.associateBy(Session::key) }
    val visible = remember(todos, filter, sessionsByKey) {
        SpatialWorkbenchModel.filterAndSortTodos(todos, filter, sessionsByKey)
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        WorkbenchActionToolbar(
            badge = badge,
            loading = loading,
            canOpenWeb = canOpenWeb,
            onRefresh = onRefresh,
            onOpenWebView = onOpenWebView,
        ) {
            WorkbenchFilterRow(
                labels = listOf(
                    stringResource(R.string.spacepro_todos_filter_open) to (filter == TodosWorkbenchFilter.Open),
                    stringResource(R.string.spacepro_todos_filter_waiting) to (filter == TodosWorkbenchFilter.Waiting),
                    stringResource(R.string.spacepro_todos_filter_done) to (filter == TodosWorkbenchFilter.Done),
                ),
                onSelectIndex = { idx ->
                    filter = when (idx) {
                        0 -> TodosWorkbenchFilter.Open
                        1 -> TodosWorkbenchFilter.Waiting
                        else -> TodosWorkbenchFilter.Done
                    }
                },
            )
        }

        val inputShape = RoundedCornerShape(SpatialTokens.ControlRadius)
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .clip(inputShape)
                .background(palette.readingInset)
                .border(1.dp, palette.subtleBorder, inputShape)
                .padding(horizontal = 16.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            val canAdd = draftTitle.trim().isNotEmpty() && !creating
            val submitTodo: () -> Unit = {
                val trimmed = draftTitle.trim()
                if (trimmed.isNotEmpty() && !creating) {
                    confirmHaptic()
                    playSound(SpatialSoundCue.Success)
                    onCreateTodo(trimmed)
                    draftTitle = ""
                }
            }
            Box(
                modifier = Modifier
                    .weight(1f)
                    .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                    .padding(horizontal = 4.dp),
                contentAlignment = Alignment.CenterStart,
            ) {
                if (draftTitle.isEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_todos_add_placeholder),
                        style = spatialBodyStyle(),
                        color = palette.secondaryInk,
                        maxLines = 1,
                    )
                }
                BasicTextField(
                    value = draftTitle,
                    onValueChange = { draftTitle = it },
                    singleLine = true,
                    textStyle = spatialBodyStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
                    cursorBrush = SolidColor(palette.accent),
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                    keyboardActions = KeyboardActions(onDone = { submitTodo() }),
                    modifier = Modifier.fillMaxWidth(),
                )
            }
            Button(
                onClick = submitTodo,
                enabled = canAdd,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (canAdd) palette.accent else palette.controlFill,
                    contentColor = if (canAdd) Color.White else palette.primaryInk,
                ),
            ) {
                Text(text = stringResource(R.string.spacepro_todos_add_action), style = spatialBodyStyle(), maxLines = 1)
            }
        }

        if (visible.isEmpty()) {
            val emptyRes = when (filter) {
                TodosWorkbenchFilter.Open -> R.string.spacepro_todos_empty_open
                TodosWorkbenchFilter.Waiting -> R.string.spacepro_todos_empty_waiting
                TodosWorkbenchFilter.Done -> R.string.spacepro_todos_empty_done
            }
            WorkbenchEmptyCard(message = stringResource(emptyRes))
            return
        }

        val zone = remember { ZoneId.systemDefault() }
        val today = remember(visible) { Instant.now().atZone(zone).toLocalDate() }
        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(bottom = 84.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            items(visible, key = { it.id }) { todo ->
                val busy = todo.id in mutatingIds
                val waiting = SpatialWorkbenchModel.isTodoWaiting(todo) { key -> sessionsByKey[key] }
                val dueDay = OverviewGlance.dueDay(todo, zone)
                val dueTone = dueDay?.let { OverviewGlance.dueOf(it, today) }
                val activeAgent = todo.activeAgents.firstOrNull { it.machineId.isNotBlank() && it.sessionId.isNotBlank() }
                val toggleLabel = stringResource(
                    if (todo.isDone) R.string.spacepro_todos_reopen else R.string.spacepro_todos_mark_done,
                )

                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = if (waiting) palette.cautionContainer else palette.readingInset)
                        .padding(horizontal = 18.dp, vertical = 14.dp),
                    verticalAlignment = Alignment.Top,
                    horizontalArrangement = Arrangement.spacedBy(14.dp),
                ) {
                    Box(
                        modifier = Modifier
                            .spatialCompactHitTarget()
                            .clip(CircleShape)
                            .background(if (todo.isDone) palette.positiveText else palette.controlFill)
                            .border(
                                width = 1.5.dp,
                                color = if (todo.isDone) palette.positiveText else palette.tertiaryInk,
                                shape = CircleShape,
                            )
                            .spatialControlFocus(SpatialTokens.PillRadius)
                            .spatialHoverEffect()
                            .clickable(enabled = !busy, role = Role.Button) {
                                confirmHaptic()
                                playSound(if (todo.isDone) SpatialSoundCue.On else SpatialSoundCue.Success)
                                onToggleDone(todo.id, !todo.isDone)
                            }
                            .semantics {
                                contentDescription = toggleLabel
                                role = Role.Button
                            },
                        contentAlignment = Alignment.Center,
                    ) {
                        if (todo.isDone) {
                            SpatialLeadingIcon(drawableRes = R.drawable.ic_spacepro_check, tint = Color.White)
                        }
                    }

                    Column(
                        modifier = Modifier.weight(1f),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            text = todo.title,
                            style = spatialSubtitleStyle().copy(
                                textDecoration = if (todo.isDone) TextDecoration.LineThrough else TextDecoration.None,
                            ),
                            color = if (todo.isDone) PicoTheme.colorScheme.labelSecondary else PicoTheme.colorScheme.labelPrimary,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )

                        val summary = todo.ask?.question?.takeIf(String::isNotBlank)
                            ?: todo.wait?.reason?.takeIf(String::isNotBlank)
                            ?: todo.notes.takeIf(String::isNotBlank)
                        if (summary != null) {
                            Text(
                                text = summary,
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                                maxLines = 3,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }

                        if (!todo.startError.isNullOrBlank()) {
                            Text(
                                text = todo.startError!!,
                                style = spatialMetaStyle(),
                                color = palette.dangerAccent,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }

                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            if (waiting) {
                                WorkbenchTag(stringResource(R.string.spacepro_todos_waiting), palette.needsYouText)
                            }
                            if (dueTone == GlanceDue.Overdue && !todo.isDone) {
                                WorkbenchTag(stringResource(R.string.spacepro_todos_overdue), palette.dangerAccent)
                            } else if (dueDay != null && !todo.isDone) {
                                WorkbenchTag(dueDay.toString(), PicoTheme.colorScheme.labelSecondary)
                            }
                            if (todo.priority == "high" && !todo.isDone) {
                                WorkbenchTag(stringResource(R.string.spacepro_todos_priority_high), palette.workingText)
                            }
                            todo.stage?.takeIf(String::isNotBlank)?.let { stage ->
                                WorkbenchTag(stage, PicoTheme.colorScheme.labelSecondary)
                            }
                            if (activeAgent != null) {
                                Button(
                                    onClick = { onOpenAgentSession(activeAgent.key) },
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialCompactHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.controlFill,
                                        contentColor = palette.primaryInk,
                                    ),
                                ) {
                                    Text(stringResource(R.string.spacepro_todos_open_agent), style = spatialMetaStyle(), maxLines = 1)
                                }
                            }
                            if (!todo.startError.isNullOrBlank() && !todo.isDone) {
                                Button(
                                    onClick = { onRetryTodo(todo.id) },
                                    enabled = !busy,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialCompactHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.controlFill,
                                        contentColor = palette.primaryInk,
                                    ),
                                ) {
                                    Text(stringResource(R.string.spacepro_retry), style = spatialMetaStyle(), maxLines = 1)
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun SpatialMachinesWorkbench(
    state: SpatialUiState,
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    onOpenComputerSessions: (machineId: String) -> Unit,
    onOpenRemoteScreen: (Machine) -> Unit,
    onStartQuickAgentOnMachine: (machineId: String) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val cards = remember(state.machines, state.sessions, state.hubParity) {
        SpatialWorkbenchModel.buildMachineCards(state.machines, state.sessions, state.hubParity)
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        WorkbenchActionToolbar(
            badge = badge,
            loading = loading,
            canOpenWeb = canOpenWeb,
            onRefresh = onRefresh,
            onOpenWebView = onOpenWebView,
        )

        if (cards.isEmpty()) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_machines_empty))
            return
        }

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(bottom = 84.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
        items(cards, key = { it.machine.id }) { card ->
            val machine = card.machine
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .readingSurface(fill = if (machine.online) palette.cardSurface else palette.readingInset)
                    .padding(horizontal = 20.dp, vertical = 18.dp),
                verticalArrangement = Arrangement.spacedBy(14.dp),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    StatusDot(
                        color = if (machine.online) palette.unreadDot else PicoTheme.colorScheme.labelQuaternary,
                        size = 11.dp,
                    )
                    Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                        Text(
                            text = machine.displayName,
                            style = spatialSubtitleStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        val detail = listOfNotNull(
                            stringResource(if (machine.online) R.string.spacepro_computer_online else R.string.spacepro_computer_offline),
                            machine.os?.takeIf(String::isNotBlank),
                            stringResource(R.string.spacepro_machines_sessions_count, card.totalSessions).takeIf { card.totalSessions > 0 },
                        ).joinToString(" · ")
                        Text(
                            text = detail,
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelSecondary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    if (card.needsYouCount > 0) {
                        CountPill(count = card.needsYouCount, accent = palette.needsYouText)
                    }
                    if (card.workingCount > 0) {
                        CountPill(count = card.workingCount, accent = palette.workingText)
                    }
                }

                if (machine.online && (card.cpuPercent != null || card.memoryPercent != null)) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        card.cpuPercent?.let { cpu ->
                            MachineMetricGauge(
                                label = stringResource(R.string.spacepro_overview_cpu, "$cpu%"),
                                percent = cpu,
                                modifier = Modifier.weight(1f),
                            )
                        }
                        card.memoryPercent?.let { mem ->
                            MachineMetricGauge(
                                label = stringResource(R.string.spacepro_overview_memory, "$mem%"),
                                percent = mem,
                                modifier = Modifier.weight(1f),
                            )
                        }
                    }
                } else if (machine.online) {
                    Text(
                        text = stringResource(R.string.spacepro_machines_no_metrics),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelTertiary,
                    )
                }

                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    val secondaryColors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    )
                    Button(
                        onClick = { onOpenRemoteScreen(machine) },
                        enabled = machine.online,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = if (machine.online) {
                            ButtonDefaults.buttonColors(containerColor = palette.accent, contentColor = Color.White)
                        } else {
                            secondaryColors
                        },
                        leadingIcon = {
                            SpatialLeadingIcon(
                                drawableRes = R.drawable.ic_spacepro_screen,
                                tint = if (machine.online) Color.White else palette.secondaryInk,
                            )
                        },
                    ) {
                        Text(stringResource(R.string.spacepro_open_remote_screen), style = spatialMetaStyle(), maxLines = 1)
                    }
                    Button(
                        onClick = { onOpenComputerSessions(machine.id) },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = secondaryColors,
                    ) {
                        Text(stringResource(R.string.spacepro_machines_view_sessions), style = spatialMetaStyle(), maxLines = 1)
                    }
                    if (machine.online) {
                        Button(
                            onClick = { onStartQuickAgentOnMachine(machine.id) },
                            enabled = !state.startingQuickAgent,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = secondaryColors,
                        ) {
                            Text(stringResource(R.string.spacepro_machines_new_agent), style = spatialMetaStyle(), maxLines = 1)
                        }
                    }
                }
            }
        }
        }
    }
}

@Composable
private fun MachineMetricGauge(
    label: String,
    percent: Int,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val fill = when (GlanceLoad.of(percent)) {
        GlanceLoad.High -> palette.dangerAccent
        GlanceLoad.Raised -> palette.workingDot
        GlanceLoad.Normal -> palette.accent
    }
    Column(modifier = modifier, verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Text(text = label, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary, maxLines = 1)
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .height(8.dp)
                .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                .background(palette.controlFill),
        ) {
            Box(
                modifier = Modifier
                    .fillMaxWidth((percent.coerceIn(0, 100) / 100f).coerceAtLeast(0.02f))
                    .height(8.dp)
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(fill),
            )
        }
    }
}

@Composable
internal fun WorkbenchTag(
    label: String,
    accent: Color,
) {
    val palette = LocalSpatialPalette.current
    Text(
        text = label,
        style = spatialMetaStyle(),
        color = accent,
        maxLines = 1,
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(palette.controlFill)
            .padding(horizontal = 10.dp, vertical = 4.dp),
    )
}

@Composable
internal fun WorkbenchEmptyCard(
    message: String,
) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = 200.dp)
            .readingSurface(fill = palette.readingInset)
            .padding(28.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = message,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
    }
}
