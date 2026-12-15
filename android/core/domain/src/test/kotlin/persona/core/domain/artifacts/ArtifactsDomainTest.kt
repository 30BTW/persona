package persona.core.domain.artifacts

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.Artifact
import persona.core.contracts.ArtifactConfig
import persona.core.contracts.ArtifactDraft
import persona.core.contracts.ArtifactDraftDetailResponse
import persona.core.contracts.ArtifactDraftJsonRequest
import persona.core.contracts.ArtifactDraftPublishRequest
import persona.core.contracts.ArtifactDraftStatus
import persona.core.contracts.ArtifactLinkResponse
import persona.core.contracts.ArtifactListResponse
import persona.core.contracts.ArtifactNetworkLevel
import persona.core.contracts.ArtifactOwnerSessionResponse
import persona.core.contracts.ArtifactPreviewTokenResponse
import persona.core.contracts.ArtifactStatus
import persona.core.contracts.ArtifactUpdateRequest
import persona.core.contracts.ArtifactVersion
import persona.core.contracts.ArtifactsApiException
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.ArtifactsApi
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.HubConnection

class ArtifactsDomainTest {
    @Test
    fun enforcesDedicatedPublishingOriginForPreviewsAndClaims() {
        assertTrue(
            ArtifactOriginSecurity.isSafePreviewUrl(
                rawUrl = "https://pages.example.com/p/tok_123/",
                hubOrigin = "https://app.example.com",
                allowedPublishingOrigin = "https://pages.example.com",
            ),
        )
        assertTrue(
            ArtifactOriginSecurity.isSafePreviewUrl(
                rawUrl = "https://pages.example.com/s/tok_123/index.html",
                hubOrigin = "https://app.example.com",
            ),
        )
        // Must NEVER allow App/Hub origin
        assertFalse(
            ArtifactOriginSecurity.isSafePreviewUrl(
                rawUrl = "https://app.example.com/p/tok_123/",
                hubOrigin = "https://app.example.com",
            ),
        )
        // Reject mismatched publishing origin
        assertFalse(
            ArtifactOriginSecurity.isSafePreviewUrl(
                rawUrl = "https://evil.example.net/p/tok_123/",
                hubOrigin = "https://app.example.com",
                allowedPublishingOrigin = "https://pages.example.com",
            ),
        )
        // Reject dangerous schemes, userinfo, traversal
        assertFalse(ArtifactOriginSecurity.isSafePreviewUrl("javascript:alert(1)"))
        assertFalse(ArtifactOriginSecurity.isSafePreviewUrl("data:text/html,<h1>x</h1>"))
        assertFalse(ArtifactOriginSecurity.isSafePreviewUrl("https://user:pass@pages.example.com/p/tok/"))
        assertFalse(ArtifactOriginSecurity.isSafePreviewUrl("https://pages.example.com/p/../s/tok/"))
        assertFalse(ArtifactOriginSecurity.isSafePreviewUrl("https://pages.example.com/p/%2e%2e/tok/"))
        assertFalse(ArtifactOriginSecurity.isSafePreviewUrl("https://pages.example.com/api/v1/artifacts"))

        assertTrue(
            ArtifactOriginSecurity.isSafeClaimUrl(
                rawUrl = "https://pages.example.com/s/tok_1/__persona/claim?c=abc123",
                hubOrigin = "https://app.example.com",
                allowedPublishingOrigin = "https://pages.example.com",
            ),
        )
        assertFalse(
            ArtifactOriginSecurity.isSafeClaimUrl(
                rawUrl = "https://app.example.com/s/tok_1/__persona/claim?c=abc123",
                hubOrigin = "https://app.example.com",
            ),
        )
    }

