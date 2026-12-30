package persona.feature.chat

import persona.core.domain.tasks.TrayDraft
import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.*
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.*
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.designsystem.*
import persona.core.domain.tasks.TasksStore
import java.io.File

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1000dp-xhdpi")
class AssistantTrayNavigationTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    @After fun close() { scope.cancel() }

    private val agent = Session("computer", "agent", title = "Check the release", state = "needs_you", status = "blocked")
    private val permission = Interaction("permission", machineId = agent.machineId, sessionId = agent.sessionId,
        kind = "permission", toolName = "Bash", summary = "Run the release tests")
    private val draft = AssistantInboxDraft("draft", "Reply to the discussion", InboxSuggestion(version = 1, kind = "reply", text = "The tests passed."))
    private val plan = TaskPlan("plan", "main", listOf(PlanTask("Prepare the next release", prompt = "Check the release")), state = "open")

    private inner class Fixture(
        val todos: List<Todo> = emptyList(),
        val sessions: List<Session> = emptyList(),
        val requests: List<Interaction> = emptyList(),
        val drafts: List<AssistantInboxDraft> = emptyList(),
        val plans: List<TaskPlan> = emptyList(),
    ) {
        val reviews = mutableListOf<Interaction>()
        val approvals = mutableListOf<Pair<Interaction, Resolution>>()
        val sends = mutableListOf<TrayDraft>()
        val openedPlans = mutableListOf<TaskPlan>()
        val api = object : TasksApi {
            override suspend fun todos() = todos
            override suspend fun todoDecisions(todoId: String) = emptyList<TodoDecision>()
            override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList(), plans.associateBy { it.id })
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("Navigation must not start a plan")
            override suspend fun dismissPlan(id: String): TaskPlan = error("Navigation must not dismiss a plan")
            override suspend fun retryTask(todoId: String): Todo = error("Navigation must not retry a task")
            override suspend fun removeTask(todoId: String): Unit = error("Navigation must not remove a task")
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("Navigation must not send a message")
            override suspend fun today(conversation: String): FeedItem = error("Not requested")
            override suspend fun mainConversation() = "main"
            override suspend fun inboxReply(itemId: String, text: String, card: String?): Unit = error("Navigation must not send a draft")
        }
        val connection = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val tasks = TasksStore(api, connection, scope).also {
            it.reloadTodos()
            it.loadTodayIfMain("other")
            it.load("main")
        }
        val host = AssistantTaskHost(tasks, "main", sessions, { "Computer" }, {}, { throw it }, {})
        val tray = AssistantTrayState().apply { expanded = AssistantTray.NeedsYou }

        @Composable fun Content(enabled: Boolean = true) {
            Column(Modifier.fillMaxSize().background(PersonaTheme.palette.background).testTag("tray-navigation-shot")) {
                AssistantTrays(host, tray, requests, drafts, { 600.dp }, busy = false, enabled = enabled,
                    onApprove = { approvals += it }, onReview = { reviews += it }, onSend = { sends += it },
                    onPlan = { openedPlans += it })
                AssistantTaskSheets(host)
            }
        }
    }

    private fun show(fixture: Fixture, enabled: Boolean = true) {
        rule.mainClock.autoAdvance = false
        rule.setContent { PersonaTheme(reduceMotion = true) { fixture.Content(enabled) } }
        settle()
    }

    private fun settle() {
        Snapshot.sendApplyNotifications()
        repeat(5) { rule.mainClock.advanceTimeByFrame() }
        rule.mainClock.advanceTimeBy(300)
        rule.waitForIdle()
    }

    @Test fun pendingTaskTitleOpensItsRealDetailSheet() {
        val todo = Todo("task", "Review the release result", origin = "main", supervision = Supervision(state = "needs_user"))
        val fixture = Fixture(todos = listOf(todo))
        show(fixture)
        rule.onNodeWithText(todo.title).performClick()
        settle()
        rule.runOnIdle { assertEquals(TaskSheet.Task(todo.id), fixture.host.sheet.value) }
        rule.onAllNodesWithText(todo.title).assertCountEquals(2)
        assertTrue(fixture.approvals.isEmpty())
        assertTrue(fixture.sends.isEmpty())
    }

    /** A bot known by its id alone, whose card has no title: the row says what it wants. The list's name for its chat stays in the list. */
    @Test fun aBotWithoutANameIsNoBlankRowAndNotCalledWhatTheListCallsItsChat() {
        var fixture by mutableStateOf<Fixture?>(null)
        rule.mainClock.autoAdvance = false
        rule.setContent { PersonaTheme(reduceMotion = true) { fixture?.let { shown -> key(shown) { shown.Content() } } } }
        val listed = agent.copy(title = "Trip", bot = SessionBot("b-1"))
        for ((name, title, called) in listOf(Triple("", null, null), Triple("", "Persona", null), Triple("Helper", null, "Helper"), Triple("", "Colors", "Colors"))) {
            val request = permission.copy(sessionTitle = title, bot = SessionBot("b-1", name))
            // As the row of an Agent, and as a request of this conversation's own.
            for ((kind, asked) in listOf("agent" to request, "own" to request.copy(sessionId = "main"))) {
                fixture = Fixture(sessions = listOf(listed.copy(sessionId = asked.sessionId, assistant = kind == "own", bot = request.bot)), requests = listOf(asked))
                settle()
                rule.onNodeWithTag("assistant-decision-permission").assertExists("$kind, <$name>, <$title>")
                assertEquals(kind, if (kind == "agent") 1 else 0, rule.onAllNodesWithTag("assistant-needs-agent-agent").fetchSemanticsNodes().size)
                val words = rule.onAllNodes(SemanticsMatcher.keyIsDefined(SemanticsProperties.Text), useUnmergedTree = true).fetchSemanticsNodes()
                    .flatMap { it.config[SemanticsProperties.Text] }.map { it.text }
                assertEquals("$kind, no blank line in $words", emptyList<String>(), words.filter(String::isBlank))
                assertEquals("$kind, the list's name in $words", emptyList<String>(), words.filter { "Trip" in it || "Persona" == it })
                assertEquals("$kind, <$name>, <$title>: $words", if (called == null) 2 else 1, words.count { it == asked.headline.shown })
                if (called != null) assertTrue("$kind: $words", called in words)
            }
        }
    }

    @Test fun taskTitleReviewsPermissionWhileOnlyItsButtonApproves() {
        val todo = Todo("task", agent.title, origin = "main", agents = listOf(TodoAgent(agent.machineId, agent.sessionId)))
        val fixture = Fixture(todos = listOf(todo), sessions = listOf(agent), requests = listOf(permission))
        show(fixture)
        rule.onNodeWithText(agent.title).performClick()
        rule.runOnIdle {
            assertEquals(listOf(permission), fixture.reviews)
            assertTrue(fixture.approvals.isEmpty())
        }
        rule.onNodeWithTag("assistant-decision-permission").performTouchInput { click() }
        rule.runOnIdle {
            assertEquals(1, fixture.approvals.size)
            assertEquals(permission, fixture.approvals.single().first)
            assertEquals(1, fixture.reviews.size)
        }
    }

    @Test fun conversationsOwnRequestTitleReviewsInsteadOfApproving() {
        val request = permission.copy(sessionId = "main", sessionTitle = "Review command access")
        val fixture = Fixture(sessions = listOf(agent.copy(sessionId = "main")), requests = listOf(request))
        show(fixture)
        rule.onNodeWithText("Review command access").performClick()
        rule.runOnIdle {
            assertEquals(listOf(request), fixture.reviews)
            assertTrue(fixture.approvals.isEmpty())
        }
    }

    @Test fun planTitleOpensReviewWithoutStartingThePlan() {
        val fixture = Fixture(plans = listOf(plan))
        show(fixture)
        rule.onNodeWithText(plan.tasks.single().title).performClick()
        rule.runOnIdle { assertEquals(listOf(plan), fixture.openedPlans) }
    }

    @Test fun draftTitleDoesNotSendButItsButtonStillDoes() {
        val fixture = Fixture(drafts = listOf(draft))
        show(fixture)
        rule.onNodeWithText(draft.title).performTouchInput { click() }
        rule.runOnIdle { assertTrue(fixture.sends.isEmpty()) }
        rule.onNodeWithTag("assistant-draft-draft").performClick()
        rule.runOnIdle { assertEquals(listOf(TrayDraft.Inbox(draft)), fixture.sends) }
    }

    @Test fun longInboxDraftShowsExpandableFullBodyPreview() {
        val long = AssistantInboxDraft(
            "long-draft", "Reply to the release discussion",
            InboxSuggestion(version = 2, kind = "reply", text = (1..6).joinToString("\n") { "Draft body line $it" }),
        )
        val fixture = Fixture(drafts = listOf(long))
        show(fixture)
        fun lines(tag: String): Int {
            val layouts = mutableListOf<androidx.compose.ui.text.TextLayoutResult>()
            val ok = rule.onNodeWithTag(tag)
                .fetchSemanticsNode().config[androidx.compose.ui.semantics.SemanticsActions.GetTextLayoutResult].action!!(layouts)
            assertTrue(ok)
            return layouts.last().lineCount
        }
        assertEquals(2, lines("assistant-draft-preview-long-draft"))
        rule.onNodeWithTag("assistant-draft-expand-long-draft").assertIsDisplayed().performClick()
        settle()
        assertEquals(6, lines("assistant-draft-preview-long-draft"))
        assertTrue(fixture.sends.isEmpty())
        rule.onNodeWithTag("assistant-draft-expand-long-draft").assertIsDisplayed().performClick()
        settle()
        assertEquals(2, lines("assistant-draft-preview-long-draft"))
    }

    @Test fun disabledTitlesAndButtonsDoNotNavigateOrApprove() {
        val fixture = Fixture(sessions = listOf(agent), requests = listOf(permission), plans = listOf(plan))
        show(fixture, enabled = false)
        rule.onNodeWithText(agent.title).performTouchInput { click() }
        rule.onNodeWithText(plan.tasks.single().title).performTouchInput { click() }
        rule.onNodeWithTag("assistant-decision-permission").assertIsNotEnabled().performTouchInput { click() }
        rule.runOnIdle {
            assertTrue(fixture.reviews.isEmpty())
            assertTrue(fixture.approvals.isEmpty())
            assertTrue(fixture.openedPlans.isEmpty())
        }
    }

    @Test fun navigationRowsRenderInEveryStyleAndAppearance() {
        val todo = Todo("task", "Review the release result", origin = "main", supervision = Supervision(state = "needs_user"))
        val fixture = Fixture(todos = listOf(todo), sessions = listOf(agent), requests = listOf(permission), drafts = listOf(draft))
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        rule.mainClock.autoAdvance = false
        rule.setContent { PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) { fixture.Content() } }
        for (s in AppStyle.entries) for (d in listOf(false, true)) {
            style = s; dark = d
            settle()
            rule.onNodeWithText(todo.title).assertIsDisplayed()
            rule.onNodeWithText(agent.title).assertIsDisplayed()
            rule.onNodeWithText(draft.title).assertIsDisplayed()
            val bitmap = rule.onNodeWithTag("tray-navigation-shot").captureToImage().asAndroidBitmap()
            val output = File("build/assistant-tray-navigation-shots").also { it.mkdirs() }
            File(output, "${s.name.lowercase()}-${if (d) "dark" else "light"}.png").outputStream().use {
                assertTrue(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
        }
    }
}
