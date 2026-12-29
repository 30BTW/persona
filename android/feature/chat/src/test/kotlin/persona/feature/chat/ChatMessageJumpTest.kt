package persona.feature.chat

import kotlin.random.Random
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Item
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatSnapshot
import persona.core.domain.lines.LineOptions
import persona.core.domain.lines.chatLines
import persona.core.navigation.MessageJumps

class ChatMessageJumpTest {
    private val items = listOf(
        Item("user", 30, role = "user", kind = "text", text = "开始"),
        Item("call", 31, kind = "tool_use", toolUseId = "tool", toolName = "Read"),
        Item("result", 32, kind = "tool_result", toolUseId = "tool", text = "结果"),
        Item("reply", 33, role = "assistant", kind = "text", text = "完成"),
    )
    private fun lines(open: Set<String> = emptySet()) = chatLines(items.map(Item::asLineItem), LineOptions(openWork = open)).lines

    @Test fun aDrawnMessageIsScrolledTo() {
        val step = messageJumpStep(lines(), "reply", emptySet(), hasOlder = true, pages = 0)
        assertEquals(MessageJumpStep.Scroll(searchTarget(lines(), "reply")!!.rowId), step)
    }

    @Test fun aMessageInAClosedWorkLineOpensItFirst() {
        assertEquals(MessageJumpStep.Expand(setOf("other", "w-user")),
            messageJumpStep(lines(), "result", setOf("other"), hasOlder = false, pages = 0))
        val opened = messageJumpStep(lines(setOf("w-user")), "result", setOf("w-user"), hasOlder = false, pages = 0)
        assertTrue(opened is MessageJumpStep.Scroll)
        assertTrue(lines(setOf("w-user")).any { it.id == (opened as MessageJumpStep.Scroll).rowId })
    }

    @Test fun olderPagesUpToTheLimitThenGivesUp() {
        assertEquals(MessageJumpStep.LoadOlder, messageJumpStep(lines(), "older#1", emptySet(), hasOlder = true, pages = 0))
        assertEquals(MessageJumpStep.LoadOlder, messageJumpStep(lines(), "older#1", emptySet(), hasOlder = true, pages = MESSAGE_JUMP_PAGE_LIMIT - 1))
        assertEquals(MessageJumpStep.NotFound, messageJumpStep(lines(), "older#1", emptySet(), hasOlder = true, pages = MESSAGE_JUMP_PAGE_LIMIT))
        assertEquals(MessageJumpStep.NotFound, messageJumpStep(lines(), "older#1", emptySet(), hasOlder = false, pages = 0))
    }

    @Test fun aJumpIsTakenOnceAndOnlyByItsChat() {
        MessageJumps.request("m1", "s1", "item#1")
        assertNull(MessageJumps.take("m1", "s2"))
        assertEquals("item#1", MessageJumps.take("m1", "s1"))
        assertNull(MessageJumps.take("m1", "s1"))
        assertNull(MessageJumps.pending)
    }

    @Test fun canonicalIdJumpResolvesAliasedRealtimeDisplayRow() {
        val draftId = "realtime-delta:m1/s1:1#0"
        val canonicalId = "segment:reply-1#0"
        val streamedItems = listOf(
            Item("user#0", 1, role = "user", kind = "text", text = "Question"),
            Item(draftId, 2, role = "assistant", kind = "text", text = "Streamed answer"),
        )
        val streamedLines = chatLines(streamedItems.map(Item::asLineItem), LineOptions()).lines
        val step = messageJumpStep(
            streamedLines,
            canonicalId,
            emptySet(),
            hasOlder = true,
            pages = 0,
            canonicalItemIds = mapOf(draftId to canonicalId),
        )
        assertEquals(MessageJumpStep.Scroll(searchTarget(streamedLines, draftId)!!.rowId), step)
    }

