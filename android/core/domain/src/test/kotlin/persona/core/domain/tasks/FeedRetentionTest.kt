package persona.core.domain.tasks

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.AssistantFeedEvent
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi

/** A closed conversation's feed is bounded when it closes, and only a few closed conversations keep theirs. */
class FeedRetentionTest {
    private class Api(var size: Int, private val textChars: Int = 0) : TasksApi {
        val asked = mutableListOf<Pair<String, String?>>()
        /** Holds the answers to what is asked from now on back until it is completed. */
        var gate: CompletableDeferred<Unit>? = null
        var offline = false
        override suspend fun feed(conversation: String, since: String?): FeedResponse {
            asked += conversation to since
            if (offline) error("offline")
            val items = (1..size).map { card(conversation, it, textChars) }
            gate?.await()
            return FeedResponse(items.filter { since == null || it.at.orEmpty() > since })
        }
        override suspend fun todos() = emptyList<Todo>()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    private val connection = Connection()

    private fun store(api: Api, items: Int = 2_000, chars: Long = 4_000_000, inactive: Int = 3) =
        TasksStore(api, connection, CoroutineScope(Dispatchers.Unconfined), maxFeedItemsPerConversation = items,
            maxFeedTextChars = chars, maxInactiveFeeds = inactive)

    private fun TasksStore.visit(conversation: String) {
        retainConversation(conversation)
        load(conversation)
        releaseConversation(conversation)
    }

    /** Reads [conversation] as the main chat widget and the assist overlay do, with no page of it open. */
    private fun TasksStore.read(conversation: String): Job {
        val reader = CoroutineScope(Dispatchers.Unconfined).launch { feedsFor(conversation).collect {} }
        load(conversation)
        return reader
    }

    private fun TasksStore.openOffline(conversation: String, api: Api) {
        api.offline = true
        retainConversation(conversation)
        load(conversation)
    }

    private fun reconnect() {
        connection.state.value = ConnectionState.WaitingForNetwork
        connection.state.value = ConnectionState.Online
    }

    private fun TasksStore.ids(conversation: String) = feeds.value[conversation]?.map { it.id }

    @Test fun closingAConversationBoundsItsFeedWithoutWaitingForAnotherCard() {
        val store = store(Api(size = 5), items = 2)
        store.retainConversation("c1")
        store.load("c1")
        assertEquals(5, store.ids("c1")?.size)
        store.releaseConversation("c1")
        assertEquals(listOf("c1-4", "c1-5"), store.ids("c1"))
    }

    @Test fun aConversationStillOpenElsewhereKeepsItsWholeFeed() {
        val store = store(Api(size = 5), items = 2)
        store.retainConversation("c1")
        store.visit("c1")
        assertEquals(5, store.ids("c1")?.size)
    }

    @Test fun onlyTheLastClosedConversationsKeepAFeed() {
        val store = store(Api(size = 2))
        for (n in 1..10) store.visit("c$n")
        assertEquals(setOf("c8", "c9", "c10"), store.feeds.value.keys)
    }

    @Test fun goingBackToAClosedConversationKeepsItLonger() {
        val store = store(Api(size = 2))
        for (n in listOf(1, 2, 3, 1, 4)) store.visit("c$n")
        assertEquals(setOf("c3", "c1", "c4"), store.feeds.value.keys)
    }

    @Test fun closedConversationsShareOneTextBudget() {
        // Each feed is about 2,200 characters: three fit neither the count nor alone the budget of 5,000.
        val store = store(Api(size = 2, textChars = 1_000), chars = 5_000, inactive = 100)
        for (n in 1..5) store.visit("c$n")
        assertEquals(setOf("c4", "c5"), store.feeds.value.keys)
        // One conversation alone over the budget still shows its newest card.
        val large = store(Api(size = 3, textChars = 9_000), chars = 5_000)
        large.visit("big")
        assertEquals(listOf("big-3"), large.ids("big"))
    }

    @Test fun openConversationsAreNotForgotten() {
        val store = store(Api(size = 2), inactive = 1)
        store.retainConversation("open")
        store.load("open")
        for (n in 1..5) store.visit("c$n")
        assertEquals(setOf("open", "c5"), store.feeds.value.keys)
    }

