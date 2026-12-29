package persona.feature.chat

import androidx.compose.runtime.*
import androidx.compose.ui.platform.LocalResources
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.first
import persona.core.chatlist.ChatListEntry
import persona.core.chatlist.ChatListState
import persona.core.chatlist.scrollToEntry
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.LocalAppFeedback
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.EngineHistoryWindow
import persona.core.navigation.MessageJumps

/** How many older pages a hub link's message is looked for in before the chat gives up and stays at the newest. */
internal const val MESSAGE_JUMP_PAGE_LIMIT = 20

/** Bounded number of scroll attempts before giving up on an unmounted/unscrollable target key. */
internal const val MESSAGE_JUMP_SCROLL_ATTEMPT_LIMIT = 3

/** The next thing to do to land on a hub link's message (`?at=`, #2194). */
internal sealed interface MessageJumpStep {
    /** The message's row is drawn: scroll to it and light it up. */
    data class Scroll(val rowId: String) : MessageJumpStep
    /** The message sits in a closed work line: open it first. */
    data class Expand(val groups: Set<String>) : MessageJumpStep
    /** Further up than what is loaded: the next older page. */
    data object LoadOlder : MessageJumpStep
    /** Not in this conversation, or not within [MESSAGE_JUMP_PAGE_LIMIT] pages. */
    data object NotFound : MessageJumpStep
}

/** Outcome of one older-page request while searching backward for a jump target. */
internal enum class OlderPageOutcome {
    /** Older items arrived and moved the loaded history boundary further back. */
    Loaded,
    /** History reached its verified beginning without an error. */
    Exhausted,
    /** Repository closed the older-page cursor with an error (e.g. 404 history_missing); not retryable via loadOlder. */
    TerminalFailure,
    /** Transient failure or stall while older history remains available or unverified; retryable. */
    Failed,
}

/** Resolution when the current page snapshot reports [MessageJumpStep.NotFound], verified against live repository state. */
internal enum class NotFoundResolution {
    /** Live repository still has older pages within the page limit; keep paging instead of reporting gone. */
    ContinuePaging,
    /** Initial/latest page failed or is unverified with no older cursor; retry via [ChatRepository.retryLatest]. */
    RetryLatest,
    /** Older-page cursor still exists but failed; retry via [ChatRepository.loadOlder]. */
    RetryOlder,
    /** Older history cursor was terminally closed with an error (e.g. 404 history_missing); finish without dead retry. */
    TerminalUnavailable,
    /** Verified end of history (or page limit reached) with no error; target is genuinely gone. */
    Gone,
}

/** Which repository refresh action a retryable failure should execute when the user taps Retry. */
internal enum class JumpRetryKind {
    LoadOlder,
    RetryLatest,
}

/** Minimal boundary of a [ChatSnapshot] used to distinguish real older-page progress from failures, stalls, or terminal 404. */
internal data class PageBoundary(
    val oldestSeq: Int?,
    val oldestItemId: String?,
    val hasOlder: Boolean,
    val error: String?,
    val verified: Boolean,
    val anchored: Boolean = verified,
    val pageError: String? = null,
    val itemsEmpty: Boolean = oldestSeq == null,
)

internal fun ChatSnapshot.toPageBoundary(): PageBoundary {
    val oldest = items.minByOrNull { it.seq }
    return PageBoundary(
        oldestSeq = oldest?.seq,
        oldestItemId = oldest?.id,
        hasOlder = hasOlder,
        error = error,
        verified = verified,
        anchored = anchored,
        pageError = pageError,
        itemsEmpty = items.isEmpty(),
    )
}

internal fun hasOlderPageProgressed(before: PageBoundary, after: PageBoundary): Boolean {
    val beforeOldest = before.oldestSeq
    val afterOldest = after.oldestSeq
    if (afterOldest != null && (beforeOldest == null || afterOldest < beforeOldest)) return true
    if (afterOldest == beforeOldest && after.oldestItemId != null && after.oldestItemId != before.oldestItemId) return true
    return false
}

internal fun classifyOlderPageOutcome(before: PageBoundary, after: PageBoundary): OlderPageOutcome {
    if (after.error != null) {
        if (!after.hasOlder && after.verified && after.anchored && after.pageError == null && !after.itemsEmpty) {
            return OlderPageOutcome.TerminalFailure
        }
        return OlderPageOutcome.Failed
    }
    if (hasOlderPageProgressed(before, after)) return OlderPageOutcome.Loaded
    if (!after.hasOlder && after.verified) return OlderPageOutcome.Exhausted
    return OlderPageOutcome.Failed
}

