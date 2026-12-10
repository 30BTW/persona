package persona.core.hub

import java.io.IOException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.filterIsInstance
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.JsonObject
import persona.core.contracts.JsonCodec
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementsChangedEvent
import persona.core.contracts.UIPlacementsFeature
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SocketHello
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementRecommendation

/** One pairing's public placements. Socket generations fence requests, and the full owner reference keys the cache. */
class UIPlacementsReader internal constructor(
    scope: CoroutineScope,
    connection: HubConnection,
    read: suspend (SocketHello) -> UIPlacementSnapshot?,
) {
    constructor(scope: CoroutineScope, connection: OkHttpHubConnection) : this(scope, connection, { socket ->
        connection.readUIPlacementSnapshot(socket)
    })

    private val snapshot = MutableStateFlow<UIPlacementSnapshot?>(null)
    val state = snapshot.asStateFlow()

    init {
        scope.launch {
            val cache = mutableMapOf<UIPlacementOwnerRef, UIPlacementSnapshot>()
            connection.currentHello.collectLatest { socket ->
                val owner = socket?.hello?.uiPlacementsOwner?.takeIf {
                    !socket.hello.readOnly && it.kind == UIPlacementOwnerKind.HubPublic &&
                        it.hubScope.isNotBlank() && it.hubScope == socket.hello.hubId && it.managerId.raw.isNotBlank()
                }
                snapshot.value = owner?.let(cache::get)
                if (socket == null || owner == null || UIPlacementsFeature !in socket.hello.features) return@collectLatest

                coroutineScope {
                    val refresh = Channel<Unit>(Channel.CONFLATED)
                    launch(start = CoroutineStart.UNDISPATCHED) {
                        connection.events.filterIsInstance<UIPlacementsChangedEvent>().collect { event ->
                            val hint = event.invalidation
                            if (hint.owner == owner && hint.revision.raw.isNotBlank() && hint.scopes.isNotEmpty() &&
                                hint.revision != snapshot.value?.layout?.revision) {
                                refresh.trySend(Unit)
                            }
                        }
                    }
                    refresh.trySend(Unit)
                    // A hint received during a GET queues a follow-up. The socket never waits for these reads.
                    for (ignored in refresh) {
                        val loaded = read(socket)
                        if (loaded?.layout?.owner == owner && loaded.layout.revision.raw.isNotBlank() &&
                            connection.currentHello.value == socket) {
                            cache[owner] = loaded
                            snapshot.value = loaded
                        }
                    }
                }
            }
        }
    }
}

/** Legacy, unreachable and malformed replies leave the owner-scoped cache (or native defaults) in use. */
private suspend fun OkHttpHubConnection.readUIPlacementSnapshot(socket: SocketHello): UIPlacementSnapshot? =
    withContext(RequestManager("")) {
        val selected = route.value ?: return@withContext null
        if (currentHello.value != socket) return@withContext null
        try {
            val root = request("/api/v1/navigation/placements", expectedRoute = selected).use { response ->
                val body = response.body ?: return@withContext null
                JsonCodec.parseToJsonElement(body.string()) as? JsonObject
            } ?: return@withContext null
            val layout = root["layout"] ?: return@withContext null
            val recommendation = root["recommendation"] ?: return@withContext null
            UIPlacementSnapshot(
                JsonCodec.decodeFromJsonElement(UIPlacementLayout.serializer(), layout),
                JsonCodec.decodeFromJsonElement(UIPlacementRecommendation.serializer(), recommendation),
            )
        } catch (_: HubFailure) {
            null
        } catch (_: IOException) {
            null
        } catch (_: SerializationException) {
            null
        }
    }
