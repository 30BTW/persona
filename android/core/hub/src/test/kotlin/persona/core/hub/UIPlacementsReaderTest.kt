package persona.core.hub

import java.net.InetAddress
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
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
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementVisibilityEdit
import persona.core.contracts.UIPlacementsChangedEvent
import persona.core.contracts.UIPlacementsFeature
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SocketHello
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementInvalidation
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementReceipt
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetVisibility
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementVisibility

@OptIn(ExperimentalCoroutinesApi::class)
class UIPlacementsReaderTest {
    private val owner = UIPlacementOwnerRef(UIPlacementOwnerKind.HubPublic, "test-hub", UIPlacementManagerID("layout-owner"))

    @Test fun historicalAndOfflineHubsUseOnlyTheConfirmedOwnersSnapshot() = runTest {
        val connection = TestConnection()
        val reads = mutableListOf<SocketHello>()
        var response: UIPlacementSnapshot? = null
        val reader = UIPlacementsReader(backgroundScope, connection, { _, _ -> error("Unexpected PATCH") }) {
            reads.add(it)
            response
        }
        assertNull(reader.state.value.snapshot)
        connection.announce(1, null, capable = false)
        runCurrent()
        assertTrue(reads.isEmpty())
        assertEquals(UIPlacementAccess.Unsupported, reader.state.value.access)

        response = layout(owner, "accepted")
        connection.announce(2, owner)
        runCurrent()
        assertEquals(response, reader.state.value.snapshot)

        response = null
        connection.announce(3, owner, capable = false)
        runCurrent()
        assertEquals(layout(owner, "accepted"), reader.state.value.snapshot)
        assertEquals(listOf(2L), reads.map { it.generation })
        assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(requireNotNull(reader.state.value.snapshot), visibilityEdit()))

        response = layout(owner, "wrong-owner")
        connection.announce(4, owner.copy(managerId = UIPlacementManagerID("another-owner")))
        runCurrent()
        assertNull(reader.state.value.snapshot)
        connection.announce(5, owner.copy(hubScope = "another-hub"))
        runCurrent()
        assertNull(reader.state.value.snapshot)

