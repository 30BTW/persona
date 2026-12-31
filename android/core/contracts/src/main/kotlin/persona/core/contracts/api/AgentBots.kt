package persona.core.contracts.api

import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.flowOf
import kotlinx.serialization.Serializable
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.longOrNull
import persona.core.contracts.BotRef
import persona.core.contracts.JsonCodec
import persona.core.contracts.OrcaOnly
import persona.core.contracts.SessionKey

/** What a bot is doing: a closed set the hub decides. A word this app does not know yet reads as [Idle]. */
enum class AgentBotStatus(val wire: String) {
    NeedsYou("needs_you"), Working("working"), Paused("paused"), Idle("idle"), Unavailable("unavailable");

    companion object {
        fun fromWire(value: String?): AgentBotStatus = entries.firstOrNull { it.wire == value } ?: Idle
    }
}

/**
 * One of the user's bots: a row of `GET /api/v1/agents/sessions` that carries `bot` (docs/protocol/protocol.md "Personal
 * Agent source status"). Its state, words and counts are the hub's; the app derives none of them.
 */
@Serializable
data class AgentBot(
    /** The row's id, the same through restarts and the bot's new chats. Its color goes by it on every client. */
    val id: String,
    val name: String,
    /** The computer it runs on, and that computer's name when the hub knows one. */
    val machineId: String,
    val machineName: String? = null,
    /** The session of its open chat; null while no list has it. */
    val sessionId: String? = null,
    /** What it runs, as `Session.agent`, and that agent's own name when the app does not know it, as `Session.agent_label`. */
    val agent: String? = null,
    val agentLabel: String? = null,
    /** What it is for, one line. */
    val purpose: String? = null,
    val status: AgentBotStatus = AgentBotStatus.Idle,
    /** Its items waiting on the user. */
    val needsYou: Int = 0,
    /** One plain line of the newest question waiting. */
    val ask: String? = null,
    /** Its chat's newest words, one plain line. */
    val preview: String? = null,
    /** Its last activity in epoch milliseconds; 0 when the hub does not say. */
    val activeAtMs: Long = 0,
    /** Its id on its own computer, what `Session.bot.id` says there; null from a hub that does not name it. */
    val botId: String? = null,
    /** Its chats can be listed and opened through the hub ([BotChats]). */
    val chatsAvailable: Boolean = false,
    /** The questions that wait, newest activity first, each in the chat that asked it. */
    val waiting: List<BotQuestion> = emptyList(),
    /** The user pinned it, on any client. */
    val pinned: Boolean = false,
    /** The user blocked its folder on its computer, so it is handled in Orca only ([OrcaOnly]). Absent says nothing. */
    val blocked: Boolean = false,
) {
    /** What its chats are asked for by; null while the hub offers none. */
    val target: BotTarget? get() = botId?.takeIf { chatsAvailable && !blocked }?.let { BotTarget(id, machineId, it) }

    /** Its open chat, the computer's ordinary Agent chat; null while there is none to open from here. */
    val chat: SessionKey? get() = sessionId?.takeUnless { blocked }?.let { SessionKey(machineId, it) }

    /** The row as it may be shown while the bot is handled in Orca only: its name, state, counts and place, without its words and chats. */
    fun inOrcaOnly(): AgentBot = copy(blocked = true, sessionId = null, ask = null, preview = null, chatsAvailable = false,
        waiting = waiting.map { BotQuestion(it.id, terminalOnly = true) })

    /** The row while only some of the bot's chats are handled in Orca only, those that [held] names: without what they say and which they are. */
    fun withoutChats(held: (SessionKey) -> Boolean): AgentBot {
        fun isHeld(session: String?) = session != null && held(SessionKey(machineId, session))
        val home = isHeld(sessionId)
        if (!home && waiting.none { isHeld(it.sessionId) }) return this
        val left = waiting.map { if (isHeld(it.sessionId)) BotQuestion(it.id, terminalOnly = true) else it }
        return copy(sessionId = sessionId.takeUnless { home }, preview = preview.takeUnless { home }, waiting = left, ask = ask?.takeIf { words -> left.any { it.ask == words } })
    }

    /** Which bot it is; null from a hub that does not name it, and never told by the name then. */
    val ref: BotRef? get() = botId?.let { BotRef(machineId, it) }

    companion object {
        /**
         * The bots in an answer of `GET /api/v1/agents/sessions`, in its order. Rows without `bot` are other personal Agents,
         * which this app does not list; a bot without a name or a computer is left out alone. Anything but a JSON object is
         * not the hub's answer (a proxy's sign-in page) and is thrown, so it never reads as a hub without bots.
         */
        fun decodeList(body: String): List<AgentBot> = decodeRows(body).bots

        /** The same list with the rows that name no bot, or the one row of `GET /api/v1/agents/sessions/{id}`. */
        fun decodeRows(body: String): AgentBotRows {
            val answer = JsonCodec.parseToJsonElement(body) as? JsonObject ?: throw SerializationException("Not a session list")
            val rows = (answer["sessions"] as? JsonArray) ?: listOfNotNull(answer["session"])
            return AgentBotRows(rows.mapNotNull(::of).distinctBy { it.machineId to it.id },
                rows.mapNotNullTo(LinkedHashSet()) { row -> (row as? JsonObject)?.takeIf { (it["bot"] ?: JsonNull) == JsonNull }?.text("id") })
        }

        private fun of(element: JsonElement): AgentBot? {
            val row = element as? JsonObject ?: return null
            val bot = row["bot"] as? JsonObject ?: return null
            return AgentBot(
                id = row.text("id") ?: return null,
                name = row.text("title") ?: return null,
                machineId = bot.text("machineId") ?: return null,
                machineName = bot.text("machineName"),
                sessionId = bot.text("sessionId"),
                botId = bot.text("botId"),
                chatsAvailable = bot.flag("chatsAvailable"),
                blocked = bot.flag("blocked"),
                waiting = (bot["waiting"] as? JsonArray).orEmpty().mapNotNull { value ->
                    val question = value as? JsonObject ?: return@mapNotNull null
                    BotQuestion(
                        id = question.text("id") ?: return@mapNotNull null,
                        sessionId = question.text("sessionId"),
                        chatTitle = question.text("chatTitle"),
                        ask = question.text("ask"),
                        closed = question.flag("closed"),
                        terminalOnly = question.flag("terminalOnly"),
                    )
                }.distinctBy { it.id },
                agent = bot.text("agent"),
                agentLabel = bot.text("agentLabel"),
                purpose = bot.text("purpose"),
                status = AgentBotStatus.fromWire(bot.text("status")),
                needsYou = (bot["needsYou"] as? JsonPrimitive)?.intOrNull?.coerceAtLeast(0) ?: 0,
                ask = bot.text("ask"),
                preview = row.text("previewText"),
                activeAtMs = (row["rankTimeMs"] as? JsonPrimitive)?.longOrNull?.coerceAtLeast(0) ?: 0,
            ).let { if (it.blocked) it.inOrcaOnly() else it }
        }

        private fun JsonObject.flag(key: String): Boolean =
            (this[key] as? JsonPrimitive)?.takeUnless { it.isString }?.booleanOrNull == true

        private fun JsonObject.text(key: String): String? =
            (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty)
    }
}

