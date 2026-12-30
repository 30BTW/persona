package persona.core.contracts.api

import kotlinx.serialization.Serializable
import persona.core.contracts.SessionKey

// The chats of one native bot (docs/android/android.md "A bot's chats"). The hub lists, opens and starts them; every
// answer names the bot it is about, and one about another bot or computer is refused, never opened.

/** One bot: its row on the hub, the computer it lives on and its id there. The three are independent; all must match. */
@Serializable
data class BotTarget(val rowId: String, val machineId: String, val botId: String)

/** A question of a bot that waits for the user, in the chat that asked it. */
@Serializable
data class BotQuestion(
    val id: String,
    /** The session that asked; null while no list has it, so it cannot be opened from here. */
    val sessionId: String? = null,
    val chatTitle: String? = null,
    val ask: String? = null,
    /** The chat was closed on its computer; it still opens when it has a session. */
    val closed: Boolean = false,
    /** Only the app the bot lives in takes the answer. */
    val terminalOnly: Boolean = false,
)

@Serializable
data class BotChat(
    val chatId: String,
    /** The session it opens as; null for a closed chat that has to be opened first ([canOpen]). */
    val sessionId: String? = null,
    val title: String? = null,
    /** The bot's one main chat. */
    val home: Boolean = false,
    /** A run the bot started by itself. */
    val automatic: Boolean = false,
    val closed: Boolean = false,
    val canOpen: Boolean = false,
    val lastActiveMs: Long = 0,
) {
    val reachable: Boolean get() = sessionId != null || canOpen
}

/** A bot's chats as one read answered. Only a fresh list says whether a chat may be started ([canCreate]). */
data class BotChatList(val target: BotTarget, val chats: List<BotChat>, val canCreate: Boolean = false)

/** What is left of a bot's last new chat that never reached its page. */
enum class BotChatStart {
    /** No answer yet: trying again finishes the same one. */
    Unconfirmed,
    /** Ended, and the hub cannot tell whether there is a chat: only the user can, by the list. */
    Unresolved,
}

/** The hub cannot tell what became of a start. That start is over; [BotChats.create] makes no other until the user asks for one. */
class BotChatUnresolved(cause: Throwable? = null) : Exception("The new chat is unresolved", cause)

/** The hub's side of a bot's chats, for one pairing. */
interface BotChatsApi {
    suspend fun list(target: BotTarget): BotChatList
    /** Opens a closed chat and answers its session. */
    suspend fun open(target: BotTarget, chatId: String): SessionKey
    /** Starts a chat. The same [clientId] never starts a second one, whatever became of the first answer. */
    suspend fun create(target: BotTarget, clientId: String): SessionKey
}

interface BotChats {
    suspend fun list(target: BotTarget): BotChatList

    /** The session of [chat], opening it on its computer first when it has none. */
    suspend fun open(target: BotTarget, chat: BotChat): SessionKey

    /**
     * Starts a chat with the bot, or finishes the start that has no answer yet: a second call while one runs joins it,
     * and a failure, a lost answer, a reconnect or a restart of the app keep the start's identity until [accepted]. A
     * refusal ends the start only at its first attempt: after one without an answer it does not tell that no chat was made.
     * Throws [BotChatUnresolved], now and on every later call, once the hub cannot tell what became of it.
     */
    suspend fun create(target: BotTarget): SessionKey

    /** What is left of this bot's last start; null when nothing is and [create] starts a new one. */
    suspend fun earlier(target: BotTarget): BotChatStart?

    /** The page shows the chat a start answered, or the user chose to go on without it: the next [create] starts a new one. */
    suspend fun accepted(target: BotTarget)
}
