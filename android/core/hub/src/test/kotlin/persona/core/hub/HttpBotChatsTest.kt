package persona.core.hub

import java.net.InetAddress
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Endpoint
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import persona.core.contracts.api.BotChat
import persona.core.contracts.api.BotTarget

/** A bot's chats on the wire: the exact routes, and no answer about anything else is ever taken for this bot's. */
class HttpBotChatsTest {
    private val loopback = InetAddress.getLoopbackAddress().hostAddress!!
    private val target = BotTarget("bot_orca-example:endpoint", "m1", "b-1")
    private val asked = java.util.Collections.synchronizedList(mutableListOf<Pair<String, String>>())

    private fun <T> hub(answer: (RecordedRequest) -> MockResponse, isCurrent: () -> Boolean = { true }, use: suspend (HttpBotChats) -> T): Result<T> = runBlocking {
        MockWebServer().apply {
            dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse = when (request.path!!.substringBefore('?')) {
                    "/api/v1/health" -> MockResponse().setBody("""{"ok":true,"hub_id":"test-hub"}""")
                    "/api/v1/ws" -> MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) { webSocket.send("""{"type":"hello","hub_id":"test-hub","features":[]}""") }
                    })
                    else -> if ("/agents/sessions/" in request.path!!) {
                        asked += "${request.method} ${request.path}" to request.body.readUtf8()
                        answer(request)
                    } else MockResponse().setBody("{}")
                }
            }
            start(InetAddress.getLoopbackAddress(), 0)
        }.use { server ->
            OkHttpHubConnection(HubConnectionConfig("test-hub", null, "bots-token",
                listOf(Endpoint(server.url("/").newBuilder().host(loopback).build().toString().trimEnd('/'), "name")), "test-device"), HubNetwork("online")).use { connection ->
                withTimeout(5_000) { connection.currentHello.first { it != null } }
                runCatching { withTimeout(5_000) { use(HttpBotChats(connection, isCurrent)) } }
            }
        }
    }

    private fun body(text: String): (RecordedRequest) -> MockResponse = { MockResponse().setBody(text) }

    @Test fun theListIsThisBotsAndSaysWhatItAllows() {
        val list = hub(body("""{"machineId":"m1","botId":"b-1","canCreate":true,"chats":[{"chatId":"c1","sessionId":"home1","title":"Home","home":true,"lastActiveMs":456},
            {"chatId":"c3","sessionId":"run1","automatic":true},{"chatId":"c4","title":"Sketch","closed":true,"canOpen":true},{"title":"No id"},{"chatId":"c1","title":"Twice"},7]}""")) { it.list(target) }.getOrThrow()
        assertEquals("GET /api/v1/agents/sessions/bot_orca-example:endpoint/chats", asked.single().first)
        assertEquals(target, list.target)
        assertTrue(list.canCreate)
        assertEquals(listOf(BotChat("c1", "home1", "Home", home = true, lastActiveMs = 456), BotChat("c3", "run1", automatic = true),
            BotChat("c4", title = "Sketch", closed = true, canOpen = true)), list.chats)
        for (none in listOf("[]", "null"))
            assertEquals(none, emptyList<BotChat>(), hub(body("""{"machineId":"m1","botId":"b-1","chats":$none}""")) { it.list(target) }.getOrThrow().chats)
        // Only an explicit true allows a start.
        for (said in listOf("", ""","canCreate":"true"""", ""","canCreate":null"""))
            assertEquals(said, false, hub(body("""{"machineId":"m1","botId":"b-1","chats":[]$said}""")) { it.list(target) }.getOrThrow().canCreate)
    }

    @Test fun openAndCreateNameTheExactBotAndChat() {
        val done = """{"machineId":"m1","botId":"b-1","chatId":"c4","sessionId":"old1"}"""
        assertEquals(SessionKey("m1", "old1"), hub(body(done)) { it.open(target, "c4") }.getOrThrow())
        assertEquals(SessionKey("m1", "old1"), hub(body(done)) { it.create(target, "11111111-2222-3333-4444-555555555555") }.getOrThrow())
        assertEquals(listOf("POST /api/v1/agents/sessions/bot_orca-example:endpoint/chats/open", "POST /api/v1/agents/sessions/bot_orca-example:endpoint/chats"), asked.map { it.first })
        fun sent(at: Int) = JsonCodec.parseToJsonElement(asked[at].second).jsonObject.mapValues { it.value.jsonPrimitive.content }
        assertEquals(mapOf("machineId" to "m1", "botId" to "b-1", "chatId" to "c4"), sent(0))
        assertEquals(mapOf("machineId" to "m1", "botId" to "b-1", "clientId" to "11111111-2222-3333-4444-555555555555"), sent(1))
    }

    @Test fun anAnswerAboutAnythingElseOpensNothing() {
        for (other in listOf("""{"machineId":"m2","botId":"b-1","chatId":"c4","sessionId":"old1"}""", """{"machineId":"m1","botId":"b-2","chatId":"c4","sessionId":"old1"}""",
            """{"machineId":"m1","botId":"b-1","chatId":"c4"}""", """{"machineId":"m1","botId":"b-1","sessionId":"old1"}""", "{}", "[]", "<html>")) {
            assertEquals(other, HubError.Protocol, (hub(body(other)) { it.open(target, "c4") }.exceptionOrNull() as HubFailure).kind)
            assertEquals(other, HubError.Protocol, (hub(body(other)) { it.create(target, "id") }.exceptionOrNull() as HubFailure).kind)
            assertEquals(other, HubError.Protocol, (hub(body(other)) { it.list(target) }.exceptionOrNull() as HubFailure).kind)
        }
        val another = hub(body("""{"machineId":"m1","botId":"b-1","chatId":"c9","sessionId":"x"}""")) { it.open(target, "c4") }
        assertEquals("another chat than the one asked for", HubError.Protocol, (another.exceptionOrNull() as HubFailure).kind)
    }

    /** The hub answers a read within 20 s and a start or an open within 50 s; the last moment must still be heard. */
    @Test fun openingAndStartingOutwaitTheHub() {
        assertTrue(HttpBotChats.WRITE_SECONDS >= 60)
        assertTrue(HttpBotChats.READ_SECONDS > 20)
    }

    @Test fun aRefusalKeepsItsStatusAndAnEndedPairingAsksNothing() {
        for (status in listOf(400, 404, 409, 502))
            assertEquals(status, (hub({ MockResponse().setResponseCode(status).setBody("""{"error":"no"}""") }) { it.create(target, "id") }.exceptionOrNull() as HubFailure).status)
        asked.clear()
        assertTrue(hub(body("{}"), isCurrent = { false }) { it.list(target) }.exceptionOrNull() is CancellationException)
        assertEquals(emptyList<Any>(), asked)
    }
}
