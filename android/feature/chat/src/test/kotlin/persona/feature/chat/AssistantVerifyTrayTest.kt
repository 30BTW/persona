package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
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
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.Supervision
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecision
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.designsystem.AppStyle
import persona.core.designsystem.AssistantTrayTokens
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore
import java.time.Instant

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi", application = QuestionTestApplication::class)
class AssistantVerifyTrayTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    @After fun close() { scope.cancel() }

    private val roundA = Instant.now().minusSeconds(180).toString()
    private val roundB = Instant.now().minusSeconds(90).toString()
    private val mainSession = Session("hub", "main", title = "Persona", assistant = true, state = "idle", status = "idle")

    private fun verifyTodo(
        id: String,
        title: String,
        verdict: String = "Finished and ready for your check",
        askedAt: String? = roundA,
    ): Todo = Todo(
        id = id,
        title = title,
        origin = "main",
        createdAt = roundA,
        updatedAt = askedAt ?: roundA,
        supervision = Supervision(
            supervisor = "main",
            state = "user_check",
            reviews = listOf(TaskReview(at = askedAt ?: roundA, verdict = "accepted", note = verdict)),
        ),
        ask = askedAt?.let { TodoAsk(outcome = "done", verdict = verdict, askedAt = it) },
    )

    private fun decisionTodo(
        id: String = "decide-1",
        title: String = "Choose release window",
    ): Todo = Todo(
        id = id,
        title = title,
        origin = "main",
        createdAt = roundA,
        updatedAt = roundB,
        supervision = Supervision(
            supervisor = "main",
            state = "needs_user",
            reviews = listOf(TaskReview(at = roundB, verdict = "needs_user", note = "Needs your choice")),
        ),
        ask = TodoAsk(
            outcome = "decide",
            verdict = "Publish today or tomorrow?",
            askedAt = roundB,
            recommend = "Today",
            options = listOf(TodoDecisionOption(label = "Today"), TodoDecisionOption(label = "Tomorrow")),
        ),
    )

    private inner class Fixture(
        initialTodos: List<Todo>,
        val sessions: List<Session> = listOf(mainSession),
    ) {
        var todos: List<Todo> = initialTodos
        val api = object : TasksApi {
            override suspend fun todos(): List<Todo> = todos
            override suspend fun todoDecisions(todoId: String): List<TodoDecision> = emptyList()
            override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String = "main"
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        }
        val conn = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val store = TasksStore(api, conn, scope).also {
            it.reloadTodos()
            it.loadTodayIfMain("other")
        }
        val host = AssistantTaskHost(
            tasks = store,
            conversation = "main",
            sessions = sessions,
            machineName = { "Workstation" },
            onOpen = {},
            onError = {},
            say = {},
        )
        val trayState = AssistantTrayState()
    }

    private fun settle() {
        Snapshot.sendApplyNotifications()
        repeat(6) { rule.mainClock.advanceTimeByFrame() }
        rule.mainClock.advanceTimeBy(300)
        rule.waitForIdle()
    }

    private fun mount(fixture: Fixture, style: AppStyle = AppStyle.Glass, dark: Boolean = false) {
        rule.mainClock.autoAdvance = false
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                Column(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    Spacer(Modifier.weight(1f))
                    AssistantTrays(
                        host = fixture.host,
                        state = fixture.trayState,
                        requests = emptyList(),
                        inbox = emptyList(),
                        maximumHeight = { AssistantTrayTokens.maximumHeight },
                        busy = false,
                        enabled = true,
                        onApprove = {},
                        onReview = {},
                        onSend = {},
                    )
                    AssistantTaskSheets(fixture.host)
                }
            }
        }
        settle()
    }

    @Test
    fun splitsCountsAndDrawerContentBetweenNeedsYouAndToVerify() {
        val fixture = Fixture(
            initialTodos = listOf(
                decisionTodo("d1", "Choose release window"),
                verifyTodo("v1", "Verify onboarding copy", askedAt = roundA),
                verifyTodo("v2", "Verify backup check", askedAt = null),
            ),
        )
        mount(fixture)

        rule.onNodeWithTag("assistant-entry-needs").assertIsDisplayed().assertTextContains("1")
        rule.onNodeWithTag("assistant-entry-verify").assertIsDisplayed().assertTextContains("2")

        // Opening Needs you shows only the urgent decision, never the To verify tasks.
        rule.onNodeWithTag("assistant-entry-needs").performClick()
        settle()
        rule.onNodeWithTag("assistant-tray-needs").assertIsDisplayed()
        rule.onNodeWithText("Choose release window").assertIsDisplayed()
        rule.onAllNodesWithText("Verify onboarding copy").assertCountEquals(0)
        rule.onAllNodesWithText("Verify backup check").assertCountEquals(0)

        // Switching to To verify shows only the verification tasks and Accept all 2.
        rule.onNodeWithTag("assistant-entry-verify").performClick()
        settle()
        rule.onNodeWithTag("assistant-tray-verify").assertIsDisplayed()
        rule.onNodeWithText("Verify onboarding copy").assertIsDisplayed()
        rule.onNodeWithText("Verify backup check").assertIsDisplayed()
        rule.onNodeWithTag("assistant-accept-all-verifications").assertIsDisplayed()
        rule.onAllNodesWithText("Choose release window").assertCountEquals(0)
    }

    @Test
    fun verifyOnlyKeepsNeedsYouCaughtUpAndOpensTaskDetailOnTap() {
        val fixture = Fixture(
            initialTodos = listOf(
                verifyTodo("v1", "Verify changelog wording", askedAt = null),
            ),
        )
        mount(fixture)

        rule.onNodeWithTag("assistant-entry-verify").assertIsDisplayed().assertTextContains("1")

        // Needs you has zero urgent items and opens its empty state.
        rule.onNodeWithTag("assistant-entry-needs").performClick()
        settle()
        rule.onNodeWithTag("assistant-tray-needs").assertIsDisplayed()
        rule.onNodeWithText("All caught up").assertIsDisplayed()

        // Tapping a verification task in To verify opens its real detail sheet.
        rule.onNodeWithTag("assistant-entry-verify").performClick()
        settle()
        rule.onNodeWithText("Verify changelog wording").performClick()
        settle()
        rule.runOnIdle { assertEquals(TaskSheet.Task("v1"), fixture.host.sheet.value) }
    }

    @Test
    fun hidesVerifyEntryWhenEmptyAndShowsEmptyStateUntilClosed() {
        val fixture = Fixture(
            initialTodos = listOf(verifyTodo("v1", "Verify release notes", askedAt = roundA)),
        )
        mount(fixture)

        rule.onNodeWithTag("assistant-entry-verify").assertIsDisplayed().performClick()
        settle()
        rule.onNodeWithTag("assistant-tray-verify").assertIsDisplayed()

        // Once the last verification finishes while the tray is open, keep the tray reachable with its empty state.
        fixture.todos = listOf(verifyTodo("v1", "Verify release notes", askedAt = roundA).copy(doneAt = roundB, ask = null))
        fixture.store.reloadTodos()
        settle()
        rule.onNodeWithTag("assistant-tray-verify").assertIsDisplayed()
        rule.onNodeWithText("Nothing waiting for your verification").assertIsDisplayed()
        rule.onNodeWithTag("assistant-entry-verify").assertIsDisplayed()

        // Closing the emptied To verify tray removes its capsule from the bottom bar.
        rule.onNodeWithTag("assistant-entry-verify").performClick()
        settle()
        assertTrue(rule.onAllNodesWithTag("assistant-tray-verify").fetchSemanticsNodes().isEmpty())
        assertTrue(rule.onAllNodesWithTag("assistant-entry-verify").fetchSemanticsNodes().isEmpty())
    }

    @Test
    @Config(sdk = [35], qualifiers = "zh-w360dp-h780dp-xhdpi", application = QuestionTestApplication::class)
    fun chineseLocaleShowsExpectedLabelsAndEmptyState() {
        val fixture = Fixture(
            initialTodos = listOf(
                decisionTodo("d1", "Confirm release timing"),
                verifyTodo("v1", "Check release summary", askedAt = roundA),
            ),
        )
        mount(fixture)

        rule.onNodeWithTag("assistant-entry-needs").assertIsDisplayed().assertTextContains("需要你", substring = true) // i18n-ignore: localized test assertion
        rule.onNodeWithTag("assistant-entry-running").assertIsDisplayed().assertTextContains("进行中", substring = true) // i18n-ignore: localized test assertion
        rule.onNodeWithTag("assistant-entry-verify").assertIsDisplayed().assertTextContains("待验收", substring = true) // i18n-ignore: localized test assertion

        rule.onNodeWithTag("assistant-entry-verify").performClick()
        settle()
        fixture.todos = listOf(decisionTodo("d1", "Confirm release timing"))
        fixture.store.reloadTodos()
        settle()
        rule.onNodeWithText("暂无待你验收的任务").assertIsDisplayed() // i18n-ignore: localized test assertion
    }

    private fun crowdedFixture(): Fixture {
        val worker = Session("box", "worker-1", title = "Build release", state = "working", status = "working", updatedAt = roundB)
        return Fixture(
            initialTodos = listOf(
                decisionTodo("d1", "Choose release window"),
                Todo(
                    id = "r1",
                    title = "Run release checks",
                    origin = "main",
                    createdAt = roundA,
                    updatedAt = roundB,
                    agents = listOf(TodoAgent("box", "worker-1", linkedAt = roundA)),
                ),
                verifyTodo("v1", "Verify onboarding copy", askedAt = roundA),
                Todo(
                    id = "p1",
                    title = "Wait on upstream review",
                    origin = "main",
                    createdAt = roundA,
                    updatedAt = roundB,
                    supervision = Supervision(supervisor = "main", state = "parked"),
                ),
                Todo(
                    id = "f1",
                    title = "Publish notes",
                    origin = "main",
                    createdAt = roundA,
                    updatedAt = roundB,
                    doneAt = roundB,
                ),
            ),
            sessions = listOf(mainSession, worker),
        )
    }

    private fun assertAllTraysReachableAcrossStyles(fixture: Fixture) {
        var style by mutableStateOf(AppStyle.Glass)
        rule.mainClock.autoAdvance = false
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = style) {
                Column(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    Spacer(Modifier.weight(1f))
                    AssistantTrays(
                        host = fixture.host,
                        state = fixture.trayState,
                        requests = emptyList(),
                        inbox = emptyList(),
                        maximumHeight = { AssistantTrayTokens.maximumHeight },
                        busy = false,
                        enabled = true,
                        onApprove = {},
                        onReview = {},
                        onSend = {},
                    )
                }
            }
        }
        for (appStyle in AppStyle.entries) {
            style = appStyle
            settle()
            rule.onNodeWithTag("assistant-entry-needs").performScrollTo().assertIsDisplayed()
            rule.onNodeWithTag("assistant-entry-running").performScrollTo().assertIsDisplayed()
            rule.onNodeWithTag("assistant-entry-verify").performScrollTo().assertIsDisplayed().assertTextContains("1")
            rule.onNodeWithTag("assistant-entry-parked").performScrollTo().assertIsDisplayed()
            rule.onNodeWithTag("assistant-entry-finished").performScrollTo().assertIsDisplayed()
        }
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi", application = QuestionTestApplication::class)
    fun narrowPortraitKeepsAllFiveTrayEntriesReachableAcrossStyles() {
        assertAllTraysReachableAcrossStyles(crowdedFixture())
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w800dp-h360dp-xhdpi", application = QuestionTestApplication::class)
    fun landscapeKeepsAllFiveTrayEntriesReachableAcrossStyles() {
        assertAllTraysReachableAcrossStyles(crowdedFixture())
    }
}
