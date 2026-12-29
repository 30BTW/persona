package persona.feature.chat

import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.IOException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.withContext
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.chatlist.ChatList
import persona.core.chatlist.ChatListEffects
import persona.core.chatlist.rememberChatListState
import persona.core.contracts.EngineLeg
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SessionsRepository
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.LocalAppFeedback
import persona.core.domain.lines.LineOptions
import persona.core.domain.lines.chatLines
import persona.core.navigation.MessageJumps

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp")
class ChatMessageJumpPagingTest {
    @get:Rule val rule = createComposeRule()

    @After fun clearPendingJump() {
        MessageJumps.pending?.let { MessageJumps.take(it.machineId, it.sessionId) }
    }

    private val key = SessionKey("macbook", "weather")
    private val otherKey = SessionKey("macbook", "other-session")
    private val recent = Item("recent", 20, role = "assistant", kind = "text", text = "Recent reply")
    private val middle = Item("middle-page", 15, role = "assistant", kind = "text", text = "Middle history reply")
    private val older = Item("older-hit", 10, role = "assistant", kind = "text", text = "Older search hit")

    private class RecordingFeedback : AppFeedback {
        data class Entry(val message: String, val action: FeedbackAction?, val style: FeedbackStyle)

        val notices = mutableListOf<Entry>()

        override fun failure(error: Throwable, operation: Boolean): Boolean = false

        override fun notice(message: String): Boolean {
            notices += Entry(message, null, FeedbackStyle.Info)
            return true
        }

        override fun notice(message: String, style: FeedbackStyle): Boolean {
            notices += Entry(message, null, style)
            return true
        }

        override fun notice(message: String, action: FeedbackAction): Boolean {
            notices += Entry(message, action, FeedbackStyle.Info)
            return true
        }

        override fun notice(message: String, action: FeedbackAction, style: FeedbackStyle): Boolean {
            notices += Entry(message, action, style)
            return true
        }
    }

    private inner class PagingRepository(
        loadingOlder: Boolean = false,
        initialSnapshot: ChatSnapshot? = null,
        private val onRetryLatest: (suspend PagingRepository.(attempt: Int) -> Unit)? = null,
        private val onLoadOlder: (suspend PagingRepository.(attempt: Int) -> Unit)? = null,
    ) : ChatRepository {
        val snapshot = MutableStateFlow(
            initialSnapshot ?: ChatSnapshot(
                items = listOf(recent), loading = false, hasOlder = true, loadingOlder = loadingOlder,
            ),
        )
        var attempts = 0
        var retryLatestAttempts = 0
        var cancelled = 0

        override fun observe(session: SessionKey) = snapshot

        override suspend fun retryLatest(session: SessionKey) {
            val attempt = ++retryLatestAttempts
            onRetryLatest?.invoke(this, attempt)
        }

        override suspend fun loadOlder(session: SessionKey) {
            val attempt = ++attempts
            if (onLoadOlder != null) {
                try {
                    onLoadOlder.invoke(this, attempt)
                } catch (e: CancellationException) {
                    cancelled++
                    throw e
                }
                return
            }
            snapshot.value = snapshot.value.copy(loadingOlder = true)
            try {
                // Let the loadingOlder=true snapshot recompose ChatMessageJump before the page arrives.
                withContext(Dispatchers.IO) { delay(250) }
                snapshot.value = snapshot.value.copy(items = listOf(older) + snapshot.value.items, hasOlder = false)
            } catch (e: CancellationException) {
                cancelled++
                throw e
            } finally {
                snapshot.value = snapshot.value.copy(loadingOlder = false)
            }
        }

        override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<Item> = emptyList()
    }

    @Test fun olderSearchHitLoadsOnePageWithoutCancellingIt() {
        val chats = PagingRepository()
        showChat(chats)
        requestJump()

        awaitOlderTarget(chats)
        assertEquals("cancelled page loads", 0, chats.cancelled)
        assertEquals("page loads", 1, chats.attempts)
    }

    @Test fun jumpWaitsForAnUnrelatedLoadThenStartsPaging() {
        val chats = PagingRepository(loadingOlder = true)
        showChat(chats)
        requestJump()
        rule.waitUntil(5_000) { MessageJumps.pending == null }
        rule.waitForIdle()
        assertEquals("the unrelated load must finish before jump paging starts", 0, chats.attempts)

        rule.runOnIdle { chats.snapshot.value = chats.snapshot.value.copy(loadingOlder = false) }

        awaitOlderTarget(chats)
        assertEquals("cancelled page loads", 0, chats.cancelled)
        assertEquals("page loads", 1, chats.attempts)
    }

