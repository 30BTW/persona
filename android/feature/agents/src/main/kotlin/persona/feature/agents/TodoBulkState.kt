package persona.feature.agents

import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import persona.core.contracts.DirectionTree
import persona.core.domain.tasks.PendingDecisionItem
import persona.core.domain.tasks.TodoViewProjection
import persona.core.domain.tasks.checksAsOpen
import persona.core.domain.tasks.pendingDecisionItems
import androidx.compose.ui.state.ToggleableState
import java.time.LocalDate
import java.time.ZoneId
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.sync.withPermit
import persona.core.contracts.Todo
import persona.core.contracts.TodoDue
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.TodoBulkAction
import persona.core.domain.tasks.TodoBulkExecutor
import persona.core.domain.tasks.TodoBulkProgress
import persona.core.domain.tasks.TodoBulkUndo
import persona.core.domain.tasks.dueForDay

private const val BULK_CONCURRENCY_LIMIT = 4
private const val BULK_UNDO_TIMEOUT_MS = 5_000L

private sealed interface SingleBulkOutcome {
    data class Succeeded(val completedDoneAt: String? = null, val wasCompleted: Boolean = false) : SingleBulkOutcome
    data class Failed(val error: String) : SingleBulkOutcome
}

/** Outcome of a completed bulk run, used by the UI for notices / haptics. */
internal data class TodoBulkRunOutcome(
    val action: TodoBulkAction,
    val succeededCount: Int,
    val failedCount: Int,
    val completedCount: Int,
)

/** Production [TodoBulkExecutor] backed by [TasksStore]. */
internal class TasksStoreTodoBulkExecutor(private val store: TasksStore) : TodoBulkExecutor {
    override suspend fun completeTodo(todo: Todo): Todo = store.setTodoDone(todo, true)
    override suspend fun reopenTodo(todo: Todo): Todo = store.setTodoDone(todo, false)
    override suspend fun setTodoDue(id: String, due: TodoDue): Todo = store.setTodoDue(id, due)
    override suspend fun clearTodoDue(id: String): Todo = store.clearTodoDue(id)
    override suspend fun setTodoPriority(id: String, priority: String): Todo = store.setTodoPriority(id, priority)
    override suspend fun deleteTodo(id: String) = store.deleteTodo(id)
    override fun reloadTodos() = store.reloadTodos()
}

/**
 * Multi-select state machine and bounded-concurrency batch runner for `TodosScreen`
 * (aligned with Web `TodoBulkStore` and `useTodoBulk`).
 */
