package persona.core.data

import java.io.IOException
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
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import persona.core.contracts.AgentsChangedEvent
import persona.core.contracts.Hello
import persona.core.contracts.ManagersEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.AgentBotsApi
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
        override suspend fun read(): List<AgentBot> { reads.incrementAndGet(); return answer() }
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
        connection.events.emit(AgentsChangedEvent)
        api.awaitReads(2)
        repeat(20) { connection.events.emit(AgentsChangedEvent) }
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
        connection.events.emit(AgentsChangedEvent)
        api.awaitReads(2)
        delay(50)
        assertEquals(listOf(idle), repository.bots.first())
        api.answer = { listOf(asking) }
        connection.events.emit(Hello(resumed = true))
        repository.awaitBots(listOf(asking))
        // A hub that has no bots any more says so with an answer, not a failure.
        api.answer = { emptyList() }
        connection.events.emit(AgentsChangedEvent)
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
        connection.events.emit(AgentsChangedEvent)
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
        connection.events.emit(AgentsChangedEvent)
        repository.awaitBots(listOf(asking.copy(pinned = true)))
        api.pinned = { emptySet() }
        connection.events.emit(AgentsChangedEvent)
        repository.awaitBots(listOf(asking))
    }

    @Test fun aPageThatIsGoneAsksForNothingMore() = scoped { scope ->
        val connection = Connection()
        val api = Api { listOf(idle) }
        val repository = AgentBotsRepository(api, connection, scope, gapMillis = 0)
        val following = scope.launch { repository.follow() }
        repository.awaitBots(listOf(idle))
        following.cancelAndJoin()
        connection.events.emit(AgentsChangedEvent)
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
}
