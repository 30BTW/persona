package persona.feature.assistant.artifacts

import android.content.res.Configuration
import android.graphics.Bitmap
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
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
import persona.core.contracts.ArtifactSourceKind
import persona.core.contracts.ArtifactStatus
import persona.core.contracts.ArtifactUpdateRequest
import persona.core.contracts.ArtifactVersion
import persona.core.contracts.ArtifactsApiException
import persona.core.contracts.api.ArtifactsApi
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import java.io.ByteArrayInputStream
import java.io.File
import java.util.Locale
import persona.core.contracts.ArtifactLimits
import persona.core.domain.artifacts.DraftPublishOutcome

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
class PublishedPagesScreenTest {
    @get:Rule val rule = createComposeRule()

    @Test
    fun supportsCopyExtendAutoUpdateOffVersionsRollbackRevokeAndRepublish() {
        val fakeApi = FakeAssistantArtifactsApi(
            artifacts = mutableListOf(
                Artifact(
                    artifactId = "art_1",
                    title = "Team Handbook",
                    summary = "Onboarding guide and runbooks",
                    status = ArtifactStatus.Active,
                    expired = false,
                    currentVersion = 2,
                    revision = 5,
                    networkLevel = ArtifactNetworkLevel.Standard,
                    allowDownloads = false,
                    fileCount = 4,
                    totalBytes = 24_576L,
                    viewCount = 17,
                    autoUpdateEnabled = true,
                    canToggleAutoUpdate = true,
                    expiresAt = "2026-12-25T12:00:00Z",
                ),
            ),
            versions = listOf(
                ArtifactVersion(version = 2, title = "Team Handbook", byKind = "owner", fileCount = 4, totalBytes = 24_576L),
                ArtifactVersion(version = 1, title = "Team Handbook v1", byKind = "assistant_confirmed", fileCount = 3, totalBytes = 18_000L),
            ),
        )
        val openedUrls = mutableListOf<String>()

        rule.setContent {
            PersonaTheme(darkTheme = false, style = AppStyle.Glass) {
                PublishedPagesScreen(
                    api = fakeApi,
                    hubOrigin = "https://hub.example.com",
                    onOpenExternalUrl = { openedUrls += it },
                )
            }
        }
        rule.waitForIdle()

        rule.onNodeWithText("Team Handbook").assertIsDisplayed()

        // Copy link calls /link
        rule.onNodeWithTag("artifact-copy-art_1").performClick()
        rule.waitForIdle()
        assertEquals(listOf("art_1"), fakeApi.copiedLinks)

        // Preview mints preview token and opens publishing origin
        rule.onNodeWithTag("artifact-preview-art_1").performClick()
        rule.waitForIdle()
        assertEquals(listOf("https://pages.example.com/p/prev_art_1/"), openedUrls)

        // Turn off auto-update
        rule.onNodeWithTag("artifact-auto-off-art_1").performClick()
        rule.waitForIdle()
        assertFalse(fakeApi.artifacts.single().autoUpdateEnabled)

        // Extend expiry to 30 days
        rule.onNodeWithTag("artifact-extend-art_1").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-extend-choice-30").performClick()
        rule.waitForIdle()
        assertTrue(fakeApi.patches.any { it.expiresInDays == 30 })

        // View version history & roll back to v1 with confirmation dialog
        rule.onNodeWithTag("artifact-versions-art_1").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-version-restore-1").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Restore v1").performClick()
        rule.waitForIdle()
        assertEquals(listOf("art_1" to 1), fakeApi.restored)
        assertEquals(3, fakeApi.artifacts.single().currentVersion)

        // Revoke with confirmation dialog
        rule.onNodeWithTag("artifact-revoke-art_1").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Confirm revoke").performClick()
        rule.waitForIdle()
        assertEquals(ArtifactStatus.Revoked, fakeApi.artifacts.single().status)

