package persona.core.data

import android.content.Context
import persona.core.contracts.HubScope
import persona.core.contracts.Item
import persona.core.contracts.OrcaOnly
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.agentReadVersion
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubPreferences
import persona.core.contracts.api.HubPreferencesTransport
import persona.core.contracts.inOrcaOnly
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.flow.filterNotNull
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.stateIn
import java.io.File

/** Pairing-scoped lifetime; callers replace the entire owner when switching hubs. */
class ChatDataRepositories internal constructor(
    items: ChatItemsCache,
    snapshotDirectory: File,
    transport: ChatTransport,
    connection: HubConnection,
    parentScope: CoroutineScope,
    foreground: StateFlow<Boolean>,
    preferenceTransport: HubPreferencesTransport?,
    private val ownedDatabase: ItemsDatabase? = null,
    private val legacyDirectory: File? = null,
    transcript: (suspend (SessionKey, List<Item>) -> Unit)? = null,
    awaitingTranscript: Flow<Set<SessionKey>> = emptyFlow(),
    reconcileHeldRetries: (suspend (Session, Session) -> Unit)? = null,
    continuityFactory: (String, (ContinuityAdapter.Applied) -> Unit) -> ContinuityAdapter = ContinuityAdapters::create,
    /** The hub can have bots, so nothing kept here is shown before [connectBots] says which of it may be. */
    bots: Boolean = true,
) {
    /** Reuses the pairing's database and lifetime; closing a view never discards its cache. */
    constructor(
        data: ScopedHubData,
        transport: ChatTransport,
        connection: HubConnection,
        foreground: StateFlow<Boolean>,
        preferenceTransport: HubPreferencesTransport? = null,
        reconcileHeldRetries: (suspend (Session, Session) -> Unit)? = null,
        continuityFactory: (String, (ContinuityAdapter.Applied) -> Unit) -> ContinuityAdapter = ContinuityAdapters::create,
    ) : this(data.items, File(data.noBackupDirectory, "lists"), transport, connection, data.coroutineScope,
        foreground, preferenceTransport, transcript = data.messages::observeTranscript,
        awaitingTranscript = data.messages.awaitingTranscript, reconcileHeldRetries = reconcileHeldRetries,
        continuityFactory = continuityFactory) {
        data.checkActive()
        data.openWindowReconciliation.register(scope, chats::reconcileOpened)
        data.messages.connectActivity { key ->
            sessions.sessions.value.firstOrNull { it.key == key }?.status in setOf("working", "blocked")
        }
        data.messages.connectSendReceipts(connection, sessions.sessions, chats::withSendSubscription)
    }

    @Deprecated("Assemble with ScopedHubData so all stores share the pairing lifetime")
    constructor(
        context: Context,
        hubScope: HubScope,
        transport: ChatTransport,
        connection: HubConnection,
        parentScope: CoroutineScope,
        foreground: StateFlow<Boolean>,
        preferenceTransport: HubPreferencesTransport? = null,
    ) : this(openLegacyCache(context, hubScope), legacyDirectory(context, hubScope),
        hubScope, transport, connection, parentScope, foreground, preferenceTransport)

    private constructor(
        database: ItemsDatabase,
        directory: File,
        hubScope: HubScope,
        transport: ChatTransport,
        connection: HubConnection,
        parentScope: CoroutineScope,
        foreground: StateFlow<Boolean>,
        preferenceTransport: HubPreferencesTransport?,
    ) : this(SessionItemsCache(database, hubScope), File(directory, "lists"), transport, connection, parentScope,
        foreground, preferenceTransport, database, directory, bots = false)

    private val job = SupervisorJob(parentScope.coroutineContext[Job])
    private val scope = CoroutineScope(parentScope.coroutineContext + job + Dispatchers.IO)
    val snapshots = ListSnapshotStore(snapshotDirectory)
    val sessions = HubSessionsRepository(transport, connection, scope, snapshots, reconcileHeldRetries)
    val preferences = preferenceTransport?.let { remote ->
        HubPreferencesRepository(remote, scope, snapshots) { path ->
            sessions.sessions.value.firstOrNull { it.key.path == path }?.let { session ->
                session.spaceName?.let { "${session.machineId}/$it" }
            }
        }
    }
    val interactions = HubInteractionCenter(transport, connection, scope, snapshots, sessions.sessions)
    /** Null until this phone has read what it kept of it. */
    private val orcaOnly = MutableStateFlow(OrcaOnly().takeUnless { bots })
    /** Pairing-scoped settlement tracker for recorded to-do answers (`todo_send_state`, #25289 / #25446). */
    val todoSendReceipts = TodoSendStateRepository(connection, scope)
    /**
     * [sessions] as the pages show them: an agent whose card was just answered here is at work (#4525), and a chat that is
     * handled in Orca only, while the list still has it, is without its words. Until that is known there is no row at all.
     */
    val shownSessions: StateFlow<List<Session>> = shownInOrcaOnly(agentViewedSessions(answeredSessions(sessions.sessions, interactions),
        interactions.pending, preferences?.preferences?.map { it.mutes } ?: flowOf(persona.core.contracts.api.HubPreferenceSet())), orcaOnly, scope)
    /** [sessions] with [shownSessions] as its list, for the pages that take a repository (the Persona tab). */
    val shownRepository = sessions.showing(shownSessions)
    val chats = HubChatRepository(transport, connection, items, sessions, scope,
        foreground, seen = preferences?.let { repository ->
            chatScrollSeen(repository, scope) { key -> sessions.sessions.value.firstOrNull { it.key == key } }
        }, transcript = transcript,
        awaitingTranscript = awaitingTranscript, releaseAfterMillis = CLOSED_CHAT_RELEASE_MILLIS, continuityFactory = continuityFactory)
        .also { it.connectBots(orcaOnly) }

    /** What the user handles in Orca only ([OrcaOnly]), for the cards, the chats and the lists of this pairing. Called once; there is no row and no chat before. */
    fun connectBots(bots: AgentBotsRepository) {
        interactions.connectBots(bots.orcaOnly, bots::refused)
        scope.launch(start = CoroutineStart.UNDISPATCHED) { bots.known.collect { orcaOnly.value = it } }
    }

    suspend fun close(discard: Boolean = false) = withContext(NonCancellable + Dispatchers.IO) {
        job.cancelAndJoin()
        ownedDatabase?.close()
        if (discard) legacyDirectory?.deleteRecursively()
    }

    companion object {
        /** A chat left for another tab or page and reopened within this stays live instead of reopening cold. */
        private const val CLOSED_CHAT_RELEASE_MILLIS = 60_000L
        // Snapshots must survive cache trimming, so the legacy owner keeps them out of cacheDir.
        private fun legacyDirectory(context: Context, scope: HubScope) =
            File(context.noBackupFilesDir, "chat-data/${scope.path}")

        private fun openLegacyCache(context: Context, scope: HubScope): ItemsDatabase {
            val directory = legacyDirectory(context, scope).apply { mkdirs() }
            return openItemsDatabase(context.applicationContext, File(directory, "items.db"))
        }
    }
}

