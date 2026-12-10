package persona.core.hub

import java.io.IOException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.filterIsInstance
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerializationException
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import persona.core.contracts.JsonCodec
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementVisibilityEdit
import persona.core.contracts.UIPlacementsChangedEvent
import persona.core.contracts.UIPlacementsFeature
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SocketHello
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementReceipt
import persona.core.contracts.generated.UIPlacementRejectCode
import persona.core.contracts.generated.UIPlacementRejection
import persona.core.contracts.generated.UIPlacementRevision

/** One pairing's public placements. Socket generations fence requests, and the full owner reference keys the cache. */
class UIPlacementsReader internal constructor(
    scope: CoroutineScope,
    private val connection: HubConnection,
    private val write: suspend (SocketHello, UIPlacementPatch) -> UIPlacementReceipt,
    private val read: suspend (SocketHello) -> UIPlacementSnapshot?,
) : UIPlacementEditor {
    constructor(scope: CoroutineScope, connection: OkHttpHubConnection) : this(
        scope, connection, { socket, patch -> connection.placementRequest(socket, patch) },
        { socket -> connection.placementRequest<UIPlacementSnapshot>(socket) },
    )

    private val cache = mutableMapOf<UIPlacementOwnerRef, UIPlacementSnapshot>()
    private val active = MutableStateFlow<Session?>(null)
    private val editor = MutableStateFlow(UIPlacementEditorState())
    override val state = editor.asStateFlow()

    init {
        scope.launch {
            connection.currentHello.collectLatest { socket ->
                val owner = socket?.hello?.uiPlacementsOwner?.takeIf {
                    !socket.hello.readOnly && it.kind == UIPlacementOwnerKind.HubPublic &&
                        it.hubScope.isNotBlank() && it.hubScope == socket.hello.hubId && it.managerId.raw.isNotBlank()
                }
                val access = when {
                    socket == null -> UIPlacementAccess.Unavailable
                    socket.hello.readOnly -> UIPlacementAccess.ReadOnly
                    // New Hubs name the owner even when its Manager cannot currently serve placements.
                    UIPlacementsFeature !in socket.hello.features ->
                        if (owner == null) UIPlacementAccess.Unsupported else UIPlacementAccess.Unavailable
                    owner == null -> UIPlacementAccess.Unavailable
                    else -> UIPlacementAccess.Loading
                }
                editor.value = UIPlacementEditorState(owner?.let(cache::get), access)
                if (socket == null || owner == null || access != UIPlacementAccess.Loading) return@collectLatest

                coroutineScope {
                    val session = Session(this, socket, owner)
                    active.value = session
                    launch(start = CoroutineStart.UNDISPATCHED) {
                        connection.events.filterIsInstance<UIPlacementsChangedEvent>().collect { event ->
                            val hint = event.invalidation
                            if (hint.owner == owner && hint.revision.raw.isNotBlank() && hint.scopes.isNotEmpty()) {
                                val _ = session.refreshes.trySend(hint.revision)
                            }
                        }
                    }
                    try {
                        session.load(null)
                        // Hints that arrive during a request are checked against its canonical reply.
                        for (revision in session.refreshes) session.load(revision)
                    } finally {
                        active.value = null
                        session.refreshes.cancel()
                    }
                }
            }
        }
    }

    override fun refresh() {
        val session = active.value
        if (session != null) {
            val _ = session.refreshes.trySend(null)
        } else if (state.value.access == UIPlacementAccess.Unavailable) {
            connection.reconnect()
        }
    }

    override suspend fun edit(preview: UIPlacementSnapshot, change: UIPlacementVisibilityEdit): UIPlacementEditResult {
        val session = active.value ?: return UIPlacementEditResult.Unavailable
        // An edit survives closing Settings. Switching sockets cancels it and fences off its response.
        return try {
            session.scope.async { session.save(preview, change) }.await()
        } catch (_: CancellationException) {
            currentCoroutineContext().ensureActive()
            UIPlacementEditResult.Unavailable
        }
    }

    private inner class Session(
        val scope: CoroutineScope,
        private val socket: SocketHello,
        private val owner: UIPlacementOwnerRef,
    ) {
        val refreshes = Channel<UIPlacementRevision?>(Channel.CONFLATED)
        private val requests = Mutex()
        private val current get() = connection.currentHello.value == socket

        suspend fun load(hint: UIPlacementRevision?) = requests.withLock {
            if (!current) return@withLock
            val shown = state.value
            if (shown.access == UIPlacementAccess.Ready && hint != null && hint == shown.snapshot?.layout?.revision) return@withLock
            if (shown.access == UIPlacementAccess.Unavailable) editor.value = shown.copy(access = UIPlacementAccess.Loading)
            readLatest()
        }

        suspend fun save(preview: UIPlacementSnapshot, change: UIPlacementVisibilityEdit): UIPlacementEditResult = requests.withLock {
            val shown = state.value
            if (!current || shown.access != UIPlacementAccess.Ready) return@withLock UIPlacementEditResult.Unavailable
            if (shown.snapshot !== preview) return@withLock UIPlacementEditResult.Conflict
            editor.value = shown.copy(access = UIPlacementAccess.Saving)
            val result = try {
                val receipt = write(socket, change.patch(preview))
                if (accept(preview.copy(layout = receipt.layout))) UIPlacementEditResult.Saved else UIPlacementEditResult.Failed
            } catch (failure: IOException) {
                (failure as? HubFailure).layoutEditResult()
            } catch (_: SerializationException) {
                UIPlacementEditResult.Failed
            }
            if (!current) return@withLock UIPlacementEditResult.Unavailable
            when (result) {
                UIPlacementEditResult.Saved -> Unit
                UIPlacementEditResult.Unavailable -> unavailable()
                // The edit may have raced another writer or lost its receipt. Re-read once and leave the choice to the user.
                UIPlacementEditResult.Conflict, UIPlacementEditResult.Failed -> readLatest()
            }
            result
        }

        private suspend fun readLatest() {
            val loaded = try {
                read(socket)
            } catch (_: IOException) {
                null
            } catch (_: SerializationException) {
                null
            }
            if (!accept(loaded) && current) unavailable()
        }

        private fun accept(loaded: UIPlacementSnapshot?): Boolean {
            if (!current || loaded?.layout?.owner != owner || loaded.layout.revision.raw.isBlank()) return false
            cache[owner] = loaded
            editor.value = UIPlacementEditorState(loaded, UIPlacementAccess.Ready)
            return true
        }

        private fun unavailable() {
            editor.value = state.value.copy(access = UIPlacementAccess.Unavailable)
        }
    }
}