internal fun classifyNotFoundLiveSnapshot(
    live: PageBoundary,
    viewingHistory: Boolean,
    pagesLoaded: Int,
): NotFoundResolution {
    if (viewingHistory) return NotFoundResolution.Gone
    val needsLatestRefresh = !live.verified || !live.anchored || live.pageError != null ||
        (live.error != null && !live.hasOlder && live.itemsEmpty)
    if (needsLatestRefresh) return NotFoundResolution.RetryLatest
    if (live.error != null) {
        return when {
            live.hasOlder && pagesLoaded < MESSAGE_JUMP_PAGE_LIMIT -> NotFoundResolution.RetryOlder
            live.hasOlder -> NotFoundResolution.Gone
            else -> NotFoundResolution.TerminalUnavailable
        }
    }
    if (live.hasOlder && pagesLoaded < MESSAGE_JUMP_PAGE_LIMIT) return NotFoundResolution.ContinuePaging
    return NotFoundResolution.Gone
}

/**
 * True once the UI's projected lines reflect at least [expected]'s loaded older boundary. Prevents premature
 * [MessageJumpStep.NotFound] during async projection while never waiting indefinitely for rows projection hides
 * (withdrawn sibling attachments, stripped feedback, or items withheld by a frozen timeline window).
 */
internal fun isProjectionCaughtUp(
    expected: PageBoundary,
    projected: PageBoundary?,
    projectedCurrent: Boolean,
    viewingHistory: Boolean,
): Boolean {
    if (viewingHistory) return projectedCurrent
    if (!projectedCurrent) return false
    if (projected == null) return true
    val expectedOldest = expected.oldestSeq
    val projectedOldest = projected.oldestSeq
    val oldestCaughtUp = when {
        expectedOldest == null -> true
        projectedOldest == null -> expected.itemsEmpty
        projectedOldest < expectedOldest -> true
        projectedOldest > expectedOldest -> false
        else -> expected.oldestItemId == null || projected.oldestItemId == expected.oldestItemId
    }
    if (!oldestCaughtUp) return false
    if (!expected.hasOlder && projected.hasOlder) return false
    return true
}

/**
 * Picks the mounted list key for [rowId]: prefers [resolvedKey] (such as a virtualized long-reply tile), falls back
 * to [rowId] itself (whole-reply mode during forward picking or text selection), or any mounted key whose
 * [transcriptLineKey] equals [rowId]. Returns null when [listKeys] is non-empty and none match.
 */
internal fun resolveJumpScrollKey(rowId: String, resolvedKey: String, listKeys: List<String>): String? {
    if (listKeys.isEmpty()) return resolvedKey
    if (resolvedKey in listKeys) return resolvedKey
    if (rowId in listKeys) return rowId
    return listKeys.firstOrNull { transcriptLineKey(it) == rowId }
}

internal enum class MessageJumpPhase {
    Idle,
    Searching,
    Failed,
}