/** What a hub answered of its rows: the [bots], and by their ids the [others], which are there and name no bot. */
data class AgentBotRows(val bots: List<AgentBot> = emptyList(), val others: Set<String> = emptySet())

/** Reads the bots one hub lists; none from a hub that has no such list. */
fun interface AgentBotsApi {
    suspend fun read(): AgentBotRows

    /** One row by its [id], also one that the list leaves out because the user took it off; nothing where there is none. */
    suspend fun row(id: String): AgentBotRows = AgentBotRows()

    /** The rows the user pinned (`GET /api/v1/agents/prefs`), by [AgentBot.id]. */
    suspend fun pins(): Set<String> = emptySet()
}

/** The bots of the paired hubs. */
interface AgentBots {
    /** As last listed, kept on this phone, so a page draws them before any answer. */
    val bots: Flow<List<AgentBot>>

    /** True once this phone's cached bot snapshot has finished restoring, so startup never flashes bot Home Chats twice. */
    val restored: Flow<Boolean> get() = flowOf(true)

    /**
     * The closed chats a message from this phone is opening again. From the tap on Send until the hub lists such a chat as open
     * nobody here knows whether it takes the answers to its questions.
     */
    val reopening: Flow<Set<SessionKey>> get() = flowOf(emptySet())

    /** What the user handles in Orca only, kept on this phone: known until the hub says otherwise, not by a read that fails. */
    val orcaOnly: Flow<OrcaOnly> get() = flowOf(OrcaOnly())

    /**
     * Keeps [bots] current for as long as it runs, while a page shows them: it reads the list now, after a reconnect and
     * whenever the hub says it changed. A read that fails keeps what is there.
     */
    suspend fun follow()
}
