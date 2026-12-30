package persona.core.data

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.AgentsChangedEvent
import persona.core.contracts.Hello
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.AgentBotsApi
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.OutboxMessage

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
    sessions: Flow<List<Session>> = flowOf(emptyList()),
) : AgentBots {
    private val state = MutableStateFlow<List<AgentBot>>(emptyList())
    override val bots: Flow<List<AgentBot>> = state.asStateFlow()
    private val restoredState = MutableStateFlow(snapshots == null)
    override val restored: Flow<Boolean> = restoredState.asStateFlow()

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
            snapshots.restore<List<AgentBot>>(SNAPSHOT_KEY)?.let { state.value = it }
        } finally {
            restoredState.value = true
        }
    }

    override suspend fun follow() = withContext(Dispatchers.IO) {
        coroutineScope {
            restoredJob.await()
            // A burst of changes is one more read, not one each; one that comes during a read is read after it.
            val due = Channel<Unit>(Channel.CONFLATED).apply { trySend(Unit) }
            launch(start = CoroutineStart.UNDISPATCHED) {
                connection.events.collect { if (it === AgentsChangedEvent || it is Hello) due.trySend(Unit) }
            }
            for (request in due) {
                quietly { read() }
                delay(gapMillis)
            }
        }
    }

    private suspend fun read() {
        val read = api.read()
        // Pins only order the rows: one that cannot be read keeps the order as it was, and never the rows themselves.
        val known = state.value.filter(AgentBot::pinned).mapTo(HashSet(), AgentBot::id)
        var pins: Set<String> = known
        if (read.isNotEmpty()) quietly { pins = api.pins() }
        val listed = read.map { it.copy(pinned = it.id in pins) }
        if (listed == state.value) return
        state.value = listed
        snapshots.save(SNAPSHOT_KEY, listed)
    }

    internal companion object {
        const val SNAPSHOT_KEY = "agent-bots"
        /** The least time between two reads while changes keep coming. */
        const val READ_GAP_MILLIS = 1_000L
    }
}