    @Test fun classifyOlderPageOutcomeDistinguishesFailureStallLoadedAndExhausted() {
        val before = ChatSnapshot(
            items = listOf(Item("m20", 20, role = "assistant", kind = "text", text = "recent")),
            loading = false,
            hasOlder = true,
            verified = true,
        ).toPageBoundary()

        // 1. Transient repository error classifies as Failed; terminal closed-cursor 404 classifies as TerminalFailure.
        assertEquals(
            OlderPageOutcome.Failed,
            classifyOlderPageOutcome(
                before,
                PageBoundary(oldestSeq = 20, oldestItemId = "m20", hasOlder = true, error = "timeout", verified = true),
            ),
        )
        assertEquals(
            OlderPageOutcome.TerminalFailure,
            classifyOlderPageOutcome(
                before,
                PageBoundary(
                    oldestSeq = 20,
                    oldestItemId = "m20",
                    hasOlder = false,
                    error = "Couldn't load earlier messages",
                    verified = true,
                    anchored = true,
                    pageError = null,
                    itemsEmpty = false,
                ),
            ),
        )
        // Unanchored or pageError initial failure is still retryable Failed, never TerminalFailure.
        assertEquals(
            OlderPageOutcome.Failed,
            classifyOlderPageOutcome(
                before,
                PageBoundary(
                    oldestSeq = null,
                    oldestItemId = null,
                    hasOlder = false,
                    error = "timeout",
                    verified = false,
                    anchored = false,
                    pageError = "timeout",
                    itemsEmpty = true,
                ),
            ),
        )

        // 2. Strictly older sequence classifies as Loaded (whether more history remains or not).
        assertEquals(
            OlderPageOutcome.Loaded,
            classifyOlderPageOutcome(
                before,
                PageBoundary(oldestSeq = 10, oldestItemId = "m10", hasOlder = true, error = null, verified = true),
            ),
        )
        assertEquals(
            OlderPageOutcome.Loaded,
            classifyOlderPageOutcome(
                before,
                PageBoundary(oldestSeq = 10, oldestItemId = "m10", hasOlder = false, error = null, verified = true),
            ),
        )

        // 3. Same sequence with a prepended older item ID classifies as Loaded.
        assertEquals(
            OlderPageOutcome.Loaded,
            classifyOlderPageOutcome(
                before,
                PageBoundary(oldestSeq = 20, oldestItemId = "m20-earlier", hasOlder = true, error = null, verified = true),
            ),
        )

        // 4. Appending a live newer message at the bottom does not fool older-page progress detection.
        val afterLiveAppend = ChatSnapshot(
            items = listOf(
                Item("m20", 20, role = "assistant", kind = "text", text = "recent"),
                Item("m21", 21, role = "assistant", kind = "text", text = "live"),
            ),
            loading = false,
            hasOlder = true,
            verified = true,
        ).toPageBoundary()
        assertFalse(hasOlderPageProgressed(before, afterLiveAppend))
        assertEquals(OlderPageOutcome.Failed, classifyOlderPageOutcome(before, afterLiveAppend))

        // 5. Verified exhaustion with no error classifies as Exhausted.
        assertEquals(
            OlderPageOutcome.Exhausted,
            classifyOlderPageOutcome(
                before,
                PageBoundary(oldestSeq = 20, oldestItemId = "m20", hasOlder = false, error = null, verified = true),
            ),
        )

        // 6. Unverified empty/disconnected snapshot with hasOlder=false classifies as Failed, not deleted.
        assertEquals(
            OlderPageOutcome.Failed,
            classifyOlderPageOutcome(
                before,
                PageBoundary(oldestSeq = 20, oldestItemId = "m20", hasOlder = false, error = null, verified = false),
            ),
        )
    }

    @Test fun classifyNotFoundLiveSnapshotCoversLiveCursorRetryLatestTerminalAndHistoryView() {
        val liveHasOlder = PageBoundary(oldestSeq = 20, oldestItemId = "m20", hasOlder = true, error = null, verified = true)
        assertEquals(
            NotFoundResolution.ContinuePaging,
            classifyNotFoundLiveSnapshot(liveHasOlder, viewingHistory = false, pagesLoaded = 0),
        )
        assertEquals(
            NotFoundResolution.Gone,
            classifyNotFoundLiveSnapshot(liveHasOlder, viewingHistory = false, pagesLoaded = MESSAGE_JUMP_PAGE_LIMIT),
        )
        assertEquals(
            NotFoundResolution.Gone,
            classifyNotFoundLiveSnapshot(liveHasOlder, viewingHistory = true, pagesLoaded = 0),
        )

        val initialFailure = PageBoundary(
            oldestSeq = null,
            oldestItemId = null,
            hasOlder = false,
            error = "sync failed",
            verified = false,
            anchored = false,
            pageError = "timeout",
            itemsEmpty = true,
        )
        assertEquals(
            NotFoundResolution.RetryLatest,
            classifyNotFoundLiveSnapshot(initialFailure, viewingHistory = false, pagesLoaded = 0),
        )

        val recoverableOlderFailure = PageBoundary(
            oldestSeq = 20,
            oldestItemId = "m20",
            hasOlder = true,
            error = "transient",
            verified = true,
            anchored = true,
        )
        assertEquals(
            NotFoundResolution.RetryOlder,
            classifyNotFoundLiveSnapshot(recoverableOlderFailure, viewingHistory = false, pagesLoaded = 1),
        )
        assertEquals(
            NotFoundResolution.Gone,
            classifyNotFoundLiveSnapshot(recoverableOlderFailure, viewingHistory = false, pagesLoaded = MESSAGE_JUMP_PAGE_LIMIT),
        )

        val terminal404 = PageBoundary(
            oldestSeq = 20,
            oldestItemId = "m20",
            hasOlder = false,
            error = "Couldn't load earlier messages",
            verified = true,
            anchored = true,
            pageError = null,
            itemsEmpty = false,
        )
        assertEquals(
            NotFoundResolution.TerminalUnavailable,
            classifyNotFoundLiveSnapshot(terminal404, viewingHistory = false, pagesLoaded = 1),
        )

        val exhausted = PageBoundary(
            oldestSeq = 10,
            oldestItemId = "m10",
            hasOlder = false,
            error = null,
            verified = true,
            anchored = true,
            itemsEmpty = false,
        )
        assertEquals(
            NotFoundResolution.Gone,
            classifyNotFoundLiveSnapshot(exhausted, viewingHistory = false, pagesLoaded = 1),
        )
    }

