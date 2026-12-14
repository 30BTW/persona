@file:OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)

package persona.feature.settings

import kotlinx.coroutines.*
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.ExtensionUiEvent
import persona.core.contracts.WebBundleGrantRevoked
import persona.core.contracts.api.*
import persona.core.contracts.generated.*

class ExtensionWebBundleBridgeTest {
    private val place = ExtensionUiPlace("notes", "report", webBundle = ExtensionWebBundle(ExtensionWebBundleTier.Privileged, "index.html"))
    private val sent = mutableListOf<JsonObject>()
    private val copied = mutableListOf<ExtensionCopyAction>()
    private val prompts = mutableListOf<Pair<String, Boolean>>()
    private var allowed = false
    private var sequence = 0
    private fun WebBundleBridge.ready() = receive("""{"nonce":"instance","kind":"ready"}""", true, 0) {
        sent.add(Json.parseToJsonElement(it).jsonObject)
    }
    private fun WebBundleBridge.post(kind: String, name: String, params: String = "{}", gesture: Boolean = false,
                                     main: Boolean = true, nonce: String = "instance", time: Long = 100) {
        receive("""{"nonce":"$nonce","kind":"$kind","id":${++sequence},"name":"$name","gesture":$gesture,"params":$params}""",
            main, time) { error("Only the authenticated channel can reply") }
    }

    private fun CoroutineScope.bridge(api: BundleApi) = WebBundleBridge(this, api, api.status, "instance", copied::add,
        { name, destructive -> prompts.add(name to destructive); allowed }, { fail("Unexpected stop") }).apply { ready() }

    @Test fun queriesNeedAnExactGrantNotATapAndStaticPagesNeverReachTheApi() = runTest {
        val api = BundleApi()
        val bridge = backgroundScope.bridge(api)
        val input = """{"filter":[1,true,null]}"""
        bridge.post("query", "notes.list", input, main = false)
        bridge.post("query", "notes.list", input, nonce = "expired")
        bridge.post("query", "notes.list.other")
        bridge.post("query", "notes.list", input)
        sequence--
        bridge.post("query", "notes.list", input)
        runCurrent()
        assertEquals(1, api.queries.size)
        assertEquals(2, sent.size)
        assertEquals(JsonPrimitive(false), sent.first()["ok"])
        assertEquals(JsonPrimitive("instance"), sent.last()["nonce"])
        assertEquals(Json.parseToJsonElement(input), sent.last()["value"])
        val static = BundleApi(api.status.copy(tier = ExtensionWebBundleTier.Static))
        val restricted = backgroundScope.bridge(static)
        restricted.post("query", "notes.list")
        restricted.gesture.record(100)
        restricted.post("action", "save", gesture = true)
        runCurrent()
        assertTrue(static.queries.isEmpty() && static.actions.isEmpty())
        assertTrue(sent.takeLast(2).all { it["ok"] == JsonPrimitive(false) })
    }

    @Test fun gestureIsNativeFreshAndSingleUseAndConfirmationCannotComeFromGuestData() = runTest {
        val api = BundleApi()
        val bridge = backgroundScope.bridge(api)
        bridge.post("action", "save", gesture = true)
        runCurrent()
        bridge.gesture.record(100)
        bridge.post("action", "save", gesture = true, time = 2000)
        runCurrent()
        bridge.gesture.record(100)
        bridge.post("action", "share", """{"confirmed":true}""", true)
        bridge.post("action", "save", gesture = true)
        runCurrent()
        assertEquals(listOf("share" to false), prompts)
        assertTrue(api.actions.isEmpty())
        allowed = true
        bridge.gesture.record(100)
        bridge.post("action", "delete", """{"ids":[1,2]}""", true)
        runCurrent()
        assertEquals("delete" to true, prompts.last())
        assertTrue(api.actions.single().confirmed)
        assertEquals(api.actions.single().params, sent.last().getValue("value").jsonObject["data"])
        bridge.gesture.record(100)
        bridge.post("legacy", "save", """{"field":"note"}""", true)
        runCurrent()
        assertEquals(mapOf("field" to "note"), api.actions.last().payload)
        assertNull(api.actions.last().params)
        bridge.gesture.record(100)
        bridge.post("action", "admin", gesture = true)
        runCurrent()
        assertEquals(2, api.actions.size)
    }

