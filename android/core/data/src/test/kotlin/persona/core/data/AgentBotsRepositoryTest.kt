package persona.core.data

import java.io.IOException
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import persona.core.contracts.AgentsChangedEvent
import persona.core.contracts.BotBlockedCode
import persona.core.contracts.BotRef
import persona.core.contracts.ErrorEvent
import persona.core.contracts.Hello
import persona.core.contracts.Interaction
import persona.core.contracts.ManagersEvent
import persona.core.contracts.OrcaOnly
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionsListEvent
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotRows
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.AgentBotsApi
import persona.core.contracts.api.BotChat
import persona.core.contracts.api.BotChatList
import persona.core.contracts.api.BotChatsApi
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.BotTarget
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.OutboxMessage

/** The bots' first draw comes from this phone, and the hub is asked only while a page follows them (#41195). */
class AgentBotsRepositoryTest {
    @get:Rule val temporary = TemporaryFolder()

    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        /** Unbuffered: an event is handed over once the one before it has been dealt with. */
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = false
    }

    private class Api(@Volatile var answer: suspend () -> List<AgentBot>) : AgentBotsApi {
        val reads = AtomicInteger()
        @Volatile var pinned: suspend () -> Set<String> = { emptySet() }
        override suspend fun read(): AgentBotRows { reads.incrementAndGet(); return AgentBotRows(answer(), others()) }
        @Volatile var others: () -> Set<String> = { emptySet() }
        val alone = CopyOnWriteArrayList<String>()
        @Volatile var one: suspend (String) -> AgentBotRows = { AgentBotRows() }
        override suspend fun row(id: String): AgentBotRows { alone += id; return one(id) }
        override suspend fun pins() = pinned()
    }

    private val idle = AgentBot(id = "bot_a:endpoint", name = "Research bot", machineId = "studio", sessionId = "chat")
    private val asking = idle.copy(status = AgentBotStatus.NeedsYou, needsYou = 1, ask = "Which one?")

    private fun scoped(block: suspend (CoroutineScope) -> Unit) = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try { withTimeout(20_000) { block(scope) } } finally { scope.cancel() }
    }

    private suspend fun AgentBotsRepository.awaitBots(expected: List<AgentBot>) = withTimeout(5_000) { bots.first { it == expected } }
    private suspend fun Api.awaitReads(count: Int) = withTimeout(5_000) { while (reads.get() < count) delay(5) }

    @Test fun theKeptListIsThereBeforeTheHubAnswers() = scoped { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        val first = AgentBotsRepository(Api { listOf(asking) }, Connection(), scope, disk, gapMillis = 0)
        val following = scope.launch { first.follow() }
        first.awaitBots(listOf(asking))
        // The answer is on disk once it was followed: the next start has it with a hub that never answers.
        withTimeout(5_000) { while (disk.read(AgentBotsRepository.SNAPSHOT_KEY) == null) delay(5) }
        following.cancelAndJoin()
        val api = Api { awaitCancellation() }
        val next = AgentBotsRepository(api, Connection(), scope, disk, gapMillis = 0)
        withTimeout(5_000) { next.restored.first { it } }
        assertEquals(listOf(asking), next.bots.first())
        assertEquals("nothing is asked before a page follows", 0, api.reads.get())
    }

    @Test fun aChangeOnTheHubIsReadAtOnceAndABurstOnceMore() = scoped { scope ->
        val connection = Connection()
        val gate = CompletableDeferred<Unit>()
        var answer = listOf(idle)
        val api = Api { answer }
        val repository = AgentBotsRepository(api, connection, scope, gapMillis = 0)
        scope.launch { repository.follow() }
        repository.awaitBots(listOf(idle))
        // Another list's event reads nothing; a burst that comes during a read is one more read after it.
        connection.events.emit(ManagersEvent)
        api.answer = { gate.await(); answer }
        answer = listOf(asking)
        connection.events.emit(AgentsChangedEvent())
        api.awaitReads(2)
        repeat(20) { connection.events.emit(AgentsChangedEvent()) }
        connection.events.emit(ManagersEvent) // The last of the burst has been dealt with.
        gate.complete(Unit)
        repository.awaitBots(listOf(asking))
        api.awaitReads(3)
        delay(100)
        assertEquals(3, api.reads.get())
    }

    @Test fun aFailedReadKeepsTheRowsUntilTheHubIsBack() = scoped { scope ->
        val connection = Connection()
        val api = Api { listOf(idle) }
        val repository = AgentBotsRepository(api, connection, scope, gapMillis = 0)
        scope.launch { repository.follow() }
        repository.awaitBots(listOf(idle))
        api.answer = { throw IOException("offline") }
        connection.events.emit(AgentsChangedEvent())
        api.awaitReads(2)
        delay(50)
        assertEquals(listOf(idle), repository.bots.first())
        api.answer = { listOf(asking) }
        connection.events.emit(Hello(resumed = true))
        repository.awaitBots(listOf(asking))
        // A hub that has no bots any more says so with an answer, not a failure.
        api.answer = { emptyList() }
        connection.events.emit(AgentsChangedEvent())
        repository.awaitBots(emptyList())
    }

    /** A chat's name taken back by an event, or while the phone was away, is gone from the rows and from what is kept of them. */
    @Test fun aNameTakenBackIsKeptNowhere() = scoped { scope ->
        fun rows(title: String) = AgentBot.decodeList("""{"sessions":[${listOf("studio" to title, "laptop" to ""","chatTitle":"Paint"""").joinToString { (machine, named) ->
            """{"id":"bot_a:endpoint","title":"Helper","bot":{"botId":"b-1","machineId":"$machine","status":"needs_you","needsYou":1,"waiting":[{"id":"q1","sessionId":"side","ask":"Which one?"$named}]}}""" }}]}""")
        val named = rows(""","chatTitle":"Paint"""")
        val kept = rows("")
        assertEquals("only that name differs", named.map { bot -> bot.copy(waiting = bot.waiting.map { if (bot.machineId == "studio") it.copy(chatTitle = null) else it }) }, kept)
        val disk = ListSnapshotStore(temporary.newFolder())
        suspend fun onDisk(expected: List<AgentBot>) = withTimeout(5_000) { while (disk.restore<List<AgentBot>>(AgentBotsRepository.SNAPSHOT_KEY) != expected) delay(5) }
        val connection = Connection()
        val api = Api { named }
        val repository = AgentBotsRepository(api, connection, scope, disk, gapMillis = 0)
        val following = scope.launch { repository.follow() }
        repository.awaitBots(named); onDisk(named)
        api.answer = { kept }
        connection.events.emit(AgentsChangedEvent())
        repository.awaitBots(kept); onDisk(kept)
        api.answer = { named }
        connection.events.emit(Hello(resumed = false))
        repository.awaitBots(named); onDisk(named)
        following.cancelAndJoin()
        // Taken back while this phone was away: the first answer after it replaces the rows of the last start, and the next start has those.
        val next = AgentBotsRepository(Api { kept }, Connection(), scope, disk, gapMillis = 0)
        withTimeout(5_000) { next.restored.first { it } }
        val again = scope.launch { next.follow() }
        next.awaitBots(kept); onDisk(kept)
        again.cancelAndJoin()
        val offline = AgentBotsRepository(Api { throw IOException("offline") }, Connection(), scope, disk, gapMillis = 0)
        withTimeout(5_000) { offline.restored.first { it } }
        assertEquals(kept, offline.bots.first())
    }

    @Test fun aPinThatCannotBeReadKeepsTheOrderAsItWas() = scoped { scope ->
        val connection = Connection()
        val api = Api { listOf(idle) }.apply { pinned = { setOf(idle.id, "lark:one") } }
        val repository = AgentBotsRepository(api, connection, scope, gapMillis = 0)
        scope.launch { repository.follow() }
        repository.awaitBots(listOf(idle.copy(pinned = true)))
        api.pinned = { throw IOException("offline") }
        api.answer = { listOf(asking) }
        connection.events.emit(AgentsChangedEvent())
        repository.awaitBots(listOf(asking.copy(pinned = true)))
        api.pinned = { emptySet() }
        connection.events.emit(AgentsChangedEvent())
        repository.awaitBots(listOf(asking))
    }

    @Test fun aPageThatIsGoneAsksForNothingMore() = scoped { scope ->
        val connection = Connection()
        val api = Api { listOf(idle) }
        val repository = AgentBotsRepository(api, connection, scope, gapMillis = 0)
        val following = scope.launch { repository.follow() }
        repository.awaitBots(listOf(idle))
        following.cancelAndJoin()
        connection.events.emit(AgentsChangedEvent())
        delay(100)
        assertEquals(1, api.reads.get())
        scope.launch { repository.follow() }
        api.awaitReads(2)
    }

    @Test fun aClosedChatIsOpeningFromSendUntilTheHubListsItOpen() = scoped { scope ->
        val key = SessionKey("studio", "old")
        val chat = Session("studio", "old", status = "offline", bot = SessionBot("b-1", "Helper"))
        val outbox = MutableStateFlow(emptyList<OutboxMessage>())
        val sessions = MutableStateFlow(listOf(chat, chat.copy(sessionId = "side"), chat.copy(sessionId = "agent", bot = null)))
        val repository = AgentBotsRepository(Api { emptyList() }, Connection(), scope, gapMillis = 0, outbox = outbox, sessions = sessions)
        suspend fun opening(expected: Set<SessionKey>) { withTimeout(5_000) { repository.reopening.first { it == expected } }; delay(30); assertEquals(expected, repository.reopening.first()) }
        opening(emptySet())
        outbox.value = listOf("old", "agent").map { OutboxMessage(it, SessionKey("studio", it), "One more thing", DeliveryState.Sending) }
        opening(setOf(key))
        // It has arrived, and the list says nothing new, or has lost the row: still not known.
        outbox.value = emptyList()
        opening(setOf(key))
        sessions.value = emptyList()
        opening(setOf(key))
        sessions.value = listOf(chat)
        opening(setOf(key))
        sessions.value = listOf(chat.copy(status = "working"))
        opening(emptySet())
        // Closed again on its computer, without a word from here.
        sessions.value = listOf(chat)
        opening(emptySet())
    }

    // A bot that is handled in Orca only (#51008).

    private fun held(blocked: Boolean, chat: String? = null, chats: Boolean = false) = AgentBot(id = "bot_a:endpoint", name = "Helper", machineId = "studio", sessionId = chat,
        status = AgentBotStatus.NeedsYou, needsYou = 1, preview = "Newest words", botId = "b-1", blocked = blocked, chatsAvailable = chats)
    private val home = SessionKey("studio", "home")
    private val helper = BotRef("studio", "b-1")
    private fun row(session: String) = Session("studio", session, bot = SessionBot("b-1", "Helper"))
    private suspend fun AgentBotsRepository.awaitHeld(expected: OrcaOnly) = withTimeout(5_000) { orcaOnly.first { it == expected } }

    /** Known blocked is known until the hub says otherwise: not by a failure, a restart, a computer or a hub that is away. */
    @Test fun aKnownBlockOutlastsFailuresAndARestart() = scoped { scope ->
        val disk = ListSnapshotStore(temporary.newFolder())
        val connection = Connection()
        val api = Api { listOf(held(blocked = true)) }
        val sessions = MutableStateFlow(listOf(row("home")))
        val first = AgentBotsRepository(api, connection, scope, disk, gapMillis = 0, sessions = sessions)
        val following = scope.launch { first.follow() }
        first.awaitHeld(OrcaOnly(setOf(helper), setOf(home)))
        api.answer = { throw IOException("offline") }
        connection.events.emit(AgentsChangedEvent()); api.awaitReads(2)
        api.answer = { emptyList() }
        connection.events.emit(AgentsChangedEvent()); first.awaitBots(emptyList())
        assertEquals(OrcaOnly(setOf(helper), setOf(home)), first.orcaOnly.value)
        withTimeout(5_000) { while (disk.read(AgentBotsRepository.ORCA_ONLY_KEY) == null) delay(5) }
        following.cancelAndJoin()
        val next = AgentBotsRepository(Api { throw IOException("offline") }, Connection(), scope, disk, gapMillis = 0)
        next.awaitHeld(OrcaOnly(setOf(helper), setOf(home)))
    }

    @Test fun theSocketAndARefusalLockTheRowBeforeItIsReadAgain() = scoped { scope ->
        val connection = Connection()
        val refusals = MutableSharedFlow<SessionKey>()
        val api = Api { listOf(held(blocked = false, chat = "home", chats = true)) }
        val repository = AgentBotsRepository(api, connection, scope, gapMillis = 0, sessions = MutableStateFlow(listOf(row("home"))), refusals = refusals)
        scope.launch { repository.follow() }
        repository.awaitBots(listOf(held(blocked = false, chat = "home", chats = true)))
        // A backlog that could not be read, and an error of no chat's, say nothing of a bot.
        connection.events.emit(ErrorEvent("studio", "home", "Reading failed", "internal"))
        connection.events.emit(ErrorEvent(code = BotBlockedCode))
        delay(50)
        assertEquals(OrcaOnly(), repository.orcaOnly.value)
        connection.events.emit(ErrorEvent("studio", "home", "This Bot is handled in Orca only.", BotBlockedCode, retryable = false, delivered = "none"))
        repository.awaitBots(listOf(held(blocked = false, chats = true).copy(preview = null)))
        repository.awaitHeld(OrcaOnly(chats = setOf(home)))
        // Its row, asked for at once, says that the bot is blocked: every chat of it is, and the row says so.
        api.answer = { listOf(held(blocked = true)) }
        withTimeout(5_000) { while (repository.orcaOnly.value.bots.isEmpty()) { refusals.emit(home); delay(5) } }
        repository.awaitHeld(OrcaOnly(setOf(helper), setOf(home)))
        repository.awaitBots(listOf(held(blocked = true)))
    }

    /**
     * A card of a chat that works in a blocked folder of its own, while nobody looks at the bots. The bot's row says that it is free:
     * its main chat, and what waits to be sent there, are left alone. A bot that is blocked is known by its row just as fast.
     */
    @Test fun aWordAboutOneChatAsksForItsBotAlsoWhileNoPageFollows() = scoped { scope ->
        for (blocked in listOf(false, true)) {
            val api = Api { listOf(held(blocked, chat = "home".takeUnless { blocked })) }
            val seen = CopyOnWriteArrayList<OrcaOnly>()
            val cards = MutableStateFlow(emptyList<Interaction>())
            val repository = AgentBotsRepository(api, Connection(), scope, gapMillis = 0, cards = cards, sessions = MutableStateFlow(listOf(row("home"), row("side"))))
            val watching = scope.launch(Dispatchers.Unconfined) { repository.orcaOnly.collect(seen::add) }
            delay(30)
            assertEquals("nobody looks", 0, api.reads.get())
            cards.value = listOf(Interaction("ix-1", "studio", "side", kind = "question", bot = SessionBot("b-1", "Helper", blocked = true)))
            val side = SessionKey("studio", "side")
            repository.awaitHeld(if (blocked) OrcaOnly(setOf(helper), setOf(home, side)) else OrcaOnly(chats = setOf(side)))
            api.awaitReads(1); delay(50)
            assertEquals("asked once", 1, api.reads.get())
            if (!blocked) assertFalse("not even for a moment: $seen", seen.any { it.holds(home, SessionBot("b-1", "Helper")) })
            watching.cancel()
        }
    }

    /** The rows cannot be read when the word comes. They are asked for with the next connection. */
    @Test fun aBotThatCouldNotBeAskedForIsAskedForLater() = scoped { scope ->
        val connection = Connection()
        val api = Api { throw IOException("offline") }
        val repository = AgentBotsRepository(api, connection, scope, gapMillis = 0)
        repository.refused(home)
        api.awaitReads(1)
        assertEquals(OrcaOnly(chats = setOf(home)), repository.orcaOnly.value)
        api.answer = { listOf(held(blocked = true)) }
        connection.events.emit(Hello())
        repository.awaitHeld(OrcaOnly(setOf(helper), setOf(home)))
    }

    /** The bot's row says what waits in its chats. That of a chat which is held by itself goes at once, before the row is read again. */
    @Test fun theRowOfAFreeBotLosesTheWordsOfAHeldChat() = scoped { scope ->
        val side = BotQuestion("q-1", "side", "Paint", "Which color?")
        val other = BotQuestion("q-2", "home", null, "When?")
        val bot = held(blocked = false, chat = "home").copy(ask = "Which color?", waiting = listOf(side, other))
        val api = Api { listOf(bot) }
        val repository = AgentBotsRepository(api, Connection(), scope, gapMillis = 0)
        val following = scope.launch { repository.follow() }
        repository.awaitBots(listOf(bot))
        following.cancelAndJoin()
        api.answer = { throw IOException("offline") }
        repository.refused(SessionKey("studio", "side"))
        repository.awaitBots(listOf(bot.copy(ask = null, waiting = listOf(BotQuestion("q-1", terminalOnly = true), other))))
        assertEquals("another computer's bot", bot, bot.withoutChats { it.machineId == "laptop" })
    }

    /** Lifted: the bot at once, a chat that is outside the list of sessions once the bot's own list has it. */
    @Test fun aChatOutsideTheListIsAskedForOnceTheBotIsFree() = scoped { scope ->
        val listed = AtomicInteger()
        val chats = object : BotChatsApi {
            override suspend fun list(target: BotTarget): BotChatList {
                listed.incrementAndGet()
                return BotChatList(target, listOf(BotChat("c-1", sessionId = "side"), BotChat("c-2")))
            }
            override suspend fun open(target: BotTarget, chatId: String) = error("Nothing is opened")
            override suspend fun create(target: BotTarget, clientId: String) = error("Nothing is started")
        }
        val connection = Connection()
        val api = Api { listOf(held(blocked = true)) }
        val cards = MutableStateFlow(listOf(Interaction("ix-1", "studio", "side", kind = "question", bot = SessionBot("b-1", "Helper", blocked = true))))
        val repository = AgentBotsRepository(api, connection, scope, gapMillis = 0, cards = cards, chats = chats)
        repository.awaitHeld(OrcaOnly(setOf(helper), setOf(SessionKey("studio", "side"))))
        scope.launch { repository.follow() }
        api.awaitReads(1); delay(50)
        assertEquals("not while it is blocked", 0, listed.get())
        api.answer = { listOf(held(blocked = false, chat = "home", chats = true)) }
        connection.events.emit(AgentsChangedEvent())
        repository.awaitHeld(OrcaOnly())
        assertEquals(1, listed.get())
        // The card this phone still has with its mark is no new word on the bot.
        cards.value = cards.value + Interaction("ix-2", "studio", "other", kind = "question")
        delay(50)
        assertEquals(OrcaOnly(), repository.orcaOnly.value)
    }

    /** A chat that no list here has was refused, so nobody knows whose it is. Its own row says so, and that it is back after the block. */
    @Test fun aRefusedChatOfAnUnknownBotIsBackAfterTheBlock() = scoped { scope ->
        val far = SessionKey("studio", "far")
        val connection = Connection()
        val api = Api { listOf(held(blocked = true)) }
        val asked = AtomicInteger()
        var own: suspend () -> SessionBot? = { SessionBot("b-1", "Helper") }
        val repository = AgentBotsRepository(api, connection, scope, gapMillis = 0, owner = { assertEquals(far, it); asked.incrementAndGet(); own() })
        repository.refused(far)
        scope.launch { repository.follow() }
        repository.awaitHeld(OrcaOnly(setOf(helper), setOf(far)))
        withTimeout(5_000) { while (asked.get() < 1) delay(5) }
        delay(50)
        assertEquals("its row can be older than the refusal", OrcaOnly(setOf(helper), setOf(far)), repository.orcaOnly.value)
        own = { throw IOException("offline") }
        api.answer = { listOf(held(blocked = false)) }
        connection.events.emit(AgentsChangedEvent())
        repository.awaitHeld(OrcaOnly(chats = setOf(far)))
        own = { SessionBot("b-1", "Helper") }
        delay(50)
        val once = asked.get()
        repeat(3) { connection.events.emit(AgentsChangedEvent()); delay(20) }
        assertEquals("a change of a bot is no news of it", once, asked.get())
        connection.events.emit(SessionsListEvent("r-2"))
        repository.awaitHeld(OrcaOnly())
        val before = asked.get()
        connection.events.emit(SessionsListEvent("r-3"))
        delay(50)
        assertEquals("asked only while it is needed", before, asked.get())
    }

    /** The user took the bot off the list. The event names its row all the same, also while no page follows. */
    @Test fun aRowThatTheListLeavesOutIsReadByItself() = scoped { scope ->
        val connection = Connection()
        val api = Api { listOf(idle) }.apply { others = { setOf("lark:one") } }
        api.one = { throw IOException("away") }
        val repository = AgentBotsRepository(api, connection, scope, gapMillis = 0)
        connection.events.emit(AgentsChangedEvent(setOf("bot_a:endpoint", "lark:one", "bot_off:endpoint")))
        assertEquals("nobody looks", 0, api.reads.get())
        scope.launch { repository.follow() }
        withTimeout(5_000) { while (api.alone.isEmpty()) delay(5) }
        api.one = { AgentBotRows(listOf(held(blocked = true).copy(id = it))) }
        connection.events.emit(AgentsChangedEvent())
        repository.awaitHeld(OrcaOnly(setOf(helper)))
        assertEquals("it stays off the list", listOf(idle), repository.bots.first())
        // The list still says nothing of it, and its row is gone for a moment.
        api.one = { AgentBotRows() }
        val asked = api.alone.size
        connection.events.emit(AgentsChangedEvent())
        withTimeout(5_000) { while (api.alone.size == asked) delay(5) }
        delay(50)
        assertEquals(OrcaOnly(setOf(helper)), repository.orcaOnly.value)
        api.one = { AgentBotRows(listOf(held(blocked = false).copy(id = it))) }
        connection.events.emit(Hello())
        repository.awaitHeld(OrcaOnly())
        assertEquals("no other row is asked for", setOf("bot_off:endpoint"), api.alone.toSet())
        val settled = api.alone.size
        connection.events.emit(AgentsChangedEvent()); api.awaitReads(5)
        delay(50)
        assertEquals(settled, api.alone.size)
    }

    /** A bot that was entered by hand is free again: its row is in the list and names no bot any more. */
    @Test fun aBotEnteredByHandIsFreeWhenItsRowNamesNoBot() = scoped { scope ->
        val connection = Connection()
        val api = Api { listOf(held(blocked = true)) }
        val repository = AgentBotsRepository(api, connection, scope, gapMillis = 0)
        scope.launch { repository.follow() }
        repository.awaitHeld(OrcaOnly(setOf(helper)))
        api.answer = { emptyList() }
        connection.events.emit(AgentsChangedEvent()); repository.awaitBots(emptyList())
        assertEquals("a row that is missing says nothing", OrcaOnly(setOf(helper)), repository.orcaOnly.value)
        api.others = { setOf("bot_a:endpoint") }
        connection.events.emit(AgentsChangedEvent())
        repository.awaitHeld(OrcaOnly())
    }

    /** Two pages read at once: the one asked for last counts, whichever answers last. */
    @Test fun anEarlierQuestionsAnswerDoesNotComeAfterALaterOnes() = scoped { scope ->
        val gates = List(2) { CompletableDeferred<List<AgentBot>>() }
        val turn = AtomicInteger()
        val api = Api { gates[turn.getAndIncrement()].await() }
        val repository = AgentBotsRepository(api, Connection(), scope, gapMillis = 0)
        scope.launch { repository.follow() }
        api.awaitReads(1)
        scope.launch { repository.follow() }
        api.awaitReads(2)
        gates[1].complete(listOf(held(blocked = true)))
        repository.awaitHeld(OrcaOnly(setOf(helper)))
        gates[0].complete(listOf(held(blocked = false, chat = "home")))
        delay(100)
        assertEquals(OrcaOnly(setOf(helper)), repository.orcaOnly.value)
        repository.awaitBots(listOf(held(blocked = true)))
    }
}
