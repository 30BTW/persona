package persona.android.navigation

import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.android.di.GroupNames
import persona.android.di.inGroup
import persona.core.contracts.Artifact
import persona.core.contracts.ArtifactConfig
import persona.core.contracts.ArtifactDraft
import persona.core.contracts.ArtifactDraftDetailResponse
import persona.core.contracts.ArtifactDraftJsonRequest
import persona.core.contracts.ArtifactDraftPublishRequest
import persona.core.contracts.ArtifactLinkResponse
import persona.core.contracts.ArtifactListResponse
import persona.core.contracts.ArtifactNetworkLevel
import persona.core.contracts.ArtifactOwnerSessionResponse
import persona.core.contracts.ArtifactPreviewTokenResponse
import persona.core.contracts.ArtifactUpdateRequest
import persona.core.contracts.ArtifactVersion
import persona.core.contracts.api.ArtifactsApi
import persona.core.navigation.PublishedPagesRoute
import persona.feature.assistant.AssistantSidebarShade

class PublishedPagesNavigationTest {
    @Test
    fun publishedPagesRouteRegistersAsSidebarPlaceRoot() {
        assertTrue(retainsSidebarComposition(PublishedPagesRoute))
        assertTrue(isSidebarPlaceRoot(PublishedPagesRoute))
        assertEquals(PublishedPagesRoute, placeRootFor(PublishedPagesRoute))
        assertEquals("published", sidebarHostId(PublishedPagesRoute))
        assertEquals(AssistantSidebarShade.Published, sidebarShadeKey(PublishedPagesRoute))
    }

    @Test
    fun groupTranslationNamespacesArtifactAndDraftMachineIds() = runBlocking {
        val raw = object : ArtifactsApi {
            override suspend fun getConfig() = ArtifactConfig(enabled = true, publicOrigin = "https://pages.example.com")
            override suspend fun listArtifacts() = ArtifactListResponse(
                artifacts = listOf(
                    Artifact(
                        artifactId = "art_1",
                        title = "Page",
                        sourceMachineId = "mac_1",
                        autoUpdateMachineId = "mac_1",
                    ),
                ),
            )
            override suspend fun getArtifactLink(id: String) = ArtifactLinkResponse("https://pages.example.com/s/$id/")
            override suspend fun mintPreviewToken(id: String) = ArtifactPreviewTokenResponse("https://pages.example.com/p/$id/")
            override suspend fun updateArtifact(id: String, patch: ArtifactUpdateRequest) =
                Artifact(artifactId = id, sourceMachineId = "mac_1")
            override suspend fun listVersions(id: String) = emptyList<ArtifactVersion>()
            override suspend fun restoreVersion(id: String, version: Int, expectedRevision: Long) =
                Artifact(artifactId = id, sourceMachineId = "mac_1")
            override suspend fun revokeArtifact(id: String, expectedRevision: Long) =
                Artifact(artifactId = id, sourceMachineId = "mac_1")
            override suspend fun republishArtifact(id: String, expectedRevision: Long, expiresInDays: Int) =
                Artifact(artifactId = id, sourceMachineId = "mac_1")
            override suspend fun listDrafts() = listOf(ArtifactDraft(draftId = "drf_1", sourceMachineId = "mac_1"))
            override suspend fun getDraft(draftId: String) =
                ArtifactDraftDetailResponse(ArtifactDraft(draftId = draftId, sourceMachineId = "mac_1"), "")
            override suspend fun createDraftJson(request: ArtifactDraftJsonRequest) = ArtifactDraftDetailResponse()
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
            ) = ArtifactDraftDetailResponse()
            override suspend fun publishDraft(draftId: String, request: ArtifactDraftPublishRequest) =
                Artifact(artifactId = "art_1", sourceMachineId = "mac_1")
            override suspend fun declineDraft(draftId: String, expectedRevision: Long) =
                ArtifactDraft(draftId = draftId, sourceMachineId = "mac_1")
            override suspend fun mintOwnerSession(artifactId: String) = ArtifactOwnerSessionResponse()
        }

        val grouped = raw.inGroup(GroupNames("grp2"))
        val art = grouped.listArtifacts().artifacts.single()
        assertEquals("mac_1~grp2", art.sourceMachineId)
        assertEquals("mac_1~grp2", art.autoUpdateMachineId)
        assertEquals("mac_1~grp2", grouped.listDrafts().single().sourceMachineId)
    }
}
