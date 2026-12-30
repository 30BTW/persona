package persona.core.domain.tasks

import java.lang.management.ManagementFactory
import java.lang.ref.WeakReference
import java.time.Clock
import java.time.Instant
import java.time.ZoneOffset
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AssistantFeedEvent
import persona.core.contracts.AssistantTaskCard
import persona.core.contracts.AssistantTrayEvent
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsEvent
import persona.core.contracts.TaskPlanEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.FeedPageReader
import persona.core.contracts.api.FeedTail
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.ConversationTray
import persona.core.contracts.generated.ConversationTrayEpoch

/** Reading a large feed: one read at a time, the latest cards first, and never more of it held than the text budget. */
class FeedTailTest {
    /** A hub with [cards], oldest first: ordinary reads page through them, a tail read has the newest and the open ones. */
    private class Hub(
        cards: List<FeedItem>, private val tail: Int? = 3, private val page: Int = 500, private val pendingPage: Int = 100,
    ) : TasksApi {
        /** When each card was last written: reads after a time have those too, at their old place. */
        private val written = HashMap<String, Instant>()
        private var clock = after(cards)
        var cards = cards
            set(value) {
                val old = field.associateBy { it.id }
                clock = maxOf(clock.plusSeconds(1), after(value))
                // `filed_at` is worked out as a card is read: nothing is written for it.
                for (item in value) if (old[item.id] != item && item.filedAt == null) written[item.id] = clock
                field = value
            }

        /** The `since` of every ordinary read's first page; "tail" for a tail read. */
        val asked = mutableListOf<String?>()
        var pages = 0
        /** Reads that were asked for and not answered yet. */
        var waiting = 0
        /** Holds back every answer, as it was when it was asked for. */
        var gate: CompletableDeferred<Unit>? = null
        /** What happens at the hub right after it answered a tail read. */
        var afterTail: () -> Unit = {}
        var fail = false
        var failure: () -> Throwable = { IllegalStateException("offline") }
        var plans = emptyMap<String, TaskPlan>()
        /** On the main conversation: what it says of all open plans. */
        var pendingPlans: List<String>? = null
        var tray: ConversationTray? = null
        var todos = emptyList<Todo>()
        /** Holds back the to-dos. */
        var todoGate: CompletableDeferred<Unit>? = null
        var owner = "assistant"
        /** The cursor whose page does not come. */
        var refused: String? = null

        /** Another hub behind the same address. */
        var replacedBy: Hub? = null

        override fun feedPages(conversation: String): FeedPageReader {
            replacedBy?.let { return it.feedPages(conversation) }
            val captured = owner
            return object : FeedPageReader {
                override val owner = captured
                override suspend fun read(since: String?, cursor: String?) = answer { range(since, cursor) }
                override suspend fun tail(cursor: String?) = latest(cursor)
            }
        }

        private fun range(since: String?, cursor: String?): FeedResponse {
            if (cursor == null) asked += since else check(cursor != refused) { "page refused" }
            pages++
            val range = cards.filter { since == null || maxOf(time(it), written[it.id] ?: Instant.MIN) > Instant.parse(since) }
            val next = (cursor?.toInt() ?: 0) + page
            return FeedResponse(range.drop(next - page).take(page), plans = plans, tray = tray,
                pendingPlanIds = pendingPlans.takeIf { cursor == null },
                watermark = clock.toString().takeIf { tail != null && since != null && cursor == null },
                nextCursor = if (next < range.size) "$next" else "")
        }

        private suspend fun latest(cursor: String?): FeedTail? {
            if (tail == null) return null
            if (cursor == null) asked += "tail"
            return answer {
                val open = todos.filter { it.done == null }.map { it.id }
                val timeline = cards.filter { it.kind !in setOf("receipt", "report", "review") }
                val page = timeline.takeLast(tail)
                val pending = cards.filter { it !in page && (it.isOpenDraft() || plans[it.ref]?.isPendingStart == true || it.ref in open) }
                val next = (cursor?.toInt() ?: 0) + pendingPage
                val shown = pending.drop(next - pendingPage).take(pendingPage)
                val more = if (next < pending.size) "$next" else ""
                if (cursor != null) FeedTail(FeedResponse(plans = plans, pendingItems = shown, pendingCursor = more), null)
                else FeedTail(FeedResponse(page, plans = plans, watermark = clock.toString(), pendingItems = shown, pendingCursor = more,
                    pendingPlanIds = pendingPlans),
                    page.firstOrNull()?.at.takeIf { page.size < timeline.size }).also { afterTail() }
            }
        }

        private suspend fun <T> answer(ask: () -> T): T {
            val answer = ask()
            waiting++
            try {
                assertEquals("reads at once", 1, waiting)
                gate?.await()
            } finally {
                waiting--
            }
            if (fail) throw failure()
            return answer
        }

        private fun FeedItem.isOpenDraft() = kind == "message" && canSend
        override suspend fun feed(conversation: String, since: String?): FeedResponse = error("unused")
        override suspend fun todos(): List<Todo> {
            todoGate?.await()
            return todos
        }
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

    private fun store(api: TasksApi, chars: Long = 4_000_000) = TasksStore(api, connection, CoroutineScope(Dispatchers.Unconfined),
        clock = Clock.fixed(now, ZoneOffset.UTC), maxFeedTextChars = chars)

    private fun TasksStore.open() {
        retainConversation("c")
        load("c")
    }

    private fun TasksStore.ids() = feeds.value["c"].orEmpty().map { it.id }

    @Test fun whoeverAsksWhileAFeedIsReadSharesOneMoreReadOfWhatCameSince() {
        for (tail in listOf(null, 3)) {
            val hub = Hub(days(1..10), tail).apply { gate = CompletableDeferred() }
            val store = store(hub)
            store.retainConversation("c")
            // The page, the tray, the overlay and the reconnect of one start.
            repeat(4) { store.load("c") }
            assertEquals(1, hub.asked.size)
            hub.gate?.complete(Unit)
            assertEquals(if (tail == null) listOf(null, day(10).at) else listOf("tail", before(8), day(10).let { time(it).plusSeconds(1).toString() }), hub.asked)
        }
    }

    /** A refresh, a whole read and older cards, asked for in any order. */
    @Test fun aWholeReadWaitsForTheOneOnItsWayAndTakesTheOthersAlong() {
        for (tail in listOf(null, 3)) {
            val hub = Hub(days(1..10), tail)
            val store = store(hub)
            store.open()
            val gate = CompletableDeferred<Unit>()
            hub.gate = gate
            val before = hub.asked.size
            store.load("c", whole = true)
            assertEquals(before + 1, hub.asked.size)
            store.load("c")
            store.load("c", whole = true)
            store.loadEarlierFeed("c", null)
            store.load("c")
            assertEquals(before + 1, hub.asked.size)
            assertEquals(1, hub.waiting)
            gate.complete(Unit)
            assertEquals(if (tail == null) listOf(null, null) else listOf("tail", before(8), "tail", before(8), null), hub.asked.drop(before))
            assertEquals((1..10).map { "d$it" }, store.ids())
        }
    }

    @Test fun aReadThatFailedIsTriedAgainForWhoAskedMeanwhileAndNotOtherwise() {
        val gate = CompletableDeferred<Unit>()
        val hub = Hub(days(1..3), tail = null).apply { this.gate = gate; fail = true }
        val store = store(hub)
        store.retainConversation("c")
        store.load("c")
        store.load("c")
        hub.gate = CompletableDeferred()
        gate.complete(Unit)
        assertEquals(listOf<String?>(null, null), hub.asked)
        hub.fail = false
        hub.gate?.complete(Unit)
        assertEquals(listOf("d1", "d2", "d3"), store.ids())
        assertEquals(2, hub.asked.size)
        // The read has ended: the next one starts.
        store.load("c")
        assertEquals(3, hub.asked.size)
    }

    /** A manager or a proxy that gives up, and a page the heap has no room for, are both a read to try again. */
    @Test fun aReadThatRanOutOfTimeOrMemoryDoesNotStopTheNextOne() {
        for (failure in listOf<() -> Throwable>({ OutOfMemoryError("page") }, { java.util.concurrent.CancellationException("timeout") })) {
            val hub = Hub(days(1..3), tail = null).apply { fail = true; this.failure = failure }
            val store = store(hub)
            store.open()
            hub.fail = false
            store.load("c")
            assertEquals(listOf("d1", "d2", "d3"), store.ids())
        }
    }

    @Test fun aFeedThatStartsWithADraftKeepsTheCardsAfterIt() {
        val hub = Hub(listOf(draft(1)) + days(2..10))
        val store = store(hub)
        store.open()
        store.loadEarlierFeed("c", null)
        assertEquals((1..10).map { "d$it" }, store.ids())
        store.releaseConversation("c") // nobody asks for the older ones again
        hub.cards = hub.cards + day(11)
        store.load("c")
        assertEquals((1..11).map { "d$it" }, store.ids())
    }

    @Test fun aFirstReadHasTheLatestCardsAndEverythingStillOpen() {
        val receipt = day(9).copy(id = "receipt", kind = "receipt", ref = "t")
        val cards = days(1..10).map { if (it.id == "d2") it.copy(kind = "plan", ref = "open") else if (it.id == "d3") draft(3) else it }
        val hub = Hub((cards + receipt).sortedBy(::time)).apply { plans = mapOf("open" to TaskPlan("open", state = "open")) }
        val store = store(hub)
        store.open()
        // The receipt is not in the tail's timeline; the range read after it has it.
        assertEquals(listOf("d2", "d3", "d8", "d9", "receipt", "d10"), store.ids())
        assertEquals(setOf("open"), store.plans.value.keys)
        assertEquals(2, hub.pages + hub.asked.count { it == "tail" })
        store.load("c")
        assertEquals("tail", hub.asked[2]) // for the draft from before what is held whole
        assertEquals(time(day(10)).plusSeconds(1).toString(), hub.asked.last())
    }

    @Test fun aFirstReadGoesBackADayHoweverManyCardsItHad() {
        val hours = (0..40).map { card("h$it", now.minusSeconds(3_600L * (40 - it))) }
        val store = store(Hub(hours))
        store.open()
        assertEquals((16..40).map { "h$it" }, store.ids())
    }

    @Test fun olderCardsComeAsThePageGetsToTheirMessages() {
        val hub = Hub(days(1..20))
        val store = store(hub)
        store.open()
        assertEquals((18..20).map { "d$it" }, store.ids())
        store.loadEarlierFeed("c", time(day(18)))
        assertEquals(2, hub.asked.size)
        store.loadEarlierFeed("c", time(day(10)))
        assertEquals((10..20).map { "d$it" }, store.ids())
        store.loadEarlierFeed("c", time(day(12)))
        assertEquals(3, hub.asked.size)
        store.loadEarlierFeed("c", null)
        assertEquals((1..20).map { "d$it" }, store.ids())
        store.loadEarlierFeed("c", null)
        assertEquals(4, hub.asked.size)
    }

    @Test fun olderCardsAskedForBeforeTheFirstReadArrivedComeAfterIt() {
        val hub = Hub(days(1..20)).apply { gate = CompletableDeferred() }
        val store = store(hub)
        store.open()
        store.loadEarlierFeed("c", time(day(15)))
        assertEquals(listOf<String?>("tail"), hub.asked)
        hub.gate?.complete(Unit)
        assertEquals((15..20).map { "d$it" }, store.ids())
    }

    @Test fun olderCardsStayAwayFromAConversationNobodyHasOpen() {
        val hub = Hub(days(1..20))
        val store = store(hub)
        store.load("c")
        store.loadEarlierFeed("c", null)
        assertEquals((18..20).map { "d$it" }, store.ids())
    }

    @Test fun anOldDraftDealtWithElsewhereLeavesAndANewerCardDoesNot() {
        val hub = Hub(days(1..10).map { if (it.id == "d2") draft(2) else it })
        val store = store(hub)
        store.open()
        assertEquals(listOf("d2", "d8", "d9", "d10"), store.ids())
        hub.cards = days(1..11).map { if (it.id == "d2") draft(2, "filed_at") else it }
        store.load("c")
        assertEquals(listOf("d8", "d9", "d10", "d11"), store.ids())
    }

    /** What happened to the cards held while the range between was not read is not known: they go, and come back with the page. */
    @Test fun aFirstReadThatDoesNotReachTheCardsHeldReplacesThem() {
        val hub = Hub(days(1..5)).apply { plans = mapOf("p" to TaskPlan("p", state = "open")) }
        hub.cards = hub.cards.map { if (it.id == "d4") it.copy(kind = "plan", ref = "p") else it }
        val store = store(hub)
        store.open()
        store.loadEarlierFeed("c", time(day(4)))
        hub.fail = true
        store.load("c", whole = true)
        hub.fail = false
        hub.plans = mapOf("p" to TaskPlan("p", state = "dismissed")) // while the app was away
        hub.cards = hub.cards + days(6..20)
        store.load("c")
        assertEquals((4..20).map { "d$it" }, store.ids())
        assertFalse(store.plans.value.getValue("p").isPendingStart)
    }

    @Test fun aWholeReloadKeepsTheOlderCardsItReaches() {
        val hub = Hub(days(1..20))
        val store = store(hub)
        store.open()
        store.loadEarlierFeed("c", time(day(10)))
        store.load("c", whole = true)
        assertEquals((10..20).map { "d$it" }, store.ids())
        // Still held whole from there on: nothing to read for the page's oldest message.
        val asked = hub.asked.size
        store.loadEarlierFeed("c", time(day(10)))
        assertEquals(asked, hub.asked.size)
    }

    /** A manager without tail reads sends everything, oldest first. */
    @Test fun aWholeFeedOverTheBudgetKeepsItsNewestCardsAndWhatIsOpen() {
        val cards = days(1..60, textChars = 900).map { if (it.id == "d5") draft(5) else it }
        val hub = Hub(cards, tail = null, page = 7)
        val store = store(hub, chars = 10_000)
        store.open()
        assertEquals(listOf("d5") + (51..60).map { "d$it" }, store.ids())
        // The cut leaves no hole and is not read again and again.
        store.loadEarlierFeed("c", null)
        assertEquals(1, hub.asked.size)
        store.load("c")
        assertEquals(listOf("d5") + (51..60).map { "d$it" }, store.ids())
    }

    /** The hub names a card sent elsewhere again, at its old place: first in a range that is over the budget. */
    @Test fun anOldDraftSentElsewhereIsNotCutFromTheReadThatSaysSo() {
        val hub = Hub(listOf(draft(1)) + days(2..5), tail = null, page = 7)
        val store = store(hub, chars = 10_000)
        store.open()
        val sent = draft(1, "sent_at")
        hub.cards = listOf(sent) + days(2..40, textChars = 900)
        store.load("c", whole = true)
        assertFalse("d1" in store.feeds.value["c"].orEmpty().filter { it.kind == "message" && it.canSend }.map { it.id })
        assertEquals("d40", store.ids().last())
    }

    @Test fun anOpenConversationStaysWithinTheTextBudgetAsCardsArrive() = runBlocking {
        val hub = Hub(listOf(draft(1), task(2, "running"), task(3, "finished")), tail = null).apply {
            todos = listOf(Todo(id = "running", title = "t"), Todo(id = "finished", title = "t", doneAt = day(4).at))
        }
        val store = store(hub, chars = 10_000)
        store.reloadTodos()
        store.open()
        for (n in 4..40) connection.events.emit(AssistantFeedEvent("c", day(n, textChars = 900)))
        val held = store.feeds.value["c"].orEmpty()
        assertEquals(listOf("d1", "d2"), held.take(2).map { it.id })
        assertEquals((31..40).map { "d$it" }, held.drop(2).map { it.id })
        assertTrue(held.sumOf(::feedTextChars) <= 10_000)
    }

    /** The range is read after the tail: a plan dismissed in between is open in the one and dismissed in the other. */
    @Test fun whatChangesBetweenTheTailAndTheRangeIsKeptAsTheRangeHasIt() {
        for (plan in listOf(9, 2)) {
            val hub = Hub(days(1..10).map { if (it.id == "d$plan") it.copy(kind = "plan", ref = "p") else it })
            hub.plans = mapOf("p" to TaskPlan("p", state = "open"))
            hub.afterTail = {
                hub.plans = mapOf("p" to TaskPlan("p", state = "dismissed"))
                hub.cards = hub.cards.map { if (it.id == "d$plan") it.copy(body = JsonPrimitive("dismissed")) else it }
            }
            val store = store(hub)
            store.open()
            assertFalse(store.plans.value.getValue("p").isPendingStart)
            // The older one is no longer open: it comes with its neighbours, as the page gets there.
            assertEquals(listOfNotNull(JsonPrimitive("dismissed").takeIf { plan == 9 }),
                store.feeds.value["c"].orEmpty().filter { it.id == "d$plan" }.map { it.body })
        }
    }

    /** An answer for older cards that was on its way when a plan was dismissed must not open it again. */
    @Test fun olderCardsAndARefreshAreReadOneAfterTheOther() {
        val hub = Hub(days(1..10).map { if (it.id == "d2") it.copy(kind = "plan", ref = "p") else it })
        hub.plans = mapOf("p" to TaskPlan("p", state = "open"))
        val store = store(hub)
        store.open()
        val gate = CompletableDeferred<Unit>()
        hub.gate = gate
        store.loadEarlierFeed("c", null)
        assertEquals(1, hub.waiting)
        hub.plans = mapOf("p" to TaskPlan("p", state = "dismissed"))
        val asked = hub.asked.size
        store.load("c", whole = true)
        store.load("c")
        assertEquals(asked, hub.asked.size)
        gate.complete(Unit)
        assertEquals(listOf("tail", before(8)), hub.asked.drop(asked))
        assertFalse(store.plans.value.getValue("p").isPendingStart)
        assertEquals((1..10).map { "d$it" }, store.ids())
    }

    /** The answer was worked out before the event that arrived ahead of it. */
    @Test fun anEventIsNotUndoneByAnAnswerFromBeforeIt() = runBlocking {
        val hub = Hub(days(1..10).map { if (it.id == "d2") it.copy(kind = "plan", ref = "p") else it })
        hub.plans = mapOf("p" to TaskPlan("p", state = "open"))
        hub.tray = tray("before", 9)
        val store = store(hub)
        store.open()
        hub.gate = CompletableDeferred()
        store.load("c", whole = true)
        connection.events.emit(TaskPlanEvent(TaskPlan("p", state = "dismissed")))
        connection.events.emit(AssistantTrayEvent("c", tray("after", 1)))
        hub.gate?.complete(Unit)
        assertFalse(store.plans.value.getValue("p").isPendingStart)
        assertEquals(tray("after", 1), store.trays.value["c"])
    }

    /** Asked for before the connection was lost: whatever was missed meanwhile, nothing of it is kept. */
    @Test fun anAnswerFromAnEarlierConnectionIsAskedForAgain() {
        for (earlier in listOf(false, true)) {
            connection.state.value = ConnectionState.WaitingForNetwork
            val hub = Hub(days(1..10).map { if (it.id == "d2") it.copy(kind = "plan", ref = "p") else it })
            hub.plans = mapOf("p" to TaskPlan("p", state = "open"))
            hub.tray = tray("before", 9)
            val store = store(hub)
            connection.state.value = ConnectionState.Online
            store.open()
            val gate = CompletableDeferred<Unit>()
            hub.gate = gate
            if (earlier) store.loadEarlierFeed("c", null) else store.load("c", whole = true)
            connection.state.value = ConnectionState.WaitingForNetwork
            hub.plans = mapOf("p" to TaskPlan("p", state = "dismissed"))
            hub.tray = tray("after", 1)
            val shown = mutableListOf<Boolean>()
            val watching = CoroutineScope(Dispatchers.Unconfined).launch { store.plans.collect { shown += it.getValue("p").isPendingStart } }
            hub.gate = null
            val asked = hub.asked.size
            gate.complete(Unit)
            assertTrue(hub.asked.size > asked)
            connection.state.value = ConnectionState.Online
            watching.cancel()
            assertEquals(listOf(true, false), shown.distinct())
            assertEquals(tray("after", 1), store.trays.value["c"])
        }
    }

    /** `filed_at` comes with no event and with no change to the card: only a read of the card itself tells. */
    @Test fun aDraftDealtWithWhileTheConnectionWasDownIsAskedAboutWhereverItIs() {
        // Older than what fits, from a manager without tail reads; also as one of two cards of the same time.
        for (twin in listOf(false, true)) {
            val rest = days(2..60, textChars = 900) + listOfNotNull(day(1).copy(id = "d0").takeIf { twin })
            val hub = Hub((listOf(draft(1)) + rest).sortedWith(compareBy({ time(it) }, { it.id })), tail = null, page = 7)
            val store = store(hub, chars = 10_000)
            store.open()
            assertEquals("d1", store.ids().first { it != "d0" })
            hub.cards = hub.cards.map { if (it.id == "d1") draft(1, "filed_at") else it }
            store.load("c")
            assertEquals(emptyList<String>(), store.feeds.value["c"].orEmpty().filter { it.kind == "message" && it.canSend }.map { it.id })
            assertTrue(store.feeds.value["c"].orEmpty().sumOf(::feedTextChars) <= 10_000)
        }
        // Asked for while the first read, which still has it open, is on its way.
        for (tail in listOf(null, 3)) {
            val hub = Hub(listOf(draft(1)) + days(2..10), tail).apply { gate = CompletableDeferred() }
            val store = store(hub)
            store.open()
            hub.cards = hub.cards.map { if (it.id == "d1") draft(1, "filed_at") else it }
            store.load("c")
            hub.gate?.complete(Unit)
            assertEquals(emptyList<String>(), store.feeds.value["c"].orEmpty().filter { it.kind == "message" && it.canSend }.map { it.id })
        }
    }

    /** A card an event brought says nothing about the ones before it: the next read goes on from the hub's own time. */
    @Test fun aCardAnEventBroughtDoesNotHideOnesMissedBeforeIt() = runBlocking {
        for (tail in listOf(null, 3)) {
            val hub = Hub(days(1..10), tail)
            val store = store(hub)
            store.open()
            hub.cards = days(1..12)
            connection.events.emit(AssistantFeedEvent("c", day(12)))
            store.load("c")
            assertEquals(listOf("d10", "d11", "d12"), store.ids().takeLast(3))
            assertEquals(if (tail == null) day(10).at else time(day(10)).plusSeconds(1).toString(), hub.asked.last())
        }
    }

    @Test fun theHubsTimeCountsOnlyOnceEveryPageOfItsRangeIsIn() {
        val hub = Hub(days(1..10), page = 2)
        val store = store(hub)
        store.open()
        hub.cards = days(1..15)
        val asked = hub.asked.size
        hub.refused = "2"
        store.load("c")
        assertEquals(listOf("d8", "d9", "d10"), store.ids())
        hub.refused = null
        store.load("c")
        assertEquals((8..15).map { "d$it" }, store.ids())
        store.load("c")
        val times = listOf(10, 10, 15).map { time(day(it)).plusSeconds(1).toString() }
        assertEquals(times, hub.asked.drop(asked))
    }

    /** The time of one manager's feed says nothing about another's. */
    @Test fun aConversationThatMovedToAnotherManagerIsReadAnew() {
        val hub = Hub(days(1..10))
        val store = store(hub)
        store.open()
        hub.owner = "other"
        store.load("c")
        assertEquals("tail", hub.asked[2])
        hub.gate = CompletableDeferred()
        store.load("c")
        hub.owner = "assistant"
        val asked = hub.asked.size
        hub.gate?.complete(Unit)
        assertEquals("tail", hub.asked[asked])
        assertEquals(listOf("d8", "d9", "d10"), store.ids())
    }

    /** At a start the feed is often there before the to-dos: that a task runs is not known yet as its card is weighed. */
    @Test fun aRunningTasksCardIsKeptThoughTheToDosComeLater() {
        for (tail in listOf(null, 3)) for (kind in listOf("task", "start_remedy")) {
            val cards = listOf(task(1, "running").copy(kind = kind), task(2, "finished")) + days(3..60, textChars = 900)
            val hub = Hub(cards, tail, page = 7).apply {
                todos = listOf(Todo(id = "running", title = "t"), Todo(id = "finished", title = "t", doneAt = day(4).at))
                todoGate = CompletableDeferred()
            }
            val store = store(hub, chars = 10_000)
            store.open()
            if (tail != null) assertEquals("d1", store.ids().first())
            hub.todoGate?.complete(Unit)
            store.reloadTodos()
            assertEquals(listOf("d1", "d51"), store.ids().take(2))
            store.load("c")
            assertEquals(listOf("d1", "d51"), store.ids().take(2))
            // It is over: now it goes like any other.
            hub.todos = hub.todos.map { it.copy(doneAt = day(5).at) }
            store.reloadTodos()
            store.load("c", whole = true)
            assertFalse("d1" in store.ids())
        }
    }

    /** The hub has a newer copy of every card held, and not all of them fit: the older copies must not stay on. */
    @Test fun cardsThatGrewStayWithinTheBudgetWhileTheyAreRead() {
        val before = (0 until 4_000).map { card("n$it", now.plusSeconds(it.toLong()), textChars = 900) }
        val after = before.map { card(it.id, time(it), textChars = 10_000) }
        val read = FeedPages(4_000_000, 10, OpenWork(true, emptySet(), emptySet(), emptySet()) { null }, before.mapTo(HashSet()) { it.id })
        for (page in after.chunked(500)) {
            read.add(FeedResponse(page))
            assertTrue("${read.chars}", read.chars <= 4_000_000)
            assertEquals(read.chars, read.items.sumOf(::feedTextChars))
        }
        assertEquals(before.map { it.id }.toSet(), read.outdated + read.items.map { it.id })

        val hub = Hub(before, tail = null)
        val store = store(hub)
        store.open()
        assertEquals(4_000, store.ids().size)
        hub.cards = after
        store.load("c", whole = true)
        assertEquals(after.takeLast(store.ids().size), store.feeds.value["c"])
        assertTrue(store.feeds.value["c"].orEmpty().sumOf(::feedTextChars) in 3_900_000..4_000_000)
    }

    /** Drafts alone can be over the budget too. The newest card stays, however large. */
    @Test fun openCardsAreBoundedTooOldestFirst() {
        fun large(n: Int) = draft(n).let { it.copy(body = JsonObject((it.body as JsonObject) + ("text" to JsonPrimitive("x".repeat(3_000))))) }
        for (tail in listOf(null, 3)) {
            val hub = Hub((1..8).map(::large) + day(9), tail, page = 2)
            val store = store(hub, chars = 10_000)
            store.open()
            assertEquals(listOf("d6", "d7", "d8", "d9"), store.ids())
            hub.cards = hub.cards + day(10, textChars = 20_000)
            store.load("c")
            assertEquals(listOf("d10"), store.ids())
        }
    }

    /** 207 days, a card each: the whole feed fits, although little room is left beside its latest cards. */
    @Test fun olderCardsComeAsLongAsThereIsRoomForThem() {
        val start = now.minusSeconds(208 * 86_400L)
        val cards = (1..207).map { card("n$it", start.plusSeconds(it * 86_400L), textChars = if (it <= 7) 0 else 17_700) }
        val store = store(Hub(cards, tail = 200))
        store.open()
        assertEquals(200, store.ids().size)
        store.loadEarlierFeed("c", null)
        assertEquals(cards, store.feeds.value["c"])
        // One card more than fits: the older ones that do not go, and are not asked for over and over.
        val full = Hub(cards.mapIndexed { n, card -> if (n == 3) card.copy(body = JsonPrimitive("x".repeat(500_000))) else card }, tail = 200)
        val other = store(full)
        other.open()
        repeat(3) { other.loadEarlierFeed("c", null) }
        assertEquals((5..207).map { "n$it" }, other.ids())
        assertEquals(3, full.asked.size)
    }

    /** The next older card may be larger than the room left: it does not take the place of what is still open further back. */
    @Test fun anOlderCardThatDoesNotFitLeavesTheOpenOnes() {
        val hub = Hub(listOf(draft(1)) + day(9, textChars = 9_500) + days(10..20, textChars = 100))
        val store = store(hub, chars = 10_000)
        store.open()
        store.loadEarlierFeed("c", null)
        assertEquals(listOf("d1") + (10..20).map { "d$it" }, store.ids())
    }

    /** Drafts of 10 million characters on 20 pages: each page is weighed, and what does not fit let go of, before the next is asked for. */
    @Test fun openCardsAreWeighedPageByPage() {
        val drafts = (0 until 2_000).map { n -> largeDraft("w$n", now.minusSeconds(200_000L - n)) }
        val latest = days(19..20)
        val read = FeedPages(4_000_000, 10, OpenWork(true, emptySet(), emptySet(), emptySet()) { null })
        read.addTail(FeedResponse(latest), 1)
        for (page in drafts.chunked(100)) {
            read.addTail(FeedResponse(pendingItems = page), 1)
            assertTrue("${read.chars}", read.chars <= 4_000_000)
        }
        assertEquals(2_000, read.pending.size)

        // Made as they are asked for, and seen here only by weak references.
        val alive = ArrayList<WeakReference<FeedItem>>()
        var most = 0
        val hub = object : TasksApi by Hub(latest) {
            override fun feedPages(conversation: String) = object : FeedPageReader {
                override val owner = "assistant"
                override suspend fun read(since: String?, cursor: String?) = FeedResponse(latest, watermark = now.toString(), nextCursor = "")
                override suspend fun tail(cursor: String?): FeedTail {
                    val page = cursor?.toInt() ?: 0
                    if (page > 10) {
                        System.gc()
                        most = maxOf(most, alive.count { it.get() != null })
                    }
                    val open = drafts(page)
                    open.mapTo(alive) { WeakReference(it) }
                    return FeedTail(FeedResponse(if (page == 0) latest else emptyList(), watermark = now.toString(), pendingItems = open,
                        pendingCursor = if (page < 19) "${page + 1}" else ""), day(19).at)
                }

                private fun drafts(page: Int) = (0 until 100).map { n -> largeDraft("w${page * 100 + n}", now.minusSeconds(200_000L - page * 100 - n)) }
            }
        }
        val store = store(hub)
        store.open()
        val held = store.feeds.value.getValue("c")
        assertTrue("${held.sumOf(::feedTextChars)}", held.sumOf(::feedTextChars) in 3_900_000..4_000_000)
        assertEquals("w1999", held.last { it.kind == "message" }.id)
        // What fits, and no more than the pages just read beside it.
        assertTrue("$most drafts of 5,000 characters", most in 700..1_000)
    }

    /** A page the hub could not work the task cards out for says nothing of those on others. */
    @Test fun taskCardsOfAnyTailPageAreKept() {
        val hub = object : TasksApi by Hub(days(1..3)) {
            override fun feedPages(conversation: String) = object : FeedPageReader {
                override suspend fun read(since: String?, cursor: String?) = FeedResponse(nextCursor = "")
                override suspend fun tail(cursor: String?) = FeedTail(when (cursor) {
                    null -> FeedResponse(days(1..3), watermark = now.toString(), pendingCursor = "two")
                    "two" -> FeedResponse(pendingCursor = "three", taskCards = listOf(AssistantTaskCard("p2")))
                    else -> FeedResponse(pendingCursor = "")
                }, null)
            }
        }
        val store = store(hub)
        store.open()
        assertEquals(listOf("p2"), store.taskCards.value["c"]?.map { it.id })
    }

    /** What another manager had said of a conversation is not part of it any more, however old or open it is. */
    @Test fun aConversationThatMovedHoldsNothingOfTheManagerBefore() = runBlocking {
        for (tail in listOf(null, 3)) {
            val plan = day(9).copy(kind = "plan", ref = "p")
            val hub = Hub(listOf(plan, draft(10), day(11)), tail).apply { plans = mapOf("p" to TaskPlan("p", "c", state = "open")) }
            hub.tray = tray("before", 9)
            val store = store(hub)
            store.open()
            assertEquals(listOf("d9", "d10", "d11"), store.ids())
            hub.owner = "other"
            hub.cards = listOf(day(12))
            hub.plans = emptyMap()
            hub.tray = null
            // Until that one answers there is nothing else to show; a failed answer says nothing.
            hub.fail = true
            store.load("c")
            assertEquals(listOf("d9", "d10", "d11"), store.ids())
            hub.fail = false
            // An event of the new one tells, without anything else asking.
            hub.gate = CompletableDeferred()
            connection.events.emit(AssistantFeedEvent("c", day(12)))
            assertEquals(1, hub.waiting)
            connection.events.emit(AssistantFeedEvent("c", day(13)))
            hub.gate?.complete(Unit)
            assertEquals(listOf("d12", "d13"), store.ids())
            assertEquals(emptySet<String>(), store.plans.value.keys)
            assertEquals(null, store.trays.value["c"])
        }
    }

    /** The other manager may have the same cards, by the same ids: they are its own copies then. */
    @Test fun aConversationThatMovedWithItsCardsShowsTheNewManagersCopies() {
        val hub = Hub(listOf(draft(9), day(10)))
        val store = store(hub)
        store.open()
        hub.owner = "other"
        hub.cards = listOf(draft(9, "sent_at"), day(10))
        hub.plans = mapOf("p" to TaskPlan("p", "c", state = "open"))
        store.load("c")
        assertEquals(listOf("d9", "d10"), store.ids())
        assertFalse(store.feeds.value.getValue("c").first().canSend)
        assertEquals(setOf("p"), store.plans.value.keys)
    }

    /** Two conversations tell of one plan, and their answers overtake each other. */
    @Test fun anAnswerForOneConversationDoesNotOpenAPlanAnotherSaysIsSettled() {
        fun plan(state: String) = mapOf("p" to TaskPlan("p", "c", state = state))
        for (first in listOf("main", "c")) {
            val hubs = listOf("main", "c").associateWith { Hub(listOf(day(2).copy(kind = "plan", ref = "p")), tail = null) }
            val api = object : TasksApi by hubs.getValue("c") {
                override fun feedPages(conversation: String) = hubs.getValue(conversation).feedPages(conversation)
            }
            val store = store(api)
            val (early, late) = hubs.getValue(first) to hubs.getValue(if (first == "main") "c" else "main")
            early.plans = plan("open")
            early.gate = CompletableDeferred()
            store.load(first)
            assertEquals(1, early.waiting)
            late.plans = plan("dismissed")
            store.load(if (first == "main") "c" else "main")
            assertEquals("dismissed", store.plans.value["p"]?.state)
            early.gate?.complete(Unit)
            assertEquals("dismissed", store.plans.value["p"]?.state)
            // Asked for first and worked out last: a settled plan counts whenever it comes.
            val other = store(api)
            hubs.values.forEach { it.plans = plan("dismissed") }
            early.gate = CompletableDeferred()
            other.load(first)
            late.plans = plan("open")
            other.load(if (first == "main") "c" else "main")
            assertEquals("open", other.plans.value["p"]?.state)
            early.gate?.complete(Unit)
            assertEquals("dismissed", other.plans.value["p"]?.state)
        }
    }

    /** The main conversation names every open plan of its manager: none is something else than not saying. */
    @Test fun aPlanTheHubNoLongerNamesIsNotOpenAnyMore() {
        fun decode(raw: String) = JsonCodec.decodeFromString(FeedResponse.streamingSerializer(), raw)
        val tail = decode("""{"items":[],"pending_plan_ids":["p"],"plans":{"p":{"id":"p","conversation":"side","state":"open"}},"watermark":"2026-11-11T10:00:00Z"}""")
        val none = decode("""{"items":[],"plans":{},"pending_plan_ids":[]}""")
        val unsaid = decode("""{"items":[],"plans":{}}""")
        assertEquals(emptyList<String>(), none.pendingPlanIds)
        assertEquals(null, unsaid.pendingPlanIds)
        for ((range, expected) in listOf(none to emptySet(), unsaid to setOf("p"))) {
            var answer = unsaid
            var gate: CompletableDeferred<Unit>? = null
            val hub = object : TasksApi by Hub(emptyList()) {
                override fun feedPages(conversation: String) = object : FeedPageReader {
                    override val owner = if (conversation == "elsewhere") "other" else "assistant"
                    override suspend fun tail(cursor: String?) = FeedTail(if (conversation == "c") tail else unsaid.copy(watermark = tail.watermark), null)
                    override suspend fun read(since: String?, cursor: String?): FeedResponse {
                        if (conversation == "c") return answer
                        val state = tail.plans.getValue("p")
                        gate?.await()
                        return if (conversation == "side") tail else tail.copy(plans = mapOf("theirs" to state.copy(id = "theirs", conversation = "elsewhere")))
                    }
                }
            }
            // Within one read the range is the later answer.
            answer = range
            val fresh = store(hub)
            fresh.open()
            assertEquals(expected, fresh.plans.value.keys)
            // And in a later one. What another manager said is not this one's to take back.
            answer = unsaid
            val store = store(hub)
            store.load("elsewhere")
            store.open()
            assertEquals(setOf("theirs", "p"), store.plans.value.keys)
            gate = CompletableDeferred()
            store.load("side") // on its way with the plan still open
            answer = range
            store.load("c")
            assertEquals(expected + "theirs", store.plans.value.keys)
            gate.complete(Unit)
            assertEquals(expected + "theirs", store.plans.value.keys)
        }
    }

    /**
     * Main's `pending_plan_ids` excludes visibility-filtered spaces such as Health (`pending_plans.go`), so a same-manager
     * Main read must not prune Health's open plans or break its live pending signal (`activePendingSignals`).
     */
    @Test fun mainPendingPlanPruningPreservesHealthPlansAndPrunesCoveredOnes() = runBlocking {
        for (manager in listOf("assistant", null)) {
            val healthPlan = TaskPlan("hp", "health", state = "open")
            val mainPlan = TaskPlan("mp", "main", state = "open")
            val sidePlan = TaskPlan("sp", "side", state = "open")
            val healthWsPlan = TaskPlan("health-ws", "health", state = "open")
            val mainWsPlan = TaskPlan("main-ws", "main", state = "open")
            var mainPending = listOf("mp", "sp")
            var mainPlans: Map<String, TaskPlan> = mapOf("mp" to mainPlan, "sp" to sidePlan)
            var healthPlans: Map<String, TaskPlan> = mapOf("hp" to healthPlan)
            val hub = object : TasksApi by Hub(emptyList()) {
                override fun feedPages(conversation: String) = object : FeedPageReader {
                    override val owner = manager
                    override suspend fun tail(cursor: String?) = FeedTail(
                        when (conversation) {
                            "main" -> FeedResponse(plans = mainPlans, pendingPlanIds = mainPending, watermark = now.toString())
                            "health" -> FeedResponse(plans = healthPlans, watermark = now.toString())
                            else -> FeedResponse(watermark = now.toString())
                        },
                        oldest = null,
                    )
                    override suspend fun read(since: String?, cursor: String?) = when (conversation) {
                        "main" -> FeedResponse(plans = mainPlans, pendingPlanIds = mainPending, watermark = now.toString())
                        "health" -> FeedResponse(plans = healthPlans, watermark = now.toString())
                        else -> FeedResponse(watermark = now.toString())
                    }
                }
            }
            val store = store(hub)
            // 1. Health feed loads its still-open plan (no pending_plan_ids on non-Main feeds).
            store.load("health")
            assertEquals(setOf("hp"), store.plans.value.keys)
            assertEquals(setOf("hp"), activePendingSignals("health", emptyList(), store.plans.value).activePlanIds)
            // 2. Same-manager Main read excludes Health from pending_plan_ids: Health plan stays live.
            store.load("main")
            assertEquals(setOf("hp", "mp", "sp"), store.plans.value.keys)
            assertEquals(setOf("hp"), activePendingSignals("health", emptyList(), store.plans.value).activePlanIds)
            // 3. WS delivers a Health plan and a Main plan; a later Main read with empty pending_plan_ids prunes Main's
            //    own plans and previously Main-indexed plans, while preserving both Health plans.
            connection.events.emit(TaskPlanEvent(healthWsPlan))
            connection.events.emit(TaskPlanEvent(mainWsPlan))
            assertEquals(setOf("hp", "mp", "sp", "health-ws", "main-ws"), store.plans.value.keys)
            mainPending = emptyList()
            mainPlans = emptyMap()
            store.load("main")
            assertEquals(setOf("hp", "health-ws"), store.plans.value.keys)
            assertEquals(setOf("hp", "health-ws"), activePendingSignals("health", emptyList(), store.plans.value).activePlanIds)
            // 4. Health's own tail read settles Health plans once they are no longer open.
            healthPlans = emptyMap()
            store.load("health", whole = true)
            assertEquals(emptySet<String>(), store.plans.value.keys)
            assertEquals(emptySet<String>(), activePendingSignals("health", emptyList(), store.plans.value).activePlanIds)
        }
    }

    /**
     * A side conversation with an empty initial space can later be reclassified to Health (`conversation_spaces.go:38-42`).
     * Once reclassified, Main's `pending_plan_ids` drops its plan while Health keeps it open. Neither a stale Main index
     * entry nor a late Main refresh may prune the still-open Health plan — whether Health's own feed/plan update arrived
     * first or the space reclassification arrived via session updates before Health's feed was re-read.
     */
    @Test fun staleMainIndexDoesNotPrunePlanReclassifiedToHealth() = runBlocking {
        fun decode(raw: String) = JsonCodec.decodeFromString(FeedResponse.streamingSerializer(), raw)
        val initialMain = decode(
            """{"items":[],"pending_plan_ids":["sp","plain","domain"],"plans":{""" +
                """"sp":{"id":"sp","conversation":"side","state":"open"},""" +
                """"plain":{"id":"plain","conversation":"ordinary","state":"open"},""" +
                """"domain":{"id":"domain","conversation":"trip","state":"open","space":"travel"}},""" +
                """"watermark":"$now"}""",
        )
        val emptyMain = decode("""{"items":[],"plans":{},"pending_plan_ids":[],"watermark":"$now"}""")
        val reclassifiedSide = decode(
            """{"items":[],"plans":{"sp":{"id":"sp","conversation":"side","state":"open","space":"health"}},"watermark":"$now"}""",
        )
        val emptySide = decode("""{"items":[],"plans":{},"watermark":"$now"}""")
        val reclassifiedEvent = ServerEvent.decode(
            """{"type":"task_plan","plan":{"id":"sp","conversation":"side","state":"open","space":"health"}}""",
        ) as TaskPlanEvent
        val reclassifiedFeedEvent = ServerEvent.decode(
            """{"type":"assistant_feed","conversation":"side","item":{"id":"f-sp","conversation":"side",""" +
                """"at":"$now","kind":"plan","ref":"sp","body":{"plan":{"id":"sp","conversation":"side",""" +
                """"state":"open","space":"health"}}}}""",
        ) as AssistantFeedEvent
        val modes = listOf("health_feed", "plan_event", "feed_event", "session_row", "sessions_event", "sessions_flow")
        for (manager in listOf("assistant", null)) for (mode in modes) {
            var mainResponse = initialMain
            var sideResponse = reclassifiedSide
            var mainGate: CompletableDeferred<Unit>? = null
            val hub = object : TasksApi by Hub(emptyList()) {
                override fun feedPages(conversation: String) = object : FeedPageReader {
                    override val owner = manager
                    override suspend fun tail(cursor: String?) = FeedTail(
                        when (conversation) {
                            "main" -> {
                                mainGate?.await()
                                mainResponse
                            }
                            "side" -> sideResponse
                            else -> FeedResponse(watermark = now.toString())
                        },
                        oldest = null,
                    )
                    override suspend fun read(since: String?, cursor: String?) = when (conversation) {
                        "main" -> mainResponse
                        "side" -> sideResponse
                        else -> FeedResponse(watermark = now.toString())
                    }
                }
            }
            val liveSessions = MutableStateFlow<List<Session>>(emptyList())
            val store = TasksStore(
                hub,
                connection,
                CoroutineScope(Dispatchers.Unconfined),
                clock = Clock.fixed(now, ZoneOffset.UTC),
                sessions = if (mode == "sessions_flow") liveSessions else null,
            )
            // 1. Before reclassification, Main's pending_plan_ids indexes "sp", "plain", and domain-space "domain".
            store.load("main")
            assertEquals("$manager/$mode", setOf("sp", "plain", "domain"), store.plans.value.keys)
            // 2. "side" is reclassified to Health and observed through one of the six paths.
            when (mode) {
                "health_feed" -> store.load("side")
                "plan_event" -> connection.events.emit(reclassifiedEvent)
                "feed_event" -> connection.events.emit(reclassifiedFeedEvent)
                "session_row" -> connection.events.emit(SessionRowEvent(Session("m1", "side", space = "health")))
                "sessions_event" -> connection.events.emit(SessionsEvent("m1", listOf(Session("m1", "side", space = "health"))))
                "sessions_flow" -> liveSessions.value = listOf(Session("m1", "side", space = "health"))
            }
            // 2b. A late pre-reclassification Main response carrying "sp" must not re-poison Main's index.
            val gate = CompletableDeferred<Unit>()
            mainGate = gate
            store.load("main", whole = true)
            mainGate = null
            gate.complete(Unit)
            // 3. Main refreshes without "sp" (excluded as Health), "plain", or "domain": non-Health plans prune, "sp" survives.
            mainResponse = emptyMain
            store.load("main")
            assertEquals("$manager/$mode", setOf("sp"), store.plans.value.keys)
            assertEquals("$manager/$mode", setOf("sp"), activePendingSignals("side", emptyList(), store.plans.value).activePlanIds)
            // 4. Health's own tail read still settles "sp" once it is no longer open.
            sideResponse = emptySide
            store.load("side", whole = true)
            assertEquals("$manager/$mode", emptySet<String>(), store.plans.value.keys)
            assertEquals("$manager/$mode", emptySet<String>(), activePendingSignals("side", emptyList(), store.plans.value).activePlanIds)
        }
    }

    /** The to-dos were read once, and are asked for again as the feed is read: only that answer tells of the new task. */
    @Test fun aRunningTasksCardIsKeptThoughTheToDosReadBeforeDoNotHaveIt() {
        for (tail in listOf(null, 3)) for (kind in listOf("task", "start_remedy")) for (asked in listOf(true, false)) {
            val cards = listOf(task(1, "running").copy(kind = kind)) + days(2..20, textChars = 900)
            val hub = Hub(cards, tail, page = 7)
            val store = store(hub, chars = 10_000)
            store.reloadTodos()
            assertTrue(store.todosReady.value)
            hub.todos = listOf(Todo(id = "running", title = "t"))
            hub.todoGate = CompletableDeferred()
            if (asked) store.reloadTodos()
            store.open()
            hub.todoGate?.complete(Unit)
            val expected = listOf("d1", if (tail == null) "d11" else "d18")
            assertEquals(expected, store.ids().take(2))
            store.load("c")
            assertEquals(expected, store.ids().take(2))
        }
    }

    /** The newest card was large and is not any more: the older ones that did not fit do now. */
    @Test fun olderCardsComeOnceThereIsRoomForThem() = runBlocking {
        for (event in listOf(false, true)) {
            val before = (-186..20).map { day(it, textChars = if (it < -179) 900 else 19_900) }
            val hub = Hub(before, tail = 200)
            val store = store(hub)
            store.open()
            store.loadEarlierFeed("c", null)
            assertEquals(204, store.ids().size)
            val asked = hub.asked.size
            store.loadEarlierFeed("c", null)
            assertEquals(asked, hub.asked.size)
            val small = day(20, textChars = 100)
            hub.cards = before.dropLast(1) + small
            if (event) connection.events.emit(AssistantFeedEvent("c", small)) else store.load("c")
            assertEquals(hub.cards, store.feeds.value["c"])
            assertTrue(store.feeds.value.getValue("c").sumOf(::feedTextChars) <= 4_000_000)
        }
    }

    /** The time of a hub's answer counts over the connection it came by: another one may reach a hub that has other cards. */
    @Test fun aNewConnectionDoesNotGoOnFromTheTimeOfTheOneBefore() {
        val hub = Hub(days(1..10))
        val store = store(hub)
        connection.state.value = ConnectionState.Online
        store.open()
        store.loadEarlierFeed("c", null)
        connection.state.value = ConnectionState.WaitingForNetwork
        val other = Hub(days(1..10) + day(10).copy(id = "replacement"))
        hub.replacedBy = other
        connection.state.value = ConnectionState.Online
        assertEquals(listOf<String?>("tail", before(9)), other.asked)
        // What was held from before the new range goes on from it.
        assertEquals((1..10).map { "d$it" } + "replacement", store.ids())
        store.load("c")
        assertEquals(time(day(10)).plusSeconds(1).toString(), other.asked.last())
    }

    /** The page calls this on the thread it draws with, however many cards there are. */
    @Test fun askingForAReadLooksAtNoCards() {
        val hub = Hub((0 until 30_000).map { card("n$it", now.minusSeconds(40_000L - it)) } + draft(21), tail = null)
        val later = StandardTestDispatcher()
        val store = TasksStore(hub, connection, CoroutineScope(later), clock = Clock.fixed(now, ZoneOffset.UTC))
        store.open()
        later.scheduler.advanceUntilIdle()
        val asked = hub.asked.size
        val threads = ManagementFactory.getThreadMXBean() as com.sun.management.ThreadMXBean
        val id = Thread.currentThread().id
        repeat(50) { store.load("c"); later.scheduler.advanceUntilIdle() } // classes loaded
        val from = hub.asked.size
        val before = threads.getThreadAllocatedBytes(id)
        store.load("c")
        val allocated = threads.getThreadAllocatedBytes(id) - before
        assertEquals(from, hub.asked.size)
        assertTrue(asked > 0)
        // One pass over the cards before the draft copies them: 120,000 bytes.
        assertTrue("$allocated bytes", allocated < 20_000)
    }

    /** 58 pages of 500 cards, as one busy conversation had: the pages add up to far more than what is ever held. */
    @Test fun aFeedOfManyPagesIsNeverHeldWhole() {
        var kept = 0
        val read = FeedPages(maxChars = 1_000_000, maxPlans = 10, OpenWork(true, emptySet(), emptySet(), emptySet()) { null })
        var total = 0L
        for (page in 0 until 58) {
            val cards = (0 until 500).map { card("p$page-$it", now.plusSeconds(page * 500L + it), textChars = 900) }
            total += cards.sumOf(::feedTextChars)
            read.add(FeedResponse(cards, plans = mapOf("p$page" to TaskPlan("p$page", state = "started"))))
            kept = maxOf(kept, read.items.size)
        }
        assertTrue(total > 25_000_000)
        assertTrue("$kept cards", kept < 1_100)
        assertEquals("p57-499", read.items.last().id)
        assertEquals(time(read.items.first()), read.cut?.plusSeconds(1))
        assertEquals(10, read.plans.size)
    }

    @Test fun aCardsTextIsCountedWithoutWritingItsJson() {
        val part = JsonObject((0 until 200).associate { "key$it" to JsonPrimitive("v".repeat(1_000)) })
        val body = JsonObject(mapOf("parts" to JsonArray(List(20) { part }), "n" to JsonPrimitive(7), "none" to JsonNull))
        val item = FeedItem("i", "c", now.toString(), "note", ref = "ref", body = body)
        val exact = 64L + 3 + body.toString().length
        repeat(50) { feedTextChars(item) } // classes loaded, code compiled
        val threads = ManagementFactory.getThreadMXBean() as com.sun.management.ThreadMXBean
        val id = Thread.currentThread().id
        val before = threads.getThreadAllocatedBytes(id)
        val counted = feedTextChars(item)
        val allocated = threads.getThreadAllocatedBytes(id) - before
        assertTrue("$counted for $exact", counted in exact..exact + 200)
        // Its JSON is four million characters.
        assertTrue("$allocated bytes", allocated < 500_000)
    }

    @Test fun aSmallCardCostsAboutItsJson() {
        for (body in listOf<JsonElement?>(null, buildJsonObject { put("a", "b"); put("n", 12) }, JsonObject(emptyMap()))) {
            val exact = 64L + (body?.toString()?.length ?: 0)
            val counted = feedTextChars(FeedItem("i", "c", body = body))
            assertTrue("$counted for $exact", counted in exact..exact + 2)
        }
    }

    private companion object {
        val now: Instant = Instant.parse("2026-11-20T12:00:00Z")
        fun after(cards: List<FeedItem>): Instant = (cards.maxOfOrNull(::time) ?: now).plusSeconds(1)
        fun time(item: FeedItem): Instant = Instant.parse(item.at)
        fun card(id: String, at: Instant, textChars: Int = 0) = FeedItem(id, "c", at.toString(), "note",
            body = buildJsonObject { if (textChars > 0) put("text", "x".repeat(textChars)) })
        /** The card of a day, the twentieth the last before [now]. */
        fun day(n: Int, textChars: Int = 0) = card("d$n", now.plusSeconds((n - 21) * 86_400L), textChars)
        fun days(range: IntRange, textChars: Int = 0) = range.map { day(it, textChars) }
        fun before(n: Int) = time(day(n)).minusMillis(1).toString()
        fun draft(n: Int, field: String? = null) = day(n).copy(kind = "message", ref = "example:$n", body = buildJsonObject {
            put("draft", "Reply")
            if (field != null) put(field, now.toString())
        })
        fun tray(epoch: String, rev: Int) = ConversationTray(epoch = ConversationTrayEpoch(epoch), rev = rev)
        fun largeDraft(id: String, at: Instant) = FeedItem(id, "c", at.toString(), "message", "example:$id",
            body = buildJsonObject { put("draft", "x".repeat(5_000)) })
        fun task(n: Int, id: String) = day(n).copy(kind = "task", ref = id)
    }
}
