package persona.core.data

import java.io.IOException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.*
import persona.core.contracts.api.*

/** The cards, the send queue and the chats of a bot that is handled in Orca only (#51008): made-up bots, a made-up hub. */
@OptIn(ExperimentalCoroutinesApi::class)
class BotInOrcaTest {
    private val chat = SessionKey("studio", "side")
    private val bot = SessionBot("b-1", "Helper")
    private val card = Interaction("ix-1", "studio", "side", sessionTitle = "Paint", kind = "question", createdAt = "2030-01-01T00:00:00Z",
        questions = listOf(Question("Which color?")), bot = bot)
    private val twin = card.copy(id = "ix-2", machineId = "laptop")
    private val answer = Resolution(answers = mapOf("Which color?" to "Blue"))
    private val blocked = OrcaOnly(setOf(BotRef("studio", "b-1")), setOf(chat))

    private class Refused(override val status: Int? = 403, override val code: String? = BotBlockedCode) : IOException("refused"), HubCodedFailure

    private suspend fun failure(block: suspend () -> Unit): Throwable? = try { block(); null } catch (failure: Exception) { failure }

    // Lists

    @Test fun aListShowsNoWordOfItFromTheFirstRowOnAndAfterTheBlockOnlyWhatTheHubSaysNow() = runTest {
        val old = Session("studio", "side", title = "Paint", state = "needs_you", lastText = "Old words", failureReason = "Old failure", pendingInteractions = 2,
            hiddenByDirectory = true, bot = bot, work = persona.core.contracts.WorkState("blocked", needsYou = 1, line = "Old line"))
        val twin = old.copy(machineId = "laptop")
        val rows = MutableStateFlow(listOf(old, twin))
        val held = MutableStateFlow<OrcaOnly?>(null)
        val shown = mutableListOf<List<Session>>()
        val list = shownInOrcaOnly(rows, held, backgroundScope)
        assertEquals("the rows are there already, and it is not known what is blocked", emptyList<Session>(), list.value)
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { list.collect { if (it.isNotEmpty()) shown += it } }
        runCurrent()
        assertEquals(emptyList<List<Session>>(), shown)
        held.value = blocked; runCurrent()
        val row = shown.last().first()
        assertEquals(listOf("Helper", null, null, null), listOf(row.title, row.lastText, row.failureReason, row.work?.line))
        assertEquals("its state, counts and place stay", listOf("needs_you", 2, 1, true), listOf(row.state, row.pendingInteractions, row.work?.needsYou, row.hiddenByDirectory))
        // The row is brought up to date where it is, first while the bot is blocked.
        rows.value = listOf(old.copy(lastText = "New words", failureReason = null, work = null), twin); runCurrent()
        assertFalse(shown.any { list -> listOf("Old", "New", "Paint").any { it in list.first().toString() } })
        held.value = OrcaOnly(); runCurrent()
        assertEquals("New words", shown.last().first().lastText)
        assertFalse(shown.any { "Old" in it.first().toString() })
        assertTrue("the other computer's is as it was", shown.all { it.last() == twin })
    }

