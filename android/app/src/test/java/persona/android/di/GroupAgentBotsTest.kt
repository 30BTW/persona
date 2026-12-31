package persona.android.di

import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.coroutines.yield
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Test
import persona.core.contracts.BotRef
import persona.core.contracts.OrcaOnly
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.BotChat
import persona.core.contracts.api.BotChatList
import persona.core.contracts.api.BotChatStart
import persona.core.contracts.api.BotChats
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.BotTarget
import persona.core.domain.sort.chatOf
import persona.feature.agents.AgentsWiringState

/** The bots of several paired hubs in one list (#41195): the wiring's own merge, with the hubs' computers told apart. */
class GroupAgentBotsTest {
    private class Hub(vararg names: String) : AgentBots {
        val following = AtomicInteger()
        override val bots = MutableStateFlow(names.map { AgentBot(id = "bot_$it:endpoint", name = it, machineId = "desktop", sessionId = "chat") })
        override val restored = MutableStateFlow(true)
        override val reopening = MutableStateFlow(emptySet<SessionKey>())
        override val orcaOnly = MutableStateFlow(OrcaOnly())
        override suspend fun follow() {
            following.incrementAndGet()
            try { awaitCancellation() } finally { following.decrementAndGet() }
        }
    }

    private val home = GroupNames(null)
    private val work = GroupNames("g0a1b2c3d")
    private fun merged(first: AgentBots?, second: AgentBots?) = mergedAgentsState(listOf(home, work), listOf(
        AgentsWiringState(bots = first?.inGroup(home)), AgentsWiringState(bots = second?.inGroup(work)),
    ), 0).bots

    @Test fun everyHubsBotsAreListedAndOpenOnTheirOwnComputer() = runBlocking {
        val mine = Hub("mybot", "Research bot")
        val theirs = Hub("Release bot")
        val bots = requireNotNull(merged(mine, theirs))
        val list = bots.bots.first()
        assertEquals(listOf("mybot", "Research bot", "Release bot"), list.map { it.name })
        assertEquals(listOf(SessionKey("desktop", "chat"), SessionKey("desktop~g0a1b2c3d", "chat")), listOf(list.first().chat, list.last().chat))
        assertEquals("its id, which its color goes by, is the hub's own", "bot_Release bot:endpoint", list.last().id)
        // One hub's change arrives alone.
        theirs.bots.value = emptyList()
        assertEquals(listOf("mybot", "Research bot"), withTimeout(5_000) { bots.bots.first { it.size == 2 } }.map { it.name })
    }

    @Test fun aChatOpenedAgainFromHereIsTheOneOfItsOwnHub() = runBlocking {
        val hubs = listOf(Hub("mybot"), Hub("Release bot"))
        val bots = requireNotNull(merged(hubs[0], hubs[1]))
        assertEquals(emptySet<SessionKey>(), bots.reopening.first())
        hubs[1].reopening.value = setOf(SessionKey("desktop", "chat"))
        assertEquals(setOf(SessionKey("desktop~g0a1b2c3d", "chat")), bots.reopening.first())
    }

    /** Handled in Orca only on one hub (#51008): the bot of the same id, on a computer of the same id, of another hub is not. */
    @Test fun aBlockHoldsOnItsOwnHubAlone() = runBlocking {
        val hubs = listOf(Hub("mybot"), Hub("mybot"))
        val bots = requireNotNull(merged(hubs[0], hubs[1]))
        assertEquals(OrcaOnly(), bots.orcaOnly.first())
        hubs[1].orcaOnly.value = OrcaOnly(setOf(BotRef("desktop", "b-1")), setOf(SessionKey("desktop", "chat")))
        val held = bots.orcaOnly.first()
        assertEquals(OrcaOnly(setOf(BotRef("desktop~g0a1b2c3d", "b-1")), setOf(SessionKey("desktop~g0a1b2c3d", "chat"))), held)
        val bot = SessionBot("b-1", "mybot")
        assertEquals(listOf(false, true), listOf("desktop", "desktop~g0a1b2c3d").map { held.holds(SessionKey(it, "side"), bot) })
    }

    @Test fun aPageThatShowsThemKeepsEveryHubCurrent() = runBlocking {
        val hubs = listOf(Hub("mybot"), Hub("Release bot"))
        val page = launch { requireNotNull(merged(hubs[0], hubs[1])).follow() }
        withTimeout(5_000) { while (hubs.any { it.following.get() == 0 }) yield() }
        page.cancelAndJoin()
        assertEquals(listOf(0, 0), hubs.map { it.following.get() })
    }

    @Test fun oneHubIsLeftAsItIs() = runBlocking {
        val mine = Hub("mybot")
        assertSame(mine, merged(mine, null))
        assertNull(merged(null, null))
        assertEquals("desktop~g0a1b2c3d", requireNotNull(merged(null, mine)).bots.first().single().machineId)
    }

    /** A question's chat, the picker's target and what it opens: the hub hears its own ids, the pages the merged ones. */
    @Test fun aBotsChatsStayOnTheirOwnHub() = runBlocking {
        val asked = mutableListOf<BotTarget>()
        val hub = object : BotChats {
            override suspend fun list(target: BotTarget) = BotChatList(target.also(asked::add), listOf(BotChat("c1", "side")), canCreate = true)
            override suspend fun open(target: BotTarget, chat: BotChat) = SessionKey(target.also(asked::add).machineId, "opened")
            override suspend fun create(target: BotTarget) = SessionKey(target.also(asked::add).machineId, "made")
            override suspend fun earlier(target: BotTarget): BotChatStart? = null.also { asked += target }
            override suspend fun accepted(target: BotTarget) { asked += target }
        }
        val theirs = Hub("Release bot").apply {
            bots.value = bots.value.map { it.copy(botId = "b-1", chatsAvailable = true, waiting = listOf(BotQuestion("q1", "side"))) }
        }
        val bot = theirs.inGroup(work).bots.first().single()
        val target = requireNotNull(bot.target)
        assertEquals(BotTarget("bot_Release bot:endpoint", "desktop~g0a1b2c3d", "b-1"), target)
        assertEquals("its question opens on its own computer", SessionKey("desktop~g0a1b2c3d", "side"), bot.chatOf(bot.waiting.single()))
        val chats = hub.inGroup(work)
        assertEquals(target, chats.list(target).target)
        assertEquals(SessionKey("desktop~g0a1b2c3d", "opened"), chats.open(target, BotChat("c1", canOpen = true)))
        assertEquals(SessionKey("desktop~g0a1b2c3d", "made"), chats.create(target))
        chats.earlier(target); chats.accepted(target)
        assertEquals(setOf(target.copy(machineId = "desktop")), asked.toSet())
        assertEquals(5, asked.size)
        assertSame(hub, hub.inGroup(home))
    }

    @Test fun mergedRestoredWaitsUntilEveryHubHasRestored() = runBlocking {
        val mine = Hub("mybot").apply { restored.value = false }
        val theirs = Hub("Release bot").apply { restored.value = true }
        val bots = requireNotNull(merged(mine, theirs))
        assertEquals(false, bots.restored.first())
        mine.restored.value = true
        assertEquals(true, bots.restored.first())
    }
}