    @Test fun projectionCaughtUpAndScrollKeyResolutionHandleAsyncProjectionAndForwardPicking() {
        val loaded = PageBoundary(oldestSeq = 10, oldestItemId = "m10", hasOlder = false, error = null, verified = true)
        val staleProjected = PageBoundary(oldestSeq = 20, oldestItemId = "m20", hasOlder = true, error = null, verified = true)
        val caughtUpProjected = PageBoundary(oldestSeq = 10, oldestItemId = "m10", hasOlder = false, error = null, verified = true)

        assertFalse(isProjectionCaughtUp(loaded, staleProjected, projectedCurrent = true, viewingHistory = false))
        assertFalse(isProjectionCaughtUp(loaded, caughtUpProjected, projectedCurrent = false, viewingHistory = false))
        assertTrue(isProjectionCaughtUp(loaded, caughtUpProjected, projectedCurrent = true, viewingHistory = false))
        assertTrue(isProjectionCaughtUp(loaded, staleProjected, projectedCurrent = true, viewingHistory = true))

        // Virtualized normal mode mounts the tile key.
        val virtualTileKey = replyBlockKey("reply-1", part = 0, blockIndex = 0)
        assertEquals(
            virtualTileKey,
            resolveJumpScrollKey("reply-1", virtualTileKey, listOf("other", virtualTileKey)),
        )
        // Forward multi-select mode mounts the whole rowId instead of the virtual tile key.
        assertEquals(
            "reply-1",
            resolveJumpScrollKey("reply-1", virtualTileKey, listOf("other", "reply-1")),
        )
        // Text selection mounts a tile key sharing transcriptLineKey == rowId.
        val selectedTileKey = replyBlockKey("reply-1", part = 0, blockIndex = 3)
        assertEquals(
            selectedTileKey,
            resolveJumpScrollKey("reply-1", virtualTileKey, listOf("other", selectedTileKey)),
        )
        // Unmounted key returns null when listKeys is populated.
        assertNull(resolveJumpScrollKey("reply-1", virtualTileKey, listOf("other")))
        // Empty listKeys falls back to resolvedKey.
        assertEquals(virtualTileKey, resolveJumpScrollKey("reply-1", virtualTileKey, emptyList()))
    }

