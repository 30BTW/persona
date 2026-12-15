package persona.feature.assistant.artifacts

import android.content.res.Configuration
import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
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
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import java.io.ByteArrayInputStream
import java.io.File
import java.util.Locale
import persona.core.contracts.ArtifactLimits
import persona.core.contracts.ArtifactWarning
import persona.core.domain.artifacts.DraftPublishOutcome
import persona.feature.chat.ArtifactPreviewFrame
import persona.feature.chat.ArtifactPreviewState
import persona.core.designsystem.R as DesignR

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

        // Preview mints preview token, opens embedded preview sheet, and opens browser on publishing origin
        rule.onNodeWithTag("artifact-preview-art_1").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-preview-sheet").assertIsDisplayed()
        rule.onNodeWithTag("artifact-draft-preview").performClick()
        rule.waitForIdle()
        assertEquals(listOf("https://pages.example.com/p/prev_art_1/"), openedUrls)
        rule.onNodeWithTag("artifact-preview-close").performClick()
        rule.waitForIdle()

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
    fun uploadNewVersionActionVisibleOnlyForActivePagesAndPublishesInPlaceWithRollback() {
        val activeArt = Artifact(
            artifactId = "art_active",
            title = "Team Guide",
            summary = "Existing onboarding docs",
            status = ArtifactStatus.Active,
            expired = false,
            currentVersion = 2,
            revision = 4,
            networkLevel = ArtifactNetworkLevel.Standard,
            allowDownloads = false,
            fileCount = 2,
            totalBytes = 8_192L,
            expiresAt = "2026-12-25T12:00:00Z",
            url = "https://pages.example.com/s/same_public_link/",
        )
        val expiredArt = Artifact(
            artifactId = "art_expired",
            title = "Expired Page",
            status = ArtifactStatus.Active,
            expired = true,
            currentVersion = 1,
            revision = 1,
        )
        val revokedArt = Artifact(
            artifactId = "art_revoked",
            title = "Revoked Page",
            status = ArtifactStatus.Revoked,
            expired = false,
            currentVersion = 1,
            revision = 2,
        )
        val fakeApi = FakeAssistantArtifactsApi(
            artifacts = mutableListOf(activeArt, expiredArt, revokedArt),
            versions = listOf(
                ArtifactVersion(version = 2, title = "Team Guide", byKind = "owner", fileCount = 2, totalBytes = 8_192L),
                ArtifactVersion(version = 1, title = "Team Guide", byKind = "assistant_confirmed", fileCount = 1, totalBytes = 4_096L),
            ),
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, style = AppStyle.Glass) {
                PublishedPagesScreen(
                    api = fakeApi,
                    hubOrigin = "https://hub.example.com",
                )
            }
        }
        rule.waitForIdle()

        // Only the active page exposes "Upload new version"; expired & revoked hide it.
        rule.onNodeWithTag("artifact-upload-new-version-art_active").assertIsDisplayed()
        rule.onNodeWithTag("artifact-upload-new-version-art_expired").assertDoesNotExist()
        rule.onNodeWithTag("artifact-upload-new-version-art_revoked").assertDoesNotExist()

        // Open Upload new version for the active page: prefilled metadata + Keep current expiry + missing content hint.
        rule.onNodeWithTag("artifact-upload-new-version-art_active").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-upload-update-hint").performScrollTo().assertIsDisplayed()
        rule.onNodeWithTag("artifact-expiry-keep").performScrollTo().assertIsDisplayed()
        rule.onNodeWithTag("artifact-expiry-note-keep").performScrollTo().assertIsDisplayed()
        rule.onNodeWithTag("artifact-upload-missing-hint").performScrollTo().assertIsDisplayed()
        rule.onNodeWithTag("artifact-upload-publish").performScrollTo().assertIsNotEnabled()
        rule.onNodeWithTag("artifact-upload-preview").performScrollTo().assertIsNotEnabled()

        // Paste HTML and publish directly in one step keeping the same public link and current expiry.
        rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("artifact-upload-html-input")))
            .performScrollTo()
            .performTextInput("<h1>Version 3</h1>")
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-upload-missing-hint").assertDoesNotExist()
        rule.onNodeWithTag("artifact-upload-publish").performScrollTo().assertIsEnabled().performClick()
        rule.waitForIdle()

        assertEquals(1, fakeApi.jsonDraftRequests.size)
        val jsonReq = fakeApi.jsonDraftRequests.single()
        assertEquals("art_active", jsonReq.targetArtifactId)
        assertEquals("Team Guide", jsonReq.title)
        assertEquals("Existing onboarding docs", jsonReq.summary)
        assertNull(jsonReq.suggestedExpiryDays)

        assertEquals(1, fakeApi.publishRequests.size)
        assertNull(fakeApi.publishRequests.single().expiresInDays)

        rule.onNodeWithTag("artifact-upload-published-step").assertIsDisplayed()
        rule.onNodeWithText("Version v3 is live under the same public link.").assertIsDisplayed()
        rule.onNodeWithText("https://pages.example.com/s/same_public_link/").assertIsDisplayed()
        rule.onNodeWithTag("artifact-upload-done").performClick()
        rule.waitForIdle()

        // Version history shows owner-published v3 and supports rollback to v2.
        rule.onNodeWithTag("artifact-versions-art_active").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-versions-restore-hint").assertIsDisplayed()
        rule.onNodeWithTag("artifact-version-row-3").assertIsDisplayed()
        rule.onNodeWithTag("artifact-version-restore-2").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Restore v2").performClick()
        rule.waitForIdle()
        assertEquals(listOf("art_active" to 2), fakeApi.restored)
    }

    @Test
    fun uploadSheetReusesDraftOnBackDeclinesOnCancelHandlesWarningsAndSurfaces409NotActive() {
        val activeArt = Artifact(
            artifactId = "art_live",
            title = "Status Page",
            summary = "Ops dashboard",
            status = ArtifactStatus.Active,
            currentVersion = 1,
            revision = 2,
            networkLevel = ArtifactNetworkLevel.Standard,
            expiresAt = "2026-12-25T12:00:00Z",
        )
        val fileDraftCalls = mutableListOf<Triple<String?, String?, Int?>>() // (targetId, draftId, expiresInDays)
        val discardedDrafts = mutableListOf<Pair<String, Long>>()
        var nextRev = 0L
        var returnWarnings = false
        var failWithNotActive = false

        rule.setContent {
            PersonaTheme(darkTheme = false, style = AppStyle.Glass) {
                ArtifactUploadSheet(
                    config = ArtifactConfig(enabled = true, publicOrigin = "https://pages.example.com"),
                    targetArtifact = activeArt,
                    initialPickedFile = PickedUploadFile(
                        displayName = "site.zip",
                        contentType = "application/zip",
                        bytes = byteArrayOf(0x50, 0x4b, 0x03, 0x04),
                    ),
                    onCreateFileDraft = { _, _, title, summary, network, allowDownloads, expiresInDays, targetId, draftId ->
                        if (failWithNotActive) {
                            throw ArtifactsApiException("not_active", "Member hub says not active", 409)
                        }
                        fileDraftCalls += Triple(targetId, draftId, expiresInDays)
                        val id = draftId ?: "drf_owner_1"
                        nextRev += 1L
                        ArtifactDraftDetailResponse(
                            draft = ArtifactDraft(
                                draftId = id,
                                title = title,
                                summary = summary,
                                targetArtifactId = targetId,
                                status = ArtifactDraftStatus.Pending,
                                revision = nextRev,
                                contentSha256 = "sha_$nextRev",
                                networkLevel = network,
                                allowDownloads = allowDownloads,
                                suggestedExpiryDays = expiresInDays ?: -1,
                                currentExpiresAt = activeArt.expiresAt,
                                fileCount = 3,
                                totalBytes = 1024L,
                                warnings = if (returnWarnings) {
                                    listOf(ArtifactWarning(kind = "secret_suspected", file = "app.js", line = 3))
                                } else {
                                    emptyList()
                                },
                            ),
                            previewUrl = "https://pages.example.com/p/$id/",
                        )
                    },
                    onCreateJsonDraft = { _, _, _, _, _, _, _, _ -> throw UnsupportedOperationException() },
                    onPublishDraft = { _, _ -> throw AssertionError("Should not publish while reviewing or cancelling") },
                    onDiscardDraft = { draftId, revision -> discardedDrafts += draftId to revision },
                    onOpenUrl = {},
                    onCopyUrl = {},
                    onShareUrl = { _, _ -> },
                    onPublished = {},
                    onDismiss = {},
                    previewRenderer = { _, _, _, _, mod -> Box(mod) },
                )
            }
        }
        rule.waitForIdle()

        // First Preview creates drf_owner_1 with target_artifact_id and keep-current expiry (null).
        rule.onNodeWithTag("artifact-upload-preview").performScrollTo().performClick()
        rule.waitForIdle()
        assertEquals(listOf(Triple("art_live", null, null)), fileDraftCalls)
        // Publish button in Preview step is immediately enabled without waiting for preview load or checkbox.
        rule.onNodeWithTag("artifact-upload-confirm-publish").performScrollTo().assertIsEnabled()

        // Navigate Back to form -> draft_id is preserved; direct Publish with warnings opens Preview reusing drf_owner_1!
        rule.onNodeWithTag("artifact-upload-back").performScrollTo().performClick()
        rule.waitForIdle()
        returnWarnings = true
        rule.onNodeWithTag("artifact-expiry-30").performScrollTo().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-expiry-note-change").performScrollTo().assertIsDisplayed()
        rule.onNodeWithTag("artifact-upload-publish").performScrollTo().performClick()
        rule.waitForIdle()

        // Warnings routed direct publish into Preview step and reused drf_owner_1 with expiresInDays=30.
        assertEquals(Triple("art_live", "drf_owner_1", 30), fileDraftCalls.last())
        rule.onNodeWithTag("artifact-warnings-box").performScrollTo().assertIsDisplayed()

        // Navigate Back and verify 409 not_active shows a localized message with no hub-role jargon.
        rule.onNodeWithTag("artifact-upload-back").performScrollTo().performClick()
        rule.waitForIdle()
        failWithNotActive = true
        rule.onNodeWithTag("artifact-upload-preview").performScrollTo().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-upload-error").performScrollTo().assertIsDisplayed()
        rule.onNodeWithText("This published page is no longer active", substring = true).assertIsDisplayed()
        rule.onNodeWithText("member hub", substring = true, ignoreCase = true).assertDoesNotExist()

        // Cancelling without publishing declines the uncommitted owner draft.
        rule.onNodeWithTag("artifact-upload-cancel").performScrollTo().performClick()
        rule.waitForIdle()
        assertEquals(listOf("drf_owner_1" to 2L), discardedDrafts)
    }

    @Test
    fun versionHistoryHidesRestoreForRevokedAndExpiredPagesAndShowsFullConfirmationForActive() {
        val versions = listOf(
            ArtifactVersion(version = 2, title = "Doc", byKind = "owner", fileCount = 2, totalBytes = 2048L),
            ArtifactVersion(version = 1, title = "Doc", byKind = "assistant_confirmed", fileCount = 1, totalBytes = 1024L),
        )
        var target by mutableStateOf(
            Artifact(artifactId = "art_rev", title = "Revoked Doc", status = ArtifactStatus.Revoked, currentVersion = 2),
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, style = AppStyle.Glass) {
                key(target.artifactId) {
                    ArtifactVersionsSheet(
                        artifact = target,
                        loadVersions = { versions },
                        onRestore = { _, _ -> },
                        onDismiss = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        // Revoked page hides Restore and restore hint.
        rule.onNodeWithTag("artifact-versions-restore-hint").assertDoesNotExist()
        rule.onNodeWithTag("artifact-version-restore-1").assertDoesNotExist()

        // Expired page also hides Restore and restore hint.
        rule.runOnIdle {
            target = Artifact(artifactId = "art_exp", title = "Expired Doc", status = ArtifactStatus.Active, expired = true, currentVersion = 2)
        }
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-versions-restore-hint").assertDoesNotExist()
        rule.onNodeWithTag("artifact-version-restore-1").assertDoesNotExist()

        // Active page shows hint, Restore button, and full rollback confirmation dialog.
        rule.runOnIdle {
            target = Artifact(artifactId = "art_act", title = "Active Doc", status = ArtifactStatus.Active, expired = false, currentVersion = 2)
        }
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-versions-restore-hint").assertIsDisplayed()
        rule.onNodeWithTag("artifact-version-restore-1").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Restore version v1?").assertIsDisplayed()
        rule.onNodeWithText("v3", substring = true).assertIsDisplayed()
        rule.onNodeWithText("same public link", substring = true).assertIsDisplayed()
        rule.onNodeWithText("Auto-update will turn off", substring = true).assertIsDisplayed()
        rule.onNodeWithText("saved page data stays unchanged", substring = true).assertIsDisplayed()
    }

    @Test
    fun previewSheetShowsFailureFallbackWithOpenInBrowserAndRetry() {
        val opened = mutableListOf<String>()
        val attempts = mutableListOf<Int>()
        rule.setContent {
            PersonaTheme(darkTheme = false, style = AppStyle.Glass) {
                ArtifactPreviewSheet(
                    title = "Landing Preview",
                    previewUrl = "https://pages.example.com/p/sheet_tok/",
                    safeToEmbed = true,
                    onOpenInBrowser = { opened += it },
                    onDismiss = {},
                    previewRenderer = { _, attempt, onLoaded, onFailed, mod ->
                        androidx.compose.runtime.LaunchedEffect(attempt) {
                            attempts += attempt
                            if (attempt == 0) onFailed() else onLoaded()
                        }
                        Box(mod)
                    },
                )
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("artifact-preview-error").assertIsDisplayed()
        rule.onNodeWithText("Preview couldn't load").assertIsDisplayed()
        rule.onNodeWithTag("artifact-preview-open-browser").performClick()
        assertEquals(listOf("https://pages.example.com/p/sheet_tok/"), opened)

        rule.onNodeWithTag("artifact-preview-retry").performClick()
        rule.waitForIdle()
        assertEquals(listOf(0, 1), attempts)
        rule.onNodeWithTag("artifact-preview-error").assertDoesNotExist()
    }

    @OptIn(ExperimentalLayoutApi::class)
    @Config(sdk = [35], qualifiers = "en-w360dp-h1100dp-xhdpi")
    @Test
    fun captureNewVersionAndRollback360dpShotsWhenRequested() {
        val outDirPath = (System.getenv("PERSONA_26443_SHOTS_DIR") ?: System.getProperty("PERSONA_26443_SHOTS_DIR"))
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
        val activeArt = Artifact(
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
            expiresAt = "2026-12-22T18:00:00Z",
        )
        val fakeApi = FakeAssistantArtifactsApi(
            artifacts = mutableListOf(
                activeArt,
                Artifact(
                    artifactId = "art_rev",
                    title = "Old Demo Landing",
                    status = ArtifactStatus.Revoked,
                    currentVersion = 1,
                    revision = 2,
                    networkLevel = ArtifactNetworkLevel.Offline,
                    fileCount = 1,
                    totalBytes = 8_192L,
                ),
            ),
        )

        var mode by mutableStateOf("list")
        var active by mutableStateOf(configs.first())

        rule.setContent {
            val (tag, locale, dark) = active
            val baseCtx = LocalContext.current
            val cfg = Configuration(baseCtx.resources.configuration).apply { setLocale(locale) }
            val localizedCtx = baseCtx.createConfigurationContext(cfg)
            key(mode, tag, dark) {
                CompositionLocalProvider(
                    LocalContext provides localizedCtx,
                    LocalConfiguration provides cfg,
                    LocalResources provides localizedCtx.resources,
                ) {
                    PersonaTheme(darkTheme = dark, style = AppStyle.Glass) {
                        val rootModifier = when (mode) {
                            "list" -> Modifier.width(360.dp).height(780.dp)
                            else -> Modifier
                                .width(360.dp)
                                .background(PersonaTheme.palette.background)
                                .padding(Tokens.Space.m)
                        }
                        Box(rootModifier.testTag("shot-surface")) {
                            when (mode) {
                                "list" -> PublishedPagesScreen(
                                    api = fakeApi,
                                    hubOrigin = "https://hub.example.com",
                                    onBack = {},
                                )
                                "upload_new_version" -> JCard(modifier = Modifier.fillMaxWidth(), padding = Tokens.Space.m) {
                                    UploadFormStep(
                                        isUpdate = true,
                                        picked = PickedUploadFile(
                                            displayName = "tokyo-itinerary-v4.zip",
                                            contentType = "application/zip",
                                            bytes = ByteArray(48_200),
                                        ),
                                        htmlText = "",
                                        title = activeArt.title,
                                        summary = activeArt.summary.orEmpty(),
                                        network = activeArt.networkLevel,
                                        allowDownloads = activeArt.allowDownloads,
                                        expiryChoice = 30,
                                        currentExpiresAt = activeArt.expiresAt,
                                        currentExpiryLongTerm = false,
                                        busyAction = null,
                                        error = null,
                                        onPickFile = {},
                                        onRemoveFile = {},
                                        onHtmlChange = {},
                                        onTitleChange = {},
                                        onSummaryChange = {},
                                        onNetworkChange = {},
                                        onAllowDownloadsChange = {},
                                        onExpiryChange = {},
                                        onCancel = {},
                                        onPreview = {},
                                        onDirectPublish = {},
                                    )
                                }
                                "rollback_confirm" -> JCard(modifier = Modifier.fillMaxWidth(), padding = Tokens.Space.l) {
                                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                                        Text(
                                            text = stringResource(DesignR.string.designsystem_web_publishing_restore_confirm_title, 1),
                                            style = PersonaTheme.type.headline,
                                            color = PersonaTheme.palette.ink,
                                        )
                                        Text(
                                            text = stringResource(
                                                DesignR.string.designsystem_web_publishing_restore_confirm_body,
                                                activeArt.currentVersion + 1,
                                                1,
                                            ),
                                            style = PersonaTheme.type.callout,
                                            color = PersonaTheme.palette.ink2,
                                        )
                                        FlowRow(
                                            modifier = Modifier.fillMaxWidth(),
                                            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s, Alignment.End),
                                            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                                        ) {
                                            JButton(
                                                text = stringResource(DesignR.string.designsystem_web_publishing_cancel),
                                                onClick = {},
                                                kind = JButtonKind.Quiet,
                                                size = JButtonSize.Medium,
                                            )
                                            JButton(
                                                text = stringResource(DesignR.string.designsystem_web_publishing_restore_confirm_action, 1),
                                                onClick = {},
                                                kind = JButtonKind.Primary,
                                                size = JButtonSize.Medium,
                                            )
                                        }
                                    }
                                }
                                "preview_error" -> JCard(modifier = Modifier.fillMaxWidth(), padding = Tokens.Space.m) {
                                    ArtifactPreviewFrame(
                                        previewUrl = "https://pages.example.com/p/shot_err/",
                                        title = activeArt.title,
                                        safeToEmbed = true,
                                        enabled = true,
                                        onOpenInBrowser = {},
                                        compact = false,
                                        initialState = ArtifactPreviewState.Error,
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }

        for (targetMode in listOf("list", "upload_new_version", "rollback_confirm", "preview_error")) {
            for (entry in configs) {
                val (tag, _, dark) = entry
                val suffix = if (dark) "dark" else "light"
                rule.runOnIdle {
                    mode = targetMode
                    active = entry
                }
                rule.waitForIdle()
                val bitmap = rule.onNodeWithTag("shot-surface").captureToImage().asAndroidBitmap()
                val file = File(outDir, "${targetMode}_360dp_${tag}_$suffix.png")
                file.outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
                assertTrue(file.length() > 0L)
            }
        }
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
        val jsonDraftRequests = mutableListOf<ArtifactDraftJsonRequest>()
        val publishRequests = mutableListOf<ArtifactDraftPublishRequest>()
        private val mutableVersions = versions.toMutableList()
        private val pendingDrafts = mutableMapOf<String, ArtifactDraft>()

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

        override suspend fun listVersions(id: String) = mutableVersions.toList()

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

        override suspend fun listDrafts() = pendingDrafts.values.toList()
        override suspend fun getDraft(draftId: String) = ArtifactDraftDetailResponse()
        override suspend fun createDraftJson(request: ArtifactDraftJsonRequest): ArtifactDraftDetailResponse {
            jsonDraftRequests += request
            val id = request.draftId ?: "drf_json_${jsonDraftRequests.size}"
            val draft = ArtifactDraft(
                draftId = id,
                title = request.title,
                summary = request.summary,
                targetArtifactId = request.targetArtifactId,
                status = ArtifactDraftStatus.Pending,
                revision = 1L,
                contentSha256 = "sha_json_${jsonDraftRequests.size}",
                networkLevel = request.networkLevel ?: ArtifactNetworkLevel.Standard,
                allowDownloads = request.allowDownloads == true,
                suggestedExpiryDays = request.suggestedExpiryDays ?: -1,
                fileCount = 1,
                totalBytes = request.html.toByteArray().size.toLong(),
            )
            pendingDrafts[id] = draft
            return ArtifactDraftDetailResponse(draft, "https://pages.example.com/p/$id/")
        }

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

        override suspend fun publishDraft(draftId: String, request: ArtifactDraftPublishRequest): Artifact {
            publishRequests += request
            val draft = pendingDrafts.remove(draftId)
            val targetId = draft?.targetArtifactId
            if (targetId != null) {
                val idx = artifacts.indexOfFirst { it.artifactId == targetId }
                val existing = artifacts[idx]
                val nextVersion = existing.currentVersion + 1
                val updated = existing.copy(
                    title = draft.title.ifBlank { existing.title },
                    summary = draft.summary,
                    currentVersion = nextVersion,
                    revision = existing.revision + 1,
                    url = existing.url ?: "https://pages.example.com/s/same_public_link/",
                )
                artifacts[idx] = updated
                mutableVersions.add(
                    0,
                    ArtifactVersion(
                        version = nextVersion,
                        title = updated.title,
                        byKind = "owner",
                        fileCount = draft.fileCount,
                        totalBytes = draft.totalBytes,
                    ),
                )
                return updated
            }
            return Artifact(
                artifactId = "art_new_$draftId",
                title = draft?.title.orEmpty(),
                status = ArtifactStatus.Active,
                currentVersion = 1,
                revision = 1,
                url = "https://pages.example.com/s/new_$draftId/",
            )
        }
        override suspend fun declineDraft(draftId: String, expectedRevision: Long) = ArtifactDraft(draftId = draftId, status = ArtifactDraftStatus.Declined)
        override suspend fun mintOwnerSession(artifactId: String) = ArtifactOwnerSessionResponse(
            publicUrl = "https://pages.example.com/s/$artifactId/",
            claimUrl = "https://pages.example.com/s/$artifactId/__persona/claim?c=code",
        )
    }
}
