package persona.core.data

import kotlinx.serialization.Serializable
import persona.core.contracts.BotRef
import persona.core.contracts.OrcaOnly
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot

/**
 * What one hub said of the bots that are handled in Orca only (docs/android/android.md "A bot handled in Orca only").
 *
 * Its words come in several ways that overtake each other: rows that are read, sessions and cards that are pushed, requests
 * that are refused. A bot is held from the first of them that says so. It is let go by a row without the mark that was asked for
 * after that, or by a chat of it that was gone from the list and is back. A chat opens again only once the hub offers it too: in
 * the list, by its bot's row or among the bot's chats. What fails, is missing or is away says nothing and changes nothing.
 *
 * Not safe for concurrent use; [AgentBotsRepository] guards it.
 */
internal class OrcaOnlyBook(kept: Kept = Kept()) {
    /** What outlives the process. */
    @Serializable
    data class Kept(val bots: Set<BotRef> = emptySet(), val chats: List<Chat> = emptyList(), val rows: Map<String, BotRef> = emptyMap())

    /** A chat that is held, and whose it is where that is known. */
    @Serializable
    data class Chat(val machineId: String, val sessionId: String, val botId: String? = null) {
        val key: SessionKey get() = SessionKey(machineId, sessionId)
        val ref: BotRef? get() = botId?.let { BotRef(machineId, it) }
    }

    private val bots = kept.bots.toMutableSet()
    private val chats = kept.chats.associateByTo(LinkedHashMap()) { it.key }
    /** The rows that said a bot is blocked, by their ids: the same row without the mark says that it is free, whatever else is on it. */
    private val rows = kept.rows.toMutableMap()
    /** The held chats the list has been without since they are held: finding one there again is news. What was kept on disk is none. */
    private val gone = HashSet<SessionKey>()
    /** Whose chat a session is, as far as a list has said since the start: the row itself goes when the bot is blocked. */
    private val owners = HashMap<SessionKey, BotRef>()
    /** The bots' chats in the present list. */
    private var listed = emptyMap<SessionKey, SessionBot>()
    /** When the hub last had a word on a bot, or refused a chat, against its answers to an earlier question. */
    private val words = HashMap<BotRef, Long>()
    private val refusals = HashMap<SessionKey, Long>()
    private var clock = 0L

    val kept: Kept get() = Kept(bots.toSet(), chats.values.toList(), rows.toMap())
    /** The rows to ask for by themselves where the list does not have them. */
    val heldRows: Set<String> get() = rows.keys.toSet()
    val state: OrcaOnly get() = OrcaOnly(bots.toSet(), chats.keys.toSet())

    /** Taken before the hub is asked for something, and handed in with its answer. */
    fun ask(): Long = ++clock

    /** The chat was refused, or it or its card is marked: [bot] is whose chat it is, where that is known. */
    fun blocked(chat: SessionKey, bot: SessionBot? = null) {
        val ref = bot?.refOn(chat.machineId) ?: owners[chat] ?: chats[chat]?.ref
        if (chat.sessionId.isNotEmpty()) {
            refusals[chat] = ++clock
            hold(chat, ref)
        }
        if (ref != null) blocked(ref)
    }

    fun blocked(ref: BotRef) {
        words[ref] = ++clock
        holdBot(ref)
    }

    /** The bots' chats in the hub's present list, all of them that this phone has. */
    fun listed(rows: Map<SessionKey, SessionBot>) {
        val before = listed
        listed = rows
        for ((key, bot) in rows) {
            val ref = bot.refOn(key.machineId)
            if (ref != null) owners[key] = ref
            val held = chats[key]
            when {
                bot.blocked -> if (before[key]?.blocked != true) blocked(key, bot) else hold(key, ref)
                // Back in the list, or without the mark it had there: the hub offers it again.
                held != null && (key in gone || before[key]?.blocked == true) -> {
                    if (ref != null) { words[ref] = ++clock; letGo(ref) }
                    release(key)
                }
                ref != null && ref in bots -> hold(key, ref)
                held != null && ref != null && held.ref == ref -> release(key)
            }
        }
        chats.keys.filterTo(gone) { it !in rows }
        if (owners.size > OWNERS) owners.keys.retainAll { it in rows || it in chats }
    }