    @Test fun jumpStateIsolatesGenerationsPreservesBreakpointOnRetryAndResetsOnSwitch() {
        val sessionA = SessionKey("m1", "s1")
        val sessionB = SessionKey("m1", "s2")

        val s1 = MessageJumpState().start(sessionA, "old-1")
        assertEquals(MessageJumpPhase.Searching, s1.phase)
        assertEquals(1L, s1.generation)
        assertEquals(0, s1.pagesLoaded)

        // Duplicate start for the exact same active target is a no-op so in-flight paging is not cancelled.
        assertSame(s1, s1.start(sessionA, "old-1"))

        val s2 = s1.recordPageLoaded(sessionA, s1.generation)
        assertEquals(1, s2.pagesLoaded)
        assertEquals(s1.generation, s2.generation)

        val failed = s2.fail(sessionA, s2.generation)
        assertEquals(MessageJumpPhase.Failed, failed.phase)
        assertEquals(1, failed.pagesLoaded)
        assertEquals(s2.generation, failed.generation)

        // Wrong key or stale generation cannot retry.
        assertSame(failed, failed.retry(sessionB, failed.generation))
        assertSame(failed, failed.retry(sessionA, failed.generation - 1))

        // Valid retry preserves pagesLoaded breakpoint and advances generation.
        val retried = failed.retry(sessionA, failed.generation)
        assertEquals(MessageJumpPhase.Searching, retried.phase)
        assertEquals(1, retried.pagesLoaded)
        assertEquals(failed.generation + 1L, retried.generation)

        // Second tap on the old Retry button is ignored.
        assertSame(retried, retried.retry(sessionA, failed.generation))

        // Re-requesting the same item after another failure also resumes from breakpoint.
        val failedAgain = retried.fail(sessionA, retried.generation)
        val resumedByRequest = failedAgain.start(sessionA, "old-1")
        assertEquals(MessageJumpPhase.Searching, resumedByRequest.phase)
        assertEquals(1, resumedByRequest.pagesLoaded)
        assertEquals(failedAgain.generation + 1L, resumedByRequest.generation)

        // Switching target resets pagesLoaded and invalidates previous generation's mutations.
        val switched = resumedByRequest.start(sessionA, "old-2")
        assertEquals("old-2", switched.itemId)
        assertEquals(0, switched.pagesLoaded)
        assertEquals(resumedByRequest.generation + 1L, switched.generation)
        assertSame(switched, switched.fail(sessionA, resumedByRequest.generation))
        assertSame(switched, switched.recordPageLoaded(sessionA, resumedByRequest.generation))
        assertSame(switched, switched.complete(sessionA, resumedByRequest.generation))

        // Completing or cancelling returns to Idle and bumps generation.
        val cancelled = switched.cancel()
        assertEquals(MessageJumpPhase.Idle, cancelled.phase)
        assertNull(cancelled.key)
        assertNull(cancelled.itemId)
        assertEquals(0, cancelled.pagesLoaded)
        assertEquals(switched.generation + 1L, cancelled.generation)

        // RetryLatest and LoadOlder failures preserve pendingRetryAction across retry() and clear it on consumeRetryAction().
        val latestFailed = MessageJumpState().start(sessionA, "old-3").fail(sessionA, 1L, JumpRetryKind.RetryLatest)
        assertEquals(JumpRetryKind.RetryLatest, latestFailed.retryKind)
        val latestRetried = latestFailed.retry(sessionA, latestFailed.generation)
        assertEquals(JumpRetryKind.RetryLatest, latestRetried.pendingRetryAction)
        assertNull(latestRetried.retryKind)
        val consumed = latestRetried.consumeRetryAction(sessionA, latestRetried.generation)
        assertNull(consumed.pendingRetryAction)
        assertEquals(latestRetried.generation, consumed.generation)

        val olderFailed = MessageJumpState().start(sessionA, "old-4").fail(sessionA, 1L, JumpRetryKind.LoadOlder)
        val olderRetried = olderFailed.retry(sessionA, olderFailed.generation)
        assertEquals(JumpRetryKind.LoadOlder, olderRetried.pendingRetryAction)
        val olderConsumed = olderRetried.consumeRetryAction(sessionA, olderRetried.generation)
        assertNull(olderConsumed.pendingRetryAction)
    }

