package persona.core.contracts.api

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AgentsChangedEvent
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionBot
import persona.core.contracts.ServerEvent
import persona.core.contracts.ServerEventSerializer
import persona.core.contracts.SessionKey

/** The bots of `GET /api/v1/agents/sessions` (#41188) as the app reads them: only rows with `bot`, each on its own. */
class AgentBotsContractTest {
    private val full = """{"id":"bot_orca-0a1b2c:endpoint","source":"bot_orca-0a1b2c","sessionKey":"endpoint","provider":"bot",
        "title":"Research bot","canSend":true,"unreadCount":2,"rankTimeMs":1761000000000,"previewText":"Three sources agree.",
        "bot":{"machineId":"studio","machineName":"Studio","sessionId":"6f1c","agent":"paseo","agentLabel":"Antigravity",
        "purpose":"Reads papers","status":"needs_you","needsYou":1,"openItems":3,"ask":"Merge the fix today?","later":{"a":1}}}"""

    @Test fun aBotRowIsReadWhole() {
        val bot = AgentBot.decodeList("""{"sessions":[$full]}""").single()
        assertEquals(AgentBot(id = "bot_orca-0a1b2c:endpoint", name = "Research bot", machineId = "studio", machineName = "Studio",
            sessionId = "6f1c", agent = "paseo", agentLabel = "Antigravity", purpose = "Reads papers", status = AgentBotStatus.NeedsYou,
            needsYou = 1, ask = "Merge the fix today?", preview = "Three sources agree.", activeAtMs = 1_761_000_000_000), bot)
        assertEquals(SessionKey("studio", "6f1c"), bot.chat)
    }

    @Test fun rowsOfOtherSourcesAreLeftOutAndTheOrderIsTheHubs() {
        val list = AgentBot.decodeList("""{"sessions":[
            {"id":"lark:agent:one","title":"Somebody's agent","rankTimeMs":9},
            {"id":"bot_b:endpoint","title":"Second by name","rankTimeMs":1,"bot":{"machineId":"studio","status":"idle"}},
            {"id":"bot_a:endpoint","title":"First by name","rankTimeMs":2,"bot":{"machineId":"studio","status":"working"}},
            {"id":"bot_b:endpoint","title":"The same row again","bot":{"machineId":"studio"}}]}""")
        assertEquals(listOf("Second by name", "First by name"), list.map { it.name })
    }

    /** An older hub sends the same rows without `bot`; a hub without personal Agents an empty or missing list. */
    @Test fun anOlderHubHasNoBots() {
        assertEquals(emptyList<AgentBot>(), AgentBot.decodeList("""{"sessions":[{"id":"bot_a:endpoint","provider":"bot","title":"Research bot"}]}"""))
        for (body in listOf("""{"sessions":[]}""", """{"sessions":null}""", "{}")) assertEquals(body, emptyList<AgentBot>(), AgentBot.decodeList(body))
    }

    @Test fun aNewerHubNamesTheChatsThatAsk() {
        val bot = AgentBot.decodeList("""{"sessions":[{"id":"bot_orca-example:endpoint","title":"Helper","rankTimeMs":123456,"bot":{"botId":"b-1",
            "machineId":"m1","machineName":"Studio","sessionId":"home1","status":"needs_you","needsYou":2,"ask":"Choose a color?","chatsAvailable":true,
            "waiting":[{"id":"q1","sessionId":"side1","chatTitle":"Paint","ask":"Choose a color?"},{"id":"q2","sessionId":"old1","chatTitle":"Sketch","ask":"Proceed?","closed":true},
              {"id":"q3","terminalOnly":true},{"id":"q1","sessionId":"twice"},{"sessionId":"no id"},4]}}]}""").single()
        assertEquals(listOf(BotQuestion("q1", "side1", "Paint", "Choose a color?"), BotQuestion("q2", "old1", "Sketch", "Proceed?", closed = true),
            BotQuestion("q3", terminalOnly = true)), bot.waiting)
        assertEquals(BotTarget("bot_orca-example:endpoint", "m1", "b-1"), bot.target)
        assertNull("no list of its chats is offered", bot.copy(chatsAvailable = false).target)
        val older = AgentBot.decodeList("""{"sessions":[{"id":"a","title":"Helper","bot":{"machineId":"m1","chatsAvailable":"true","waiting":{}}}]}""").single()
        assertEquals(AgentBot("a", "Helper", "m1"), older)
        assertNull(older.target)
    }

