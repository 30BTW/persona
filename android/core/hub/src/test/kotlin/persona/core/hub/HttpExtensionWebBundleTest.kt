package persona.core.hub

import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.*
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.SocketPolicy
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.api.*
import persona.core.contracts.generated.WebBundleLimits

class HttpExtensionWebBundleTest {
    private val http = OkHttpClient()
    private val status = """{"identity":{"extension_id":"notes","page_id":"report","manager":"work","install_id":"one"},
        "digest":"hash","page_revision":"rev","activation_id":"active","entry":"index.html","publisher":"Sample",
        "tier":"privileged","state":"enabled","provenance":"third_party_signed","files":[],"backend_artifact_digest":"backend",
        "grant":{"id":"grant","digest":"hash","page_revision":"rev","granted_at":"now"},
        "allowed_queries":["rows"],"action_contract":{"allowed_actions":["save"],"confirm_actions":["save"]}}"""
    private val binding = WebBundleBinding("hash", "rev", "active", "grant", "backend")

    private fun api(server: ProtocolCompatibilityMockServer) = HttpExtensionWebBundleApi(emptyFlow()) { path, headers, method, body, read ->
        val request = Request.Builder().url(server.url(path)).method(method, body)
        headers.forEach { (key, value) -> request.header(key, value) }
        http.newCall(request.build()).awaitConsumedResponse(read)
    }

    private fun json(text: String) = MockResponse().setHeader("Content-Type", "application/json; charset=utf-8").setBody(text)

    @Test fun discoveryOptsInOnlyOnCapableModernConnections() = runBlocking {
        ProtocolCompatibilityMockServer().use { server ->
            for ((capable, legacy) in listOf(true to false, false to false, true to true)) {
                val management = HttpExtensionManagement({ _, _, _, _ -> error("unexpected route") }, legacy = legacy,
                    webBundleCapable = capable, discover = { path, headers ->
                        val request = Request.Builder().url(server.url(path))
                        headers.forEach { (key, value) -> request.header(key, value) }
                        http.newCall(request.build()).execute()
                    })
                server.enqueue(json("""{"ui":[]}"""))
                management.uiPlaces("nav_page")
                val request = server.takeRequest()
                assertEquals(if (legacy) "/api/v1/plugins/-/ui?placement=nav_page" else "/api/v1/extensions/-/ui?placement=nav_page", request.path)
                assertEquals("android", request.getHeader("X-Persona-UI-Platform"))
                assertEquals(if (capable && !legacy) "web_bundle" else null, request.getHeader("X-Persona-UI-Capabilities"))
            }
        }
    }

    @Test fun ownerAndRuntimeRequestsBindTheCurrentGrantAndKeepStructuredData() = runBlocking {
        ProtocolCompatibilityMockServer().use { server ->
            val api = api(server)
            repeat(3) { server.enqueue(json(status)) }
            val current = api.getWebBundleStatus("notes", "report", "work")
            assertEquals(binding, current.binding())
            assertEquals(listOf("save"), current.actions.confirm)
            val owner = "/api/v1/extensions/notes/-/web-bundles/report"
            assertEquals(owner, server.takeRequest().path)
            api.authorizeWebBundle("notes", "report", current.intent, "work")
            api.revokeWebBundle("notes", "report", current.intent, "work")
            for (decision in listOf("authorize", "revoke")) {
                val request = server.takeRequest()
                assertEquals("$owner/$decision", request.path)
                assertEquals("work", request.getHeader(ManagerHeader))
                assertEquals("""{"digest":"hash","page_revision":"rev"}""", request.body.readUtf8())
            }
            val runtime = "/api/v1/extensions/notes/web-bundles/report"
            server.enqueue(json("""{"digest":"hash","revision":"rev","html":"<p>ok","entry":"index.html"}"""))
            api.loadWebBundlePayload("notes", "report", "hash", "work")
            assertEquals("$runtime/payload?digest=hash", server.takeRequest().path)
            val params = Json.parseToJsonElement("""{"rows":[1,false,null]}""")
            server.enqueue(json("""{"data":$params}"""))
            assertEquals(params, api.queryWebBundleData("notes", "report", "rows", WebBundleQuery(binding, params), "work").data)
            val query = server.takeRequest()
            assertEquals("$runtime/queries/rows", query.path)
            val body = Json.parseToJsonElement(query.body.readUtf8()).jsonObject
            assertFalse("user_gesture" in body)
            assertEquals(JsonPrimitive("grant"), body["grant_id"])
            assertEquals(JsonPrimitive("backend"), body["backend_artifact_digest"])
            server.enqueue(json("""{"data":$params}"""))
            val action = WebBundleAction(binding, true, true, params, mapOf("key" to "value"))
            assertEquals(params, api.invokeWebBundleAction("notes", "report", "save", action, "work").data)
            val post = server.takeRequest()
            assertEquals("$runtime/actions/save", post.path)
            val sent = Json.parseToJsonElement(post.body.readUtf8()).jsonObject
            assertEquals(params, sent["params"])
            assertEquals(JsonPrimitive(true), sent["user_gesture"])
            assertEquals(JsonPrimitive(true), sent["confirmed"])
            assertEquals(JsonPrimitive("value"), sent["payload"]?.jsonObject?.get("key"))
        }
    }

