package persona.core.hub

import java.net.InetAddress
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Endpoint
import persona.core.contracts.Hello
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.ServerEventSerializer
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementsChangedEvent
import persona.core.contracts.UIPlacementsFeature
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SocketHello
import persona.core.contracts.generated.UIPlacementInvalidation
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope

@OptIn(ExperimentalCoroutinesApi::class)
class UIPlacementsReaderTest {
    private val owner = UIPlacementOwnerRef(UIPlacementOwnerKind.HubPublic, "test-hub", UIPlacementManagerID("layout-owner"))

    @Test fun historicalAndOfflineHubsUseOnlyTheConfirmedOwnersSnapshot() = runTest {
        val connection = TestConnection()
        val reads = mutableListOf<SocketHello>()
        var response: UIPlacementSnapshot? = null
        val reader = UIPlacementsReader(backgroundScope, connection) {
            reads.add(it)
            response
        }
        assertNull(reader.state.value)
        connection.announce(1, null, capable = false)
        runCurrent()
        assertTrue(reads.isEmpty())

        response = layout(owner, "accepted")
        connection.announce(2, owner)
        runCurrent()
        assertEquals(response, reader.state.value)

        response = null
        connection.announce(3, owner, capable = false)
        runCurrent()
        assertEquals(layout(owner, "accepted"), reader.state.value)
        assertEquals(listOf(2L), reads.map { it.generation })

        response = layout(owner, "wrong-owner")
        connection.announce(4, owner.copy(managerId = UIPlacementManagerID("another-owner")))
        runCurrent()
        assertNull(reader.state.value)
        connection.announce(5, owner.copy(hubScope = "another-hub"))
        runCurrent()
        assertNull(reader.state.value)

        response = null
        connection.announce(6, owner)
        runCurrent()
        assertEquals(layout(owner, "accepted"), reader.state.value)
        connection.announce(7, owner, readOnly = true)
        runCurrent()
        assertNull(reader.state.value)
        assertEquals(listOf(2L, 4L, 5L, 6L), reads.map { it.generation })
    }

    @Test fun invalidationDuringAReadQueuesAnotherAndOldSocketsCannotPopulateTheCache() = runTest {
        val connection = TestConnection()
        val reads = mutableListOf<Long>()
        val firstRead = CompletableDeferred<UIPlacementSnapshot>()
        val oldRead = CompletableDeferred<UIPlacementSnapshot>()
        val reader = UIPlacementsReader(backgroundScope, connection) { socket ->
            reads.add(socket.generation)
            when {
                reads.size == 1 -> firstRead.await()
                socket.generation == 1L -> layout(owner, "fresh")
                socket.generation == 2L -> withContext(NonCancellable) { oldRead.await() }
                else -> null
            }
        }
        connection.announce(1, owner)
        runCurrent()
        val differentOwner = owner.copy(managerId = UIPlacementManagerID("shown-assistant"))
        connection.events.emit(change(differentOwner, "another"))
        connection.events.emit(change(owner, "fresh"))
        firstRead.complete(layout(owner, "stale"))
        runCurrent()
        assertEquals(listOf(1L, 1L), reads)
        assertEquals(layout(owner, "fresh"), reader.state.value)
        connection.events.emit(change(owner, "fresh"))
        runCurrent()
        assertEquals(listOf(1L, 1L), reads)

        connection.announce(2, owner)
        runCurrent()
        connection.announce(3, differentOwner)
        oldRead.complete(layout(owner, "late"))
        runCurrent()
        assertNull(reader.state.value)
        connection.announce(4, owner, capable = false)
        runCurrent()
        assertEquals(layout(owner, "fresh"), reader.state.value)
    }

