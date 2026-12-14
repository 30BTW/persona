package persona.feature.agents

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import persona.core.contracts.Todo
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSearchField
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSheet
import persona.core.designsystem.JTag
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.TodoDependentItem
import persona.core.domain.tasks.TodoPrerequisiteItem
import persona.core.domain.tasks.TodoPrerequisiteState
import persona.core.domain.tasks.eligibleAfterCandidates
import persona.core.domain.tasks.resolveTodoDependents
import persona.core.domain.tasks.resolveTodoPrerequisites

/** Holds dependency projections and sheet/busy state for [TodoDetailScreen] without inflating its Compose budget. */
@Stable
internal class TodoDependenciesState {
    var todosById: Map<String, Todo> = emptyMap()
    var prerequisites: List<TodoPrerequisiteItem> = emptyList()
    var dependents: List<TodoDependentItem> = emptyList()
    var addOpen by mutableStateOf(false)
    var busy by mutableStateOf(false)
}

@Composable
internal fun rememberTodoDependenciesState(todo: Todo, todos: List<Todo>): TodoDependenciesState {
    val state = remember(todo.id) { TodoDependenciesState() }
    val todosById = remember(todos) { todos.associateBy { it.id } }
    state.todosById = todosById
    state.prerequisites = remember(todo, todosById) { resolveTodoPrerequisites(todo, todosById) }
    state.dependents = remember(todo, todos) { resolveTodoDependents(todo, todos) }
    return state
}

/** Hosts [TodoAddAfterSheet] and removal mutation handling for [TodoDetailScreen]. */
@Composable
internal fun TodoDependenciesHost(
    todo: Todo,
    todos: List<Todo>,
    tasks: TasksStore?,
    open: Boolean,
    addOpen: Boolean,
    onAddOpenChange: (Boolean) -> Unit,
) {
    if (!addOpen || !open || tasks == null) return
    val feedback = LocalAppFeedback.current
    val addedToast = stringResource(R.string.agents_tasks_kernel_blocker_added_toast)
    TodoAddAfterSheet(
        todo = todo,
        todos = todos,
        tasks = tasks,
        onDismiss = { onAddOpenChange(false) },
        onAdded = {
            onAddOpenChange(false)
            feedback?.notice(addedToast, FeedbackStyle.Success)
        },
    )
}

/**
 * Builds the `after` prerequisite ID list for `PATCH /api/v1/todos/{id}`, dropping deleted prerequisite IDs
 * unknown to both [todosById] and `todo.prerequisites` so the hub's `checkPiecesNow` does not reject the write
 * with HTTP 400.
 *
 * Keeps an existing `after` ID when:
 * - it is present in [todosById], OR
 * - `todo.prerequisites` carries an entry for it with a non-blank title (preserving valid closed prerequisites
 *   that fell outside the loaded list's `closed_limit` window).
 *
 * Trims, removes self-references and [removeId], deduplicates while preserving order, and appends [addId].
 */
internal fun nextTodoAfterIds(
    todo: Todo,
    todosById: Map<String, Todo>,
    addId: String? = null,
    removeId: String? = null,
): List<String> {
    val selfId = todo.id.trim()
    val dropId = removeId?.trim()?.takeIf(String::isNotEmpty)
    val titledServerPrereqs = todo.prerequisites
        .orEmpty()
        .asSequence()
        .filter { it.title.isNotBlank() }
        .map { it.todoId.raw.trim() }
        .filter(String::isNotEmpty)
        .toSet()

    val next = LinkedHashSet<String>()
    for (raw in todo.after) {
        val id = raw.trim()
        if (id.isEmpty() || id == selfId || id == dropId) continue
        if (id in todosById || id in titledServerPrereqs) {
            next.add(id)
        }
    }
    addId?.trim()?.takeIf { it.isNotEmpty() && it != selfId && it != dropId }?.let(next::add)
    return next.toList()
}

internal fun removeTodoAfterPrerequisite(
    todo: Todo,
    todosById: Map<String, Todo>,
    removeId: String,
    tasks: TasksStore?,
    scope: CoroutineScope,
    setBusy: (Boolean) -> Unit,
    onRemoved: () -> Unit,
    onError: (String) -> Unit,
    fallbackError: String,
) {
    val store = tasks ?: return
    setBusy(true)
    scope.launch {
        try {
            store.setTodoAfter(
                todo.id,
                nextTodoAfterIds(todo = todo, todosById = todosById, removeId = removeId),
            )
            onRemoved()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            onError(error.message?.takeIf(String::isNotBlank) ?: fallbackError)
        } finally {
            setBusy(false)
        }
    }
}

