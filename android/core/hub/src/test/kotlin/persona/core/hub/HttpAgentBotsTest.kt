package persona.core.hub

import java.net.InetAddress
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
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
import persona.core.contracts.BotRef
import persona.core.contracts.Endpoint
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotRows

class HttpAgentBotsTest {
    private val loopback = InetAddress.getLoopbackAddress().hostAddress!!

    private fun startHub(requests: Channel<RecordedRequest>, answer: () -> MockResponse): MockWebServer = MockWebServer().apply {
        dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse = when (request.path!!.substringBefore('?').let { if (it.startsWith("/api/v1/agents/sessions/")) "one row" else it }) {
                "/api/v1/health" -> MockResponse().setBody("""{"ok":true,"hub_id":"test-hub"}""")
                "/api/v1/ws" -> MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                    override fun onOpen(webSocket: WebSocket, response: Response) {
                        webSocket.send("""{"type":"hello","hub_id":"test-hub","features":[]}""")
                    }
                })
                "/api/v1/agents/sessions", "/api/v1/agents/prefs", "one row" -> { requests.trySend(request); answer() }
                else -> MockResponse().setBody("{}")
            }
        }
        start(InetAddress.getLoopbackAddress(), 0)
    }

    private fun connectionFor(server: MockWebServer) = OkHttpHubConnection(
        HubConnectionConfig("test-hub", null, "bots-token",
            listOf(Endpoint(server.url("/").newBuilder().host(loopback).build().toString().trimEnd('/'), "name")), "test-device"),
        HubNetwork("online"),
    )

    private fun read(answer: () -> MockResponse, isCurrent: () -> Boolean = { true }, check: (Result<List<AgentBot>>, Channel<RecordedRequest>) -> Unit) =
        ask(answer, isCurrent, { it.read().bots }, check)

    private fun <T> ask(answer: () -> MockResponse, isCurrent: () -> Boolean = { true }, what: suspend (HttpAgentBots) -> T, check: (Result<T>, Channel<RecordedRequest>) -> Unit) =
        runBlocking {
            val requests = Channel<RecordedRequest>(Channel.UNLIMITED)
            startHub(requests, answer).use { server ->
                connectionFor(server).use { connection ->
                    withTimeout(5_000) { connection.currentHello.first { it != null } }
                    check(runCatching { withTimeout(5_000) { what(HttpAgentBots(connection, isCurrent)) } }, requests)
                }
            }
        }

    @Test fun readsTheBotsWithThePairingsCredentialAndNamesNoAssistant() = read({
        MockResponse().setBody("""{"sessions":[{"id":"lark:one","title":"Somebody"},
            {"id":"bot_a:endpoint","title":"Research bot","rankTimeMs":5,"bot":{"machineId":"studio","sessionId":"chat"}}]}""")
    }) { result, requests ->
        assertEquals(listOf(AgentBot(id = "bot_a:endpoint", name = "Research bot", machineId = "studio", sessionId = "chat", activeAtMs = 5)),
            result.getOrThrow())
        val request = requests.tryReceive().getOrThrow()
        assertEquals("GET", request.method)
        assertEquals("/api/v1/agents/sessions", request.path)
        assertEquals("Bearer bots-token", request.getHeader("Authorization"))
        assertNull(request.getHeader("X-Persona-Manager"))
    }

    @Test fun aHubWithoutTheListHasNoBots() {
        for (status in listOf(404, 405)) read({ MockResponse().setResponseCode(status).setBody("""{"error":"no route"}""") }) { result, _ ->
            assertEquals(emptyList<AgentBot>(), result.getOrThrow())
        }
    }

    @Test fun thePinsAreTheOnesEveryClientShares() {
        ask({ MockResponse().setBody("""{"pins":["bot_a:endpoint","lark:one",4],"hidden":{}}""") }, what = { it.pins() }) { result, requests ->
            assertEquals(setOf("bot_a:endpoint", "lark:one"), result.getOrThrow())
            assertEquals("/api/v1/agents/prefs", requests.tryReceive().getOrThrow().path)
        }
        ask({ MockResponse().setResponseCode(404).setBody("{}") }, what = { it.pins() }) { result, _ -> assertEquals(emptySet<String>(), result.getOrThrow()) }
        ask({ MockResponse().setResponseCode(502).setBody("{}") }, what = { it.pins() }) { result, _ -> assertTrue(result.isFailure) }
    }

    @Test fun oneRowIsAskedForByItsIdAndAnotherOneIsNoAnswer() {
        fun row(id: String) = MockResponse().setBody("""{"session":{"id":"$id","title":"Helper","bot":{"machineId":"studio","botId":"b-1","blocked":true}}}""")
        ask({ row("bot_a/b:end point") }, what = { it.row("bot_a/b:end point") }) { result, requests ->
            assertEquals(listOf(BotRef("studio", "b-1") to true), result.getOrThrow().bots.map { it.ref to it.blocked })
            assertEquals("/api/v1/agents/sessions/bot_a%2Fb:end%20point", requests.tryReceive().getOrThrow().path)
        }
        ask({ MockResponse().setBody("""{"session":{"id":"mine","title":"Helper"}}""") }, what = { it.row("mine") }) { result, _ -> assertEquals(AgentBotRows(others = setOf("mine")), result.getOrThrow()) }
        ask({ MockResponse().setResponseCode(404).setBody("{}") }, what = { it.row("mine") }) { result, _ -> assertEquals(AgentBotRows(), result.getOrThrow()) }
        for (answer in listOf(row("other"), MockResponse().setBody("""{"session":{"id":"other"}}"""), MockResponse().setResponseCode(502)))
            ask({ answer }, what = { it.row("mine") }) { result, _ -> assertTrue(result.isFailure) }
    }

    @Test fun aFailureIsNoEmptyList() {
        for (answer in listOf(MockResponse().setResponseCode(502).setBody("""{"error":"away"}"""), MockResponse().setBody("not json")))
            read({ answer }) { result, _ -> assertTrue(result.isFailure) }
    }

    @Test fun anAnswerOfAnEndedPairingIsDropped() = read({ MockResponse().setBody("""{"sessions":[]}""") }, isCurrent = { false }) { result, requests ->
        assertTrue(result.exceptionOrNull() is CancellationException)
        assertTrue(requests.tryReceive().isFailure)
    }
}