@Stable
internal class TodoBulkState(
    private val executor: TodoBulkExecutor?,
    private val undoTimeoutMs: Long = BULK_UNDO_TIMEOUT_MS,
) {
    var selecting by mutableStateOf(false)
        private set
    var selected by mutableStateOf<Set<String>>(emptySet())
        private set
    var failed by mutableStateOf<Map<String, String>>(emptyMap())
        private set
    var progress by mutableStateOf<TodoBulkProgress?>(null)
        private set
    var lastAction by mutableStateOf<TodoBulkAction?>(null)
        private set
    var undo by mutableStateOf<TodoBulkUndo?>(null)
        private set

    private var undoTimerJob: Job? = null

    val enabled: Boolean get() = executor != null
    val busy: Boolean get() = progress != null
    val selectedCount: Int get() = selected.size

    fun enter(initialIds: Collection<String> = emptyList()) {
        if (!enabled || busy) return
        cancelUndoTimer()
        selecting = true
        selected = initialIds.toSet()
        failed = emptyMap()
        progress = null
        lastAction = null
        undo = null
    }

    fun exit() {
        if (busy) return
        cancelUndoTimer()
        selecting = false
        selected = emptySet()
        failed = emptyMap()
        progress = null
        lastAction = null
        undo = null
    }

    fun toggle(id: String) {
        if (!selecting || busy) return
        if (id in selected) {
            selected = selected - id
            if (id in failed) failed = failed - id
        } else {
            selected = selected + id
        }
    }

    /** Section toggle: picks every id in [ids], or unpicks them when every id is already picked. */
    fun toggleMany(ids: Collection<String>) {
        if (!selecting || busy || ids.isEmpty()) return
        val allSelected = ids.all { it in selected }
        if (allSelected) {
            selected = selected - ids.toSet()
            failed = failed - ids.toSet()
        } else {
            selected = selected + ids
        }
    }

    /** Selects all [visibleIds] in the current filtered list, or deselects them if all are already selected. */
    fun toggleSelectAll(visibleIds: Collection<String>) = toggleMany(visibleIds)

    fun allSelected(ids: Collection<String>): Boolean = ids.isNotEmpty() && ids.all { it in selected }

    fun sectionState(ids: Collection<String>): ToggleableState {
        if (ids.isEmpty()) return ToggleableState.Off
        val count = ids.count { it in selected }
        return when (count) {
            0 -> ToggleableState.Off
            ids.size -> ToggleableState.On
            else -> ToggleableState.Indeterminate
        }
    }

    /** Drops IDs that are no longer in [presentIds] (e.g. deleted remotely). */
    fun prune(presentIds: Set<String>) {
        if (!selecting || busy) return
        val gone = selected.filterNot { it in presentIds }
        if (gone.isEmpty()) return
        val goneSet = gone.toSet()
        selected = selected - goneSet
        failed = failed - goneSet
    }

    fun rowError(id: String): String? = failed[id]

    fun isSelected(id: String): Boolean = id in selected

    suspend fun runComplete(
        todos: List<Todo>,
        isOpen: (Todo) -> Boolean,
        concernSkipMessage: String,
        fallbackErrorMessage: String,
        undoScope: CoroutineScope? = null,
    ): TodoBulkRunOutcome? = runAction(
        action = TodoBulkAction.Complete,
        targetIds = selected.toList(),
        todos = todos,
        isOpen = isOpen,
        zone = ZoneId.systemDefault(),
        concernSkipMessage = concernSkipMessage,
        fallbackErrorMessage = fallbackErrorMessage,
        undoScope = undoScope,
    )

    suspend fun runSetDue(
        day: LocalDate?,
        todos: List<Todo>,
        zone: ZoneId,
        fallbackErrorMessage: String,
    ): TodoBulkRunOutcome? = runAction(
        action = TodoBulkAction.SetDue(day),
        targetIds = selected.toList(),
        todos = todos,
        isOpen = { !it.isDone },
        zone = zone,
        concernSkipMessage = "",
        fallbackErrorMessage = fallbackErrorMessage,
        undoScope = null,
    )

    suspend fun runSetPriority(
        priority: String,
        todos: List<Todo>,
        fallbackErrorMessage: String,
    ): TodoBulkRunOutcome? = runAction(
        action = TodoBulkAction.SetPriority(priority),
        targetIds = selected.toList(),
        todos = todos,
        isOpen = { !it.isDone },
        zone = ZoneId.systemDefault(),
        concernSkipMessage = "",
        fallbackErrorMessage = fallbackErrorMessage,
        undoScope = null,
    )

    suspend fun runDelete(
        todos: List<Todo>,
        fallbackErrorMessage: String,
    ): TodoBulkRunOutcome? = runAction(
        action = TodoBulkAction.Delete,
        targetIds = selected.toList(),
        todos = todos,
        isOpen = { !it.isDone },
        zone = ZoneId.systemDefault(),
        concernSkipMessage = "",
        fallbackErrorMessage = fallbackErrorMessage,
        undoScope = null,
    )

    suspend fun retryFailed(
        todos: List<Todo>,
        isOpen: (Todo) -> Boolean,
        zone: ZoneId,
        concernSkipMessage: String,
        fallbackErrorMessage: String,
        undoScope: CoroutineScope? = null,
    ): TodoBulkRunOutcome? {
        val action = lastAction ?: return null
        val ids = failed.keys.toList()
        if (ids.isEmpty()) return null
        return runAction(
            action = action,
            targetIds = ids,
            todos = todos,
            isOpen = isOpen,
            zone = zone,
            concernSkipMessage = concernSkipMessage,
            fallbackErrorMessage = fallbackErrorMessage,
            undoScope = undoScope,
        )
    }

    /** Reopens each to-do from the latest completed batch that still has the exact saved `doneAt`. */
    suspend fun undoLastComplete(currentTodos: () -> List<Todo>): String? {
        val exec = executor ?: return null
        val snapshot = undo ?: return null
        cancelUndoTimer()
        undo = null
        val byId = currentTodos().associateBy { it.id }
        val semaphore = Semaphore(BULK_CONCURRENCY_LIMIT)
        val errorLock = Mutex()
        var firstError: String? = null
        coroutineScope {
            snapshot.completed.map { (id, savedDoneAt) ->
                async {
                    semaphore.withPermit {
                        val now = byId[id] ?: return@withPermit
                        if (now.doneAt != savedDoneAt) return@withPermit
                        try {
                            exec.reopenTodo(now)
                        } catch (cancelled: CancellationException) {
                            throw cancelled
                        } catch (error: Exception) {
                            errorLock.withLock {
                                if (firstError == null) firstError = error.message.orEmpty()
                            }
                        }
                    }
                }
            }.awaitAll()
        }
        exec.reloadTodos()
        return firstError
    }

    private suspend fun runAction(
        action: TodoBulkAction,
        targetIds: List<String>,
        todos: List<Todo>,
        isOpen: (Todo) -> Boolean,
        zone: ZoneId,
        concernSkipMessage: String,
        fallbackErrorMessage: String,
        undoScope: CoroutineScope?,
    ): TodoBulkRunOutcome? {
        val exec = executor ?: return null
        if (!selecting || busy || targetIds.isEmpty()) return null
        val byId = todos.associateBy { it.id }
        val items = targetIds.mapNotNull { byId[it] }
        if (items.isEmpty()) return null

        cancelUndoTimer()
        undo = null
        failed = emptyMap()
        lastAction = action
        progress = TodoBulkProgress(done = 0, total = items.size)

        val semaphore = Semaphore(BULK_CONCURRENCY_LIMIT)
        val lock = Mutex()
        val succeeded = LinkedHashSet<String>()
        val failedMap = LinkedHashMap<String, String>()
        val completed = mutableListOf<Pair<String, String?>>()
        var through = 0

        try {
            coroutineScope {
                items.map { todo ->
                    async {
                        semaphore.withPermit {
                            val outcome = executeSingle(exec, action, todo, isOpen, zone, concernSkipMessage, fallbackErrorMessage)
                            lock.withLock {
                                when (outcome) {
                                    is SingleBulkOutcome.Succeeded -> {
                                        succeeded += todo.id
                                        if (outcome.wasCompleted) {
                                            completed += todo.id to outcome.completedDoneAt
                                        }
                                    }
                                    is SingleBulkOutcome.Failed -> {
                                        failedMap[todo.id] = outcome.error
                                    }
                                }
                                through++
                                if (progress != null) {
                                    progress = TodoBulkProgress(done = through, total = items.size)
                                }
                            }
                        }
                    }
                }.awaitAll()
            }
        } finally {
            progress = null
        }

        // Succeeded items leave the selection; failed items remain selected and marked for Retry.
        if (selecting) {
            selected = selected - succeeded
            failed = failedMap
        }
        if (action is TodoBulkAction.Complete && completed.isNotEmpty() && selecting) {
            val nextUndo = TodoBulkUndo(completed.size, completed.toList())
            undo = nextUndo
            if (undoScope != null && undoTimeoutMs > 0L) {
                undoTimerJob = undoScope.launch {
                    delay(undoTimeoutMs)
                    if (undo == nextUndo) undo = null
                }
            }
        }
        if (succeeded.isNotEmpty()) {
            exec.reloadTodos()
        }
        return TodoBulkRunOutcome(
            action = action,
            succeededCount = succeeded.size,
            failedCount = failedMap.size,
            completedCount = completed.size,
        )
    }

    private suspend fun executeSingle(
        exec: TodoBulkExecutor,
        action: TodoBulkAction,
        todo: Todo,
        isOpen: (Todo) -> Boolean,
        zone: ZoneId,
        concernSkipMessage: String,
        fallbackErrorMessage: String,
    ): SingleBulkOutcome = try {
        when (action) {
            TodoBulkAction.Complete -> {
                if (!isOpen(todo)) {
                    SingleBulkOutcome.Succeeded(wasCompleted = false)
                } else if (todo.kind == "concern") {
                    SingleBulkOutcome.Failed(concernSkipMessage)
                } else {
                    val saved = exec.completeTodo(todo)
                    SingleBulkOutcome.Succeeded(completedDoneAt = saved.doneAt, wasCompleted = true)
                }
            }
            is TodoBulkAction.SetDue -> {
                val targetDay = action.day
                if (targetDay == null) {
                    if (todo.dueAt != null || todo.dueDate != null) {
                        exec.clearTodoDue(todo.id)
                    }
                } else {
                    exec.setTodoDue(todo.id, todo.dueForDay(targetDay, zone))
                }
                SingleBulkOutcome.Succeeded()
            }
            is TodoBulkAction.SetPriority -> {
                exec.setTodoPriority(todo.id, action.priority)
                SingleBulkOutcome.Succeeded()
            }
            TodoBulkAction.Delete -> {
                exec.deleteTodo(todo.id)
                SingleBulkOutcome.Succeeded()
            }
        }
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (error: Exception) {
        SingleBulkOutcome.Failed(error.message?.takeIf(String::isNotBlank) ?: fallbackErrorMessage)
    }

    private fun cancelUndoTimer() {
        undoTimerJob?.cancel()
        undoTimerJob = null
    }
}

/** Bundled B1 controllers held outside [TodosScreen] to keep its compose budget slim. */
internal data class TodoScreenB1Controllers(
    val bulk: TodoBulkState,
    val decisionQueue: DecisionQueueState,
    val pendingDecisions: List<PendingDecisionItem>,
    val visibleIds: List<String>,
    val isTodoOpen: (Todo) -> Boolean,
)

@Composable
internal fun rememberTodoScreenB1Controllers(
    tasks: TasksStore?,
    todos: List<Todo>,
    filtered: List<Todo>,
    view: TodosView,
    directions: DirectionTree?,
    projection: TodoViewProjection,
): TodoScreenB1Controllers {
    val bulk = remember(tasks) { TodoBulkState(tasks?.let(::TasksStoreTodoBulkExecutor)) }
    val decisionQueue = remember(tasks) { DecisionQueueState(tasks) }
    val presentIds = remember(todos) { todos.mapTo(HashSet()) { it.id } }
    LaunchedEffect(presentIds) {
        bulk.prune(presentIds)
    }
    LaunchedEffect(view) {
        if (view != TodosView.List) {
            bulk.exit()
        }
    }
    val directionTitles = remember(directions) {
        directions?.directions.orEmpty()
            .filter { !it.secretary && it.name.isNotBlank() }
            .flatMap { dir -> dir.tasks.map { task -> task.id to dir.name } }
            .toMap()
    }
    val pendingDecisions = remember(todos, directionTitles) {
        pendingDecisionItems(todos) { todoId -> directionTitles[todoId] }
    }
    val visibleIds = remember(filtered) { filtered.map { it.id } }
    val openById = remember(projection) {
        if (projection.useView) {
            projection.sections.values.flatten().flatMap { row ->
                row.members.map { member -> member.id to !row.closed }
            }.toMap()
        } else {
            projection.legacy.sections.values.flatten().flatMap { group ->
                group.members.map { member -> member.id to member.checksAsOpen(group.triage.getValue(member.id)) }
            }.toMap()
        }
    }
    val isTodoOpen: (Todo) -> Boolean = remember(openById) {
        { todo -> openById[todo.id] ?: !todo.isDone }
    }
    return TodoScreenB1Controllers(
        bulk = bulk,
        decisionQueue = decisionQueue,
        pendingDecisions = pendingDecisions,
        visibleIds = visibleIds,
        isTodoOpen = isTodoOpen,
    )
}
