package persona.core.hub

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.long
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test
import persona.core.contracts.ArtifactDraftJsonRequest
import persona.core.contracts.ArtifactDraftPublishRequest
import persona.core.contracts.ArtifactNetworkLevel
import persona.core.contracts.ArtifactStatus
import persona.core.contracts.ArtifactUpdateRequest
import persona.core.contracts.ArtifactsApiException

class HttpArtifactsApiTest {
    private lateinit var server: MockWebServer
    private lateinit var api: HttpArtifactsApi

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        val client = OkHttpClient()
        api = HttpArtifactsApi(
            execute = { path, method, body, headers, _ ->
                val url = server.url(path.removePrefix("/"))
                val req = Request.Builder().url(url).method(method, body)
                headers.forEach { (k, v) -> req.header(k, v) }
                client.newCall(req.build()).execute()
            },
        )
    }

    @After
    fun tearDown() {
        server.shutdown()
    }

    @Test
    fun fetchesConfigAndListAndLinkAndPreviewToken() = runBlocking {
        server.enqueue(
            MockResponse().setBody(
                """{"enabled":true,"public_origin":"https://pages.example.com","mode":"path","default_network":"standard","default_allow_downloads":false,"default_expiry_days":7,"globally_paused":false,"limits":{"max_site_bytes":1024}}""",
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """{"globally_paused":true,"artifacts":[{"artifact_id":"art_1","title":"Demo","status":"active","current_version":2,"revision":4,"network_level":"standard","file_count":1,"total_bytes":512,"view_count":9}]}""",
            ),
        )
        server.enqueue(MockResponse().setBody("""{"url":"https://pages.example.com/s/tok123/"}"""))
        server.enqueue(MockResponse().setBody("""{"preview_url":"https://pages.example.com/p/prev123/","expires_at":"2026-12-15T00:00:00Z"}"""))

        val cfg = api.getConfig()
        assertTrue(cfg.enabled)
        assertEquals("https://pages.example.com", cfg.publicOrigin)
        assertEquals("/api/v1/artifacts/config", server.takeRequest().path)

        val list = api.listArtifacts()
        assertTrue(list.globallyPaused)
        assertEquals("art_1", list.artifacts.single().artifactId)
        assertEquals("/api/v1/artifacts", server.takeRequest().path)

        val link = api.getArtifactLink("art_1")
        assertEquals("https://pages.example.com/s/tok123/", link.url)
        assertEquals("/api/v1/artifacts/art_1/link", server.takeRequest().path)

        val preview = api.mintPreviewToken("art_1")
        assertEquals("https://pages.example.com/p/prev123/", preview.previewUrl)
        val previewReq = server.takeRequest()
        assertEquals("POST", previewReq.method)
        assertEquals("/api/v1/artifacts/art_1/preview-token", previewReq.path)
    }

    @Test
    fun updatesRestoresRevokesAndRepublishesArtifact() = runBlocking {
        val artJson = """{"artifact":{"artifact_id":"art_1","title":"Demo","status":"active","current_version":3,"revision":5,"network_level":"standard","auto_update_enabled":false}}"""
        val revokedJson = """{"artifact":{"artifact_id":"art_1","title":"Demo","status":"revoked","current_version":3,"revision":6,"network_level":"standard"}}"""
        val republishedJson = """{"artifact":{"artifact_id":"art_1","title":"Demo","status":"active","current_version":3,"revision":7,"network_level":"standard","url":"https://pages.example.com/s/newtok/"}}"""

        server.enqueue(MockResponse().setBody(artJson))
        server.enqueue(MockResponse().setBody("""{"versions":[{"version":2,"title":"Old","network_level":"standard","by_kind":"owner","file_count":1,"total_bytes":100}]}"""))
        server.enqueue(MockResponse().setBody(artJson))
        server.enqueue(MockResponse().setBody(revokedJson))
        server.enqueue(MockResponse().setBody(republishedJson))

        val patched = api.updateArtifact(
            "art_1",
            ArtifactUpdateRequest(expectedRevision = 4, expiresInDays = 30, autoUpdateEnabled = false),
        )
        assertEquals(5L, patched.revision)
        val patchReq = server.takeRequest()
        assertEquals("PATCH", patchReq.method)
        assertEquals("/api/v1/artifacts/art_1", patchReq.path)
        val patchBody = Json.parseToJsonElement(patchReq.body.readUtf8()).jsonObject
        assertEquals(4L, patchBody["expected_revision"]!!.jsonPrimitive.long)
        assertEquals(30, patchBody["expires_in_days"]!!.jsonPrimitive.int)
        assertEquals(false, patchBody["auto_update_enabled"]!!.jsonPrimitive.boolean)

        val versions = api.listVersions("art_1")
        assertEquals(1, versions.size)
        assertEquals(2, versions.single().version)
        assertEquals("/api/v1/artifacts/art_1/versions", server.takeRequest().path)

        val restored = api.restoreVersion("art_1", version = 2, expectedRevision = 5)
        assertEquals(3, restored.currentVersion)
        val restoreReq = server.takeRequest()
        assertEquals("POST", restoreReq.method)
        assertEquals("/api/v1/artifacts/art_1/restore", restoreReq.path)
        val restoreBody = Json.parseToJsonElement(restoreReq.body.readUtf8()).jsonObject
        assertEquals(2, restoreBody["version"]!!.jsonPrimitive.int)
        assertEquals(5L, restoreBody["expected_revision"]!!.jsonPrimitive.long)

        val revoked = api.revokeArtifact("art_1", expectedRevision = 5)
        assertEquals(ArtifactStatus.Revoked, revoked.status)
        val revokeReq = server.takeRequest()
        assertEquals("DELETE", revokeReq.method)
        assertEquals("/api/v1/artifacts/art_1?expected_revision=5", revokeReq.path)

        val republished = api.republishArtifact("art_1", expectedRevision = 6, expiresInDays = 7)
        assertEquals("https://pages.example.com/s/newtok/", republished.url)
        val repubReq = server.takeRequest()
        assertEquals("POST", repubReq.method)
        assertEquals("/api/v1/artifacts/art_1/republish", repubReq.path)
    }

    @Test
    fun uploadsDraftPublishesWithConfirmationBindingAndDeclines() = runBlocking {
        server.enqueue(
            MockResponse().setResponseCode(201).setBody(
                """{"draft":{"draft_id":"drf_1","title":"Landing","status":"pending","revision":1,"content_sha256":"sha_abc","network_level":"offline","file_count":1,"total_bytes":24},"preview_url":"https://pages.example.com/p/p1/"}""",
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """{"artifact":{"artifact_id":"art_new","title":"Landing","status":"active","current_version":1,"revision":1,"url":"https://pages.example.com/s/s1/"}}""",
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """{"draft":{"draft_id":"drf_2","title":"Skip","status":"declined","revision":2}}""",
            ),
        )

        val uploaded = api.createDraftUpload(
            bytes = "<h1>Hello</h1>".toByteArray(),
            contentType = "text/html",
            title = "Landing",
            summary = "Short summary",
            networkLevel = ArtifactNetworkLevel.Offline,
            allowDownloads = false,
            expiresInDays = 7,
        )
        assertEquals("drf_1", uploaded.draft.draftId)
        assertEquals("https://pages.example.com/p/p1/", uploaded.previewUrl)
        val uploadReq = server.takeRequest()
        assertEquals("POST", uploadReq.method)
        assertTrue(uploadReq.path!!.startsWith("/api/v1/artifact-drafts?"))
        assertTrue(uploadReq.path!!.contains("title=Landing"))
        assertTrue(uploadReq.path!!.contains("network=offline"))
        assertTrue(uploadReq.path!!.contains("expires_in_days=7"))
        assertTrue(uploadReq.getHeader("Content-Type")!!.startsWith("text/html"))

        val published = api.publishDraft(
            draftId = "drf_1",
            request = ArtifactDraftPublishRequest(
                expectedRevision = 1,
                contentSha256 = "sha_abc",
                confirmed = true,
                expiresInDays = 30,
                autoUpdate = true,
            ),
        )
        assertEquals("art_new", published.artifactId)
        val pubReq = server.takeRequest()
        assertEquals("POST", pubReq.method)
        assertEquals("/api/v1/artifact-drafts/drf_1/publish", pubReq.path)
        val pubBody = Json.parseToJsonElement(pubReq.body.readUtf8()).jsonObject
        assertEquals(1L, pubBody["expected_revision"]!!.jsonPrimitive.long)
        assertEquals("sha_abc", pubBody["content_sha256"]!!.jsonPrimitive.content)
        assertEquals(true, pubBody["confirmed"]!!.jsonPrimitive.boolean)
        assertEquals(30, pubBody["expires_in_days"]!!.jsonPrimitive.int)
        assertEquals(true, pubBody["auto_update"]!!.jsonPrimitive.boolean)

        val declined = api.declineDraft("drf_2", expectedRevision = 1)
        assertEquals("drf_2", declined.draftId)
        val decReq = server.takeRequest()
        assertEquals("POST", decReq.method)
        assertEquals("/api/v1/artifact-drafts/drf_2/decline", decReq.path)
    }

    @Test
    fun maps409DraftChangedAnd404OldHubAndPreserves401PairingExpired() = runBlocking {
        server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"draft_changed","error":"Draft changed"}"""))
        try {
            api.publishDraft("drf_1", ArtifactDraftPublishRequest(1, "old_sha", true, 7, false))
            fail("Expected ArtifactsApiException")
        } catch (ex: ArtifactsApiException) {
            assertEquals(409, ex.httpStatus)
            assertTrue(ex.isDraftChanged)
        }

        server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"not found"}"""))
        try {
            api.getConfig()
            fail("Expected ArtifactsApiException")
        } catch (ex: ArtifactsApiException) {
            assertEquals(404, ex.httpStatus)
            assertTrue(ex.isUnavailableEndpoint)
        }

        server.enqueue(MockResponse().setResponseCode(401).setBody("""{"error":"unauthorized"}"""))
        try {
            api.getConfig()
            fail("Expected HubFailure(PairingExpired)")
        } catch (ex: HubFailure) {
            assertEquals(HubError.PairingExpired, ex.kind)
        }
    }

    @Test
    fun supportsInPlaceNewVersionUploadsJsonDraftReuseAnd409NotActive() = runBlocking {
        // Binary upload targeting an existing artifact with draft reuse and keep-current expiry (omits expires_in_days).
        server.enqueue(
            MockResponse().setResponseCode(200).setBody(
                """{"draft":{"draft_id":"drf_upd_1","target_artifact_id":"art_live","title":"Live Page","summary":"Inherited summary","status":"pending","revision":2,"content_sha256":"sha_zip","network_level":"standard","suggested_expiry_days":-1,"current_expires_at":"2026-12-25T00:00:00Z","file_count":3,"total_bytes":512},"preview_url":"https://pages.example.com/p/p2/"}""",
            ),
        )
        // JSON pasted HTML targeting an existing artifact with draft reuse.
        server.enqueue(
            MockResponse().setResponseCode(200).setBody(
                """{"draft":{"draft_id":"drf_upd_1","target_artifact_id":"art_live","title":"Live Page","summary":"","status":"pending","revision":3,"content_sha256":"sha_html","network_level":"offline","suggested_expiry_days":-1,"current_expiry_long_term":true,"file_count":1,"total_bytes":32},"preview_url":"https://pages.example.com/p/p3/"}""",
            ),
        )
        // Publish keeping current expiry omits expires_in_days in JSON payload.
        server.enqueue(
            MockResponse().setBody(
                """{"artifact":{"artifact_id":"art_live","title":"Live Page","status":"active","current_version":2,"revision":4,"url":"https://pages.example.com/s/same_link/"}}""",
            ),
        )
        // 409 not_active when target is revoked or expired.
        server.enqueue(
            MockResponse().setResponseCode(409).setBody("""{"code":"not_active","error":"Target is not active"}"""),
        )

        val zipDraft = api.createDraftUpload(
            bytes = byteArrayOf(0x50, 0x4b, 0x03, 0x04),
            contentType = "application/zip",
            title = "Live Page",
            summary = "Inherited summary",
            networkLevel = ArtifactNetworkLevel.Standard,
            allowDownloads = false,
            expiresInDays = null,
            targetArtifactId = "art_live",
            draftId = "drf_upd_1",
        )
        assertEquals("drf_upd_1", zipDraft.draft.draftId)
        assertEquals("art_live", zipDraft.draft.targetArtifactId)
        assertEquals(-1, zipDraft.draft.suggestedExpiryDays)
        assertEquals("2026-12-25T00:00:00Z", zipDraft.draft.currentExpiresAt)
        val zipReq = server.takeRequest()
        assertEquals("POST", zipReq.method)
        assertTrue(zipReq.path!!.contains("target_artifact_id=art_live"))
        assertTrue(zipReq.path!!.contains("draft_id=drf_upd_1"))
        assertFalse(zipReq.path!!.contains("expires_in_days="))
        assertTrue(zipReq.getHeader("Content-Type")!!.startsWith("application/zip"))

        val jsonDraft = api.createDraftJson(
            ArtifactDraftJsonRequest(
                draftId = "drf_upd_1",
                title = "Live Page",
                summary = "",
                networkLevel = ArtifactNetworkLevel.Offline,
                allowDownloads = false,
                targetArtifactId = "art_live",
                suggestedExpiryDays = null,
                html = "<h1>Updated</h1>",
            ),
        )
        assertEquals(3L, jsonDraft.draft.revision)
        assertTrue(jsonDraft.draft.currentExpiryLongTerm)
        val jsonReq = server.takeRequest()
        assertEquals("POST", jsonReq.method)
        assertEquals("/api/v1/artifact-drafts", jsonReq.path)
        val jsonBody = Json.parseToJsonElement(jsonReq.body.readUtf8()).jsonObject
        assertEquals("drf_upd_1", jsonBody["draft_id"]!!.jsonPrimitive.content)
        assertEquals("art_live", jsonBody["target_artifact_id"]!!.jsonPrimitive.content)
        assertEquals("<h1>Updated</h1>", jsonBody["html"]!!.jsonPrimitive.content)
        assertFalse(jsonBody.containsKey("suggested_expiry_days"))

        val published = api.publishDraft(
            draftId = "drf_upd_1",
            request = ArtifactDraftPublishRequest(
                expectedRevision = 3,
                contentSha256 = "sha_html",
                confirmed = true,
                expiresInDays = null,
                autoUpdate = false,
            ),
        )
        assertEquals(2, published.currentVersion)
        assertEquals("https://pages.example.com/s/same_link/", published.url)
        val pubReq = server.takeRequest()
        val pubBody = Json.parseToJsonElement(pubReq.body.readUtf8()).jsonObject
        assertFalse(pubBody.containsKey("expires_in_days"))

        try {
            api.createDraftJson(
                ArtifactDraftJsonRequest(
                    title = "Revoked Page",
                    targetArtifactId = "art_revoked",
                    html = "<h1>v2</h1>",
                ),
            )
            fail("Expected 409 not_active")
        } catch (ex: ArtifactsApiException) {
            assertEquals(409, ex.httpStatus)
            assertTrue(ex.isNotActive)
        }
    }
}
