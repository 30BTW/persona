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

    // Robolectric windows at >=360dp never go idle when a JDialog holds a JTextField; drive dialog tests at 320dp.
    @Config(sdk = [35], qualifiers = "en-w320dp-h1200dp-xhdpi")
    @Test fun projectDetailRendersMemoryListShowAllAndRetireConfirmationFlow() {
        val repo = MemoryUiFakeRepo(
            initialRecords = listOf(
                ProjectMemoryRecord("dec-1", ProjectMemoryKind.Decision, "Ship project memory behind owner auth.", "2026-12-27T06:00:00Z", source = "Architecture review"),
                ProjectMemoryRecord("pit-1", ProjectMemoryKind.Pitfall, "Encode legacy record ids with colons.", "2026-12-26T09:00:00Z"),
                ProjectMemoryRecord("out-1", ProjectMemoryKind.Outcome, "Owner HTTP routes merged.", "2026-12-25T10:00:00Z"),
                ProjectMemoryRecord("unk-1", ProjectMemoryKind.Unknown, "Future record type renders neutrally."),
                ProjectMemoryRecord("dec-2", ProjectMemoryKind.Decision, "Keep retirement append-only."),
                ProjectMemoryRecord("out-2", ProjectMemoryKind.Outcome, "Sixth record revealed via Show all."),
            ),
        )
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        val model = KnowledgeDetailViewModel(KnowledgeKind.Projects, "weather", conn, MemoryUiDummySender)

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(320.dp).height(1160.dp).background(PersonaTheme.palette.background)) {
                    KnowledgeDetailScreen(model, MemoryUiNavigator(), openLinkInApp = {})
                }
            }
        }
        rule.waitForIdle()

        rule.onNode(hasScrollToKeyAction()).performScrollToKey("project-memory-header")
        rule.waitForIdle()
        rule.onNodeWithText("Project memory", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("knowledge-memory-dec-1", useUnmergedTree = true).assertExists()
        rule.onAllNodesWithText("Decision", useUnmergedTree = true).assertCountEquals(2)
        rule.onNodeWithText("Pitfall", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Outcome", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Memory", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Source: Architecture review", useUnmergedTree = true).assertExists()

        // 6th item hidden behind Show all
        rule.onNodeWithTag("knowledge-memory-out-2", useUnmergedTree = true).assertDoesNotExist()
        rule.onNode(hasScrollToKeyAction()).performScrollToKey("project-memory-more")
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-more", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNode(hasScrollToKeyAction()).performScrollToKey("memory/out-2")
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-out-2", useUnmergedTree = true).assertExists()

        // Open retire confirmation dialog for dec-1
        rule.onNode(hasScrollToKeyAction()).performScrollToKey("memory/dec-1")
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-retire-dec-1", useUnmergedTree = true).performClick()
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

        assertEquals("dec-1" to "No longer applies", repo.lastRetired)
        rule.onNodeWithTag("knowledge-memory-retire-dialog", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("knowledge-memory-dec-1", useUnmergedTree = true).assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1000dp-xhdpi")
    @Test fun oldHub404HidesMemorySectionSilentlyWithoutError() {
        val repo = MemoryUiFakeRepo(initialRecords = emptyList()).apply {
            nextGetFailure = MemoryUiHubFailure(404, "not_found")
        }
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        val model = KnowledgeDetailViewModel(KnowledgeKind.Projects, "weather", conn, MemoryUiDummySender)

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(360.dp).height(960.dp).background(PersonaTheme.palette.background)) {
                    KnowledgeDetailScreen(model, MemoryUiNavigator(), openLinkInApp = {})
                }
            }
        }
        rule.waitForIdle()

        rule.onNodeWithText("Project memory", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("knowledge-memory-load-error", useUnmergedTree = true).assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1000dp-xhdpi")
    @Test fun loadError500ShowsErrorNoticeAndRetryRecovers() {
        val repo = MemoryUiFakeRepo(
            initialRecords = listOf(ProjectMemoryRecord("pit-1", ProjectMemoryKind.Pitfall, "Recovered memory record.")),
        ).apply {
            nextGetFailure = MemoryUiHubFailure(500, "internal")
        }
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        val model = KnowledgeDetailViewModel(KnowledgeKind.Projects, "weather", conn, MemoryUiDummySender)

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(360.dp).height(960.dp).background(PersonaTheme.palette.background)) {
                    KnowledgeDetailScreen(model, MemoryUiNavigator(), openLinkInApp = {})
                }
            }
        }
        rule.waitForIdle()

        rule.onNode(hasScrollToKeyAction()).performScrollToKey("project-memory-error")
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-load-error", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Retry", useUnmergedTree = true).performClick()
        rule.waitForIdle()

        rule.onNodeWithTag("knowledge-memory-load-error", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("knowledge-memory-pit-1", useUnmergedTree = true).assertExists()
    }

    // Robolectric windows at >=360dp never go idle when a JDialog holds a JTextField; drive dialog tests at 320dp.
    @Config(sdk = [35], qualifiers = "en-w320dp-h1000dp-xhdpi")
    @Test fun lastRecordRetireKeepsDialogMountedWhileBusyAndShowsFailureErrorForRetry() {
        val onlyRecord = ProjectMemoryRecord(
            id = "last-1",
            type = ProjectMemoryKind.Outcome,
            text = "Only remaining project memory.",
            recordedAt = "2026-12-27T06:00:00Z",
        )
        val firstGate = CompletableDeferred<ProjectMemoryRetireResult>()
        val repo = MemoryUiFakeRepo(initialRecords = listOf(onlyRecord)).apply {
            retireGate = firstGate
        }
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        val model = KnowledgeDetailViewModel(KnowledgeKind.Projects, "weather", conn, MemoryUiDummySender)

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(320.dp).height(960.dp).background(PersonaTheme.palette.background)) {
                    KnowledgeDetailScreen(model, MemoryUiNavigator(), openLinkInApp = {})
                }
            }
        }
        rule.waitForIdle()

        rule.onNode(hasScrollToKeyAction()).performScrollToKey("memory/last-1")
        rule.waitForIdle()
        rule.onNodeWithTag("knowledge-memory-retire-last-1", useUnmergedTree = true).performClick()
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
        rule.onNodeWithTag("knowledge-memory-last-1", useUnmergedTree = true).assertDoesNotExist()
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
                put("name", "Weather Release")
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
