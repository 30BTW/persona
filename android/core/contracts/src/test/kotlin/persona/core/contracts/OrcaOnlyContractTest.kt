package persona.core.contracts

import java.io.IOException
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.HubCodedFailure

/** A bot that is handled in Orca only (#51008) as the hub says it: on its row, its sessions and its cards, by a refusal and on the socket. */
class OrcaOnlyContractTest {
    private fun row(bot: String) = AgentBot.decodeList("""{"sessions":[{"id":"bot_orca-example:endpoint","title":"Helper","canSend":false,"rankTimeMs":123456,
        "previewText":"SECRET","bot":{"botId":"b-1","machineId":"m1","machineName":"Studio","agent":"claude","status":"needs_you","needsYou":2,"openItems":2$bot}}]}""").single()

    @Test fun aBlockedBotKeepsItsStateCountsAndPlaceAndOffersNothing() {
        val bot = row(""","blocked":true,"waiting":[{"id":"q1","terminalOnly":true},{"id":"q2","terminalOnly":true}]""")
        assertTrue(bot.blocked)
        assertEquals(listOf("Helper", AgentBotStatus.NeedsYou, 2, 123456L), listOf(bot.name, bot.status, bot.needsYou, bot.activeAtMs))
        assertEquals(listOf(BotQuestion("q1", terminalOnly = true), BotQuestion("q2", terminalOnly = true)), bot.waiting)
        assertEquals(BotRef("m1", "b-1"), bot.ref)
        // Were anything of a chat still in the row, it would be neither said nor opened.
        val leftOver = row(""","blocked":true,"sessionId":"home1","ask":"SECRET","chatsAvailable":true,"waiting":[{"id":"q1","sessionId":"side1","chatTitle":"SECRET","ask":"SECRET"}]""")
        assertNull(leftOver.chat); assertNull(leftOver.target)
        assertFalse(leftOver.toString().contains("SECRET"))
        assertEquals(listOf(BotQuestion("q1", terminalOnly = true)), leftOver.waiting)
    }