    @Test fun readsAndRefreshesTheFixedOwnerOverTheProductionHttpAndSocket() = runBlocking(RequestManager("shown-assistant")) {
        val readRequests = Channel<RecordedRequest>(Channel.UNLIMITED)
        val sockets = Channel<WebSocket>(Channel.UNLIMITED)
        val reply = AtomicReference(MockResponse().setBody(body(owner, "initial")))
        MockWebServer().use { server ->
            server.dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse = when (request.requestUrl?.encodedPath) {
                    "/api/v1/health" -> MockResponse().setBody("""{"ok":true,"hub_id":"test-hub"}""")
                    "/api/v1/ws" -> MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) {
                            webSocket.send("""{"type":"hello","hub_id":"test-hub","features":["ui_placements_v1"],"ui_placements_owner":${ownerJson(owner)}}""")
                            if (UIPlacementsFeature in request.requestUrl?.queryParameter("features").orEmpty().split(',')) {
                                sockets.trySend(webSocket)
                            }
                        }
                    })
                    "/api/v1/navigation/placements" -> reply.get().also { readRequests.trySend(request) }
                    else -> MockResponse().setResponseCode(404)
                }
            }
            server.start(InetAddress.getLoopbackAddress(), 0)
            val origin = server.url("/").newBuilder().host(InetAddress.getLoopbackAddress().hostAddress).build().toString().trimEnd('/')
            OkHttpHubConnection(
                HubConnectionConfig("test-hub", null, "test-token", listOf(Endpoint(origin, "test")), "test"),
                HubNetwork("online"),
            ).use { connection ->
                val scope = CoroutineScope(coroutineContext + SupervisorJob())
                try {
                    val reader = UIPlacementsReader(scope, connection)
                    withTimeout(10_000) {
                        val socket = sockets.receive()
                        suspend fun assertGet() {
                            val request = readRequests.receive()
                            assertEquals("GET", request.method)
                            assertEquals("/api/v1/navigation/placements", request.path)
                            assertNull(request.getHeader("X-Persona-Manager"))
                        }
                        fun invalidate(revision: String, owner: UIPlacementOwnerRef = this@UIPlacementsReaderTest.owner) {
                            assertTrue(socket.send(JsonCodec.encodeToString(ServerEventSerializer, change(owner, revision))))
                        }
                        assertGet()
                        assertEquals(layout(owner, "initial"), reader.state.first { it != null })

                        reply.set(MockResponse().setResponseCode(503).setBody("""{"code":"assistant_offline"}"""))
                        invalidate("offline")
                        assertGet()
                        assertEquals(layout(owner, "initial"), reader.state.value)

                        reply.set(MockResponse().setBody("""{"layout":[],"recommendation":{}}"""))
                        invalidate("malformed")
                        assertGet()
                        assertEquals(layout(owner, "initial"), reader.state.value)

                        reply.set(MockResponse().setBody(body(owner, "updated")))
                        invalidate("updated")
                        assertGet()
                        assertEquals(layout(owner, "updated"), reader.state.first { it?.layout?.revision?.raw == "updated" })
                    }
                } finally {
                    scope.cancel()
                }
            }
        }
    }

    private fun layout(owner: UIPlacementOwnerRef, revision: String) =
        UIPlacementSnapshot(UIPlacementLayout(owner, UIPlacementRevision(revision)), UIPlacementRecommendation())

    private fun ownerJson(owner: UIPlacementOwnerRef) = JsonCodec.encodeToString(UIPlacementOwnerRef.serializer(), owner)

    private fun body(owner: UIPlacementOwnerRef, revision: String): String {
        val accepted = JsonCodec.encodeToString(UIPlacementLayout.serializer(), layout(owner, revision).layout)
        return """{"layout":$accepted,"recommendation":{},"effective":[]}"""
    }

    private fun change(owner: UIPlacementOwnerRef, revision: String): ServerEvent = UIPlacementsChangedEvent(
        UIPlacementInvalidation(owner, UIPlacementRevision(revision), listOf(UIPlacementScope("global"))),
    )

    private class TestConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val currentHello = MutableStateFlow<SocketHello?>(null)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = false

        fun announce(generation: Long, owner: UIPlacementOwnerRef?, capable: Boolean = true, readOnly: Boolean = false) {
            currentHello.value = SocketHello(generation, Hello(
                features = if (capable) listOf(UIPlacementsFeature) else emptyList(),
                hubId = owner?.hubScope ?: "legacy-hub",
                uiPlacementsOwner = owner,
                readOnly = readOnly,
            ))
        }
    }
}
