package persona.core.data

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.SessionKey
import persona.core.contracts.api.BotChat
import persona.core.contracts.api.BotChatList
import persona.core.contracts.api.BotChatStart
import persona.core.contracts.api.BotChatUnresolved
import persona.core.contracts.api.BotChats
import persona.core.contracts.api.BotChatsApi
import persona.core.contracts.api.BotTarget
import persona.core.contracts.api.OneShotOperationKind
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.isBotBlocked

/**
 * One hub's bot chats (docs/android/android.md "A bot's chats"). A start is claimed on disk before it is asked for and
 * keeps that id through every retry, so a double tap, a lost answer or a restart of the app asks for the same chat. It
 * runs in the pairing's scope: a page that goes away neither stops it nor starts it again.
 */
class BotChatsRepository(
    private val api: BotChatsApi,
    private val journal: OneShotOperationJournal,
    private val scope: CoroutineScope,
    /** Hears of a bot the hub refuses because it is handled in Orca only. */
    private val onBlocked: suspend (BotTarget) -> Unit = {},
) : BotChats {
    private val starting = HashMap<BotTarget, CompletableDeferred<SessionKey>>()

    override suspend fun list(target: BotTarget): BotChatList = heard(target) { api.list(target) }

    override suspend fun open(target: BotTarget, chat: BotChat): SessionKey =
        chat.sessionId?.let { SessionKey(target.machineId, it) } ?: heard(target) { api.open(target, chat.chatId) }

    private suspend fun <T> heard(target: BotTarget, ask: suspend () -> T): T = try { ask() }
        catch (cancelled: CancellationException) { throw cancelled }
        catch (failure: Exception) {
            if (isBotBlocked(failure)) onBlocked(target)
            throw failure
        }

    override suspend fun create(target: BotTarget): SessionKey = synchronized(starting) {
        // One that has ended is not joined: a tap right after a failure asks again.
        starting[target]?.takeUnless { it.isCompleted } ?: CompletableDeferred<SessionKey>().also { answer ->
            starting[target] = answer
            scope.launch(Dispatchers.IO) {
                try {
                    answer.complete(start(target))
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (failure: Exception) {
                    answer.completeExceptionally(failure)
                }
            }.invokeOnCompletion { ended ->
                synchronized(starting) { if (starting[target] === answer) starting.remove(target) }
                // The pairing ended before the hub answered.
                answer.completeExceptionally(ended ?: CancellationException("Pairing changed"))
            }
        }
    }.await()

    private suspend fun start(target: BotTarget): SessionKey {
        if (target.kept(OneShotOperationKind.BotChatUnresolved) != null) throw BotChatUnresolved()
        val (claim, firstAttempt) = journal.claim(OneShotOperationKind.BotChat, target.machineId, target.place)
        try {
            return heard(target) { api.create(target, claim.id) }
        } catch (failure: Exception) {
            when (hubCodedFailure(failure)?.status) {
                // Refused at its first attempt: that id is done, and nothing came of it. After an attempt nobody knows the end
                // of, a refusal says only what holds now (the computer is away, a permission changed): the chat may be there,
                // so the id stays, for this bot alone, until the user tries it again.
                400, 403, 404 -> if (firstAttempt) withContext(NonCancellable) { journal.forget(claim) }
                // That id is done too. The mark comes first, so nothing can start by itself in between.
                409 -> {
                    withContext(NonCancellable) {
                        journal.claim(OneShotOperationKind.BotChatUnresolved, target.machineId, target.place)
                        journal.forget(claim)
                    }
                    throw BotChatUnresolved(failure)
                }
                // Not known yet: the same id joins what may still be running.
                else -> Unit
            }
            throw failure
        }
    }

    override suspend fun earlier(target: BotTarget): BotChatStart? = when {
        target.kept(OneShotOperationKind.BotChatUnresolved) != null -> BotChatStart.Unresolved
        target.kept(OneShotOperationKind.BotChat) != null -> BotChatStart.Unconfirmed
        else -> null
    }

    override suspend fun accepted(target: BotTarget) = withContext(NonCancellable) {
        for (kind in listOf(OneShotOperationKind.BotChat, OneShotOperationKind.BotChatUnresolved)) target.kept(kind)?.let { journal.forget(it) }
    }

    private suspend fun BotTarget.kept(kind: OneShotOperationKind) = journal.find(kind, machineId, place)

    /** The bot on its computer, as the journal names it; a row's id holds no space. */
    private val BotTarget.place: String get() = "$rowId $botId"
}