    /** The kept rows are read faster than what is blocked. Nothing is shown from the first moment on, and no page draws a kept chat. */
    @Test fun aStartShowsNoRowBeforeItIsKnownWhatIsHeld() = runBlocking {
        val disk = java.nio.file.Files.createTempDirectory("lists").toFile()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        try {
            val row = Session("studio", "side", title = "Paint", lastText = "Old words", bot = bot)
            ListSnapshotStore(disk).run { save("sessions", listOf(row, row.copy(machineId = "laptop"))); save(AgentBotsRepository.ORCA_ONLY_KEY, OrcaOnlyBook.Kept(chats = listOf(OrcaOnlyBook.Chat("studio", "side", "b-1", own = true)))) }
            val connection = FakeConnection().apply { state.value = ConnectionState.Connecting }
            val kept = FakeItemsCache(CachedChat(listOf(Item("i-1", kind = "text", role = "assistant", text = "The plan is ready.", seq = 1))))
            val lists = ChatDataRepositories(kept, disk, FakeChatTransport(), connection, scope, MutableStateFlow(true), null)
            val shown = java.util.concurrent.CopyOnWriteArrayList<List<Session>>()
            val chats = java.util.concurrent.CopyOnWriteArrayList<ChatSnapshot>()
            scope.launch(Dispatchers.Unconfined) { lists.shownSessions.collect(shown::add) }
            scope.launch(Dispatchers.Unconfined) { lists.chats.observe(chat).collect(chats::add) }
            withTimeout(5_000) { while (lists.sessions.sessions.value.isEmpty()) delay(5) }
            delay(100)
            assertEquals("the kept rows are there, and nobody has said which may be shown", listOf(emptyList<Session>()), shown)
            assertEquals(emptyList<Item>(), chats.flatMap { it.items })
            assertTrue("the page says that it is loading", chats.last().loading)
            lists.connectBots(AgentBotsRepository({ AgentBotRows() }, connection, scope, lists.snapshots, sessions = lists.sessions.sinceRestored))
            withTimeout(5_000) { while (lists.shownSessions.value.isEmpty()) delay(5) }
            assertEquals(listOf("Helper" to null, "Paint" to "Old words"), lists.shownSessions.value.map { it.title to it.lastText })
            assertFalse("not one value of it had a word", shown.flatten().any { it.machineId == "studio" && "Old" in it.toString() })
            delay(100)
            assertEquals("nor does the chat", emptyList<Item>(), chats.flatMap { it.items })
        } finally { scope.cancel(); val _ = disk.deleteRecursively() }
    }

    // Cards

    @Test fun aWaitingCardIsLockedWhereItIsAndOpensWithTheHubsNextWord() = runTest {
        val connection = FakeConnection()
        val transport = FakeChatTransport().apply { pending = listOf(card, twin) }
        val center = HubInteractionCenter(transport, connection, backgroundScope)
        val arrived = mutableListOf<String>()
        val lost = mutableListOf<Unit>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { center.arrivals.collect { arrived += it.id } }
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { center.lostAnswers.collect { lost += it } }
        val held = MutableStateFlow(OrcaOnly())
        center.connectBots(held) {}
        center.refresh(); runCurrent()
        held.value = blocked; runCurrent()
        assertEquals("the same place, the other computer's as it was", listOf(card.inOrcaOnly(), twin), center.pending.value)
        assertFalse(center.pending.value.first().toString().contains("Which color?"))
        // From an older screen, a notification or anywhere else: nothing is sent, and the card is not over.
        assertTrue(failure { center.resolveOccurrence(card, answer) } is BotInOrcaException)
        assertTrue(failure { center.resolve("ix-1", answer) } is BotInOrcaException)
        assertEquals(null, transport.resolved)
        assertEquals(2, center.pending.value.size)
        center.resolve("ix-2", answer)
        assertEquals("ix-2", transport.resolved)
        // The hub's own word, then the lift: the same card in full. Neither is news to alert for.
        connection.events.emit(InteractionEvent(card.inOrcaOnly())); runCurrent()
        connection.events.emit(InteractionEvent(card)); runCurrent()
        assertEquals("the card's own word opens it, also before its bot's row is read", listOf(card), center.pending.value)
        held.value = OrcaOnly(); runCurrent()
        assertEquals(listOf(card), center.pending.value)
        assertEquals(emptyList<String>() to emptyList<Unit>(), arrived to lost)
        center.resolve("ix-1", answer)
        assertEquals("ix-1", transport.resolved)
    }