    @Test fun cancellingAPendingPayloadClosesTheUnderlyingCall() = runBlocking {
        ProtocolCompatibilityMockServer().use { server ->
            server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE))
            val api = api(server)
            val payload = launch(start = CoroutineStart.UNDISPATCHED) { api.loadWebBundlePayload("notes", "report", "hash") }
            assertEquals("/api/v1/extensions/notes/web-bundles/report/payload?digest=hash", server.takeRequest().path)
            val call = http.dispatcher.runningCalls().single()
            payload.cancelAndJoin()
            assertTrue(call.isCanceled())
        }
    }

    @Test fun rejectsStaleAuthorityAndBoundsUtf8AndChunkedBodies() = runBlocking {
        ProtocolCompatibilityMockServer().use { server ->
            val api = api(server)
            server.enqueue(json(status.replace("\"id\":\"grant\",\"digest\":\"hash\"", "\"id\":\"grant\",\"digest\":\"old\"")))
            assertTrue(runCatching { api.getWebBundleStatus("notes", "report") }.exceptionOrNull() is HubFailure)
            val query = WebBundleQuery(binding, null)
            val action = WebBundleAction(binding, true, false)
            val large = JsonPrimitive("é".repeat(WebBundleLimits.QUERY_REQUEST_BYTES_MOST / 2))
            assertTrue(runCatching { api.queryWebBundleData("notes", "report", "rows", query.copy(params = large)) }.exceptionOrNull() is IllegalArgumentException)
            assertTrue(runCatching { api.invokeWebBundleAction("notes", "report", "save", action.copy(params = large)) }.exceptionOrNull() is IllegalArgumentException)
            assertTrue(runCatching { api.invokeWebBundleAction("notes", "report", "..", action) }.exceptionOrNull() is IllegalArgumentException)
            for (limit in listOf(WebBundleLimits.ACTION_BYTES_MOST, WebBundleLimits.QUERY_RESPONSE_BYTES_MOST, WebBundleLimits.PAYLOAD_BYTES_MOST)) {
                server.enqueue(json("").setChunkedBody(" ".repeat(limit + 1), 8192))
                val failure = runCatching {
                    when (limit) {
                        WebBundleLimits.ACTION_BYTES_MOST -> api.invokeWebBundleAction("notes", "report", "save", action)
                        WebBundleLimits.QUERY_RESPONSE_BYTES_MOST -> api.queryWebBundleData("notes", "report", "rows", query)
                        else -> api.loadWebBundlePayload("notes", "report", "hash")
                    }
                }.exceptionOrNull()
                assertEquals(HubError.Protocol, (failure as HubFailure).kind)
            }
        }
    }
}
