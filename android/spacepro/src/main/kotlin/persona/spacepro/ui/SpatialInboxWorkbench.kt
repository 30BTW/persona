package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import java.util.concurrent.atomic.AtomicBoolean
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import persona.spacepro.R
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.SpatialInboxDraftToken
import persona.spacepro.state.SpatialInboxItemDraftState
import persona.spacepro.state.SpatialInboxModel
import persona.spacepro.state.SpatialInboxThreadState
import persona.spacepro.state.SpatialInboxWorkbenchState

private const val MAX_TRACKED_EDIT_REVISIONS = 256
private const val MAX_INLINE_RECONCILE_DRAFTS = 64

private class IdentityBox<T>(@Volatile var value: T)

private class IdentityKey<T>(val value: T) {
    override fun equals(other: Any?): Boolean = other is IdentityKey<*> && other.value === value
    override fun hashCode(): Int = System.identityHashCode(value)
}

/**
 * Per-item observable composer slot stored once in Compose's persistent HAMT `SnapshotStateMap`.
 * Inserting a new key changes map size (O(1) equality check), while all subsequent text edits,
 * clears, and provenance flips mutate per-item fields directly with ZERO map replacements,
 * ZERO `AbstractMap.equals` traversals, and ZERO `HashMap` table resizes on main (R4).
 */
private class ReplyComposerSlot(
    initialText: String = "",
    var untouchedRestored: Boolean = false,
    var untouchedFailedRetryText: String? = null,
) {
    var text by mutableStateOf(initialText)
}

private fun updateComposerSlot(
    backing: androidx.compose.runtime.snapshots.SnapshotStateMap<String, ReplyComposerSlot>,
    key: String,
    text: String,
    untouchedRestored: Boolean = false,
    untouchedFailedRetryText: String? = null,
) {
    if (text.isEmpty() && !untouchedRestored && untouchedFailedRetryText == null) {
        // Removing an empty slot changes map size (N -> N - 1, O(1) equality check) and prevents
        // empty slot accumulation across the workbench lifetime (R4).
        backing.remove(key)
        return
    }
    val existing = backing[key]
    if (existing != null) {
        existing.text = text
        existing.untouchedRestored = untouchedRestored
        existing.untouchedFailedRetryText = untouchedFailedRetryText
    } else {
        backing[key] = ReplyComposerSlot(
            initialText = text,
            untouchedRestored = untouchedRestored,
            untouchedFailedRetryText = untouchedFailedRetryText,
        )
    }
}

private class ReplyDraftTextView(
    private val backing: androidx.compose.runtime.snapshots.SnapshotStateMap<String, ReplyComposerSlot>,
) : AbstractMutableMap<String, String>() {
    override fun get(key: String): String? = backing[key]?.text?.takeIf { it.isNotEmpty() }
    override fun put(key: String, value: String): String? {
        val prev = backing[key]?.text?.takeIf { it.isNotEmpty() }
        updateComposerSlot(backing, key, value, untouchedRestored = false, untouchedFailedRetryText = null)
        return prev
    }
    override fun remove(key: String): String? = backing.remove(key)?.text?.takeIf { it.isNotEmpty() }
    override fun clear() = backing.clear()
    override val size: Int get() = backing.size
    override val entries: MutableSet<MutableMap.MutableEntry<String, String>>
        get() = throw UnsupportedOperationException("Direct iteration over reply text view is unused")
}

