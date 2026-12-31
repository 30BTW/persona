package persona.feature.chat

import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Interaction
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Supervision
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore
import java.time.Instant

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class OpenTaskRoutingTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    @After fun close() = scope.cancel()

    private val now = Instant.now().toString()

    private class FakeApi(private val list: List<Todo>) : TasksApi {
        override suspend fun todos(): List<Todo> = list
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse(emptyList())
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String = "main"
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private class FakeConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    private fun hostFor(
        todos: List<Todo>,
        sessions: List<Session> = emptyList(),
        pending: List<Interaction> = emptyList(),
        initialSheet: TaskSheet? = null,
    ): Pair<AssistantTaskHost, MutableList<SessionKey>> {
        val opened = mutableListOf<SessionKey>()
        val store = TasksStore(FakeApi(todos), FakeConnection(), scope).also {
            it.mainConversation.value = "main"
            it.reloadTodos()
        }
        val host = AssistantTaskHost(
            tasks = store,
            conversation = "main",
            sessions = sessions,
            machineName = { "Mac" },
            onOpen = { opened += it },
            onError = { throw it },
            say = {},
            sheet = mutableStateOf(initialSheet),
            pending = pending,
        )
        return host to opened
    }

    @Test fun activeTaskAndCompletedTaskWithActiveAgentOpenMostUrgentAgentDirectly() {
        val working = Session("mac", "worker-1", title = "Worker", state = "working", status = "working", updatedAt = now)
        val waiting = Session("mac", "worker-2", title = "Waiting worker", state = "needs_you", status = "blocked", updatedAt = now)
        val inProgress = Todo(
            id = "t-active",
            title = "Active subtask",
            origin = "main",
            agents = listOf(
                TodoAgent("mac", "worker-1", linkedAt = now),
                TodoAgent("mac", "worker-2", linkedAt = now),
            ),
        )
        val finished = Todo(
            id = "t-done",
            title = "Finished subtask",
            origin = "main",
            doneAt = now,
            agents = listOf(TodoAgent("mac", "worker-1", linkedAt = now)),
        )
        val (host, opened) = hostFor(
            todos = listOf(inProgress, finished),
            sessions = listOf(working, waiting),
            initialSheet = TaskSheet.Board,
        )

        openTask(host, inProgress)
        assertNull(host.sheet.value)
        assertEquals(listOf(waiting.key), opened)

        host.sheet.value = TaskSheet.Board
        openTask(host, finished.id)
        assertNull(host.sheet.value)
        assertEquals(listOf(waiting.key, working.key), opened)
    }

    @Test fun userCheckTaskFallsBackToTaskDetailSheetEvenWithActiveAgent() {
        val working = Session("mac", "worker-1", title = "Worker", state = "idle", status = "idle", updatedAt = now)
        val userCheck = Todo(
            id = "t-verify",
            title = "Verify rollout",
            origin = "main",
            supervision = Supervision(state = "user_check"),
            agents = listOf(TodoAgent("mac", "worker-1", linkedAt = now)),
        )
        val (host, opened) = hostFor(todos = listOf(userCheck), sessions = listOf(working))

        openTask(host, userCheck)
        assertEquals(TaskSheet.Task("t-verify"), host.sheet.value)
        assertEquals(emptyList<SessionKey>(), opened)
    }

    @Test fun startingFailedStartDismissedAndReleasedTasksFallBackToTaskDetailSheet() {
        val failedSession = Session("mac", "s-err", title = "Errored", state = "offline", status = "offline", startError = "boom")
        val starting = Todo(id = "t-starting", title = "Starting task", origin = "main")
        val failedAgentLink = Todo(
            id = "t-failed-link",
            title = "Failed binding",
            origin = "main",
            agents = listOf(TodoAgent("mac", "s-1", startError = "spawn failed")),
        )
        val failedSessionRow = Todo(
            id = "t-failed-session",
            title = "Failed session",
            origin = "main",
            agents = listOf(TodoAgent("mac", "s-err")),
        )
        val dismissed = Todo(
            id = "t-dismissed",
            title = "Dismissed binding",
            origin = "main",
            agents = listOf(TodoAgent("mac", "s-2", dismissedAt = now)),
        )
        val released = Todo(
            id = "t-released",
            title = "Released binding",
            origin = "main",
            agents = listOf(TodoAgent("mac", "s-3", releasedAt = now)),
        )
        val (host, opened) = hostFor(
            todos = listOf(starting, failedAgentLink, failedSessionRow, dismissed, released),
            sessions = listOf(failedSession),
        )

        for (todo in listOf(starting, failedAgentLink, failedSessionRow, dismissed, released)) {
            host.sheet.value = null
            openTask(host, todo)
            assertEquals("Expected task sheet fallback for ${todo.id}", TaskSheet.Task(todo.id), host.sheet.value)
        }
        assertEquals(emptyList<SessionKey>(), opened)
    }

    @Test fun taskBoardSheetOpensActiveTaskAndStandaloneAgentDirectly() {
        val worker = Session("mac", "worker-board", title = "Board worker", state = "working", status = "working", updatedAt = now)
        val standalone = Session("mac", "standalone-board", title = "Standalone agent", state = "working", status = "working", updatedAt = now)
        val activeTask = Todo(
            id = "t-board-active",
            title = "Board active task",
            origin = "main",
            agents = listOf(TodoAgent("mac", "worker-board", linkedAt = now)),
            createdAt = now,
            updatedAt = now,
        )
        val startingTask = Todo(
            id = "t-board-starting",
            title = "Board starting task",
            origin = "main",
            createdAt = now,
            updatedAt = now,
        )
        val (host, opened) = hostFor(
            todos = listOf(activeTask, startingTask),
            sessions = listOf(worker, standalone),
            initialSheet = TaskSheet.Board,
        )

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                AssistantTaskSheets(host)
            }
        }
        rule.waitForIdle()

        rule.onNodeWithText("Board active task").performClick()
        rule.waitForIdle()
        assertNull(host.sheet.value)
        assertEquals(listOf(worker.key), opened)

        rule.runOnIdle { host.sheet.value = TaskSheet.Board }
        rule.waitForIdle()
        rule.onNodeWithText("Standalone agent").performClick()
        rule.waitForIdle()
        assertNull(host.sheet.value)
        assertEquals(listOf(worker.key, standalone.key), opened)

        rule.runOnIdle { host.sheet.value = TaskSheet.Board }
        rule.waitForIdle()
        rule.onNodeWithText("Board starting task").performClick()
        rule.waitForIdle()
        assertEquals(TaskSheet.Task("t-board-starting"), host.sheet.value)
    }
}