/** [sessions] without the words of what is [held]; none of them before that is known, so the first value is no kept row either. */
internal fun shownInOrcaOnly(sessions: Flow<List<Session>>, held: Flow<OrcaOnly?>, scope: CoroutineScope): StateFlow<List<Session>> =
    sessions.combine(held) { list, known -> known?.let(list::inOrcaOnly) }.filterNotNull().stateIn(scope, SharingStarted.Eagerly, emptyList())

/**
 * The chat page's scroll read receipt (the newest reply settled on screen): a look, not the user's Mark as read, so it
 * goes through [HubPreferences.markLooked] and Manual mark as read keeps the chat Unread (#7356). It keeps the same local
 * read snapshot the Agents list uses, not only the hub transport's receipt.
 */
internal fun chatScrollSeen(
    preferences: HubPreferences,
    pairing: CoroutineScope,
    session: (SessionKey) -> Session?,
): suspend (SessionKey) -> Unit = { key ->
    // Back can cancel the page while the receipt is in flight. Pin the visible version now and
    // let the pairing finish the write or roll it back, even when the page no longer awaits it.
    val version = session(key)?.agentReadVersion.orEmpty()
    val receipt = pairing.async {
        try {
            preferences.markLooked(key, version)
            Result.success(Unit)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Exception) {
            // The preference store already rolled back. Only a still-open chat needs the error.
            Result.failure(failure)
        }
    }
    receipt.await().getOrThrow()
}