    @Test
    fun formatsBytesInfersUploadTypesAndFiltersArtifacts() {
        assertEquals("0 B", formatArtifactBytes(0))
        assertEquals("512 B", formatArtifactBytes(512))
        assertEquals("1.5 KB", formatArtifactBytes(1536))
        assertEquals("12 KB", formatArtifactBytes(12 * 1024))
        assertEquals("2.0 MB", formatArtifactBytes(2L * 1024 * 1024))

        assertEquals("text/html", inferUploadContentType("report.html", null))
        assertEquals("application/zip", inferUploadContentType("site.zip", null))
        assertEquals("application/zip", inferUploadContentType("archive", "application/zip"))
        assertNull(inferUploadContentType("notes.pdf", "application/pdf"))

        val active = Artifact(artifactId = "a1", title = "Travel Guide", status = ArtifactStatus.Active, expired = false)
        val expired = Artifact(artifactId = "a2", title = "Old Event", status = ArtifactStatus.Active, expired = true)
        val revoked = Artifact(artifactId = "a3", title = "Secret Draft", status = ArtifactStatus.Revoked, revokedByKind = "admin")
        val all = listOf(active, expired, revoked)

        val counts = countArtifactsByStatus(all)
        assertEquals(ArtifactStatusCounts(all = 3, active = 1, expired = 1, revoked = 1), counts)
        assertEquals(listOf(active), filterArtifacts(all, ArtifactFilter.Active, ""))
        assertEquals(listOf(expired), filterArtifacts(all, ArtifactFilter.Expired, ""))
        assertEquals(listOf(revoked), filterArtifacts(all, ArtifactFilter.Revoked, ""))
        assertEquals(listOf(active), filterArtifacts(all, ArtifactFilter.All, "travel"))
        assertEquals(ArtifactEffectiveStatus.ForcedOffline, effectiveStatusOf(revoked))
    }

    @Test
    fun availabilityStoreDegradesCleanlyOn404AndEnablesWhenConfigured() = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            val oldHubApi = FakeArtifactsApi(configFailure = ArtifactsApiException("not_found", "Not found", 404))
            val oldStore = ArtifactsAvailabilityStore(oldHubApi, connection = null, scope = scope)
            oldStore.refresh()
            assertTrue(oldStore.state.value.loaded)
            assertFalse(oldStore.state.value.enabled)

            val enabledApi = FakeArtifactsApi(
                config = ArtifactConfig(enabled = true, publicOrigin = "https://pages.example.com"),
            )
            val conn = FakeConnection()
            val liveStore = ArtifactsAvailabilityStore(enabledApi, connection = conn, scope = scope)
            liveStore.refresh()
            assertTrue(liveStore.state.value.enabled)
            assertEquals("https://pages.example.com", liveStore.state.value.publicOrigin)
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun publishedPagesStoreHandlesMutationsAnd409DraftChanged() = runBlocking {
        val fake = FakeArtifactsApi(
            config = ArtifactConfig(enabled = true, publicOrigin = "https://pages.example.com"),
            artifacts = mutableListOf(
                Artifact(
                    artifactId = "art_1",
                    title = "Dashboard",
                    status = ArtifactStatus.Active,
                    currentVersion = 2,
                    revision = 3,
                    autoUpdateEnabled = true,
                ),
            ),
            drafts = mutableListOf(
                ArtifactDraft(
                    draftId = "drf_1",
                    title = "Draft Page",
                    status = ArtifactDraftStatus.Pending,
                    revision = 1,
                    contentSha256 = "sha_old",
                ),
            ),
            failFirstPublishWithDraftChanged = true,
        )
        val store = PublishedPagesStore(fake)
        store.load()
        assertTrue(store.state.value.enabled)
        assertEquals(1, store.state.value.artifacts.size)

        val art0 = store.state.value.artifacts.single()
        val off = store.disableAutoUpdate(art0)
        assertFalse(off.autoUpdateEnabled)

        val revoked = store.revoke(off)
        assertEquals(ArtifactStatus.Revoked, revoked.status)

        val republished = store.republish(revoked, expiresInDays = 30)
        assertEquals(ArtifactStatus.Active, republished.status)
        assertEquals("https://pages.example.com/s/repub_tok/", store.state.value.republishedLinks[republished.artifactId])

        val draft = store.state.value.pendingDrafts.single()
        val outcome1 = store.publishDraft(draft, expiryChoice = 7, autoUpdate = false)
        assertTrue(outcome1 is DraftPublishOutcome.DraftChanged)
        val refreshed = (outcome1 as DraftPublishOutcome.DraftChanged).refreshed!!
        assertEquals(2L, refreshed.draft.revision)
        assertEquals("sha_new", refreshed.draft.contentSha256)

        val outcome2 = store.publishDraft(refreshed.draft, expiryChoice = 7, autoUpdate = false)
        assertTrue(outcome2 is DraftPublishOutcome.Published)
        assertTrue(store.state.value.pendingDrafts.isEmpty())
    }

