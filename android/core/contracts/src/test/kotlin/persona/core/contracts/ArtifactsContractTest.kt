package persona.core.contracts

import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ArtifactsContractTest {
    @Test
    fun decodesConfigAndUnknownEnumsSafely() {
        val raw = """
            {
              "enabled": true,
              "public_origin": "https://pages.example.com",
              "mode": "path",
              "default_network": "future_level",
              "default_allow_downloads": true,
              "default_expiry_days": 30,
              "globally_paused": false,
              "limits": {
                "max_site_bytes": 52428800,
                "max_file_bytes": 10485760,
                "max_files_per_site": 1000,
                "max_active_per_owner": 100,
                "max_versions_per_site": 20,
                "max_pending_drafts_per_owner": 20,
                "max_total_hub_bytes": 5368709120
              },
              "extra_future_field": { "ignored": true }
            }
        """.trimIndent()

        val cfg = JsonCodec.decodeFromString(ArtifactConfig.serializer(), raw)
        assertTrue(cfg.enabled)
        assertEquals("https://pages.example.com", cfg.publicOrigin)
        assertEquals(ArtifactNetworkLevel.Unknown, cfg.defaultNetwork)
        assertTrue(cfg.defaultAllowDownloads)
        assertEquals(30, cfg.defaultExpiryDays)
        assertEquals(1000, cfg.limits.maxFilesPerSite)
    }

    @Test
    fun decodesArtifactListWithMalformedOptionalTimestampDropped() {
        val raw = """
            {
              "globally_paused": true,
              "artifacts": [
                {
                  "artifact_id": "art_1",
                  "title": "Trip Plan",
                  "status": "active",
                  "expired": false,
                  "current_version": 3,
                  "revision": 7,
                  "network_level": "standard",
                  "allow_downloads": false,
                  "entry_path": "index.html",
                  "content_sha256": "abc123",
                  "total_bytes": 2048,
                  "file_count": 2,
                  "source_kind": "agent_session",
                  "source_machine_name": "Studio",
                  "source_session_title": "Trip planner",
                  "auto_update_enabled": true,
                  "can_toggle_auto_update": true,
                  "expires_at": "not-a-timestamp",
                  "view_count": 42,
                  "created_at": "2026-12-14T10:00:00Z",
                  "updated_at": "2026-12-14T11:00:00Z"
                }
              ]
            }
        """.trimIndent()

        val list = JsonCodec.decodeFromString(ArtifactListResponse.serializer(), raw)
        assertTrue(list.globallyPaused)
        assertEquals(1, list.artifacts.size)
        val art = list.artifacts.single()
        assertEquals("art_1", art.artifactId)
        assertEquals(ArtifactStatus.Active, art.status)
        assertEquals(ArtifactSourceKind.AgentSession, art.sourceKind)
        assertNull(art.expiresAt)
        assertEquals(42L, art.viewCount)
        assertEquals(7L, art.revision)
    }

    @Test
    fun parsesWebPublishConfirmCardPayload() {
        val json = Json.parseToJsonElement(
            """
            {
              "draft_id": "drf_1",
              "revision": 2,
              "content_sha256": "sha_1",
              "preview_url": "https://pages.example.com/p/tok123/",
              "title": "Weekly Report",
              "summary": "Summary text",
              "target_artifact_id": "art_9",
              "network_level": "open",
              "allow_downloads": true,
              "suggested_expiry_days": -1,
              "current_expires_at": "2026-12-20T00:00:00Z",
              "allow_auto_update_opt_in": true,
              "file_count": 4,
              "total_bytes": 12288,
              "fallback_reason": "secret_suspected",
              "warnings": [
                { "kind": "secret_suspected", "file": "app.js", "line": 14, "snippet": "api_key=..." }
              ],
              "source_kind": "agent_session",
              "source_machine_name": "Laptop",
              "source_session_title": "Build report"
            }
            """.trimIndent(),
        )

        val payload = parseArtifactConfirmPayload(json)
        assertNotNull(payload)
        payload!!
        assertEquals("drf_1", payload.draftId)
        assertEquals(2L, payload.revision)
        assertEquals("sha_1", payload.contentSha256)
        assertTrue(payload.isUpdate)
        assertEquals(ARTIFACT_EXPIRY_KEEP_CURRENT, payload.suggestedExpiryDays)
        assertEquals(ArtifactNetworkLevel.Open, payload.networkLevel)
        assertTrue(payload.allowDownloads)
        assertTrue(payload.allowAutoUpdateOptIn)
        assertEquals(1, payload.warnings.size)
        assertEquals("app.js", payload.warnings.single().file)
        assertEquals(14, payload.warnings.single().line)
    }

    @Test
    fun rejectsMalformedConfirmPayloadMissingRequiredBinding() {
        val missingSha = Json.parseToJsonElement("""{"draft_id":"drf_1","revision":1,"title":"Test"}""")
        assertNull(parseArtifactConfirmPayload(missingSha))

        val zeroRevision = Json.parseToJsonElement("""{"draft_id":"drf_1","revision":0,"content_sha256":"abc","title":"Test"}""")
        assertNull(parseArtifactConfirmPayload(zeroRevision))
    }

    @Test
    fun classifiesArtifactsApiExceptionCodes() {
        val changed = ArtifactsApiException("draft_changed", "Draft changed", 409)
        assertTrue(changed.isDraftChanged)
        assertFalse(changed.isUnavailableEndpoint)

        val oldHub404 = ArtifactsApiException("not_found", "Not found", 404)
        assertTrue(oldHub404.isUnavailableEndpoint)

        val oldHub405 = ArtifactsApiException(null, "Method not allowed", 405)
        assertTrue(oldHub405.isUnavailableEndpoint)

        val enroll = ArtifactsApiException("owner_enrollment_required", "Needs approval", 403)
        assertTrue(enroll.isOwnerEnrollmentRequired)

        val linkKey = ArtifactsApiException("link_key_unavailable", "Key gone", 409)
        assertTrue(linkKey.isLinkKeyUnavailable)

        val notActive = ArtifactsApiException("not_active", "Page not active", 409)
        assertTrue(notActive.isNotActive)
        assertFalse(notActive.isNotFound)

        val notFound = ArtifactsApiException("not_found", "Page missing", 404)
        assertTrue(notFound.isNotFound)
        assertFalse(notFound.isNotActive)
    }

    @Test
    fun omitsExpiresInDaysOnKeepCurrentPublishAndEncodesDraftReuseFields() {
        val keepCurrentPublish = JsonCodec.encodeToString(
            ArtifactDraftPublishRequest.serializer(),
            ArtifactDraftPublishRequest(
                expectedRevision = 3,
                contentSha256 = "sha_v3",
                confirmed = true,
                expiresInDays = null,
                autoUpdate = false,
            ),
        )
        assertFalse("expires_in_days should be omitted when keeping current expiry", keepCurrentPublish.contains("expires_in_days"))
        assertTrue(keepCurrentPublish.contains("\"confirmed\":true"))
        assertTrue(keepCurrentPublish.contains("\"auto_update\":false"))

        val jsonDraft = JsonCodec.encodeToString(
            ArtifactDraftJsonRequest.serializer(),
            ArtifactDraftJsonRequest(
                draftId = "drf_reuse",
                title = "Updated Guide",
                summary = "",
                networkLevel = ArtifactNetworkLevel.Standard,
                allowDownloads = false,
                targetArtifactId = "art_live",
                suggestedExpiryDays = null,
                html = "<h1>v2</h1>",
            ),
        )
        assertTrue(jsonDraft.contains("\"draft_id\":\"drf_reuse\""))
        assertTrue(jsonDraft.contains("\"target_artifact_id\":\"art_live\""))
        assertTrue(jsonDraft.contains("\"summary\":\"\""))
        assertFalse(jsonDraft.contains("suggested_expiry_days"))
    }
}