    @Test fun aRefusedAnswerIsNoAnswer() = runTest {
        val refusals = mutableListOf<SessionKey>()
        var asked = 0
        val fake = FakeChatTransport().apply { pending = listOf(card) }
        val transport = object : ChatTransport by fake {
            override suspend fun resolveOutcome(id: String, resolution: Resolution): ResolveOutcome { asked++; throw Refused() }
        }
        val center = HubInteractionCenter(transport, FakeConnection(), backgroundScope)
        center.connectBots(MutableStateFlow(OrcaOnly())) { refusals += it }
        center.refresh(); runCurrent()
        assertTrue(isBotBlocked(failure { center.resolve("ix-1", answer) }!!))
        assertEquals(listOf(card.inOrcaOnly()), center.pending.value)
        assertEquals(listOf(chat), refusals)
        assertEquals("nothing says it was answered here", emptyMap<SessionKey, Any>(), center.answered.value)
        assertTrue(failure { center.resolve("ix-1", answer) } is BotInOrcaException)
        assertEquals(1, asked)
    }

    @Test fun anotherRefusalLeavesTheCardAsItIs() = runTest {
        val fake = FakeChatTransport().apply { pending = listOf(card) }
        val transport = object : ChatTransport by fake {
            override suspend fun resolveOutcome(id: String, resolution: Resolution): ResolveOutcome = throw Refused(code = "forbidden")
        }
        val center = HubInteractionCenter(transport, FakeConnection(), backgroundScope)
        center.connectBots(MutableStateFlow(OrcaOnly())) { error("no block") }
        center.refresh(); runCurrent()
        assertFalse(isBotBlocked(failure { center.resolve("ix-1", answer) }!!))
        assertEquals(listOf(card), center.pending.value)
    }

    @Test fun aListAskedForBeforeTheBlockDoesNotOpenTheCard() = runTest {
        val gate = CompletableDeferred<Unit>()
        val transport = FakeChatTransport().apply { pending = listOf(card) }
        val center = HubInteractionCenter(transport, FakeConnection(), backgroundScope)
        val held = MutableStateFlow(OrcaOnly())
        center.connectBots(held) {}
        center.refresh(); runCurrent()
        transport.pendingFetch = { gate.await(); listOf(card) }
        val reading = launch { center.refresh() }
        runCurrent()
        held.value = blocked; runCurrent()
        gate.complete(Unit); reading.join()
        assertEquals(listOf(card.inOrcaOnly()), center.pending.value)
        // Freed without a word on the card, which this phone alone had locked: the hub is asked.
        transport.pendingFetch = null
        held.value = OrcaOnly(); runCurrent()
        assertEquals(listOf(card), center.pending.value)
    }

    /**
     * The hub or the bot's computer started again while the bot was blocked: the card is not put up any more. It is not
     * brought back from what this phone kept, also not by a lock that comes while the new list is read, and nobody answered it.
     */
    @Test fun aCardTheHubNoLongerPutsUpIsNotBroughtBack() = runTest {
        val connection = FakeConnection().apply { state.value = ConnectionState.WaitingForNetwork }
        val transport = FakeChatTransport().apply { pending = listOf(card, twin) }
        val center = HubInteractionCenter(transport, connection, backgroundScope)
        val held = MutableStateFlow(OrcaOnly())
        val lost = mutableListOf<Unit>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { center.lostAnswers.collect { lost += it } }
        center.connectBots(held) {}
        center.refresh(); runCurrent()
        val gate = CompletableDeferred<Unit>()
        transport.pendingFetch = { gate.await(); listOf(twin) }
        connection.state.value = ConnectionState.Online; runCurrent()
        held.value = blocked; runCurrent()
        assertEquals("until the list is there", listOf(card.inOrcaOnly(), twin), center.pending.value)
        gate.complete(Unit); runCurrent()
        assertEquals(listOf(twin), center.pending.value)
        assertTrue("a button from before is told where it is answered", center.isInOrcaOnly(card.sessionKey))
        assertFalse(center.isInOrcaOnly(twin.sessionKey))
        held.value = OrcaOnly(); runCurrent()
        assertEquals("nor by the lift", listOf(twin), center.pending.value)
        assertEquals(emptyList<Unit>() to emptyMap<SessionKey, Any>(), lost to center.answered.value)
    }

