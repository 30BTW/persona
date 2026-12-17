package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.serialization.json.decodeFromJsonElement
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxFolded
import persona.core.contracts.api.TasksApi
import persona.core.demo.DemoHub
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HttpExtensionManagement
import persona.core.hub.HttpMachineMetricsApi
import persona.core.hub.OkHttpHubConnection
import java.time.Instant
import java.util.UUID

/**
 * Coordinates Hub parity snapshot hydration (Inbox, To-dos, Machine loads, Usage, Extensions),
 * optimistic native workbench mutations with error rollback, New Assistant chat creation,
 * and lazy chat-image fetches — strictly guarded by [hubStorageLock] and monotonic hub generations.
 */
internal class SpatialParityCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeChatTransportLocked: () -> ChatTransport?,
    private val activeInboxTransportLocked: () -> InboxAssistantTransport?,
    private val activeTasksApiLocked: () -> TasksApi?,
    private val activeExtensionManagementLocked: () -> HttpExtensionManagement?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val isCurrentHubGen: (Long) -> Boolean,
    private val isCurrentLiveConnection: (Long, OkHttpHubConnection) -> Boolean,
    private val onSelectAssistantSession: (SessionKey) -> Unit,
) {
    private var paritySyncJob: Job? = null

    /** Cancels any in-flight parity refresh; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        paritySyncJob?.cancel()
        paritySyncJob = null
    }

    /** Refreshes Hub parity snapshot (Inbox, To-dos, Machine loads, Usage, Extensions) for native workbenches. */
    fun refreshHubParity() {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val childScope: CoroutineScope
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            childScope = activeScopeLocked() ?: defaultScope
        }
        if (connection != null) {
            refreshHubParityFor(hubGen, connection, childScope)
            return
        }
        if (demo != null) {
            childScope.launch(Dispatchers.IO) {
                val refreshed = runCatching { SpatialParityCodecs.parseInboxItems(demo.inbox()) }.getOrNull() ?: return@launch
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeDemoHubLocked() !== demo) return@launch
                    state.update { current ->
                        // Keep local demo done toggles by id while picking up any refreshed demo items.
                        val doneById = current.hubParity.inboxItems.associate { it.id to it.done }
                        val merged = refreshed.map { item -> doneById[item.id]?.let { item.copy(done = it) } ?: item }
                        current.copy(hubParity = current.hubParity.copy(inboxItems = merged, loading = false))
                    }
                }
            }
        }
    }

    fun refreshHubParityFor(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
    ) {
        val inbox: InboxAssistantTransport?
        val tasks: TasksApi?
        val extMgmt: HttpExtensionManagement?
        val token: String?
        val baseUrl: String?
        synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return
            paritySyncJob?.cancel()
            inbox = activeInboxTransportLocked()
            tasks = activeTasksApiLocked()
            extMgmt = activeExtensionManagementLocked()
            token = activeTokenLocked()
            baseUrl = connection.route.value?.endpoint?.url ?: activeHubUrlLocked()
            state.update { it.copy(hubParity = it.hubParity.copy(loading = true)) }
        }

        val job = childScope.launch(Dispatchers.IO) {
            coroutineScope {
                val inboxDeferred = async {
                    if (inbox == null) null
                    else runCatching { SpatialParityCodecs.parseInboxItems(inbox.inbox("0", InboxFolded.Include)) }.getOrNull()
                }
                val todosDeferred = async {
                    if (tasks == null) null
                    else runCatching { tasks.todos() }.getOrNull()
                }
                val usageDeferred = async {
                    if (token == null || baseUrl == null) null
                    else runCatching {
                        val assistantMgmt = HttpAssistantManagement(
                            baseUrl = baseUrl,
                            token = token,
                            client = connection.http.client,
                            isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                        )
                        coroutineScope {
                            val daysReq = async { runCatching { assistantMgmt.usageDays(30).days }.getOrNull() }
                            val hoursReq = async { runCatching { assistantMgmt.usageHours(7) }.getOrNull() }
                            val projectsReq = async { runCatching { assistantMgmt.usageProjects() }.getOrNull() }
                            val days = daysReq.await() ?: return@coroutineScope null
                            SpatialParityCodecs.summarizeTokenUsage(
                                days = days,
                                activeWindowsCount = 0,
                                hourlyUsage = hoursReq.await(),
                                projectUsage = projectsReq.await(),
                            )
                        }
                    }.getOrNull()
                }
                val extensionsDeferred = async {
                    if (extMgmt == null) null
                    else runCatching { extMgmt.listing().extensions }.getOrNull()
                }
                val subscriptionsDeferred = async {
                    if (extMgmt == null) null
                    else runCatching { extMgmt.subscriptionSummary() }.getOrNull()
                }
                val loadsDeferred = async {
                    if (token == null || baseUrl == null) null
                    else runCatching {
                        HttpMachineMetricsApi(
                            baseUrl = baseUrl,
                            token = token,
                            client = connection.http.client,
                            isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                        ).dashboard().machines.mapNotNull { m -> m.latest?.let { m.machineId to it } }.toMap()
                    }.getOrNull()
                }

                val inboxItems = inboxDeferred.await()
                val todos = todosDeferred.await()
                val usage = usageDeferred.await()
                val extensions = extensionsDeferred.await()
                val subscriptions = subscriptionsDeferred.await()
                val loads = loadsDeferred.await()

                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@coroutineScope
                    state.update { current ->
                        val prev = current.hubParity
                        current.copy(
                            hubParity = HubParitySnapshot(
                                inboxItems = inboxItems ?: prev.inboxItems,
                                todos = todos ?: prev.todos,
                                directions = prev.directions,
                                tokenUsage = usage ?: prev.tokenUsage,
                                extensions = extensions ?: prev.extensions,
                                subscriptions = subscriptions ?: prev.subscriptions,
                                machineLoads = loads ?: prev.machineLoads,
                                loading = false,
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                paritySyncJob = job
            } else {
                job.cancel()
            }
        }
    }

    /** Marks an Inbox item done or reopens it with optimistic feedback and error rollback on Live hubs. */
    fun setInboxItemDone(itemId: String, done: Boolean) {
        if (itemId.isBlank()) return
        val hubGen: Long
        val inbox: InboxAssistantTransport?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        var previousItem: InboxItemSummary? = null
        synchronized(hubStorageLock) {
            if (itemId in state.value.mutatingInboxIds) return
            hubGen = currentGenLocked()
            inbox = activeInboxTransportLocked()
            isDemo = activeDemoHubLocked() != null && state.value.workspaceMode == WorkspaceMode.Demo
            activeScope = activeScopeLocked() ?: defaultScope
            val currentItems = state.value.hubParity.inboxItems
            previousItem = currentItems.firstOrNull { it.id == itemId } ?: return
            state.update { current ->
                val updated = current.hubParity.inboxItems.map { item ->
                    if (item.id == itemId) item.copy(done = done, unread = if (done) false else item.unread) else item
                }
                current.copy(
                    hubParity = current.hubParity.copy(inboxItems = updated),
                    mutatingInboxIds = if (isDemo) current.mutatingInboxIds else current.mutatingInboxIds + itemId,
                )
            }
        }
        if (isDemo) return
        val liveInbox = inbox ?: run {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen) {
                    state.update { current ->
                        current.copy(mutatingInboxIds = current.mutatingInboxIds - itemId)
                    }
                }
            }
            return
        }
        activeScope.launch {
            runCatching { liveInbox.setDone(itemId, done) }
                .onSuccess {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        state.update { it.copy(mutatingInboxIds = it.mutatingInboxIds - itemId) }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        state.update { current ->
                            val restored = previousItem?.let { prev ->
                                current.hubParity.inboxItems.map { if (it.id == itemId) prev else it }
                            } ?: current.hubParity.inboxItems
                            current.copy(
                                hubParity = current.hubParity.copy(inboxItems = restored),
                                mutatingInboxIds = current.mutatingInboxIds - itemId,
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            )
                        }
                    }
                }
        }
    }

    /** Creates a new To-do item from the native spatial To-dos workbench. */
    fun createTodo(title: String) {
        val trimmed = title.trim()
        if (trimmed.isEmpty()) return
        val hubGen: Long
        val tasks: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (state.value.creatingTodo) return
            hubGen = currentGenLocked()
            tasks = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && state.value.workspaceMode == WorkspaceMode.Demo
            activeScope = activeScopeLocked() ?: defaultScope
            if (isDemo) {
                val nowIso = Instant.now().toString()
                val localTodo = Todo(
                    id = "demo-todo-${UUID.randomUUID()}",
                    title = trimmed,
                    createdAt = nowIso,
                    updatedAt = nowIso,
                )
                state.update { current ->
                    current.copy(hubParity = current.hubParity.copy(todos = listOf(localTodo) + current.hubParity.todos))
                }
                return
            }
            if (tasks == null) return
            state.update { it.copy(creatingTodo = true) }
        }
        val liveTasks = tasks ?: return
        activeScope.launch {
            runCatching { liveTasks.createTodo(title = trimmed) }
                .onSuccess { created ->
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        state.update { current ->
                            val withoutDup = current.hubParity.todos.filterNot { it.id == created.id }
                            current.copy(
                                creatingTodo = false,
                                hubParity = current.hubParity.copy(todos = listOf(created) + withoutDup),
                            )
                        }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        state.update { current ->
                            current.copy(
                                creatingTodo = false,
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            )
                        }
                    }
                }
        }
    }

    /** Completes or reopens a To-do with optimistic feedback and error rollback on Live hubs. */
    fun setTodoDone(todoId: String, done: Boolean) {
        if (todoId.isBlank()) return
        val hubGen: Long
        val tasks: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        var previousTodo: Todo? = null
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasks = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && state.value.workspaceMode == WorkspaceMode.Demo
            activeScope = activeScopeLocked() ?: defaultScope
            previousTodo = state.value.hubParity.todos.firstOrNull { it.id == todoId } ?: return
            val nowIso = Instant.now().toString()
            state.update { current ->
                val updated = current.hubParity.todos.map { todo ->
                    if (todo.id == todoId) {
                        todo.copy(
                            doneAt = if (done) nowIso else null,
                            updatedAt = nowIso,
                            reopenedAt = if (!done) nowIso else todo.reopenedAt,
                        )
                    } else {
                        todo
                    }
                }
                current.copy(
                    hubParity = current.hubParity.copy(todos = updated),
                    mutatingTodoIds = if (isDemo) current.mutatingTodoIds else current.mutatingTodoIds + todoId,
                )
            }
        }
        if (isDemo) return
        val liveTasks = tasks ?: run {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen) {
                    state.update { it.copy(mutatingTodoIds = it.mutatingTodoIds - todoId) }
                }
            }
            return
        }
        activeScope.launch {
            runCatching { liveTasks.patchTodo(id = todoId, done = done) }
                .onSuccess { updated ->
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        state.update { current ->
                            current.copy(
                                mutatingTodoIds = current.mutatingTodoIds - todoId,
                                hubParity = current.hubParity.copy(
                                    todos = current.hubParity.todos.map { if (it.id == todoId) updated else it },
                                ),
                            )
                        }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        state.update { current ->
                            val restored = previousTodo?.let { prev ->
                                current.hubParity.todos.map { if (it.id == todoId) prev else it }
                            } ?: current.hubParity.todos
                            current.copy(
                                mutatingTodoIds = current.mutatingTodoIds - todoId,
                                hubParity = current.hubParity.copy(todos = restored),
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            )
                        }
                    }
                }
        }
    }

    /** Retries a failed task To-do on the Live hub. */
    fun retryTodoTask(todoId: String) {
        if (todoId.isBlank()) return
        val hubGen: Long
        val tasks: TasksApi?
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasks = activeTasksApiLocked() ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            state.update { it.copy(mutatingTodoIds = it.mutatingTodoIds + todoId) }
        }
        val liveTasks = tasks ?: return
        activeScope.launch {
            runCatching { liveTasks.retryTask(todoId) }
                .onSuccess { updated ->
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        state.update { current ->
                            current.copy(
                                mutatingTodoIds = current.mutatingTodoIds - todoId,
                                hubParity = current.hubParity.copy(
                                    todos = current.hubParity.todos.map { if (it.id == todoId) updated else it },
                                ),
                            )
                        }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        state.update { current ->
                            current.copy(
                                mutatingTodoIds = current.mutatingTodoIds - todoId,
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            )
                        }
                    }
                }
        }
    }

    /** Starts a fresh Assistant conversation via the Hub (or DemoHub) and switches straight into it. */
    fun createNewAssistantChat() {
        val hubGen: Long
        val inbox: InboxAssistantTransport?
        val demo: DemoHub?
        val chatTransport: ChatTransport?
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (state.value.creatingAssistantChat) return
            hubGen = currentGenLocked()
            inbox = activeInboxTransportLocked()
            demo = activeDemoHubLocked()
            chatTransport = activeChatTransportLocked()
            activeScope = activeScopeLocked() ?: defaultScope
            if (inbox == null && demo == null) return
            state.update { it.copy(creatingAssistantChat = true) }
        }
        activeScope.launch {
            val result = runCatching {
                val payload = if (demo != null) demo.createConversation(main = false) else inbox!!.createConversation(main = false)
                val decoded = payload["session"]?.let { el ->
                    runCatching { JsonCodec.decodeFromJsonElement<Session>(el) }.getOrNull()
                }
                decoded ?: run {
                    val refreshed = chatTransport?.sessions().orEmpty()
                    refreshed.firstOrNull { it.assistant && it.sessionId != state.value.mainAssistantSessionId }
                        ?: refreshed.firstOrNull { it.assistant }
                }
            }
            result.onSuccess { created ->
                var selectedKey: SessionKey? = null
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen) return@onSuccess
                    state.update { current ->
                        if (created == null) {
                            current.copy(creatingAssistantChat = false)
                        } else {
                            selectedKey = created.key
                            val nextSessions = listOf(created) + current.sessions.filterNot { it.key == created.key }
                            current.copy(
                                creatingAssistantChat = false,
                                sessions = nextSessions,
                                primaryDestination = PrimaryDestination.Assistant,
                                selectedAssistantSessionKey = created.key,
                                settingsOpen = false,
                                activeWebDestination = null,
                                forceWebParity = false,
                                subwindowMode = if (current.subwindowMode is SubwindowMode.AgentInspector) {
                                    SubwindowMode.None
                                } else {
                                    current.subwindowMode
                                },
                            )
                        }
                    }
                }
                selectedKey?.let(onSelectAssistantSession)
            }.onFailure { err ->
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen) return@onFailure
                    state.update { current ->
                        current.copy(
                            creatingAssistantChat = false,
                            bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                        )
                    }
                }
            }
        }
    }

    /** Loads full bytes for a lazy chat image item through the active [ChatTransport], guarded by hub generation. */
    suspend fun loadChatImage(sessionKey: SessionKey, itemId: String): ByteArray? {
        if (itemId.isBlank()) return null
        val (hubGen, transport) = synchronized(hubStorageLock) {
            currentGenLocked() to activeChatTransportLocked()
        }
        val activeTransport = transport ?: return null
        val bytes = runCatching { activeTransport.image(sessionKey, itemId) }.getOrNull() ?: return null
        if (!isCurrentHubGen(hubGen)) return null
        return bytes.takeIf { it.isNotEmpty() }
    }

    /**
     * Searches assistant conversation history via `HttpAssistantManagement.searchChats` on Live hubs,
     * falling back cleanly to local assistant session search in Demo mode.
     */
    suspend fun searchAssistantChats(
        query: String,
        limit: Int = 20,
    ): List<persona.core.contracts.api.AssistantSearchResult> {
        val trimmed = query.trim()
        if (trimmed.length < 2) return emptyList()
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val token: String?
        val baseUrl: String?
        val isDemo: Boolean
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            connection = activeLiveConnectionLocked()
            token = activeTokenLocked()
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            isDemo = activeDemoHubLocked() != null && connection == null
        }
        if (isDemo) {
            val needle = trimmed.lowercase()
            return state.value.assistantSessions.mapNotNull { session ->
                val titleHit = session.displayTitle.lowercase().contains(needle)
                val bodyHit = session.lastText?.lowercase()?.contains(needle) == true
                if (!titleHit && !bodyHit) return@mapNotNull null
                persona.core.contracts.api.AssistantSearchResult(
                    sessionId = session.sessionId,
                    machineId = session.machineId,
                    title = session.displayTitle,
                    main = session.sessionId == state.value.mainAssistantSessionId,
                    updatedAt = session.updatedAt,
                    titleMatch = titleHit,
                    hits = if (bodyHit && !titleHit) {
                        listOf(
                            persona.core.contracts.api.AssistantSearchHit(
                                snippet = session.lastText.orEmpty().trim().take(120),
                            ),
                        )
                    } else {
                        emptyList()
                    },
                )
            }.take(limit.coerceIn(1, 50))
        }
        if (connection == null || token == null || baseUrl == null) return emptyList()
        val answer = runCatching {
            HttpAssistantManagement(
                baseUrl = baseUrl,
                token = token,
                client = connection.http.client,
                isCurrent = { isCurrentLiveConnection(hubGen, connection) },
            ).searchChats(trimmed, limit)
        }.getOrNull() ?: return emptyList()
        if (!isCurrentLiveConnection(hubGen, connection)) return emptyList()
        return answer.results
    }
}