    @Test
    fun originSecurityRejectsAllAlternateHubOrigins() {
        val hubOrigins = setOf("https://hub.example.com", "https://hub-alt.example.net:8443")
        assertFalse(
            ArtifactOriginSecurity.isSafePreviewUrl(
                "https://hub-alt.example.net:8443/p/tok/",
                hubOrigins = hubOrigins,
            ),
        )
        assertFalse(
            ArtifactOriginSecurity.isSafeClaimUrl(
                "https://hub-alt.example.net:8443/s/tok/__persona/claim?c=abc",
                hubOrigins = hubOrigins,
            ),
        )
        assertTrue(
            ArtifactOriginSecurity.isSafePreviewUrl(
                "https://pages.example.com/p/tok/",
                hubOrigins = hubOrigins,
                allowedPublishingOrigin = "https://pages.example.com",
            ),
        )
    }

    @Test
    fun storePropagatesCancellationAndPairingExpiredInsteadOfSwallowing() = runBlocking {
        val expiredFailure = object : java.io.IOException("PairingExpired"), HubCodedFailure {
            override val status: Int = 401
            override val code: String = "unauthorized"
        }
        val expiredApi = FakeArtifactsApi(
            config = ArtifactConfig(enabled = true, publicOrigin = "https://pages.example.com"),
            ownerSessionFailure = expiredFailure,
        )
        val store = PublishedPagesStore(expiredApi)
        try {
            store.fetchOwnerOpenUrl(Artifact(artifactId = "art_1", title = "Demo"))
            fail("Expected 401 HubCodedFailure to propagate")
        } catch (expected: java.io.IOException) {
            assertEquals(401, (expected as? HubCodedFailure)?.status)
        }

        val cancellingOwnerApi = FakeArtifactsApi(
            config = ArtifactConfig(enabled = true, publicOrigin = "https://pages.example.com"),
            ownerSessionFailure = CancellationException("cancelled"),
        )
        try {
            PublishedPagesStore(cancellingOwnerApi).fetchOwnerOpenUrl(Artifact(artifactId = "art_1", title = "Demo"))
            fail("Expected CancellationException")
        } catch (_: CancellationException) {
            // Expected structured cancellation propagation.
        }

        val cancellingDraftsApi = FakeArtifactsApi(
            config = ArtifactConfig(enabled = true, publicOrigin = "https://pages.example.com"),
            listDraftsFailure = CancellationException("cancelled drafts"),
        )
        try {
            PublishedPagesStore(cancellingDraftsApi).load()
            fail("Expected CancellationException from listDrafts")
        } catch (_: CancellationException) {
            // Expected structured cancellation propagation.
        }

        val fallbackApi = FakeArtifactsApi(
            config = ArtifactConfig(enabled = true, publicOrigin = "https://pages.example.com"),
            ownerSessionFailure = ArtifactsApiException("not_found", "Older hub", 404),
        )
        assertEquals(
            "https://pages.example.com/s/art_1/",
            PublishedPagesStore(fallbackApi).fetchOwnerOpenUrl(Artifact(artifactId = "art_1", title = "Demo")),
        )
    }