    /** What an older hub leaves out, a computer that is away or a chat that is not listed is no block. */
    @Test fun nothingButTheMarkMeansIt() {
        for (bot in listOf("", ""","blocked":false""", ""","blocked":"true"""", ""","blocked":null""", ""","waiting":[{"id":"q1","terminalOnly":true}]"""))
            assertFalse(bot, row(bot).blocked)
        assertFalse(JsonCodec.decodeFromString<Session>("""{"machine_id":"m1","session_id":"s1","status":"offline","bot":{"id":"b-1","name":"Helper"}}""").bot!!.blocked)
        val elsewhere = JsonCodec.decodeFromString<Interaction>("""{"id":"ix","kind":"question","terminal_only":true,"answer_in":"orca","summary":"Which one?","bot":{"id":"b-1","name":"Helper"}}""")
        assertFalse(elsewhere.isInOrcaOnly)
        assertEquals("Which one?", elsewhere.summary)
    }

    /** By hand, by its session: no id is told, and it is no other bot of that name. */
    @Test fun aRowWithoutAnIdIsBlockedAlone() {
        val bot = AgentBot.decodeList("""{"sessions":[{"id":"by-hand:endpoint","title":"Helper","bot":{"machineId":"m1","status":"idle","blocked":true}}]}""").single()
        assertTrue(bot.blocked)
        assertNull(bot.ref)
    }

    @Test fun aMarkedCardStaysTheSameCardWithoutItsWords() {
        val json = """{"id":"ix-1","machine_id":"m1","session_id":"side1","session_title":"SECRET","kind":"question","created_at":"2030-01-01T00:00:00Z",
            "cwd":"/SECRET","summary":"SECRET","questions":[{"question":"SECRET","options":[{"label":"SECRET"}]}],"plan":"SECRET","tool_input":{"a":"SECRET"},
            "screen":"SECRET","reason":"SECRET","task_title":"SECRET","delegate":{"what":"SECRET"},"manager":"main","folded_under":"home1","can_clarify":true,
            "terminal_only":true,"answer_in":"orca","bot":{"id":"b-1","name":"Helper","home":false,"blocked":true}}"""
        val card = JsonCodec.decodeFromString<Interaction>(json)
        assertFalse(JsonCodec.encodeToString(Interaction.serializer(), card).contains("SECRET"))
        assertTrue(card.isInOrcaOnly && card.isTerminalOnly)
        assertEquals("orca", card.answerInApp)
        assertEquals(listOf("ix-1", "2030-01-01T00:00:00Z", "question", "main"), listOf(card.id, card.createdAt, card.kind, card.manager))
        assertEquals(SessionKey("m1", "side1"), card.sessionKey)
        assertEquals("it counts where it counted", SessionKey("m1", "home1"), card.homeKey)
        assertEquals("Helper", card.agentDisplayName)
        assertEquals("what the hub sends next is read as it is", "SECRET",
            JsonCodec.decodeFromString<Interaction>(json.replace(""","blocked":true""", "").replace(""""terminal_only":true,""", "")).summary)
    }

    @Test fun aMarkedSessionStaysInTheListWithoutItsWords() {
        val session = JsonCodec.decodeFromString<Session>("""{"machine_id":"m1","session_id":"home1","title":"SECRET","status":"blocked","state":"needs_you","last_text":"SECRET",
            "asks":"SECRET","activity":"SECRET","queued":["SECRET"],"can_fork":true,"pending_interactions":1,"bot":{"id":"b-1","name":"Helper","home":true,"blocked":true}}""")
        assertFalse(JsonCodec.encodeToString(Session.serializer(), session).contains("SECRET"))
        assertEquals("Helper", session.displayTitle)
        assertEquals(listOf(AgentState.NeedsYou, 1, false), listOf(session.agentState, session.pendingInteractions, session.canFork))
    }

    /** The frame a subscription gets instead of the chat's items. */
    @Test fun theSocketSaysItToASubscription() {
        val frame = """{"type":"error","machine_id":"m1","session_id":"s1","backlog":true,"incomplete":true,"code":"bot_blocked","retryable":false,"delivered":"none","error":"This Bot is handled in Orca only."}"""
        val event = JsonCodec.decodeFromString(ServerEventSerializer, frame) as ErrorEvent
        assertEquals(SessionKey("m1", "s1") to BotBlockedCode, event.sessionKey to event.code)
    }

    private class Coded(override val status: Int?, override val code: String?) : IOException("refused"), HubCodedFailure

    @Test fun onlyTheRefusalOfThatNameIsTheRefusal() {
        assertTrue(isBotBlocked(Coded(403, "bot_blocked")))
        assertTrue(isBotBlocked(IllegalStateException(Coded(403, "bot_blocked"))))
        assertTrue(isBotBlocked(BotInOrcaException()))
        for (other in listOf(Coded(403, "forbidden"), Coded(403, null), Coded(404, "not_found"), Coded(502, "bot_blocked"), IOException("offline")))
            assertFalse("$other", isBotBlocked(other))
    }

    @Test fun aBotIsHeldByItsIdOnItsComputerAlone() {
        val held = OrcaOnly(bots = setOf(BotRef("m1", "b-1")), chats = setOf(SessionKey("m1", "loose")))
        assertTrue(held.holds(SessionKey("m1", "any"), SessionBot("b-1", "Helper")))
        assertTrue(held.holds(SessionKey("m1", "loose")))
        assertFalse("the same id on another computer", held.holds(SessionKey("m2", "any"), SessionBot("b-1", "Helper")))
        assertFalse("the same name", held.holds(SessionKey("m1", "any"), SessionBot("b-2", "Helper")))
        assertFalse("a bot without an id", OrcaOnly(bots = setOf(BotRef("m1", ""))).holds(SessionKey("m1", "any"), SessionBot("", "Helper")))
        assertFalse("another agent's chat", held.holds(SessionKey("m1", "any")))
    }
}