    @Test fun loadOlderSnapshotErrorStopsImmediatelyWithoutLoopingOrMisreportingDeleted() {
        val feedback = RecordingFeedback()
        val chats = PagingRepository {
            snapshot.value = snapshot.value.copy(loadingOlder = true, error = null)
            snapshot.value = snapshot.value.copy(
                loadingOlder = false,
                hasOlder = true,
                error = "Could not load earlier history",
            )
        }
        showChat(chats, feedback = feedback)
        requestJump()

        rule.waitUntil(5_000) { feedback.notices.isNotEmpty() }
        rule.waitForIdle()

        assertEquals("must stop after the first failed page instead of looping", 1, chats.attempts)
        assertEquals("must show load-failed notice once", 1, feedback.notices.size)
        val entry = feedback.notices.single()
        assertEquals("Couldn't load earlier history. Try again.", entry.message)
        assertEquals(FeedbackStyle.Error, entry.style)
        assertNotNull("retry action must be attached", entry.action)
        assertEquals("Retry", entry.action?.label)
    }

    @Test fun loadOlderExceptionShowsRetryableLoadErrorNotDeletedNotice() {
        val feedback = RecordingFeedback()
        val chats = PagingRepository {
            throw IOException("timeout")
        }
        showChat(chats, feedback = feedback)
        requestJump()

        rule.waitUntil(5_000) { feedback.notices.isNotEmpty() }
        rule.waitForIdle()

        assertEquals("must not loop on exception", 1, chats.attempts)
        val entry = feedback.notices.single()
        assertEquals("Couldn't load earlier history. Try again.", entry.message)
        assertEquals(FeedbackStyle.Error, entry.style)
        assertNotNull("retry action must be attached", entry.action)
        assertTrue(
            "must never misreport deleted message on load exception",
            feedback.notices.none { it.message.contains("isn't in this conversation") },
        )
    }

    @Test fun loadOlderStalledNoProgressStopsImmediatelyWithoutLooping() {
        val feedback = RecordingFeedback()
        val chats = PagingRepository {
            snapshot.value = snapshot.value.copy(loadingOlder = true, error = null)
            snapshot.value = snapshot.value.copy(loadingOlder = false, hasOlder = true, error = null)
        }
        showChat(chats, feedback = feedback)
        requestJump()

        rule.waitUntil(5_000) { feedback.notices.isNotEmpty() }
        rule.waitForIdle()

        assertEquals("stalled page with hasOlder=true must stop immediately", 1, chats.attempts)
        assertEquals("Couldn't load earlier history. Try again.", feedback.notices.single().message)
        assertNotNull(feedback.notices.single().action)
    }

