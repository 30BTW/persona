package persona.core.contracts

import kotlinx.serialization.Serializable
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.hubCodedFailure

// A bot whose folder the user blocked on its computer is handled in Orca only (#51008, docs/android/android.md "A bot
// handled in Orca only"). The hub says so with `bot.blocked` on the bot's row, its sessions and its cards, or refuses with
// [BotBlockedCode]. Nothing else means it: not a missing field, an empty list, a computer that is away or another refusal.

/** The hub's refusal of what is done with such a bot: HTTP 403, or the `error` frame a subscription to its chat gets. */
const val BotBlockedCode = "bot_blocked"

/** This phone's own refusal, before anything is sent: the hub would give the same answer. */
class BotInOrcaException : Exception("This bot is handled in Orca only"), HubCodedFailure {
    override val status: Int get() = 403
    override val code: String get() = BotBlockedCode
    override val delivered: String get() = "none"
}

/** Whether [error] is that refusal, the hub's or this phone's. Any other 403 is none. */
fun isBotBlocked(error: Throwable): Boolean = hubCodedFailure(error)?.let { it.status == 403 && it.code == BotBlockedCode } == true

/** One bot by what it is: its id on its computer. The same id on another computer, or the same name, is another bot. */
@Serializable
data class BotRef(val machineId: String, val botId: String)

/** What is handled in Orca only as far as this phone knows: the [bots], and their [chats] until the hub offers each again. */
data class OrcaOnly(val bots: Set<BotRef> = emptySet(), val chats: Set<SessionKey> = emptySet()) {
    val isEmpty: Boolean get() = bots.isEmpty() && chats.isEmpty()

    /** [bot] is whose chat it is, where the page or the card knows. */
    fun holds(chat: SessionKey, bot: SessionBot? = null): Boolean =
        chat in chats || bot != null && (bot.blocked || bot.id.isNotEmpty() && BotRef(chat.machineId, bot.id) in bots)
}

/** The card is handled in Orca only: it waits there, and says here no more than whose it is. */
val Interaction.isInOrcaOnly: Boolean get() = bot?.blocked == true

/**
 * The card as it may be shown while its bot is handled in Orca only: the same one in the same place, to read only, without
 * what it asks. Made from nothing but what says which card it is, so a field added later stays out by itself.
 */
fun Interaction.inOrcaOnly(): Interaction = Interaction(
    id = id, machineId = machineId, sessionId = sessionId, kind = kind, createdAt = createdAt, expiresAt = expiresAt,
    foldedUnder = foldedUnder, foldedUnderMachineId = foldedUnderMachineId, foldedAs = foldedAs, foldedSide = foldedSide,
    agent = agent, agentLabelHint = agentLabelHint, manager = manager, delegating = delegating, noHandBack = noHandBack,
    mirrorOf = mirrorOf, terminalOnly = true, answerIn = "orca", bot = (bot ?: SessionBot()).copy(blocked = true),
)

/** The session as a list may show it then: the bot's chat with its state, without its words and with nothing to do in it. */
fun Session.inOrcaOnly(): Session = copy(
    title = bot?.name?.takeIf(String::isNotEmpty) ?: title, bot = (bot ?: SessionBot()).copy(blocked = true, untitled = false),
    lastText = null, asks = null, activity = null, attentionReason = null, suggestion = null, queued = null, queuedRelayed = null,
    background = null, backgroundEnded = null, workflows = null, workflowProgress = null, subagents = null, loop = null, goal = null,
    plan = null, compaction = null, canFork = false,
)