    @Test fun fixedSeedStateMachineMaintainsGenerationAndProgressInvariants() {
        val rng = Random(0x5EED_2026)
        val sessions = listOf(SessionKey("m1", "s1"), SessionKey("m1", "s2"))
        val targets = listOf("msg-a", "msg-b", "msg-c")
        val staleHandles = ArrayDeque<Pair<SessionKey, Long>>()

        var state = MessageJumpState()
        var expectedPagesForCurrentTarget = 0

        repeat(500) { stepIndex ->
            val prev = state
            when (rng.nextInt(8)) {
                0 -> {
                    val key = sessions[rng.nextInt(sessions.size)]
                    val item = targets[rng.nextInt(targets.size)]
                    val sameActive = prev.phase == MessageJumpPhase.Searching && prev.key == key && prev.itemId == item
                    val sameFailed = prev.phase == MessageJumpPhase.Failed && prev.key == key && prev.itemId == item
                    state = prev.start(key, item)
                    if (sameActive) {
                        assertSame("step $stepIndex", prev, state)
                    } else {
                        assertTrue("step $stepIndex must advance generation", state.generation > prev.generation)
                        assertEquals(MessageJumpPhase.Searching, state.phase)
                        assertEquals(key, state.key)
                        assertEquals(item, state.itemId)
                        expectedPagesForCurrentTarget = if (sameFailed) prev.pagesLoaded else 0
                        assertEquals(expectedPagesForCurrentTarget, state.pagesLoaded)
                        staleHandles.addLast(key to state.generation)
                        if (staleHandles.size > 16) staleHandles.removeFirst()
                    }
                }
                1 -> {
                    val key = prev.key
                    if (key != null && prev.phase == MessageJumpPhase.Searching) {
                        state = prev.recordPageLoaded(key, prev.generation)
                        expectedPagesForCurrentTarget++
                        assertEquals(expectedPagesForCurrentTarget, state.pagesLoaded)
                        assertEquals(prev.generation, state.generation)
                    }
                }
                2 -> {
                    val key = prev.key
                    if (key != null && prev.phase == MessageJumpPhase.Searching) {
                        val kind = if (rng.nextBoolean()) JumpRetryKind.LoadOlder else JumpRetryKind.RetryLatest
                        state = prev.fail(key, prev.generation, kind)
                        assertEquals(MessageJumpPhase.Failed, state.phase)
                        assertEquals(kind, state.retryKind)
                        assertNull(state.pendingRetryAction)
                        assertEquals(expectedPagesForCurrentTarget, state.pagesLoaded)
                        assertEquals(prev.generation, state.generation)
                        staleHandles.addLast(key to state.generation)
                        if (staleHandles.size > 16) staleHandles.removeFirst()
                    }
                }
                3 -> {
                    val key = prev.key
                    if (key != null && prev.phase == MessageJumpPhase.Failed) {
                        val expectedAction = prev.retryKind
                        state = prev.retry(key, prev.generation)
                        assertEquals(MessageJumpPhase.Searching, state.phase)
                        assertEquals(expectedAction, state.pendingRetryAction)
                        assertNull(state.retryKind)
                        assertEquals(expectedPagesForCurrentTarget, state.pagesLoaded)
                        assertEquals(prev.generation + 1L, state.generation)
                    }
                }
                4 -> {
                    // Attempt stale handle mutation (must never mutate if key or generation mismatches).
                    val handle = staleHandles.firstOrNull()
                    if (handle != null) {
                        val (staleKey, staleGen) = handle
                        val isCurrent = prev.key == staleKey && prev.generation == staleGen
                        if (!isCurrent) {
                            assertSame("stale recordPageLoaded", prev, prev.recordPageLoaded(staleKey, staleGen))
                            assertSame("stale fail", prev, prev.fail(staleKey, staleGen))
                            assertSame("stale retry", prev, prev.retry(staleKey, staleGen))
                            assertSame("stale complete", prev, prev.complete(staleKey, staleGen))
                        }
                    }
                }
                5 -> {
                    val key = prev.key
                    if (key != null && prev.phase == MessageJumpPhase.Searching) {
                        state = prev.complete(key, prev.generation)
                        expectedPagesForCurrentTarget = 0
                        assertEquals(MessageJumpPhase.Idle, state.phase)
                        assertTrue(state.generation > prev.generation)
                    }
                }
                6 -> {
                    state = prev.cancel()
                    expectedPagesForCurrentTarget = 0
                    assertEquals(MessageJumpPhase.Idle, state.phase)
                    if (prev.phase != MessageJumpPhase.Idle) {
                        assertTrue(state.generation > prev.generation)
                    }
                }
                else -> {
                    // Cross-session stale call must always be rejected.
                    val wrongKey = sessions.first { it != prev.key }
                    assertSame(prev, prev.fail(wrongKey, prev.generation))
                    assertSame(prev, prev.retry(wrongKey, prev.generation))
                    assertSame(prev, prev.recordPageLoaded(wrongKey, prev.generation))
                    assertSame(prev, prev.complete(wrongKey, prev.generation))
                }
            }

            // Global invariants after every transition.
            assertTrue("generation must be monotonic", state.generation >= prev.generation)
            when (state.phase) {
                MessageJumpPhase.Idle -> {
                    assertNull(state.key)
                    assertNull(state.itemId)
                    assertEquals(0, state.pagesLoaded)
                }
                MessageJumpPhase.Searching, MessageJumpPhase.Failed -> {
                    assertNotNull(state.key)
                    assertNotNull(state.itemId)
                    assertTrue(state.pagesLoaded >= 0)
                }
            }
        }
    }
}