/**
 * Renders "Blocked by" and "Blocks" sections on [TodoDetailScreen] strictly by task title (never exposing raw
 * `todo_` IDs), supporting cross-request `after` dependencies and direct removal/addition without `part_of`.
 */
internal fun LazyListScope.todoDependenciesSections(
    prerequisites: List<TodoPrerequisiteItem>,
    dependents: List<TodoDependentItem>,
    canEdit: Boolean,
    busy: Boolean,
    onOpenTodo: (String) -> Unit,
    onRemoveAfter: (String) -> Unit,
    onAddBlocker: () -> Unit,
) {
    if (prerequisites.isNotEmpty()) {
        item(key = "todo-detail-blocked-by-header") {
            JSectionHeader(
                title = stringResource(R.string.agents_tasks_kernel_blocked_by_title),
                count = prerequisites.size,
                modifier = Modifier.testTag("todo-detail-blocked-by-header"),
            )
        }
        val totalRows = prerequisites.size + if (canEdit) 1 else 0
        item(key = "todo-detail-blocked-by-group") {
            Column(Modifier.fillMaxWidth()) {
                prerequisites.forEachIndexed { index, prereq ->
                    JGroupItem(GroupPosition.of(index, totalRows)) {
                        TodoPrerequisiteRow(
                            item = prereq,
                            canEdit = canEdit,
                            busy = busy,
                            onOpenTodo = onOpenTodo,
                            onRemove = { onRemoveAfter(prereq.id) },
                        )
                    }
                }
                if (canEdit) {
                    JGroupItem(GroupPosition.of(prerequisites.size, totalRows)) {
                        JRow(
                            title = stringResource(R.string.agents_tasks_kernel_add_blocker),
                            leadingIcon = PersonaIcons.add,
                            leadingIconTint = PersonaTheme.palette.accent,
                            onClick = onAddBlocker,
                            enabled = !busy,
                            modifier = Modifier.testTag("todo-detail-add-blocker"),
                        )
                    }
                }
            }
        }
    }
    if (dependents.isNotEmpty()) {
        item(key = "todo-detail-blocks-header") {
            JSectionHeader(
                title = stringResource(R.string.agents_tasks_kernel_blocks_title),
                count = dependents.size,
                modifier = Modifier.testTag("todo-detail-blocks-header"),
            )
        }
        item(key = "todo-detail-blocks-group") {
            Column(Modifier.fillMaxWidth()) {
                dependents.forEachIndexed { index, dep ->
                    JGroupItem(GroupPosition.of(index, dependents.size)) {
                        JRow(
                            title = dep.title,
                            leadingIcon = PersonaIcons.todo,
                            onClick = { onOpenTodo(dep.id) },
                            chevron = true,
                            modifier = Modifier.testTag("todo-detail-blocks-${dep.id}"),
                        )
                    }
                }
                Spacer(Modifier.height(Tokens.Space.xs))
                Text(
                    text = stringResource(R.string.agents_tasks_kernel_blocks_hint),
                    style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink3,
                    modifier = Modifier.padding(horizontal = Tokens.Space.xs),
                )
            }
        }
    }
}

@Composable
private fun TodoPrerequisiteRow(
    item: TodoPrerequisiteItem,
    canEdit: Boolean,
    busy: Boolean,
    onOpenTodo: (String) -> Unit,
    onRemove: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val statusLabel = stringResource(
        when (item.state) {
            TodoPrerequisiteState.Done -> R.string.agents_tasks_kernel_phase_done
            TodoPrerequisiteState.Cancelled -> R.string.agents_tasks_kernel_phase_cancelled
            TodoPrerequisiteState.Open -> R.string.agents_tasks_kernel_blocker_status_open
        },
    )
    val statusTone = if (item.state == TodoPrerequisiteState.Done) Status.Unread else Status.Idle
    JRow(
        onClick = if (item.openable) ({ onOpenTodo(item.id) }) else null,
        chevron = item.openable,
        modifier = Modifier.testTag("todo-detail-blocked-by-${item.id}"),
        trailing = {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                if (item.title != null) JTag(text = statusLabel, status = statusTone)
                if (canEdit && item.removable) {
                    JIconButton(
                        icon = PersonaIcons.close,
                        contentDescription = stringResource(R.string.agents_tasks_kernel_remove_blocker),
                        onClick = onRemove,
                        enabled = !busy,
                        raised = false,
                        modifier = Modifier.testTag("todo-detail-blocked-by-remove-${item.id}"),
                    )
                }
            }
        },
    ) {
        JIcon(PersonaIcons.todo, null, tint = palette.ink2)
        Spacer(Modifier.width(Tokens.Space.m))
        Text(
            text = item.title ?: stringResource(R.string.agents_tasks_kernel_deleted_task),
            style = PersonaTheme.type.body,
            color = if (item.title != null) palette.ink else palette.ink3,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
    }
}

