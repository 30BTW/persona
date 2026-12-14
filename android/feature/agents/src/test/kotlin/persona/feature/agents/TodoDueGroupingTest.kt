package persona.feature.agents

import android.content.Context
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isPopup
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.LifecycleRegistry
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Instant
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Direction
import persona.core.contracts.DirectionTask
import persona.core.contracts.DirectionTree
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoDelivery
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoListSnapshot
import persona.core.contracts.generated.TodoBoardDue
import persona.core.contracts.generated.TodoBoardDueGroup
import persona.core.contracts.generated.TodoBoardDueKey
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.generated.TodoID
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.TodoListGrouping

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h2200dp-xhdpi")
class TodoDueGroupingTest {
    @get:Rule val rule = createComposeRule()

    private val now = Instant.parse("2026-12-14T14:00:00Z")

    private fun view(
        section: TodoListSection,
        phase: TodoPhase = TodoPhase.Todo,
        reason: TodoReason = TodoReason.Rest,
        rank: Int = 0,
    ) = TodoSummary(phase = phase, section = section, reason = reason, rank = rank)

    private val sampleTodos = listOf(
        Todo(
            id = "t_needs",
            title = "Approve launch checklist",
            dueAt = "2026-12-14T18:00:00Z",
            view = view(TodoListSection.NeedsYou, TodoPhase.NeedsYou, TodoReason.OwnerDecides, rank = 0),
        ),
        Todo(
            id = "t_over_b",
            title = "Send invoice follow-up",
            dueDate = "2026-12-12",
            view = view(TodoListSection.Todo, rank = 1),
        ),
        Todo(
            id = "t_over_a",
            title = "Renew SSL certificate",
            dueDate = "2026-12-10",
            view = view(TodoListSection.Working, TodoPhase.Working, TodoReason.AgentRunning, rank = 2),
        ),
        Todo(
            id = "t_today_a",
            title = "Prepare weekly notes",
            dueDate = "2026-12-14",
            view = view(TodoListSection.Todo, rank = 3),
        ),
        Todo(
            id = "t_later_a",
            title = "Plan Q1 roadmap",
            dueDate = "2026-12-20",
            view = view(TodoListSection.Todo, rank = 4),
        ),
        Todo(
            id = "t_someday",
            title = "Explore new font pairing",
            view = view(TodoListSection.Someday, TodoPhase.Someday, TodoReason.Deferred, rank = 5),
        ),
        Todo(
            id = "t_done",
            title = "Ship dark mode polish",
            doneAt = "2026-12-13T10:00:00Z",
            doneBy = "user",
            view = view(TodoListSection.Done, TodoPhase.Done, TodoReason.Completed, rank = 6),
        ),
    )

    private val sampleBoard = TodoBoardProjection(
        due = TodoBoardDue(
            groups = listOf(
                TodoBoardDueGroup(
                    key = TodoBoardDueKey.Overdue,
                    totalCount = 2,
                    visibleCount = 2,
                    todoIds = listOf(TodoID("t_over_b"), TodoID("t_over_a")),
                ),
                TodoBoardDueGroup(
                    key = TodoBoardDueKey.DueToday,
                    totalCount = 2,
                    visibleCount = 2,
                    todoIds = listOf(TodoID("t_today_a"), TodoID("t_needs")),
                ),
                TodoBoardDueGroup(
                    key = TodoBoardDueKey.Later,
                    totalCount = 1,
                    visibleCount = 1,
                    todoIds = listOf(TodoID("t_later_a")),
                ),
                TodoBoardDueGroup(
                    key = TodoBoardDueKey.Unknown("next_quarter"),
                    totalCount = 1,
                    visibleCount = 1,
                    todoIds = listOf(TodoID("t_someday")),
                ),
            ),
            nextBoundary = "2026-12-15T00:00:00+08:00",
            zone = "Asia/Shanghai",
        ),
    )

