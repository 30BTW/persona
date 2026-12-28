package persona.module.knowledge

import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.unit.dp
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.HubScope
import persona.core.contracts.api.*
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class ProjectMemoryUiTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private fun setProjectMemoryScreen(model: KnowledgeDetailViewModel, widthDp: Int, heightDp: Int, dark: Boolean) {
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(widthDp.dp).height(heightDp.dp).background(PersonaTheme.palette.background)) {
                    KnowledgeDetailScreen(model, MemoryUiNavigator(), openLinkInApp = {})
                }
            }
        }
        rule.waitForIdle()
    }

    private fun memoryModel(records: List<ProjectMemoryRecord>, repo: MemoryUiFakeRepo = MemoryUiFakeRepo(records)): Pair<KnowledgeDetailViewModel, MemoryUiFakeRepo> {
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        return KnowledgeDetailViewModel(KnowledgeKind.Projects, "project-alpha", conn, MemoryUiDummySender) to repo
    }

    private fun searchInput() =
        rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("knowledge-memory-search")))

    private fun scrollTo(key: String) {
        rule.onNode(hasScrollToKeyAction()).performScrollToKey(key)
        rule.waitForIdle()
    }

    // Robolectric windows at >=360dp never go idle when a JDialog holds a JTextField; drive dialog tests at 320dp.
    @Config(sdk = [35], qualifiers = "en-w320dp-h1200dp-xhdpi")
    @Test fun projectDetailRendersMemoryListShowAllAndRetireConfirmationFlow() {
        val (model, repo) = memoryModel(
            listOf(
                ProjectMemoryRecord("decision-1", ProjectMemoryKind.Decision, "Ship project memory behind owner auth.", "2026-12-27T06:00:00Z", source = "Architecture review"),
                ProjectMemoryRecord("pitfall-1", ProjectMemoryKind.Pitfall, "Encode legacy record ids with colons.", "2026-12-26T09:00:00Z"),
                ProjectMemoryRecord("outcome-1", ProjectMemoryKind.Outcome, "Owner HTTP routes merged.", "2026-12-25T10:00:00Z"),
                ProjectMemoryRecord("unknown-1", ProjectMemoryKind.Unknown, "Future record type renders neutrally."),
                ProjectMemoryRecord("decision-2", ProjectMemoryKind.Decision, "Keep retirement append-only."),
                ProjectMemoryRecord("outcome-2", ProjectMemoryKind.Outcome, "Sixth record revealed via Show all."),
            ),
        )
        setProjectMemoryScreen(model, widthDp = 320, heightDp = 1160, dark = false)

        scrollTo("project-memory-header")
        rule.onNodeWithText("Project memory", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-decision-1", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-filter-all", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-filter-decision", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-filter-outcome", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-filter-pitfall", useUnmergedTree = true).assertExists()
        rule.onAllNodesWithText("Pitfall", useUnmergedTree = true).assertCountEquals(2)
        rule.onAllNodesWithText("Outcome", useUnmergedTree = true).assertCountEquals(2)
        rule.onNodeWithText("Memory", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Source: Architecture review", useUnmergedTree = true).assertExists()

        // 6th item hidden behind Show all
        rule.onNodeWithTag("knowledge-memory-outcome-2", useUnmergedTree = true).assertDoesNotExist()
        scrollTo("project-memory-more")
        rule.onNodeWithTag("knowledge-memory-more", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        scrollTo("memory/outcome-2")
        rule.onNodeWithTag("knowledge-memory-outcome-2", useUnmergedTree = true).assertExists()

        // Open retire confirmation dialog for decision-1
        scrollTo("memory/decision-1")
        rule.onNodeWithTag("knowledge-memory-retire-decision-1", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-retire-dialog", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-retire-reason", useUnmergedTree = true).assertExists()

        // Over-limit reason disables confirm and shows warning hint; valid reason enables confirm.
        val reasonInput = rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("knowledge-memory-retire-reason")))
        reasonInput.performTextReplacement("x".repeat(MEMORY_REASON_MAX + 1))
        rule.waitForIdle()
        rule.onAllNodes(hasText("Retire") and hasClickAction()).onLast().assertIsNotEnabled()
        rule.onNodeWithText("Keep the reason within 500 characters.", useUnmergedTree = true).assertExists()

        reasonInput.performTextReplacement("No longer applies")
        rule.waitForIdle()
        rule.onAllNodes(hasText("Retire") and hasClickAction()).onLast().assertIsEnabled().performClick()
        rule.waitForIdle()

        assertEquals("decision-1" to "No longer applies", repo.lastRetired)
        rule.onNodeWithTag("knowledge-memory-retire-dialog", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("knowledge-memory-decision-1", useUnmergedTree = true).assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w320dp-h1200dp-xhdpi")
    @Test fun searchTypeChipsNoResultsAndClearFiltersAt320dpLight() {
        val (model, _) = memoryModel(
            listOf(
                ProjectMemoryRecord("decision-1", ProjectMemoryKind.Decision, "Ship project memory behind owner auth.", "2026-12-27T06:00:00Z", source = "Architecture review"),
                ProjectMemoryRecord("pitfall-1", ProjectMemoryKind.Pitfall, "Encode legacy record ids with colons.", "2026-12-26T09:00:00Z"),
                ProjectMemoryRecord("outcome-1", ProjectMemoryKind.Outcome, "Owner HTTP routes merged.", "2026-12-25T10:00:00Z"),
                ProjectMemoryRecord("unknown-1", ProjectMemoryKind.Unknown, "Future record type renders neutrally."),
                ProjectMemoryRecord("decision-2", ProjectMemoryKind.Decision, "Keep retirement append-only."),
                ProjectMemoryRecord("outcome-2", ProjectMemoryKind.Outcome, "Sixth record revealed via Show all."),
            ),
        )
        setProjectMemoryScreen(model, widthDp = 320, heightDp = 1200, dark = false)
        scrollTo("project-memory-controls")

        rule.onNodeWithTag("knowledge-memory-filter-all", useUnmergedTree = true).assertIsSelected()
        rule.onNodeWithTag("knowledge-memory-count", useUnmergedTree = true).assertTextEquals("Showing 6 of 6")

        // Type chip switches the list and shows the typed count.
        rule.onNodeWithTag("knowledge-memory-filter-decision", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-filter-decision", useUnmergedTree = true).assertIsSelected()
        rule.onNodeWithTag("knowledge-memory-count", useUnmergedTree = true).assertTextEquals("Showing 2 of 6")
        rule.onNodeWithTag("knowledge-memory-decision-1", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-decision-2", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-pitfall-1", useUnmergedTree = true).assertDoesNotExist()

        rule.onNodeWithTag("knowledge-memory-filter-pitfall", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-count", useUnmergedTree = true).assertTextEquals("Showing 1 of 6")
        rule.onNodeWithTag("knowledge-memory-pitfall-1", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-decision-1", useUnmergedTree = true).assertDoesNotExist()

        // Multi-word search is case-insensitive and narrows to matching records.
        rule.onNodeWithTag("knowledge-memory-filter-all", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        searchInput().performTextReplacement("LEGACY colons")
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-count", useUnmergedTree = true).assertTextEquals("Showing 1 of 6")
        rule.onNodeWithTag("knowledge-memory-pitfall-1", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-decision-1", useUnmergedTree = true).assertDoesNotExist()

        // No-results state offers one-tap clear filters.
        searchInput().performTextReplacement("missing words")
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-no-results", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-count", useUnmergedTree = true).assertTextEquals("Showing 0 of 6")
        rule.onNodeWithTag("knowledge-memory-decision-1", useUnmergedTree = true).assertDoesNotExist()

        rule.onNodeWithTag("knowledge-memory-clear-filters", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-no-results", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("knowledge-memory-count", useUnmergedTree = true).assertTextEquals("Showing 6 of 6")
        rule.onNodeWithTag("knowledge-memory-decision-1", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-filter-all", useUnmergedTree = true).assertIsSelected()
    }

    // Robolectric windows at >=360dp never go idle when a JDialog holds a JTextField; drive dialog tests at 320dp.
    @Config(sdk = [35], qualifiers = "en-w320dp-h1200dp-xhdpi")
    @Test fun readerShowsFullTextAndMetadataAndRetireFromReaderConvergesAt320dpDark() {
        val fullText = "Ship project memory behind owner auth. Keep the complete decision text visible in the reader."
        val (model, repo) = memoryModel(
            listOf(
                ProjectMemoryRecord(
                    id = "decision-1",
                    type = ProjectMemoryKind.Decision,
                    text = fullText,
                    recordedAt = "2026-12-27T06:00:00Z",
                    source = "Architecture review",
                    summary = "Owner approved the rollout.",
                ),
                ProjectMemoryRecord("pitfall-1", ProjectMemoryKind.Pitfall, "Encode legacy record ids with colons.", "2026-12-26T09:00:00Z"),
                ProjectMemoryRecord("outcome-1", ProjectMemoryKind.Outcome, "Owner HTTP routes merged.", "2026-12-25T10:00:00Z"),
            ),
        )
        setProjectMemoryScreen(model, widthDp = 320, heightDp = 1200, dark = true)
        scrollTo("memory/decision-1")

        // Tapping a row opens the full-text reading sheet.
        rule.onNodeWithTag("knowledge-memory-decision-1", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-reader", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-reader-text", useUnmergedTree = true).assertTextEquals(fullText)
        rule.onNode(hasText("Decision") and hasAnyAncestor(hasTestTag("knowledge-memory-reader")), useUnmergedTree = true).assertExists()
        rule.onNode(hasText("Source: Architecture review") and hasAnyAncestor(hasTestTag("knowledge-memory-reader")), useUnmergedTree = true).assertExists()
        rule.onNode(hasText("Owner approved the rollout.") and hasAnyAncestor(hasTestTag("knowledge-memory-reader")), useUnmergedTree = true).assertExists()

        // Retire can be triggered from inside the reading sheet.
        rule.onNodeWithTag("knowledge-memory-reader-retire", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-retire-dialog", useUnmergedTree = true).assertExists()
        val reasonInput = rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("knowledge-memory-retire-reason")))
        reasonInput.performTextReplacement("No longer applies")
        rule.waitForIdle()
        rule.onAllNodes(hasText("Retire") and hasClickAction()).onLast().performClick()
        rule.waitForIdle()

        assertEquals("decision-1" to "No longer applies", repo.lastRetired)
        rule.onNodeWithTag("knowledge-memory-retire-dialog", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("knowledge-memory-reader", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("knowledge-memory-decision-1", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("knowledge-memory-pitfall-1", useUnmergedTree = true).assertExists()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1000dp-xhdpi")
    @Test fun searchAndReaderWorkAt360dpDark() {
        val fullText = "Future record type renders neutrally in the full text reader."
        val (model, _) = memoryModel(
            listOf(
                ProjectMemoryRecord("decision-1", ProjectMemoryKind.Decision, "Ship project memory behind owner auth."),
                ProjectMemoryRecord("pitfall-1", ProjectMemoryKind.Pitfall, "Encode legacy record ids with colons."),
                ProjectMemoryRecord("outcome-1", ProjectMemoryKind.Outcome, "Owner HTTP routes merged."),
                ProjectMemoryRecord("unknown-1", ProjectMemoryKind.Unknown, fullText),
            ),
        )
        setProjectMemoryScreen(model, widthDp = 360, heightDp = 1000, dark = true)
        scrollTo("project-memory-controls")

        rule.onNodeWithTag("knowledge-memory-filter-pitfall", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-count", useUnmergedTree = true).assertTextEquals("Showing 1 of 4")
        rule.onNodeWithTag("knowledge-memory-pitfall-1", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-decision-1", useUnmergedTree = true).assertDoesNotExist()

        searchInput().performTextReplacement("missing")
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-no-results", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-clear-filters", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-count", useUnmergedTree = true).assertTextEquals("Showing 4 of 4")

        searchInput().performTextReplacement("future reader")
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-count", useUnmergedTree = true).assertTextEquals("Showing 1 of 4")
        rule.onNodeWithTag("knowledge-memory-unknown-1", useUnmergedTree = true).assertExists()

        rule.onNodeWithTag("knowledge-memory-unknown-1", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-reader", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-reader-text", useUnmergedTree = true).assertTextEquals(fullText)
        rule.onNodeWithTag("knowledge-memory-reader-back", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-reader", useUnmergedTree = true).assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1000dp-xhdpi")
    @Test fun oldHub404HidesMemorySectionSilentlyWithoutError() {
        val repo = MemoryUiFakeRepo(initialRecords = emptyList()).apply {
            nextGetFailure = MemoryUiHubFailure(404, "not_found")
        }
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        val model = KnowledgeDetailViewModel(KnowledgeKind.Projects, "project-alpha", conn, MemoryUiDummySender)
        setProjectMemoryScreen(model, widthDp = 360, heightDp = 960, dark = false)

        rule.onNodeWithText("Project memory", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("knowledge-memory-load-error", useUnmergedTree = true).assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1000dp-xhdpi")
    @Test fun loadError500ShowsErrorNoticeAndRetryRecovers() {
        val repo = MemoryUiFakeRepo(
            initialRecords = listOf(ProjectMemoryRecord("pitfall-1", ProjectMemoryKind.Pitfall, "Recovered memory record.")),
        ).apply {
            nextGetFailure = MemoryUiHubFailure(500, "internal")
        }
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        val model = KnowledgeDetailViewModel(KnowledgeKind.Projects, "project-alpha", conn, MemoryUiDummySender)
        setProjectMemoryScreen(model, widthDp = 360, heightDp = 960, dark = false)

        scrollTo("project-memory-error")
        rule.onNodeWithTag("knowledge-memory-load-error", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Retry", useUnmergedTree = true).performClick()
        rule.waitForIdle()

        rule.onNodeWithTag("knowledge-memory-load-error", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("knowledge-memory-pitfall-1", useUnmergedTree = true).assertExists()
    }

    // Robolectric windows at >=360dp never go idle when a JDialog holds a JTextField; drive dialog tests at 320dp.
    @Config(sdk = [35], qualifiers = "en-w320dp-h1000dp-xhdpi")
    @Test fun lastRecordRetireKeepsDialogMountedWhileBusyAndShowsFailureErrorForRetry() {
        val onlyRecord = ProjectMemoryRecord(
            id = "outcome-1",
            type = ProjectMemoryKind.Outcome,
            text = "Only remaining project memory.",
            recordedAt = "2026-12-27T06:00:00Z",
        )
        val firstGate = CompletableDeferred<ProjectMemoryRetireResult>()
        val repo = MemoryUiFakeRepo(initialRecords = listOf(onlyRecord)).apply {
            retireGate = firstGate
        }
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        val model = KnowledgeDetailViewModel(KnowledgeKind.Projects, "project-alpha", conn, MemoryUiDummySender)
        setProjectMemoryScreen(model, widthDp = 320, heightDp = 960, dark = false)

        scrollTo("memory/outcome-1")
        rule.onNodeWithTag("knowledge-memory-retire-outcome-1", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-retire-dialog", useUnmergedTree = true).assertExists()

        // Confirm retire while DELETE is paused: list optimistically becomes empty, dialog MUST stay mounted and disabled.
        // Disable autoAdvance so the button's indeterminate loading spinner does not block waitForIdle.
        rule.mainClock.autoAdvance = false
        try {
            rule.onAllNodes(hasText("Retire") and hasClickAction()).onLast().performClick()
            repeat(5) { rule.mainClock.advanceTimeByFrame() }
            assertTrue(model.projectMemory.value.records.isEmpty())
            assertTrue(model.projectMemory.value.retireBusy)
            rule.onNodeWithTag("knowledge-memory-retire-dialog", useUnmergedTree = true).assertExists()
            rule.onNode(
                SemanticsMatcher.keyIsDefined(SemanticsProperties.EditableText) and
                    hasAnyAncestor(hasTestTag("knowledge-memory-retire-reason")),
                useUnmergedTree = true,
            ).assertIsNotEnabled()
            rule.onNode(hasText("Cancel") and hasClickAction()).assertIsNotEnabled()

            // Complete DELETE with 500 error -> dialog MUST stay mounted, show error, and re-enable controls for retry.
            firstGate.completeExceptionally(MemoryUiHubFailure(500, "internal"))
            repeat(5) { rule.mainClock.advanceTimeByFrame() }
        } finally {
            rule.mainClock.autoAdvance = true
        }
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-retire-dialog", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-retire-error", useUnmergedTree = true).assertExists()
        rule.onNode(hasText("Cancel") and hasClickAction()).assertIsEnabled()

        // Retry succeeds -> dialog closes and section clears cleanly.
        repo.retireGate = null
        rule.onAllNodes(hasText("Retire") and hasClickAction()).onLast().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-retire-dialog", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("knowledge-memory-outcome-1", useUnmergedTree = true).assertDoesNotExist()
    }
}

private class MemoryUiHubFailure(override val status: Int?, override val code: String? = null) :
    Exception("hub answered $status"), HubCodedFailure

private class MemoryUiNavigator : Navigator {
    override fun navigate(key: NavKey) = Unit
    override fun back() = Unit
    override fun selectTab(tab: AppTab) = Unit
}

private object MemoryUiDummySender : MainConversationSender {
    override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
    override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
}

private class MemoryUiFakeRepo(initialRecords: List<ProjectMemoryRecord>) : KnowledgeRepository {
    override val scope = HubScope("demo", "memory-ui")
    var records: List<ProjectMemoryRecord> = initialRecords
    var nextGetFailure: Exception? = null
    var retireGate: CompletableDeferred<ProjectMemoryRetireResult>? = null
    var lastRetired: Pair<String, String>? = null

    override suspend fun list(kind: KnowledgeKind, tag: String?): KnowledgeList = KnowledgeList()
    override suspend fun detail(kind: KnowledgeKind, id: String): KnowledgeDetail = entry(kind, id).detail
    override suspend fun entry(kind: KnowledgeKind, id: String): KnowledgeDetailResponse = KnowledgeDetailResponse(
        detail = KnowledgeDetail(
            kind = kind.wire,
            id = id,
            path = "data/${kind.wire}/$id",
            meta = buildJsonObject {
                put("id", id)
                put("name", "Project Alpha")
                put("kind", "short")
                put("status", "active")
            },
        ),
    )

    override suspend fun search(query: String): List<KnowledgeHit> = emptyList()
    override suspend fun projectLessons(projectId: String): ProjectLessonsList = ProjectLessonsList()

    override suspend fun projectMemory(projectId: String): ProjectMemoryList {
        nextGetFailure?.let { err ->
            nextGetFailure = null
            throw err
        }
        return ProjectMemoryList(records = records)
    }

    override suspend fun retireProjectMemory(
        projectId: String,
        recordId: String,
        reason: String,
    ): ProjectMemoryRetireResult {
        lastRetired = recordId to reason
        retireGate?.let { gate -> return gate.await() }
        records = records.filterNot { it.id == recordId }
        return ProjectMemoryRetireResult.Retired(
            status = ProjectMemoryRetireStatus.Created,
            record = ProjectMemoryTombstone(id = "memory-retired-1", supersedesId = recordId, reason = reason),
            records = records,
        )
    }
}