    @Test fun aConversationReadWithNoPageOpenIsNotForgotten() = runBlocking {
        val store = store(Api(size = 2), inactive = 1)
        // As after a start in the background: no chat page opened, so the store does not know the main conversation.
        assertEquals(null, store.mainConversation.value)
        val widget = store.read("main")
        val overlay = store.read("main")
        for (n in 1..5) connection.events.emit(AssistantFeedEvent("c$n", card("c$n", 1, 0)))
        assertEquals(setOf("main", "c5"), store.feeds.value.keys)
        overlay.cancelAndJoin()
        store.visit("c6")
        assertEquals(setOf("main", "c6"), store.feeds.value.keys)
        widget.cancelAndJoin()
        store.visit("c7")
        assertEquals(setOf("c7"), store.feeds.value.keys)
    }

    @Test fun aConversationReadWithNoPageOpenIsStillBounded() = runBlocking {
        val api = Api(size = 5)
        val store = store(api, items = 2)
        val reader = store.read("main")
        assertEquals(listOf("main-4", "main-5"), store.ids("main"))
        // Its page shows the whole feed, and leaves the reader what a closed one keeps.
        store.retainConversation("main")
        store.load("main")
        assertEquals("main" to null, api.asked.last())
        assertEquals(5, store.ids("main")?.size)
        store.releaseConversation("main")
        assertEquals(listOf("main-4", "main-5"), store.ids("main"))
        reader.cancelAndJoin()
        assertEquals(listOf("main-4", "main-5"), store.ids("main"))
    }

    @Test fun aForgottenConversationReadsItsWholeFeedAgain() = runBlocking {
        val api = Api(size = 4)
        val store = store(api, inactive = 1)
        store.visit("c1")
        store.visit("c2")
        assertEquals(null, store.ids("c1"))
        // A card that arrives meanwhile does not stand in for the history (#4689).
        connection.events.emit(AssistantFeedEvent("c1", card("c1", 4, 0)))
        store.retainConversation("c1")
        store.load("c1")
        assertEquals("c1" to null, api.asked.last())
        assertEquals(listOf("c1-1", "c1-2", "c1-3", "c1-4"), store.ids("c1"))
    }

    @Test fun aReadOnItsWayWhileTheFeedIsTrimmedDoesNotHideTheOlderCards() {
        val api = Api(size = 5)
        val store = store(api, items = 2)
        store.retainConversation("c1")
        store.load("c1")
        val gate = CompletableDeferred<Unit>().also { api.gate = it }
        store.load("c1") // only what came after the last card
        assertEquals("c1" to card("c1", 5, 0).at, api.asked.last())
        store.releaseConversation("c1")
        gate.complete(Unit)
        store.retainConversation("c1")
        store.load("c1")
        assertEquals("c1" to null, api.asked.last())
        assertEquals(5, store.ids("c1")?.size)
    }

    @Test fun aReadOnItsWayWhileTheFeedIsForgottenDoesNotHideTheOlderCards() {
        val api = Api(size = 5)
        val store = store(api, inactive = 1)
        store.visit("c1")
        val gate = CompletableDeferred<Unit>().also { api.gate = it }
        store.load("c1")
        api.gate = null
        store.visit("c2")
        gate.complete(Unit)
        store.retainConversation("c1")
        store.load("c1")
        assertEquals("c1" to null, api.asked.last())
        assertEquals(5, store.ids("c1")?.size)
    }

    /** A whole read asked for while the page's first is on its way follows it; the page closes before that one arrives. */
    @Test fun aWholeReadOnItsWayWhileTheFeedIsTrimmedDoesNotHideTheOlderCards() {
        val api = Api(size = 5)
        val store = store(api, items = 2)
        val first = CompletableDeferred<Unit>().also { api.gate = it }
        store.visit("c1")
        val second = CompletableDeferred<Unit>().also { api.gate = it }
        store.retainConversation("c1")
        store.load("c1", whole = true)
        first.complete(Unit)
        assertEquals(listOf<Pair<String, String?>>("c1" to null, "c1" to null), api.asked)
        assertEquals(5, store.ids("c1")?.size)
        store.releaseConversation("c1")
        second.complete(Unit)
        api.gate = null
        store.retainConversation("c1")
        store.load("c1")
        assertEquals("c1" to null, api.asked.last())
        assertEquals(5, store.ids("c1")?.size)
    }