    /** A hub that restarts and is back before anyone has seen it gone: what it no longer puts up goes all the same. */
    @Test fun aHubThatIsBackAtOnceIsAskedForItsCards() = runTest {
        val connection = FakeConnection().apply { currentHello.value = SocketHello(1, Hello()) }
        val transport = FakeChatTransport().apply { pending = listOf(card, twin) }
        val center = HubInteractionCenter(transport, connection, backgroundScope)
        runCurrent()
        assertEquals(listOf(card, twin), center.pending.value)
        transport.pending = listOf(twin)
        connection.currentHello.value = SocketHello(2, Hello()); runCurrent()
        assertEquals(listOf(twin), center.pending.value)
        // One that goes on where it was sends what was missed itself.
        connection.resumed = true
        var asked = 0
        transport.pendingFetch = { asked++; emptyList() }
        connection.currentHello.value = SocketHello(3, Hello(resumed = true)); runCurrent()
        assertEquals(0 to listOf(twin), asked to center.pending.value)
    }

    /** The hub's word on a card while a list is on its way is newer than the lock and than the list. */
    @Test fun aCardThatIsOpenedWhileAListIsReadStaysOpen() = runTest {
        val connection = FakeConnection()
        val gate = CompletableDeferred<Unit>()
        val transport = FakeChatTransport().apply { pending = listOf(card) }
        val center = HubInteractionCenter(transport, connection, backgroundScope)
        val held = MutableStateFlow(OrcaOnly())
        center.connectBots(held) {}
        center.refresh(); runCurrent()
        transport.pendingFetch = { gate.await(); listOf(card.inOrcaOnly()) }
        val reading = launch { center.refresh() }
        runCurrent()
        held.value = blocked; runCurrent()
        connection.events.emit(InteractionEvent(card)); runCurrent()
        gate.complete(Unit); reading.join()
        assertEquals(listOf(card), center.pending.value)
    }

    // The send queue

    private class Transport(online: Boolean) : MessageTransport {
        override val readyToSend = MutableStateFlow(online)
        override val supportsClientOps = true
        val requests = mutableListOf<MessageRequest>()
        val results = ArrayDeque<MessageTransportResult>()
        var otherwise: MessageTransportResult = MessageTransportResult.Accepted
        val looks = mutableListOf<MessageRequest>()
        var receipt: MessageTransportResult? = null
        override suspend fun send(request: MessageRequest): MessageTransportResult {
            requests += request
            return results.removeFirstOrNull() ?: otherwise
        }
        override suspend fun reconcile(request: MessageRequest, createdAt: Long, allowTextMatch: Boolean): MessageEvidence? { looks += request; return receipt?.let(MessageEvidence::Receipt) }
    }
    private val refusal = MessageTransportResult.HubError(BotBlockedCode, "none", "This Bot is handled in Orca only.", retryable = false)

    private fun TestScope.queue(transport: Transport, store: MemoryOutboxStore, held: MutableStateFlow<OrcaOnly>, refused: MutableList<SessionKey> = mutableListOf()) =
        OutboxMessageSender(HubScope("test-hub", "device"), store, transport, backgroundScope, reviewTimeoutMillis = 60_000).also { it.connectBots(held) { key -> refused += key } }

