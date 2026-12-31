package persona.core.contracts

import java.io.IOException
import kotlinx.serialization.descriptors.PrimitiveKind
import kotlinx.serialization.descriptors.SerialDescriptor
import kotlinx.serialization.descriptors.SerialKind
import kotlinx.serialization.descriptors.StructureKind
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.generated.*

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

    /** A hub that sends no content for such a card and an older one that does: the same card here. It is the mark that says it, never what is missing. */
    @Test fun aCardWithoutItsContentIsTheSameAsOneWithIt() {
        val who = """"id":"ix-1","machine_id":"m1","session_id":"side1","kind":"question","created_at":"2030-01-01T00:00:00Z","manager":"main""""
        val content = ""","session_title":"SECRET","cwd":"/SECRET","summary":"SECRET","questions":[{"question":"SECRET","options":[{"label":"SECRET"}]}]"""
        fun bot(more: String) = ""","bot":{"id":"b-1","name":"Helper","home":false$more}"""
        val mark = ""","terminal_only":true,"answer_in":"orca"""" + bot(""","blocked":true""")
        val bare = JsonCodec.decodeFromString<Interaction>("{$who$mark}")
        assertEquals(bare, JsonCodec.decodeFromString<Interaction>("{$who$content$mark}"))
        assertEquals("and as one that was here before the block", bare, JsonCodec.decodeFromString<Interaction>("{$who$content${bot("")}}").inOrcaOnly())
        assertTrue(bare.isInOrcaOnly && bare.isTerminalOnly)
        assertEquals("Helper", bare.agentDisplayName)
        assertFalse("nothing in it and no mark", JsonCodec.decodeFromString<Interaction>("{$who${bot("")}}").isInOrcaOnly)
        assertFalse("answered elsewhere, but no mark", JsonCodec.decodeFromString<Interaction>("""{$who,"terminal_only":true,"answer_in":"orca"${bot("")}}""").isInOrcaOnly)
    }

    @Test fun aMarkedSessionStaysInTheListWithoutItsWords() {
        val session = JsonCodec.decodeFromString<Session>("""{"machine_id":"m1","session_id":"home1","title":"SECRET","status":"blocked","state":"needs_you","last_text":"SECRET",
            "asks":"SECRET","activity":"SECRET","queued":["SECRET"],"can_fork":true,"pending_interactions":1,"bot":{"id":"b-1","name":"Helper","home":true,"blocked":true}}""")
        assertFalse(JsonCodec.encodeToString(Session.serializer(), session).contains("SECRET"))
        assertEquals("Helper", session.displayTitle)
        assertEquals(listOf(AgentState.NeedsYou, 1, false), listOf(session.agentState, session.pendingInteractions, session.canFork))
    }

    /** A value for every field there is, each text saying where it stands. */
    private fun filled(of: SerialDescriptor, at: String, inside: List<String> = emptyList()): JsonElement = when (of.kind) {
        PrimitiveKind.STRING, SerialKind.ENUM -> JsonPrimitive("SECRET $at")
        PrimitiveKind.BOOLEAN -> JsonPrimitive(true)
        is PrimitiveKind -> JsonPrimitive(3)
        StructureKind.LIST -> JsonArray(listOf(filled(of.getElementDescriptor(0), at, inside)))
        StructureKind.MAP -> JsonObject(mapOf("SECRET $at" to filled(of.getElementDescriptor(1), at, inside)))
        else -> JsonObject(if (of.serialName in inside) emptyMap() else (0 until of.elementsCount).associate { i ->
            val name = of.getElementName(i)
            name to filled(of.getElementDescriptor(i), if (at.isEmpty()) name else "$at.$name", inside + of.serialName)
        })
    }

    private fun texts(of: JsonElement): Set<String> = when (of) {
        is JsonObject -> of.flatMapTo(HashSet()) { (key, value) -> texts(value) + texts(JsonPrimitive(key)) }
        is JsonArray -> of.flatMapTo(HashSet(), ::texts)
        is JsonPrimitive -> setOfNotNull(of.content.takeIf { "SECRET" in it }?.substringAfter("SECRET "))
    }

    /**
     * Every text of a session, those of later versions of the app included: a new one shows up here and is either taken away in
     * `Session.inOrcaOnly` or named below, because it says which session it is, where it stands or how it runs, and nothing of the chat.
     */
    @Test fun noTextOfASessionStaysButTheseFew() {
        val stays = setOf("machine_id", "session_id", "cwd", "tab_id", "workspace_id", "effort", "space_kind", "slot_id", "pane_id",
            "agent", "agent_label", "agent_surface", "source_kind", "source_thread_id", "source_instance_id", "parent_thread_id", "parent_session_id",
            "parent_machine_id", "root_session_id", "asking_parent_session_id", "folded_under", "folded_under_machine_id", "a2a_task_id", "subagent_origin",
            "folded_as", "folded_side", "parent_agent_id", "launcher", "model", "requested_model", "permission_mode",
            "pending_permission_mode", "reported_models", "efforts", "model_pick.channel", "model_pick.effort", "model_pick.launcher", "model_pick.model",
            "model_pick.runtime", "codex_route", "runtime", "service_tier", "host", "execution_machine_id", "manager", "space", "origin", "origin_ref",
            "opened_by", "channels", "tags", "space_id", "space_name", "space_role", "repo_root", "workspace_cwd", "worktree", "branch",
            "engine_history.session_id", "engine_history.agent", "withdrawn_queued_ids", "todo.id", "work.phase",
            "capabilities.permission_modes", "capabilities.stop_cause", "capabilities.takeover.reason", "capabilities.claude_takeover.reason",
            "archive_source.kind", "archive_source.action", "archive_source.client", "archive_source.device", "archive_source.tool", "archive_source.extension",
            "archive_source.session_id", "archive_source.todo_id")
        // What an agent can do, from fixed lists. Its view is looked at below, kind by kind.
        val lists = listOf("driver.", "service_tiers.", "view.")
        val full = JsonObject(filled(Session.serializer().descriptor, "").jsonObject + ("bot" to JsonCodec.parseToJsonElement("""{"id":"b-1","name":"Helper"}""")))
        val session = JsonCodec.decodeFromJsonElement(Session.serializer(), full)
        fun left(of: Session) = texts(JsonCodec.encodeToJsonElement(Session.serializer(), of)).filterNotTo(HashSet()) { text -> lists.any(text::startsWith) }
        assertTrue("the test fills them", left(session).size > stays.size)
        val shown = session.inOrcaOnly()
        assertEquals("take it away or name it", emptyList<String>(), (left(shown) - stays).sorted())
        assertEquals("gone", emptyList<String>(), (stays - left(shown)).sorted())
        assertEquals("a second time changes nothing", shown, shown.inOrcaOnly())
        val marked = JsonObject(full + ("bot" to JsonCodec.parseToJsonElement("""{"id":"b-1","name":"Helper","blocked":true}""")))
        assertEquals("nor does the hub's own mark leave more", shown, JsonCodec.decodeFromJsonElement(Session.serializer(), marked))
    }

    /** Why an agent is in its state: the question it stopped on is the chat's, a code and a time are not. */
    @Test fun noReasonOfAViewSaysWhatTheChatSays() {
        val kinds = listOf(ReasonCards.serializer(), ReasonTerminalDialog.serializer(), ReasonTurn.serializer(), ReasonBackground.serializer(), ReasonUnseen.serializer(),
            ReasonJustFinished.serializer(), ReasonAsks.serializer(), ReasonUsageLimit.serializer(), ReasonModel.serializer(), ReasonStartRefused.serializer(),
            ReasonRestartInterrupted.serializer(), ReasonSeen.serializer(), ReasonNotRunning.serializer(), ReasonHostUnknown.serializer())
        assertEquals("a new kind is looked at as well", AgentReason.KINDS.size, kinds.size)
        val reasons = AgentReason.KINDS.zip(kinds) { kind, of -> JsonObject(filled(of.descriptor, "").jsonObject + ("kind" to JsonPrimitive(kind))) } +
            JsonObject(mapOf("kind" to JsonPrimitive("newer"), "words" to JsonPrimitive("SECRET words")))
        val had = HashSet<String>()
        for (reason in reasons) {
            val view = JsonObject(mapOf("phase" to JsonPrimitive("done"), "counted" to JsonPrimitive(true), "rank" to JsonPrimitive(3), "reason" to reason))
            val session = JsonCodec.decodeFromJsonElement(Session.serializer(), JsonObject(mapOf("machine_id" to JsonPrimitive("m1"), "session_id" to JsonPrimitive("home1"),
                "view" to view, "bot" to JsonCodec.parseToJsonElement("""{"id":"b-1","name":"Helper"}"""))))
            had += texts(JsonCodec.encodeToJsonElement(Session.serializer(), session))
            val shown = session.inOrcaOnly()
            assertEquals("$reason", emptySet<String>(), texts(JsonCodec.encodeToJsonElement(Session.serializer(), shown)) - setOf("code", "resets_at"))
            assertEquals("its state, place and count stay", session.view!!.run { listOf(phase, counted, rank, this.reason?.kind) }, shown.view!!.run { listOf(phase, counted, rank, this.reason?.kind) })
        }
        assertTrue("the test fills them", had.containsAll(setOf("question", "words", "code")))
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