    /** As above, with the feed forgotten between an event's card and the whole read that has an older copy of it. */
    @Test fun aWholeReadOnItsWayWhileTheFeedIsForgottenDoesNotHideItsCards() = runBlocking {
        val api = Api(size = 5)
        val store = store(api, inactive = 1)
        val gate = CompletableDeferred<Unit>().also { api.gate = it }
        store.visit("c1")
        api.gate = null
        connection.events.emit(AssistantFeedEvent("c1", card("c1", 3, 1)))
        store.visit("c2")
        assertEquals(null, store.ids("c1"))
        gate.complete(Unit)
        store.retainConversation("c1")
        store.load("c1")
        assertEquals("c1" to null, api.asked.last())
        assertEquals(5, store.ids("c1")?.size)
    }

    @Test fun aReconnectReadsOnlyTheFeedsStillHeld() {
        val api = Api(size = 2)
        val store = store(api)
        for (n in 1..10) store.visit("c$n")
        api.asked.clear()
        reconnect()
        assertEquals(setOf("c8", "c9", "c10"), api.asked.map { it.first }.toSet())
    }

    @Test fun aReconnectDoesNotReadALargeClosedConversationWhole() = runBlocking {
        val api = Api(size = 5)
        val store = store(api, items = 2, inactive = 10)
        val small = Api(size = 2)
        val smallStore = store(small, items = 2, inactive = 10)
        for (it in listOf(store, smallStore)) {
            it.visit("closed")
            it.read("main")
            it.retainConversation("open")
            it.load("open")
        }
        repeat(3) {
            api.asked.clear()
            small.asked.clear()
            reconnect()
            // The closed one was cut: it is read when it opens. The reader goes on from the last card it has.
            assertEquals(mapOf("main" to card("main", 5, 0).at, "open" to card("open", 5, 0).at), api.asked.toMap())
            assertEquals(setOf("closed", "main", "open"), small.asked.map { it.first }.toSet())
            assertEquals(emptyList<String?>(), small.asked.filter { it.second == null })
        }
        assertEquals(listOf("main-4", "main-5"), store.ids("main"))
        store.retainConversation("closed")
        store.load("closed")
        assertEquals("closed" to null, api.asked.last())
        assertEquals(5, store.ids("closed")?.size)
    }

    @Test fun aFeedTheReconnectLeftOutIsReadWholeByItsNextReader() = runBlocking {
        val api = Api(size = 5)
        val store = store(api, items = 2)
        store.visit("c1")
        connection.state.value = ConnectionState.WaitingForNetwork
        api.size = 6 // no event brings this one
        api.asked.clear()
        reconnect()
        assertEquals(emptyList<Pair<String, String?>>(), api.asked)
        api.size = 7
        connection.events.emit(AssistantFeedEvent("c1", card("c1", 7, 0)))
        store.read("c1")
        assertEquals(listOf<Pair<String, String?>>("c1" to null), api.asked)
        assertEquals(listOf("c1-6", "c1-7"), store.ids("c1"))
    }

    @Test fun aForgottenConversationOpenedOfflineShowsItsWholeFeedAfterTheReconnect() {
        val api = Api(size = 5)
        val store = store(api, inactive = 1)
        store.visit("c1")
        store.visit("c2")
        store.openOffline("c1", api)
        assertEquals(null, store.ids("c1"))
        api.offline = false
        reconnect()
        assertEquals(listOf("c1-1", "c1-2", "c1-3", "c1-4", "c1-5"), store.ids("c1"))
    }

    @Test fun aTrimmedConversationOpenedOfflineShowsItsWholeFeedAfterTheReconnect() {
        val api = Api(size = 5)
        val store = store(api, items = 2)
        store.visit("c1")
        store.openOffline("c1", api)
        assertEquals(listOf("c1-4", "c1-5"), store.ids("c1"))
        api.offline = false
        reconnect()
        assertEquals(listOf("c1-1", "c1-2", "c1-3", "c1-4", "c1-5"), store.ids("c1"))
    }

    @Test fun aReconnectReadsWhatAReaderCouldNotReadBefore() = runBlocking {
        val api = Api(size = 2).apply { offline = true }
        val store = store(api)
        store.read("main")
        assertEquals(null, store.ids("main"))
        api.offline = false
        reconnect()
        assertEquals(listOf("main-1", "main-2"), store.ids("main"))
    }

    private companion object {
        fun card(conversation: String, n: Int, textChars: Int) = FeedItem("$conversation-$n", conversation,
            "2026-11-04T10:00:00Z".replace("10:00:00", "%02d:%02d:%02d".format(n / 3600, n / 60 % 60, n % 60)), "note",
            body = buildJsonObject { if (textChars > 0) put("text", "x".repeat(textChars)) })
    }
}