private class UntouchedRestoredView(
    private val backing: androidx.compose.runtime.snapshots.SnapshotStateMap<String, ReplyComposerSlot>,
) : AbstractMutableSet<String>() {
    override fun contains(element: String): Boolean = backing[element]?.untouchedRestored == true
    override fun add(element: String): Boolean {
        val cur = backing[element] ?: return false
        if (cur.untouchedRestored) return false
        cur.untouchedRestored = true
        return true
    }
    override fun remove(element: String): Boolean {
        val cur = backing[element] ?: return false
        if (!cur.untouchedRestored) return false
        cur.untouchedRestored = false
        return true
    }
    override val size: Int get() = backing.size
    override fun iterator(): MutableIterator<String> =
        throw UnsupportedOperationException("Direct iteration over untouched-restored view is unused")
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialInboxWorkbench(
    items: List<InboxItemSummary>,
    doneHistory: List<InboxItemSummary>,
    doneHistoryLoading: Boolean,
    threadsByItemId: Map<String, SpatialInboxThreadState>,
    mutatingIds: Set<String>,
    inboxState: SpatialInboxWorkbenchState = SpatialInboxWorkbenchState(),
    deepCallbacks: InboxDeepCallbacks = InboxDeepCallbacks(),
    hubGeneration: Long = 0L,
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    onToggleDone: (itemId: String, done: Boolean) -> Unit,
    onLoadThread: (itemId: String, feedId: String?) -> Unit,
    onReply: (itemId: String, feedId: String?, text: String) -> Unit,
    onLoadDoneHistory: () -> Unit,
    modifier: Modifier = Modifier,
    focusItemId: String? = null,
) {
    key(hubGeneration) {
    val workbenchAlive = remember { AtomicBoolean(true) }
    DisposableEffect(Unit) {
        onDispose { workbenchAlive.set(false) }
    }
    val palette = LocalSpatialPalette.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var filter by rememberSaveable { mutableStateOf(InboxWorkbenchFilter.Open) }
    var expandedId by rememberSaveable(hubGeneration, focusItemId) { mutableStateOf(focusItemId) }
    val workbenchInstanceId = remember { SpatialInboxModel.nextInboxWorkbenchInstanceId() }
    val mountTokenSeq = remember { SpatialInboxDraftToken.currentSeq() }
    val replySlots = remember { mutableStateMapOf<String, ReplyComposerSlot>() }
    val replyDraftsView = remember(replySlots) { ReplyDraftTextView(replySlots) }
    val untouchedRestoredView = remember(replySlots) { UntouchedRestoredView(replySlots) }
    val replyEditRevisions = remember { LinkedHashMap<String, Long>() }
    val editRevisionState = remember { longArrayOf(1L, 0L) } // [0] = nextEditRevision, [1] = evictedRevisionFloor
    var expandedRevTick by remember { mutableStateOf(0L) }
    val lastSeenDraftChangeSeq = remember { longArrayOf(0L) }
    val needsLazyReconcileOnExpand = remember { AtomicBoolean(false) }
    // Referential holders avoid Compose `rememberUpdatedState` structural O(N) comparisons on main (R4).
    val latestThreadsBox = remember { IdentityBox(threadsByItemId) }.also { it.value = threadsByItemId }
    val latestDeepCallbacksBox = remember { IdentityBox(deepCallbacks) }.also { it.value = deepCallbacks }
    val latestInboxStateBox = remember { IdentityBox(inboxState) }.also { it.value = inboxState }
    val latestMutatingIdsBox = remember { IdentityBox(mutatingIds) }.also { it.value = mutatingIds }
    val currentEditRevision: (String) -> Long = remember {
        { id -> replyEditRevisions[id] ?: editRevisionState[1] }
    }
    val bumpEditRevision: (String) -> Unit = remember {
        { id ->
            val next = maxOf(editRevisionState[0], editRevisionState[1] + 1L)
            editRevisionState[0] = next + 1L
            untouchedRestoredView.remove(id)
            replyEditRevisions.remove(id)
            replyEditRevisions[id] = next
            expandedRevTick = next
            // Strictly O(1) bounded eviction in edit-recency order (read-only on get, never scanning):
            if (replyEditRevisions.size > MAX_TRACKED_EDIT_REVISIONS) {
                val it = replyEditRevisions.entries.iterator()
                if (it.hasNext()) {
                    val oldest = it.next()
                    if (oldest.value >= editRevisionState[1]) {
                        editRevisionState[1] = oldest.value + 1L
                    }
                    it.remove()
                }
            }
        }
    }
    val invalidateLocalDraft: (String) -> Unit = remember {
        { id ->
            if (workbenchAlive.get()) {
                untouchedRestoredView.remove(id)
                val latestWb = latestInboxStateBox.value
                val live = latestWb.draftsByItemId[id]
                // Wait-free O(1) per-draft invalidation before any coordinator cleanup: guarantees edits
                // never block on hubStorageLock and immediately fence retained/pending drafts across lazy remounts (R4).
                live?.guardToken?.invalidate()
                latestWb.pendingDraftTokens[id]?.invalidate()
                latestDeepCallbacksBox.value.onInvalidateDraft(id)
            }
        }
    }
    val persistFailedReplySuppression: (String) -> Unit = remember {
        { id ->
            if (workbenchAlive.get()) {
                val thread = latestThreadsBox.value[id]
                if (thread != null && !thread.failedReplyText.isNullOrEmpty()) {
                    thread.failedReplyRestoreGate.suppress()
                }
            }
        }
    }
    val requestDraft: (String, String) -> Boolean = remember(workbenchInstanceId) {
        { id, instr ->
            val curInboxState = latestInboxStateBox.value
            val existingDraft = curInboxState.draftsByItemId[id]
            val cbs = latestDeepCallbacksBox.value
            val pendingToken = curInboxState.pendingDraftTokens[id]
            val activelyDrafting = (pendingToken != null && !pendingToken.isInvalidated()) ||
                (existingDraft?.drafting == true && !existingDraft.guardToken.isInvalidated())
            if (!workbenchAlive.get() ||
                id in latestMutatingIdsBox.value ||
                id in curInboxState.actingItemIds ||
                curInboxState.bulkRunning ||
                activelyDrafting ||
                latestThreadsBox.value[id]?.replying == true
            ) {
                false
            } else {
                val baseRev = currentEditRevision(id)
                // Do NOT permanently suppress an untouched failed reply at request admission: if AI generation
                // fails (timeout/404), the untouched failed reply stays recoverable; permanent suppression runs
                // only when a replacement draft is actually applied or the user explicitly edits.
                cbs.onDraftReply(id, instr, baseRev, workbenchInstanceId)
            }
        }
    }
    val mergedItems = remember(items, doneHistory, filter) {
        if (filter == InboxWorkbenchFilter.Open || doneHistory.isEmpty()) items
        else {
            val seen = items.mapTo(HashSet(items.size)) { it.id }
            items + doneHistory.filter { it.id !in seen }
        }
    }
    val folders = remember(inboxState.folders, mergedItems) {
        SpatialInboxModel.mergedFolders(inboxState.folders, mergedItems)
    }
    val statusFiltered = remember(mergedItems, filter) { SpatialWorkbenchModel.filterInbox(mergedItems, filter) }
    // A direct link may point outside the selected folder. Scope the reveal to this visit.
    var revealOutsideFolder by remember(hubGeneration, focusItemId) {
        mutableStateOf(focusItemId != null && inboxState.folderFilter.isNotEmpty() &&
            SpatialInboxModel.filterByFolder(statusFiltered, inboxState.folderFilter).none { it.id == focusItemId })
    }
    val effectiveFolder = if (revealOutsideFolder) "" else inboxState.folderFilter
    val visible = remember(statusFiltered, effectiveFolder) {
        SpatialInboxModel.filterByFolder(statusFiltered, effectiveFolder)
    }
    val openVisibleIds = remember(visible) {
        visible.asSequence().filterNot { it.done }.map { it.id }.toList()
    }
    val listState = rememberLazyListState()

    LaunchedEffect(Unit) {
        deepCallbacks.onLoadFolders(false)
    }

    LaunchedEffect(filter) {
        if (filter == InboxWorkbenchFilter.Done) {
            onLoadDoneHistory()
        }
    }

    LaunchedEffect(filter, effectiveFolder, hubGeneration, focusItemId) {
        val index = visible.indexOfFirst { it.id == focusItemId && expandedId == focusItemId }
        listState.scrollToItem(index.coerceAtLeast(0))
    }
    LaunchedEffect(hubGeneration, focusItemId) {
        visible.firstOrNull { it.id == focusItemId && expandedId == focusItemId }?.let {
            onLoadThread(it.id, it.feedId)
        }
    }

    val runReconcile: (Map<String, SpatialInboxItemDraftState>, Set<String>?) -> Unit =
        remember(workbenchInstanceId) {
            { snapshot, candidateIds ->
                SpatialInboxModel.reconcileGeneratedDrafts(
                    draftsByItemId = snapshot,
                    appliedEpochs = null,
                    replyDrafts = replyDraftsView,
                    replyEditRevisions = replyEditRevisions,
                    untouchedRestoredDraftIds = untouchedRestoredView,
                    workbenchInstanceId = workbenchInstanceId,
                    editRevisionFloor = editRevisionState[1],
                    candidateItemIds = candidateIds,
                    mountTokenSeq = mountTokenSeq,
                    onDraftsApplied = { appliedByItemId ->
                        appliedByItemId.keys.forEach(persistFailedReplySuppression)
                        latestDeepCallbacksBox.value.onDraftsApplied(appliedByItemId)
                    },
                    onDraftsSkipped = { skippedByItemId ->
                        latestDeepCallbacksBox.value.onDiscardSkippedGeneratedDrafts(skippedByItemId)
                    },
                )
            }
        }

    // Reconcile strictly on draft-map reference changes with bounded <=64 work on main (R4)!
    val currentDraftsSnapshot = inboxState.draftsByItemId
    LaunchedEffect(hubGeneration, IdentityKey(currentDraftsSnapshot)) {
        if (!workbenchAlive.get()) return@LaunchedEffect
        val changeQuery = latestDeepCallbacksBox.value.onChangedDraftIdsForSnapshot
        if (currentDraftsSnapshot.isEmpty()) {
            needsLazyReconcileOnExpand.set(false)
            if (changeQuery != null) {
                lastSeenDraftChangeSeq[0] = changeQuery(lastSeenDraftChangeSeq[0], currentDraftsSnapshot).first
            }
            return@LaunchedEffect
        }
        if (changeQuery != null) {
            val prevSeq = lastSeenDraftChangeSeq[0]
            val (snapSeq, delta) = changeQuery(prevSeq, currentDraftsSnapshot)
            val candidateIds: Set<String>? = if (prevSeq == 0L && currentDraftsSnapshot.size > MAX_INLINE_RECONCILE_DRAFTS) {
                needsLazyReconcileOnExpand.set(true)
                expandedId?.let(::setOf) ?: emptySet()
            } else if (delta != null && delta.size <= MAX_INLINE_RECONCILE_DRAFTS) {
                delta
            } else if (delta != null || currentDraftsSnapshot.size > MAX_INLINE_RECONCILE_DRAFTS) {
                needsLazyReconcileOnExpand.set(true)
                expandedId?.let(::setOf) ?: emptySet()
            } else {
                null
            }
            if (candidateIds == null || candidateIds.isNotEmpty()) {
                runReconcile(currentDraftsSnapshot, candidateIds)
            }
            lastSeenDraftChangeSeq[0] = snapSeq
        } else if (currentDraftsSnapshot.size > MAX_INLINE_RECONCILE_DRAFTS) {
            needsLazyReconcileOnExpand.set(true)
            expandedId?.let { runReconcile(currentDraftsSnapshot, setOf(it)) }
        } else {
            runReconcile(currentDraftsSnapshot, null)
        }
    }

    LaunchedEffect(hubGeneration, expandedId) {
        val currentExpanded = expandedId
        if (!workbenchAlive.get() || currentExpanded == null || !needsLazyReconcileOnExpand.get()) return@LaunchedEffect
        runReconcile(latestInboxStateBox.value.draftsByItemId, setOf(currentExpanded))
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        WorkbenchActionToolbar(
            badge = badge,
            loading = loading || (filter == InboxWorkbenchFilter.Done && doneHistoryLoading),
            canOpenWeb = canOpenWeb,
            onRefresh = onRefresh,
            onOpenWebView = onOpenWebView,
        ) {
            WorkbenchFilterRow(
                labels = listOf(
                    stringResource(R.string.spacepro_inbox_filter_open) to (filter == InboxWorkbenchFilter.Open),
                    stringResource(R.string.spacepro_inbox_filter_done) to (filter == InboxWorkbenchFilter.Done),
                    stringResource(R.string.spacepro_inbox_filter_all) to (filter == InboxWorkbenchFilter.All),
                ),
                onSelectIndex = { idx ->
                    val next = when (idx) {
                        0 -> InboxWorkbenchFilter.Open
                        1 -> InboxWorkbenchFilter.Done
                        else -> InboxWorkbenchFilter.All
                    }
                    if (next != filter) {
                        filter = next
                        val fb = inboxState.feedback
                        if (fb != null && !fb.isError && inboxState.pendingBulkUndo == null) {
                            deepCallbacks.onDismissFeedback()
                        }
                    }
                },
            )
        }

        SpatialInboxHeaderControls(
            inboxState = if (effectiveFolder == inboxState.folderFilter) inboxState else inboxState.copy(folderFilter = effectiveFolder),
            folders = folders,
            openVisibleIds = openVisibleIds,
            filter = filter,
            callbacks = if (revealOutsideFolder) deepCallbacks.copy(
                onSelectFolderFilter = { selected ->
                    revealOutsideFolder = false
                    deepCallbacks.onSelectFolderFilter(selected)
                },
            ) else deepCallbacks,
        )

        if (inboxState.feedback != null || inboxState.pendingBulkUndo != null) {
            SpatialInboxFeedbackBanner(
                feedback = inboxState.feedback,
                undoToken = inboxState.pendingBulkUndo,
                bulkRunning = inboxState.bulkRunning,
                onUndo = deepCallbacks.onUndoBulk,
                onDismiss = deepCallbacks.onDismissFeedback,
            )
        }

        if (visible.isEmpty()) {
            WorkbenchEmptyCard(
                message = stringResource(
                    if (effectiveFolder.isNotEmpty()) R.string.spacepro_inbox_empty_folder
                    else if (filter == InboxWorkbenchFilter.Done) R.string.spacepro_inbox_empty_done
                    else R.string.spacepro_inbox_empty_open,
                ),
            )
            return
        }

        val expandedLabel = stringResource(R.string.spacepro_state_expanded)
        val collapsedLabel = stringResource(R.string.spacepro_state_collapsed)

        LazyColumn(
            state = listState,
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(bottom = 140.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            items(visible, key = { it.id }) { item ->
                val thread = threadsByItemId[item.id]
                val busy = item.id in mutatingIds || item.id in inboxState.actingItemIds || inboxState.bulkRunning
                val expanded = expandedId == item.id
                val draftState = inboxState.draftsByItemId[item.id]
                val toggleExpanded: () -> Unit = {
                    val willExpand = expandedId != item.id
                    expandedId = if (willExpand) item.id else null
                    if (willExpand) onLoadThread(item.id, item.feedId)
                }
                val progressColor = when (item.linkedProgressState) {
                    "waiting_on_you" -> palette.needsYouText
                    "stuck" -> palette.dangerAccent
                    "done_for_review" -> palette.positiveText
                    "working" -> palette.workingText
                    else -> PicoTheme.colorScheme.labelSecondary
                }
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = if (item.unread && !item.done) palette.cardSurface else palette.readingInset)
                        .border(
                            1.dp,
                            if (expanded) palette.accent.copy(alpha = 0.5f) else palette.subtleBorder,
                            RoundedCornerShape(SpatialTokens.CardRadius),
                        )
                        .spatialControlFocus(SpatialTokens.CardRadius)
                        .then(if (!expanded && !palette.isDark) Modifier.spatialHoverEffect() else Modifier)
                        .semantics { stateDescription = if (expanded) expandedLabel else collapsedLabel }
                        .clickable(role = Role.Button, onClick = toggleExpanded)
                        .padding(horizontal = 20.dp, vertical = 16.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        if (item.unread && !item.done) {
                            StatusDot(color = palette.unreadDot, size = 9.dp)
                        }
                        Text(
                            text = item.title,
                            style = spatialSubtitleStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f),
                        )
                        Button(
                            onClick = {
                                confirmHaptic()
                                playSound(if (item.done) SpatialSoundCue.On else SpatialSoundCue.Success)
                                onToggleDone(item.id, !item.done)
                            },
                            enabled = !busy,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.controlFill,
                                contentColor = palette.primaryInk,
                            ),
                        ) {
                            Text(
                                text = stringResource(
                                    if (item.done) R.string.spacepro_inbox_reopen else R.string.spacepro_inbox_mark_done,
                                ),
                                style = spatialMetaStyle(),
                                color = palette.primaryInk,
                                maxLines = 1,
                            )
                        }
                    }

                    if (item.preview.isNotBlank()) {
                        Text(
                            text = item.preview,
                            style = spatialBodyStyle(),
                            color = PicoTheme.colorScheme.labelSecondary,
                            maxLines = if (expanded) 8 else 3,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }

                    if (!item.linkedStatusLine.isNullOrBlank()) {
                        Text(
                            text = listOfNotNull(
                                item.linkedLeaderName?.takeIf(String::isNotBlank),
                                item.linkedStatusLine.takeIf(String::isNotBlank),
                            ).joinToString(" · "),
                            style = spatialMetaStyle(),
                            color = progressColor,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }

                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        val meta = listOfNotNull(
                            item.source.takeIf(String::isNotBlank),
                            item.sender?.takeIf(String::isNotBlank),
                        ).joinToString(" · ")
                        if (meta.isNotBlank()) {
                            Text(
                                text = meta,
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelTertiary,
                                maxLines = 1,
                            )
                        }
                        if (item.unread && !item.done) {
                            WorkbenchTag(stringResource(R.string.spacepro_inbox_unread), palette.positiveText)
                        }
                        item.folder?.takeIf(String::isNotBlank)?.let { folderPath ->
                            WorkbenchTag(folderPath, palette.accent)
                        }
                        if (item.suggestion != null && !item.done) {
                            WorkbenchTag(stringResource(R.string.spacepro_inbox_sug_badge), palette.workingText)
                        }
                        when (item.threadState) {
                            "merged" -> WorkbenchTag(stringResource(R.string.spacepro_inbox_thread_merged), palette.positiveText)
                            "closed" -> WorkbenchTag(stringResource(R.string.spacepro_inbox_thread_closed), PicoTheme.colorScheme.labelSecondary)
                        }
                        if (item.now == "done_superseded" || item.doneBy == "superseded") {
                            WorkbenchTag(stringResource(R.string.spacepro_inbox_done_superseded), PicoTheme.colorScheme.labelTertiary)
                        } else if (item.now == "done_aged_out" || item.doneBy == "aged_out") {
                            WorkbenchTag(stringResource(R.string.spacepro_inbox_done_aged_out), PicoTheme.colorScheme.labelTertiary)
                        }
                    }

                    if (expanded) {
                        @Suppress("UNUSED_VARIABLE")
                        val observeRevTick = expandedRevTick
                        val replyDraft = replySlots[item.id]?.text.orEmpty()
                        val renderedReplyRev = currentEditRevision(item.id)
                        val replyPlaceholder = stringResource(R.string.spacepro_inbox_reply_placeholder)
                        val failureGate = thread?.takeIf { !it.failedReplyText.isNullOrEmpty() }?.failedReplyRestoreGate
                        val failureToken = failureGate?.let(::IdentityKey)
                        val pendingToken = inboxState.pendingDraftTokens[item.id]
                        val hasPendingDraft = pendingToken != null && !pendingToken.isInvalidated()
                        val hasUnsettledGeneratedDraft = draftState != null &&
                            !draftState.guardToken.isInvalidated() &&
                            !draftState.generatedDraft.isNullOrBlank() &&
                            !draftState.guardToken.isSettledInWorkbench(workbenchInstanceId, draftState.draftEpoch)
                        val hasInFlightAiDraft = hasPendingDraft ||
                            (draftState != null && !draftState.guardToken.isInvalidated() && draftState.drafting)
                        LaunchedEffect(item.id, failureToken, thread?.replying, hasInFlightAiDraft, hasUnsettledGeneratedDraft) {
                            val failedDraft = thread?.failedReplyText
                            if (thread?.replying == true || failedDraft.isNullOrBlank() || failureGate == null) {
                                return@LaunchedEffect
                            }
                            // Check live AI draft state BEFORE claiming or suppressing the failure gate:
                            // - A produced unsettled AI draft permanently supersedes this older failure;
                            // - An in-flight AI draft merely defers restoration without suppressing recovery
                            //   so a failed AI generation still leaves the untouched failed reply recoverable.
                            val latestWb = latestInboxStateBox.value
                            val activeDraft = latestWb.draftsByItemId[item.id]
                            val livePending = latestWb.pendingDraftTokens[item.id]
                            val liveGeneratedReplacement = activeDraft != null &&
                                !activeDraft.guardToken.isInvalidated() &&
                                !activeDraft.generatedDraft.isNullOrBlank() &&
                                !activeDraft.guardToken.isSettledInWorkbench(workbenchInstanceId, activeDraft.draftEpoch)
                            if (liveGeneratedReplacement) {
                                failureGate.suppress()
                                return@LaunchedEffect
                            }
                            val liveInFlightAi = (livePending != null && !livePending.isInvalidated()) ||
                                (activeDraft != null && !activeDraft.guardToken.isInvalidated() && activeDraft.drafting)
                            if (liveInFlightAi) {
                                return@LaunchedEffect
                            }
                            if (failureGate.tryClaimAutoRestore(workbenchInstanceId)) {
                                val normalizedFailed = failedDraft.trim()
                                val curSlot = replySlots[item.id]
                                val curText = curSlot?.text.orEmpty()
                                if (curText.isBlank()) {
                                    // Keep initial restoration unsuppressed so an untouched failed reply still auto-restores
                                    // after a workbench remount; suppression is set only on edit/clear/send/replacement.
                                    updateComposerSlot(
                                        replySlots,
                                        item.id,
                                        failedDraft,
                                        untouchedRestored = false,
                                        untouchedFailedRetryText = normalizedFailed,
                                    )
                                    bumpEditRevision(item.id)
                                    invalidateLocalDraft(item.id)
                                } else if (curSlot?.untouchedFailedRetryText == normalizedFailed && curText.trim() == normalizedFailed) {
                                    // Retained untouched Retry text (using Retry's trimmed normalization) after a
                                    // consecutive failure: preserve automatic remount recovery!
                                    invalidateLocalDraft(item.id)
                                } else {
                                    failureGate.suppress()
                                }
                            }
                        }
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.canvasSurface)
                                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                .padding(14.dp),
                            verticalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            val activeSuggestion = item.suggestion?.takeIf { !item.done }
                            if (activeSuggestion != null) {
                                SpatialInboxSuggestionCard(
                                    item = item,
                                    suggestion = activeSuggestion,
                                    busy = busy,
                                    callbacks = deepCallbacks,
                                )
                            }
                            val effectiveDraftState = if (hasPendingDraft && draftState?.drafting != true) {
                                (draftState ?: SpatialInboxItemDraftState()).copy(drafting = true)
                            } else {
                                draftState
                            }
                            val replying = thread?.replying == true
                            SpatialInboxItemDeepControls(
                                item = item,
                                busy = busy,
                                draftState = effectiveDraftState,
                                folders = folders,
                                personalTodoSections = inboxState.personalTodoSectionsFor(item.manager),
                                personalTodoSectionsError = inboxState.personalTodoSectionsErrorFor(item.manager),
                                actionEpoch = inboxState.actionEpoch,
                                callbacks = deepCallbacks,
                                onRequestDraft = requestDraft,
                                draftBlocked = replying,
                            )
                            if (thread?.loading == true && thread.messages.isEmpty()) {
                                Text(
                                    text = stringResource(R.string.spacepro_inbox_thread_loading),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelSecondary,
                                )
                            } else if (thread != null && thread.messages.isNotEmpty()) {
                                thread.messages.takeLast(6).forEach { msg ->
                                    Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                                        if (msg.sender.isNotBlank()) {
                                            Text(
                                                text = msg.sender,
                                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                                color = palette.accent,
                                                maxLines = 1,
                                            )
                                        }
                                        Text(
                                            text = msg.text,
                                            style = spatialBodyStyle(),
                                            color = PicoTheme.colorScheme.labelPrimary,
                                        )
                                    }
                                }
                            }

                            if (!thread?.error.isNullOrBlank()) {
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                                ) {
                                    Text(
                                        text = localizedNotice(thread.error.orEmpty()),
                                        style = spatialMetaStyle(),
                                        color = palette.dangerAccent,
                                        modifier = Modifier.weight(1f),
                                    )
                                    val failedDraft = thread.failedReplyText
                                    val isReplyFailure = !thread.replyError.isNullOrBlank() && !failedDraft.isNullOrBlank()
                                    val retryEnabled = !replying && (
                                        !isReplyFailure ||
                                            replyDraft.isBlank() ||
                                            replyDraft.trim() == failedDraft.trim()
                                        )
                                    val retry: () -> Unit = retry@{
                                        if (!workbenchAlive.get()) return@retry
                                        if (isReplyFailure) {
                                            val liveDraft = replySlots[item.id]?.text.orEmpty()
                                            val liveRev = currentEditRevision(item.id)
                                            if (liveRev != renderedReplyRev || liveDraft != replyDraft) return@retry
                                            val normalizedFailed = failedDraft.trim()
                                            if (liveDraft.isBlank()) {
                                                // Restore failed payload visibly before retrying so a cleared field
                                                // never transmits an unseen body (`android/REVIEW.md:27-32`, U1-V2), and
                                                // rearm remount recovery for this explicitly restored draft.
                                                failureGate?.resetForRetry(workbenchInstanceId)
                                                updateComposerSlot(
                                                    replySlots,
                                                    item.id,
                                                    failedDraft,
                                                    untouchedRestored = false,
                                                    untouchedFailedRetryText = normalizedFailed,
                                                )
                                                bumpEditRevision(item.id)
                                                invalidateLocalDraft(item.id)
                                            } else if (liveDraft.trim() == normalizedFailed && !replying) {
                                                confirmHaptic()
                                                playSound(SpatialSoundCue.Success)
                                                // Keep remount recovery armed for untouched Retry (including repeated
                                                // synchronous missing-target rejections where the failure gate is reused).
                                                failureGate?.resetForRetry(workbenchInstanceId)
                                                updateComposerSlot(
                                                    replySlots,
                                                    item.id,
                                                    liveDraft,
                                                    untouchedRestored = false,
                                                    untouchedFailedRetryText = normalizedFailed,
                                                )
                                                onReply(item.id, item.feedId, failedDraft)
                                                bumpEditRevision(item.id)
                                                invalidateLocalDraft(item.id)
                                            }
                                        } else {
                                            onLoadThread(item.id, item.feedId)
                                        }
                                    }
                                    Button(
                                        onClick = retry,
                                        enabled = retryEnabled,
                                        size = ButtonDefaults.Regular,
                                        modifier = Modifier.spatialCompactHitTarget(),
                                        colors = ButtonDefaults.buttonColors(
                                            containerColor = palette.controlFill,
                                            contentColor = palette.primaryInk,
                                        ),
                                    ) {
                                        Text(stringResource(R.string.spacepro_retry), style = spatialMetaStyle(), maxLines = 1)
                                    }
                                }
                            }

                            val canSendReply = replyDraft.trim().isNotEmpty() && !replying
                            val sendMessage: () -> Unit = send@{
                                if (!workbenchAlive.get()) return@send
                                val liveDraft = replySlots[item.id]?.text.orEmpty()
                                val liveRev = currentEditRevision(item.id)
                                if (liveRev != renderedReplyRev || liveDraft != replyDraft) return@send
                                val trimmed = liveDraft.trim()
                                if (trimmed.isNotEmpty() && !replying) {
                                    confirmHaptic()
                                    playSound(SpatialSoundCue.Success)
                                    persistFailedReplySuppression(item.id)
                                    onReply(item.id, item.feedId, trimmed)
                                    updateComposerSlot(replySlots, item.id, "", untouchedRestored = false, untouchedFailedRetryText = null)
                                    bumpEditRevision(item.id)
                                    invalidateLocalDraft(item.id)
                                }
                            }
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                            ) {
                                Box(
                                    modifier = Modifier
                                        .weight(1f)
                                        .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                        .background(palette.readingInset)
                                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                        .padding(horizontal = 12.dp, vertical = 10.dp),
                                    contentAlignment = Alignment.CenterStart,
                                ) {
                                    if (replyDraft.isEmpty()) {
                                        Text(
                                            text = replyPlaceholder,
                                            style = spatialMetaStyle(),
                                            color = PicoTheme.colorScheme.labelTertiary,
                                            maxLines = 1,
                                            overflow = TextOverflow.Ellipsis,
                                        )
                                    }
                                    BasicTextField(
                                        value = replyDraft,
                                        onValueChange = { updated ->
                                            if (!workbenchAlive.get()) return@BasicTextField
                                            val previous = replySlots[item.id]?.text.orEmpty()
                                            if (updated != previous || updated != replyDraft) {
                                                updateComposerSlot(
                                                    replySlots,
                                                    item.id,
                                                    updated,
                                                    untouchedRestored = false,
                                                    untouchedFailedRetryText = null,
                                                )
                                                bumpEditRevision(item.id)
                                                invalidateLocalDraft(item.id)
                                                persistFailedReplySuppression(item.id)
                                            }
                                        },
                                        singleLine = true,
                                        textStyle = spatialBodyStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
                                        cursorBrush = SolidColor(palette.accent),
                                        keyboardOptions = KeyboardOptions(imeAction = ImeAction.Send),
                                        keyboardActions = KeyboardActions(onSend = { sendMessage() }),
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .semantics { contentDescription = replyPlaceholder },
                                    )
                                }
                                Button(
                                    onClick = sendMessage,
                                    enabled = canSendReply,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialCompactHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = if (canSendReply) palette.accent else palette.controlFill,
                                        contentColor = if (canSendReply) Color.White else palette.primaryInk,
                                    ),
                                ) {
                                    Text(
                                        text = stringResource(R.string.spacepro_send),
                                        style = spatialMetaStyle(),
                                        color = if (canSendReply) Color.White else palette.primaryInk,
                                        maxLines = 1,
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }
    }
    }
}