    private class FakeConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 4)
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class FakeArtifactsApi(
        private val config: ArtifactConfig = ArtifactConfig(),
        private val configFailure: Throwable? = null,
        private val listDraftsFailure: Throwable? = null,
        private val ownerSessionFailure: Throwable? = null,
        private val artifacts: MutableList<Artifact> = mutableListOf(),
        private val drafts: MutableList<ArtifactDraft> = mutableListOf(),
        private var failFirstPublishWithDraftChanged: Boolean = false,
    ) : ArtifactsApi {
        override suspend fun getConfig(): ArtifactConfig {
            configFailure?.let { throw it }
            return config
        }

        override suspend fun listArtifacts(): ArtifactListResponse = ArtifactListResponse(artifacts = artifacts.toList())

        override suspend fun getArtifactLink(id: String): ArtifactLinkResponse =
            ArtifactLinkResponse("https://pages.example.com/s/$id/")

        override suspend fun mintPreviewToken(id: String): ArtifactPreviewTokenResponse =
            ArtifactPreviewTokenResponse("https://pages.example.com/p/$id/")

        override suspend fun updateArtifact(id: String, patch: ArtifactUpdateRequest): Artifact {
            val current = artifacts.first { it.artifactId == id }
            val updated = current.copy(
                revision = current.revision + 1,
                autoUpdateEnabled = patch.autoUpdateEnabled ?: current.autoUpdateEnabled,
            )
            artifacts[artifacts.indexOfFirst { it.artifactId == id }] = updated
            return updated
        }

        override suspend fun listVersions(id: String): List<ArtifactVersion> = emptyList()

        override suspend fun restoreVersion(id: String, version: Int, expectedRevision: Long): Artifact {
            val current = artifacts.first { it.artifactId == id }
            val updated = current.copy(currentVersion = current.currentVersion + 1, revision = current.revision + 1, autoUpdateEnabled = false)
            artifacts[artifacts.indexOfFirst { it.artifactId == id }] = updated
            return updated
        }

        override suspend fun revokeArtifact(id: String, expectedRevision: Long): Artifact {
            val current = artifacts.first { it.artifactId == id }
            val updated = current.copy(status = ArtifactStatus.Revoked, revision = current.revision + 1)
            artifacts[artifacts.indexOfFirst { it.artifactId == id }] = updated
            return updated
        }

        override suspend fun republishArtifact(id: String, expectedRevision: Long, expiresInDays: Int): Artifact {
            val current = artifacts.first { it.artifactId == id }
            val updated = current.copy(
                status = ArtifactStatus.Active,
                expired = false,
                revision = current.revision + 1,
                url = "https://pages.example.com/s/repub_tok/",
            )
            artifacts[artifacts.indexOfFirst { it.artifactId == id }] = updated
            return updated
        }

        override suspend fun listDrafts(): List<ArtifactDraft> {
            listDraftsFailure?.let { throw it }
            return drafts.toList()
        }

        override suspend fun getDraft(draftId: String): ArtifactDraftDetailResponse {
            val updated = drafts.first { it.draftId == draftId }.copy(revision = 2, contentSha256 = "sha_new")
            drafts[drafts.indexOfFirst { it.draftId == draftId }] = updated
            return ArtifactDraftDetailResponse(updated, "https://pages.example.com/p/new_prev/")
        }

        override suspend fun createDraftJson(request: ArtifactDraftJsonRequest): ArtifactDraftDetailResponse =
            throw UnsupportedOperationException()

        override suspend fun createDraftUpload(
            bytes: ByteArray,
            contentType: String,
            title: String,
            summary: String?,
            networkLevel: ArtifactNetworkLevel?,
            allowDownloads: Boolean?,
            expiresInDays: Int?,
            targetArtifactId: String?,
            draftId: String?,
        ): ArtifactDraftDetailResponse = throw UnsupportedOperationException()

        override suspend fun publishDraft(draftId: String, request: ArtifactDraftPublishRequest): Artifact {
            if (failFirstPublishWithDraftChanged) {
                failFirstPublishWithDraftChanged = false
                throw ArtifactsApiException("draft_changed", "Draft changed", 409)
            }
            val d = drafts.first { it.draftId == draftId }
            drafts.removeAll { it.draftId == draftId }
            return Artifact(
                artifactId = "art_from_$draftId",
                title = d.title,
                status = ArtifactStatus.Active,
                currentVersion = 1,
                revision = 1,
                url = "https://pages.example.com/s/pub_tok/",
            )
        }

        override suspend fun declineDraft(draftId: String, expectedRevision: Long): ArtifactDraft {
            val d = drafts.first { it.draftId == draftId }.copy(status = ArtifactDraftStatus.Declined)
            drafts.removeAll { it.draftId == draftId }
            return d
        }

        override suspend fun mintOwnerSession(artifactId: String): ArtifactOwnerSessionResponse {
            ownerSessionFailure?.let { throw it }
            return ArtifactOwnerSessionResponse(
                publicUrl = "https://pages.example.com/s/$artifactId/",
                claimUrl = "https://pages.example.com/s/$artifactId/__persona/claim?c=code1",
            )
        }
    }
}