    @Test fun sensitiveCopyAndUtf8LimitsApplyBeforeDispatch() = runTest {
        val api = BundleApi()
        val bridge = backgroundScope.bridge(api)
        val options = """{"text":"temporary","sensitive":true,"clearAfterSeconds":10}"""
        bridge.post("copy", "", options, true)
        runCurrent()
        bridge.gesture.record(100)
        bridge.post("copy", "", options.replace("10", "1"), true)
        runCurrent()
        bridge.gesture.record(100)
        bridge.post("copy", "", options, true)
        runCurrent()
        assertEquals(listOf(ExtensionCopyAction("temporary", true, 10)), copied)
        bridge.post("query", "notes.list", JsonPrimitive("é".repeat(32768)).toString())
        bridge.gesture.record(100)
        bridge.post("action", "save", JsonPrimitive("é".repeat(8192)).toString(), true)
        runCurrent()
        assertTrue(api.actions.isEmpty() && api.queries.isEmpty())
        assertTrue(sent.takeLast(2).all { it["ok"] == JsonPrimitive(false) })
    }

    @Test fun stoppingDuringPayloadLoadCannotMountALateDocument() = runTest {
        val cancelled = CompletableDeferred<Unit>()
        val page = WebBundlePage(backgroundScope, BundleApi(), place, "work", {
            try { awaitCancellation() } finally { cancelled.complete(Unit) }
        }, copied::add)
        page.refresh()
        runCurrent()
        assertTrue(page.status!!.enabled)
        page.decide(false)
        runCurrent()
        assertTrue(cancelled.isCompleted)
        assertTrue(page.status!!.revoked)
        assertNull(page.run)
    }

    @Test fun revocationCancelsInFlightWorkAndDismissesNativeConfirmation() = runTest {
        val cancelled = CompletableDeferred<Unit>()
        val api = object : BundleApi() {
            override suspend fun queryWebBundleData(extensionId: String, pageId: String, query: String, req: WebBundleQuery, manager: String?): ExtensionUIQueryResult {
                try { awaitCancellation() } finally { cancelled.complete(Unit) }
            }
        }
        val page = WebBundlePage(backgroundScope, api, place, "work", { ExtensionWebBundleDocument("", emptySet(), "instance") }, copied::add)
        page.refresh()
        runCurrent()
        val bridge = requireNotNull(page.run).bridge
        bridge.ready()
        bridge.post("query", "notes.list")
        bridge.gesture.record(100)
        bridge.post("action", "delete", gesture = true)
        runCurrent()
        val prompt = requireNotNull(page.confirmation)
        page.revoked(WebBundleGrantRevoked("other", "grant"))
        assertNotNull(page.run)
        page.revoked(WebBundleGrantRevoked("work", "grant"))
        assertNull(page.run)
        assertNull(page.confirmation)
        prompt.answer.complete(true)
        runCurrent()
        assertTrue(cancelled.isCompleted && api.actions.isEmpty() && sent.isEmpty())
        page.refresh()
        runCurrent()
        assertNull(page.run)
        assertTrue(page.status!!.revoked)
    }

    @Test fun authorizationPrecedesLoadAndOnlyAuthorityChangesReplaceTheDocument() = runTest {
        val api = BundleApi(bundleStatus().copy(grant = null, state = WebBundleState.Pending))
        var loads = 0
        val page = WebBundlePage(backgroundScope, api, place, "work", {
            loads++
            ExtensionWebBundleDocument("", emptySet(), "instance")
        }, copied::add)
        page.refresh()
        runCurrent()
        assertEquals(0, loads)
        page.decide(true)
        runCurrent()
        api.status = bundleStatus()
        val bridge = requireNotNull(page.run).bridge
        bridge.ready()
        val tokens = HtmlThemeTokens.RequiredVariables.associateWith { "test" }
        bridge.updateTheme(HtmlThemeTokens(true, "dark", tokens))
        assertEquals(25, sent.last().getValue("theme").jsonObject.getValue("tokens").jsonObject.size)
        page.invalidate(ExtensionUiEvent("notes", "report", invalidate = true, manager = "work"))
        runCurrent()
        assertEquals(JsonPrimitive("ui.invalidate"), sent.last()["kind"])
        assertSame(bridge, page.run?.bridge)
        api.status = api.status.copy(digest = "new", grant = api.status.grant!!.copy(digest = "new", id = "new"))
        page.refresh()
        runCurrent()
        assertNotSame(bridge, page.run?.bridge)
        assertEquals(2, loads)
        bridge.post("query", "notes.list")
        page.decide(false)
        assertNull(page.run)
        runCurrent()
        assertTrue(api.queries.isEmpty() && page.status!!.revoked)
    }
}
