package persona.feature.chat

import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Delegate
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Interaction
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.tasks.PassedUpFrom
import persona.core.domain.tasks.TasksStore

/** The cards passed up to the owner from another Persona conversation reach the main chat's pager and its tray. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class PassedUpCardChatPageTest {
    @get:Rule val rule = createComposeRule()

    private fun conversation(id: String, title: String) =
        Session(machineId = "hub", sessionId = id, title = title, status = "idle", state = "idle", assistant = true)

    private val sessions = listOf(conversation("main", "Persona"), conversation("trip", "Trip"))
    private val up = Delegate(reason = "Only the owner knows.")
    private val pending = listOf(
        Interaction("trip-card", "hub", "trip", kind = "question", delegate = up, createdAt = "2026-11-10T08:00:00Z"),
        // a direction whose row this phone has not read yet
        Interaction("garden-card", "hub", "garden", sessionTitle = "Garden", kind = "question", delegate = up, createdAt = "2026-11-10T08:01:00Z"),
        Interaction("held", "hub", "garden", kind = "permission", delegating = true, createdAt = "2026-11-10T08:02:00Z"),
        Interaction("asked-there", "hub", "trip", kind = "question", createdAt = "2026-11-10T08:03:00Z"),
    )

    private fun page(id: String, mutes: AgentPreferences = AgentPreferences(), sessions: List<Session> = this.sessions,
        pending: List<Interaction> = this.pending, tasks: TasksStore? = null): ChatPageRequests {
        lateinit var captured: ChatPageRequests
        rule.setContent {
            captured = rememberChatPageRequests(
                key = SessionKey("hub", id),
                chrome = ChatChromeBindings(mainConversation = "main", leaderConversations = setOf("garden"), mutes = mutes, tasks = tasks),
                renderStyle = ChatRenderStyle.Assistant,
                composerService = null,
                snapshot = ChatSnapshot(items = emptyList(), loading = false),
                sessionList = sessions,
                machines = emptyList(),
                allRequests = pending,
                allMessages = emptyList(),
                session = sessions.first { it.sessionId == id },
            )
        }
        rule.waitForIdle()
        return captured
    }

    @Test fun theMainChatAnswersThem() {
        val got = page("main")
        assertEquals(setOf("trip", "garden"), got.passedUpFrom.conversations)
        assertEquals(listOf("trip-card" to "Trip", "garden-card" to "Garden"), got.decisions.map { it.id to it.title })
    }

    @Test fun oneAMutedDirectionPassedUpStaysThere() {
        // muted before its row is read, by its own switch
        assertEquals(listOf("trip-card"), page("main", AgentPreferences(sessions = listOf("hub/garden"))).decisions.map { it.id })
    }

    @Test fun oneAHiddenConversationPassedUpStaysThere() {
        val hidden = sessions.map { if (it.sessionId == "trip") it.copy(hiddenByDirectory = true) else it }
        assertEquals(listOf("garden-card"), page("main", sessions = hidden).decisions.map { it.id })
    }

    /** The Agents window never holds a hidden session, so its row is read by itself. */
    @Test fun oneAHiddenAgentOutsideTheWindowPassedUpStaysOut() {
        val asked = listOf("hidden-helper", "put-away", "helper").map {
            Interaction("$it-card", "hub", it, kind = "question", foldedUnder = "trip", delegate = up, createdAt = "2026-11-10T08:00:00Z")
        }
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            val store = TasksStore(Rows(Session("hub", "hidden-helper", hiddenByDirectory = true),
                Session("hub", "put-away", sessionHidden = true), Session("hub", "helper")), connection, scope)
            assertEquals(listOf("helper-card"), page("main", pending = asked, tasks = store).decisions.map { it.id })
        } finally { scope.cancel() }
    }

    private val connection = object : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class Rows(private vararg val rows: Session) : TasksApi {
        override suspend fun taskAgent(key: SessionKey) = rows.firstOrNull { it.key == key }
        override suspend fun todos(): List<Todo> = emptyList()
        override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList())
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    @Test fun aMutedConversationStillAnswersItsOwn() {
        assertEquals(listOf("trip-card", "asked-there"), page("trip", AgentPreferences(sessions = listOf("hub/trip"))).decisions.map { it.id })
    }

    @Test fun anotherConversationKeepsOnlyItsOwn() {
        val got = page("trip")
        assertEquals(PassedUpFrom(), got.passedUpFrom)
        assertEquals(listOf("trip-card", "asked-there"), got.decisions.map { it.id })
    }
}
