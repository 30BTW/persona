package persona.core.data

import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.async
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import persona.core.contracts.AgentsChangedEvent
import persona.core.contracts.BotBlockedCode
import persona.core.contracts.BotRef
import persona.core.contracts.ErrorEvent
import persona.core.contracts.Hello
import persona.core.contracts.Interaction
import persona.core.contracts.OrcaOnly
import persona.core.contracts.Session
import persona.core.contracts.SessionsListEvent
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotRows
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.AgentBotsApi
import persona.core.contracts.api.BotChat
import persona.core.contracts.api.BotChatsApi
import persona.core.contracts.api.BotTarget
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.isInOrcaOnly

/**
 * One hub's bots (docs/android/android.md "Bots"). The last answer is kept with the pairing, so a page draws it before the
 * hub answers, and the list is read only while a page follows it: a phone that shows no bots asks for none.
 */
class AgentBotsRepository(
    private val api: AgentBotsApi,
    private val connection: HubConnection,
    scope: CoroutineScope,
    private val snapshots: ListSnapshotStore? = null,
    private val gapMillis: Long = READ_GAP_MILLIS,
    outbox: Flow<List<OutboxMessage>> = flowOf(emptyList()),
    /** From the kept list on, never the empty one before it: a bot's chat that comes back to it is news. */
    sessions: Flow<List<Session>> = flowOf(emptyList()),
    cards: Flow<List<Interaction>> = flowOf(emptyList()),
    /** The chats the hub refused as handled in Orca only, whatever was asked of them. */
    refusals: Flow<SessionKey> = emptyFlow(),
    /** Lists a bot's chats, to see that one is open again which is outside the list of sessions. */
    private val chats: BotChatsApi? = null,
    /** The bot on a session's own row, for a chat that no list here has; null while the hub does not have that row. */
    private val owner: suspend (SessionKey) -> SessionBot? = { null },
) : AgentBots {
    private val state = MutableStateFlow<List<AgentBot>>(emptyList())
    override val bots: Flow<List<AgentBot>> = state.asStateFlow()
    private val restoredState = MutableStateFlow(snapshots == null)
    override val restored: Flow<Boolean> = restoredState.asStateFlow()

    private val heldState = MutableStateFlow(OrcaOnly())
    override val orcaOnly: StateFlow<OrcaOnly> = heldState.asStateFlow()
    private val knownState = MutableStateFlow(OrcaOnly().takeIf { snapshots == null })
    /** [orcaOnly] for what shows words of sessions this phone keeps: null until it has read which of them it may show. */
    val known: StateFlow<OrcaOnly?> = knownState.asStateFlow()
    private val lock = Mutex()
    private var book = OrcaOnlyBook()
    /** The rows as the hub last gave them, and which question they answered: a slower answer to an earlier one is dropped. */
    private var rows = emptyList<AgentBot>()
    private var answered = 0L

    /** The rows that changed since they were last read, by their ids. */
    private val changed = LinkedHashSet<String>()
    private fun changed(rows: Set<String>) = synchronized(changed) {
        changed += rows
        while (changed.size > CHANGED) changed.remove(changed.first())
    }

    /** Wants the bots' rows, whoever follows: a word about one chat leaves open whether its bot is held. */
    private val doubts = Channel<Unit>(Channel.CONFLATED)

    private val reopeningState = MutableStateFlow<Set<SessionKey>>(emptySet())
    override val reopening: Flow<Set<SessionKey>> = reopeningState.asStateFlow()

    init {
        val _ = scope.launch {
            combine(outbox, sessions) { sent, listed -> sent.mapTo(HashSet()) { it.session } to listed }.collect { (sending, listed) ->
                val (open, closed) = listed.filter { it.bot != null }.partition(Session::isLive)
                reopeningState.update { before ->
                    before - open.mapTo(HashSet(), Session::key) + closed.map(Session::key).filter { it in sending }
                }
            }
        }
    }

    private val restoredJob = scope.async {
        try {
            lock.withLock {
                snapshots.restore<OrcaOnlyBook.Kept>(ORCA_ONLY_KEY)?.let { book = OrcaOnlyBook(it) }
                snapshots.restore<List<AgentBot>>(SNAPSHOT_KEY)?.let { rows = it }
                show()
            }
        } finally {
            if (knownState.value == null) knownState.value = heldState.value
            restoredState.value = true
        }
    }

    init {
        val _ = scope.launch {
            sessions.map { list -> list.mapNotNull { row -> row.bot?.let { row.key to it } }.toMap() }.distinctUntilChanged().collect { note { listed(it) } }
        }
        val _ = scope.launch {
            var told = emptySet<Pair<String, String?>>()
            cards.collect { list ->
                // Each once: a card this phone still has with the mark is no new word on its bot.
                val marked = list.filter(Interaction::isInOrcaOnly)
                val news = marked.filter { it.id to it.createdAt !in told }
                told = marked.mapTo(HashSet()) { it.id to it.createdAt }
                if (news.isNotEmpty()) note { news.forEach { blocked(it.sessionKey, it.bot) } }
            }
        }
        val _ = scope.launch { refusals.collect(::refused) }
        val _ = scope.launch(start = CoroutineStart.UNDISPATCHED) {
            connection.events.collect { event ->
                if (event is ErrorEvent && event.code == BotBlockedCode) event.sessionKey?.let { refused(it) }
                // Also while no page follows: the next one that does asks for them.
                if (event is AgentsChangedEvent) changed(event.rows)
                if (event is Hello) doubts.trySend(Unit)
            }
        }
        val _ = scope.launch {
            restoredJob.await()
            for (doubt in doubts) if (lock.withLock { book.doubt }) { quietly { read() }; delay(gapMillis) }
        }
    }

    /** The hub refused something for [chat] with [BotBlockedCode]. */
    suspend fun refused(chat: SessionKey) = note { blocked(chat) }

    /** The hub refused to list, open or start the chats of [target]. */
    suspend fun refused(target: BotTarget) = note { blocked(BotRef(target.machineId, target.botId)) }

    private suspend fun note(word: OrcaOnlyBook.() -> Unit) {
        restoredJob.await()
        lock.withLock {
            val before = book.kept
            book.word()
            if (book.kept != before) { show(); snapshots.save(ORCA_ONLY_KEY, book.kept) }
            if (book.doubt) doubts.trySend(Unit)
        }
    }

    /** Under [lock]: the rows as they may be shown. One that has not been read again since its bot was held says what it said before. */
    private fun show() {
        val held = book.state
        heldState.value = held
        knownState.value = held
        state.value = rows.map { row -> if (row.blocked) row else if (row.ref in held.bots) row.inOrcaOnly() else row.withoutChats(held.chats::contains) }
    }

    override suspend fun follow() = withContext(Dispatchers.IO) {
        coroutineScope {
            restoredJob.await()
            // A burst of changes is one more read, not one each; one that comes during a read is read after it.
            val due = Channel<Unit>(Channel.CONFLATED).apply { trySend(Unit) }
            // A held chat is asked for when its bot was let go, when the list of sessions changed, and at a start: not with every change of a bot.
            val offers = Channel<Unit>(Channel.CONFLATED)
            val anew = AtomicBoolean(true)
            launch(start = CoroutineStart.UNDISPATCHED) {
                connection.events.collect { event ->
                    if (event is AgentsChangedEvent) changed(event.rows)
                    if (event is Hello) anew.set(true)
                    if (event is AgentsChangedEvent || event is Hello) due.trySend(Unit)
                    if (event is SessionsListEvent) offers.trySend(Unit)
                }
            }
            launch {
                for (request in offers) {
                    quietly { reopen() }
                    delay(gapMillis)
                }
            }
            for (request in due) {
                quietly { if (read() or anew.getAndSet(false)) offers.trySend(Unit) }
                delay(gapMillis)
            }
        }
    }

    /** Whether a bot was let go. */
    private suspend fun read(): Boolean {
        val named = synchronized(changed) { changed.toSet().also { changed.clear() } }
        val asked = lock.withLock { book.askRows() }
        val read = try { api.read() } catch (failure: Exception) {
            changed(named)
            withContext(NonCancellable) { lock.withLock { book.unanswered() } }
            throw failure
        }
        // Pins only order the rows: one that cannot be read keeps the order as it was, and never the rows themselves.
        val known = lock.withLock { rows.filter(AgentBot::pinned).mapTo(HashSet(), AgentBot::id) }
        var pins: Set<String> = known
        if (read.bots.isNotEmpty()) quietly { pins = api.pins() }
        val listed = read.bots.map { it.copy(pinned = it.id in pins) }
        var free = false
        val alone = lock.withLock {
            if (asked >= answered) {
                answered = asked
                val before = book.kept
                free = book.read(listed, asked, read.others).isNotEmpty()
                val changed = listed != rows
                rows = listed
                show()
                if (changed) snapshots.save(SNAPSHOT_KEY, listed)
                if (book.kept != before) snapshots.save(ORCA_ONLY_KEY, book.kept)
            }
            named + book.heldRows
        } - listed.mapTo(HashSet(), AgentBot::id) - read.others
        // The list leaves out what the user took off it; a chat of such a bot can be open all the same.
        for (id in alone) {
            val since = lock.withLock { book.ask() }
            var row: AgentBotRows? = null
            quietly { row = api.row(id) }
            row?.let { note { if (read(it.bots, since, it.others).isNotEmpty()) free = true } } ?: changed(setOf(id))
        }
        return free
    }

    /** The list of sessions need not have every chat of a bot that is free again: the bot's own list has it, or the chat's own row. */
    private suspend fun reopen() {
        val awaited = lock.withLock { val refs = book.awaited(); rows.filter { it.ref in refs }.mapNotNull(AgentBot::target) }
        for (target in awaited) quietly {
            val since = lock.withLock { book.ask() }
            val offered = chats?.list(target)?.chats.orEmpty().mapNotNull(BotChat::sessionId)
            note { offered(BotRef(target.machineId, target.botId), offered, since) }
        }
        for (chat in lock.withLock { book.waiting() }) quietly {
            val since = lock.withLock { book.ask() }
            owner(chat)?.let { bot -> note { found(chat, bot, since) } }
        }
    }

    internal companion object {
        const val SNAPSHOT_KEY = "agent-bots"
        const val ORCA_ONLY_KEY = "bots-in-orca"
        /** The least time between two reads while changes keep coming. */
        const val READ_GAP_MILLIS = 1_000L
        private const val CHANGED = 500
    }
}