    @Test fun whatWaitsForTheNetworkIsTakenOffTheQueueAndNeverGoesByItself() = runTest {
        val transport = Transport(online = false)
        val store = MemoryOutboxStore()
        val held = MutableStateFlow(OrcaOnly())
        val queue = queue(transport, store, held)
        queue.send(chat, "One more thing", "m-1")
        queue.send(SessionKey("laptop", "side"), "To the other computer", "m-2")
        runCurrent()
        held.value = blocked; runCurrent()
        assertEquals(OutboxState.Refused, store.state("m-1"))
        assertEquals(BotBlockedCode, queue.outbox.value.first().error)
        // Lifted while still away, then back: only the other one goes.
        held.value = OrcaOnly(); runCurrent()
        transport.readyToSend.value = true; runCurrent()
        assertEquals(listOf("m-2"), transport.requests.map { it.clientMessageId })
        assertEquals("One more thing", store.entries.value.first().text)
        assertTrue(queue.retry("m-1")); runCurrent()
        assertEquals("the user sends it, under the id it had", listOf("m-2", "m-1"), transport.requests.map { it.opId })
        assertEquals(OutboxState.Sent, store.state("m-1"))
    }

    @Test fun nothingGoesWhileItIsHeldAndTheWordsStay() = runTest {
        val transport = Transport(online = true)
        val store = MemoryOutboxStore()
        val held = MutableStateFlow(blocked)
        val queue = queue(transport, store, held)
        queue.send(chat, "Written as the block came", "m-1"); runCurrent()
        assertEquals(OutboxState.Refused, store.state("m-1"))
        assertFalse(queue.retry("m-1"))
        assertEquals(0, queue.retryRefused(chat, BotBlockedCode))
        advanceTimeBy(120_000)
        assertEquals(emptyList<MessageRequest>(), transport.requests)
        assertEquals("Written as the block came", queue.outbox.value.single().text)
    }

    @Test fun aFirstTryThatIsRefusedIsOver() = runTest {
        val transport = Transport(online = true).apply { results += refusal }
        val store = MemoryOutboxStore()
        val refused = mutableListOf<SessionKey>()
        val queue = queue(transport, store, MutableStateFlow(OrcaOnly()), refused)
        queue.send(chat, "Hello", "m-1"); runCurrent()
        assertEquals(OutboxState.Refused, store.state("m-1"))
        assertEquals(listOf(chat), refused)
        advanceTimeBy(120_000)
        assertEquals(1, transport.requests.size)
    }

    @Test fun aRefusalAfterALostAnswerLeavesItUncertainUnderItsId() = runTest {
        val transport = Transport(online = true).apply { results += listOf(MessageTransportResult.NoReceipt, refusal) }
        val store = MemoryOutboxStore()
        val held = MutableStateFlow(OrcaOnly())
        val queue = queue(transport, store, held)
        queue.send(chat, "Did it arrive?", "m-1"); runCurrent()
        assertEquals(listOf("m-1", "m-1"), transport.requests.map { it.opId })
        assertEquals("not called unsent", OutboxState.NeedsConfirmation, store.state("m-1"))
        assertEquals("m-1", store.entries.value.single().operationId)
        held.value = blocked; advanceTimeBy(120_000)
        held.value = OrcaOnly(); advanceTimeBy(120_000)
        assertEquals(2, transport.requests.size)
    }

    /** Its chat is not read and it is not sent again; what the hub has a receipt of still counts, however late. */
    @Test fun oneThatMayHaveArrivedWaitsForAReceiptWhileHeld() = runTest {
        val transport = Transport(online = true).apply { otherwise = MessageTransportResult.NoReceipt }
        val store = MemoryOutboxStore()
        val held = MutableStateFlow(OrcaOnly())
        val queue = queue(transport, store, held)
        queue.send(chat, "Did it arrive?", "m-1"); runCurrent()
        assertEquals(OutboxState.Unknown, store.state("m-1"))
        held.value = blocked; runCurrent()
        val sent = transport.requests.size
        transport.looks.clear()
        advanceTimeBy(30_000)
        assertTrue(transport.looks.isNotEmpty() && transport.looks.all { it.receiptOnly && it.opId == "m-1" })
        advanceTimeBy(90_000)
        assertEquals("the user decides", OutboxState.NeedsConfirmation, store.state("m-1"))
        assertEquals("m-1", store.entries.value.single().operationId)
        // The computer says that it did arrive: it is neither a failure nor sent once more.
        transport.receipt = MessageTransportResult.Accepted
        transport.readyToSend.value = false; runCurrent(); transport.readyToSend.value = true; runCurrent()
        assertEquals(OutboxState.Sent, store.state("m-1"))
        assertEquals(sent, transport.requests.size)
        held.value = OrcaOnly(); advanceTimeBy(30_000)
        assertEquals(sent, transport.requests.size)
    }

