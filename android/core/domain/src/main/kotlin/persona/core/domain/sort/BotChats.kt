package persona.core.domain.sort

import persona.core.contracts.CoreText
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.BotChat
import persona.core.contracts.isGenericTitle

// One bot's chats (docs/android/android.md "A bot's chats"): how the picker groups them, what a card from one is called, and
// what became of an open main chat its bot has left.

/** [open] stands first, its main chat on top; what the bot ran by itself and what was closed are folded below. */
data class BotChatGroups(val open: List<BotChat>, val automatic: List<BotChat>, val closed: List<BotChat>)

/** A closed run is a closed chat. The hub's order, the main chat and then the newest activity, holds in each group. */
fun groupBotChats(chats: List<BotChat>): BotChatGroups {
    val (closed, live) = chats.partition(BotChat::closed)
    val (automatic, open) = live.partition { it.automatic && !it.home }
    return BotChatGroups(open, automatic, closed)
}

/**
 * The main chat that took the place of [shown], which this phone showed as its bot's main one. Null while the hub still
 * marks it so, while its row is not known (a kept list may be older than the page), and while no other is listed. The
 * bot's own row says it first, else a session the hub marks as that bot's main chat.
 */
fun replacedHome(shown: Session, bots: List<AgentBot>, sessions: List<Session>): SessionKey? {
    val owner = shown.bot?.takeIf { !it.home && it.id.isNotEmpty() } ?: return null
    val listed = sessions.asSequence().filter { it.machineId == shown.machineId && it.bot?.id == owner.id && it.bot?.home == true }.map(Session::key)
    return (sequenceOf(bots.owning(shown)?.chat) + listed).filterNotNull().firstOrNull { it != shown.key }
}

/**
 * The bot's main chat that gets the answer to a question asked in [chat], null when [chat] gets it or that is not certain.
 * The bot's computer decides as the answer reaches it: the chat that asked while it is open, else the open main one. Which it
 * is, the [chat]'s own row in the live list says by its status and nothing else does: the question's mark and the fold follow
 * it. Without that row, without an open main chat in the list or with [bots] that name another, nothing may be promised.
 */
fun mainChatAnsweredFor(chat: Session?, bots: List<AgentBot>, sessions: List<Session>): SessionKey? {
    val owner = chat?.bot?.takeIf { it.id.isNotEmpty() && !it.home }
    if (owner == null || chat.isLive) return null
    val bot = bots.owning(chat)
    if (bot?.status == AgentBotStatus.Unavailable) return null
    val open = sessions.filter { it.machineId == chat.machineId && it.bot?.id == owner.id && it.bot?.home == true && it.isLive }
    return open.map(Session::key).distinct().singleOrNull()?.takeIf { bot?.chat == null || bot.chat == it }
}

/**
 * [mainChatAnsweredFor] for a card: null for one that is no question, or that is answered elsewhere, and while its chat is
 * [reopening] by a message from this phone.
 */
fun Interaction.answeredInMainChat(bots: List<AgentBot>, sessions: List<Session>, reopening: Set<SessionKey>): SessionKey? =
    if (kind != "question" || isTerminalOnly || sessionKey in reopening) null
    else mainChatAnsweredFor(sessions.firstOrNull { it.key == sessionKey }, bots, sessions)

/**
 * A bot's waiting card as every screen names it; any other card as it is. Whose chat asks, whether it is the main one and
 * whether anybody has named it, the chat's own [row] in the live list says best. What it is called, only the hub's present
 * card may say: the hub can keep off a card a title the lists have, so the row's never stands in for it. For the eye only:
 * an answer is given to the hub's own card.
 */
fun Interaction.named(row: Session?): Interaction {
    val listed = row?.takeIf { GroupKeys.rawKey(it.key) == GroupKeys.rawKey(sessionKey) && it.bot != null }
    val bot = listed?.bot ?: bot ?: return this
    val unnamed = !bot.home && (bot.untitled || this.bot?.untitled == true)
    return copy(bot = bot, sessionTitle = when {
        unnamed -> listed?.let { CoreText.of(if (it.isLive) CoreText.Key.BotChatNew else CoreText.Key.BotChatEarlier).shown }
        else -> sessionTitle?.takeUnless(::isGenericTitle)
    })
}

/** What one line calls a bot's card: its chat by the card's title, without one the bot. Null only for a card that is no bot's. */
fun Interaction.botCardName(row: Session?): String? = named(row).let { card -> card.bot?.let { card.sessionTitle ?: it.name } }