/** Request-generation isolated state for an in-flight or retryable chat message jump. */
internal data class MessageJumpState(
    val key: SessionKey? = null,
    val itemId: String? = null,
    val generation: Long = 0L,
    val pagesLoaded: Int = 0,
    val phase: MessageJumpPhase = MessageJumpPhase.Idle,
    val retryKind: JumpRetryKind? = null,
    val pendingRetryAction: JumpRetryKind? = null,
) {
    fun isActive(expectedKey: SessionKey, expectedGeneration: Long): Boolean =
        phase == MessageJumpPhase.Searching && key == expectedKey && generation == expectedGeneration && itemId != null

    fun isActiveForTarget(expectedKey: SessionKey, expectedGeneration: Long, expectedItemId: String): Boolean =
        isActive(expectedKey, expectedGeneration) && itemId == expectedItemId

    fun start(targetKey: SessionKey, targetItemId: String): MessageJumpState {
        if (phase == MessageJumpPhase.Searching && key == targetKey && itemId == targetItemId) return this
        val resumingFailed = phase == MessageJumpPhase.Failed && key == targetKey && itemId == targetItemId
        return MessageJumpState(
            key = targetKey,
            itemId = targetItemId,
            generation = generation + 1L,
            pagesLoaded = if (resumingFailed) pagesLoaded else 0,
            phase = MessageJumpPhase.Searching,
            retryKind = null,
            pendingRetryAction = if (resumingFailed) retryKind else null,
        )
    }

    fun recordPageLoaded(expectedKey: SessionKey, expectedGeneration: Long): MessageJumpState {
        if (!isActive(expectedKey, expectedGeneration)) return this
        return copy(pagesLoaded = pagesLoaded + 1)
    }

    fun consumeRetryAction(expectedKey: SessionKey, expectedGeneration: Long): MessageJumpState {
        if (!isActive(expectedKey, expectedGeneration) || pendingRetryAction == null) return this
        return copy(pendingRetryAction = null)
    }

    fun fail(
        expectedKey: SessionKey,
        expectedGeneration: Long,
        kind: JumpRetryKind = JumpRetryKind.LoadOlder,
    ): MessageJumpState {
        if (!isActive(expectedKey, expectedGeneration)) return this
        return copy(phase = MessageJumpPhase.Failed, retryKind = kind, pendingRetryAction = null)
    }

    fun retry(expectedKey: SessionKey, expectedGeneration: Long): MessageJumpState {
        if (phase != MessageJumpPhase.Failed || key != expectedKey || generation != expectedGeneration || itemId == null) {
            return this
        }
        return copy(
            generation = generation + 1L,
            phase = MessageJumpPhase.Searching,
            pendingRetryAction = retryKind,
            retryKind = null,
        )
    }

    fun complete(expectedKey: SessionKey, expectedGeneration: Long): MessageJumpState {
        if (!isActive(expectedKey, expectedGeneration)) return this
        return MessageJumpState(generation = generation + 1L, phase = MessageJumpPhase.Idle)
    }

    fun cancel(): MessageJumpState {
        if (phase == MessageJumpPhase.Idle && key == null && itemId == null && pagesLoaded == 0 &&
            retryKind == null && pendingRetryAction == null) {
            return this
        }
        return MessageJumpState(generation = generation + 1L, phase = MessageJumpPhase.Idle)
    }
}

private data class MessageJumpSnapshot(
    val lines: List<ChatLine>, val expanded: Set<String>, val hasOlder: Boolean, val ready: Boolean, val pages: Int,
    val canonicalItemIds: Map<String, String> = emptyMap(),
)

private fun ChatSnapshot.containsJumpTarget(itemId: String): Boolean {
    val displayId = canonicalItemIds.displayItemId(itemId)
    return items.any { (it.id == displayId || it.id == itemId) && !it.withdrawn }
}

/** Where [itemId] is in [lines] (as chat search finds a hit), given what is open and what is left to load. */
internal fun messageJumpStep(
    lines: List<ChatLine>, itemId: String, expanded: Set<String>, hasOlder: Boolean, pages: Int,
    canonicalItemIds: Map<String, String> = emptyMap(),
): MessageJumpStep {
    val displayId = canonicalItemIds.displayItemId(itemId)
    val target = searchTarget(lines, displayId) ?: return if (hasOlder && pages < MESSAGE_JUMP_PAGE_LIMIT) MessageJumpStep.LoadOlder
        else MessageJumpStep.NotFound
    if (!expanded.containsAll(target.expand)) return MessageJumpStep.Expand(expanded + target.expand)
    return MessageJumpStep.Scroll(target.rowId)
}

/**
 * Lands on the message a hub link named for this conversation ([MessageJumps]): taken when the page opens or, already
 * open, when the link is tapped; brought to the top and lit up like a search hit ([ChatSearchState.highlight]). Not
 * found, the chat stays where it is (the newest) and says so in [onNotice]. When an older page fails to load, paging
 * stops immediately and surfaces a retryable error without misreporting the message as deleted.
 */