    @Test fun oneTheUserSentAgainStaysUncertainWhenTheBlockComesFirst() = runTest {
        val transport = Transport(online = true).apply { otherwise = MessageTransportResult.NoReceipt }
        val store = MemoryOutboxStore()
        val held = MutableStateFlow(OrcaOnly())
        val queue = queue(transport, store, held)
        queue.send(chat, "Did it arrive?", "m-1"); runCurrent()
        advanceTimeBy(120_000)
        assertEquals(OutboxState.NeedsConfirmation, store.state("m-1"))
        transport.readyToSend.value = false; runCurrent()
        assertTrue(queue.retry("m-1")); runCurrent()
        // Back for a moment without getting through: it is no less uncertain.
        transport.otherwise = MessageTransportResult.NotSent
        transport.readyToSend.value = true; runCurrent()
        assertEquals(OutboxState.WaitingForNetwork, store.state("m-1"))
        transport.readyToSend.value = false; runCurrent()
        transport.otherwise = MessageTransportResult.Accepted
        val sent = transport.requests.size
        held.value = blocked; runCurrent()
        assertEquals(OutboxState.NeedsConfirmation, store.state("m-1"))
        assertEquals("m-1", store.entries.value.single().operationId)
        held.value = OrcaOnly(); transport.readyToSend.value = true; advanceTimeBy(30_000)
        assertEquals(sent, transport.requests.size)
    }

    // The chat

    @Test fun anOpenChatShowsNothingStopsFollowingAndComesBack() = runTest {
        val connection = FakeConnection()
        val page = ItemsResponse(listOf(Item("i-1", kind = "text", role = "assistant", text = "The plan is ready.", seq = 1)))
        var reads = 0
        val transport = FakeChatTransport().apply { fetch = { reads++; page } }
        val cache = FakeItemsCache(CachedChat())
        val chats = HubChatRepository(transport, connection, cache, FakeSessions(), backgroundScope, MutableStateFlow(true), releaseAfterMillis = 60_000)
        val held = MutableStateFlow(OrcaOnly())
        chats.connectBots(held)
        val seen = mutableListOf<ChatSnapshot>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { chats.observe(chat).collect { seen += it } }
        advanceTimeBy(2_000)
        assertEquals(listOf("The plan is ready."), seen.last().items.map { it.text })
        fun types() = connection.sent.map { it.getValue("type").toString().trim('"') }
        assertFalse("unsubscribe" in types())
        held.value = blocked; runCurrent()
        assertEquals(ChatSnapshot(loading = false, verified = false), seen.last())
        assertEquals("not after a minute", "unsubscribe", types().last())
        val before = reads to connection.sent.size
        connection.events.emit(ErrorEvent("studio", "side", "This Bot is handled in Orca only.", BotBlockedCode))
        connection.events.emit(RevsEvent("studio", mapOf("side" to 9))); connection.events.emit(HookEvent("studio", "side", "Stop"))
        advanceTimeBy(120_000)
        assertEquals("nothing of it is asked for", before, reads to connection.sent.size)
        assertEquals("what is kept stays", listOf("The plan is ready."), cache.saved.items.map { it.text })
        held.value = OrcaOnly(); advanceTimeBy(2_000)
        assertEquals(listOf("The plan is ready."), seen.last().items.map { it.text })
        assertTrue(reads > before.first)
        assertEquals("the refusal is no error of the chat's", null, seen.last().error ?: seen.last().pageError)
    }
}