        response = null
        connection.announce(6, owner)
        runCurrent()
        assertEquals(layout(owner, "accepted"), reader.state.value.snapshot)
        connection.announce(7, owner, readOnly = true)
        runCurrent()
        assertNull(reader.state.value.snapshot)
        assertEquals(listOf(2L, 4L, 5L, 6L), reads.map { it.generation })
    }

    @Test fun invalidationDuringAReadQueuesAnotherAndOldSocketsCannotPopulateTheCache() = runTest {
        val connection = TestConnection()
        val reads = mutableListOf<Long>()
        val firstRead = CompletableDeferred<UIPlacementSnapshot>()
        val oldRead = CompletableDeferred<UIPlacementSnapshot>()
        val reader = UIPlacementsReader(backgroundScope, connection, { _, _ -> error("Unexpected PATCH") }) { socket ->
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
        assertEquals(layout(owner, "fresh"), reader.state.value.snapshot)
        connection.events.emit(change(owner, "fresh"))
        runCurrent()
        assertEquals(listOf(1L, 1L), reads)

        connection.announce(2, owner)
        runCurrent()
        connection.announce(3, differentOwner)
        oldRead.complete(layout(owner, "late"))
        runCurrent()
        assertNull(reader.state.value.snapshot)
        connection.announce(4, owner, capable = false)
        runCurrent()
        assertEquals(layout(owner, "fresh"), reader.state.value.snapshot)
    }

    @Test fun closingSettingsKeepsTheWriteButSwitchingOwnersDiscardsItsLateReceipt() = runTest {
        val connection = TestConnection()
        val receipts = Channel<UIPlacementReceipt>(Channel.UNLIMITED)
        val writes = mutableListOf<UIPlacementPatch>()
        val secondOwner = owner.copy(managerId = UIPlacementManagerID("second-owner"))
        val reader = UIPlacementsReader(backgroundScope, connection, { _, patch ->
            writes.add(patch)
            withContext(NonCancellable) { receipts.receive() }
        }) { socket -> layout(requireNotNull(socket.hello.uiPlacementsOwner), "fresh") }

        connection.announce(1, owner)
        runCurrent()
        val closed = async { reader.edit(requireNotNull(reader.state.value.snapshot), visibilityEdit()) }
        runCurrent()
        closed.cancel()
        receipts.send(UIPlacementReceipt(layout(owner, "committed-after-close").layout))
        runCurrent()
        val oldPreview = requireNotNull(reader.state.value.snapshot)
        assertEquals(UIPlacementRevision("committed-after-close"), oldPreview.layout.revision)

        val switched = async { reader.edit(oldPreview, visibilityEdit()) }
        runCurrent()
        assertEquals(UIPlacementAccess.Saving, reader.state.value.access)
        connection.announce(2, secondOwner)
        runCurrent()
        receipts.send(UIPlacementReceipt(layout(owner, "late").layout))
        runCurrent()
        assertEquals(UIPlacementEditResult.Unavailable, switched.await())
        assertEquals(layout(secondOwner, "fresh"), reader.state.value.snapshot)
        assertEquals(UIPlacementEditResult.Conflict, reader.edit(oldPreview, visibilityEdit()))
        assertEquals(listOf(owner, owner), writes.map { it.owner })
    }

    @Test fun readsAndRefreshesTheFixedOwnerOverTheProductionHttpAndSocket() = withHub {
        request("GET")
        assertEquals(layout(owner, "initial"), ready())

        getReply.set(MockResponse().setResponseCode(503).setBody("""{"code":"assistant_offline"}"""))
        invalidate("offline")
        request("GET")
        val offline = reader.state.first { it.access == UIPlacementAccess.Unavailable }
        assertEquals(layout(owner, "initial"), offline.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(requireNotNull(offline.snapshot), visibilityEdit()))
        assertNoRequests()

        getReply.set(MockResponse().setBody("""{"layout":[],"recommendation":{}}"""))
        invalidate("malformed")
        request("GET")
        assertEquals(layout(owner, "initial"), reader.state.first { it.access == UIPlacementAccess.Unavailable }.snapshot)

        getReply.set(MockResponse().setBody(body(owner, "updated")))
        invalidate("updated")
        request("GET")
        assertEquals(layout(owner, "updated"), ready())
    }

    @Test fun writesThePreviewedOwnerAndRevisionThenUsesTheReceipt() = withHub {
        request("GET")
        val preview = ready()
        patchReply.set(receipt("saved"))
        val edit = visibilityEdit(adoptBinding = true)
        assertEquals(UIPlacementEditResult.Saved, reader.edit(preview, edit))

        val body = request("PATCH").body.readUtf8()
        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(body)
        assertEquals(preview.layout.owner, patch.owner)
        assertEquals(preview.layout.revision, patch.revision)
        val adoption = patch.operations[0] as UIPlacementAdoptRecommendation
        assertEquals(preview.layout.revision, adoption.revision)
        assertEquals(preview.recommendation.digest, adoption.recommendationDigest)
        assertEquals(edit.target, adoption.confirmed.single().target)
        val visibility = patch.operations[1] as UIPlacementSetVisibility
        assertEquals(edit.target, visibility.target)
        assertEquals(UIPlacementVisibility.Pinned, visibility.visibility)
        assertEquals(UIPlacementRevision("saved"), ready().layout.revision)
        assertNoRequests()
    }

    @Test fun bothCodedConflictsAndAnUncoded409ReadOnceWithoutReplaying() = withHub {
        request("GET")
        val rejections = listOf(
            MockResponse().setResponseCode(409),
            MockResponse().setResponseCode(400).setBody("""{"code":"revision_conflict","reread":true}"""),
            MockResponse().setResponseCode(400).setBody("""{"code":"recommendation_conflict","reread":true}"""),
        )
        rejections.forEachIndexed { index, reply ->
            val preview = ready()
            val revision = "current-$index"
            patchReply.set(reply)
            getReply.set(MockResponse().setBody(body(owner, revision)))
            assertEquals(UIPlacementEditResult.Conflict, reader.edit(preview, visibilityEdit(adoptBinding = true)))
            request("PATCH")
            request("GET")
            assertEquals(UIPlacementRevision(revision), ready().layout.revision)
            assertEquals(UIPlacementEditResult.Conflict, reader.edit(preview, visibilityEdit()))
            assertNoRequests()
        }
        patchReply.set(receipt("new-choice"))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(ready(), visibilityEdit()))
        request("PATCH")
        assertEquals(UIPlacementRevision("new-choice"), ready().layout.revision)
    }

    @Test fun a503DuringSaveKeepsTheLastLayoutAndBlocksWritesUntilAReadSucceeds() = withHub {
        request("GET")
        val preview = ready()
        patchReply.set(MockResponse().setResponseCode(503))
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(preview, visibilityEdit()))
        request("PATCH")
        assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
        assertEquals(preview, reader.state.value.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(preview, visibilityEdit()))
        assertNoRequests()

        getReply.set(MockResponse().setBody(body(owner, "back-online")))
        reader.refresh()
        request("GET")
        assertEquals(UIPlacementRevision("back-online"), ready().layout.revision)
    }

    @Test fun historicalHubDoesNotReceivePlacementRequests() = withHub(capable = false) {
        val state = reader.state.first { it.access == UIPlacementAccess.Unsupported }
        assertNull(state.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(layout(owner, "cached"), visibilityEdit()))
        assertNoRequests()
    }

    private fun withHub(capable: Boolean = true, block: suspend LiveHub.() -> Unit) = runBlocking(RequestManager("shown-assistant")) {
        val requests = Channel<RecordedRequest>(Channel.UNLIMITED)
        val sockets = Channel<WebSocket>(Channel.UNLIMITED)
        val getReply = AtomicReference(MockResponse().setBody(body(owner, "initial")))
        val patchReply = AtomicReference(MockResponse().setResponseCode(500))
        val features = if (capable) """["ui_placements_v1"]""" else "[]"
        val ownerField = if (capable) ""","ui_placements_owner":${ownerJson(owner)}""" else ""
        MockWebServer().use { server ->
            server.dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse = when (request.requestUrl?.encodedPath) {
                    "/api/v1/health" -> MockResponse().setBody("""{"ok":true,"hub_id":"test-hub"}""")
                    "/api/v1/ws" -> MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) {
                            webSocket.send("""{"type":"hello","hub_id":"test-hub","features":$features$ownerField}""")
                            if (UIPlacementsFeature in request.requestUrl?.queryParameter("features").orEmpty().split(',')) {
                                val _ = sockets.trySend(webSocket)
                            }
                        }
                    })
                    "/api/v1/navigation/placements" -> {
                        val _ = requests.trySend(request)
                        if (request.method == "PATCH") patchReply.get() else getReply.get()
                    }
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
                        LiveHub(reader, sockets.receive(), requests, getReply, patchReply).block()
                    }
                } finally {
                    scope.cancel()
                }
            }
        }
    }

    private inner class LiveHub(
        val reader: UIPlacementsReader,
        private val socket: WebSocket,
        private val requests: Channel<RecordedRequest>,
        val getReply: AtomicReference<MockResponse>,
        val patchReply: AtomicReference<MockResponse>,
    ) {
        suspend fun request(method: String): RecordedRequest = requests.receive().also {
            assertEquals(method, it.method)
            assertEquals("/api/v1/navigation/placements", it.path)
            assertNull(it.getHeader("X-Persona-Manager"))
        }

        suspend fun ready() = requireNotNull(reader.state.first { it.access == UIPlacementAccess.Ready }.snapshot)

        fun invalidate(revision: String) {
            assertTrue(socket.send(JsonCodec.encodeToString(ServerEventSerializer, change(owner, revision))))
        }

        fun assertNoRequests() = assertTrue(requests.tryReceive().isFailure)
    }

    private fun visibilityEdit(adoptBinding: Boolean = false) = UIPlacementVisibilityEdit(
        UIPlacementTarget(UIPlacementScope("android:regular"), UIPlacementRegionID("core/conversation.header"), UIPlacementID("core/conversation.find")),
        UIPlacementVisibility.Pinned,
        adoptBinding,
    )

    private fun receipt(revision: String) = MockResponse().setBody(
        JsonCodec.encodeToString(UIPlacementReceipt.serializer(), UIPlacementReceipt(layout(owner, revision).layout)),
    )

    private fun layout(owner: UIPlacementOwnerRef, revision: String) =
        UIPlacementSnapshot(UIPlacementLayout(owner, UIPlacementRevision(revision)), UIPlacementRecommendation(digest = "recommended"))

    private fun ownerJson(owner: UIPlacementOwnerRef) = JsonCodec.encodeToString(UIPlacementOwnerRef.serializer(), owner)

    private fun body(owner: UIPlacementOwnerRef, revision: String): String {
        return JsonCodec.encodeToString(UIPlacementSnapshot.serializer(), layout(owner, revision))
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
