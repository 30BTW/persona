package persona.core.data

import java.io.File
import java.io.IOException
import java.net.SocketTimeoutException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.cancel
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import persona.core.contracts.HubScope
import persona.core.contracts.SessionKey
import persona.core.contracts.api.BotChat
import persona.core.contracts.api.BotChatList
import persona.core.contracts.api.BotChatStart
import persona.core.contracts.api.BotChatUnresolved
import persona.core.contracts.api.BotChatsApi
import persona.core.contracts.api.BotTarget
import persona.core.contracts.api.HubCodedFailure

/** One tap is one chat: whatever is lost on the way, a start keeps its identity until the page has its chat. */
class BotChatsRepositoryTest {
    @get:Rule val temporary = TemporaryFolder()

    private val target = BotTarget("bot_a:endpoint", "studio", "b-1")

    /**
     * The hub over an Orca that starts another chat once the first one was used, even for an id it has seen: the hub
     * answers a known id from its own record and never asks Orca twice.
     */
    private class Hub : BotChatsApi {
        val asked = java.util.Collections.synchronizedList(mutableListOf<Pair<BotTarget, String>>())
        val opened = mutableListOf<String>()
        private val made = java.util.concurrent.ConcurrentHashMap<Pair<BotTarget, String>, SessionKey>()
        val chats get() = made.size
        /** Runs once the chat exists, before its answer leaves the hub. */
        @Volatile var answer: suspend () -> Unit = {}
        override suspend fun list(target: BotTarget) = BotChatList(target, emptyList(), canCreate = true)
        override suspend fun open(target: BotTarget, chatId: String): SessionKey { opened += chatId; return SessionKey(target.machineId, "opened-$chatId") }
        override suspend fun create(target: BotTarget, clientId: String): SessionKey {
            asked += target to clientId
            val chat = made.computeIfAbsent(target to clientId) { SessionKey(target.machineId, "chat-${made.size + 1}") }
            answer()
            return chat
        }
    }