private fun HubFailure?.layoutEditResult(): UIPlacementEditResult {
    val code = this?.body?.let { body ->
        runCatching { JsonCodec.decodeFromString<UIPlacementRejection>(body).code }.getOrNull()
    }
    return when {
        this?.status == 503 -> UIPlacementEditResult.Unavailable
        this?.status == 409 || code == UIPlacementRejectCode.RevisionConflict ||
            code == UIPlacementRejectCode.RecommendationConflict -> UIPlacementEditResult.Conflict
        else -> UIPlacementEditResult.Failed
    }
}

private suspend inline fun <reified T> OkHttpHubConnection.placementRequest(
    socket: SocketHello,
    patch: UIPlacementPatch? = null,
): T = withContext(RequestManager("")) {
    val selected = route.value ?: throw HubFailure(HubError.NoNetwork)
    if (currentHello.value != socket) throw HubFailure(HubError.NoNetwork)
    val body = patch?.let { JsonCodec.encodeToString(UIPlacementPatch.serializer(), it).toRequestBody("application/json".toMediaType()) }
    request(
        "/api/v1/navigation/placements",
        method = if (patch == null) "GET" else "PATCH",
        body = body,
        expectedRoute = selected,
    ).use { response ->
        val payload = response.body ?: throw HubFailure(HubError.Protocol)
        JsonCodec.decodeFromString<T>(payload.string())
    }
}