    /**
     * The bots' rows, as answered to a question of [asked]. A bot that is not among them stays as it is, unless the row that said it
     * is blocked is among the [others]: a bot that was entered by hand has a row without any bot while it is free.
     */
    fun read(answer: List<AgentBot>, asked: Long, others: Set<String> = emptySet()) {
        fun word(ref: BotRef, blocked: Boolean) {
            if ((words[ref] ?: 0) > asked) return
            words[ref] = asked
            if (blocked) holdBot(ref) else letGo(ref)
        }
        for (id in others) rows[id]?.let { word(it, blocked = false) }
        // A bot can have two rows, one found and one entered by hand, which change one after the other: blocked is the last word of an answer.
        for (row in answer.sortedBy(AgentBot::blocked)) {
            val ref = row.ref ?: continue
            word(ref, row.blocked)
            if (row.blocked && ref in bots) rows[row.id] = ref
        }
        // A row without the mark names chats the user may open, whoever's this phone took them for.
        for (row in answer) if (!row.blocked && row.ref !in bots) named(row.machineId, listOfNotNull(row.sessionId) + row.waiting.mapNotNull { it.sessionId }, asked)
    }

    /** The bots that are free again while a chat of theirs is still waited for. */
    fun awaited(): Set<BotRef> = chats.values.mapNotNullTo(HashSet()) { chat -> chat.ref?.takeIf { it !in bots } }

    /** The held chats that may be open again: their bot is free, or nobody has said whose they are, as they were refused while no list had them. */
    fun waiting(): List<SessionKey> = chats.values.filter { chat -> chat.ref.let { it == null || it !in bots } }.map { it.key }

    /**
     * The chat's own row, in answer to a question of [asked]: it says whose chat it is. The hub may still have it for a moment after the
     * block, so it offers the chat only if the bot has been said to be free since the chat was refused.
     */
    fun found(chat: SessionKey, bot: SessionBot, asked: Long) {
        val ref = bot.refOn(chat.machineId) ?: return
        owners[chat] = ref
        if (chat !in chats) return
        hold(chat, ref)
        val refused = refusals[chat] ?: 0
        if (!bot.blocked && ref !in bots && refused <= asked && (words[ref] ?: 0) > refused) release(chat)
    }

    /** The hub lists these [sessions] among the chats of [ref] that the user may open, in answer to a question of [asked]. */
    fun offered(ref: BotRef, sessions: List<String>, asked: Long) {
        if (ref !in bots && (words[ref] ?: 0) <= asked) named(ref.machineId, sessions, asked)
    }

    private fun named(machineId: String, sessions: List<String>, asked: Long) {
        for (session in sessions) SessionKey(machineId, session).let { if ((refusals[it] ?: 0) <= asked) release(it) }
    }

    private fun holdBot(ref: BotRef) {
        bots += ref
        for ((chat, owner) in owners) if (owner == ref) hold(chat, ref)
    }

    private fun hold(chat: SessionKey, ref: BotRef?) {
        chats[chat] = Chat(chat.machineId, chat.sessionId, ref?.botId ?: chats[chat]?.botId)
        if (chat !in listed) gone += chat
    }

    /** Of its chats those go too that the list still has; the others wait for the hub to offer them. */
    private fun letGo(ref: BotRef) {
        rows.values.removeAll { it == ref }
        if (bots.remove(ref)) chats.values.filter { it.ref == ref && listed[it.key]?.blocked == false }.forEach { release(it.key) }
    }

    private fun release(chat: SessionKey) {
        chats -= chat
        gone -= chat
        refusals -= chat
    }

    private fun SessionBot.refOn(machineId: String): BotRef? = id.takeIf(String::isNotEmpty)?.let { BotRef(machineId, it) }

    private companion object {
        const val OWNERS = 2_000
    }
}
