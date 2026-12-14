package persona.feature.agents

import android.graphics.Bitmap
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.test.performTextInput
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.Instant
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Hello
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskPrerequisite
import persona.core.contracts.Todo
import persona.core.contracts.api.ConditionalTaskRead
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.CoreTaskAccept
import persona.core.contracts.api.CoreTaskAcceptance
import persona.core.contracts.api.CoreTaskBlocker
import persona.core.contracts.api.CoreTaskContent
import persona.core.contracts.api.CoreTaskCreate
import persona.core.contracts.api.CoreTaskDetail
import persona.core.contracts.api.CoreTaskDetailRow
import persona.core.contracts.api.CoreTaskDoneCheck
import persona.core.contracts.api.CoreTaskGate
import persona.core.contracts.api.CoreTaskPatch
import persona.core.contracts.api.CoreTaskQuery
import persona.core.contracts.api.CoreTaskRetry
import persona.core.contracts.api.CoreTaskTimeline
import persona.core.contracts.api.CoreTaskValidators
import persona.core.contracts.api.CoreTaskWrite
import persona.core.contracts.api.CoreTaskWritten
import persona.core.contracts.api.CoreTasksApi
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TaskAddress
import persona.core.contracts.api.TaskRevision
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.CoreTaskPrerequisite
import persona.core.contracts.generated.CoreTaskWait
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskList
import persona.core.contracts.generated.TaskListCounts
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TaskPageCursor
import persona.core.contracts.generated.TaskSummary
import persona.core.contracts.generated.TaskTitle
import persona.core.contracts.generated.TaskWaitKind
import persona.core.contracts.generated.TodoBlockerID
import persona.core.contracts.generated.TodoID
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore
import persona.feature.agents.taskskernel.CoreTaskDetailScreen
import persona.feature.agents.taskskernel.CoreTasksController