    /** A name the hub keeps back is left out of the question, or empty; the question is the same one in the same place. */
    @Test fun aQuestionWithoutAChatTitleIsTheSameQuestion() {
        fun asked(title: String) = AgentBot.decodeList("""{"sessions":[{"id":"a","title":"Helper","bot":{"machineId":"m1","status":"needs_you","waiting":[
            {"id":"q1","sessionId":"side1","ask":"Choose a color?"$title},{"id":"q2","sessionId":"side2","chatTitle":"Sketch"}]}}]}""").single().waiting
        val named = asked(""","chatTitle":"Paint"""")
        assertEquals(listOf("Paint", "Sketch"), named.map { it.chatTitle })
        for (gone in listOf("", ""","chatTitle":""""", ""","chatTitle":"  """", ""","chatTitle":null"""))
            assertEquals(gone, listOf(named.first().copy(chatTitle = null), named.last()), asked(gone))
    }

    @Test fun twoComputersMayEachHaveARowOfOneId() {
        val row = { machine: String -> """{"id":"a","title":"Helper","bot":{"machineId":"$machine"}}""" }
        assertEquals(listOf("m1", "m2"), AgentBot.decodeList("""{"sessions":[${row("m1")},${row("m2")},${row("m1")}]}""").map { it.machineId })
    }

    @Test fun aBotAsksByItsOwnName() {
        val card = JsonCodec.decodeFromString(Interaction.serializer(), """{"id":"q1","machine_id":"m1","session_id":"side1","session_title":"Paint","kind":"question",
            "agent":"codex","bot":{"id":"b-1","name":"Helper","home":false}}""")
        assertEquals(SessionBot("b-1", "Helper"), card.bot)
        assertEquals("Helper", card.agentDisplayName)
        assertEquals("Codex", card.copy(bot = null).agentDisplayName)
    }

    @Test fun whatIsLeftOutHasQuietDefaults() {
        val bot = AgentBot.decodeList("""{"sessions":[{"id":"bot_a:endpoint","title":"mybot","bot":{"machineId":"studio","ask":"  ","sessionId":""}}]}""").single()
        assertEquals(AgentBot(id = "bot_a:endpoint", name = "mybot", machineId = "studio"), bot)
        assertNull(bot.chat)
    }

    @Test fun aRowThatCannotBeReadLeavesTheOthers() {
        val list = AgentBot.decodeList("""{"sessions":[7,{"id":"bot_x:endpoint","title":"No computer","bot":{}},
            {"id":"bot_y:endpoint","bot":{"machineId":"studio"}},{"title":"No id","bot":{"machineId":"studio"}},
            {"id":"bot_z:endpoint","title":"mybot","rankTimeMs":"soon","previewText":4,"bot":{"machineId":"studio","needsYou":-2,"status":7,"agent":null}}]}""")
        assertEquals(listOf(AgentBot(id = "bot_z:endpoint", name = "mybot", machineId = "studio")), list)
    }

    /** The codec is lenient: without this a proxy's sign-in page would read as a hub without bots and empty the section. */
    @Test fun whatIsNotTheHubsAnswerIsThrown() {
        for (body in listOf("<html>", "", "[]", "null")) assertThrows(body, Exception::class.java) { AgentBot.decodeList(body) }
    }

    @Test fun aStateOfANewerHubReadsAsIdle() {
        assertEquals(AgentBotStatus.entries.toList(), AgentBotStatus.entries.map { AgentBotStatus.fromWire(it.wire) })
        assertEquals(AgentBotStatus.Idle, AgentBotStatus.fromWire("dreaming"))
        assertEquals(AgentBotStatus.Idle, AgentBotStatus.fromWire(null))
    }

    /** The phone keeps the list as it is, for the next start ([AgentBots.bots]). */
    @Test fun theListSurvivesBeingKept() {
        val list = AgentBot.decodeList("""{"sessions":[$full]}""")
        assertEquals(list, JsonCodec.decodeFromString<List<AgentBot>>(JsonCodec.encodeToString(list)))
    }

    @Test fun theHubsAgentsEventIsKnown() {
        for (frame in listOf("""{"type":"agents.prefs"}""", """{"type":"agents","session_ids":[]}""", """{"type":"agents"}""", """{"type":"agents","session_ids":[4,"",null]}"""))
            assertEquals(frame, AgentsChangedEvent(), ServerEvent.decode(frame))
        val named = AgentsChangedEvent(setOf("bot_a:endpoint", "bot_b:endpoint"))
        assertEquals(named, ServerEvent.decode("""{"type":"agents","session_ids":["bot_a:endpoint","bot_b:endpoint"]}"""))
        for (event in listOf(AgentsChangedEvent(), named)) assertEquals(event, ServerEvent.decode(JsonCodec.encodeToString(ServerEventSerializer, event)))
    }

    /** A bot that was entered by hand is a row without a bot while it is free. A row whose bot cannot be read is neither. */
    @Test fun aRowThatNamesNoBotIsToldApartFromOneThatCannotBeRead() {
        val rows = """{"id":"by-hand","title":"Helper"},{"id":"lark:one","title":"Somebody","bot":null},{"id":"broken","title":"Helper","bot":{}},{"id":"odd","title":"Helper","bot":"yes"}"""
        assertEquals(AgentBotRows(AgentBot.decodeList("""{"sessions":[$full]}"""), setOf("by-hand", "lark:one")), AgentBot.decodeRows("""{"sessions":[$full,$rows]}"""))
        assertEquals(AgentBotRows(AgentBot.decodeList("""{"sessions":[$full]}""")), AgentBot.decodeRows("""{"session":$full}"""))
        assertEquals(AgentBotRows(others = setOf("by-hand")), AgentBot.decodeRows("""{"session":{"id":"by-hand","title":"Helper"}}"""))
        for (body in listOf("{}", """{"session":null}""", """{"sessions":null}""")) assertEquals(body, AgentBotRows(), AgentBot.decodeRows(body))
    }
}