    private fun has(text: String): Boolean =
        rule.onAllNodesWithText(text, substring = true, useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty()

    private fun topOfTag(tag: String): Float =
        rule.onNodeWithTag(tag, useUnmergedTree = true).fetchSemanticsNode().boundsInRoot.top

    @Test
    fun olderHubWithoutDueHidesChoiceFallsBackToStatusAndPreservesSavedPreference() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        val prefs = TodoListPrefs(context)
        prefs.grouping = TodoListGrouping.DueDate

        var boardState by mutableStateOf<TodoBoardProjection?>(null)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Box(Modifier.width(400.dp).height(2200.dp)) {
                    TodosScreen(
                        todos = sampleTodos,
                        sessions = emptyList(),
                        tasks = null,
                        onBack = {},
                        onOpenTodo = {},
                        now = now,
                        directions = null,
                        board = boardState,
                    )
                }
            }
        }
        rule.waitForIdle()

        // Without board.due, falls back to Status sections and does not show due sections.
        rule.onNodeWithTag("todos-section-needs-you").assertExists()
        assertFalse(has("Overdue"))
        // Persisted preference must NOT be overwritten.
        assertEquals(TodoListGrouping.DueDate, prefs.grouping)

        // Menu must hide Group by when both directions and board.due are null.
        rule.onNodeWithTag("todos-filter").performClick()
        rule.waitForIdle()
        assertFalse(has("Group by"))
        rule.onNode(hasText("All") and hasAnyAncestor(isPopup())).performClick()
        rule.waitForIdle()

        // Once a hub supplies board.due, the preserved DueDate preference automatically activates!
        boardState = sampleBoard
        rule.waitForIdle()
        rule.onNodeWithTag("todos-due-overdue").assertExists()
        rule.onNodeWithTag("todos-due-due_today").assertExists()
        rule.onNodeWithTag("todos-due-later").assertExists()
    }

    @Test
    fun menuShowsDueDateWhenDirectionsAreAbsentAndShowsPinnedWhenDirectionsExist() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        TodoListPrefs(context).grouping = TodoListGrouping.Status

        var directionsState by mutableStateOf<DirectionTree?>(null)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Box(Modifier.width(400.dp).height(2200.dp)) {
                    TodosScreen(
                        todos = sampleTodos,
                        sessions = emptyList(),
                        tasks = null,
                        onBack = {},
                        onOpenTodo = {},
                        now = now,
                        directions = directionsState,
                        board = sampleBoard,
                    )
                }
            }
        }
        rule.waitForIdle()

        // directions == null && board.due != null -> Group by shows Status and Due date, NOT Pinned.
        rule.onNodeWithTag("todos-filter").performClick()
        rule.waitForIdle()
        rule.onNode(hasText("Group by") and hasAnyAncestor(isPopup())).assertIsDisplayed()
        rule.onNode(hasText("Status") and hasAnyAncestor(isPopup())).assertIsDisplayed()
        assertFalse(has("Pinned"))
        // Tap "Due date" under Group by (first match in the popup; Sort by also has "Due date").
        val dueDateItems = rule.onAllNodesWithText("Due date")
        dueDateItems[0].performClick()
        rule.waitForIdle()

        assertEquals(TodoListGrouping.DueDate, TodoListPrefs(context).grouping)
        rule.onNodeWithTag("todos-due-overdue").assertExists()

        // With directions present too, Pinned is also offered alongside Status and Due date.
        directionsState = DirectionTree(
            directions = listOf(Direction(id = "d1", name = "Release", tasks = listOf(DirectionTask("t_over_b")))),
        )
        rule.waitForIdle()
        rule.onNodeWithTag("todos-filter").performClick()
        rule.waitForIdle()
        rule.onNode(hasText("Pinned") and hasAnyAncestor(isPopup())).assertIsDisplayed()
    }

    @Test
    fun drawsNeedsYouTopThenHubDueBucketsThenFoldedSomedayAndDoneAndFiltersCounts() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        TodoListPrefs(context).grouping = TodoListGrouping.DueDate

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Box(Modifier.width(400.dp).height(2200.dp)) {
                    TodosScreen(
                        todos = sampleTodos,
                        sessions = emptyList(),
                        tasks = null,
                        onBack = {},
                        onOpenTodo = {},
                        now = now,
                        board = sampleBoard,
                    )
                }
            }
        }
        rule.waitForIdle()

        // Order: Needs you at top -> Overdue -> Today -> Later -> Someday (folded) -> Done (folded).
        val needsYouTop = topOfTag("todos-due-needs-you")
        val overdueTop = topOfTag("todos-due-overdue")
        val todayTop = topOfTag("todos-due-due_today")
        val laterTop = topOfTag("todos-due-later")
        val somedayTop = topOfTag("todos-section-someday")
        val doneTop = topOfTag("todos-section-done")
        assertTrue("Needs you must sit above Overdue", needsYouTop < overdueTop)
        assertTrue("Overdue must sit above Today", overdueTop < todayTop)
        assertTrue("Today must sit above Later", todayTop < laterTop)
        assertTrue("Later must sit above Someday", laterTop < somedayTop)
        assertTrue("Someday must sit above Done", somedayTop < doneTop)

        // Hub row order inside Overdue: t_over_b before t_over_a.
        assertTrue(topOfTag("todo-view-row-t_over_b") < topOfTag("todo-view-row-t_over_a"))
        // Hub row order inside Today: t_today_a before t_needs.
        assertTrue(topOfTag("todo-view-row-t_today_a") < topOfTag("todo-view-row-t_needs"))

        // Someday and Done start folded below the buckets.
        assertFalse(has("Explore new font pairing"))
        assertFalse(has("Ship dark mode polish"))

        // Searching narrows rows, omits emptied buckets, and shows matching rows.
        rule.onNodeWithText("Search to-dos").performTextInput("invoice")
        rule.waitForIdle()
        rule.onNodeWithTag("todos-due-overdue").assertExists()
        assertFalse(has("Renew SSL certificate"))
        assertTrue(has("Send invoice follow-up"))
        assertEquals(0, rule.onAllNodesWithText("Today").fetchSemanticsNodes().size)
        assertEquals(0, rule.onAllNodesWithText("Later").fetchSemanticsNodes().size)
    }

    @Test
    fun resumesDueGroupingTriggersHubRefreshAfterPause() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        TodoListPrefs(context).grouping = TodoListGrouping.DueDate

        var reads = 0
        val api = object : TasksApi {
            override suspend fun todos(): List<Todo> = sampleTodos
            override suspend fun todoList(): TodoListSnapshot {
                reads += 1
                return TodoListSnapshot(todos = sampleTodos, board = sampleBoard)
            }
            override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String? = null
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        }
        val hub = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val store = TasksStore(api, hub, scope)
        val lifecycleOwner = object : LifecycleOwner {
            val registry = LifecycleRegistry(this).apply { currentState = Lifecycle.State.RESUMED }
            override val lifecycle: Lifecycle get() = registry
        }

        try {
            rule.setContent {
                CompositionLocalProvider(LocalLifecycleOwner provides lifecycleOwner) {
                    PersonaTheme(darkTheme = false, reduceMotion = true) {
                        Box(Modifier.width(400.dp).height(800.dp)) {
                            TodosScreen(
                                todos = sampleTodos,
                                sessions = emptyList(),
                                tasks = store,
                                onBack = {},
                                onOpenTodo = {},
                                now = now,
                                board = sampleBoard,
                            )
                        }
                    }
                }
            }
            rule.waitForIdle()
            val beforePause = reads

            rule.runOnUiThread {
                lifecycleOwner.registry.handleLifecycleEvent(Lifecycle.Event.ON_PAUSE)
                lifecycleOwner.registry.handleLifecycleEvent(Lifecycle.Event.ON_RESUME)
            }
            rule.waitForIdle()

            assertTrue("ON_RESUME after ON_PAUSE must trigger reloadTodos", reads > beforePause)
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun todoViewDueGroupingKeepsClosedUnseenJustFinishedWithoutDuplicatingOpenRows() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        TodoListPrefs(context).grouping = TodoListGrouping.DueDate

        val closedUnseen = Todo(
            id = "t_just_closed",
            title = "Auto-closed delivery awaiting glance",
            doneAt = now.minusSeconds(1800).toString(),
            doneBy = "auto",
            view = view(TodoListSection.JustFinished, TodoPhase.Done, TodoReason.ClosedUnseen, rank = 0),
        )
        val openDelivered = Todo(
            id = "t_just_open",
            title = "Open delivery due today",
            dueDate = "2026-12-14",
            view = view(TodoListSection.JustFinished, TodoPhase.Todo, TodoReason.FinishedUnseen, rank = 1),
        )
        val todos = listOf(closedUnseen, openDelivered) + sampleTodos.filter { it.id in setOf("t_over_b", "t_someday", "t_done") }
        // Hub places open rows (including open JustFinished) in board.due, and omits closed_unseen rows.
        val board = TodoBoardProjection(
            due = TodoBoardDue(
                groups = listOf(
                    TodoBoardDueGroup(
                        key = TodoBoardDueKey.Overdue,
                        totalCount = 1,
                        visibleCount = 1,
                        todoIds = listOf(TodoID("t_over_b")),
                    ),
                    TodoBoardDueGroup(
                        key = TodoBoardDueKey.DueToday,
                        totalCount = 1,
                        visibleCount = 1,
                        todoIds = listOf(TodoID("t_just_open")),
                    ),
                ),
            ),
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Box(Modifier.width(400.dp).height(2200.dp)) {
                    TodosScreen(
                        todos = todos,
                        sessions = emptyList(),
                        tasks = null,
                        onBack = {},
                        onOpenTodo = {},
                        now = now,
                        board = board,
                    )
                }
            }
        }
        rule.waitForIdle()

        // Closed-unseen Just finished row stays visible below due buckets and above Someday/Done.
        val todayTop = topOfTag("todos-due-due_today")
        val justFinishedTop = topOfTag("todos-section-just-finished")
        val somedayTop = topOfTag("todos-section-someday")
        val doneTop = topOfTag("todos-section-done")
        assertTrue("Just finished must sit below Today", todayTop < justFinishedTop)
        assertTrue("Just finished must sit above Someday", justFinishedTop < somedayTop)
        assertTrue("Someday must sit above Done", somedayTop < doneTop)

        assertEquals(1, rule.onAllNodesWithTag("todo-view-row-t_just_closed", useUnmergedTree = true).fetchSemanticsNodes().size)
        // Open JustFinished row already drawn in Today must NOT be duplicated in Just finished.
        assertEquals(1, rule.onAllNodesWithTag("todo-view-row-t_just_open", useUnmergedTree = true).fetchSemanticsNodes().size)
        assertEquals(1, rule.onAllNodesWithTag("todo-view-row-t_over_b", useUnmergedTree = true).fetchSemanticsNodes().size)
    }

    @Test
    fun legacyDueGroupingKeepsClosedUnseenJustDoneWithoutDuplicatingOpenRows() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        TodoListPrefs(context).grouping = TodoListGrouping.DueDate

        // Legacy rows (view == null): a recently closed concern lands in TriageSection.JustDone while absent from board.due.
        val closedJustDone = Todo(
            id = "t_legacy_closed_just_done",
            title = "Resolved production alert",
            kind = "concern",
            doneAt = now.minusSeconds(1800).toString(),
            doneBy = "auto",
            updatedAt = now.minusSeconds(1800).toString(),
            createdAt = now.minusSeconds(7200).toString(),
        )
        // An open live delivery also triages to TriageSection.JustDone, but IS in board.due and must only draw once.
        val openLive = Todo(
            id = "t_legacy_open_live",
            title = "Live rollout awaiting review",
            dueDate = "2026-12-14",
            delivery = TodoDelivery(state = "live"),
            updatedAt = now.minusSeconds(600).toString(),
            createdAt = now.minusSeconds(3600).toString(),
        )
        val overdueOpen = Todo(
            id = "t_legacy_overdue",
            title = "Renew legacy token",
            dueDate = "2026-12-12",
            updatedAt = now.minusSeconds(900).toString(),
            createdAt = now.minusSeconds(3600).toString(),
        )
        val olderDone = Todo(
            id = "t_legacy_done",
            title = "Archive last sprint",
            doneAt = now.minusSeconds(86_400L * 3).toString(),
            doneBy = "user",
            updatedAt = now.minusSeconds(86_400L * 3).toString(),
            createdAt = now.minusSeconds(86_400L * 5).toString(),
        )
        val board = TodoBoardProjection(
            due = TodoBoardDue(
                groups = listOf(
                    TodoBoardDueGroup(
                        key = TodoBoardDueKey.Overdue,
                        totalCount = 1,
                        visibleCount = 1,
                        todoIds = listOf(TodoID("t_legacy_overdue")),
                    ),
                    TodoBoardDueGroup(
                        key = TodoBoardDueKey.DueToday,
                        totalCount = 1,
                        visibleCount = 1,
                        todoIds = listOf(TodoID("t_legacy_open_live")),
                    ),
                ),
            ),
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Box(Modifier.width(400.dp).height(2200.dp)) {
                    TodosScreen(
                        todos = listOf(closedJustDone, openLive, overdueOpen, olderDone),
                        sessions = emptyList(),
                        tasks = null,
                        onBack = {},
                        onOpenTodo = {},
                        now = now,
                        board = board,
                    )
                }
            }
        }
        rule.waitForIdle()

        val todayTop = topOfTag("todos-due-due_today")
        val justDoneTop = topOfTag("todos-legacy-section-JustDone")
        val doneTop = topOfTag("todos-legacy-section-Done")
        assertTrue("Legacy JustDone must sit below Today", todayTop < justDoneTop)
        assertTrue("Legacy JustDone must sit above Done", justDoneTop < doneTop)

        assertEquals(1, rule.onAllNodesWithTag("todo-triage-row-t_legacy_closed_just_done", useUnmergedTree = true).fetchSemanticsNodes().size)
        assertEquals(1, rule.onAllNodesWithTag("todo-triage-row-t_legacy_open_live", useUnmergedTree = true).fetchSemanticsNodes().size)
        assertEquals(1, rule.onAllNodesWithTag("todo-triage-row-t_legacy_overdue", useUnmergedTree = true).fetchSemanticsNodes().size)
    }
}
