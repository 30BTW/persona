package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.referentialEqualityPolicy
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performImeAction
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.test.performTextReplacement
import androidx.compose.ui.text.AnnotatedString
import java.util.Random
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.InboxActionsTransport
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxBulkAction
import persona.core.contracts.api.InboxCreateTaskRequest
import persona.core.contracts.api.InboxCreatedTask
import persona.core.contracts.api.InboxItemContext
import persona.core.contracts.api.InboxPersonalTodoCreated
import persona.core.contracts.api.InboxPersonalTodoRequest
import persona.core.contracts.api.MailReplyTarget
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.SpatialInboxCoordinator
import persona.spacepro.state.SpatialInboxDraftToken
import persona.spacepro.state.SpatialInboxFeedback
import persona.spacepro.state.SpatialInboxItemDraftState
import persona.spacepro.state.SpatialInboxModel
import persona.spacepro.state.SpatialInboxNoticeKind
import persona.spacepro.state.SpatialInboxThreadState
import persona.spacepro.state.SpatialInboxUndoToken
import persona.spacepro.state.SpatialInboxWorkbenchState
import persona.spacepro.state.SpatialParityCoordinator
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.InboxDeepCallbacks
import persona.spacepro.ui.SpatialInboxWorkbench

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w1200dp-h840dp-mdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProInboxDraftGuardUiTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule
    val rule = createComposeRule()

    private val item1 = InboxItemSummary(
        id = "i-1",
        hubId = "i-1",
        title = "Release sign-off",
        preview = "Please confirm release readiness",
        source = "lark",
        sender = "Alice",
        feedId = "feed-1",
    )

    @Test
    fun inFlightDraftNeverOverwritesManualEditsClearsRevertsOrSendsWhilePreservingUneditedAutoFill() {
        var inboxState by mutableStateOf(SpatialInboxWorkbenchState())
        val requested = mutableListOf<Triple<String, Long, Long>>()
        val invalidated = mutableListOf<String>()
        val discarded = mutableListOf<Pair<String, Long>>()
        val sent = mutableListOf<String>()

        val callbacks = InboxDeepCallbacks(
            onDraftReply = { id, _, baseRev, wbId ->
                requested += Triple(id, baseRev, wbId)
                val prevEpoch = inboxState.draftsByItemId[id]?.draftEpoch ?: 0L
                inboxState = inboxState.copy(
                    draftsByItemId = inboxState.draftsByItemId + (
                        id to SpatialInboxItemDraftState(
                            drafting = true,
                            draftEpoch = prevEpoch,
                            baseEditRevision = baseRev,
                            workbenchInstanceId = wbId,
                        )
                        ),
                )
                true
            },
            onInvalidateDraft = { id -> invalidated += id },
            onDiscardSkippedGeneratedDrafts = { skipped -> skipped.forEach { (id, epoch) -> discarded += id to epoch } },
        )

        rule.setContent {
            SpatialInboxWorkbench(
                items = listOf(item1),
                doneHistory = emptyList(),
                doneHistoryLoading = false,
                threadsByItemId = emptyMap(),
                mutatingIds = emptySet(),
                inboxState = inboxState,
                deepCallbacks = callbacks,
                hubGeneration = 1L,
                badge = "1",
                loading = false,
                canOpenWeb = false,
                onRefresh = {},
                onOpenWebView = {},
                onToggleDone = { _, _ -> },
                onLoadThread = { _, _ -> },
                onReply = { _, _, text -> sent += text },
                onLoadDoneHistory = {},
                modifier = Modifier.fillMaxSize(),
                focusItemId = "i-1",
            )
        }

        val replyField = rule.onNodeWithContentDescription("Reply inline…")

        // 1. Trigger AI draft, then hand-type while in flight -> arriving draft MUST NOT overwrite manual text!
        rule.onNodeWithText("AI draft").performClick()
        rule.onNodeWithText("Generate draft").performClick()
        val (_, rev1, wb1) = requested[0]
        replyField.performTextInput("My hand-typed reply")
        rule.runOnIdle {
            assertTrue("Manual edit must notify coordinator invalidation", "i-1" in invalidated)
            inboxState = inboxState.copy(
                draftsByItemId = mapOf(
                    "i-1" to SpatialInboxItemDraftState(
                        drafting = false,
                        generatedDraft = "AI suggestion 1",
                        draftEpoch = 1L,
                        baseEditRevision = rev1,
                        workbenchInstanceId = wb1,
                    ),
                ),
            )
        }
        rule.waitForIdle()
        rule.waitUntil(3_000L) { discarded.contains("i-1" to 1L) }
        replyField.assertTextContains("My hand-typed reply")
        rule.onNodeWithText("AI suggestion 1").assertDoesNotExist()
        rule.runOnIdle { assertEquals(listOf("i-1" to 1L), discarded) }

        // 2. Request draft with existing text, then manually CLEAR to "" while in flight -> empty field MUST survive!
        rule.onNodeWithText("AI draft").performClick()
        rule.onNodeWithText("Generate draft").performClick()
        val (_, rev2, wb2) = requested[1]
        replyField.performTextReplacement("")
        rule.runOnIdle {
            inboxState = inboxState.copy(
                draftsByItemId = mapOf(
                    "i-1" to SpatialInboxItemDraftState(
                        drafting = false,
                        generatedDraft = "AI suggestion 2",
                        draftEpoch = 2L,
                        baseEditRevision = rev2,
                        workbenchInstanceId = wb2,
                    ),
                ),
            )
        }
        rule.waitForIdle()
        rule.waitUntil(3_000L) { discarded.contains("i-1" to 2L) }
        rule.onNodeWithText("AI suggestion 2").assertDoesNotExist()
        rule.onNodeWithText("Reply inline…").assertExists()

        // 3. Edit-and-revert ("Keep A" -> "" -> "Keep A") while in flight -> revision advanced -> MUST NOT overwrite!
        replyField.performTextInput("Keep A")
        rule.onNodeWithText("AI draft").performClick()
        rule.onNodeWithText("Generate draft").performClick()
        val (_, rev3, wb3) = requested[2]
        replyField.performTextReplacement("")
        replyField.performTextInput("Keep A")
        rule.runOnIdle {
            inboxState = inboxState.copy(
                draftsByItemId = mapOf(
                    "i-1" to SpatialInboxItemDraftState(
                        drafting = false,
                        generatedDraft = "AI suggestion 3",
                        draftEpoch = 3L,
                        baseEditRevision = rev3,
                        workbenchInstanceId = wb3,
                    ),
                ),
            )
        }
        rule.waitForIdle()
        rule.waitUntil(3_000L) { discarded.contains("i-1" to 3L) }
        replyField.assertTextContains("Keep A")
        rule.onNodeWithText("AI suggestion 3").assertDoesNotExist()

        // 4. Send manual reply while draft is in flight -> arriving draft MUST NOT populate cleared composer!
        rule.onNodeWithText("AI draft").performClick()
        rule.onNodeWithText("Generate draft").performClick()
        val (_, rev4, wb4) = requested[3]
        rule.onNodeWithText("Send").performClick()
        rule.runOnIdle {
            assertEquals(listOf("Keep A"), sent)
            inboxState = inboxState.copy(
                draftsByItemId = mapOf(
                    "i-1" to SpatialInboxItemDraftState(
                        drafting = false,
                        generatedDraft = "AI suggestion 4 after send",
                        draftEpoch = 4L,
                        baseEditRevision = rev4,
                        workbenchInstanceId = wb4,
                    ),
                ),
            )
        }
        rule.waitForIdle()
        rule.waitUntil(3_000L) { discarded.contains("i-1" to 4L) }
        rule.onNodeWithText("AI suggestion 4 after send").assertDoesNotExist()

        // 5. Positive control: request draft, collapse item without editing, draft arrives, re-expand -> auto-fills!
        rule.onNodeWithText("AI draft").performClick()
        rule.onNodeWithText("Generate draft").performClick()
        val (_, rev5, wb5) = requested[4]
        rule.onNodeWithText("Release sign-off").performClick() // collapse
        rule.runOnIdle {
            inboxState = inboxState.copy(
                draftsByItemId = mapOf(
                    "i-1" to SpatialInboxItemDraftState(
                        drafting = false,
                        generatedDraft = "Clean AI draft while collapsed",
                        draftEpoch = 5L,
                        baseEditRevision = rev5,
                        workbenchInstanceId = wb5,
                    ),
                ),
            )
        }
        rule.onNodeWithText("Release sign-off").performClick() // re-expand
        rule.waitUntil(3_000L) {
            rule.onAllNodesWithText("Clean AI draft while collapsed").fetchSemanticsNodes().isNotEmpty()
        }
        replyField.assertTextContains("Clean AI draft while collapsed")
        assertEquals(listOf("Keep A"), sent) // NEVER auto-sent!
    }

    @Test
    fun remountHubSwitchAndRejectedDraftRespectEditGuards() {
        var liveThreads by mutableStateOf<Map<String, SpatialInboxThreadState>>(emptyMap())
        var inboxState by mutableStateOf(SpatialInboxWorkbenchState(), referentialEqualityPolicy())
        var showWorkbench by mutableStateOf(true)
        var hubGen by mutableStateOf(1L)
        var acceptNextDraft by mutableStateOf(true)
        val requested = mutableListOf<Pair<Long, Long>>()
        val appliedBatches = mutableListOf<Map<String, Long>>()
        val discardedBatches = mutableListOf<Map<String, Long>>()
        val invalidatedIds = mutableListOf<String>()
        val repliedTexts = mutableListOf<String>()

        rule.setContent {
            if (showWorkbench) {
                SpatialInboxWorkbench(
                    items = listOf(item1),
                    doneHistory = emptyList(),
                    doneHistoryLoading = false,
                    threadsByItemId = liveThreads,
                    mutatingIds = emptySet(),
                    inboxState = inboxState,
                    deepCallbacks = InboxDeepCallbacks(
                        onDraftReply = { _, _, baseRev, wbId ->
                            if (!acceptNextDraft) {
                                false
                            } else {
                                requested += baseRev to wbId
                                true
                            }
                        },
                        onInvalidateDraft = { id -> invalidatedIds += id },
                        onDraftsApplied = { batch -> appliedBatches += batch },
                        onDiscardSkippedGeneratedDrafts = { batch -> discardedBatches += batch },
                    ),
                    hubGeneration = hubGen,
                    badge = "1",
                    loading = false,
                    canOpenWeb = false,
                    onRefresh = {},
                    onOpenWebView = {},
                    onToggleDone = { _, _ -> },
                    onLoadThread = { _, _ -> },
                    onReply = { _, _, text -> repliedTexts += text },
                    onLoadDoneHistory = {},
                    modifier = Modifier.fillMaxSize(),
                    focusItemId = "i-1",
                )
            }
        }

        // 1. Capture WB1 instance id, then verify untouched remount recovers untouched WB1 draft EVEN AFTER
        //    a failed replacement timeout (`error != null` on cached draft)!
        rule.onNodeWithText("AI draft").performClick()
        rule.onNodeWithText("Generate draft").performClick()
        val (_, wb1) = requested[0]
        rule.runOnIdle {
            inboxState = SpatialInboxWorkbenchState(
                draftsByItemId = mapOf(
                    "i-1" to SpatialInboxItemDraftState(
                        drafting = false,
                        generatedDraft = "Untouched draft survives timeout and remount",
                        error = "Request timed out",
                        draftEpoch = 2L,
                        baseEditRevision = 0L,
                        workbenchInstanceId = wb1,
                    ),
                ),
            )
            showWorkbench = false
        }
        rule.waitForIdle()
        rule.runOnIdle { showWorkbench = true }
        rule.waitForIdle()
        rule.waitUntil(3_000L) {
            rule.onAllNodesWithText("Untouched draft survives timeout and remount").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Untouched draft survives timeout and remount")
        rule.runOnIdle { assertTrue(appliedBatches.any { it["i-1"] == 2L }) }

        // 2. Remount followed by manual edit in WB2 -> stale WB1 draft at rev 1 MUST NOT overwrite WB2 edit!
        rule.runOnIdle {
            inboxState = SpatialInboxWorkbenchState()
            showWorkbench = false
        }
        rule.waitForIdle()
        rule.runOnIdle { showWorkbench = true }
        rule.waitForIdle()
        val replyField = rule.onNodeWithContentDescription("Reply inline…")
        replyField.performTextInput("WB2 typed reply")
        val discardsBeforeWb2 = discardedBatches.size
        rule.runOnIdle {
            inboxState = inboxState.copy(
                draftsByItemId = mapOf(
                    "i-1" to SpatialInboxItemDraftState(
                        drafting = false,
                        generatedDraft = "Stale WB1 draft",
                        draftEpoch = 3L,
                        baseEditRevision = 1L,
                        workbenchInstanceId = wb1,
                    ),
                ),
            )
        }
        rule.waitForIdle()
        rule.waitUntil(3_000L) { discardedBatches.size > discardsBeforeWb2 }
        replyField.assertTextContains("WB2 typed reply")
        rule.onNodeWithText("Stale WB1 draft").assertDoesNotExist()

        // 3. Send A -> type B -> clear B -> A fails -> A restores visibly -> clear A -> request AI ->
        //    collapse & reopen row -> consumed failure A MUST NOT resurrect or cancel AI; blank Retry restores visibly!
        rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("Reply A")
        rule.onNodeWithText("Send").performClick()
        rule.onNodeWithContentDescription("Reply inline…").performTextInput("Typing B")
        rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("")
        rule.runOnIdle {
            liveThreads = mapOf("i-1" to SpatialInboxThreadState(replyError = "Send failed", failedReplyText = "Reply A"))
        }
        rule.waitForIdle()
        rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Reply A")
        rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("")
        rule.onNodeWithText("AI draft").performClick()
        rule.onNodeWithText("Generate draft").performClick()
        val invalidatesAfterDraftReq = invalidatedIds.size
        rule.onNodeWithText("Release sign-off").performClick() // collapse
        rule.waitForIdle()
        rule.onNodeWithText("Release sign-off").performClick() // reopen
        rule.waitForIdle()
        rule.runOnIdle {
            assertEquals("Reopening row MUST NOT re-restore consumed failure A or cancel active AI draft", invalidatesAfterDraftReq, invalidatedIds.size)
        }
        rule.onNodeWithText("Reply A").assertDoesNotExist()
        val repliesBeforeHiddenRetry = repliedTexts.size
        rule.onNodeWithText("Retry").performClick()
        rule.runOnIdle { assertEquals(repliesBeforeHiddenRetry, repliedTexts.size) }
        rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Reply A")

        // 4. Retained text callback from Hub 1 MUST be a no-op after Hub 2 mounts!
        val hub1SetText = rule.onNodeWithContentDescription("Reply inline…").fetchSemanticsNode().config[SemanticsActions.SetText].action!!
        rule.runOnIdle {
            hubGen = 2L
            liveThreads = emptyMap()
            inboxState = SpatialInboxWorkbenchState()
        }
        rule.waitForIdle()
        rule.runOnUiThread { assertTrue(hub1SetText.invoke(AnnotatedString("Stale hub 1 leak"))) }
        rule.onNodeWithText("Stale hub 1 leak").assertDoesNotExist()

        // 5. Rejected onDraftReplyWithRevision == false MUST preserve typed guidance AND keep Draft panel open!
        rule.runOnIdle { acceptNextDraft = false }
        rule.onNodeWithText("AI draft").performClick()
        val guidanceField = rule.onNodeWithContentDescription("Optional guidance (e.g. keep it brief)")
        guidanceField.performTextInput("Keep it under two sentences")
        rule.onNodeWithText("Generate draft").performClick()
        guidanceField.assertTextContains("Keep it under two sentences")
        rule.onNodeWithText("Generate draft").assertExists()

        // 6. Rejected revision-aware draft immediately invalidates its terminal guardToken so even with
        //    a no-op onDiscardSkippedGeneratedDrafts, remounting WB3 NEVER resurrects the stale draft!
        rule.runOnIdle {
            acceptNextDraft = true
            inboxState = SpatialInboxWorkbenchState()
            showWorkbench = false
        }
        rule.waitForIdle()
        rule.runOnIdle { showWorkbench = true }
        rule.waitForIdle()
        rule.onNodeWithText("AI draft").performClick()
        rule.onNodeWithText("Generate draft").performClick()
        val (rejRev, rejWb) = requested.last()
        rule.onNodeWithContentDescription("Reply inline…").performTextInput("Manual text in WB2")
        rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("")
        val rejectedTerminal = SpatialInboxItemDraftState(
            drafting = false,
            generatedDraft = "Rejected draft must not resurrect on WB3",
            draftEpoch = 9L,
            baseEditRevision = rejRev,
            workbenchInstanceId = rejWb,
        )
        rule.runOnIdle {
            inboxState = SpatialInboxWorkbenchState(draftsByItemId = mapOf("i-1" to rejectedTerminal))
        }
        rule.waitForIdle()
        rule.onNodeWithText("Rejected draft must not resurrect on WB3").assertDoesNotExist()
        assertTrue("Rejected terminal token must be invalidated immediately", rejectedTerminal.guardToken.isInvalidated())
        // Remount WB3 while the same retained rejectedTerminal stays in inboxState (simulating no-op discard):
        rule.runOnIdle { showWorkbench = false }
        rule.waitForIdle()
        rule.runOnIdle { showWorkbench = true }
        rule.waitForIdle()
        rule.onNodeWithText("Rejected draft must not resurrect on WB3").assertDoesNotExist()

        // 6b. Round 21 P1 #4 & #8: An invalidated pending AI draft token (before async cleanup removes it)
        //     MUST NOT suppress a newer failed reply's auto-restore, AND `hub_err_transport` must render
        //     through `localizedNotice` rather than exposing the raw internal error code!
        val invalidatedPending = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true).also { it.invalidate() }
        rule.runOnIdle {
            inboxState = SpatialInboxWorkbenchState(
                pendingDraftTokens = mapOf("i-1" to invalidatedPending),
            )
            liveThreads = mapOf(
                "i-1" to SpatialInboxThreadState(
                    replying = false,
                    replyError = "hub_err_transport",
                    failedReplyText = "Recovered despite invalidated pending token",
                    replyFailEpoch = 1L,
                ),
            )
        }
        rule.waitUntil(3_000L) {
            rule.onAllNodesWithText("Recovered despite invalidated pending token").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Recovered despite invalidated pending token")
        rule.onNodeWithText("hub_err_transport").assertDoesNotExist()

        // 7. bulkRunning disables AI draft launcher!
        rule.runOnIdle { inboxState = inboxState.copy(bulkRunning = true) }
        rule.onNodeWithText("AI draft").assertIsNotEnabled()
    }

    @Test
    fun realCoordinatorEndToEndCoversRetryRemountSuppressedFailureMailDetailAndStaleSend() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val activeHubGen = AtomicLong(1L)
        val mailItemWithoutTarget = InboxItemSummary(
            id = "m-1",
            hubId = "m-1",
            title = "Mail review",
            preview = "Approve v1",
            source = "mail",
            sender = "Alice",
            mailReplyTarget = null,
        )
        val bulkItems = listOf(item1, mailItemWithoutTarget) + (1..1_998).map { idx ->
            item1.copy(id = "pad-$idx", hubId = "pad-$idx", title = "Item $idx", sender = "User $idx")
        }
        val state = MutableStateFlow(SpatialUiState(hubParity = HubParitySnapshot(inboxItems = bulkItems)))
        val attemptedReplies = CopyOnWriteArrayList<Triple<String, String, String>>()
        val failNextReply = AtomicBoolean(true)
        val inboxTransport = object : InboxAssistantTransport {
            override val scope: String = "test"
            override suspend fun inbox(): JsonObject = JsonObject(emptyMap())
            override suspend fun setDone(itemId: String, done: Boolean): JsonObject = JsonObject(emptyMap())
            override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject {
                attemptedReplies += Triple("reply", itemId.orEmpty(), text)
                if (failNextReply.get()) throw IllegalStateException("network timeout")
                return JsonObject(emptyMap())
            }
            override suspend fun replyMail(itemId: String, text: String, clientId: String, target: MailReplyTarget): JsonObject {
                attemptedReplies += Triple("replyMail", "$itemId:${target.uid}", text)
                if (failNextReply.get()) throw IllegalStateException("mail timeout")
                return JsonObject(emptyMap())
            }
            override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?): JsonObject =
                JsonObject(emptyMap())
            override suspend fun assistant(): JsonObject = JsonObject(emptyMap())
            override suspend fun createConversation(main: Boolean): JsonObject = JsonObject(emptyMap())
            override suspend fun pins(): JsonObject = JsonObject(emptyMap())
            override suspend fun mutes(): JsonObject = JsonObject(emptyMap())
            override suspend fun media(ref: String): ByteArray = ByteArray(0)
        }
        val nextDraftStarted = AtomicReference<CompletableDeferred<Unit>?>(null)
        val nextDraftGate = AtomicReference<CompletableDeferred<String>?>(null)
        val actions = object : InboxActionsTransport {
            override suspend fun collectNow() = Unit
            override suspend fun context(itemId: String): InboxItemContext = InboxItemContext("")
            override suspend fun draft(itemId: String, instruction: String): String {
                nextDraftStarted.get()?.complete(Unit)
                return nextDraftGate.get()?.await() ?: "Instant draft for $itemId"
            }
            override suspend fun createTaskFromInbox(request: InboxCreateTaskRequest, manager: String?): InboxCreatedTask =
                InboxCreatedTask(id = "t-1", title = request.title)
            override suspend fun listPersonalTodoSections(manager: String?): List<String> = emptyList()
            override suspend fun createPersonalTodoFromInbox(request: InboxPersonalTodoRequest, manager: String?): InboxPersonalTodoCreated? = null
        }
        val inboxCoord = SpatialInboxCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { activeHubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeInboxTransportLocked = { inboxTransport },
            activeInboxActionsLocked = { actions },
        )
        val parityCoord = SpatialParityCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { activeHubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeChatTransportLocked = { null },
            activeInboxTransportLocked = { inboxTransport },
            activeTasksApiLocked = { null },
            activeExtensionManagementLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentHubGen = { it == activeHubGen.get() },
            isCurrentLiveConnection = { _, _ -> true },
            onSelectAssistantSession = { _, _, _ -> },
        )
        var showWorkbench by mutableStateOf(true)
        var focusId by mutableStateOf<String?>("i-1")
        val replyCallbacksInvoked = AtomicInteger(0)
        try {
            rule.setContent {
                val ui by state.collectAsState()
                val hubGen = 1L
                if (showWorkbench) {
                    SpatialInboxWorkbench(
                        items = ui.hubParity.inboxItems,
                        doneHistory = ui.inboxDoneHistory,
                        doneHistoryLoading = false,
                        threadsByItemId = ui.inboxThreads,
                        mutatingIds = ui.mutatingInboxIds,
                        inboxState = ui.inboxWorkbench,
                        deepCallbacks = InboxDeepCallbacks(
                            onDraftReply = { id, instr, baseRev, wbId ->
                                inboxCoord.draftReplyWithRevision(
                                    itemId = id,
                                    instruction = instr,
                                    expectedHubGen = hubGen,
                                    baseEditRevision = baseRev,
                                    workbenchInstanceId = wbId,
                                )
                            },
                            onInvalidateDraft = { id -> inboxCoord.invalidateDraft(id, expectedHubGen = hubGen) },
                            onDraftsApplied = { batch -> inboxCoord.markDraftsAppliedForEpochs(batch, expectedHubGen = hubGen) },
                            onDiscardSkippedGeneratedDrafts = { batch -> inboxCoord.clearGeneratedDraftsForEpochs(batch, expectedHubGen = hubGen) },
                            onChangedDraftIdsForSnapshot = { afterSeq, snap ->
                                inboxCoord.changedDraftIdsForSnapshot(afterSeq, snap, expectedHubGen = hubGen)
                            },
                            onClearGeneratedDraft = { id -> inboxCoord.clearGeneratedDraft(id, expectedHubGen = hubGen) },
                        ),
                        hubGeneration = hubGen,
                        badge = "2000",
                        loading = false,
                        canOpenWeb = false,
                        onRefresh = {},
                        onOpenWebView = {},
                        onToggleDone = { _, _ -> },
                        onLoadThread = { _, _ -> },
                        onReply = { id, feedId, text ->
                            replyCallbacksInvoked.incrementAndGet()
                            parityCoord.replyToInboxItem(id, feedId, text)
                        },
                        onLoadDoneHistory = {},
                        modifier = Modifier.fillMaxSize(),
                        focusItemId = focusId,
                    )
                }
            }

            // 1. Untouched failed reply automatically recovers across remount; editing/clearing suppresses via wait-free
            //    per-failure gate with ZERO `inboxThreads` map copy or HashMaps (R4), and fences Retry (U1-V2):
            rule.onNodeWithContentDescription("Reply inline…").performTextInput("Reply A")
            rule.onNodeWithText("Send").performClick()
            rule.waitUntil(3_000L) {
                state.value.inboxThreads["i-1"]?.replying == false &&
                    state.value.inboxThreads["i-1"]?.failedReplyText == "Reply A"
            }
            rule.waitForIdle()
            val attemptsAfterFailA = attemptedReplies.size
            assertEquals(1, attemptsAfterFailA)
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Reply A")
            assertFalse(
                "Initial untouched auto-restore must stay unsuppressed so remounts still auto-restore",
                state.value.inboxThreads["i-1"]!!.failedReplyRestoreGate.isSuppressed(),
            )

            // Leave and return WITHOUT editing -> untouched failed reply A still auto-restores like origin/main!
            rule.runOnIdle { showWorkbench = false }
            rule.waitForIdle()
            rule.runOnIdle { showWorkbench = true }
            rule.waitForIdle()
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Reply A")

            // Seed 70 other failed threads, then edit A -> B: wait-free per-failure gate suppresses with ZERO
            // `inboxThreads` map copy (`===` identity preserved!) and ZERO HashMap growth:
            state.value = state.value.copy(
                inboxThreads = state.value.inboxThreads + (1..70).associate { n ->
                    "pad-$n" to SpatialInboxThreadState(replyError = "fail", failedReplyText = "other-$n", replyFailEpoch = 1L)
                },
            )
            rule.waitForIdle()
            val threadsRefBeforeEdit = state.value.inboxThreads
            rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("Manual B")
            rule.waitForIdle()
            assertTrue(
                "Failed-reply suppression MUST NOT copy inboxThreads on the main thread (R4)",
                state.value.inboxThreads === threadsRefBeforeEdit,
            )
            assertTrue(state.value.inboxThreads["i-1"]!!.failedReplyRestoreGate.isSuppressed())
            rule.onNodeWithText("Retry").assertIsNotEnabled()
            assertEquals("Differing nonblank text must never transmit failed A", attemptsAfterFailA, attemptedReplies.size)

            for (n in 1..70) {
                state.value.inboxThreads["pad-$n"]!!.failedReplyRestoreGate.suppress()
            }
            assertTrue(
                "70 failed-reply suppressions must still perform ZERO inboxThreads map copies",
                state.value.inboxThreads === threadsRefBeforeEdit,
            )
            assertTrue(state.value.inboxThreads["i-1"]!!.failedReplyRestoreGate.isSuppressed())

            // Clear B -> request AI draft -> UNMOUNT & REMOUNT -> consumed failure A MUST NOT resurrect or cancel AI!
            rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("")
            val startedRemountDraft = CompletableDeferred<Unit>()
            val gateRemountDraft = CompletableDeferred<String>()
            nextDraftStarted.set(startedRemountDraft)
            nextDraftGate.set(gateRemountDraft)
            rule.onNodeWithText("AI draft").performClick()
            rule.onNodeWithText("Generate draft").performClick()
            runBlocking { withTimeout(3_000L) { startedRemountDraft.await() } }
            rule.runOnIdle { showWorkbench = false }
            rule.waitForIdle()
            rule.runOnIdle { showWorkbench = true }
            rule.waitForIdle()
            rule.onNodeWithText("Reply A").assertDoesNotExist()
            assertTrue("Active AI draft must NOT be cancelled by consumed failure on remount", state.value.inboxWorkbench.draftsByItemId["i-1"]?.drafting == true)
            gateRemountDraft.complete("Fresh AI draft after remount")
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Fresh AI draft after remount").fetchSemanticsNodes().isNotEmpty()
            }
            assertEquals(SpatialInboxNoticeKind.DraftReady, state.value.inboxWorkbench.feedback?.noticeKind)

            // Blank Retry restores visibly without sending AND rearms remount recovery immediately!
            rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("")
            rule.onNodeWithText("Retry").assertIsEnabled()
            rule.onNodeWithText("Retry").performClick()
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Reply A")
            assertEquals("Blank Retry must only restore visibly without sending", attemptsAfterFailA, attemptedReplies.size)
            assertFalse(
                "Blank-field Retry must rearm remount recovery for the explicitly restored draft",
                state.value.inboxThreads["i-1"]!!.failedReplyRestoreGate.isSuppressed(),
            )
            // Remount immediately without editing or sending -> restored draft MUST survive remount!
            rule.runOnIdle { showWorkbench = false }
            rule.waitForIdle()
            rule.runOnIdle { showWorkbench = true }
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Reply A").fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Reply A")
            assertEquals("Remount after blank-field Retry must still not transmit", attemptsAfterFailA, attemptedReplies.size)
            // Consecutive failed Retry (including trailing whitespace accepted by Retry!) retains visible text
            // without suppressing automatic remount recovery!
            failNextReply.set(true)
            rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("Reply A ")
            rule.waitForIdle()
            val failEpochBeforeSecondRetry = state.value.inboxThreads["i-1"]!!.replyFailEpoch
            rule.onNodeWithText("Retry").assertIsEnabled()
            rule.onNodeWithText("Retry").performClick()
            rule.waitUntil(3_000L) {
                val t = state.value.inboxThreads["i-1"]
                t != null && !t.replying && t.replyFailEpoch > failEpochBeforeSecondRetry && t.failedReplyText == "Reply A"
            }
            rule.waitForIdle()
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Reply A ")
            assertFalse(
                "Retained untouched Retry text (even with trailing space) after a second failure must NOT suppress the fresh failure gate",
                state.value.inboxThreads["i-1"]!!.failedReplyRestoreGate.isSuppressed(),
            )
            // Failed AI generation (404 Unsupported) on an untouched failed reply MUST NOT permanently suppress
            // remount recovery either (no replacement draft was produced)!
            nextDraftStarted.set(null)
            nextDraftGate.set(CompletableDeferred<String>().apply { completeExceptionally(UnsupportedOperationException("404")) })
            rule.onNodeWithText("AI draft").performClick()
            rule.onNodeWithText("Generate draft").performClick()
            rule.waitUntil(3_000L) { state.value.inboxWorkbench.feedback?.noticeKind == SpatialInboxNoticeKind.Unsupported }
            assertFalse(
                "Failed AI draft generation without replacement must NOT suppress untouched failed reply recovery",
                state.value.inboxThreads["i-1"]!!.failedReplyRestoreGate.isSuppressed(),
            )
            // Leave and remount workbench -> untouched failed Retry draft MUST still auto-restore!
            rule.runOnIdle { showWorkbench = false }
            rule.waitForIdle()
            rule.runOnIdle { showWorkbench = true }
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Reply A").fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Reply A")

            // Matching visible Retry sends & cancels in-flight AI draft while retaining composer text (matching HEAD):
            val attemptsBeforeSuccessRetry = attemptedReplies.size
            val startedBeforeRetry = CompletableDeferred<Unit>()
            val gateBeforeRetry = CompletableDeferred<String>()
            nextDraftStarted.set(startedBeforeRetry)
            nextDraftGate.set(gateBeforeRetry)
            rule.onNodeWithText("AI draft").performClick()
            rule.onNodeWithText("Generate draft").performClick()
            runBlocking { withTimeout(3_000L) { startedBeforeRetry.await() } }
            failNextReply.set(false)
            rule.onNodeWithText("Retry").assertIsEnabled()
            rule.onNodeWithText("Retry").performClick()
            rule.waitUntil(3_000L) {
                attemptedReplies.size > attemptsBeforeSuccessRetry &&
                    state.value.inboxThreads["i-1"]?.replying == false &&
                    state.value.inboxThreads["i-1"]?.failedReplyText == null
            }
            assertEquals(Triple("reply", "i-1", "Reply A"), attemptedReplies.last())
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Reply A")
            rule.waitUntil(3_000L) {
                val d = state.value.inboxWorkbench.draftsByItemId["i-1"]
                d == null || (!d.drafting && d.generatedDraft == null)
            }
            gateBeforeRetry.complete("Stale after retry")
            rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("")
            rule.waitForIdle()

            // 2. While replying == true, AI draft / Generate controls AND coordinator draft admission reject cleanly,
            //    while shared non-draft controls (`Create task`, `Mark done`) preserve HEAD busy semantics!
            rule.onNodeWithText("AI draft").performClick()
            rule.onNodeWithText("Generate draft").assertIsEnabled()
            state.value = state.value.copy(inboxThreads = mapOf("i-1" to SpatialInboxThreadState(replying = true)))
            rule.waitForIdle()
            rule.onNodeWithText("AI draft").assertIsNotEnabled()
            rule.onNodeWithText("Generate draft").assertIsNotEnabled()
            assertFalse(
                "Coordinator draftReplyWithRevision must recheck replying==true under hubStorageLock",
                inboxCoord.draftReplyWithRevision("i-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 1L),
            )
            rule.onNodeWithText("Create task").assertIsEnabled()
            rule.onAllNodesWithText("Mark done")[0].assertIsEnabled()
            rule.onNodeWithText("Cancel").performClick()
            // Coexisting failure while AI draft is in flight stays deferred (unsuppressed if AI fails),
            // and is permanently suppressed ONLY once the AI replacement actually applies!
            state.value = state.value.copy(inboxThreads = emptyMap(), inboxWorkbench = SpatialInboxWorkbenchState())
            rule.waitForIdle()
            val startedCoexist = CompletableDeferred<Unit>()
            val gateCoexist = CompletableDeferred<String>()
            nextDraftStarted.set(startedCoexist)
            nextDraftGate.set(gateCoexist)
            rule.onNodeWithText("AI draft").performClick()
            rule.onNodeWithText("Generate draft").performClick()
            runBlocking { withTimeout(3_000L) { startedCoexist.await() } }
            val lateFailureThreads = mapOf(
                "i-1" to SpatialInboxThreadState(
                    replying = false,
                    replyError = "Late failure",
                    failedReplyText = "Late failed A",
                    replyFailEpoch = 5L,
                ),
            )
            state.value = state.value.copy(inboxThreads = lateFailureThreads)
            rule.waitForIdle()
            assertTrue("Deferred failure must NOT cancel active AI draft", state.value.inboxWorkbench.draftsByItemId["i-1"]?.drafting == true)
            assertFalse("In-flight AI draft must NOT permanently suppress failure before replacement arrives", lateFailureThreads["i-1"]!!.failedReplyRestoreGate.isSuppressed())
            assertTrue("Deferring coexisting failure must NOT copy inboxThreads", state.value.inboxThreads === lateFailureThreads)
            gateCoexist.complete("Newer AI draft after suppressed failure")
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Newer AI draft after suppressed failure").fetchSemanticsNodes().isNotEmpty()
            }
            assertTrue(
                "Applying replacement AI draft must permanently suppress the superseded failure gate",
                lateFailureThreads["i-1"]!!.failedReplyRestoreGate.isSuppressed(),
            )
            rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("")
            rule.onNodeWithText("Release sign-off").performClick() // collapse
            rule.waitForIdle()
            rule.onNodeWithText("Release sign-off").performClick() // reopen
            rule.waitForIdle()
            rule.onNodeWithText("Late failed A").assertDoesNotExist()
            state.value = state.value.copy(inboxThreads = emptyMap(), inboxWorkbench = SpatialInboxWorkbenchState())
            rule.waitForIdle()

            // 3. Apply draft -> regenerate -> replacement fails with Unsupported (404) -> remount ->
            //    untouched cached draft restores WITHOUT replacing newer Unsupported feedback with DraftReady!
            nextDraftStarted.set(null)
            nextDraftGate.set(CompletableDeferred("Cached draft before unsupported regen"))
            rule.onNodeWithText("AI draft").performClick()
            rule.onNodeWithText("Generate draft").performClick()
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Cached draft before unsupported regen").fetchSemanticsNodes().isNotEmpty()
            }
            assertEquals(SpatialInboxNoticeKind.DraftReady, state.value.inboxWorkbench.feedback?.noticeKind)
            nextDraftGate.set(CompletableDeferred<String>().apply { completeExceptionally(UnsupportedOperationException("404")) })
            rule.onNodeWithText("AI draft").performClick()
            rule.onNodeWithText("Generate draft").performClick()
            rule.waitUntil(3_000L) { state.value.inboxWorkbench.feedback?.noticeKind == SpatialInboxNoticeKind.Unsupported }
            rule.runOnIdle { showWorkbench = false }
            rule.waitForIdle()
            rule.runOnIdle { showWorkbench = true }
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Cached draft before unsupported regen").fetchSemanticsNodes().isNotEmpty()
            }
            rule.waitForIdle()
            assertEquals(
                "Remount restoration of older draft MUST NOT overwrite newer Unsupported feedback with DraftReady",
                SpatialInboxNoticeKind.Unsupported,
                state.value.inboxWorkbench.feedback?.noticeKind,
            )

            // 3b. Delayed regeneration remount BEFORE completion:
            //     - Remounting while regeneration B is still in flight restores untouched cached draft A
            //       without announcing a fresh DraftReady banner;
            //     - Completing B replaces untouched restored A and announces DraftReady;
            //     - Editing restored A during a subsequent in-flight regeneration C cancels C and preserves the edit!
            val regenBStarted = CompletableDeferred<Unit>()
            val regenBGate = CompletableDeferred<String>()
            nextDraftStarted.set(regenBStarted)
            nextDraftGate.set(regenBGate)
            rule.onNodeWithText("AI draft").performClick()
            rule.onNodeWithText("Generate draft").performClick()
            runBlocking { withTimeout(3_000L) { regenBStarted.await() } }
            // Dismiss prior feedback so we prove remounting during regen B does NOT announce a fresh DraftReady for A:
            inboxCoord.dismissFeedback(expectedHubGen = 1L)
            rule.waitForIdle()
            assertNull(state.value.inboxWorkbench.feedback)
            // Remount WHILE regen B is STILL in flight:
            rule.runOnIdle { showWorkbench = false }
            rule.waitForIdle()
            rule.runOnIdle { showWorkbench = true }
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Cached draft before unsupported regen").fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Cached draft before unsupported regen")
            assertTrue("Regeneration B must remain in flight after remount", state.value.inboxWorkbench.draftsByItemId["i-1"]?.drafting == true)
            assertNull("Restoring cached draft A during in-flight regen B must NOT announce fresh DraftReady", state.value.inboxWorkbench.feedback)
            // Complete regen B without editing A -> B seamlessly replaces restored A and announces DraftReady!
            regenBGate.complete("Regenerated draft B after remount")
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Regenerated draft B after remount").fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Regenerated draft B after remount")
            assertEquals(SpatialInboxNoticeKind.DraftReady, state.value.inboxWorkbench.feedback?.noticeKind)
            // Start regen C -> remount while C is in flight -> capture active job -> edit restored B ->
            // C MUST actually cancel BEFORE regenCGate resolves and preserve the manual edit!
            val regenCStarted = CompletableDeferred<Unit>()
            val regenCGate = CompletableDeferred<String>()
            nextDraftStarted.set(regenCStarted)
            nextDraftGate.set(regenCGate)
            rule.onNodeWithText("AI draft").performClick()
            rule.onNodeWithText("Generate draft").performClick()
            runBlocking { withTimeout(3_000L) { regenCStarted.await() } }
            val regenCJob = inboxCoord.activeDraftJobForTest("i-1")!!
            assertTrue("Regeneration C job must be active before remount", regenCJob.isActive)
            rule.runOnIdle { showWorkbench = false }
            rule.waitForIdle()
            rule.runOnIdle { showWorkbench = true }
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Regenerated draft B after remount").fetchSemanticsNodes().isNotEmpty()
            }
            assertTrue("Regeneration C job must stay active after remount", regenCJob.isActive)
            rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("Edited restored B during regen C")
            rule.waitForIdle()
            // Prove real cancellation while regenCGate is STILL unresolved (not normal completion + revision rejection!):
            assertTrue("Editing restored B must cancel in-flight regeneration C while gate is still unresolved", regenCJob.isCancelled)
            rule.waitUntil(3_000L) { state.value.inboxWorkbench.draftsByItemId["i-1"]?.drafting != true }
            regenCGate.complete("Stale regen C must not overwrite")
            rule.waitForIdle()
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Edited restored B during regen C")

            // 4. Consecutive synchronous missing-target mail rejections preserve Retry responsiveness AND
            //    remount auto-recovery; then initial mail detail loading (`mailReplyTarget: null -> UID 10`)
            //    while AI draft is in flight MUST NOT discard a valid untouched AI draft!
            val mailFirstItems = listOf(mailItemWithoutTarget) + bulkItems.filterNot { it.id == "m-1" }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = mailFirstItems),
                inboxThreads = emptyMap(),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            rule.runOnIdle {
                focusId = "m-1"
                showWorkbench = false
            }
            rule.waitForIdle()
            rule.runOnIdle { showWorkbench = true }
            rule.waitForIdle()
            // Send on mail item with no mailReplyTarget -> synchronous rejection -> Retry twice -> remount still restores!
            rule.onNodeWithContentDescription("Reply inline…").performTextInput("Mail body without target")
            rule.onNodeWithText("Send").performClick()
            rule.waitUntil(3_000L) {
                state.value.inboxThreads["m-1"]?.failedReplyText == "Mail body without target" &&
                    rule.onAllNodesWithText("Mail body without target").fetchSemanticsNodes().isNotEmpty()
            }
            val clicksBeforeMailRetries = replyCallbacksInvoked.get()
            rule.onNodeWithText("Retry").assertIsEnabled()
            rule.onNodeWithText("Retry").performClick()
            rule.waitForIdle()
            assertEquals("First synchronous mail Retry must invoke onReply", clicksBeforeMailRetries + 1, replyCallbacksInvoked.get())
            // Second consecutive Retry must remain responsive (expandedRevTick refreshed renderedReplyRev):
            rule.onNodeWithText("Retry").assertIsEnabled()
            rule.onNodeWithText("Retry").performClick()
            rule.waitForIdle()
            assertEquals("Second consecutive synchronous mail Retry must still invoke onReply", clicksBeforeMailRetries + 2, replyCallbacksInvoked.get())
            assertFalse(
                "Repeated synchronous mail rejection via Retry must NOT suppress remount recovery",
                state.value.inboxThreads["m-1"]!!.failedReplyRestoreGate.isSuppressed(),
            )
            rule.runOnIdle { showWorkbench = false }
            rule.waitForIdle()
            rule.runOnIdle { showWorkbench = true }
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Mail body without target").fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Mail body without target")
            // Repeated synchronous mail rejection through Send button AND keyboard IME Send MUST advance
            // failure epoch, restore visibly, and preserve remount recovery!
            val failEpochBeforeRepeatSend = state.value.inboxThreads["m-1"]!!.replyFailEpoch
            rule.onNodeWithText("Send").performClick()
            rule.waitUntil(3_000L) {
                val t = state.value.inboxThreads["m-1"]
                t != null && t.replyFailEpoch > failEpochBeforeRepeatSend &&
                    rule.onAllNodesWithText("Mail body without target").fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Mail body without target")
            assertFalse(
                "Repeated synchronous rejection through Send must preserve remount recovery",
                state.value.inboxThreads["m-1"]!!.failedReplyRestoreGate.isSuppressed(),
            )
            val failEpochBeforeImeSend = state.value.inboxThreads["m-1"]!!.replyFailEpoch
            rule.onNodeWithContentDescription("Reply inline…").performImeAction()
            rule.waitUntil(3_000L) {
                val t = state.value.inboxThreads["m-1"]
                t != null && t.replyFailEpoch > failEpochBeforeImeSend &&
                    rule.onAllNodesWithText("Mail body without target").fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Mail body without target")
            rule.runOnIdle { showWorkbench = false }
            rule.waitForIdle()
            rule.runOnIdle { showWorkbench = true }
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Mail body without target").fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Mail body without target")
            // Reset mail item thread and verify initial detail load during in-flight AI draft:
            state.value = state.value.copy(inboxThreads = emptyMap(), inboxWorkbench = SpatialInboxWorkbenchState())
            rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("")
            rule.waitForIdle()
            val startedMailDraft = CompletableDeferred<Unit>()
            val gateMailDraft = CompletableDeferred<String>()
            nextDraftStarted.set(startedMailDraft)
            nextDraftGate.set(gateMailDraft)
            rule.onNodeWithText("AI draft").performClick()
            rule.onNodeWithText("Generate draft").performClick()
            runBlocking { withTimeout(3_000L) { startedMailDraft.await() } }
            // Detail fetch populates initial mailReplyTarget while draft is in flight:
            state.value = state.value.copy(
                inboxThreads = mapOf("m-1" to SpatialInboxThreadState(mailReplyTarget = MailReplyTarget(uid = 10L, version = "v1"))),
            )
            gateMailDraft.complete("Mail AI draft survives initial detail load")
            rule.waitUntil(3_000L) {
                rule.onAllNodesWithText("Mail AI draft survives initial detail load").fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Mail AI draft survives initial detail load")

            // 5. Stale Send callback before recomposition MUST NOT transmit pre-edit body or erase newer edit!
            rule.onNodeWithContentDescription("Reply inline…").performTextReplacement("Old body")
            val staleSendAction = rule.onNodeWithText("Send").fetchSemanticsNode().config[SemanticsActions.OnClick].action!!
            val setTextAction = rule.onNodeWithContentDescription("Reply inline…").fetchSemanticsNode().config[SemanticsActions.SetText].action!!
            val attemptsBeforeStale = attemptedReplies.size
            rule.runOnUiThread {
                assertTrue(setTextAction.invoke(AnnotatedString("Newer IME body")))
                assertTrue(staleSendAction.invoke())
            }
            rule.waitForIdle()
            assertEquals("Stale Send callback must not transmit pre-edit body", attemptsBeforeStale, attemptedReplies.size)
            rule.onNodeWithContentDescription("Reply inline…").assertTextContains("Newer IME body")
        } finally {
            synchronized(lock) { inboxCoord.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun coordinatorDraftLifecycleCancelsOnEditPrunesBoundedBookkeepingAndSurvivesUnrelatedEvictions(): Unit = runBlocking {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val itemA = InboxItemSummary(
            id = "c-1",
            hubId = "c-1",
            title = "Deploy",
            preview = "Ready?",
            source = "mail",
            sender = "Alice",
            mailReplyTarget = MailReplyTarget(uid = 10L, version = "v1"),
        )
        val state = MutableStateFlow(SpatialUiState(hubParity = HubParitySnapshot(inboxItems = listOf(itemA))))
        val draftStarted = CompletableDeferred<Unit>()
        val draftRelease = CompletableDeferred<String>()
        val draftReturnedAfterCancel = CompletableDeferred<Unit>()
        val actions = object : InboxActionsTransport {
            override suspend fun collectNow() = Unit
            override suspend fun context(itemId: String): InboxItemContext = InboxItemContext("")
            override suspend fun draft(itemId: String, instruction: String): String {
                draftStarted.complete(Unit)
                // Intentionally ignore cancellation via NonCancellable so the test exercises
                // the coordinator's sequence fence (`draftSeqs`) against a late successful return!
                return withContext(NonCancellable) {
                    val result = draftRelease.await()
                    draftReturnedAfterCancel.complete(Unit)
                    result
                }
            }
            override suspend fun createTaskFromInbox(request: InboxCreateTaskRequest, manager: String?): InboxCreatedTask =
                InboxCreatedTask(id = "t-1", title = request.title)
            override suspend fun listPersonalTodoSections(manager: String?): List<String> = emptyList()
            override suspend fun createPersonalTodoFromInbox(request: InboxPersonalTodoRequest, manager: String?): InboxPersonalTodoCreated? = null
        }
        val coord = SpatialInboxCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeInboxTransportLocked = { null },
            activeInboxActionsLocked = { actions },
        )
        try {
            // 1. In-flight draft cancelled by invalidateDraft -> even a cancellation-resistant transport
            //    returning late is dropped by the sequence fence (proven by joining the actual coordinator job)!
            assertTrue(coord.draftReplyWithRevision("c-1", "brief", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 7L))
            withTimeout(3_000L) { draftStarted.await() }
            val inFlightJob = coord.activeDraftJobForTest("c-1")
            assertNotNull("Coordinator must expose active in-flight job before invalidation", inFlightJob)
            assertTrue(state.value.inboxWorkbench.draftsByItemId["c-1"]!!.drafting)
            coord.invalidateDraft("c-1", expectedHubGen = 1L)
            draftRelease.complete("Cancelled AI draft")
            withTimeout(3_000L) {
                draftReturnedAfterCancel.await()
                inFlightJob!!.join()
                state.first { it.inboxWorkbench.draftsByItemId["c-1"] == null }
            }
            // Subsequent keystrokes are strict wait-free O(1) no-ops (same state object reference!):
            val snapBeforeNoop = state.value
            coord.invalidateDraft("c-1", expectedHubGen = 1L)
            assertTrue(snapBeforeNoop === state.value)
            assertNull(state.value.inboxWorkbench.draftsByItemId["c-1"])

            // 2. Revision-guarded draft announces DraftReady ONLY after markDraftsAppliedForEpochs,
            //    regeneration clears stale DraftReady while preserving pendingBulkUndo and unrelated feedback,
            //    and epoch-fenced discard never clears a newer epoch!
            val draftSeqNum = AtomicInteger(0)
            val regenStarted = AtomicReference<CompletableDeferred<Unit>?>(null)
            val regenGate = AtomicReference<CompletableDeferred<String>?>(null)
            val instantActions = object : InboxActionsTransport by actions {
                override suspend fun draft(itemId: String, instruction: String): String {
                    val gate = regenGate.get()
                    regenStarted.get()?.complete(Unit)
                    return gate?.await() ?: "Draft #${draftSeqNum.incrementAndGet()}"
                }
            }
            val itemB = itemA.copy(id = "c-2", hubId = "c-2")
            state.value = state.value.copy(hubParity = HubParitySnapshot(inboxItems = listOf(itemA, itemB)))
            val instantCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { instantActions },
            )
            assertTrue(instantCoord.draftReplyWithRevision("c-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 9L))
            withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["c-1"]?.draftEpoch == 1L } }
            assertNull("Revision-guarded draft must wait for workbench application before announcing DraftReady", state.value.inboxWorkbench.feedback)
            instantCoord.markDraftsAppliedForEpochs(mapOf("c-1" to 1L), expectedHubGen = 1L)
            assertEquals(SpatialInboxNoticeKind.DraftReady, state.value.inboxWorkbench.feedback?.noticeKind)
            val bulkUndo = SpatialInboxUndoToken(action = InboxBulkAction.Done, targets = emptyList(), appIds = setOf("c-2"))
            state.value = state.value.copy(inboxWorkbench = state.value.inboxWorkbench.copy(pendingBulkUndo = bulkUndo))

            // Start regeneration while c-1 is the only ready item -> stale DraftReady MUST clear immediately
            // while pendingBulkUndo survives!
            val regStart = CompletableDeferred<Unit>()
            val regRelease = CompletableDeferred<String>()
            regenStarted.set(regStart)
            regenGate.set(regRelease)
            assertTrue(instantCoord.draftReplyWithRevision("c-1", "", expectedHubGen = 1L, baseEditRevision = 1L, workbenchInstanceId = 9L))
            withTimeout(3_000L) { regStart.await() }
            assertNull("Regenerating the last ready draft must clear stale DraftReady banner immediately", state.value.inboxWorkbench.feedback)
            assertEquals("Clearing stale DraftReady must preserve pendingBulkUndo", bulkUndo, state.value.inboxWorkbench.pendingBulkUndo)
            regRelease.complete("Draft #2")
            regenStarted.set(null)
            regenGate.set(null)
            withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["c-1"]?.draftEpoch == 2L } }
            instantCoord.markDraftsAppliedForEpochs(mapOf("c-1" to 2L), expectedHubGen = 1L)
            assertEquals(SpatialInboxNoticeKind.DraftReady, state.value.inboxWorkbench.feedback?.noticeKind)

            // When c-2 is ALSO ready, regenerating c-1 keeps DraftReady for c-2, and unrelated feedback is untouched!
            assertTrue(instantCoord.draftReplyWithRevision("c-2", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 9L))
            withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["c-2"]?.draftEpoch == 3L } }
            instantCoord.markDraftsAppliedForEpochs(mapOf("c-2" to 3L), expectedHubGen = 1L)
            val reg2Start = CompletableDeferred<Unit>()
            val reg2Release = CompletableDeferred<String>()
            regenStarted.set(reg2Start)
            regenGate.set(reg2Release)
            assertTrue(instantCoord.draftReplyWithRevision("c-1", "", expectedHubGen = 1L, baseEditRevision = 1L, workbenchInstanceId = 9L))
            withTimeout(3_000L) { reg2Start.await() }
            assertEquals("DraftReady must remain while c-2 is still ready", SpatialInboxNoticeKind.DraftReady, state.value.inboxWorkbench.feedback?.noticeKind)
            reg2Release.complete("Draft #4")
            regenStarted.set(null)
            regenGate.set(null)
            withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["c-1"]?.draftEpoch == 4L } }
            instantCoord.markDraftsAppliedForEpochs(mapOf("c-1" to 4L), expectedHubGen = 1L)
            instantCoord.clearGeneratedDraftForEpoch("c-1", expectedHubGen = 1L, expectedDraftEpoch = 2L)
            assertEquals("Draft #4", state.value.inboxWorkbench.draftsByItemId["c-1"]!!.generatedDraft)
            assertEquals(SpatialInboxNoticeKind.DraftReady, state.value.inboxWorkbench.feedback?.noticeKind)
            // Unrelated feedback survives regeneration of last ready item:
            instantCoord.clearGeneratedDraftForEpoch("c-2", expectedHubGen = 1L, expectedDraftEpoch = 3L)
            val mutedFeedback = SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.Muted, count = 1)
            state.value = state.value.copy(inboxWorkbench = state.value.inboxWorkbench.copy(feedback = mutedFeedback))
            assertTrue(instantCoord.draftReplyWithRevision("c-1", "", expectedHubGen = 1L, baseEditRevision = 1L, workbenchInstanceId = 9L))
            withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["c-1"]?.draftEpoch == 5L } }
            assertEquals("Regeneration must never clobber unrelated feedback", mutedFeedback, state.value.inboxWorkbench.feedback)
            instantCoord.clearGeneratedDraftForEpoch("c-1", expectedHubGen = 1L, expectedDraftEpoch = 5L)
            assertNull(state.value.inboxWorkbench.draftsByItemId["c-1"])
            assertEquals(mutedFeedback, state.value.inboxWorkbench.feedback)

            // 3. Bounded coordinator bookkeeping: 60 sequential clearGeneratedDraft cycles stay capped <= 32
            //    with strictly monotonic epochs across evictions!
            val manyItems = (1..60).map { idx -> itemA.copy(id = "cap-$idx", hubId = "cap-$idx") }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = manyItems),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            var lastCapEpoch = 0L
            for (idx in 1..60) {
                val id = "cap-$idx"
                assertTrue(instantCoord.draftReplyWithRevision(id, "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 10L))
                val ready = withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId[id]?.drafting == false && it.inboxWorkbench.draftsByItemId[id]?.generatedDraft != null } }
                val ep = ready.inboxWorkbench.draftsByItemId[id]!!.draftEpoch
                assertTrue("Epochs must stay strictly monotonic", ep > lastCapEpoch)
                lastCapEpoch = ep
                instantCoord.clearGeneratedDraft(id, expectedHubGen = 1L)
            }
            assertTrue("Cleared draft tombstones must stay bounded <= 32", state.value.inboxWorkbench.draftsByItemId.size <= 32)
            assertNull("Oldest cleared tombstone should have been pruned", state.value.inboxWorkbench.draftsByItemId["cap-1"])
            assertTrue(instantCoord.draftReplyWithRevision("cap-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 10L))
            val regenerated = withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["cap-1"]?.generatedDraft != null } }
            assertTrue("Regenerated draft on evicted item must have strictly newer monotonic epoch", regenerated.inboxWorkbench.draftsByItemId["cap-1"]!!.draftEpoch > lastCapEpoch)

            // 4. Unsupported generation prunes empty entries AND pending DraftReady never overwrites newer feedback!
            val unsupportedActions = object : InboxActionsTransport by actions {
                override suspend fun draft(itemId: String, instruction: String): String =
                    if (itemId.startsWith("unsup-")) throw UnsupportedOperationException("404")
                    else "Pending draft for $itemId"
            }
            val unsupItems = listOf(itemA) + (1..50).map { i -> itemA.copy(id = "unsup-$i", hubId = "unsup-$i") }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = unsupItems),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            val unsupCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { unsupportedActions },
            )
            assertTrue(unsupCoord.draftReplyWithRevision("c-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 11L))
            val pendingEpoch = withTimeout(3_000L) {
                state.first { it.inboxWorkbench.draftsByItemId["c-1"]?.generatedDraft != null }
            }.inboxWorkbench.draftsByItemId["c-1"]!!.draftEpoch
            for (i in 1..50) {
                val id = "unsup-$i"
                assertTrue(unsupCoord.draftReplyWithRevision(id, "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 11L))
                withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId[id] == null } }
            }
            assertEquals("Only c-1's valid pending draft should remain in draftsByItemId", setOf("c-1"), state.value.inboxWorkbench.draftsByItemId.keys)
            assertEquals(SpatialInboxNoticeKind.Unsupported, state.value.inboxWorkbench.feedback?.noticeKind)
            unsupCoord.markDraftsAppliedForEpochs(mapOf("c-1" to pendingEpoch), expectedHubGen = 1L)
            assertEquals(
                "Pending DraftReady must not overwrite newer feedback from another item",
                SpatialInboxNoticeKind.Unsupported,
                state.value.inboxWorkbench.feedback?.noticeKind,
            )

            // 5. Real first-generation in-flight WB1 state publishes workbenchInstanceId immediately so WB2 records
            //    untouchedRemountDraftIds and STILL applies after 260 unrelated WB2 edits advance editRevisionFloor!
            val firstGenStarted = CompletableDeferred<Unit>()
            val firstGenRelease = CompletableDeferred<String>()
            val firstGenCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport by actions {
                        override suspend fun draft(itemId: String, instruction: String): String {
                            firstGenStarted.complete(Unit)
                            return firstGenRelease.await()
                        }
                    }
                },
            )
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = listOf(itemA)),
                inboxThreads = emptyMap(),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            assertTrue(firstGenCoord.draftReplyWithRevision("c-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 1L))
            withTimeout(3_000L) { firstGenStarted.await() }
            assertEquals(
                "Uncached first generation must immediately publish originating workbenchInstanceId",
                1L,
                state.value.inboxWorkbench.draftsByItemId["c-1"]?.workbenchInstanceId,
            )
            val wb2Applied = LinkedHashMap<String, Long>()
            val wb2ReplyDrafts = LinkedHashMap<String, String>()
            val wb2MountSeq = SpatialInboxDraftToken.currentSeq()
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = state.value.inboxWorkbench.draftsByItemId,
                appliedEpochs = wb2Applied,
                replyDrafts = wb2ReplyDrafts,
                replyEditRevisions = emptyMap(),
                workbenchInstanceId = 2L,
                editRevisionFloor = 0L,
                mountTokenSeq = wb2MountSeq,
            )
            firstGenRelease.complete("First-gen WB1 draft survives 260 WB2 edits")
            withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["c-1"]?.drafting == false } }
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = state.value.inboxWorkbench.draftsByItemId,
                appliedEpochs = wb2Applied,
                replyDrafts = wb2ReplyDrafts,
                replyEditRevisions = mapOf("unrelated-260" to 260L),
                workbenchInstanceId = 2L,
                editRevisionFloor = 261L,
                mountTokenSeq = wb2MountSeq,
            )
            assertEquals("First-gen WB1 draft must apply after 260 unrelated WB2 edits", "First-gen WB1 draft survives 260 WB2 edits", wb2ReplyDrafts["c-1"])

            // 6. Batched onDraftsSkipped across 200 stale drafts + rejected tokens permanently invalidated!
            val cachedDrafts = (1..200).associate { i ->
                "bulk-$i" to SpatialInboxItemDraftState(
                    drafting = false,
                    generatedDraft = "Old draft $i",
                    draftEpoch = 1L,
                    baseEditRevision = 0L,
                    workbenchInstanceId = 1L,
                )
            }
            val editRevs = (1..200).associate { i -> "bulk-$i" to 1L }
            var skipBatches = 0
            var totalSkipped = 0
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = cachedDrafts,
                appliedEpochs = LinkedHashMap(),
                replyDrafts = LinkedHashMap(),
                replyEditRevisions = editRevs,
                workbenchInstanceId = 1L,
                onDraftsSkipped = { batch ->
                    skipBatches++
                    totalSkipped += batch.size
                },
            )
            assertEquals("Skipped discards must batch into a single callback", 1, skipBatches)
            assertEquals(200, totalSkipped)
            assertTrue("Rejected terminal token must be immediately invalidated to block remount resurrection", cachedDrafts["bulk-1"]!!.guardToken.isInvalidated())
            // 7. Bounded terminal error-only draft entries (<= 16) keep first-keystroke invalidateDraft O(1)-bounded
            //    without evicting active drafting or recoverable generatedDraft entries!
            val errStarted = CompletableDeferred<Unit>()
            val errRelease = CompletableDeferred<String>()
            val timeoutActions = object : InboxActionsTransport by actions {
                override suspend fun draft(itemId: String, instruction: String): String = when {
                    itemId == "active-1" -> {
                        errStarted.complete(Unit)
                        errRelease.await()
                    }
                    itemId == "ready-1" -> "Recoverable generated draft"
                    else -> throw IllegalStateException("gateway timeout for $itemId")
                }
            }
            val errItems = listOf(
                itemA.copy(id = "active-1", hubId = "active-1"),
                itemA.copy(id = "ready-1", hubId = "ready-1"),
            ) + (1..50).map { i -> itemA.copy(id = "timeout-$i", hubId = "timeout-$i") }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = errItems),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            val timeoutCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { timeoutActions },
            )
            assertTrue(timeoutCoord.draftReplyWithRevision("ready-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 12L))
            withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["ready-1"]?.generatedDraft != null } }
            assertTrue(timeoutCoord.draftReplyWithRevision("active-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 12L))
            withTimeout(3_000L) { errStarted.await() }
            for (i in 1..50) {
                val id = "timeout-$i"
                assertTrue(timeoutCoord.draftReplyWithRevision(id, "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 12L))
                withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId[id]?.let { d -> !d.drafting && d.error != null } == true } }
            }
            val afterErrors = state.value.inboxWorkbench.draftsByItemId
            val errorOnlyCount = afterErrors.values.count { !it.drafting && it.generatedDraft == null && it.error != null }
            assertTrue("Terminal error-only entries must stay bounded <= 16 (was $errorOnlyCount)", errorOnlyCount <= 16)
            assertTrue("Active drafting entry must never be evicted by error pruning", afterErrors["active-1"]?.drafting == true)
            assertEquals("Recoverable generated draft must never be evicted by error pruning", "Recoverable generated draft", afterErrors["ready-1"]?.generatedDraft)
            assertNull("Oldest timeout error should be evicted", afterErrors["timeout-1"])
            assertNotNull("Most recent timeout error should be retained", afterErrors["timeout-50"])
            timeoutCoord.invalidateDraft("active-1", expectedHubGen = 1L)
            assertTrue(errRelease.complete("Cancelled after first keystroke"))
            withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["active-1"] == null } }
            assertTrue("Map remains strictly bounded after first-keystroke invalidation", state.value.inboxWorkbench.draftsByItemId.size <= 17)

            // 8. Lock-free keystroke invalidation, zero silent generated-draft eviction, snapshot-bound
            //    incremental reconciliation, regeneration after invalidation, lazy pre-mount recovery,
            //    and 3-arg legacy replay protection:
            // (a) 40 unsent generated drafts are ALL retained without silent eviction, and dismissFeedback is O(1):
            val fortyItems = (1..40).map { idx -> itemA.copy(id = "gen-$idx", hubId = "gen-$idx") }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = fortyItems),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            val retainCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { instantActions },
            )
            for (idx in 1..40) {
                val id = "gen-$idx"
                assertTrue(retainCoord.draftReplyWithRevision(id, "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 20L))
                val ready = withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId[id]?.generatedDraft != null } }
                val ep = ready.inboxWorkbench.draftsByItemId[id]!!.draftEpoch
                retainCoord.markDraftsAppliedForEpochs(mapOf(id to ep), expectedHubGen = 1L)
            }
            assertEquals("All 40 recoverable unsent drafts must be retained across navigation", 40, state.value.inboxWorkbench.draftsByItemId.size)
            assertNotNull(state.value.inboxWorkbench.draftsByItemId["gen-1"])
            assertNotNull(state.value.inboxWorkbench.draftsByItemId["gen-40"])
            retainCoord.dismissFeedback(expectedHubGen = 1L)
            assertNull(state.value.inboxWorkbench.feedback)

            // (b) Lock-free keystroke invalidation with 1,000 retained drafts WHILE another thread holds hubStorageLock!
            val thousandDrafts = (1..1_000).associate { idx ->
                "big-$idx" to SpatialInboxItemDraftState(
                    drafting = false,
                    generatedDraft = "Retained draft #$idx",
                    draftEpoch = idx.toLong(),
                    baseEditRevision = 0L,
                    workbenchInstanceId = 20L,
                    guardToken = SpatialInboxDraftToken(hubGen = 1L),
                )
            }
            val bigItems = (1..1_000).map { idx -> itemA.copy(id = "big-$idx", hubId = "big-$idx") }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = bigItems),
                inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = thousandDrafts),
            )
            val bigCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { instantActions },
            )
            val lockHeld = CompletableDeferred<Unit>()
            val releaseLock = CompletableDeferred<Unit>()
            val lockStillHeld = AtomicBoolean(false)
            val holderFailure = AtomicReference<Throwable?>(null)
            val lockHolder = Thread {
                try {
                    synchronized(lock) {
                        lockStillHeld.set(true)
                        try {
                            lockHeld.complete(Unit)
                            runBlocking { withTimeout(5_000L) { releaseLock.await() } }
                        } finally {
                            lockStillHeld.set(false)
                        }
                    }
                } catch (t: Throwable) {
                    holderFailure.set(t)
                }
            }
            lockHolder.start()
            withTimeout(3_000L) { lockHeld.await() }
            try {
                val mapRefWhileLocked = state.value.inboxWorkbench.draftsByItemId
                // MUST NOT block on hubStorageLock or copy the 1,000-entry map on main!
                bigCoord.invalidateDraft("big-1", expectedHubGen = 1L)
                assertTrue("invalidateDraft must finish while hubStorageLock is STILL held", lockStillHeld.get())
                assertTrue("invalidateDraft must not copy 1,000-entry map on main", state.value.inboxWorkbench.draftsByItemId === mapRefWhileLocked)
                assertTrue("Wait-free guardToken must be immediately invalidated", mapRefWhileLocked["big-1"]!!.guardToken.isInvalidated())
            } finally {
                releaseLock.complete(Unit)
                lockHolder.join(3_000L)
            }
            assertNull("lockHolder thread must exit cleanly without timeout or failure", holderFailure.get())
            withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["big-1"] == null } }

            // (c) Snapshot-bound incremental reconciliation never misses IO completion even if IO advances before query!
            val snapStartGate = CompletableDeferred<Unit>()
            val snapCompleteGate = CompletableDeferred<String>()
            val snapCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport by actions {
                        override suspend fun draft(itemId: String, instruction: String): String {
                            snapStartGate.complete(Unit)
                            return snapCompleteGate.await()
                        }
                    }
                },
            )
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = listOf(itemA)),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            assertTrue(snapCoord.draftReplyWithRevision("c-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 30L))
            withTimeout(3_000L) { snapStartGate.await() }
            val loadingSnapshot = state.value.inboxWorkbench.draftsByItemId
            snapCompleteGate.complete("Completed draft after loading snapshot")
            val readySnapshot = withTimeout(3_000L) {
                state.first { it.inboxWorkbench.draftsByItemId["c-1"]?.generatedDraft != null }
            }.inboxWorkbench.draftsByItemId
            // Query OLD loadingSnapshot AFTER readySnapshot was already published -> cursor stops at loadingSeq,
            // so querying readySnapshot next STILL returns setOf("c-1")!
            val (loadingSeq, _) = snapCoord.changedDraftIdsForSnapshot(0L, loadingSnapshot, expectedHubGen = 1L)
            val (readySeq, readyDelta) = snapCoord.changedDraftIdsForSnapshot(loadingSeq, readySnapshot, expectedHubGen = 1L)
            assertTrue("readySeq ($readySeq) must advance strictly past loadingSeq ($loadingSeq)", readySeq > loadingSeq)
            assertEquals("Completed draft must never be missed when IO outpaces Compose", setOf("c-1"), readyDelta)

            // (d) Regeneration after invalidation before cleanup commits NEVER resurrects invalidated text on failure!
            val regenFailItems = (1..70).map { i -> itemA.copy(id = "rf-$i", hubId = "rf-$i") }
            val regenFailMap = (1..70).associate { i ->
                "rf-$i" to SpatialInboxItemDraftState(
                    drafting = false,
                    generatedDraft = "Old draft $i",
                    draftEpoch = i.toLong(),
                    baseEditRevision = 0L,
                    workbenchInstanceId = 31L,
                    guardToken = SpatialInboxDraftToken(hubGen = 1L),
                )
            }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = regenFailItems),
                inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = regenFailMap),
            )
            val failRegenCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport by actions {
                        override suspend fun draft(itemId: String, instruction: String): String =
                            throw IllegalStateException("regen failed")
                    }
                },
            )
            // Invalidate rf-1 and immediately start regeneration before async cleanup commits:
            regenFailMap["rf-1"]!!.guardToken.invalidate()
            assertTrue(failRegenCoord.draftReplyWithRevision("rf-1", "", expectedHubGen = 1L, baseEditRevision = 1L, workbenchInstanceId = 31L))
            val afterFailedRegen = withTimeout(3_000L) {
                state.first {
                    val d = it.inboxWorkbench.draftsByItemId["rf-1"]
                    d != null && !d.drafting && d.error != null
                }
            }.inboxWorkbench.draftsByItemId["rf-1"]!!
            assertNull("Invalidated draft text must NEVER survive a failed regeneration", afterFailedRegen.generatedDraft)

            // (e) Pre-mount coordinator-managed draft survives lazy expansion even after >256 unrelated edits!
            val preMountDraft = SpatialInboxItemDraftState(
                drafting = false,
                generatedDraft = "Pre-mount untouched draft",
                draftEpoch = 1L,
                baseEditRevision = 0L,
                workbenchInstanceId = 1L,
                guardToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true),
            )
            val wb2LazyMountSeq = SpatialInboxDraftToken.currentSeq()
            val wb2LazyReplyDrafts = LinkedHashMap<String, String>()
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = mapOf("lazy-1" to preMountDraft),
                appliedEpochs = LinkedHashMap(),
                replyDrafts = wb2LazyReplyDrafts,
                replyEditRevisions = mapOf("other-257" to 257L),
                workbenchInstanceId = 2L,
                editRevisionFloor = 258L,
                candidateItemIds = setOf("lazy-1"),
                mountTokenSeq = wb2LazyMountSeq,
            )
            assertEquals("Untouched pre-mount draft must survive lazy expand after >256 unrelated edits", "Pre-mount untouched draft", wb2LazyReplyDrafts["lazy-1"])

            // (f) 3-arg legacy overload retains high-water appliedEpochs across nonempty intermediate snapshots!
            val legacy3Applied = LinkedHashMap<String, Long>()
            val legacy3Drafts = LinkedHashMap<String, String>()
            val snapA1 = mapOf("a" to SpatialInboxItemDraftState(generatedDraft = "AI A1", draftEpoch = 1L))
            SpatialInboxModel.reconcileGeneratedDrafts(snapA1, legacy3Applied, legacy3Drafts)
            assertEquals("AI A1", legacy3Drafts["a"])
            legacy3Drafts["a"] = "User manual edit A"
            val snapBOnly = mapOf("b" to SpatialInboxItemDraftState(generatedDraft = "AI B1", draftEpoch = 1L))
            SpatialInboxModel.reconcileGeneratedDrafts(snapBOnly, legacy3Applied, legacy3Drafts)
            SpatialInboxModel.reconcileGeneratedDrafts(snapA1, legacy3Applied, legacy3Drafts)
            assertEquals("3-arg legacy overload must never overwrite manual edit after nonempty intermediate snapshot", "User manual edit A", legacy3Drafts["a"])

            // 10. Separate application acknowledgements for A and B register BOTH in readyDraftIds so
            //     regenerating A keeps DraftReady intact for B!
            val sepA = itemA.copy(id = "sep-a", hubId = "sep-a")
            val sepB = itemA.copy(id = "sep-b", hubId = "sep-b")
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = listOf(sepA, sepB)),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            val sepRegStart = AtomicReference<CompletableDeferred<Unit>?>(null)
            val sepRegGate = AtomicReference<CompletableDeferred<String>?>(null)
            val sepCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport by actions {
                        override suspend fun draft(itemId: String, instruction: String): String {
                            val gate = sepRegGate.get()
                            sepRegStart.get()?.complete(Unit)
                            return gate?.await() ?: "Draft for $itemId"
                        }
                    }
                },
            )
            assertTrue(sepCoord.draftReplyWithRevision("sep-a", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 22L))
            val epA = withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["sep-a"]?.generatedDraft != null } }
                .inboxWorkbench.draftsByItemId["sep-a"]!!.draftEpoch
            assertTrue(sepCoord.draftReplyWithRevision("sep-b", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 22L))
            val epB = withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["sep-b"]?.generatedDraft != null } }
                .inboxWorkbench.draftsByItemId["sep-b"]!!.draftEpoch
            assertNull("Both A and B completed while feedback was null", state.value.inboxWorkbench.feedback)
            // Acknowledge A first (publishes DraftReady), then acknowledge B separately:
            sepCoord.markDraftsAppliedForEpochs(mapOf("sep-a" to epA), expectedHubGen = 1L)
            assertEquals(SpatialInboxNoticeKind.DraftReady, state.value.inboxWorkbench.feedback?.noticeKind)
            sepCoord.markDraftsAppliedForEpochs(mapOf("sep-b" to epB), expectedHubGen = 1L)
            // Regenerate ONLY A -> DraftReady MUST remain because B is still ready!
            val holdRegA = CompletableDeferred<Unit>()
            val releaseRegA = CompletableDeferred<String>()
            sepRegStart.set(holdRegA)
            sepRegGate.set(releaseRegA)
            assertTrue(sepCoord.draftReplyWithRevision("sep-a", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 22L))
            withTimeout(3_000L) { holdRegA.await() }
            assertEquals(
                "Regenerating A must keep DraftReady while separately acknowledged B remains ready",
                SpatialInboxNoticeKind.DraftReady,
                state.value.inboxWorkbench.feedback?.noticeKind,
            )
            val regAJob = sepCoord.activeDraftJobForTest("sep-a")
            assertTrue(releaseRegA.complete("Regenerated A"))
            withTimeout(3_000L) {
                regAJob?.join()
                state.first { it.inboxWorkbench.draftsByItemId["sep-a"]?.generatedDraft == "Regenerated A" }
            }
        } finally {
            synchronized(lock) { coord.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun coordinatorTokenReuseCopyBridgesAndBoundedDeltasHold(): Unit = runBlocking {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val itemA = InboxItemSummary(
            id = "c-1",
            hubId = "c-1",
            title = "Deploy",
            preview = "Ready?",
            source = "mail",
            sender = "Alice",
            mailReplyTarget = MailReplyTarget(uid = 10L, version = "v1"),
        )
        val state = MutableStateFlow(SpatialUiState(hubParity = HubParitySnapshot(inboxItems = listOf(itemA))))
        val actions = object : InboxActionsTransport {
            override suspend fun collectNow() = Unit
            override suspend fun context(itemId: String): InboxItemContext = InboxItemContext("")
            override suspend fun draft(itemId: String, instruction: String): String = "Draft for $itemId"
            override suspend fun createTaskFromInbox(request: InboxCreateTaskRequest, manager: String?): InboxCreatedTask =
                InboxCreatedTask(id = "t-1", title = request.title)
            override suspend fun listPersonalTodoSections(manager: String?): List<String> = emptyList()
            override suspend fun createPersonalTodoFromInbox(request: InboxPersonalTodoRequest, manager: String?): InboxPersonalTodoCreated? = null
        }
        val instantActions = actions
        try {
            // (a) Completion reuses the exact request token (preserving original tokenSeq < WB2 mountTokenSeq
            //     for an in-flight WB1 request that completes after WB2 mount + 257 edits!).
            val wb1Start = CompletableDeferred<Unit>()
            val wb1Gate = CompletableDeferred<String>()
            val tokenReuseCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport by actions {
                        override suspend fun draft(itemId: String, instruction: String): String {
                            wb1Start.complete(Unit)
                            return wb1Gate.await()
                        }
                    }
                },
            )
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = listOf(itemA)),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            assertTrue(tokenReuseCoord.draftReplyWithRevision("c-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 1L))
            withTimeout(3_000L) { wb1Start.await() }
            val loadingToken = state.value.inboxWorkbench.draftsByItemId["c-1"]!!.guardToken
            val mountSeqAfterWb1Start = SpatialInboxDraftToken.currentSeq()
            assertTrue(wb1Gate.complete("WB1 in-flight completes after WB2 mount"))
            val completedEntry = withTimeout(3_000L) {
                state.first { it.inboxWorkbench.draftsByItemId["c-1"]?.generatedDraft != null }
            }.inboxWorkbench.draftsByItemId["c-1"]!!
            assertTrue("Terminal publication must reuse exact request token", completedEntry.guardToken === loadingToken)
            assertTrue("Original pre-mount tokenSeq must survive completion", completedEntry.guardToken.tokenSeq < mountSeqAfterWb1Start)
            val lazyWb2Drafts = LinkedHashMap<String, String>()
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = mapOf("c-1" to completedEntry),
                appliedEpochs = null,
                replyDrafts = lazyWb2Drafts,
                replyEditRevisions = mapOf("other-257" to 257L),
                workbenchInstanceId = 2L,
                editRevisionFloor = 258L,
                candidateItemIds = setOf("c-1"),
                mountTokenSeq = mountSeqAfterWb1Start,
            )
            assertEquals("In-flight WB1 request completing after WB2 mount + 257 edits must apply", "WB1 in-flight completes after WB2 mount", lazyWb2Drafts["c-1"])

            // (b) Large-map clearGeneratedDraft & clearGeneratedDraftsForEpochs enforce hub-generation fence BEFORE invalidating!
            val hub2Gen = AtomicLong(2L)
            val hub2Map = (1..70).associate { idx ->
                "h2-$idx" to SpatialInboxItemDraftState(
                    drafting = false,
                    generatedDraft = "Hub 2 draft $idx",
                    draftEpoch = idx.toLong(),
                    baseEditRevision = 0L,
                    workbenchInstanceId = 50L,
                    guardToken = SpatialInboxDraftToken(hubGen = 2L),
                )
            }
            state.value = state.value.copy(
                inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = hub2Map),
            )
            val hub2Coord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { hub2Gen.get() },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { instantActions },
            )
            hub2Coord.clearGeneratedDraft("h2-1", expectedHubGen = 1L)
            hub2Coord.clearGeneratedDraftsForEpochs(mapOf("h2-2" to 2L), expectedHubGen = 1L)
            assertFalse("Stale Hub 1 clearGeneratedDraft must NOT invalidate Hub 2 token", hub2Map["h2-1"]!!.guardToken.isInvalidated())
            assertFalse("Stale Hub 1 clearGeneratedDraftsForEpochs must NOT invalidate Hub 2 token", hub2Map["h2-2"]!!.guardToken.isInvalidated())
            // Stale Hub 1 invalidateDraft against an untagged (hubGen = 0L) Hub 2 draft must ALSO be fenced!
            val untaggedHub2Draft = SpatialInboxItemDraftState(
                drafting = false,
                generatedDraft = "Hub 2 untagged legacy draft",
                draftEpoch = 1L,
                guardToken = SpatialInboxDraftToken(hubGen = 0L),
            )
            state.value = state.value.copy(
                inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = mapOf("h2-untagged" to untaggedHub2Draft)),
            )
            hub2Coord.invalidateDraft("h2-untagged", expectedHubGen = 1L)
            assertFalse("Stale Hub 1 invalidateDraft must NOT invalidate untagged Hub 2 token", untaggedHub2Draft.guardToken.isInvalidated())

            // (c) Superseding regeneration B with C while B is loading -> C fails -> untouched cached draft A survives!
            val supBStart = CompletableDeferred<Unit>()
            val supBGate = CompletableDeferred<String>()
            val callCounter = AtomicInteger(0)
            val supCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport by actions {
                        override suspend fun draft(itemId: String, instruction: String): String = when (callCounter.incrementAndGet()) {
                            1 -> "Untouched cached draft A"
                            2 -> {
                                supBStart.complete(Unit)
                                supBGate.await()
                            }
                            else -> throw IllegalStateException("C failed")
                        }
                    }
                },
            )
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = listOf(itemA)),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            assertTrue(supCoord.draftReplyWithRevision("c-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 60L))
            withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["c-1"]?.generatedDraft == "Untouched cached draft A" } }
            assertTrue(supCoord.draftReplyWithRevision("c-1", "regen B", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 60L))
            withTimeout(3_000L) { supBStart.await() }
            assertTrue(supCoord.draftReplyWithRevision("c-1", "regen C", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 60L))
            val afterCFail = withTimeout(3_000L) {
                state.first {
                    val d = it.inboxWorkbench.draftsByItemId["c-1"]
                    d != null && !d.drafting && d.error != null
                }
            }.inboxWorkbench.draftsByItemId["c-1"]!!
            assertEquals("Superseding regen B with failing C must preserve untouched cached draft A", "Untouched cached draft A", afterCFail.generatedDraft)
            assertFalse("Preserved draft A token must NOT be user-invalidated", afterCFail.guardToken.isInvalidated())

            // (d) 3-arg legacy overload never regresses appliedEpochs when invalidated epoch 1 arrives after epoch 2!
            val nonRegressApplied = LinkedHashMap<String, Long>()
            val nonRegressDrafts = LinkedHashMap<String, String>()
            val epoch2Snap = mapOf("a" to SpatialInboxItemDraftState(generatedDraft = "AI Epoch 2", draftEpoch = 2L))
            SpatialInboxModel.reconcileGeneratedDrafts(epoch2Snap, nonRegressApplied, nonRegressDrafts)
            assertEquals("AI Epoch 2", nonRegressDrafts["a"])
            nonRegressDrafts["a"] = "Manual edit after epoch 2"
            val invalidatedEpoch1 = SpatialInboxItemDraftState(generatedDraft = "Old Epoch 1", draftEpoch = 1L).also {
                it.guardToken.invalidate()
            }
            SpatialInboxModel.reconcileGeneratedDrafts(mapOf("a" to invalidatedEpoch1), nonRegressApplied, nonRegressDrafts)
            assertEquals("Invalidated older epoch must NOT lower appliedEpochs high-water mark", 2L, nonRegressApplied["a"])
            SpatialInboxModel.reconcileGeneratedDrafts(epoch2Snap, nonRegressApplied, nonRegressDrafts)
            assertEquals("Replaying epoch 2 must NOT overwrite manual edit", "Manual edit after epoch 2", nonRegressDrafts["a"])

            // (e) Both source-level Kotlin `.copy(...)` AND legacy JVM `copy` bridges rotate guards at
            //     genuine request/failure boundaries while preserving same-attempt copies!
            val srcInvalidatedSettled = SpatialInboxItemDraftState(drafting = false, generatedDraft = "Old", draftEpoch = 1L).also {
                it.guardToken.invalidate()
            }
            val srcRestarted = srcInvalidatedSettled.copy(drafting = true)
            assertFalse("Source copy(drafting = true) must rotate invalidated guardToken", srcRestarted.guardToken.isInvalidated())
            srcRestarted.guardToken.invalidate()
            val srcCompletedInvalidated = srcRestarted.copy(drafting = false, generatedDraft = "Late", draftEpoch = 2L)
            assertTrue("Source copy completing invalidated in-flight attempt must preserve invalidation", srcCompletedInvalidated.guardToken.isInvalidated())
            val srcDirectFreshEpoch = srcInvalidatedSettled.copy(drafting = false, generatedDraft = "Fresh", draftEpoch = 2L)
            assertFalse("Source direct completion with fresh epoch must rotate invalidated guardToken", srcDirectFreshEpoch.guardToken.isInvalidated())
            val srcSuppressedThread = SpatialInboxThreadState(replyError = "Fail 1", failedReplyText = "Msg A").also {
                it.failedReplyRestoreGate.suppress()
            }
            val srcMsgReload = srcSuppressedThread.copy(messages = listOf(persona.spacepro.state.InboxThreadMessage(id = "m-1", sender = "Alice", text = "Hi")))
            assertTrue("Source thread copy reloading messages must preserve suppressed gate", srcMsgReload.failedReplyRestoreGate.isSuppressed())
            val srcNewFail = srcSuppressedThread.copy(replyError = "Fail 2", failedReplyText = "Msg B")
            assertFalse("Source thread copy with new failure must rotate suppressed gate", srcNewFail.failedReplyRestoreGate.isSuppressed())
            val srcAdvancedEpoch = srcSuppressedThread.copy(replyFailEpoch = srcSuppressedThread.replyFailEpoch + 1L)
            assertFalse("Explicitly advancing replyFailEpoch must rotate suppressed gate (R14 P2 #1)", srcAdvancedEpoch.failedReplyRestoreGate.isSuppressed())

            // Round 14 P1 #2: Kotlin & JVM copies retain cached-epoch settlement across regeneration loading/failure!
            val restoredInWb2 = SpatialInboxItemDraftState(
                drafting = false,
                generatedDraft = "Restored WB1 text",
                draftEpoch = 1L,
                baseEditRevision = 0L,
                workbenchInstanceId = 1L,
            )
            val wb2CopyReplies = LinkedHashMap<String, String>()
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = mapOf("c-copy" to restoredInWb2),
                appliedEpochs = null,
                replyDrafts = wb2CopyReplies,
                workbenchInstanceId = 2L,
            )
            assertEquals("Restored WB1 text", wb2CopyReplies["c-copy"])
            val copyRegenLoading = restoredInWb2.copy(drafting = true)
            val copyRegenFailed = copyRegenLoading.copy(drafting = false, error = "timeout")
            var copySkipped = false
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = mapOf("c-copy" to copyRegenFailed),
                appliedEpochs = null,
                replyDrafts = wb2CopyReplies,
                workbenchInstanceId = 2L,
                onDraftsSkipped = { copySkipped = true },
            )
            assertFalse("Kotlin copy regen failure must inherit WB2 settlement and NOT discard restored draft", copySkipped)
            assertEquals("Restored WB1 text", wb2CopyReplies["c-copy"])

            // Round 14 P1 #4: Successful regeneration returning identical text MUST STILL fire onDraftsApplied!
            val identicalReplies = LinkedHashMap<String, String>().apply { put("ident-1", "Same text") }
            var identicalAppliedEpoch: Long? = null
            val identicalEpoch2 = SpatialInboxItemDraftState(
                drafting = false,
                generatedDraft = "Same text",
                draftEpoch = 2L,
                baseEditRevision = 0L,
                workbenchInstanceId = 80L,
                guardToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true),
            )
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = mapOf("ident-1" to identicalEpoch2),
                appliedEpochs = null,
                replyDrafts = identicalReplies,
                workbenchInstanceId = 80L,
                onDraftsApplied = { batch -> identicalAppliedEpoch = batch["ident-1"] },
            )
            assertEquals("Identical-text regeneration must still invoke onDraftsApplied for DraftReady", 2L, identicalAppliedEpoch)

            val legacyDraftCopy = SpatialInboxItemDraftState::class.java.getDeclaredMethod(
                "copy",
                Boolean::class.javaPrimitiveType,
                String::class.java,
                Long::class.javaPrimitiveType,
                String::class.java,
            )
            val invalidatedSettled = SpatialInboxItemDraftState(drafting = false, generatedDraft = "Old", draftEpoch = 1L).also {
                it.guardToken.invalidate()
            }
            val restartedViaLegacy = legacyDraftCopy.invoke(invalidatedSettled, true, "Old", 1L, null) as SpatialInboxItemDraftState
            assertFalse("Legacy copy(drafting = true) must rotate invalidated guardToken", restartedViaLegacy.guardToken.isInvalidated())
            restartedViaLegacy.guardToken.invalidate()
            val completedInvalidatedAttempt = legacyDraftCopy.invoke(restartedViaLegacy, false, "Late", 2L, null) as SpatialInboxItemDraftState
            assertTrue("Legacy copy completing an invalidated in-flight attempt must preserve invalidation", completedInvalidatedAttempt.guardToken.isInvalidated())
            val directFreshEpoch = legacyDraftCopy.invoke(invalidatedSettled, false, "Fresh", 2L, null) as SpatialInboxItemDraftState
            assertFalse("Legacy direct completion with fresh epoch must rotate invalidated guardToken", directFreshEpoch.guardToken.isInvalidated())

            val legacyThreadCopy = SpatialInboxThreadState::class.java.getDeclaredMethod(
                "copy",
                List::class.java,
                Boolean::class.javaPrimitiveType,
                Boolean::class.javaPrimitiveType,
                String::class.java,
                String::class.java,
                String::class.java,
                MailReplyTarget::class.java,
            )
            val suppressedThread = SpatialInboxThreadState(replyError = "Fail 1", failedReplyText = "Msg A").also {
                it.failedReplyRestoreGate.suppress()
            }
            val messageReloadCopy = legacyThreadCopy.invoke(
                suppressedThread,
                listOf(persona.spacepro.state.InboxThreadMessage(id = "m-1", sender = "Alice", text = "Hi")),
                false,
                false,
                null,
                "Fail 1",
                "Msg A",
                null,
            ) as SpatialInboxThreadState
            assertTrue("Legacy thread copy reloading messages must preserve suppressed failure gate", messageReloadCopy.failedReplyRestoreGate.isSuppressed())
            val newFailureCopy = legacyThreadCopy.invoke(
                suppressedThread,
                emptyList<persona.spacepro.state.InboxThreadMessage>(),
                false,
                false,
                null,
                "Fail 2",
                "Msg B",
                null,
            ) as SpatialInboxThreadState
            assertFalse("Legacy thread copy with new failure must rotate suppressed failure gate", newFailureCopy.failedReplyRestoreGate.isSuppressed())

            // (f) SpatialInboxWorkbenchState compares draftsSnapshotId in O(1) without touching draftsByItemId.equals,
            //     standard Map equality/hashCode contract holds, and separate coordinators never collide!
            val failOnEqualsMap = object : Map<String, SpatialInboxItemDraftState> by emptyMap() {
                override fun equals(other: Any?): Boolean = throw AssertionError("SpatialInboxWorkbenchState must compare draftsSnapshotId in O(1), not traverse draftsByItemId")
            }
            val wbSnap10 = SpatialInboxWorkbenchState(draftsByItemId = failOnEqualsMap, draftsSnapshotId = 10L)
            val wbSnap11 = SpatialInboxWorkbenchState(draftsByItemId = failOnEqualsMap, draftsSnapshotId = 11L)
            assertFalse(wbSnap10 == wbSnap11)
            assertTrue(wbSnap10 == SpatialInboxWorkbenchState(draftsByItemId = failOnEqualsMap, draftsSnapshotId = 10L))
            val deltaErrItems = (1..20).map { i -> itemA.copy(id = "de-$i", hubId = "de-$i") }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = deltaErrItems),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            val deltaErrCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport by actions {
                        override suspend fun draft(itemId: String, instruction: String): String =
                            throw IllegalStateException("timeout $itemId")
                    }
                },
            )
            var cursor = 0L
            val allDeltaIds = LinkedHashSet<String>()
            for (i in 1..20) {
                val id = "de-$i"
                assertTrue(deltaErrCoord.draftReplyWithRevision(id, "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 71L))
                val snap = withTimeout(3_000L) {
                    state.first { it.inboxWorkbench.draftsByItemId[id]?.let { d -> !d.drafting && d.error != null } == true }
                }.inboxWorkbench.draftsByItemId
                val (nextCursor, delta) = deltaErrCoord.changedDraftIdsForSnapshot(cursor, snap, expectedHubGen = 1L)
                if (i > 16 && delta != null) {
                    allDeltaIds += delta
                }
                cursor = nextCursor
            }
            assertTrue("Evicted timeout entry de-1 must appear in snapshot deltas when pruned", "de-1" in allDeltaIds)

            // (g) Round 13 P1 #2: WB2 restores WB1's draft A, requests regen B, B fails ->
            //     A stays settled & intact in WB2 (NEVER discarded!) AND WB3 remount still restores A!
            val failAfterRestoreCall = AtomicInteger(0)
            val failAfterRestoreCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport by actions {
                        override suspend fun draft(itemId: String, instruction: String): String =
                            if (failAfterRestoreCall.incrementAndGet() == 1) "WB1 restored draft A"
                            else throw IllegalStateException("WB2 regen B failed")
                    }
                },
            )
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = listOf(itemA)),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            assertTrue(failAfterRestoreCoord.draftReplyWithRevision("c-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 101L))
            val wb1Ready = withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["c-1"]?.generatedDraft == "WB1 restored draft A" } }
            val wb2Replies = LinkedHashMap<String, String>()
            var wb2Skipped = false
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = wb1Ready.inboxWorkbench.draftsByItemId,
                appliedEpochs = null,
                replyDrafts = wb2Replies,
                workbenchInstanceId = 102L,
                onDraftsSkipped = { wb2Skipped = true },
            )
            assertEquals("WB1 restored draft A", wb2Replies["c-1"])
            assertFalse(wb2Skipped)
            // WB2 requests regen B -> B fails!
            assertTrue(failAfterRestoreCoord.draftReplyWithRevision("c-1", "regen", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 102L))
            val afterWb2Fail = withTimeout(3_000L) {
                state.first {
                    val d = it.inboxWorkbench.draftsByItemId["c-1"]
                    d != null && !d.drafting && d.error != null
                }
            }
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = afterWb2Fail.inboxWorkbench.draftsByItemId,
                appliedEpochs = null,
                replyDrafts = wb2Replies,
                workbenchInstanceId = 102L,
                onDraftsSkipped = { wb2Skipped = true },
            )
            assertFalse("Failed regen B in WB2 MUST NOT skip/discard restored WB1 draft A", wb2Skipped)
            assertEquals("WB1 restored draft A", wb2Replies["c-1"])
            assertEquals("WB1 restored draft A", afterWb2Fail.inboxWorkbench.draftsByItemId["c-1"]?.generatedDraft)
            // WB3 remount still recovers untouched A cleanly:
            val wb3Replies = LinkedHashMap<String, String>()
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = afterWb2Fail.inboxWorkbench.draftsByItemId,
                appliedEpochs = null,
                replyDrafts = wb3Replies,
                workbenchInstanceId = 103L,
            )
            assertEquals("WB3 remount must still recover untouched draft A", "WB1 restored draft A", wb3Replies["c-1"])

            // (h) Round 13 P1 #9: clearLocked swaps registries in O(1) and retires old tokens/jobs off main!
            val clearStart = CompletableDeferred<Unit>()
            val clearGate = CompletableDeferred<String>()
            val clearCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport by actions {
                        override suspend fun draft(itemId: String, instruction: String): String {
                            clearStart.complete(Unit)
                            return clearGate.await()
                        }
                    }
                },
            )
            assertTrue(clearCoord.draftReplyWithRevision("c-1", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 104L))
            withTimeout(3_000L) { clearStart.await() }
            val oldToken = state.value.inboxWorkbench.draftsByItemId["c-1"]!!.guardToken
            val oldJob = clearCoord.activeDraftJobForTest("c-1")
            synchronized(lock) { clearCoord.clearLocked() }
            assertNull("Active job map must be swapped immediately under lock", clearCoord.activeDraftJobForTest("c-1"))
            withTimeout(3_000L) { oldJob?.join() }
            assertTrue("Old token must be retired off main", oldToken.isInvalidated())

            // (i) Round 15 P1 #9 & #7/#8: Exact 64 vs 65 delta accumulation boundary WITHIN retained history
            //     (only 2–3 snapshot steps << 128!) with a NONEMPTY final snapshot, plus hub-gen-fenced
            //     deferred large-batch discard when expectedHubGen == null!
            val overflowHubGen = AtomicLong(1L)
            val overflowItems = (1..70).map { i -> itemA.copy(id = "ov-$i", hubId = "ov-$i") }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = overflowItems),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            val overflowCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { overflowHubGen.get() },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { instantActions },
            )
            for (i in 1..70) {
                val id = "ov-$i"
                assertTrue(overflowCoord.draftReplyWithRevision(id, "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 105L))
                withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId[id]?.generatedDraft != null } }
            }
            val snapBeforeBatches = overflowCoord.changedDraftIdsForSnapshot(
                afterSeq = 0L,
                snapshot = state.value.inboxWorkbench.draftsByItemId,
                expectedHubGen = 1L,
            ).first
            // Step 1: discard 32 items (ov-1..ov-32) -> 38 remain (nonempty!)
            val batch32a = (1..32).associate { "ov-$it" to state.value.inboxWorkbench.draftsByItemId["ov-$it"]!!.draftEpoch }
            overflowCoord.clearGeneratedDraftsForEpochs(batch32a, expectedHubGen = 1L)
            withTimeout(3_000L) { state.first { "ov-32" !in it.inboxWorkbench.draftsByItemId } }
            // Step 2: discard 32 more items (ov-33..ov-64) -> 6 remain (nonempty!), total 64 distinct IDs in <= 2 steps!
            val batch32b = (33..64).associate { "ov-$it" to state.value.inboxWorkbench.draftsByItemId["ov-$it"]!!.draftEpoch }
            overflowCoord.clearGeneratedDraftsForEpochs(batch32b, expectedHubGen = 1L)
            withTimeout(3_000L) { state.first { "ov-64" !in it.inboxWorkbench.draftsByItemId } }
            val (_, delta64) = overflowCoord.changedDraftIdsForSnapshot(
                afterSeq = snapBeforeBatches,
                snapshot = state.value.inboxWorkbench.draftsByItemId,
                expectedHubGen = 1L,
            )
            assertNotNull("Exactly 64 distinct changed IDs within retained history must return non-null delta", delta64)
            assertEquals(64, delta64!!.size)
            // Step 3: discard 1 more item (ov-65) -> 5 remain (STILL nonempty!), 65 distinct IDs in <= 3 steps << 128!
            overflowCoord.clearGeneratedDraftForEpoch("ov-65", expectedHubGen = 1L, expectedDraftEpoch = state.value.inboxWorkbench.draftsByItemId["ov-65"]!!.draftEpoch)
            withTimeout(3_000L) { state.first { "ov-65" !in it.inboxWorkbench.draftsByItemId } }
            assertTrue("Final snapshot must remain nonempty so accumulation cap is exercised", state.value.inboxWorkbench.draftsByItemId.isNotEmpty())
            val (_, delta65) = overflowCoord.changedDraftIdsForSnapshot(
                afterSeq = snapBeforeBatches,
                snapshot = state.value.inboxWorkbench.draftsByItemId,
                expectedHubGen = 1L,
            )
            assertNull("65th distinct changed ID within retained history must trigger accumulation overflow sentinel", delta65)

            // Deferred large-batch discard (>64) with default expectedHubGen = null captures Hub 1 & its
            // snapshot on the caller thread and NEVER invalidates Hub 2 drafts if hub switches before the worker runs!
            // Hold the reentrant lock on the test thread so the worker CANNOT pass its hubGen check until Hub 2 is live!
            val hub1Bulk = (1..70).associate { i ->
                "hb-$i" to SpatialInboxItemDraftState(
                    drafting = false,
                    generatedDraft = "Hub1 $i",
                    draftEpoch = 1L,
                    guardToken = SpatialInboxDraftToken(hubGen = 1L),
                )
            }
            val hub2Bulk = (1..70).associate { i ->
                "hb-$i" to SpatialInboxItemDraftState(
                    drafting = false,
                    generatedDraft = "Hub2 $i",
                    draftEpoch = 1L,
                    guardToken = SpatialInboxDraftToken(hubGen = 2L),
                )
            }
            val batch70NullGen = (1..70).associate { "hb-$it" to 1L }
            val crossHubWorkerJob: kotlinx.coroutines.Job?
            synchronized(lock) {
                overflowHubGen.set(1L)
                state.value = state.value.copy(inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = hub1Bulk))
                overflowCoord.clearGeneratedDraftsForEpochs(batch70NullGen)
                crossHubWorkerJob = overflowCoord.lastOffMainBatchJobForTest
                // Switch to Hub 2 BEFORE releasing lock so the worker observes Hub 2 deterministically!
                overflowHubGen.set(2L)
                state.value = state.value.copy(inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = hub2Bulk))
            }
            assertNotNull("Large batch >64 must dispatch an off-main worker job", crossHubWorkerJob)
            withTimeout(3_000L) { crossHubWorkerJob!!.join() }
            assertFalse("Deferred Hub 1 large batch (null gen) must never invalidate Hub 2 token", hub2Bulk["hb-1"]!!.guardToken.isInvalidated())
            assertEquals("All 70 Hub 2 drafts must remain intact after stale Hub 1 batch", 70, state.value.inboxWorkbench.draftsByItemId.size)
            // Positive control (same generation Hub 2): default null-gen large batch MUST clear all 70 Hub 2 entries!
            overflowCoord.clearGeneratedDraftsForEpochs(batch70NullGen)
            val sameHubWorkerJob = overflowCoord.lastOffMainBatchJobForTest
            assertNotNull(sameHubWorkerJob)
            withTimeout(3_000L) {
                sameHubWorkerJob!!.join()
                state.first { it.inboxWorkbench.draftsByItemId.isEmpty() }
            }

            // Round 17 P1 #14: Force the EXACT interleaving where deferred >64 batch discard captures the
            // pre-regen `origToken` snapshot BEFORE regen runs, then synchronous inline regen (64-entry map)
            // publishes a fresh loading token carrying epoch 1's cached text BEFORE the worker expands!
            overflowHubGen.set(1L)
            val regenDiscardItems = (1..64).map { i -> itemA.copy(id = "rd-$i", hubId = "rd-$i") }
            val origRd1Token = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true)
            val regenDiscardMap = (1..64).associate { i ->
                "rd-$i" to SpatialInboxItemDraftState(
                    drafting = false,
                    generatedDraft = "Discarded cached $i",
                    draftEpoch = i.toLong(),
                    baseEditRevision = 0L,
                    workbenchInstanceId = 110L,
                    guardToken = if (i == 1) origRd1Token else SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true),
                )
            }
            val rdRegenStarted = CompletableDeferred<Unit>()
            val rdRegenFailGate = CompletableDeferred<String>()
            val rdCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { overflowHubGen.get() },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport by actions {
                        override suspend fun draft(itemId: String, instruction: String): String {
                            rdRegenStarted.complete(Unit)
                            return rdRegenFailGate.await()
                        }
                    }
                },
            )
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = regenDiscardItems),
                inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = regenDiscardMap),
            )
            // 65 entries (>64) triggers off-main worker while 64-entry map keeps draftReplyWithRevision loading inline!
            val rdBatch65 = regenDiscardMap.mapValues { it.value.draftEpoch } + ("rd-extra" to 99L)
            val rdWorkerJob: kotlinx.coroutines.Job?
            synchronized(lock) {
                rdCoord.clearGeneratedDraftsForEpochs(rdBatch65, expectedHubGen = 1L)
                rdWorkerJob = rdCoord.lastOffMainBatchJobForTest
                // Synchronously publish replacement loading entry carrying epoch 1's cached text under a FRESH token!
                assertTrue(rdCoord.draftReplyWithRevision("rd-1", "regen", expectedHubGen = 1L, baseEditRevision = 1L, workbenchInstanceId = 110L))
                val loadingRd1 = state.value.inboxWorkbench.draftsByItemId["rd-1"]!!
                assertTrue("Loading entry must be published inline before worker runs", loadingRd1.drafting)
                assertEquals("Fresh loading token must still carry original cached text before discard runs", "Discarded cached 1", loadingRd1.generatedDraft)
                assertEquals(1L, loadingRd1.draftEpoch)
                assertTrue("Loading must have replaced origRd1Token with a fresh token", loadingRd1.guardToken !== origRd1Token)
                assertFalse("Fresh token must not be invalidated", loadingRd1.guardToken.isInvalidated())
            }
            withTimeout(3_000L) {
                rdRegenStarted.await()
                rdWorkerJob!!.join()
                state.first {
                    val d = it.inboxWorkbench.draftsByItemId["rd-1"]
                    d != null && d.drafting && d.generatedDraft == null
                }
            }
            // Now let regeneration fail -> discarded cached text MUST NOT resurrect!
            rdRegenFailGate.completeExceptionally(IllegalStateException("regen failed"))
            val afterRdFail = withTimeout(3_000L) {
                state.first {
                    val d = it.inboxWorkbench.draftsByItemId["rd-1"]
                    d != null && !d.drafting && d.error != null
                }
            }.inboxWorkbench.draftsByItemId["rd-1"]!!
            assertNull("Discarded cached text transferred to replacement loading token must NOT survive failed regen", afterRdFail.generatedDraft)

            // Round 18 P1 #11: Direct deterministic verification of cleanup batch coalescing preserving BOTH
            // epoch 2 AND delayed epoch 1 when submitted in `[epoch 2, epoch 1]` order (plus drain proof)!
            val coalescedBoth = rdCoord.coalesceCleanupBatch(
                batch = listOf(
                    SpatialInboxCoordinator.PendingOffMainCleanup(
                        itemId = "co-1",
                        expectedHubGen = 1L,
                        expectedEpoch = 2L,
                        targetToken = null,
                        cancelDrafting = false,
                        keepTombstone = false,
                    ),
                    SpatialInboxCoordinator.PendingOffMainCleanup(
                        itemId = "co-1",
                        expectedHubGen = 1L,
                        expectedEpoch = 1L,
                        targetToken = null,
                        cancelDrafting = false,
                        keepTombstone = false,
                    ),
                ),
                snapshotGen = 1L,
            )
            assertEquals("Coalesced cleanup must retain BOTH epoch 2 and delayed epoch 1", setOf(1L, 2L), coalescedBoth["co-1"]?.expectedEpochs)
            val coalItems = (1..66).map { i -> itemA.copy(id = "co-$i", hubId = "co-$i") }
            val coalMap = (1..66).associate { i ->
                "co-$i" to SpatialInboxItemDraftState(
                    drafting = true,
                    generatedDraft = "Cached epoch 2 text",
                    draftEpoch = 2L,
                    guardToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true),
                )
            }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = coalItems),
                inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = coalMap),
            )
            rdCoord.clearGeneratedDraftForEpoch("co-1", expectedHubGen = 1L, expectedDraftEpoch = 2L)
            withTimeout(3_000L) {
                state.first {
                    val d = it.inboxWorkbench.draftsByItemId["co-1"]
                    d != null && d.drafting && d.generatedDraft == null
                }
            }

            // (j) Unified contract invariants:
            //     1. Non-coordinator token (`coordinatorManaged = false`) fails closed after edit-revision eviction.
            //     2. Rejected terminal draft invalidates `guardToken`, blocking WB3 resurrection even with no-op discard.
            //     3. WB0 -> WB1 -> WB2 untouched replacement survives >256 other restored drafts (`untouchedRestoredDraftIds`
            //        is strictly tied to `replyDrafts` and never independently evicted), while editing rejects late replacement.
            //     4. Coalesced cleanup deduplicates identical `SpatialInboxDraftToken` references by object identity while
            //        retaining distinct token instances, and drains a 100-item discard batch cleanly across 32-item chunks.
            //     5. Large `markDraftsAppliedForEpochs` (>64) executes in bounded chunks off main and announces DraftReady.
            //     6. Default-gen `invalidateDraft(itemId)` coherently fences tokens against `currentGenLocked()`.
            val customHubTaggedReplies = LinkedHashMap<String, String>().apply { put("ct-1", "User manual edit") }
            val rejectedCustomSnap = SpatialInboxItemDraftState(
                drafting = false,
                generatedDraft = "Custom hub-tagged stale overwrite",
                draftEpoch = 1L,
                baseEditRevision = 0L,
                workbenchInstanceId = 106L,
                guardToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = false),
            )
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = mapOf("ct-1" to rejectedCustomSnap),
                appliedEpochs = null,
                replyDrafts = customHubTaggedReplies,
                replyEditRevisions = (1..256).associate { "u-$it" to (it + 1L) },
                workbenchInstanceId = 106L,
                editRevisionFloor = 2L,
            )
            assertEquals("Non-coordinator token must NOT bypass manual edit after eviction", "User manual edit", customHubTaggedReplies["ct-1"])
            assertTrue("Rejected terminal snapshot must invalidate its guardToken", rejectedCustomSnap.guardToken.isInvalidated())
            val wb3AfterRejectReplies = LinkedHashMap<String, String>()
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = mapOf("ct-1" to rejectedCustomSnap),
                appliedEpochs = null,
                replyDrafts = wb3AfterRejectReplies,
                workbenchInstanceId = 107L,
            )
            assertNull("Invalidated rejected snapshot must NOT resurrect on WB3 remount", wb3AfterRejectReplies["ct-1"])

            // WB0 -> WB1 -> WB2 untouched replacement survives 300 other restored drafts without eviction!
            val untouchedRestored = HashSet<String>()
            val chainReplies = LinkedHashMap<String, String>()
            val wb0RestoredMap = LinkedHashMap<String, SpatialInboxItemDraftState>().apply {
                put(
                    "chain-0",
                    SpatialInboxItemDraftState(
                        drafting = false,
                        generatedDraft = "WB0 restored A",
                        draftEpoch = 1L,
                        baseEditRevision = 0L,
                        workbenchInstanceId = 400L,
                        guardToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true),
                    ),
                )
                for (i in 1..300) {
                    put(
                        "chain-$i",
                        SpatialInboxItemDraftState(
                            drafting = false,
                            generatedDraft = "Other restored $i",
                            draftEpoch = 1L,
                            baseEditRevision = 0L,
                            workbenchInstanceId = 400L,
                            guardToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true),
                        ),
                    )
                }
            }
            val wb1ReplacementToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true)
            val wb2ChainMountSeq = SpatialInboxDraftToken.currentSeq()
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = wb0RestoredMap,
                appliedEpochs = null,
                replyDrafts = chainReplies,
                untouchedRestoredDraftIds = untouchedRestored,
                workbenchInstanceId = 402L,
                mountTokenSeq = wb2ChainMountSeq,
            )
            assertEquals("WB0 restored A", chainReplies["chain-0"])
            assertTrue("Restored provenance for chain-0 must NOT be evicted after 300 other restores", "chain-0" in untouchedRestored)
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = mapOf(
                    "chain-0" to SpatialInboxItemDraftState(
                        drafting = false,
                        generatedDraft = "WB1 untouched replacement B",
                        draftEpoch = 2L,
                        baseEditRevision = 0L,
                        workbenchInstanceId = 401L,
                        guardToken = wb1ReplacementToken,
                    ),
                ),
                appliedEpochs = null,
                replyDrafts = chainReplies,
                untouchedRestoredDraftIds = untouchedRestored,
                workbenchInstanceId = 402L,
                mountTokenSeq = wb2ChainMountSeq,
            )
            assertEquals("WB1 untouched replacement B must apply over WB0-restored A in WB2", "WB1 untouched replacement B", chainReplies["chain-0"])
            // Negative control: editing chain-0 removes untouched provenance and blocks late replacement C!
            untouchedRestored.remove("chain-0")
            chainReplies["chain-0"] = "WB2 manual edit"
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = mapOf(
                    "chain-0" to SpatialInboxItemDraftState(
                        drafting = false,
                        generatedDraft = "WB1 stale C rejected",
                        draftEpoch = 3L,
                        baseEditRevision = 0L,
                        workbenchInstanceId = 401L,
                        guardToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true),
                    ),
                ),
                appliedEpochs = null,
                replyDrafts = chainReplies,
                replyEditRevisions = mapOf("chain-0" to 1L),
                untouchedRestoredDraftIds = untouchedRestored,
                workbenchInstanceId = 402L,
                mountTokenSeq = wb2ChainMountSeq,
            )
            assertEquals("Edited WB2 composer must reject late replacement C", "WB2 manual edit", chainReplies["chain-0"])

            // Coalesce deduplicates identical token references by object identity while retaining distinct instances!
            val tokA = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true)
            val tokB = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true)
            val deduped = rdCoord.coalesceCleanupBatch(
                listOf(
                    SpatialInboxCoordinator.PendingOffMainCleanup("dup-1", 1L, 1L, tokA, cancelDrafting = false, keepTombstone = false),
                    SpatialInboxCoordinator.PendingOffMainCleanup("dup-1", 1L, 1L, tokA, cancelDrafting = false, keepTombstone = false),
                    SpatialInboxCoordinator.PendingOffMainCleanup("dup-1", 1L, 2L, tokB, cancelDrafting = false, keepTombstone = false),
                ),
                snapshotGen = 1L,
            )
            val dedupTokens = deduped["dup-1"]?.targetTokens
            assertEquals("Identity set must collapse duplicate tokA while preserving distinct tokB", 2, dedupTokens?.size)
            assertTrue("tokA must be retained", dedupTokens?.any { it === tokA } == true)
            assertTrue("tokB must be retained", dedupTokens?.any { it === tokB } == true)

            // 100-item discard batch drains cleanly across bounded <=32-item off-main chunks (R4)!
            withTimeout(3_000L) { rdCoord.lastOffMainCleanupJobForTest?.join() }
            val callerThreadName = Thread.currentThread().name
            val cleanupChunks = CopyOnWriteArrayList<Pair<Int, String>>()
            rdCoord.onCleanupCommitForTest = { count, threadName -> cleanupChunks += count to threadName }
            val chunkItems = (1..100).map { i -> itemA.copy(id = "chk-$i", hubId = "chk-$i") }
            val chunkMap = (1..100).associate { i ->
                "chk-$i" to SpatialInboxItemDraftState(
                    drafting = false,
                    generatedDraft = "Discard chunk $i",
                    draftEpoch = i.toLong(),
                    guardToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true),
                )
            }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = chunkItems),
                inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = chunkMap),
            )
            rdCoord.clearGeneratedDraftsForEpochs((1..100).associate { i -> "chk-$i" to i.toLong() }, expectedHubGen = 1L)
            withTimeout(3_000L) {
                rdCoord.lastOffMainBatchJobForTest?.join()
                state.first { it.inboxWorkbench.draftsByItemId.isEmpty() }
                rdCoord.lastOffMainCleanupJobForTest?.join()
            }
            rdCoord.onCleanupCommitForTest = null
            assertTrue("100-item discard must split into >= 4 bounded chunks, got $cleanupChunks", cleanupChunks.size >= 4)
            assertTrue("Every cleanup commit chunk must be bounded to <= 32 items, got $cleanupChunks", cleanupChunks.all { it.first in 1..32 })
            assertEquals("Every item across all chunks must be committed", 100, cleanupChunks.sumOf { it.first })
            assertTrue("Cleanup commits must execute off caller thread", cleanupChunks.none { it.second == callerThreadName })

            // Large markDraftsAppliedForEpochs (>64) chunks off main cleanly in [32, 32, 6] and acknowledges ALL 70!
            val appliedCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { instantActions },
            )
            val applyChunks = CopyOnWriteArrayList<Pair<Int, String>>()
            appliedCoord.onApplyReadyChunkForTest = { count, threadName -> applyChunks += count to threadName }
            val appItems = (1..70).map { i -> itemA.copy(id = "ap-$i", hubId = "ap-$i") }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = appItems),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            val appliedEpochs = LinkedHashMap<String, Long>()
            for (i in 1..70) {
                val id = "ap-$i"
                assertTrue(appliedCoord.draftReplyWithRevision(id, "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 801L))
                val ep = withTimeout(3_000L) {
                    state.first { it.inboxWorkbench.draftsByItemId[id]?.generatedDraft != null }
                }.inboxWorkbench.draftsByItemId[id]!!.draftEpoch
                appliedEpochs[id] = ep
            }
            appliedCoord.markDraftsAppliedForEpochs(appliedEpochs, expectedHubGen = 1L)
            withTimeout(3_000L) {
                appliedCoord.lastOffMainApplyJobForTest?.join()
            }
            appliedCoord.onApplyReadyChunkForTest = null
            assertEquals("70-item apply must commit exact [32, 32, 6] chunks including final partial chunk", listOf(32, 32, 6), applyChunks.map { it.first })
            assertTrue("Chunked apply must execute off caller thread", applyChunks.none { it.second == callerThreadName })
            assertEquals(SpatialInboxNoticeKind.DraftReady, state.value.inboxWorkbench.feedback?.noticeKind)
            assertEquals("Every single item including final partial chunk must be acknowledged", 70, appliedCoord.readyDraftCountForTest())
            synchronized(lock) { appliedCoord.clearLocked() }
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun pendingAdmissionsReplyCancellationIdempotencyAndDismissalFencesHold(): Unit = runBlocking {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val itemA = InboxItemSummary(
            id = "c-1",
            hubId = "c-1",
            title = "Deploy",
            preview = "Ready?",
            source = "mail",
            sender = "Alice",
            mailReplyTarget = MailReplyTarget(uid = 10L, version = "v1"),
        )
        val state = MutableStateFlow(SpatialUiState(hubParity = HubParitySnapshot(inboxItems = listOf(itemA))))
        val instantActions = object : InboxActionsTransport {
            override suspend fun collectNow() = Unit
            override suspend fun context(itemId: String): InboxItemContext = InboxItemContext("")
            override suspend fun draft(itemId: String, instruction: String): String = "Draft for $itemId"
            override suspend fun createTaskFromInbox(request: InboxCreateTaskRequest, manager: String?): InboxCreatedTask =
                InboxCreatedTask(id = "t-1", title = request.title)
            override suspend fun listPersonalTodoSections(manager: String?): List<String> = emptyList()
            override suspend fun createPersonalTodoFromInbox(request: InboxPersonalTodoRequest, manager: String?): InboxPersonalTodoCreated? = null
        }
        try {
            // Round 20 P1 #1 + Round 21 P1 #3, #5: With >64 retained drafts and deterministically delayed IO,
            // admission IMMEDIATELY publishes bounded (<=16) pendingDraftTokens, rejects duplicates & inactive scopes,
            // and cleans up pre-dispatch cancellations via invokeOnCompletion!
            val slowIoStarted = CompletableDeferred<Unit>()
            val slowIoGate = CompletableDeferred<String>()
            val queuedIoTasks = CopyOnWriteArrayList<Runnable>()
            val releaseIoTasks = AtomicBoolean(false)
            val delayedDispatcher = object : kotlinx.coroutines.CoroutineDispatcher() {
                override fun dispatch(context: kotlin.coroutines.CoroutineContext, block: Runnable) {
                    if (releaseIoTasks.get()) {
                        Dispatchers.IO.dispatch(context, block)
                    } else {
                        queuedIoTasks += block
                    }
                }
            }
            val delayedScope = CoroutineScope(SupervisorJob() + delayedDispatcher)
            val largeMapItems = (1..85).map { i -> itemA.copy(id = "lg-$i", hubId = "lg-$i") }
            val largeInitialMap = (1..65).associate { i ->
                "lg-$i" to SpatialInboxItemDraftState(
                    drafting = false,
                    generatedDraft = "Retained $i",
                    draftEpoch = i.toLong(),
                    guardToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true),
                )
            }
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = largeMapItems),
                inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = largeInitialMap),
            )
            val largeGuardCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { delayedScope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport by instantActions {
                        override suspend fun draft(itemId: String, instruction: String): String {
                            slowIoStarted.complete(Unit)
                            return slowIoGate.await()
                        }
                    }
                },
            ).apply { draftIoDispatcherForTest = delayedDispatcher }
            assertTrue(largeGuardCoord.draftReplyWithRevision("lg-66", "first guidance", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 901L))
            // Deterministically verify state BEFORE the delayed IO worker has run:
            assertNull("IO worker has not published draftsByItemId entry yet", state.value.inboxWorkbench.draftsByItemId["lg-66"])
            val pendingToken66 = state.value.inboxWorkbench.pendingDraftTokens["lg-66"]
            assertNotNull("Large-map admission must synchronously publish pendingDraftTokens before IO runs", pendingToken66)
            assertFalse("Pending admission token starts uninvalidated", pendingToken66!!.isInvalidated())
            assertFalse(
                "Duplicate request while lg-66 pending admission is in flight must be rejected without superseding",
                largeGuardCoord.draftReplyWithRevision("lg-66", "duplicate", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 901L),
            )
            // Round 21 P1 #3: Pre-dispatch job cancellation (without invalidateDraft) MUST clear pendingDraftTokens
            // and activeDraftTokens via invokeOnCompletion even though the coroutine body never enters!
            val preDispatchDraftJob = largeGuardCoord.activeDraftJobForTest("lg-66")
            assertNotNull("Queued draft job must be registered", preDispatchDraftJob)
            preDispatchDraftJob!!.cancel()
            val cancelledDraftTasks = queuedIoTasks.toList()
            queuedIoTasks.clear()
            cancelledDraftTasks.forEach { it.run() }
            assertFalse("Cancelled pre-dispatch draft must never enter coroutine body", slowIoStarted.isCompleted)
            withTimeout(3_000L) {
                state.first { "lg-66" !in it.inboxWorkbench.pendingDraftTokens }
            }
            // Round 21 P1 #5: Bounded pendingDraftTokens admission cap (<= 16) prevents unbounded main-thread copies!
            for (i in 66..81) {
                assertTrue("Pending admission #$i within <=16 cap must succeed", largeGuardCoord.draftReplyWithRevision("lg-$i", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 901L))
            }
            assertEquals(16, state.value.inboxWorkbench.pendingDraftTokens.size)
            assertFalse(
                "17th concurrent pending admission must return false (bounded recoverable rejection)",
                largeGuardCoord.draftReplyWithRevision("lg-82", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 901L),
            )
            assertEquals(
                "Rejected 17th admission must surface recoverable localized feedback code",
                "core_err_api_overloaded",
                state.value.inboxWorkbench.feedback?.detail,
            )
            assertEquals(16, state.value.inboxWorkbench.pendingDraftTokens.size)
            for (i in 67..81) {
                largeGuardCoord.invalidateDraft("lg-$i", expectedHubGen = 1L)
            }
            withTimeout(3_000L) {
                state.first { it.inboxWorkbench.pendingDraftTokens.size == 1 && "lg-66" in it.inboxWorkbench.pendingDraftTokens }
            }
            // User invalidates lg-66 BEFORE IO runs -> token invalidates wait-free AND pendingDraftTokens clears!
            val tokBeforeInv = state.value.inboxWorkbench.pendingDraftTokens["lg-66"]!!
            largeGuardCoord.invalidateDraft("lg-66", expectedHubGen = 1L)
            assertTrue("invalidateDraft must wait-free invalidate the exact pending token", tokBeforeInv.isInvalidated())
            withTimeout(3_000L) {
                state.first { "lg-66" !in it.inboxWorkbench.pendingDraftTokens }
            }
            // Start a second fresh request after invalidation, then release delayed IO and verify handoff to draftsByItemId!
            assertTrue(largeGuardCoord.draftReplyWithRevision("lg-66", "after invalidate", expectedHubGen = 1L, baseEditRevision = 1L, workbenchInstanceId = 901L))
            assertTrue("Fresh post-invalidate admission must publish pendingDraftTokens", "lg-66" in state.value.inboxWorkbench.pendingDraftTokens)
            releaseIoTasks.set(true)
            queuedIoTasks.forEach { Dispatchers.IO.dispatch(kotlin.coroutines.EmptyCoroutineContext, it) }
            withTimeout(3_000L) { slowIoStarted.await() }
            withTimeout(3_000L) {
                state.first { "lg-66" !in it.inboxWorkbench.pendingDraftTokens && it.inboxWorkbench.draftsByItemId["lg-66"]?.drafting == true }
            }
            slowIoGate.complete("Completed after delayed handoff")
            withTimeout(3_000L) {
                state.first { it.inboxWorkbench.draftsByItemId["lg-66"]?.generatedDraft == "Completed after delayed handoff" }
            }
            synchronized(lock) { largeGuardCoord.clearLocked() }
            delayedScope.cancel()
            // Round 21 P1 #3: Already-cancelled scope must be rejected cleanly before admission!
            assertFalse(
                "Inactive scope must reject draftReplyWithRevision before admission",
                largeGuardCoord.draftReplyWithRevision("lg-66", "should reject", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 901L),
            )

            // Round 20 P2 #6 + Round 21 P2 #1:
            // - Auto-clearing A's obsolete DraftReady banner preserves B's pending DraftReady;
            // - Explicit dismissFeedback() suppresses BOTH C (completed while DraftReady shown) AND D
            //   (completed while feedback == null before A's banner was dismissed!), WITHOUT claiming D's ready slot!
            val p2Items = listOf(
                itemA.copy(id = "rdy-a", hubId = "rdy-a"),
                itemA.copy(id = "rdy-b", hubId = "rdy-b"),
                itemA.copy(id = "rdy-c", hubId = "rdy-c"),
                itemA.copy(id = "rdy-d", hubId = "rdy-d"),
            )
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = p2Items),
                inboxWorkbench = SpatialInboxWorkbenchState(),
            )
            val p2Coord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { instantActions },
            )
            assertTrue(p2Coord.draftReplyWithRevision("rdy-a", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 910L))
            val epRdyA = withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["rdy-a"]?.generatedDraft != null } }
                .inboxWorkbench.draftsByItemId["rdy-a"]!!.draftEpoch
            // D ALSO completes while feedback == null (before A is acknowledged and dismissed!):
            assertTrue(p2Coord.draftReplyWithRevision("rdy-d", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 910L))
            val epRdyD = withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["rdy-d"]?.generatedDraft != null } }
                .inboxWorkbench.draftsByItemId["rdy-d"]!!.draftEpoch
            p2Coord.markDraftsAppliedForEpochs(mapOf("rdy-a" to epRdyA), expectedHubGen = 1L)
            assertEquals(SpatialInboxNoticeKind.DraftReady, state.value.inboxWorkbench.feedback?.noticeKind)
            // B completes while A's DraftReady banner is showing:
            assertTrue(p2Coord.draftReplyWithRevision("rdy-b", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 910L))
            val epRdyB = withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["rdy-b"]?.generatedDraft != null } }
                .inboxWorkbench.draftsByItemId["rdy-b"]!!.draftEpoch
            // Editing A automatically clears A's obsolete DraftReady banner to null:
            p2Coord.invalidateDraft("rdy-a", expectedHubGen = 1L)
            withTimeout(3_000L) { state.first { it.inboxWorkbench.feedback == null } }
            // Now Compose acknowledges B -> B's valid DraftReady notification MUST still appear!
            p2Coord.markDraftsAppliedForEpochs(mapOf("rdy-b" to epRdyB), expectedHubGen = 1L)
            assertEquals("Auto-clearing A's obsolete banner must NOT swallow B's valid DraftReady", SpatialInboxNoticeKind.DraftReady, state.value.inboxWorkbench.feedback?.noticeKind)
            // Explicit dismissFeedback() suppresses BOTH C (feedbackAtCompletion = DraftReady) AND D (feedbackAtCompletion = null!),
            // and leaves readyDraftCount == 0!
            assertTrue(p2Coord.draftReplyWithRevision("rdy-c", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 910L))
            val epRdyC = withTimeout(3_000L) { state.first { it.inboxWorkbench.draftsByItemId["rdy-c"]?.generatedDraft != null } }
                .inboxWorkbench.draftsByItemId["rdy-c"]!!.draftEpoch
            p2Coord.dismissFeedback(expectedHubGen = 1L)
            assertNull(state.value.inboxWorkbench.feedback)
            p2Coord.markDraftsAppliedForEpochs(mapOf("rdy-c" to epRdyC, "rdy-d" to epRdyD), expectedHubGen = 1L)
            assertNull("Explicit user dismissFeedback must suppress BOTH DraftReady-era C and null-era D", state.value.inboxWorkbench.feedback)
            assertEquals("Suppressed acknowledgements must NOT claim readyDraftCount slots", 0, p2Coord.readyDraftCountForTest())
            synchronized(lock) { p2Coord.clearLocked() }

            // Default-generation invalidateDraft(itemId) coherently fences tokens against currentGenLocked()!
            val hubGenRef = java.util.concurrent.atomic.AtomicLong(1L)
            val genCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { hubGenRef.get() },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { instantActions },
            )
            val hub2Token = SpatialInboxDraftToken(hubGen = 2L, coordinatorManaged = true)
            val hub1Token = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true)
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(inboxItems = listOf(itemA)),
                inboxWorkbench = SpatialInboxWorkbenchState(
                    draftsByItemId = mapOf(
                        "c-1" to SpatialInboxItemDraftState(
                            drafting = false,
                            generatedDraft = "Hub 2 draft",
                            draftEpoch = 1L,
                            guardToken = hub2Token,
                        ),
                    ),
                ),
            )
            genCoord.invalidateDraft("c-1")
            assertFalse("Default-gen invalidateDraft at gen 1 must NOT invalidate Hub 2 token", hub2Token.isInvalidated())
            hubGenRef.set(2L)
            state.value = state.value.copy(
                inboxWorkbench = SpatialInboxWorkbenchState(
                    draftsByItemId = mapOf(
                        "c-1" to SpatialInboxItemDraftState(
                            drafting = false,
                            generatedDraft = "Hub 1 stale token",
                            draftEpoch = 1L,
                            guardToken = hub1Token,
                        ),
                    ),
                ),
            )
            genCoord.invalidateDraft("c-1")
            assertFalse("Default-gen invalidateDraft at gen 2 must NOT invalidate Hub 1 token", hub1Token.isInvalidated())
            state.value = state.value.copy(
                inboxWorkbench = SpatialInboxWorkbenchState(
                    draftsByItemId = mapOf(
                        "c-1" to SpatialInboxItemDraftState(
                            drafting = false,
                            generatedDraft = "Hub 2 live draft",
                            draftEpoch = 1L,
                            guardToken = hub2Token,
                        ),
                    ),
                ),
            )
            genCoord.invalidateDraft("c-1")
            assertTrue("Default-gen invalidateDraft at gen 2 must invalidate Hub 2 token", hub2Token.isInvalidated())
            synchronized(lock) { genCoord.clearLocked() }
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun activeDraftCapAndDeterministicPendingReclamationInterleavingsHold(): Unit = runBlocking {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        try {
            // 1. Active draft registry hard-capped at <= 16 THROUGH terminal settlement even when
            //    pendingDraftTokens is empty because all 16 loading entries have already published,
            //    surfacing localized recoverable overload feedback (`core_err_api_overloaded`)!
            val slowDraftGate = CompletableDeferred<String>()
            val startedSlowDrafts = AtomicInteger(0)
            val all16Started = CompletableDeferred<Unit>()
            val slowItems = (1..18).map { i -> item1.copy(id = "act-$i", hubId = "act-$i") }
            val state = MutableStateFlow(
                SpatialUiState(
                    hubParity = HubParitySnapshot(inboxItems = slowItems),
                    inboxWorkbench = SpatialInboxWorkbenchState(),
                ),
            )
            val activeCapCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = {
                    object : InboxActionsTransport {
                        override suspend fun collectNow() = Unit
                        override suspend fun context(itemId: String): InboxItemContext = InboxItemContext("")
                        override suspend fun draft(itemId: String, instruction: String): String {
                            if (startedSlowDrafts.incrementAndGet() == 16) all16Started.complete(Unit)
                            return slowDraftGate.await()
                        }
                        override suspend fun createTaskFromInbox(request: InboxCreateTaskRequest, manager: String?): InboxCreatedTask =
                            InboxCreatedTask(id = "t-1", title = request.title)
                        override suspend fun listPersonalTodoSections(manager: String?): List<String> = emptyList()
                        override suspend fun createPersonalTodoFromInbox(request: InboxPersonalTodoRequest, manager: String?): InboxPersonalTodoCreated? = null
                    }
                },
            )
            for (i in 1..16) {
                assertTrue(
                    "Active draft #$i within <=16 cap must succeed",
                    activeCapCoord.draftReplyWithRevision("act-$i", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 950L),
                )
            }
            withTimeout(3_000L) { all16Started.await() }
            assertTrue("All 16 drafts are in network flight with empty pendingDraftTokens", state.value.inboxWorkbench.pendingDraftTokens.isEmpty())
            assertFalse(
                "17th concurrent active draft must be rejected even when pendingDraftTokens is empty",
                activeCapCoord.draftReplyWithRevision("act-17", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 950L),
            )
            assertEquals("core_err_api_overloaded", state.value.inboxWorkbench.feedback?.detail)
            // Invalidating one active draft immediately frees a slot for act-17!
            activeCapCoord.invalidateDraft("act-1", expectedHubGen = 1L)
            assertTrue(
                "Reclaiming an invalidated active draft must allow act-17",
                activeCapCoord.draftReplyWithRevision("act-17", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 950L),
            )
            slowDraftGate.complete("Done")
            synchronized(lock) { activeCapCoord.clearLocked() }

            // 2. Deterministic pending-slot reclamation BEFORE async cleanup runs (cleanup pinned on paused dispatcher!):
            val pendItems = (1..70).map { i -> item1.copy(id = "pend-$i", hubId = "pend-$i") }
            val seeded65Drafts = (1..65).associate { i ->
                "pend-$i" to SpatialInboxItemDraftState(
                    drafting = false,
                    generatedDraft = "Retained $i",
                    draftEpoch = 1L,
                    workbenchInstanceId = 1L,
                )
            }
            val pausedIoQueue = CopyOnWriteArrayList<Runnable>()
            val pausedIoDispatcher = object : kotlinx.coroutines.CoroutineDispatcher() {
                override fun dispatch(context: kotlin.coroutines.CoroutineContext, block: Runnable) {
                    pausedIoQueue += block
                }
            }
            val pausedCleanupQueue = CopyOnWriteArrayList<Runnable>()
            val pausedCleanupDispatcher = object : kotlinx.coroutines.CoroutineDispatcher() {
                override fun dispatch(context: kotlin.coroutines.CoroutineContext, block: Runnable) {
                    pausedCleanupQueue += block
                }
            }
            val pendState = MutableStateFlow(
                SpatialUiState(
                    hubParity = HubParitySnapshot(inboxItems = pendItems),
                    inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = seeded65Drafts),
                ),
            )
            val stubActions = object : InboxActionsTransport {
                override suspend fun collectNow() = Unit
                override suspend fun context(itemId: String): InboxItemContext = InboxItemContext("")
                override suspend fun draft(itemId: String, instruction: String): String = "Draft $itemId"
                override suspend fun createTaskFromInbox(request: InboxCreateTaskRequest, manager: String?): InboxCreatedTask =
                    InboxCreatedTask(id = "t-1", title = request.title)
                override suspend fun listPersonalTodoSections(manager: String?): List<String> = emptyList()
                override suspend fun createPersonalTodoFromInbox(request: InboxPersonalTodoRequest, manager: String?): InboxPersonalTodoCreated? = null
            }
            val pendCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = pendState,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { stubActions },
            )
            pendCoord.draftIoDispatcherForTest = pausedIoDispatcher
            pendCoord.cleanupDispatcherForTest = pausedCleanupDispatcher
            for (i in 1..16) {
                assertTrue(
                    "Pending draft #$i must admit",
                    pendCoord.draftReplyWithRevision("pend-$i", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 10L),
                )
            }
            assertEquals(16, pendState.value.inboxWorkbench.pendingDraftTokens.size)
            assertFalse(
                "17th pending draft must reject while all 16 pending slots are live",
                pendCoord.draftReplyWithRevision("pend-17", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 10L),
            )
            assertEquals("core_err_api_overloaded", pendState.value.inboxWorkbench.feedback?.detail)
            // Invalidate pend-1 while async cleanup is deterministically pinned on pausedCleanupDispatcher:
            pendCoord.invalidateDraft("pend-1", expectedHubGen = 1L)
            assertEquals("Cleanup must still be paused before reclamation", 65, pendState.value.inboxWorkbench.draftsByItemId.size)
            assertEquals("pend-1 still occupies pendingDraftTokens prior to reclamation", 16, pendState.value.inboxWorkbench.pendingDraftTokens.size)
            assertTrue(
                "Immediate admission must reclaim BOTH activeDraftTokens and pendingDraftTokens before cleanup runs",
                pendCoord.draftReplyWithRevision("pend-17", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 10L),
            )
            assertEquals(16, pendState.value.inboxWorkbench.pendingDraftTokens.size)
            assertTrue("pend-17" in pendState.value.inboxWorkbench.pendingDraftTokens)
            assertFalse("pend-1" in pendState.value.inboxWorkbench.pendingDraftTokens)
            // Drain pinned cleanup afterwards and verify pend-17 remains live and untouched:
            val drainedCleanup = pausedCleanupQueue.toList()
            pausedCleanupQueue.clear()
            drainedCleanup.forEach { it.run() }
            assertTrue("Draining pend-1 cleanup must preserve pend-17 pending admission", "pend-17" in pendState.value.inboxWorkbench.pendingDraftTokens)
            assertEquals(64, pendState.value.inboxWorkbench.draftsByItemId.size)
            synchronized(lock) { pendCoord.clearLocked() }

            // 3. Deterministic cleanup-FIRST interleaving: cleanup drops retained map from 65 -> 64 and removes pend-1,
            //    so the 17th admission publishes loading inline into draftsByItemId with 15 pending tokens remaining!
            val cleanFirstState = MutableStateFlow(
                SpatialUiState(
                    hubParity = HubParitySnapshot(inboxItems = pendItems),
                    inboxWorkbench = SpatialInboxWorkbenchState(draftsByItemId = seeded65Drafts),
                ),
            )
            val cleanFirstCoord = SpatialInboxCoordinator(
                hubStorageLock = lock,
                state = cleanFirstState,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { null },
                activeInboxTransportLocked = { null },
                activeInboxActionsLocked = { stubActions },
            )
            cleanFirstCoord.draftIoDispatcherForTest = pausedIoDispatcher
            for (i in 1..16) {
                assertTrue(
                    "Cleanup-first pending draft #$i must admit",
                    cleanFirstCoord.draftReplyWithRevision("pend-$i", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 11L),
                )
            }
            cleanFirstCoord.invalidateDraft("pend-1", expectedHubGen = 1L)
            withTimeout(3_000L) { cleanFirstCoord.lastOffMainCleanupJobForTest!!.join() }
            assertEquals("Cleanup-first shrinks draftsByItemId to 64", 64, cleanFirstState.value.inboxWorkbench.draftsByItemId.size)
            assertEquals("Cleanup-first frees pendingDraftTokens slot to 15", 15, cleanFirstState.value.inboxWorkbench.pendingDraftTokens.size)
            assertTrue(
                "17th admission after cleanup-first must succeed and publish loading inline",
                cleanFirstCoord.draftReplyWithRevision("pend-17", "", expectedHubGen = 1L, baseEditRevision = 0L, workbenchInstanceId = 11L),
            )
            assertEquals(15, cleanFirstState.value.inboxWorkbench.pendingDraftTokens.size)
            assertTrue("Inline loading published for pend-17", cleanFirstState.value.inboxWorkbench.draftsByItemId["pend-17"]?.drafting == true)
            synchronized(lock) { cleanFirstCoord.clearLocked() }
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun seededRevisionGuardPropertyHoldsAcross200Seeds() {
        val itemId = "prop-1"
        var totalApplied = 0
        var totalSkipped = 0
        for (seed in 1L..200L) {
            val rng = Random(seed)
            var workbenchId = 1L
            var mountSeq = SpatialInboxDraftToken.currentSeq()
            var replyDrafts = LinkedHashMap<String, String>()
            var replyEditRevisions = LinkedHashMap<String, Long>()
            var untouchedRestored = HashSet<String>()
            // Fully independent oracle state (never reads production replyDrafts or untouchedRestored):
            var oracleDraft: String? = null
            var oracleUntouchedRestored = false
            var hostEpoch = 0L
            var manualRev = 0L
            var editFloor = 0L

            data class PendingDraft(
                val reqRev: Long,
                val reqWb: Long,
                val text: String,
                val token: SpatialInboxDraftToken,
                var oracleInvalidated: Boolean = false,
            )
            val inFlight = mutableListOf<PendingDraft>()

            for (step in 0 until 45) {
                when (rng.nextInt(6)) {
                    0 -> {
                        inFlight += PendingDraft(
                            reqRev = manualRev,
                            reqWb = workbenchId,
                            text = "ai-$seed-$step",
                            token = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true),
                        )
                    }
                    1 -> {
                        manualRev = maxOf(manualRev + 1L, editFloor + 1L)
                        replyEditRevisions[itemId] = manualRev
                        untouchedRestored.remove(itemId)
                        oracleUntouchedRestored = false
                        // Production edit path invalidates all active tokens via onInvalidateDraft:
                        inFlight.forEach {
                            it.oracleInvalidated = true
                            it.token.invalidate()
                        }
                        if (rng.nextBoolean()) {
                            replyDrafts.remove(itemId)
                            oracleDraft = null
                        } else {
                            val edited = "manual-$seed-$step"
                            replyDrafts[itemId] = edited
                            oracleDraft = edited
                        }
                    }
                    2 -> {
                        // Remount to a new workbench instance:
                        workbenchId += 1L
                        mountSeq = SpatialInboxDraftToken.currentSeq()
                        replyDrafts = LinkedHashMap()
                        replyEditRevisions = LinkedHashMap()
                        untouchedRestored = HashSet()
                        oracleDraft = null
                        oracleUntouchedRestored = false
                        manualRev = 0L
                        editFloor = 0L
                    }
                    3 -> {
                        // Unrelated LRU edit-revision eviction advancing floor without touching itemId:
                        if (itemId !in replyEditRevisions) {
                            editFloor = maxOf(editFloor + 1L, manualRev + 1L)
                        }
                    }
                    4 -> {
                        if (inFlight.isNotEmpty()) {
                            val pick = inFlight.removeAt(rng.nextInt(inFlight.size))
                            hostEpoch += 1L
                            // Compute fully independent expected transition from oracle state ONLY:
                            assertEquals(
                                "seed=$seed step=$step: pre-reconcile token invalidation must match independent oracle",
                                pick.oracleInvalidated,
                                pick.token.isInvalidated(),
                            )
                            val sameWb = pick.reqWb == workbenchId
                            val untouchedPreMount = itemId !in replyEditRevisions &&
                                (editFloor == 0L || pick.token.tokenSeq < mountSeq)
                            val expectedApply = !pick.oracleInvalidated && (
                                if (sameWb) {
                                    itemId !in replyEditRevisions || replyEditRevisions[itemId] == pick.reqRev
                                } else {
                                    untouchedPreMount && (oracleDraft.isNullOrBlank() || oracleUntouchedRestored)
                                }
                                )
                            val snap = mapOf(
                                itemId to SpatialInboxItemDraftState(
                                    drafting = false,
                                    generatedDraft = pick.text,
                                    draftEpoch = hostEpoch,
                                    baseEditRevision = pick.reqRev,
                                    workbenchInstanceId = pick.reqWb,
                                    guardToken = pick.token,
                                ),
                            )
                            SpatialInboxModel.reconcileGeneratedDrafts(
                                draftsByItemId = snap,
                                appliedEpochs = null,
                                replyDrafts = replyDrafts,
                                replyEditRevisions = replyEditRevisions,
                                untouchedRestoredDraftIds = untouchedRestored,
                                workbenchInstanceId = workbenchId,
                                editRevisionFloor = editFloor,
                                mountTokenSeq = mountSeq,
                            )
                            if (expectedApply) {
                                oracleDraft = pick.text
                                oracleUntouchedRestored = !sameWb
                                assertEquals("seed=$seed step=$step: valid draft must apply", oracleDraft, replyDrafts[itemId])
                                assertEquals("seed=$seed step=$step: untouched-restored provenance must match oracle", oracleUntouchedRestored, itemId in untouchedRestored)
                                assertFalse("seed=$seed step=$step: valid applied draft must NOT be invalidated", pick.token.isInvalidated())
                                totalApplied++
                            } else {
                                assertEquals("seed=$seed step=$step: stale draft overwrote manual draft!", oracleDraft, replyDrafts[itemId])
                                assertEquals("seed=$seed step=$step: rejected draft must not alter untouched provenance", oracleUntouchedRestored, itemId in untouchedRestored)
                                assertTrue("seed=$seed step=$step: rejected token must be invalidated", pick.token.isInvalidated())
                                totalSkipped++
                            }
                        }
                    }
                    5 -> {
                        val snap = mapOf(
                            itemId to SpatialInboxItemDraftState(
                                drafting = true,
                                generatedDraft = "cached-must-never-apply",
                                error = null,
                                draftEpoch = hostEpoch + 1L,
                                baseEditRevision = manualRev,
                                workbenchInstanceId = workbenchId,
                                guardToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true),
                            ),
                        )
                        SpatialInboxModel.reconcileGeneratedDrafts(
                            draftsByItemId = snap,
                            appliedEpochs = null,
                            replyDrafts = replyDrafts,
                            replyEditRevisions = replyEditRevisions,
                            untouchedRestoredDraftIds = untouchedRestored,
                            workbenchInstanceId = workbenchId,
                            editRevisionFloor = editFloor,
                            mountTokenSeq = mountSeq,
                        )
                        assertEquals("seed=$seed step=$step: drafting=true snapshot overwrote draft!", oracleDraft, replyDrafts[itemId])
                        assertEquals("seed=$seed step=$step: drafting=true snapshot altered untouched provenance!", oracleUntouchedRestored, itemId in untouchedRestored)
                    }
                }
            }
            hostEpoch += 1L
            val finalText = "final-ai-$seed"
            val finalToken = SpatialInboxDraftToken(hubGen = 1L, coordinatorManaged = true)
            val currentRevForFinal = replyEditRevisions[itemId] ?: editFloor
            SpatialInboxModel.reconcileGeneratedDrafts(
                draftsByItemId = mapOf(
                    itemId to SpatialInboxItemDraftState(
                        drafting = false,
                        generatedDraft = finalText,
                        draftEpoch = hostEpoch,
                        baseEditRevision = currentRevForFinal,
                        workbenchInstanceId = workbenchId,
                        guardToken = finalToken,
                    ),
                ),
                appliedEpochs = null,
                replyDrafts = replyDrafts,
                replyEditRevisions = replyEditRevisions,
                untouchedRestoredDraftIds = untouchedRestored,
                workbenchInstanceId = workbenchId,
                editRevisionFloor = editFloor,
                mountTokenSeq = mountSeq,
            )
            assertEquals("seed=$seed: final positive draft did not apply", finalText, replyDrafts[itemId])
        }
        assertTrue("Property suite must exercise real applied transitions", totalApplied > 100)
        assertTrue("Property suite must exercise real skipped/fenced transitions", totalSkipped > 100)
    }
}