/** Action sheet on [TodoDetailScreen] offering "Add blocker" (while open) and "Delete". */
@Composable
internal fun TodoDetailActionMenu(
    canAddBlocker: Boolean,
    onAddBlocker: () -> Unit,
    onDelete: () -> Unit,
    onDismiss: () -> Unit,
) {
    val actions = buildList {
        if (canAddBlocker) {
            add(
                JAction(
                    label = stringResource(R.string.agents_tasks_kernel_add_blocker),
                    icon = PersonaIcons.add,
                    onClick = onAddBlocker,
                ),
            )
        }
        add(
            JAction(
                label = stringResource(R.string.agents_todo_delete_title),
                icon = PersonaIcons.delete,
                destructive = true,
                onClick = onDelete,
            ),
        )
    }
    JActionSheet(
        actions = actions,
        onDismiss = onDismiss,
        title = stringResource(R.string.agents_todo_actions),
    )
}

/**
 * Title-search picker sheet for adding an `after` prerequisite directly on a to-do (no `part_of` required).
 * Excludes self, existing `after` prerequisites, closed/cancelled items, parent requests, and cycles.
 */
@Composable
internal fun TodoAddAfterSheet(
    todo: Todo,
    todos: List<Todo>,
    tasks: TasksStore,
    onDismiss: () -> Unit,
    onAdded: () -> Unit,
) {
    var search by remember(todo.id) { mutableStateOf("") }
    var saving by remember(todo.id) { mutableStateOf(false) }
    var errorText by remember(todo.id) { mutableStateOf<String?>(null) }
    val scope = rememberCoroutineScope()
    val fallbackError = stringResource(R.string.agents_tasks_kernel_action_failed)
    val candidates = remember(todo, todos, search) {
        eligibleAfterCandidates(target = todo, todos = todos, query = search)
    }

    JSheet(
        onDismiss = onDismiss,
        title = stringResource(R.string.agents_tasks_kernel_add_blocker),
        dismissible = !saving,
        scrollable = true,
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            errorText?.let { message ->
                JNotice(
                    text = message,
                    status = Status.NeedsYou,
                    icon = PersonaIcons.error,
                    modifier = Modifier.testTag("todo-add-after-error"),
                )
            }
            JSearchField(
                query = search,
                onQueryChange = {
                    search = it
                    errorText = null
                },
                placeholder = stringResource(R.string.agents_tasks_kernel_blocker_search_placeholder),
                modifier = Modifier.fillMaxWidth().testTag("todo-add-after-search"),
            )
            if (candidates.isEmpty()) {
                Text(
                    text = stringResource(R.string.agents_tasks_kernel_blocker_no_tasks),
                    style = PersonaTheme.type.callout,
                    color = PersonaTheme.palette.ink2,
                    modifier = Modifier.testTag("todo-add-after-empty"),
                )
            } else {
                Column {
                    candidates.forEachIndexed { index, candidate ->
                        JGroupItem(GroupPosition.of(index, candidates.size)) {
                            JRow(
                                title = candidate.title,
                                leadingIcon = PersonaIcons.todo,
                                enabled = !saving,
                                modifier = Modifier.testTag("todo-add-after-candidate-${candidate.id}"),
                                onClick = {
                                    if (saving) return@JRow
                                    saving = true
                                    errorText = null
                                    scope.launch {
                                        try {
                                            tasks.setTodoAfter(
                                                todo.id,
                                                nextTodoAfterIds(
                                                    todo = todo,
                                                    todosById = todos.associateBy { it.id },
                                                    addId = candidate.id,
                                                ),
                                            )
                                            onAdded()
                                        } catch (cancelled: CancellationException) {
                                            throw cancelled
                                        } catch (error: Exception) {
                                            errorText = error.message?.takeIf(String::isNotBlank) ?: fallbackError
                                        } finally {
                                            saving = false
                                        }
                                    }
                                },
                            )
                        }
                    }
                }
            }
        }
    }
}