    private fun journal(directory: File) = OneShotOperationJournal(directory, HubScope("test-hub", "device"))
    private fun scoped(block: suspend (CoroutineScope) -> Unit) = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try { withTimeout(20_000) { block(scope) } } finally { scope.cancel() }
    }

    @Test fun aDoubleTapIsOneChatAndTheNextTapAnother() = scoped { scope ->
        val hub = Hub()
        val chats = BotChatsRepository(hub, journal(temporary.newFolder()), scope)
        val gate = CompletableDeferred<Unit>()
        hub.answer = { gate.await() }
        val taps = List(5) { scope.async { chats.create(target) } }
        while (hub.asked.isEmpty()) kotlinx.coroutines.delay(5)
        gate.complete(Unit)
        assertEquals(setOf(SessionKey("studio", "chat-1")), taps.awaitAll().toSet())
        assertEquals("the page has not taken it yet", SessionKey("studio", "chat-1"), chats.create(target))
        assertEquals(BotChatStart.Unconfirmed, chats.earlier(target))
        chats.accepted(target)
        assertEquals(null, chats.earlier(target))
        assertEquals(SessionKey("studio", "chat-2"), chats.create(target))
        assertEquals(2, hub.chats)
    }

    @Test fun aLostAnswerAndARestartOfTheAppFinishTheSameStart() = scoped { scope ->
        val hub = Hub()
        val disk = temporary.newFolder()
        val chats = BotChatsRepository(hub, journal(disk), scope)
        hub.answer = { throw IOException("the connection dropped after the chat was made") }
        repeat(2) { assertTrue(runCatching { chats.create(target) }.exceptionOrNull() is IOException) }
        assertEquals(BotChatStart.Unconfirmed, chats.earlier(target))
        hub.answer = {}
        // The app was closed in between; what is asked for is the very same start.
        val next = BotChatsRepository(hub, journal(disk), scope)
        assertEquals(BotChatStart.Unconfirmed, next.earlier(target))
        assertEquals(SessionKey("studio", "chat-1"), next.create(target))
        assertEquals("one id through every attempt", 1, hub.asked.toSet().size)
        assertEquals(1, hub.chats)
    }

    private class Coded(override val status: Int) : IOException("coded"), HubCodedFailure { override val code: String? get() = null }

    @Test fun everyUncertainFailureKeepsTheIdAndTheTarget() = scoped { scope ->
        val hub = Hub()
        val disk = temporary.newFolder()
        for (failure in listOf(IOException("cut off"), SocketTimeoutException("timeout"), Coded(500), Coded(502), Coded(503), Coded(504))) {
            hub.answer = { throw failure }
            assertTrue(runCatching { BotChatsRepository(hub, journal(disk), scope).create(target) }.isFailure)
        }
        hub.answer = {}
        assertEquals(SessionKey("studio", "chat-1"), BotChatsRepository(hub, journal(disk), scope).create(target))
        assertEquals(7, hub.asked.size)
        assertEquals("one id, one bot, one computer", 1, hub.asked.toSet().size)
        assertEquals(1, hub.chats)
    }

    @Test fun anUnresolvedStartIsOverAndOnlyTheUserMakesAnother() = scoped { scope ->
        val hub = Hub()
        val disk = temporary.newFolder()
        val chats = BotChatsRepository(hub, journal(disk), scope)
        hub.answer = { throw Coded(409) }
        assertTrue(runCatching { chats.create(target) }.exceptionOrNull() is BotChatUnresolved)
        hub.answer = {}
        // Not by itself, not after a restart: the spent id is never sent again and no new one is made.
        val next = BotChatsRepository(hub, journal(disk), scope)
        repeat(2) { assertTrue(runCatching { next.create(target) }.exceptionOrNull() is BotChatUnresolved) }
        assertEquals(1, hub.asked.size)
        assertEquals(BotChatStart.Unresolved, next.earlier(target))
        assertEquals("another bot is not held up", null, next.earlier(target.copy(botId = "b-2")))
        next.accepted(target)
        assertEquals(null, next.earlier(target))
        assertEquals(SessionKey("studio", "chat-2"), next.create(target))
        assertEquals(2, hub.asked.map { it.second }.toSet().size)
    }

    @Test fun aRefusedStartIsDone() = scoped { scope ->
        val hub = Hub()
        val chats = BotChatsRepository(hub, journal(temporary.newFolder()), scope)
        for (status in listOf(400, 403, 404)) {
            hub.answer = { throw Coded(status) }
            assertTrue(runCatching { chats.create(target) }.exceptionOrNull() is Coded)
            assertEquals("$status", null, chats.earlier(target))
        }
        assertEquals(3, hub.asked.map { it.second }.toSet().size)
    }

    @Test fun aRefusalAfterAnUnknownAttemptKeepsTheIdForThatBotAlone() = scoped { scope ->
        for (unknown in listOf(IOException("cut off"), SocketTimeoutException("timeout"), Coded(502))) for (status in listOf(400, 403, 404)) {
            val hub = Hub()
            val disk = temporary.newFolder()
            val chats = BotChatsRepository(hub, journal(disk), scope)
            hub.answer = { throw unknown }
            assertTrue(runCatching { chats.create(target) }.isFailure)
            // The computer is away or a permission changed: that does not tell that the chat was never made.
            hub.answer = { throw Coded(status) }
            assertEquals(status, (runCatching { chats.create(target) }.exceptionOrNull() as Coded).status)
            assertEquals(BotChatStart.Unconfirmed, chats.earlier(target))
            assertEquals("a refusal is not tried again by itself", 2, hub.asked.size)
            // The app is started again, and so is the bot's computer.
            hub.answer = {}
            val next = BotChatsRepository(hub, journal(disk), scope)
            assertEquals(BotChatStart.Unconfirmed, next.earlier(target))
            assertEquals("another computer's bot has nothing to finish", null, next.earlier(target.copy(machineId = "laptop")))
            assertEquals("nor has another pairing", null, BotChatsRepository(hub, journal(temporary.newFolder()), scope).earlier(target))
            assertEquals(SessionKey("studio", "chat-1"), next.create(target))
            assertEquals("one id, one bot, one computer", 1, hub.asked.toSet().size)
            assertEquals(1, hub.chats)
            next.accepted(target)
            assertEquals("the next tap is another chat", SessionKey("studio", "chat-2"), next.create(target))
        }
    }

    /** Refused because the bot is handled in Orca only (#51008): the rules for a refusal hold, and the bot is locked here. */
    @Test fun aBlockedBotsStartKeepsToTheRulesOfARefusal() = scoped { scope ->
        class Blocked : IOException("refused"), HubCodedFailure { override val status = 403; override val code = "bot_blocked" }
        val locked = java.util.Collections.synchronizedList(mutableListOf<BotTarget>())
        val hub = Hub()
        val chats = BotChatsRepository(hub, journal(temporary.newFolder()), scope) { locked += it }
        hub.answer = { throw Blocked() }
        assertTrue(runCatching { chats.create(target) }.exceptionOrNull() is Blocked)
        assertEquals("the first try is over", null, chats.earlier(target))
        assertEquals(listOf(target), locked)
        hub.answer = { throw IOException("cut off") }
        assertTrue(runCatching { chats.create(target) }.isFailure)
        hub.answer = { throw Blocked() }
        assertTrue(runCatching { chats.create(target) }.exceptionOrNull() is Blocked)
        assertEquals("it says nothing of the try before", BotChatStart.Unconfirmed, chats.earlier(target))
        assertEquals(3, hub.asked.size)
        // Lifted: only the user's tap finishes it, under its id.
        hub.answer = {}
        val made = chats.create(target)
        assertEquals(hub.asked[1].second, hub.asked[3].second)
        assertEquals(made, chats.create(target))
    }

    @Test fun anUnknownAttemptThatEndsUnresolvedIsOver() = scoped { scope ->
        val hub = Hub()
        val chats = BotChatsRepository(hub, journal(temporary.newFolder()), scope)
        for (failure in listOf(IOException("cut off"), Coded(404), Coded(409))) {
            hub.answer = { throw failure }
            assertTrue(runCatching { chats.create(target) }.isFailure)
        }
        assertEquals(BotChatStart.Unresolved, chats.earlier(target))
        assertEquals("one id until it was over", 1, hub.asked.toSet().size)
    }

    @Test fun aPageThatGoesAwayNeitherStopsTheStartNorRepeatsIt() = scoped { scope ->
        val hub = Hub()
        val chats = BotChatsRepository(hub, journal(temporary.newFolder()), scope)
        val gate = CompletableDeferred<Unit>()
        hub.answer = { gate.await() }
        val page = scope.launch { chats.create(target) }
        while (hub.asked.isEmpty()) kotlinx.coroutines.delay(5)
        page.cancelAndJoin()
        val rotated = scope.async { chats.create(target) }
        gate.complete(Unit)
        assertEquals(SessionKey("studio", "chat-1"), rotated.await())
        assertEquals(1, hub.chats)
    }

    @Test fun eachBotAndComputerHasAStartOfItsOwn() = scoped { scope ->
        val hub = Hub()
        val chats = BotChatsRepository(hub, journal(temporary.newFolder()), scope)
        val others = listOf(target, target.copy(machineId = "laptop"), target.copy(botId = "b-2"), target.copy(rowId = "bot_b:endpoint"))
        others.forEach { assertEquals(it.machineId, chats.create(it).machineId) }
        assertEquals(others, hub.asked.map { it.first })
        assertEquals(4, hub.asked.map { it.second }.toSet().size)
        chats.accepted(target)
        assertEquals(listOf(false, true, true, true), others.map { chats.earlier(it) != null })
    }

    @Test fun aStartThatCannotBeKeptIsNotAskedFor() = scoped { scope ->
        val hub = Hub()
        val chats = BotChatsRepository(hub, journal(temporary.newFile()), scope)
        assertTrue(runCatching { chats.create(target) }.isFailure)
        assertEquals(emptyList<Any>(), hub.asked)
    }

    @Test fun anEndedPairingLeavesNobodyWaiting() = scoped { scope ->
        val hub = Hub()
        val pairing = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        val chats = BotChatsRepository(hub, journal(temporary.newFolder()), pairing)
        hub.answer = { kotlinx.coroutines.awaitCancellation() }
        val waiting = scope.async { runCatching { chats.create(target) } }
        while (hub.asked.isEmpty()) kotlinx.coroutines.delay(5)
        pairing.cancel()
        assertTrue(waiting.await().isFailure)
        assertTrue(runCatching { chats.create(target) }.isFailure)
    }

    @Test fun anOpenChatIsItsOwnSessionAndOnlyAClosedOneIsOpenedOnItsComputer() = scoped { scope ->
        val hub = Hub()
        val chats = BotChatsRepository(hub, journal(temporary.newFolder()), scope)
        assertEquals(SessionKey("studio", "side1"), chats.open(target, BotChat("c2", "side1", closed = true)))
        assertEquals(emptyList<String>(), hub.opened)
        assertEquals(SessionKey("studio", "opened-c4"), chats.open(target, BotChat("c4", closed = true, canOpen = true)))
        assertNotEquals(0, hub.opened.size)
    }
}
