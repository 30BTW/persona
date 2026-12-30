package persona.core.domain.tasks

import java.time.Clock
import java.time.Instant
import java.time.ZoneId
import java.time.ZoneOffset
import kotlin.random.Random
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineExceptionHandler
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AssistantFeedEvent
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskPlanEvent
import persona.core.contracts.Todo
import persona.core.contracts.TodosEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.FeedPageReader
import persona.core.contracts.api.FeedTail
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi

/**
 * The feed's reads against a model of the hub, over fixed random sequences of what can happen in any order: cards written
 * and changed at either end, answers that take their time or fail, a connection that comes and goes with the events sent
 * meanwhile lost, a page that is opened, scrolled back, refreshed and closed, a conversation that moves to another manager,
 * and the main conversation, which tells of the same plans. [Hub] is the specification: it answers as docs/protocol/protocol.md
 * says and knows nothing of [TasksStore].
 *
 * After every step one read of a conversation at most is on its way, no more is held than the budget, and nothing that was seen as settled
 * waits for the user again. Once all is quiet the conversation holds what the hub has.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class FeedModelTest {
    @Test fun aManagerWithTailReads() = run((0 until 600) + FOUND, tail = true)

    @Test fun aManagerWithoutThem() = run((1_000 until 1_600) + FOUND, tail = false)

    private fun run(seeds: List<Int>, tail: Boolean) {
        var over = 0
        var roomForOpen = 0
        for (seed in seeds) {
            val world = World(seed, tail)
            try {
                repeat(STEPS) { world.step() }
                world.settle()
            } catch (failure: Throwable) {
                throw AssertionError("seed $seed: ${failure.message}\n${world.log.joinToString("\n")}", failure)
            }
            if (world.overBudget) over++
            if (world.overBudget && !world.crowded) roomForOpen++
        }
        // What fits, what does not, and what does not but for the open cards: each has been gone through.
        assertTrue("$over", over in seeds.size / 5..seeds.size * 4 / 5)
        assertTrue("$roomForOpen", roomForOpen > seeds.size / 20)
    }

    /** The hub's side: its cards, when each was written, and the answers it gives. */
    private class Hub(private val tail: Boolean, private val page: Int, private val tailSize: Int, private val pendingPage: Int) : TasksApi {
        class Card(val item: FeedItem, val written: Instant, val filed: Boolean = false)

        val cards = LinkedHashMap<String, Card>()
        val plans = HashMap<String, Pair<TaskPlan, Instant>>()
        val tasks = LinkedHashMap<String, Boolean>()
        var clock: Instant = START
        /** Answers worked out and still on their way, each with its conversation. */
        val onTheirWay = ArrayList<Pair<String, CompletableDeferred<Unit>>>()
        val todosOnTheirWay = ArrayDeque<CompletableDeferred<Unit>>()
        /** Whose the conversation is. */
        var owner = "assistant"

        fun shown(card: Card): FeedItem = if (!card.filed) card.item else
            card.item.copy(body = JsonObject((card.item.body as JsonObject) + buildJsonObject { put("filed_at", START.toString()) }))

        fun all(): List<Card> = cards.values.sortedWith(compareBy({ Instant.parse(it.item.at) }, { it.item.id }))

        private fun plansOf(items: List<FeedItem>) = items.mapNotNull { plans[it.ref]?.first }.associateBy { it.id }

        /** The main conversation has no cards of its own here, and names every open plan. */
        private fun mainPage(tail: Boolean, continued: Boolean = false): FeedResponse {
            val open = plans.values.map { it.first }.filter { it.isPendingStart }.associateBy { it.id }
            return FeedResponse(plans = if (continued) emptyMap() else open, pendingPlanIds = open.keys.toList().takeUnless { continued },
                watermark = clock.toString().takeIf { tail })
        }

        override fun feedPages(conversation: String) = if (conversation == "main") object : FeedPageReader {
            override val owner = "assistant"
            override suspend fun read(since: String?, cursor: String?) =
                arrive("main", mainPage(tail && since != null).copy(nextCursor = ""))
            override suspend fun tail(cursor: String?) = if (tail) arrive("main", FeedTail(mainPage(tail = true), null)) else null
        } else object : FeedPageReader {
            override val owner = this@Hub.owner
            private var waiting = emptyList<FeedItem>()
            private var range = emptyList<FeedItem>()

            override suspend fun read(since: String?, cursor: String?): FeedResponse {
                var watermark: String? = null
                if (cursor == null) {
                    val from = since?.let(Instant::parse) ?: Instant.MIN
                    range = all().filter {
                        maxOf(Instant.parse(it.item.at), it.written, plans[it.item.ref]?.second ?: Instant.MIN) > from
                    }.map { it.item }
                    watermark = clock.toString().takeIf { tail && since != null }
                }
                // Later pages go on through the same cards, each as it is by then.
                val next = (cursor?.toInt() ?: 0) + page
                val items = range.drop(next - page).take(page).mapNotNull { cards[it.id]?.let(::shown) }
                val answer = FeedResponse(items, plans = plansOf(items), watermark = watermark, nextCursor = if (next < range.size) "$next" else "")
                return arrive("c", answer)
            }

            override suspend fun tail(cursor: String?): FeedTail? {
                if (!tail) return null
                val next = (cursor?.toInt() ?: 0) + pendingPage
                if (cursor != null) {
                    val more = waiting.drop(next - pendingPage).take(pendingPage).mapNotNull { cards[it.id]?.let(::shown) }.filter(::waits)
                    return arrive("c", FeedTail(FeedResponse(plans = plansOf(more), pendingItems = more, pendingCursor = if (next < waiting.size) "$next" else ""), null))
                }
                val timeline = all().filter { it.item.kind != "receipt" }
                val latest = timeline.takeLast(tailSize)
                val items = latest.map(::shown)
                waiting = all().filter { it !in latest && waits(it.item) }.map { it.item }
                val pending = waiting.take(pendingPage).map { shown(cards.getValue(it.id)) }
                return arrive("c", FeedTail(FeedResponse(items, plans = plansOf(items + pending), watermark = clock.toString(), pendingItems = pending,
                    pendingCursor = if (next < waiting.size) "$next" else ""),
                    items.firstOrNull()?.at.takeIf { latest.size < timeline.size }))
            }
        }

        /** As the hub keeps it: a draft that was filed is worked out only when it is read. */
        fun waits(item: FeedItem) = when (item.kind) {
            "message" -> item.sent == null && item.dismissedAt == null
            "plan" -> plans[item.ref]?.first?.isPendingStart == true
            "task", "receipt" -> tasks[item.ref] == false
            else -> false
        }

        private suspend fun <T> arrive(conversation: String, answer: T): T {
            val gate = CompletableDeferred<Unit>()
            onTheirWay += conversation to gate
            assertEquals("reads on their way", 1, onTheirWay.count { it.first == conversation })
            gate.await()
            return answer
        }

        override suspend fun todos(): List<Todo> {
            val answer = tasks.map { (id, done) -> Todo(id = id, title = id, doneAt = clock.toString().takeIf { done }) }
            CompletableDeferred<Unit>().also { todosOnTheirWay += it }.await()
            return answer
        }

        override suspend fun feed(conversation: String, since: String?): FeedResponse = error("unused")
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
        override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 1_000)
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    private class World(seed: Int, tail: Boolean) {
        private val random = Random(seed)
        private val hub = Hub(tail, page = random.nextInt(3, 9), tailSize = random.nextInt(1, 7), pendingPage = random.nextInt(1, 5))
        private val connection = Connection()
        private val dispatcher = StandardTestDispatcher()
        private var uncaught: Throwable? = null
        private val budget = if (random.nextBoolean()) 100_000L else random.nextLong(2_000, 9_000)
        private val clock = object : Clock() {
            override fun getZone(): ZoneId = ZoneOffset.UTC
            override fun withZone(zone: ZoneId): Clock = this
            override fun instant(): Instant = hub.clock
        }
        private val store = TasksStore(hub, connection,
            CoroutineScope(dispatcher + CoroutineExceptionHandler { _, error -> uncaught = error }), clock = clock, maxFeedTextChars = budget,
            maxInactiveFeeds = 1)
        private var ids = 0
        private var open = false
        private val settledCards = HashSet<String>()
        private val settledPlans = HashSet<String>()
        val log = ArrayList<String>()
        var crowded = false
            private set

        val overBudget: Boolean get() = hub.cards.values.sumOf { feedTextChars(hub.shown(it)) } > budget

        init {
            repeat(random.nextInt(0, 40)) { write() }
            connection.state.value = ConnectionState.Online
            open()
        }

        fun step() {
            hub.clock = hub.clock.plusSeconds(random.nextLong(1, 40_000))
            when (random.nextInt(100)) {
                in 0..14 -> write()
                in 15..24 -> settleDraft()
                in 25..32 -> settlePlan()
                in 33..38 -> settleTask()
                in 39..60 -> answer()
                in 61..64 -> answer(fail = true)
                in 65..68 -> connect(connection.state.value != ConnectionState.Online)
                69 -> if (random.nextInt(4) == 0) move()
                in 70..74 -> note("load") { store.load("c") }
                in 75..77 -> note("load main") { store.load("main") }
                in 78..80 -> note("load whole") { store.load("c", whole = true) }
                in 81..83 -> resize()
                in 84..88 -> {
                    val through = hub.all().randomOrNull(random)?.item?.at?.takeIf { random.nextInt(4) > 0 }
                    note("earlier $through") { store.loadEarlierFeed("c", through?.let(Instant::parse)) }
                }
                in 89..90 -> if (open) note("close") { store.releaseConversation("c"); open = false }
                in 91..94 -> if (!open) open()
                in 95..96 -> hub.todosOnTheirWay.removeFirstOrNull()?.let { note("to-dos") { it.complete(Unit) } }
                // A closed conversation is forgotten once another was used after it.
                in 97..98 -> note("elsewhere") { tell(AssistantFeedEvent("other", FeedItem("o${ids++}", "other", hub.clock.toString(), "note"))) }
                else -> Unit
            }
            // Not always: what was asked for may still be waiting for its turn when the next thing happens.
            if (random.nextInt(4) > 0) run()
        }

        private fun note(what: String, act: () -> Unit) {
            log += what
            act()
        }

        private fun open() = note("open") {
            store.retainConversation("c")
            store.load("c")
            open = true
        }

        private fun connect(online: Boolean) = note(if (online) "online" else "offline") {
            // Everything sent before has arrived or is lost with the connection.
            run()
            connection.state.value = if (online) ConnectionState.Online else ConnectionState.WaitingForNetwork
            run()
        }

        /** Sends an event, in the order of what it is about; it is lost while there is no connection. */
        private fun tell(event: ServerEvent) {
            if (connection.state.value != ConnectionState.Online) return
            run()
            check(connection.events.tryEmit(event))
            run()
        }

        private fun put(item: FeedItem, filed: Boolean = false) {
            hub.cards[item.id] = Hub.Card(item, hub.clock, filed)
            log += "write ${item.id} ${item.kind} at ${item.at} ${feedTextChars(item)}"
            tell(AssistantFeedEvent("c", item))
        }

        private fun write() {
            hub.clock = hub.clock.plusSeconds(random.nextLong(1, 40_000))
            val id = "n${ids++}"
            val text = "x".repeat(random.nextInt(0, 900))
            // Now and then two cards of the same time.
            val at = hub.all().lastOrNull()?.item?.at?.takeIf { random.nextInt(8) == 0 } ?: hub.clock.toString()
            fun card(kind: String, ref: String? = null) = FeedItem(id, "c", at, kind, ref, body = buildJsonObject { put("text", text) })
            when (random.nextInt(10)) {
                in 0..4 -> put(card("note"))
                in 5..6 -> put(FeedItem(id, "c", at, "message", "example:$id", body = buildJsonObject { put("draft", text) }))
                7 -> {
                    hub.plans["p$id"] = TaskPlan("p$id", "c", state = "open") to hub.clock
                    put(card("plan", "p$id"))
                    tell(TaskPlanEvent(hub.plans.getValue("p$id").first))
                }
                8 -> {
                    hub.tasks["t$id"] = false
                    put(card("task", "t$id"))
                    tell(TodosEvent())
                }
                else -> put(card("receipt", hub.tasks.keys.randomOrNull(random)))
            }
        }

        /** Another manager has the conversation now, and not every card of it. */
        private fun move() = note("move") {
            hub.owner = "manager ${hub.clock}"
            for (item in hub.cards.values.map { it.item }) if (random.nextInt(3) == 0) {
                hub.cards.remove(item.id)
                if (item.kind == "plan") hub.plans.remove(item.ref)
            }
        }

        /** One of the cards the page has: an event of an older one shows that one alone, before the ones held without a hole. */
        private fun resize() {
            val shown = held().mapTo(HashSet()) { it.id }
            val item = hub.cards.values.map { it.item }.filter { it.kind == "note" && it.id in shown }.randomOrNull(random) ?: return
            put(item.copy(body = buildJsonObject { put("text", "x".repeat(random.nextInt(0, 900))) }))
        }

        private fun settleDraft() {
            val card = hub.cards.values.filter { it.item.kind == "message" && !it.filed && hub.waits(it.item) }.randomOrNull(random) ?: return
            val item = card.item
            when (val field = listOf("sent_at", "dismissed_at", "filed_at").random(random)) {
                // Nothing is written and nothing is sent.
                "filed_at" -> note("file ${item.id}") { hub.cards[item.id] = Hub.Card(item, card.written, filed = true) }
                else -> put(item.copy(body = JsonObject((item.body as JsonObject) + buildJsonObject { put(field, hub.clock.toString()) })))
            }
        }

        private fun settlePlan() {
            val plan = hub.plans.values.map { it.first }.filter { it.isPendingStart }.randomOrNull(random) ?: return
            val settled = plan.copy(state = listOf("started", "dismissed").random(random))
            note("${settled.state} ${plan.id}") { hub.plans[plan.id] = settled to hub.clock }
            tell(TaskPlanEvent(settled))
        }

        private fun settleTask() {
            val task = hub.tasks.filterValues { !it }.keys.randomOrNull(random) ?: return
            note("done $task") { hub.tasks[task] = true }
            tell(TodosEvent())
        }

        private fun answer(fail: Boolean = false) {
            val (conversation, gate) = hub.onTheirWay.randomOrNull(random)?.also { hub.onTheirWay -= it } ?: return
            note((if (fail) "refuse " else "answer ") + conversation) {
                if (fail) gate.completeExceptionally(IllegalStateException("offline")) else gate.complete(Unit)
            }
        }

        /** Lets everything run that can, then looks at what the page shows. */
        private fun run() {
            dispatcher.scheduler.advanceUntilIdle()
            uncaught?.let { throw it }
            val held = held()
            assertTrue("one read at a time", hub.onTheirWay.size <= 2)
            assertEquals("order", held.sortedWith(compareBy({ Instant.parse(it.at) }, { it.id })).map { it.id }, held.map { it.id })
            assertEquals("once each", held.size, held.map { it.id }.toSet().size)
            assertTrue("${held.sumOf(::feedTextChars)} of $budget", held.size == 1 || held.sumOf(::feedTextChars) <= budget)
            crowded = crowded || mayBeCrowded(held)
            for (item in held) if (item.kind == "message") {
                if (!item.canSend) settledCards += item.id else assertTrue("${item.id} is open again", item.id !in settledCards)
            }
            for (plan in store.plans.value.values) {
                if (!plan.isPendingStart) settledPlans += plan.id else assertTrue("${plan.id} is open again", plan.id !in settledPlans)
            }
        }

        private fun held() = store.feeds.value["c"].orEmpty()

        private fun drain() {
            run()
            var answers = 0
            while (hub.onTheirWay.isNotEmpty() || hub.todosOnTheirWay.isNotEmpty()) {
                check(answers++ < 800) { "it goes on reading" }
                answer()
                hub.todosOnTheirWay.removeFirstOrNull()?.complete(Unit)
                run()
            }
        }

        fun settle() {
            log += "settle"
            connect(false)
            connect(true)
            if (!open) open()
            store.loadEarlierFeed("c", null)
            drain()
            store.load("c")
            store.load("main")
            drain()

            val all = hub.all()
            val held = held()
            val ids = held.map { it.id }.toSet()
            assertEquals("copies", all.filter { it.item.id in ids }.map(hub::shown), held)
            assertEquals("open plans", hub.plans.values.map { it.first.id to it.first.isPendingStart }.filter { it.second }.map { it.first }.toSet(),
                store.plans.value.values.filter { it.isPendingStart }.map { it.id }.toSet())
            for (item in held) if (item.kind == "plan") assertEquals(hub.plans.getValue(requireNotNull(item.ref)).first, store.plans.value[item.ref])
            if (!overBudget) return assertEquals("everything fits", all.map { it.item.id }, held.map { it.id })
            // Over the budget the newest ones are there without a hole, and before them only what is open or was when it came.
            fun waits(card: Hub.Card) = !card.filed && hub.waits(card.item)
            // Of several cards of one time only some may fit.
            val first = all.firstOrNull { it.item.id in ids && it.item.kind == "note" }?.item?.at
            val since = all.filter { first != null && Instant.parse(it.item.at) > Instant.parse(first) }
            assertEquals("a hole", since.map { it.item.id }, since.filter { it.item.id in ids }.map { it.item.id })
            if (!crowded) assertEquals("open cards", emptyList<String>(), all.filter(::waits).map { it.item.id }.filter { it !in ids })
        }

        /** The open cards, by what the hub or the page has, may fill the budget alone: then the oldest of them go too. */
        private fun mayBeCrowded(held: List<FeedItem>): Boolean {
            val shown = held.mapTo(HashSet()) { it.id }
            // Also those not held: the to-dos the page has may be old ones, by which more tasks run than do.
            val shownOpen = hub.cards.values.map { it.item }.filterTo(HashSet()) { item ->
                when (item.kind) {
                    "message" -> item.id in shown && item.canSend
                    "plan" -> store.plans.value[item.ref]?.isPendingStart == true
                    "note" -> false
                    else -> (item.id in shown && !store.todosReady.value) || store.todos.value.any { it.id == item.ref && it.done == null }
                }
            }.map { it.id }
            val sizes = hub.cards.values.associateWith { feedTextChars(hub.shown(it)) }
            return sizes.filterKeys { it.item.id in shownOpen || hub.waits(it.item) }.values.sum() + (sizes.values.maxOrNull() ?: 0) > budget
        }
    }

    private companion object {
        const val STEPS = 120
        /** Sequences from longer runs that each found a defect of its own. */
        val FOUND = listOf(30_967, 11_597, 12_099, 59_751, 1_213, 5_010_649, 5_030_105)
        val START: Instant = Instant.parse("2026-11-01T00:00:00Z")
    }
}
