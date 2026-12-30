package persona.android.di

import android.app.Application
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.lang.reflect.Proxy
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.AssistantFeedEvent
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.HubScope
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.AssistantInboxDraft
import persona.core.contracts.api.AssistantInboxTrays
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ComposerDelivery
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DraftSnapshot
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubPreferenceSet
import persona.core.contracts.api.HubPreferencesSnapshot
import persona.core.contracts.api.MainConversationSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.TasksApi
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.tasks.TasksStore
import persona.feature.chat.ChatAppBindings
import persona.feature.chat.TodoRestores

/** The main chat widget keeps the feed it counts, with no chat page open (#47652). */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], application = Application::class)
class StoreMainChatTrayTest {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

    @After fun stop() = scope.cancel()

    @Test fun theMainConversationIsCountedHoweverManyOthersGetCards() = runBlocking {
        val hub = Hub("hub-a")
        val tray = tray(MutableStateFlow(hub.bindings))
        tray.load("main")
        for (n in 1..5) hub.card("c$n")
        assertEquals(setOf("main", "c5"), tray.tray.value?.feeds?.keys)
        // Another device started a new main chat.
        tray.load("main-2")
        for (n in 1..5) hub.card("c$n")
        assertEquals(setOf("main-2", "c5"), tray.tray.value?.feeds?.keys)
    }

    @Test fun eachPairingHoldsItsOwnMainConversation() = runBlocking {
        val first = Hub("hub-a")
        val second = Hub("hub-b")
        val wiring = MutableStateFlow<ChatAppBindings?>(first.bindings)
        val tray = tray(wiring)
        tray.load("main")
        wiring.value = second.bindings
        second.connection.state.value = ConnectionState.Online
        assertEquals(emptyList<String>(), second.asked)
        tray.load("other")
        for (n in 1..5) for (hub in listOf(first, second)) hub.card("c$n")
        assertEquals(setOf("c5"), first.store.feeds.value.keys)
        assertEquals(setOf("other", "c5"), tray.tray.value?.feeds?.keys)
        wiring.value = null
        assertEquals(null, tray.tray.value)
    }

    @Test fun theWidgetGoesByTheOwnersMutes() {
        val preferences = MutableStateFlow(HubPreferencesSnapshot())
        val tray = tray(MutableStateFlow(Hub("hub-a").bindings), preferences)
        assertEquals(AgentPreferences(), tray.tray.value?.mutes)
        preferences.value = HubPreferencesSnapshot(mutes = HubPreferenceSet(listOf("hub/yard"), listOf("hub/garden"), setOf("hub/shed")))
        assertEquals(AgentPreferences(listOf("hub/yard"), listOf("hub/garden"), setOf("hub/shed")), tray.tray.value?.mutes)
    }

    @Test fun theWidgetReadsWhoAskedAPassedUpCard() {
        val hub = Hub("hub-a")
        val tray = tray(MutableStateFlow(hub.bindings))
        assertEquals(emptyList<Session>(), tray.tray.value?.askers)
        tray.follow(setOf(SessionKey("box", "helper")))
        assertEquals(listOf(hub.helper), tray.tray.value?.askers)
        tray.follow(emptySet())
        assertEquals(emptyList<Session>(), tray.tray.value?.askers)
    }

    private fun tray(
        wiring: MutableStateFlow<ChatAppBindings?>, preferences: Flow<HubPreferencesSnapshot> = flowOf(HubPreferencesSnapshot()),
    ) = StoreMainChatTray(wiring, object : AssistantInboxTrays {
        override fun drafts(scope: String): Flow<List<AssistantInboxDraft>> = flowOf(emptyList())
        override suspend fun send(scope: String, draft: AssistantInboxDraft, clientId: String) = error("unused")
        override suspend fun refresh(scope: String) = Unit
    }, TodoRestores(ApplicationProvider.getApplicationContext()), preferences, scope)

    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    /** A pairing whose store keeps the feed of one conversation nobody reads. */
    private inner class Hub(id: String) {
        val asked = mutableListOf<String>()
        val connection = Connection()
        val helper = Session("box", "helper", hiddenByDirectory = true)
        val store = TasksStore(object : TasksApi {
            override suspend fun taskAgent(key: SessionKey): Session? = helper.takeIf { it.key == key }
            override suspend fun todos(): List<Todo> = emptyList()
            override suspend fun feed(conversation: String, since: String?): FeedResponse {
                asked += conversation
                return FeedResponse(listOf(FeedItem("$conversation-1", conversation, "2026-11-04T10:00:00Z", "note")))
            }
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String? = null
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        }, connection, scope, maxInactiveFeeds = 1)
        val bindings = ChatAppBindings(HubScope(id, "gen-1"), scope, unused(), connection, unused(), object : ChatComposerService {
            override val deliveries = MutableStateFlow<Map<String, ComposerDelivery>>(emptyMap())
            override suspend fun upload(session: SessionKey, name: String, file: File) = error("unused")
            override suspend fun interrupt(session: SessionKey) = error("unused")
            override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean) = error("unused")
        }, unused(), unused(), object : MainConversationSender {
            override val outbox = MutableStateFlow<List<OutboxMessage>>(emptyList())
            override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = error("unused")
        }, tasks = store)

        suspend fun card(conversation: String) = connection.events.emit(AssistantFeedEvent(conversation,
            FeedItem("$conversation-1", conversation, "2026-11-04T10:00:00Z", "note")))
    }

    private inline fun <reified T> unused(): T = Proxy.newProxyInstance(T::class.java.classLoader, arrayOf(T::class.java)) { proxy, method, args ->
        when (method.name) {
            "toString" -> "Unused"
            "hashCode" -> System.identityHashCode(proxy)
            "equals" -> proxy === args?.firstOrNull()
            else -> error("Unexpected access: ${method.name}")
        }
    } as T
}