    @Test fun retryAfterTransientFailureResumesFromBreakpointAndReachesTarget() {
        val feedback = RecordingFeedback()
        val chats = PagingRepository { attempt ->
            snapshot.value = snapshot.value.copy(loadingOlder = true, error = null)
            when (attempt) {
                1 -> {
                    snapshot.value = snapshot.value.copy(
                        items = listOf(middle) + snapshot.value.items,
                        hasOlder = true,
                        loadingOlder = false,
                        error = null,
                    )
                }
                2 -> {
                    snapshot.value = snapshot.value.copy(
                        hasOlder = true,
                        loadingOlder = false,
                        error = "gateway timeout",
                    )
                }
                else -> {
                    snapshot.value = snapshot.value.copy(
                        items = listOf(older) + snapshot.value.items,
                        hasOlder = false,
                        loadingOlder = false,
                        error = null,
                    )
                }
            }
        }
        showChat(chats, feedback = feedback)
        requestJump()

        rule.waitUntil(5_000) { feedback.notices.isNotEmpty() }
        rule.waitForIdle()
        assertEquals("page 1 succeeded and page 2 failed once", 2, chats.attempts)
        val retryAction = feedback.notices.single().action
        assertNotNull("retry action must exist", retryAction)

        rule.runOnIdle { retryAction!!.run() }

        awaitOlderTarget(chats)
        assertEquals("retry must resume from page 2 without reloading page 1", 3, chats.attempts)
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("Older search hit", substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        assertTrue(
            "must never report message gone after successful retry",
            feedback.notices.none { it.message.contains("isn't in this conversation") },
        )
    }

    @Test fun exhaustedHistoryWithoutErrorStillReportsMessageGone() {
        val feedback = RecordingFeedback()
        val chats = PagingRepository {
            snapshot.value = snapshot.value.copy(loadingOlder = true, error = null)
            snapshot.value = snapshot.value.copy(
                items = listOf(middle) + snapshot.value.items,
                hasOlder = false,
                loadingOlder = false,
                error = null,
            )
        }
        showChat(chats, feedback = feedback)
        requestJump(itemId = "deleted-message-id")

        rule.waitUntil(5_000) { feedback.notices.isNotEmpty() }
        rule.waitForIdle()

        assertEquals(1, chats.attempts)
        assertEquals(
            "The linked message isn't in this conversation any more",
            feedback.notices.single().message,
        )
    }

    @Test fun switchingJumpTargetCancelsInFlightJumpAndIsolatesStaleRetry() {
        val feedback = RecordingFeedback()
        val started = CompletableDeferred<Unit>()
        val release = CompletableDeferred<Unit>()
        val chats = PagingRepository { attempt ->
            if (attempt == 1) {
                started.complete(Unit)
                try {
                    release.await()
                } finally {
                    snapshot.value = snapshot.value.copy(loadingOlder = false)
                }
                throw IOException("stale failure should never surface")
            } else {
                throw IOException("second jump failure")
            }
        }
        showChat(chats, feedback = feedback)
        requestJump(itemId = older.id)

        rule.waitUntil(5_000) { started.isCompleted }
        // Switch jump target to an already-loaded message before the first jump finishes.
        requestJump(itemId = recent.id)
        rule.waitUntil(5_000) { chats.cancelled == 1 }
        release.complete(Unit)
        rule.waitForIdle()

        assertEquals("stale jump must be cancelled", 1, chats.cancelled)
        assertEquals("stale failure must not pollute the new jump", 0, feedback.notices.size)
        assertEquals("new jump must not trigger another page load", 1, chats.attempts)

        // Now fail a jump, switch targets, and tap the stale Retry action: must be ignored.
        requestJump(itemId = older.id)
        rule.waitUntil(5_000) { feedback.notices.size == 1 }
        val staleRetry = feedback.notices.single().action
        assertNotNull(staleRetry)

        requestJump(itemId = recent.id)
        rule.waitUntil(5_000) { MessageJumps.pending == null }
        rule.waitForIdle()
        val attemptsBeforeStaleRetry = chats.attempts
        rule.runOnIdle { staleRetry!!.run() }
        rule.waitForIdle()
        assertEquals("stale retry button must be ignored after target switch", attemptsBeforeStaleRetry, chats.attempts)
    }

    @Test fun switchingSessionInvalidatesPreviousFailedJumpRetry() {
        val feedback = RecordingFeedback()
        val chats = PagingRepository {
            throw IOException("network down")
        }
        var activeKey by mutableStateOf(key)
        showChat(chats, feedback = feedback, sessionKey = { activeKey })
        requestJump(itemId = older.id)

        rule.waitUntil(5_000) { feedback.notices.size == 1 }
        val staleRetry = feedback.notices.single().action
        assertNotNull(staleRetry)

        rule.runOnIdle { activeKey = otherKey }
        rule.waitForIdle()
        val attemptsAfterSwitch = chats.attempts

        rule.runOnIdle { staleRetry!!.run() }
        rule.waitForIdle()
        assertEquals("stale retry after session switch must be ignored", attemptsAfterSwitch, chats.attempts)
    }

    @Test fun rerequestingSameJumpWithoutAppFeedbackResumesAndReachesTarget() {
        val chats = PagingRepository { attempt ->
            snapshot.value = snapshot.value.copy(loadingOlder = true, error = null)
            if (attempt == 1) {
                snapshot.value = snapshot.value.copy(
                    hasOlder = true,
                    loadingOlder = false,
                    error = "network timeout",
                )
            } else {
                snapshot.value = snapshot.value.copy(
                    items = listOf(older) + snapshot.value.items,
                    hasOlder = false,
                    loadingOlder = false,
                    error = null,
                )
            }
        }
        showChat(chats, feedback = null)
        requestJump(itemId = older.id)

        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("Couldn't load earlier history. Try again.").fetchSemanticsNodes().isNotEmpty()
        }
        rule.waitForIdle()
        assertEquals("must stop after single failed attempt", 1, chats.attempts)
        assertTrue(
            "must not display deleted message notice",
            rule.onAllNodesWithText("isn't in this conversation", substring = true).fetchSemanticsNodes().isEmpty(),
        )

        requestJump(itemId = older.id)
        awaitOlderTarget(chats)
        assertEquals("re-request resumes with one more loadOlder attempt", 2, chats.attempts)
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("Older search hit", substring = true).fetchSemanticsNodes().isNotEmpty()
        }
    }

    @Test fun jumpToHiddenWithdrawnSiblingAttachmentExitsCleanlyWithoutHanging() {
        val feedback = RecordingFeedback()
        val withdrawnText = Item("turn1#0", 10, role = "user", kind = "text", text = "Withdrawn", withdrawn = true)
        val hiddenImage = Item("turn1#1", 10, role = "user", kind = "image", text = "Hidden attachment", withdrawn = false)
        val chats = PagingRepository(
            initialSnapshot = ChatSnapshot(
                items = listOf(withdrawnText, hiddenImage, recent),
                loading = false,
                hasOlder = false,
                verified = true,
            ),
        )
        showChat(chats, feedback = feedback)
        requestJump(itemId = hiddenImage.id)

        rule.waitUntil(3_000) { feedback.notices.isNotEmpty() }
        rule.waitForIdle()
        assertEquals(
            "The linked message isn't in this conversation any more",
            feedback.notices.single().message,
        )
        assertEquals("must not spin loadOlder for hidden target", 0, chats.attempts)
    }

    @Test fun stalePageHasOlderFalseRechecksLiveRepositoryCursorAndContinuesPaging() {
        val feedback = RecordingFeedback()
        val chats = PagingRepository {
            snapshot.value = snapshot.value.copy(loadingOlder = true, error = null)
            snapshot.value = snapshot.value.copy(
                items = listOf(older) + snapshot.value.items,
                hasOlder = false,
                loadingOlder = false,
                error = null,
            )
        }
        val notices = mutableListOf<String>()
        val jumped = mutableListOf<String>()
        val search = ChatSearchState()
        var currentItems by mutableStateOf(listOf(recent))
        rule.setContent {
            val chatList = rememberChatListState()
            val lines = remember(currentItems) {
                chatLines(currentItems.map(Item::asLineItem), LineOptions()).lines.asReversed()
            }
            val keys = remember(lines) { lines.map { it.contentKey } }
            LaunchedEffect(chats) {
                chats.snapshot.collect { snap -> currentItems = snap.items }
            }
            ChatListEffects(chatList, keys, ready = true, entry = null, hasOlder = false, loadingOlder = false,
                onFreeze = {}, onFollow = {}, loadOlder = {})
            CompositionLocalProvider(LocalAppFeedback provides feedback) {
                ChatMessageJump(
                    key = key,
                    repository = chats,
                    list = chatList,
                    lines = lines,
                    hasOlder = false, // Stale page boundary lags behind repository's live hasOlder = true.
                    loading = false,
                    search = search,
                    onItem = {},
                    onNotice = { notices += it },
                    onJumpToRow = { jumped += it },
                )
            }
            ChatList(chatList, Modifier.fillMaxSize()) {
                items(lines, key = { it.contentKey }) { line ->
                    Text(line.contentKey)
                }
            }
        }
        rule.waitForIdle()
        requestJump(itemId = older.id)

        rule.waitUntil(5_000) { chats.attempts == 1 && chats.snapshot.value.items.any { it.id == older.id } }
        rule.waitForIdle()
        assertEquals("must page live cursor instead of reporting gone", 1, chats.attempts)
        assertTrue("must not misreport message gone", notices.isEmpty())
    }

    @Test fun initialLatestFailureRetryCallsRetryLatestAndReachesTarget() {
        val feedback = RecordingFeedback()
        val chats = PagingRepository(
            initialSnapshot = ChatSnapshot(
                items = emptyList(),
                loading = false,
                hasOlder = false,
                verified = false,
                anchored = false,
                pageError = "timeout",
                error = "Could not sync chat",
            ),
            onRetryLatest = {
                snapshot.value = snapshot.value.copy(
                    items = listOf(recent),
                    loading = false,
                    hasOlder = true,
                    verified = true,
                    anchored = true,
                    pageError = null,
                    error = null,
                    retrying = false,
                )
            },
            onLoadOlder = {
                snapshot.value = snapshot.value.copy(loadingOlder = true, error = null)
                snapshot.value = snapshot.value.copy(
                    items = listOf(older) + snapshot.value.items,
                    hasOlder = false,
                    loadingOlder = false,
                    error = null,
                )
            },
        )
        showChat(chats, feedback = feedback, waitForRecent = false)
        requestJump(itemId = older.id)

        rule.waitUntil(5_000) { feedback.notices.isNotEmpty() }
        rule.waitForIdle()
        val retryAction = feedback.notices.single().action
        assertNotNull("initial failure must offer Retry action", retryAction)
        assertEquals(0, chats.retryLatestAttempts)

        rule.runOnIdle { retryAction!!.run() }

        rule.waitUntil(5_000) { chats.retryLatestAttempts == 1 && chats.snapshot.value.items.any { it.id == older.id } }
        rule.waitForIdle()
        assertEquals("Retry must issue a real retryLatest request", 1, chats.retryLatestAttempts)
        assertEquals("after latest refresh succeeds, jump pages older once", 1, chats.attempts)
    }

    @Test fun terminalOlder404NotFoundFinishesWithoutDeadRetryButton() {
        val feedback = RecordingFeedback()
        val chats = PagingRepository {
            snapshot.value = snapshot.value.copy(loadingOlder = true, error = null)
            // Mirrors HubChatRepository missingHistory (404/not_found): closes hasOlder cursor and sets error.
            snapshot.value = snapshot.value.copy(
                hasOlder = false,
                loadingOlder = false,
                verified = true,
                anchored = true,
                pageError = null,
                error = "Couldn't load earlier messages",
            )
        }
        showChat(chats, feedback = feedback)
        requestJump(itemId = older.id)

        rule.waitUntil(5_000) { feedback.notices.isNotEmpty() }
        rule.waitForIdle()
        assertEquals("must stop after single 404 attempt", 1, chats.attempts)
        assertEquals(1, feedback.notices.size)
        val entry = feedback.notices.single()
        assertEquals("Message history is currently unavailable.", entry.message)
        assertEquals(FeedbackStyle.Error, entry.style)
        assertNull("terminal 404 with closed cursor must not offer a dead Retry button", entry.action)
    }

    @Test fun unscrollableRowBoundedExitsWithoutPerFrameSpin() {
        val chats = PagingRepository(
            initialSnapshot = ChatSnapshot(items = listOf(recent), loading = false, hasOlder = false, verified = true),
        )
        val search = ChatSearchState()
        var resolveCalls = 0
        val activeItems = mutableListOf<String?>()
        rule.setContent {
            val chatList = rememberChatListState()
            val lines = remember { chatLines(listOf(recent).map(Item::asLineItem), LineOptions()).lines }
            // Mount a different key so scrollToEntry("reply-missing-key") always returns false.
            ChatListEffects(chatList, listOf("other-mounted-key"), ready = true, entry = null, hasOlder = false,
                loadingOlder = false, onFreeze = {}, onFollow = {}, loadOlder = {})
            ChatMessageJump(
                key = key,
                repository = chats,
                list = chatList,
                lines = lines,
                hasOlder = false,
                loading = false,
                search = search,
                onItem = { activeItems += it },
                onNotice = {},
                navigationKey = {
                    resolveCalls++
                    "reply-missing-key"
                },
            )
            ChatList(chatList, Modifier.fillMaxSize()) {
                items(listOf("other-mounted-key"), key = { it }) { Text(it) }
            }
        }
        rule.waitForIdle()
        requestJump(itemId = recent.id)

        rule.waitUntil(3_000) { activeItems.lastOrNull() == null && resolveCalls > 0 }
        val callsAtExit = resolveCalls
        rule.mainClock.advanceTimeBy(500)
        rule.waitForIdle()
        assertTrue("scroll retries must be strictly bounded (was $resolveCalls)", resolveCalls <= 3)
        assertEquals("must not keep retrying after bounded exit", callsAtExit, resolveCalls)
        assertNull("failed scroll must not highlight target", search.highlight)
    }

    @Test fun forwardPickLongReplyMatchesMountedWholeRowKeyAndHighlightsOnce() {
        val chats = PagingRepository(
            initialSnapshot = ChatSnapshot(items = listOf(recent), loading = false, hasOlder = false, verified = true),
        )
        val search = ChatSearchState()
        val jumped = mutableListOf<String>()
        var resolveCalls = 0
        var expectedRowId: String? = null
        rule.setContent {
            val chatList = rememberChatListState()
            val lines = remember { chatLines(listOf(recent).map(Item::asLineItem), LineOptions()).lines }
            val mountedKeys = remember(lines) { lines.map { it.contentKey } }
            expectedRowId = searchTarget(lines, recent.id)?.rowId
            ChatListEffects(chatList, mountedKeys, ready = true, entry = null, hasOlder = false,
                loadingOlder = false, onFreeze = {}, onFollow = {}, loadOlder = {})
            ChatMessageJump(
                key = key,
                repository = chats,
                list = chatList,
                lines = lines,
                hasOlder = false,
                loading = false,
                search = search,
                onItem = {},
                onNotice = {},
                navigationKey = { rowId ->
                    resolveCalls++
                    // Virtualized tile key returned by navigationKey even though forward picking mounted whole rowId.
                    replyBlockKey(rowId, part = 0, blockIndex = 0)
                },
                onJumpToRow = { jumped += it },
                listKeys = mountedKeys,
            )
            ChatList(chatList, Modifier.fillMaxSize()) {
                items(mountedKeys, key = { it }) { Text(it) }
            }
        }
        rule.waitForIdle()
        requestJump(itemId = recent.id)

        rule.waitUntil(3_000) { search.highlight == expectedRowId && expectedRowId != null }
        rule.waitForIdle()
        assertEquals("must match mounted whole-row key on first attempt", 1, resolveCalls)
        assertEquals(listOf(expectedRowId), jumped)
    }

    @Test fun supersededJumpDuringScrollDoesNotHighlightOrMarkReadOldTarget() {
        val second = Item("second-reply", 25, role = "assistant", kind = "text", text = "Second reply")
        val firstUser = Item("u1", 19, role = "user", kind = "text", text = "Q1")
        val secondUser = Item("u2", 24, role = "user", kind = "text", text = "Q2")
        val allItems = listOf(firstUser, recent, secondUser, second)
        val chats = PagingRepository(
            initialSnapshot = ChatSnapshot(items = allItems, loading = false, hasOlder = false, verified = true),
        )
        val search = ChatSearchState()
        val jumped = mutableListOf<String>()
        val firstResolveStarted = CompletableDeferred<Unit>()
        val releaseFirstResolve = CompletableDeferred<Unit>()
        var recentRowId: String? = null
        var secondRowId: String? = null
        rule.setContent {
            val chatList = rememberChatListState()
            val lines = remember { chatLines(allItems.map(Item::asLineItem), LineOptions()).lines.asReversed() }
            val mountedKeys = remember(lines) { lines.map { it.contentKey } }
            recentRowId = searchTarget(lines, recent.id)?.rowId
            secondRowId = searchTarget(lines, second.id)?.rowId
            ChatListEffects(chatList, mountedKeys, ready = true, entry = null, hasOlder = false,
                loadingOlder = false, onFreeze = {}, onFollow = {}, loadOlder = {})
            ChatMessageJump(
                key = key,
                repository = chats,
                list = chatList,
                lines = lines,
                hasOlder = false,
                loading = false,
                search = search,
                onItem = {},
                onNotice = {},
                navigationKey = { rowId ->
                    if (rowId == recentRowId) {
                        firstResolveStarted.complete(Unit)
                        releaseFirstResolve.await()
                    }
                    rowId
                },
                onJumpToRow = { jumped += it },
                listKeys = mountedKeys,
            )
            ChatList(chatList, Modifier.fillMaxSize()) {
                items(mountedKeys, key = { it }) { Text(it) }
            }
        }
        rule.waitForIdle()
        requestJump(itemId = recent.id)
        rule.waitUntil(3_000) { firstResolveStarted.isCompleted }

        // Supersede Jump A with Jump B before Jump A finishes resolving/scrolling.
        requestJump(itemId = second.id)
        releaseFirstResolve.complete(Unit)
        rule.waitUntil(3_000) { search.highlight == secondRowId && secondRowId != null }
        rule.waitForIdle()

        assertEquals(secondRowId, search.highlight)
        assertEquals("superseded jump must never mark old target read", listOf(secondRowId), jumped)
    }

    @Test fun frozenTimelineWindowWithheldTargetExitsCleanlyAndAllowsLaterJump() {
        val withheld = Item("withheld-newer", 30, role = "assistant", kind = "text", text = "Withheld newer reply")
        val chats = PagingRepository(
            initialSnapshot = ChatSnapshot(
                items = listOf(recent, withheld),
                loading = false,
                hasOlder = false,
                verified = true,
            ),
        )
        val notices = mutableListOf<String>()
        val search = ChatSearchState()
        val jumped = mutableListOf<String>()
        var frozen by mutableStateOf(true)
        var withheldRowId: String? = null
        rule.setContent {
            val chatList = rememberChatListState()
            val projectedItems = if (frozen) listOf(recent) else listOf(recent, withheld)
            val projectedSnap = ChatSnapshot(
                items = projectedItems,
                loading = false,
                hasOlder = false,
                verified = true,
            )
            val lines = remember(projectedItems) {
                chatLines(projectedItems.map(Item::asLineItem), LineOptions()).lines.asReversed()
            }
            val mountedKeys = remember(lines) { lines.map { it.contentKey } }
            withheldRowId = searchTarget(lines, withheld.id)?.rowId
            ChatListEffects(chatList, mountedKeys, ready = true, entry = null, hasOlder = false,
                loadingOlder = false, onFreeze = {}, onFollow = {}, loadOlder = {})
            ChatMessageJump(
                key = key,
                repository = chats,
                list = chatList,
                lines = lines,
                hasOlder = false,
                loading = false,
                search = search,
                onItem = {},
                onNotice = { notices += it },
                onJumpToRow = { jumped += it },
                listKeys = mountedKeys,
                projectedSnapshot = projectedSnap,
                projectedCurrent = true,
            )
            ChatList(chatList, Modifier.fillMaxSize()) {
                items(mountedKeys, key = { it }) { Text(it) }
            }
        }
        rule.waitForIdle()
        // While timeline is frozen, jumping to a withheld newer message must not hang forever.
        requestJump(itemId = withheld.id)
        rule.waitUntil(3_000) { notices.size == 1 }
        rule.waitForIdle()
        assertEquals("The linked message isn't in this conversation any more", notices.single())

        // Once timeline unfreezes, re-requesting the same jump succeeds cleanly.
        rule.runOnIdle { frozen = false; Snapshot.sendApplyNotifications() }
        rule.waitForIdle()
        requestJump(itemId = withheld.id)
        rule.waitUntil(3_000) { search.highlight == withheldRowId && withheldRowId != null }
        rule.waitForIdle()
        assertEquals(listOf(withheldRowId), jumped)
    }

    @Test fun reusedEngineSessionJumpToEarlierRunExitsCleanlyWithoutHanging() {
        val feedback = RecordingFeedback()
        val engineHistory = listOf(
            EngineLeg(key.sessionId, "claude", "2026-11-20T10:00:03Z"),
            EngineLeg("codex-thread", "codex", "2026-11-20T10:00:06Z"),
        )
        val earlierRun = Item("same", 2, "2026-11-20T10:00:02Z", role = "user", kind = "text", text = "Earlier Claude run")
        val boundary = Item("boundary", 3, "2026-11-20T10:00:06Z", role = "user", kind = "text", text = "Cutoff boundary")
        val untimed = Item("untimed", 4, null, role = "user", kind = "text", text = "Untimed earlier")
        val currentRun = Item("latest", 7, "2026-11-20T10:00:07Z", role = "assistant", kind = "text", text = "Recent reply")
        val chats = PagingRepository(
            initialSnapshot = ChatSnapshot(
                items = listOf(earlierRun, boundary, untimed, currentRun),
                loading = false,
                hasOlder = true,
                verified = true,
                olderBoundaryKnown = true,
            ),
        )
        showChat(chats, feedback = feedback, engineHistory = engineHistory)
        requestJump(itemId = earlierRun.id)

        rule.waitUntil(3_000) { feedback.notices.isNotEmpty() }
        rule.waitForIdle()
        assertEquals(
            "The linked message isn't in this conversation any more",
            feedback.notices.single().message,
        )
        assertNull("must not offer a dead retry button", feedback.notices.single().action)
        assertEquals("must not page live repo for an earlier engine run", 0, chats.attempts)
    }

    @Test fun stalePageHasOlderFalseRetryAfterLoadOlderFailureIssuesRealLoadOlder() {
        val feedback = RecordingFeedback()
        val chats = PagingRepository { attempt ->
            snapshot.value = snapshot.value.copy(loadingOlder = true, error = null)
            if (attempt == 1) {
                snapshot.value = snapshot.value.copy(
                    hasOlder = true,
                    loadingOlder = false,
                    error = "gateway timeout",
                )
            } else {
                snapshot.value = snapshot.value.copy(
                    items = listOf(older) + snapshot.value.items,
                    hasOlder = false,
                    loadingOlder = false,
                    error = null,
                )
            }
        }
        val search = ChatSearchState()
        val jumped = mutableListOf<String>()
        var currentItems by mutableStateOf(listOf(recent))
        rule.setContent {
            val chatList = rememberChatListState()
            val openWork = chatList.expanded
            val lines = remember(currentItems, openWork) {
                chatLines(currentItems.map(Item::asLineItem), LineOptions(openWork = openWork)).lines.asReversed()
            }
            val keys = remember(lines) { lines.map { it.contentKey } }
            LaunchedEffect(chats) {
                chats.snapshot.collect { snap -> currentItems = snap.items }
            }
            ChatListEffects(chatList, keys, ready = true, entry = null, hasOlder = false, loadingOlder = false,
                onFreeze = {}, onFollow = {}, loadOlder = {})
            CompositionLocalProvider(LocalAppFeedback provides feedback) {
                ChatMessageJump(
                    key = key,
                    repository = chats,
                    list = chatList,
                    lines = lines,
                    hasOlder = false, // Stale page boundary while live repo still has older pages.
                    loading = false,
                    search = search,
                    onItem = {},
                    onNotice = {},
                    onJumpToRow = { jumped += it },
                    listKeys = keys,
                )
            }
            ChatList(chatList, Modifier.fillMaxSize()) {
                items(keys, key = { it }) { Text(it) }
            }
        }
        rule.waitForIdle()
        requestJump(itemId = older.id)

        rule.waitUntil(3_000) { feedback.notices.size == 1 }
        rule.waitForIdle()
        assertEquals(1, chats.attempts)
        val retryAction = feedback.notices.single().action
        assertNotNull("first transient failure must provide Retry action", retryAction)

        rule.runOnIdle {
            retryAction!!.run()
            Snapshot.sendApplyNotifications()
        }

        rule.waitUntil(5_000) { chats.attempts == 2 && jumped.isNotEmpty() }
        rule.waitForIdle()
        assertEquals("clicking Retry must actually invoke loadOlder", 2, chats.attempts)
        assertTrue("target row must be jumped after retry succeeds", jumped.isNotEmpty())
    }

    @Test fun pageLimitReachedWithLiveErrorExitsWithoutInvalidRetryButton() {
        val feedback = RecordingFeedback()
        val snapshot = MutableStateFlow(
            ChatSnapshot(
                items = listOf(Item("recent", 200, role = "assistant", kind = "text", text = "Recent reply")),
                loading = false,
                hasOlder = true,
                verified = true,
            ),
        )
        var attempts = 0
        var readsAfterLimit = 0
        val chats = object : ChatRepository {
            override fun observe(session: SessionKey) = kotlinx.coroutines.flow.flow {
                // First post-limit read completes attempt 20 cleanly (error = null); subsequent NotFound live check sees
                // a background sync error while hasOlder is still true.
                if (attempts == MESSAGE_JUMP_PAGE_LIMIT && ++readsAfterLimit >= 2) {
                    emit(snapshot.value.copy(error = "background sync error"))
                } else {
                    snapshot.collect { emit(it) }
                }
            }

            override suspend fun loadOlder(session: SessionKey) {
                val attempt = ++attempts
                snapshot.value = snapshot.value.copy(loadingOlder = true, error = null)
                val nextSeq = 200 - attempt
                val pageItem = Item("page-$attempt", nextSeq, role = "assistant", kind = "text", text = "Page $attempt")
                snapshot.value = snapshot.value.copy(
                    items = listOf(pageItem) + snapshot.value.items,
                    hasOlder = true,
                    loadingOlder = false,
                    error = null,
                )
            }

            override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<Item> = emptyList()
        }
        showChat(chats, feedback = feedback)
        requestJump(itemId = "beyond-20-pages")

        rule.waitUntil(10_000) { feedback.notices.isNotEmpty() }
        rule.waitForIdle()
        assertEquals(MESSAGE_JUMP_PAGE_LIMIT, attempts)
        val entry = feedback.notices.single()
        assertEquals("The linked message isn't in this conversation any more", entry.message)
        assertNull("must not offer a dead Retry button after reaching page limit", entry.action)
    }

    private fun showChat(
        chats: ChatRepository,
        feedback: AppFeedback? = null,
        sessionKey: () -> SessionKey = { key },
        waitForRecent: Boolean = true,
        engineHistory: List<EngineLeg> = emptyList(),
    ) {
        val done = Session(
            machineId = key.machineId,
            sessionId = key.sessionId,
            title = "Weather",
            status = "done",
            engineHistory = engineHistory,
        )
        val other = Session(machineId = otherKey.machineId, sessionId = otherKey.sessionId, title = "Other", status = "done")
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow(emptyList<Machine>())
            override val sessions = MutableStateFlow(listOf(done, other))
            override suspend fun refresh() = Unit
        }
        val sender = object : MessageSender {
            override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
            override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
        }
        val interactions = object : InteractionCenter {
            override val pending = MutableStateFlow(emptyList<Interaction>())
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        }

        rule.setContent {
            CompositionLocalProvider(LocalAppFeedback provides feedback) {
                ChatScreen(sessionKey(), chats, sender, interactions, sessions, onBack = {})
            }
        }
        if (waitForRecent) {
            rule.waitUntil(10_000) {
                rule.onAllNodesWithText("Recent reply", substring = true).fetchSemanticsNodes().isNotEmpty()
            }
        } else {
            rule.waitForIdle()
        }
    }

    private fun requestJump(itemId: String = older.id, targetKey: SessionKey = key) {
        rule.runOnIdle {
            MessageJumps.request(targetKey.machineId, targetKey.sessionId, itemId)
            Snapshot.sendApplyNotifications()
        }
    }

    private fun awaitOlderTarget(chats: PagingRepository) {
        try {
            rule.waitUntil(5_000) { chats.snapshot.value.items.any { it.id == older.id } }
            rule.waitUntil(5_000) { !chats.snapshot.value.loadingOlder }
            rule.waitForIdle()
        } catch (error: Throwable) {
            throw AssertionError("older page was not published; attempts=${chats.attempts} " +
                "cancelled=${chats.cancelled} snapshot=${chats.snapshot.value}", error)
        }
    }
}