        // Republish with new link
        rule.onNodeWithTag("artifact-republish-art_1").performClick()
        rule.waitForIdle()
        assertEquals(ArtifactStatus.Active, fakeApi.artifacts.single().status)
        rule.onNodeWithText("https://pages.example.com/s/repub_art_1/").assertIsDisplayed()
    }

    @Test
    fun oldHub404DegradesCleanlyToDisabledState() {
        val oldHub = FakeAssistantArtifactsApi(
            configError = ArtifactsApiException("not_found", "Not found", 404),
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, style = AppStyle.Glass) {
                PublishedPagesScreen(api = oldHub)
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText("Web publishing is not configured").assertIsDisplayed()
    }

    @Test
    fun boundedUploadReaderRejectsOversizedStreamsAndComputesLimit() {
        val small = ByteArray(1024) { 42 }
        val read = readBoundedBytes(ByteArrayInputStream(small), 1024L)
        assertEquals(1024, read?.size)

        val tooBig = ByteArray(1025) { 42 }
        assertEquals(null, readBoundedBytes(ByteArrayInputStream(tooBig), 1024L))

        assertEquals(DEFAULT_MAX_UPLOAD_BYTES, effectiveUploadLimitBytes(ArtifactConfig()))
        assertEquals(5_000_000L, effectiveUploadLimitBytes(ArtifactConfig(limits = ArtifactLimits(maxSiteBytes = 5_000_000L))))
        assertEquals(
            HARD_MAX_UPLOAD_BYTES,
            effectiveUploadLimitBytes(ArtifactConfig(limits = ArtifactLimits(maxSiteBytes = 999_000_000L))),
        )
    }

    @Test
    fun pendingDraftReviewSheetSupportsAutoUpdateOptIn() {
        var publishedAutoUpdate: Boolean? = null
        val detail = ArtifactDraftDetailResponse(
            draft = ArtifactDraft(
                draftId = "drf_opt_1",
                title = "Live Metrics",
                status = ArtifactDraftStatus.Pending,
                revision = 1,
                contentSha256 = "sha_1",
                networkLevel = ArtifactNetworkLevel.Standard,
                allowAutoUpdateOptIn = true,
                sourceKind = ArtifactSourceKind.AgentSession,
                sourceMachineName = "Workstation",
                sourceSessionTitle = "Metrics Runner",
            ),
            previewUrl = "https://pages.example.com/p/opt_1/",
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, style = AppStyle.Glass) {
                PendingDraftReviewSheet(
                    initialDetail = detail,
                    onOpenPreview = {},
                    onPublish = { _, _, autoUpdate ->
                        publishedAutoUpdate = autoUpdate
                        DraftPublishOutcome.Published(Artifact(artifactId = "art_opt_1", title = "Live Metrics"))
                    },
                    onDecline = {},
                    onPublished = {},
                    onDeclined = {},
                    onDismiss = {},
                )
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-draft-auto-update").assertIsDisplayed().performClick()
        rule.onNodeWithText("Publish").performClick()
        rule.waitForIdle()
        assertEquals(true, publishedAutoUpdate)
    }

    @Test
    fun capturePublishedPages360dpLightDarkLocalesWhenRequested() {
        val outDirPath = (System.getenv("PERSONA_24820_SHOTS_DIR") ?: System.getProperty("PERSONA_24820_SHOTS_DIR"))
            ?.takeIf(String::isNotBlank) ?: return
        val outDir = File(outDirPath).apply { mkdirs() }
        val configs = listOf(
            Triple("en", Locale.ENGLISH, false),
            Triple("en", Locale.ENGLISH, true),
            Triple("zh", Locale.SIMPLIFIED_CHINESE, false),
            Triple("zh", Locale.SIMPLIFIED_CHINESE, true),
            Triple("ja", Locale.JAPANESE, false),
            Triple("ja", Locale.JAPANESE, true),
        )
        val fakeApi = FakeAssistantArtifactsApi(
            globallyPaused = false,
            artifacts = mutableListOf(
                Artifact(
                    artifactId = "art_live",
                    title = "Tokyo Travel Itinerary",
                    summary = "Day-by-day schedule, transit map, and restaurant picks",
                    status = ArtifactStatus.Active,
                    expired = false,
                    currentVersion = 3,
                    revision = 4,
                    networkLevel = ArtifactNetworkLevel.Standard,
                    allowDownloads = false,
                    fileCount = 6,
                    totalBytes = 128_400L,
                    viewCount = 42,
                    autoUpdateEnabled = true,
                    canToggleAutoUpdate = true,
                    sourceKind = ArtifactSourceKind.AgentSession,
                    sourceMachineName = "MacBook",
                    sourceSessionTitle = "Trip Planner",
                    expiresAt = "2026-12-22T18:00:00Z",
                ),
                Artifact(
                    artifactId = "art_rev",
                    title = "Old Demo Landing",
                    status = ArtifactStatus.Revoked,
                    expired = false,
                    currentVersion = 1,
                    revision = 2,
                    networkLevel = ArtifactNetworkLevel.Offline,
                    fileCount = 1,
                    totalBytes = 8_192L,
                    viewCount = 5,
                ),
            ),
        )
        var active by mutableStateOf(configs.first())
        rule.setContent {
            val (tag, locale, dark) = active
            val baseCtx = LocalContext.current
            val cfg = Configuration(baseCtx.resources.configuration).apply { setLocale(locale) }
            val localizedCtx = baseCtx.createConfigurationContext(cfg)
            key(tag, dark) {
                CompositionLocalProvider(
                    LocalContext provides localizedCtx,
                    LocalConfiguration provides cfg,
                    LocalResources provides localizedCtx.resources,
                ) {
                    PersonaTheme(darkTheme = dark, style = AppStyle.Glass) {
                        Box(Modifier.width(360.dp).height(780.dp).testTag("shot-pages")) {
                            PublishedPagesScreen(
                                api = fakeApi,
                                hubOrigin = "https://hub.example.com",
                                onBack = {},
                            )
                        }
                    }
                }
            }
        }
        for (entry in configs) {
            val (tag, _, dark) = entry
            val suffix = if (dark) "dark" else "light"
            rule.runOnIdle { active = entry }
            rule.waitForIdle()
            val bitmap = rule.onNodeWithTag("shot-pages").captureToImage().asAndroidBitmap()
            val file = File(outDir, "published_pages_360dp_${tag}_$suffix.png")
            file.outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
            assertTrue(file.length() > 0L)
        }
    }

    private class FakeAssistantArtifactsApi(
        private val configError: Throwable? = null,
        private val globallyPaused: Boolean = false,
        val artifacts: MutableList<Artifact> = mutableListOf(),
        private val versions: List<ArtifactVersion> = emptyList(),
    ) : ArtifactsApi {
        val copiedLinks = mutableListOf<String>()
        val patches = mutableListOf<ArtifactUpdateRequest>()
        val restored = mutableListOf<Pair<String, Int>>()

        override suspend fun getConfig(): ArtifactConfig {
            configError?.let { throw it }
            return ArtifactConfig(
                enabled = true,
                publicOrigin = "https://pages.example.com",
                globallyPaused = globallyPaused,
            )
        }

        override suspend fun listArtifacts() = ArtifactListResponse(artifacts.toList(), globallyPaused)

        override suspend fun getArtifactLink(id: String): ArtifactLinkResponse {
            copiedLinks += id
            return ArtifactLinkResponse("https://pages.example.com/s/link_$id/")
        }

        override suspend fun mintPreviewToken(id: String) =
            ArtifactPreviewTokenResponse("https://pages.example.com/p/prev_$id/")

        override suspend fun updateArtifact(id: String, patch: ArtifactUpdateRequest): Artifact {
            patches += patch
            val idx = artifacts.indexOfFirst { it.artifactId == id }
            val updated = artifacts[idx].copy(
                revision = artifacts[idx].revision + 1,
                autoUpdateEnabled = patch.autoUpdateEnabled ?: artifacts[idx].autoUpdateEnabled,
            )
            artifacts[idx] = updated
            return updated
        }

        override suspend fun listVersions(id: String) = versions

        override suspend fun restoreVersion(id: String, version: Int, expectedRevision: Long): Artifact {
            restored += id to version
            val idx = artifacts.indexOfFirst { it.artifactId == id }
            val updated = artifacts[idx].copy(
                currentVersion = artifacts[idx].currentVersion + 1,
                revision = artifacts[idx].revision + 1,
                autoUpdateEnabled = false,
            )
            artifacts[idx] = updated
            return updated
        }

        override suspend fun revokeArtifact(id: String, expectedRevision: Long): Artifact {
            val idx = artifacts.indexOfFirst { it.artifactId == id }
            val updated = artifacts[idx].copy(status = ArtifactStatus.Revoked, revision = artifacts[idx].revision + 1)
            artifacts[idx] = updated
            return updated
        }

        override suspend fun republishArtifact(id: String, expectedRevision: Long, expiresInDays: Int): Artifact {
            val idx = artifacts.indexOfFirst { it.artifactId == id }
            val updated = artifacts[idx].copy(
                status = ArtifactStatus.Active,
                expired = false,
                revision = artifacts[idx].revision + 1,
                url = "https://pages.example.com/s/repub_$id/",
            )
            artifacts[idx] = updated
            return updated
        }

        override suspend fun listDrafts() = emptyList<ArtifactDraft>()
        override suspend fun getDraft(draftId: String) = ArtifactDraftDetailResponse()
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

        override suspend fun publishDraft(draftId: String, request: ArtifactDraftPublishRequest) = Artifact()
        override suspend fun declineDraft(draftId: String, expectedRevision: Long) = ArtifactDraft(draftId = draftId, status = ArtifactDraftStatus.Declined)
        override suspend fun mintOwnerSession(artifactId: String) = ArtifactOwnerSessionResponse(
            publicUrl = "https://pages.example.com/s/$artifactId/",
            claimUrl = "https://pages.example.com/s/$artifactId/__persona/claim?c=code",
        )
    }
}