@Composable
internal fun ChatMessageJump(
    key: SessionKey, repository: ChatRepository, list: ChatListState, lines: List<ChatLine>,
    hasOlder: Boolean, loading: Boolean, search: ChatSearchState, onItem: (String?) -> Unit, onNotice: (String) -> Unit,
    canonicalItemIds: Map<String, String> = emptyMap(),
    navigationKey: suspend (String) -> String = { it },
    onJumpToRow: ((String) -> Unit)? = null,
    listKeys: List<String> = emptyList(),
    projectedSnapshot: ChatSnapshot? = null,
    projectedCurrent: Boolean = true,
    viewingHistory: Boolean = false,
    engineWindows: List<EngineHistoryWindow> = emptyList(),
) {
    val res = LocalResources.current
    val feedback = LocalAppFeedback.current
    var state by remember { mutableStateOf(MessageJumpState()) }
    val currentOnItem by rememberUpdatedState(onItem)
    val currentOnNotice by rememberUpdatedState(onNotice)
    val currentFeedback by rememberUpdatedState(feedback)
    val resolve by rememberUpdatedState(navigationKey)
    val jumpRead by rememberUpdatedState(onJumpToRow)
    val currentLines by rememberUpdatedState(lines)
    val currentHasOlder by rememberUpdatedState(hasOlder)
    val currentLoading by rememberUpdatedState(loading)
    val currentCanonicalItemIds by rememberUpdatedState(canonicalItemIds)
    val currentListKeys by rememberUpdatedState(listKeys)
    val currentProjectedBoundary by rememberUpdatedState(projectedSnapshot?.toPageBoundary())
    val currentProjectedCurrent by rememberUpdatedState(projectedCurrent)
    val currentViewingHistory by rememberUpdatedState(viewingHistory)
    val currentEngineWindows by rememberUpdatedState(engineWindows)

    fun scopeSnapshot(raw: ChatSnapshot): ChatSnapshot = currentEngineSnapshot(raw, currentEngineWindows)

    fun finishJump(expectedKey: SessionKey, expectedGeneration: Long) {
        val completed = state.complete(expectedKey, expectedGeneration)
        if (completed !== state) {
            state = completed
            currentOnItem(null)
        }
    }

    fun finishWithUnavailable(expectedKey: SessionKey, expectedGeneration: Long) {
        val completed = state.complete(expectedKey, expectedGeneration)
        if (completed === state) return
        state = completed
        currentOnItem(null)
        val message = res.getString(R.string.chat_items_error_unavailable)
        if (currentFeedback?.notice(message, FeedbackStyle.Error) != true) currentOnNotice(message)
    }

    fun pauseForRetry(expectedKey: SessionKey, expectedGeneration: Long, kind: JumpRetryKind = JumpRetryKind.LoadOlder) {
        val failed = state.fail(expectedKey, expectedGeneration, kind)
        if (failed === state) return
        state = failed
        val message = res.getString(R.string.chat_search_older_failed)
        val retryLabel = res.getString(R.string.chat_link_retry)
        val shownByFeedback = currentFeedback?.notice(
            message,
            FeedbackAction(retryLabel) {
                val retried = state.retry(expectedKey, expectedGeneration)
                if (retried !== state) {
                    state = retried
                    currentOnItem(retried.itemId)
                }
            },
            FeedbackStyle.Error,
        ) == true
        if (!shownByFeedback) currentOnNotice(message)
    }

    suspend fun awaitProjectionFor(expected: PageBoundary, expectedGeneration: Long) {
        if (currentProjectedBoundary == null) {
            withFrameNanos { }
            return
        }
        snapshotFlow {
            !state.isActive(key, expectedGeneration) ||
                (list.restored && !currentLoading &&
                    isProjectionCaughtUp(
                        expected = expected,
                        projected = currentProjectedBoundary,
                        projectedCurrent = currentProjectedCurrent,
                        viewingHistory = currentViewingHistory,
                    ))
        }.first { it }
    }

    suspend fun settleHiddenOrVisibleTarget(
        expected: PageBoundary,
        expectedGeneration: Long,
        targetId: String,
    ): Boolean {
        awaitProjectionFor(expected, expectedGeneration)
        if (!state.isActiveForTarget(key, expectedGeneration, targetId)) return true
        if (searchTarget(currentLines, currentCanonicalItemIds.displayItemId(targetId)) != null) return false
        // Allow one composition frame for `onItem(targetId)` reveals to propagate before concluding the row is hidden.
        withFrameNanos { }
        awaitProjectionFor(expected, expectedGeneration)
        if (!state.isActiveForTarget(key, expectedGeneration, targetId)) return true
        if (searchTarget(currentLines, currentCanonicalItemIds.displayItemId(targetId)) != null) return false
        currentOnNotice(res.getString(R.string.chat_link_message_gone))
        finishJump(key, expectedGeneration)
        return true
    }

    suspend fun loadOneOlderPage(
        beforeSnapshot: ChatSnapshot,
        expectedGeneration: Long,
        targetId: String,
    ): Boolean {
        val before = beforeSnapshot.toPageBoundary()
        if (beforeSnapshot.containsJumpTarget(targetId)) {
            return settleHiddenOrVisibleTarget(before, expectedGeneration, targetId)
        }
        if (!before.hasOlder && before.verified && before.error == null) {
            awaitProjectionFor(before, expectedGeneration)
            return false
        }
        var afterSnapshot: ChatSnapshot? = null
        val outcome = try {
            repository.loadOlder(key)
            val loaded = scopeSnapshot(repository.observe(key).first { !it.loadingOlder })
            afterSnapshot = loaded
            classifyOlderPageOutcome(before, loaded.toPageBoundary())
        } catch (e: CancellationException) {
            throw e
        } catch (_: Exception) {
            OlderPageOutcome.Failed
        }
        if (!state.isActiveForTarget(key, expectedGeneration, targetId)) return true

        when (outcome) {
            OlderPageOutcome.Failed -> {
                pauseForRetry(key, expectedGeneration, JumpRetryKind.LoadOlder)
                return true
            }
            OlderPageOutcome.TerminalFailure -> {
                finishWithUnavailable(key, expectedGeneration)
                return true
            }
            OlderPageOutcome.Loaded, OlderPageOutcome.Exhausted -> {
                val updated = state.recordPageLoaded(key, expectedGeneration)
                if (updated === state) return true
                state = updated
                val settled = afterSnapshot
                if (settled != null && settled.containsJumpTarget(targetId)) {
                    return settleHiddenOrVisibleTarget(settled.toPageBoundary(), expectedGeneration, targetId)
                }
                val historyExhausted = outcome == OlderPageOutcome.Exhausted || (settled != null && !settled.hasOlder)
                if (historyExhausted && settled != null) {
                    awaitProjectionFor(settled.toPageBoundary(), expectedGeneration)
                } else {
                    withFrameNanos { }
                }
                return false
            }
        }
    }

    LaunchedEffect(key) {
        if (state.key != null && state.key != key) {
            state = state.cancel()
            currentOnItem(null)
        }
        snapshotFlow { MessageJumps.pending }.collect { pending ->
            if (pending == null) return@collect
            MessageJumps.take(key.machineId, key.sessionId)?.let { requestedItem ->
                val started = state.start(key, requestedItem)
                if (started !== state) {
                    state = started
                    currentOnItem(requestedItem)
                }
            }
        }
    }

    DisposableEffect(Unit) {
        onDispose {
            state = state.cancel()
            currentOnItem(null)
        }
    }

    val activeGeneration = state.generation.takeIf { state.phase == MessageJumpPhase.Searching && state.key == key }
    LaunchedEffect(activeGeneration, key, repository, list, search) {
        val expectedGeneration = activeGeneration ?: return@LaunchedEffect
        val id = state.itemId ?: return@LaunchedEffect
        var scrollAttempts = 0

        when (state.pendingRetryAction) {
            JumpRetryKind.RetryLatest -> {
                state = state.consumeRetryAction(key, expectedGeneration)
                val refreshed = try {
                    repository.retryLatest(key)
                    scopeSnapshot(repository.observe(key).first { !it.loading && !it.retrying })
                } catch (e: CancellationException) {
                    throw e
                } catch (_: Exception) {
                    null
                }
                if (!state.isActiveForTarget(key, expectedGeneration, id)) return@LaunchedEffect
                if (refreshed == null) {
                    pauseForRetry(key, expectedGeneration, JumpRetryKind.RetryLatest)
                    return@LaunchedEffect
                }
                val boundary = refreshed.toPageBoundary()
                if (refreshed.containsJumpTarget(id)) {
                    if (settleHiddenOrVisibleTarget(boundary, expectedGeneration, id)) return@LaunchedEffect
                } else {
                    when (classifyNotFoundLiveSnapshot(boundary, currentViewingHistory, state.pagesLoaded)) {
                        NotFoundResolution.RetryLatest -> {
                            pauseForRetry(key, expectedGeneration, JumpRetryKind.RetryLatest)
                            return@LaunchedEffect
                        }
                        NotFoundResolution.RetryOlder -> {
                            pauseForRetry(key, expectedGeneration, JumpRetryKind.LoadOlder)
                            return@LaunchedEffect
                        }
                        NotFoundResolution.TerminalUnavailable -> {
                            finishWithUnavailable(key, expectedGeneration)
                            return@LaunchedEffect
                        }
                        NotFoundResolution.ContinuePaging, NotFoundResolution.Gone -> {
                            awaitProjectionFor(boundary, expectedGeneration)
                        }
                    }
                }
            }
            JumpRetryKind.LoadOlder -> {
                state = state.consumeRetryAction(key, expectedGeneration)
                if (!currentViewingHistory && state.pagesLoaded >= MESSAGE_JUMP_PAGE_LIMIT) {
                    currentOnNotice(res.getString(R.string.chat_link_message_gone))
                    finishJump(key, expectedGeneration)
                    return@LaunchedEffect
                }
                val beforeSnapshot = try {
                    scopeSnapshot(repository.observe(key).first())
                } catch (e: CancellationException) {
                    throw e
                } catch (_: Exception) {
                    null
                }
                if (!state.isActiveForTarget(key, expectedGeneration, id)) return@LaunchedEffect
                if (beforeSnapshot == null) {
                    pauseForRetry(key, expectedGeneration, JumpRetryKind.LoadOlder)
                    return@LaunchedEffect
                }
                if (beforeSnapshot.loading || beforeSnapshot.loadingOlder) {
                    try {
                        repository.observe(key).first { !it.loading && !it.loadingOlder }
                    } catch (e: CancellationException) {
                        throw e
                    } catch (_: Exception) {
                        if (!state.isActiveForTarget(key, expectedGeneration, id)) return@LaunchedEffect
                        pauseForRetry(key, expectedGeneration, JumpRetryKind.LoadOlder)
                        return@LaunchedEffect
                    }
                } else if (!currentViewingHistory && beforeSnapshot.hasOlder && state.pagesLoaded < MESSAGE_JUMP_PAGE_LIMIT) {
                    if (loadOneOlderPage(beforeSnapshot, expectedGeneration, id)) return@LaunchedEffect
                }
            }
            null -> Unit
        }

        // Loading and lines change during a jump's own page request. Observe them without restarting (and cancelling)
        // that request; the suspending loop still waits for an unrelated load and prevents overlapping pages.
        while (state.isActiveForTarget(key, expectedGeneration, id)) {
            val snapshot = snapshotFlow {
                MessageJumpSnapshot(
                    lines = currentLines,
                    expanded = list.expanded,
                    hasOlder = currentHasOlder,
                    ready = list.restored && !currentLoading,
                    pages = state.pagesLoaded,
                    canonicalItemIds = currentCanonicalItemIds,
                )
            }.first { !state.isActiveForTarget(key, expectedGeneration, id) || it.ready }
            if (!state.isActiveForTarget(key, expectedGeneration, id)) return@LaunchedEffect

            when (val step = messageJumpStep(
                snapshot.lines, id, snapshot.expanded, snapshot.hasOlder, snapshot.pages, snapshot.canonicalItemIds,
            )) {
                MessageJumpStep.LoadOlder -> {
                    val beforeSnapshot = try {
                        scopeSnapshot(repository.observe(key).first())
                    } catch (e: CancellationException) {
                        throw e
                    } catch (_: Exception) {
                        null
                    }
                    if (!state.isActiveForTarget(key, expectedGeneration, id)) return@LaunchedEffect
                    if (beforeSnapshot == null) {
                        pauseForRetry(key, expectedGeneration, JumpRetryKind.LoadOlder)
                        return@LaunchedEffect
                    }
                    if (beforeSnapshot.loading || beforeSnapshot.loadingOlder) {
                        try {
                            repository.observe(key).first { !it.loading && !it.loadingOlder }
                        } catch (e: CancellationException) {
                            throw e
                        } catch (_: Exception) {
                            if (!state.isActiveForTarget(key, expectedGeneration, id)) return@LaunchedEffect
                            pauseForRetry(key, expectedGeneration, JumpRetryKind.LoadOlder)
                            return@LaunchedEffect
                        }
                        continue
                    }
                    if (loadOneOlderPage(beforeSnapshot, expectedGeneration, id)) return@LaunchedEffect
                }
                MessageJumpStep.NotFound -> {
                    val liveSnapshot = try {
                        scopeSnapshot(repository.observe(key).first())
                    } catch (e: CancellationException) {
                        throw e
                    } catch (_: Exception) {
                        null
                    }
                    if (!state.isActiveForTarget(key, expectedGeneration, id)) return@LaunchedEffect
                    if (liveSnapshot == null) {
                        pauseForRetry(key, expectedGeneration, JumpRetryKind.RetryLatest)
                        return@LaunchedEffect
                    }
                    if (liveSnapshot.loading || liveSnapshot.loadingOlder) {
                        try {
                            repository.observe(key).first { !it.loading && !it.loadingOlder }
                        } catch (e: CancellationException) {
                            throw e
                        } catch (_: Exception) {
                            if (!state.isActiveForTarget(key, expectedGeneration, id)) return@LaunchedEffect
                            pauseForRetry(key, expectedGeneration, JumpRetryKind.RetryLatest)
                            return@LaunchedEffect
                        }
                        continue
                    }
                    val liveBoundary = liveSnapshot.toPageBoundary()
                    if (!currentViewingHistory && liveSnapshot.containsJumpTarget(id)) {
                        if (settleHiddenOrVisibleTarget(liveBoundary, expectedGeneration, id)) return@LaunchedEffect
                        continue
                    }
                    when (classifyNotFoundLiveSnapshot(liveBoundary, currentViewingHistory, state.pagesLoaded)) {
                        NotFoundResolution.ContinuePaging -> {
                            if (loadOneOlderPage(liveSnapshot, expectedGeneration, id)) return@LaunchedEffect
                        }
                        NotFoundResolution.RetryLatest -> {
                            pauseForRetry(key, expectedGeneration, JumpRetryKind.RetryLatest)
                            return@LaunchedEffect
                        }
                        NotFoundResolution.RetryOlder -> {
                            pauseForRetry(key, expectedGeneration, JumpRetryKind.LoadOlder)
                            return@LaunchedEffect
                        }
                        NotFoundResolution.TerminalUnavailable -> {
                            finishWithUnavailable(key, expectedGeneration)
                            return@LaunchedEffect
                        }
                        NotFoundResolution.Gone -> {
                            currentOnNotice(res.getString(R.string.chat_link_message_gone))
                            finishJump(key, expectedGeneration)
                            return@LaunchedEffect
                        }
                    }
                }
                is MessageJumpStep.Expand -> {
                    val previousExpanded = snapshot.expanded
                    val previousLines = snapshot.lines
                    list.setExpanded(step.groups)
                    snapshotFlow {
                        !state.isActiveForTarget(key, expectedGeneration, id) ||
                            list.expanded != previousExpanded ||
                            currentLines != previousLines
                    }.first { it }
                }
                is MessageJumpStep.Scroll -> {
                    if (snapshot.lines.none { it.contentKey == step.rowId }) {
                        val previousLines = snapshot.lines
                        snapshotFlow {
                            !state.isActiveForTarget(key, expectedGeneration, id) || currentLines != previousLines
                        }.first { it }
                        continue
                    }
                    val resolvedKey = resolve(step.rowId)
                    if (!state.isActiveForTarget(key, expectedGeneration, id)) return@LaunchedEffect
                    val mountedKeys = currentListKeys
                    val scrollKey = resolveJumpScrollKey(step.rowId, resolvedKey, mountedKeys)
                    if (scrollKey == null) {
                        if (++scrollAttempts >= MESSAGE_JUMP_SCROLL_ATTEMPT_LIMIT) {
                            finishJump(key, expectedGeneration)
                            return@LaunchedEffect
                        }
                        withFrameNanos { }
                        continue
                    }
                    withFrameNanos { }
                    if (!state.isActiveForTarget(key, expectedGeneration, id)) return@LaunchedEffect
                    val scrolled = list.scrollToEntry(ChatListEntry(scrollKey), alignTop = true)
                    if (!state.isActiveForTarget(key, expectedGeneration, id)) return@LaunchedEffect
                    if (scrolled) {
                        search.highlight = step.rowId
                        jumpRead?.invoke(step.rowId)
                        finishJump(key, expectedGeneration)
                        return@LaunchedEffect
                    }
                    if (++scrollAttempts >= MESSAGE_JUMP_SCROLL_ATTEMPT_LIMIT) {
                        finishJump(key, expectedGeneration)
                        return@LaunchedEffect
                    }
                    withFrameNanos { }
                }
            }
        }
    }
}