/**
 * End-to-end Compose UI verification for #26774:
 * - List rows show "Blocked by <title>" (+N more) without exposing raw todo_ IDs.
 * - Detail shows clickable "Blocked by" & "Blocks" title links (including cross-request `after` and deleted targets).
 * - Direct `after` prerequisite title-search picker (add, filter, cycle/self exclusion, error feedback, remove).
 * - Optional 360dp light/dark screenshot capture when `-Dpersona.shots=<dir>` is provided.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
class TodoDependenciesUiTest {
    @get:Rule
    val rule = createComposeRule()

    private val now = Instant.parse("2026-12-14T12:00:00Z")

    private class FakeTasksApi(
        initial: List<Todo>,
        /** When non-null, mimics server `checkPiecesNow` rejecting any `after` ID absent from the hub's book. */
        var knownBookIds: Set<String>? = null,
    ) : TasksApi {
        var rows: List<Todo> = initial
        var failAfterError: String? = null
        val afterWrites = mutableListOf<Pair<String, List<String>>>()

        override suspend fun todos(): List<Todo> = rows

        override suspend fun setTodoAfter(id: String, after: List<String>): Todo {
            afterWrites += id to after
            failAfterError?.let { error(it) }
            knownBookIds?.let { book ->
                after.firstOrNull { it !in book }?.let { unknown ->
                    error("after: no to-do \"$unknown\" (todo_list has their ids)")
                }
            }
            val current = rows.first { it.id == id }
            val updated = current.copy(
                after = after,
                prerequisiteBlockers = after,
                prerequisites = current.prerequisites?.filter { it.todoId.raw.trim() in after },
            )
            rows = rows.map { if (it.id == id) updated else it }
            return updated
        }

        override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList(), emptyMap())
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private class FakeConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override val lastHello = Hello(serverVersion = "1.0.0", protocol = 1)
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private fun sampleTodos(): List<Todo> = listOf(
        Todo(
            id = "todo_prereq_1",
            title = "Migrate auth schema",
            createdAt = "2026-12-14T08:00:00Z",
            updatedAt = "2026-12-14T08:00:00Z",
        ),
        Todo(
            id = "todo_prereq_2",
            title = "Verify staging webhook",
            createdAt = "2026-12-14T08:05:00Z",
            updatedAt = "2026-12-14T08:05:00Z",
        ),
        Todo(
            id = "todo_prereq_3",
            title = "Audit billing export",
            createdAt = "2026-12-14T08:10:00Z",
            updatedAt = "2026-12-14T08:10:00Z",
        ),
        Todo(
            id = "todo_target",
            title = "Publish Android beta",
            notes = "Release once prerequisites finish.",
            after = listOf("todo_prereq_1", "todo_deleted_404"),
            createdAt = "2026-12-14T09:00:00Z",
            updatedAt = "2026-12-14T09:00:00Z",
        ),
        Todo(
            id = "todo_multi_blocked",
            title = "Send customer changelog",
            after = listOf("todo_prereq_1", "todo_prereq_2", "todo_prereq_3"),
            createdAt = "2026-12-14T09:10:00Z",
            updatedAt = "2026-12-14T09:10:00Z",
        ),
        Todo(
            id = "todo_dependent",
            title = "Update store listing",
            after = listOf("todo_target"),
            createdAt = "2026-12-14T10:00:00Z",
            updatedAt = "2026-12-14T10:00:00Z",
        ),
    )

    @Test
    fun todosListShowsBlockedByTitlesAndCountWithoutRawIds() {
        val todos = sampleTodos()
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                TodosScreen(
                    todos = todos,
                    sessions = emptyList(),
                    tasks = null,
                    onBack = {},
                    onOpenTodo = {},
                    now = now,
                )
            }
        }
        rule.waitForIdle()

        rule.onNodeWithText("Blocked by Migrate auth schema (+1 more)", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Blocked by Migrate auth schema (+2 more)", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Blocked by Publish Android beta", useUnmergedTree = true).assertExists()
        rule.onAllNodesWithText("todo_prereq_1", substring = true, useUnmergedTree = true).assertCountEquals(0)
        rule.onAllNodesWithText("todo_deleted_404", substring = true, useUnmergedTree = true).assertCountEquals(0)
    }

    @Test
    fun todoDetailShowsBlockedByAndBlocksLinksAndSupportsAddAndRemoveAfter() {
        val initial = sampleTodos()
        val api = FakeTasksApi(initial, knownBookIds = initial.map { it.id }.toSet())
        val store = TasksStore(api, FakeConnection(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()
        val opened = mutableListOf<String>()

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                val todos by store.todos.collectAsState()
                TodoDetailScreen(
                    todoId = "todo_target",
                    todos = todos,
                    machines = emptyList(),
                    sessions = emptyList(),
                    tasks = store,
                    onBack = {},
                    onOpenSession = {},
                    onHandOff = {},
                    onOpenTodo = { opened += it },
                    now = now,
                )
            }
        }
        rule.waitForIdle()

        // Blocked by section shows title link + deleted fallback, never raw IDs.
        val list = rule.onNode(hasScrollToNodeAction())
        list.performScrollToNode(hasTestTag("todo-detail-blocked-by-todo_deleted_404"))
        rule.onNodeWithTag("todo-detail-blocked-by-todo_prereq_1").assertIsDisplayed()
        rule.onNodeWithTag("todo-detail-blocked-by-todo_deleted_404").assertIsDisplayed()
        rule.onNodeWithText("Deleted task").assertIsDisplayed()
        rule.onAllNodesWithText("todo_prereq_1", substring = true).assertCountEquals(0)
        rule.onAllNodesWithText("todo_deleted_404", substring = true).assertCountEquals(0)

        // Tap prerequisite title to navigate.
        rule.onNodeWithTag("todo-detail-blocked-by-todo_prereq_1").performClick()
        assertEquals(listOf("todo_prereq_1"), opened)

        // Blocks section shows open dependent by title and navigates on tap.
        list.performScrollToNode(hasTestTag("todo-detail-blocks-todo_dependent"))
        rule.onNodeWithTag("todo-detail-blocks-todo_dependent").assertIsDisplayed()
        rule.onNodeWithTag("todo-detail-blocks-todo_dependent").performClick()
        assertEquals(listOf("todo_prereq_1", "todo_dependent"), opened)

        // Open Add blocker picker, verify cycle dependent & self are excluded, search by title, and add.
        list.performScrollToNode(hasTestTag("todo-detail-add-blocker"))
        rule.onNodeWithTag("todo-detail-add-blocker").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-add-after-candidate-todo_target").assertDoesNotExist()
        rule.onNodeWithTag("todo-add-after-candidate-todo_prereq_1").assertDoesNotExist()
        rule.onNodeWithTag("todo-add-after-candidate-todo_dependent").assertDoesNotExist()
        rule.onNodeWithTag("todo-add-after-candidate-todo_prereq_2").assertIsDisplayed()

        // Filter by title and trigger an API error first to confirm error feedback stays visible.
        api.failAfterError = "Dependency rejected by hub"
        rule.onNode(hasSetTextAction()).performTextInput("staging")
        rule.waitForIdle()
        rule.onNodeWithTag("todo-add-after-candidate-todo_prereq_2").assertIsDisplayed()
        rule.onNodeWithTag("todo-add-after-candidate-todo_prereq_3").assertDoesNotExist()
        rule.onNodeWithTag("todo-add-after-candidate-todo_prereq_2").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-add-after-error").assertIsDisplayed()
        rule.onNodeWithText("Dependency rejected by hub").assertIsDisplayed()

        // Succeed on retry: deleted prerequisite is pruned before PATCH so the hub accepts the write.
        api.failAfterError = null
        rule.onNodeWithTag("todo-add-after-candidate-todo_prereq_2").performClick()
        rule.waitForIdle()
        assertEquals(
            "todo_target" to listOf("todo_prereq_1", "todo_prereq_2"),
            api.afterWrites.last(),
        )
        list.performScrollToNode(hasTestTag("todo-detail-blocked-by-todo_prereq_2"))
        rule.onNodeWithTag("todo-detail-blocked-by-todo_prereq_2").assertIsDisplayed()
        rule.onNodeWithTag("todo-detail-blocked-by-todo_deleted_404").assertDoesNotExist()

        // Remove the newly added prerequisite via its remove button.
        rule.onNodeWithTag("todo-detail-blocked-by-remove-todo_prereq_2").performClick()
        rule.waitForIdle()
        assertEquals(
            "todo_target" to listOf("todo_prereq_1"),
            api.afterWrites.last(),
        )
        rule.onNodeWithTag("todo-detail-blocked-by-todo_prereq_2").assertDoesNotExist()
    }

    @Test
    fun nextTodoAfterIdsPrunesDeletedAndPreservesClosedOutsideWindowOnAdd() {
        val valid = Todo(id = "todo_valid", title = "Valid loaded task")
        val target = Todo(
            id = "todo_target",
            title = "Ship build",
            after = listOf(
                " todo_valid ",
                "todo_deleted_missing",
                "todo_deleted_blank_title",
                "todo_closed_off_window",
                "todo_valid",
                "todo_target",
                "   ",
            ),
            prerequisites = listOf(
                TaskPrerequisite(todoId = TodoID("todo_deleted_blank_title"), title = "   ", done = false),
                TaskPrerequisite(todoId = TodoID("todo_closed_off_window"), title = "Old closed audit", done = true),
            ),
        )
        val todosById = listOf(valid, target).associateBy { it.id }

        val updated = nextTodoAfterIds(
            todo = target,
            todosById = todosById,
            addId = " todo_new ",
        )

        assertEquals(
            listOf("todo_valid", "todo_closed_off_window", "todo_new"),
            updated,
        )
    }

    @Test
    fun nextTodoAfterIdsPrunesDeletedAndPreservesClosedOutsideWindowOnRemove() {
        val valid = Todo(id = "todo_valid", title = "Valid loaded task")
        val target = Todo(
            id = "todo_target",
            title = "Ship build",
            after = listOf(
                "todo_deleted_a",
                "todo_valid",
                "todo_closed_off_window",
                "todo_deleted_b",
                "todo_closed_off_window",
            ),
            prerequisites = listOf(
                TaskPrerequisite(todoId = TodoID("todo_closed_off_window"), title = "Old closed audit", done = true),
            ),
        )
        val todosById = listOf(valid, target).associateBy { it.id }

        assertEquals(
            listOf("todo_closed_off_window"),
            nextTodoAfterIds(todo = target, todosById = todosById, removeId = "todo_valid"),
        )
        assertEquals(
            listOf("todo_valid", "todo_closed_off_window"),
            nextTodoAfterIds(todo = target, todosById = todosById, removeId = "todo_deleted_a"),
        )
        assertEquals(
            listOf("todo_valid"),
            nextTodoAfterIds(todo = target, todosById = todosById, removeId = "todo_closed_off_window"),
        )
    }

    @Test
    fun todoDetailPrunesDeletedAfterIdsAndPreservesOffWindowClosedOnAddAndRemove() {
        val loaded = listOf(
            Todo(id = "todo_open_1", title = "Migrate auth schema"),
            Todo(id = "todo_open_2", title = "Verify staging webhook"),
            Todo(
                id = "todo_target",
                title = "Publish Android beta",
                after = listOf("todo_open_1", "todo_deleted_a", "todo_deleted_b", "todo_closed_old"),
                prerequisites = listOf(
                    TaskPrerequisite(todoId = TodoID("todo_open_1"), title = "Migrate auth schema", done = false),
                    TaskPrerequisite(todoId = TodoID("todo_closed_old"), title = "Closed outside window", done = true),
                ),
            ),
        )
        // Hub knows all loaded rows PLUS the closed prerequisite outside the list's closed_limit window,
        // but does NOT know todo_deleted_a / todo_deleted_b (strict checkPiecesNow rejection if resent).
        val api = FakeTasksApi(
            initial = loaded,
            knownBookIds = setOf("todo_open_1", "todo_open_2", "todo_target", "todo_closed_old"),
        )
        val store = TasksStore(api, FakeConnection(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()
        val errors = mutableListOf<String>()

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                val todos by store.todos.collectAsState()
                TodoDetailScreen(
                    todoId = "todo_target",
                    todos = todos,
                    machines = emptyList(),
                    sessions = emptyList(),
                    tasks = store,
                    onBack = {},
                    onOpenSession = {},
                    onHandOff = {},
                    onOpenTodo = {},
                    onError = { errors += it },
                    now = now,
                )
            }
        }
        rule.waitForIdle()

        val list = rule.onNode(hasScrollToNodeAction())
        // 1) Remove path: removing todo_open_1 must prune both deleted IDs and preserve todo_closed_old.
        list.performScrollToNode(hasTestTag("todo-detail-blocked-by-remove-todo_open_1"))
        rule.onNodeWithTag("todo-detail-blocked-by-remove-todo_open_1").performClick()
        rule.waitForIdle()
        assertEquals(emptyList<String>(), errors)
        assertEquals(
            "todo_target" to listOf("todo_closed_old"),
            api.afterWrites.last(),
        )

        // Re-inject a stale deleted ID alongside todo_closed_old to verify the add path independently.
        api.rows = api.rows.map { row ->
            if (row.id == "todo_target") {
                row.copy(after = listOf("todo_deleted_c", "todo_closed_old", "todo_closed_old"))
            } else {
                row
            }
        }
        store.reloadTodos()
        rule.waitForIdle()

        // 2) Add path: adding todo_open_2 must prune todo_deleted_c, deduplicate, and preserve todo_closed_old.
        list.performScrollToNode(hasTestTag("todo-detail-add-blocker"))
        rule.onNodeWithTag("todo-detail-add-blocker").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-add-after-candidate-todo_open_2").performClick()
        rule.waitForIdle()
        assertEquals(emptyList<String>(), errors)
        assertEquals(
            "todo_target" to listOf("todo_closed_old", "todo_open_2"),
            api.afterWrites.last(),
        )
    }

    @Test
    fun todoDetailAllowsAddingAfterFromOverflowMenuWhenNoBlockersExist() {
        val standalone = listOf(
            Todo(id = "todo_1", title = "Draft launch tweet"),
            Todo(id = "todo_2", title = "Finalize demo video"),
        )
        val api = FakeTasksApi(standalone)
        val store = TasksStore(api, FakeConnection(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                val todos by store.todos.collectAsState()
                TodoDetailScreen(
                    todoId = "todo_1",
                    todos = todos,
                    machines = emptyList(),
                    sessions = emptyList(),
                    tasks = store,
                    onBack = {},
                    onOpenSession = {},
                    onHandOff = {},
                    onOpenTodo = {},
                    now = now,
                )
            }
        }
        rule.waitForIdle()

        rule.onNodeWithTag("todo-detail-blocked-by-header").assertDoesNotExist()
        rule.onNodeWithContentDescription("More").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Add blocker").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-add-after-candidate-todo_2").performClick()
        rule.waitForIdle()

        assertEquals(listOf("todo_1" to listOf("todo_2")), api.afterWrites)
        rule.onNodeWithTag("todo-detail-blocked-by-header").assertExists()
        assertTrue(store.todos.value.first { it.id == "todo_1" }.after == listOf("todo_2"))
    }

    private enum class ShotKind { TodosList, TodoDetail, TodoAddAfter, CoreDetail }

    @Test
    fun capture360dpLightAndDarkShotsWhenRequested() {
        val dirPath = (System.getProperty("persona.shots") ?: System.getenv("PERSONA_26774_SHOTS"))
            ?.takeIf(String::isNotBlank) ?: return
        val dir = File(dirPath).also { it.mkdirs() }
        val todos = sampleTodos()
        val api = FakeTasksApi(todos)
        val store = TasksStore(api, FakeConnection(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()

        val managerId = TaskManagerID("assistant")
        val coreDetail = CoreTaskDetail(
            task = CoreTaskDetailRow(
                summary = TaskSummary(
                    id = TaskID("task-1"),
                    manager = managerId,
                    title = TaskTitle("Publish Android beta"),
                    phase = CoreTaskPhase.Waiting,
                    updatedAt = "2026-12-14T11:30:00Z",
                    wait = CoreTaskWait(
                        kind = TaskWaitKind.Dependency,
                        blockedBy = listOf(
                            CoreTaskPrerequisite(id = TaskID("task-p1"), title = "Migrate auth schema"),
                            CoreTaskPrerequisite(id = TaskID("task-p2"), title = "Verify staging webhook"),
                        ),
                    ),
                ),
                content = CoreTaskContent(
                    notes = "Coordinate with backend rollout before promoting to beta.",
                    createdAt = "2026-12-14T08:00:00Z",
                    quiet = false,
                ),
            ),
            criteria = emptyList(),
            rounds = emptyList(),
            decisions = emptyList(),
            gates = listOf(
                CoreTaskGate(
                    id = TodoBlockerID("g-task"),
                    kind = CoreTaskGate.Kind.TaskDone,
                    target = "task-p1",
                    targetTitle = "Migrate auth schema",
                    targetStatus = CoreTaskGate.TargetStatus.Open,
                    state = CoreTaskGate.State.Active,
                ),
                CoreTaskGate(
                    id = TodoBlockerID("g-pr"),
                    kind = CoreTaskGate.Kind.PullRequestMerged,
                    target = "https://github.com/nwverse/persona/pull/26774",
                    state = CoreTaskGate.State.Active,
                ),
                CoreTaskGate(
                    id = TodoBlockerID("g-manual"),
                    kind = CoreTaskGate.Kind.Manual,
                    target = "QA sign-off from release owner",
                    state = CoreTaskGate.State.Active,
                ),
            ),
            blocks = listOf(
                CoreTaskPrerequisite(id = TaskID("task-dep"), title = "Update store listing"),
            ),
        )
        val written = CoreTaskWrite(
            CoreTaskWritten(
                id = TaskID("task-1"),
                manager = managerId,
                title = TaskTitle("Publish Android beta"),
                notes = coreDetail.task.content.notes,
                createdAt = coreDetail.task.content.createdAt,
                updatedAt = "2026-12-14T11:30:00Z",
                quiet = false,
            ),
        )
        val coreApi = object : CoreTasksApi {
            override suspend fun list(
                manager: TaskManagerID,
                query: CoreTaskQuery,
                cursor: TaskPageCursor?,
                ifNoneMatch: String?,
            ) = ConditionalTaskRead.Updated(
                TaskList(emptyList(), TaskListCounts(0, 0, 0)),
                CoreTaskValidators(null, TaskRevision("r1")),
            )
            override suspend fun revision(manager: TaskManagerID, ifNoneMatch: TaskRevision?) =
                ConditionalTaskRead.Updated(TaskRevision("r1"), CoreTaskValidators(null, TaskRevision("r1")))
            override suspend fun detail(address: TaskAddress) = coreDetail
            override suspend fun timeline(address: TaskAddress) = CoreTaskTimeline(address.id, address.manager, emptyList())
            override suspend fun image(address: TaskAddress, imageId: String) = ByteArray(0)
            override suspend fun create(manager: TaskManagerID, input: CoreTaskCreate, operationId: String) = written
            override suspend fun patch(address: TaskAddress, input: CoreTaskPatch) = written
            override suspend fun delete(address: TaskAddress) = Unit
            override suspend fun setSeen(address: TaskAddress, seen: Boolean) = written
            override suspend fun setQuiet(address: TaskAddress, quiet: Boolean) = written
            override suspend fun doneCheck(address: TaskAddress, apply: Boolean) =
                CoreTaskDoneCheck(CoreTaskDoneCheck.Verdict.Waiting, "Waiting on blockers", false, "", 0)
            override suspend fun retry(address: TaskAddress, input: CoreTaskRetry) = Todo("task-1", "Publish Android beta")
            override suspend fun accept(address: TaskAddress, input: CoreTaskAccept) = CoreTaskAcceptance(ok = true)
            override suspend fun blockers(address: TaskAddress) = coreDetail.gates
            override suspend fun addBlocker(address: TaskAddress, blocker: CoreTaskBlocker) = coreDetail.gates.first()
            override suspend fun satisfyBlocker(address: TaskAddress, blockerId: TodoBlockerID) = Unit
            override suspend fun removeBlocker(address: TaskAddress, blockerId: TodoBlockerID) = Unit
        }
        val controller = CoreTasksController(managerId, coreApi, canWrite = true)

        var currentScene by mutableStateOf(ShotKind.TodosList to false)

        rule.setContent {
            val (kind, dark) = currentScene
            key(kind, dark) {
                PersonaTheme(style = AppStyle.Glass, darkTheme = dark, reduceMotion = true) {
                    when (kind) {
                        ShotKind.TodosList -> TodosScreen(
                            todos = todos,
                            sessions = emptyList(),
                            tasks = null,
                            onBack = {},
                            onOpenTodo = {},
                            now = now,
                        )
                        ShotKind.TodoDetail, ShotKind.TodoAddAfter -> TodoDetailScreen(
                            todoId = "todo_target",
                            todos = todos,
                            machines = emptyList(),
                            sessions = emptyList(),
                            tasks = store,
                            onBack = {},
                            onOpenSession = {},
                            onHandOff = {},
                            onOpenTodo = {},
                            now = now,
                        )
                        ShotKind.CoreDetail -> CoreTaskDetailScreen(
                            address = TaskAddress(managerId, TaskID("task-1")),
                            controller = controller,
                            canWrite = true,
                            onBack = {},
                            onOpenTask = {},
                            onOpenSession = {},
                            modifier = Modifier.fillMaxSize(),
                        )
                    }
                }
            }
        }

        fun save(name: String) {
            val bitmap = rule.onRoot().captureToImage().asAndroidBitmap()
            File(dir, "$name.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }

        for (dark in listOf(false, true)) {
            val suffix = if (dark) "dark" else "light"

            rule.runOnIdle { currentScene = ShotKind.TodosList to dark }
            rule.waitForIdle()
            save("todos_list_blocked_by_$suffix")

            rule.runOnIdle { currentScene = ShotKind.TodoDetail to dark }
            rule.waitForIdle()
            rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("todo-detail-blocks-todo_dependent"))
            rule.waitForIdle()
            save("todo_detail_dependencies_$suffix")

            rule.runOnIdle { currentScene = ShotKind.TodoAddAfter to dark }
            rule.waitForIdle()
            rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("todo-detail-add-blocker"))
            rule.onNodeWithTag("todo-detail-add-blocker").performClick()
            rule.waitForIdle()
            save("todo_add_after_picker_$suffix")

            rule.runOnIdle { currentScene = ShotKind.CoreDetail to dark }
            rule.waitForIdle()
            rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("core-detail-blocks-row-task-dep"))
            rule.waitForIdle()
            save("core_tasks_detail_blockers_$suffix")
        }
    }
}
