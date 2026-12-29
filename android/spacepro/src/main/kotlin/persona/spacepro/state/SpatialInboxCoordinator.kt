package persona.spacepro.state

import java.time.Instant
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import persona.core.contracts.InboxFolder
import persona.core.contracts.InboxFolderBy
import persona.core.contracts.InboxFolderMove
import persona.core.contracts.InboxFolders
import persona.core.contracts.api.InboxActionsTransport
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxBulkAction
import persona.core.contracts.api.InboxCreateTaskRequest
import persona.core.contracts.api.InboxDoneTarget
import persona.core.contracts.api.InboxPersonalTodoRequest
import persona.core.contracts.api.InboxSuggestionStale
import persona.core.contracts.api.RequestManager
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

/**
 * Structured outcome of `POST /api/v1/inbox/bulk` or fallback `POST /api/v1/inbox/done`,
 * preserving `unchanged` IDs (for reconciliation refresh) and retryable `failed` IDs (for Undo retry).
 */
data class SpatialInboxBulkOutcome(
    val changedIds: List<String> = emptyList(),
    val unchangedIds: List<String> = emptyList(),
    val failedIds: List<String> = emptyList(),
    val skippedCount: Int = 0,
) {
    val totalNotChanged: Int get() = skippedCount + failedIds.size
}

/**
 * Pure Kotlin helpers, wire parsers, and Demo fixtures for Wave 36 Deep Inbox Workbench
 * (collect now, AI draft reply, suggestion confirm/reject/instruct, bulk triage + undo,
 * folders filter & move, mute/unmute management, create task / personal to-do, and handoff).
 */
object SpatialInboxModel {
    private val BEARER_TOKEN_REGEX = Regex("""(?i)\bBearer\s+\S+""")

    /** Normalizes a folder filter: `""` (all), `"/"` (unfiled), or normalized folder path. */
    fun normalizeFolderFilter(raw: String): String {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return ""
        if (trimmed == InboxFolders.UNFILED_FILTER) return InboxFolders.UNFILED_FILTER
        return InboxFolders.normalizeFolder(trimmed)
    }

    /** Filters Inbox items by [folderFilter] using canonical `InboxFolders.inFolderFilter` semantics. */
    fun filterByFolder(items: List<InboxItemSummary>, folderFilter: String): List<InboxItemSummary> {
        val clean = normalizeFolderFilter(folderFilter)
        if (clean.isEmpty()) return items
        return items.filter { InboxFolders.inFolderFilter(it.folder, clean) }
    }

    /**
     * Merges server-reported [serverFolders] with folder paths observed on [items], keeping
     * non-empty normalized paths sorted with open-count rollups so folder chips stay accurate
     * even on hubs without `GET /api/v1/inbox/folders`.
     */
    fun mergedFolders(serverFolders: List<InboxFolder>, items: List<InboxItemSummary>): List<InboxFolder> {
        val byPath = LinkedHashMap<String, InboxFolder>()
        for (folder in serverFolders) {
            val norm = InboxFolders.normalizeFolder(folder.path)
            if (norm.isEmpty()) continue
            val prev = byPath[norm]
            byPath[norm] = if (prev == null) {
                InboxFolder(path = norm, count = folder.count.coerceAtLeast(0), open = folder.open.coerceAtLeast(0))
            } else {
                prev.copy(
                    count = maxOf(prev.count, folder.count.coerceAtLeast(0)),
                    open = maxOf(prev.open, folder.open.coerceAtLeast(0)),
                )
            }
        }
        val itemCounts = HashMap<String, Pair<Int, Int>>()
        for (item in items) {
            val norm = item.folder?.let(InboxFolders::normalizeFolder)?.takeIf(String::isNotEmpty) ?: continue
            val (tot, open) = itemCounts[norm] ?: (0 to 0)
            itemCounts[norm] = (tot + 1) to (open + if (!item.done) 1 else 0)
        }
        for ((path, counts) in itemCounts) {
            val prev = byPath[path]
            byPath[path] = if (prev == null) {
                InboxFolder(path = path, count = counts.first, open = counts.second)
            } else {
                prev.copy(
                    count = maxOf(prev.count, counts.first),
                    open = maxOf(prev.open, counts.second),
                )
            }
        }
        return byPath.values.sortedWith(
            compareByDescending<InboxFolder> { it.open }
                .thenBy { it.path.lowercase() },
        )
    }

    fun parseFoldersResponse(root: JsonObject): Pair<Boolean, List<InboxFolder>> {
        val enabled = (root["enabled"] as? JsonPrimitive)?.booleanOrNull == true
        val rawFolders = (root["folders"] as? JsonArray).orEmpty().mapNotNull { elem ->
            val obj = elem as? JsonObject ?: return@mapNotNull null
            val path = (obj["path"] as? JsonPrimitive)?.contentOrNull
                ?.let(InboxFolders::normalizeFolder)
                ?.takeIf(String::isNotEmpty)
                ?: return@mapNotNull null
            val count = (obj["count"] as? JsonPrimitive)?.intOrNull ?: 0
            val open = (obj["open"] as? JsonPrimitive)?.intOrNull ?: 0
            InboxFolder(path = path, count = count.coerceAtLeast(0), open = open.coerceAtLeast(0))
        }
        return enabled to rawFolders
    }

    fun parseMutesResponse(root: JsonObject, manager: String? = null): List<SpatialInboxMuteEntry> {
        val raw = (root["mutes"] as? JsonArray).orEmpty().mapNotNull { elem ->
            val obj = elem as? JsonObject ?: return@mapNotNull null
            parseSingleMute(obj, manager)
        }
        return raw.sortedByDescending { it.createdAt.orEmpty() }
    }

    fun parseSingleMute(obj: JsonObject, manager: String? = null): SpatialInboxMuteEntry? {
        val id = (obj["id"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
        if (id.isEmpty()) return null
        val source = (obj["source"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
        val sourceName = (obj["source_name"] as? JsonPrimitive)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
        val tag = (obj["tag"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
        val value = (obj["value"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
        val name = (obj["name"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty().ifEmpty { value }
        val createdAt = (obj["created_at"] as? JsonPrimitive)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
        return SpatialInboxMuteEntry(
            id = id,
            source = source,
            sourceName = sourceName,
            tag = tag,
            value = value,
            name = name,
            createdAt = createdAt,
            manager = manager?.trim()?.takeIf(String::isNotEmpty),
        )
    }

    /** Stable lookup key mapping a wire `(manager, hubId)` pair back to its local `InboxItemSummary.id`. */
    fun undoTargetKey(hubId: String, manager: String?): String {
        val normMgr = manager?.trim()
            ?.takeIf { it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER }
            .orEmpty()
        return "$normMgr\u001F$hubId"
    }

    /**
     * Extracts changed, unchanged, and retryable failed hub item IDs plus skipped count from
     * `POST /api/v1/inbox/bulk` or fallback `POST /api/v1/inbox/done`.
     * - Falls back to legacy `ids` ONLY when `changed` is absent (never when `changed: []`).
     * - Recognizes `id`, `item_id`, and `hub_id` object keys.
     * - Deduplicates overlaps across `changed`, `failed`, and `skipped` to prevent double-counting.
     */
    fun parseBulkOutcome(root: JsonObject): SpatialInboxBulkOutcome {
        fun extractIdFromElement(elem: kotlinx.serialization.json.JsonElement): String? {
            (elem as? JsonPrimitive)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
            val obj = elem as? JsonObject ?: return null
            for (field in arrayOf("id", "item_id", "hub_id")) {
                (obj[field] as? JsonPrimitive)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
            }
            return null
        }
        fun extractIdsWithMissingCount(key: String): Pair<List<String>, Int> {
            val arr = (root[key] as? JsonArray).orEmpty()
            val ids = ArrayList<String>(arr.size)
            var missing = 0
            for (elem in arr) {
                val id = extractIdFromElement(elem)
                if (id != null) ids += id else missing++
            }
            return ids.distinct() to missing
        }
        val changedIds = if (root.containsKey("changed")) {
            extractIdsWithMissingCount("changed").first
        } else {
            extractIdsWithMissingCount("ids").first
        }
        val changedSet = changedIds.toHashSet()
        val unchangedIds = extractIdsWithMissingCount("unchanged").first.filter { it !in changedSet }
        val (rawFailedIds, failedWithoutId) = extractIdsWithMissingCount("failed")
        val failedIds = rawFailedIds.filter { it !in changedSet }
        val failedSet = failedIds.toHashSet()
        val (rawSkippedIds, skippedWithoutId) = extractIdsWithMissingCount("skipped")
        val uniqueSkippedIds = rawSkippedIds.filter { it !in changedSet && it !in failedSet }
        val skippedCount = uniqueSkippedIds.size + skippedWithoutId + failedWithoutId
        return SpatialInboxBulkOutcome(
            changedIds = changedIds,
            unchangedIds = unchangedIds,
            failedIds = failedIds,
            skippedCount = skippedCount,
        )
    }

    /** App-level item IDs settled locally when muting [target] by [option] (matching `InboxMutes.mutedBy`). */
    fun mutedItemAppIds(
        items: List<InboxItemSummary>,
        target: InboxItemSummary,
        option: SpatialInboxMuteOption?,
    ): Set<String> {
        if (option == null) return setOf(target.id)
        return items.asSequence()
            .filter { item ->
                !item.done &&
                    item.manager == target.manager &&
                    item.source == target.source &&
                    item.muteOptions.any { it.tag == option.tag && it.value == option.value }
            }
            .map { it.id }
            .toSet() + target.id
    }

    private val nextWorkbenchInstanceIdSeq = java.util.concurrent.atomic.AtomicLong(1L)

    fun nextInboxWorkbenchInstanceId(): Long = nextWorkbenchInstanceIdSeq.getAndIncrement()

    /** Explicit 3-arg forwarding overload preserving source & binary compatibility with direct unit callers. */
    fun reconcileGeneratedDrafts(
        draftsByItemId: Map<String, SpatialInboxItemDraftState>,
        appliedEpochs: MutableMap<String, Long>,
        replyDrafts: MutableMap<String, String>,
    ) = reconcileGeneratedDrafts(
        draftsByItemId = draftsByItemId,
        appliedEpochs = appliedEpochs,
        replyDrafts = replyDrafts,
        replyEditRevisions = emptyMap(),
        pruneMissingAppliedEpochs = false,
    )

    /**
     * Reconciles newly generated AI drafts from [draftsByItemId] into hoisted per-item [replyDrafts].
     * When [appliedEpochs] is null and [workbenchInstanceId] is supplied, settlement is tracked
     * directly on each draft's wait-free [SpatialInboxDraftToken] with zero main-thread map growth (R4).
     */
    fun reconcileGeneratedDrafts(
        draftsByItemId: Map<String, SpatialInboxItemDraftState>,
        appliedEpochs: MutableMap<String, Long>?,
        replyDrafts: MutableMap<String, String>,
        replyEditRevisions: Map<String, Long> = emptyMap(),
        untouchedRestoredDraftIds: MutableSet<String>? = null,
        workbenchInstanceId: Long? = null,
        editRevisionFloor: Long = 0L,
        candidateItemIds: Set<String>? = null,
        mountTokenSeq: Long = 0L,
        pruneMissingAppliedEpochs: Boolean = true,
        onDraftsApplied: ((Map<String, Long>) -> Unit)? = null,
        onDraftsSkipped: ((Map<String, Long>) -> Unit)? = null,
    ) {
        if (draftsByItemId.isEmpty()) {
            appliedEpochs?.clear()
            return
        }
        if (candidateItemIds == null) {
            if (pruneMissingAppliedEpochs && appliedEpochs != null) {
                val appliedIt = appliedEpochs.entries.iterator()
                while (appliedIt.hasNext()) {
                    if (appliedIt.next().key !in draftsByItemId) appliedIt.remove()
                }
            }
        } else if (candidateItemIds.isEmpty()) {
            return
        }

        val appliedNow = LinkedHashMap<String, Long>()
        val skippedEpochs = LinkedHashMap<String, Long>()

        fun markSettled(itemId: String, draftState: SpatialInboxItemDraftState) {
            if (workbenchInstanceId != null && draftState.draftEpoch > 0L) {
                draftState.guardToken.markSettledInWorkbench(workbenchInstanceId, draftState.draftEpoch)
            }
            if (appliedEpochs != null && draftState.draftEpoch > 0L) {
                val prev = appliedEpochs[itemId] ?: 0L
                if (draftState.draftEpoch > prev) {
                    appliedEpochs[itemId] = draftState.draftEpoch
                }
            }
        }

        fun isAlreadySettled(itemId: String, draftState: SpatialInboxItemDraftState): Boolean {
            if (appliedEpochs != null) {
                return draftState.draftEpoch <= (appliedEpochs[itemId] ?: 0L)
            }
            if (draftState.draftEpoch <= 0L) return true
            return workbenchInstanceId != null &&
                draftState.guardToken.isSettledInWorkbench(workbenchInstanceId, draftState.draftEpoch)
        }

        fun processItem(itemId: String, draftState: SpatialInboxItemDraftState) {
            if (draftState.guardToken.isInvalidated()) {
                markSettled(itemId, draftState)
                return
            }
            if (draftState.drafting) {
                // On remount into a fresh untouched workbench while regeneration is still in flight,
                // restore the preserved prior cached draft into the blank composer without bumping
                // edit revisions, announcing a fresh DraftReady, or invalidating the in-flight token;
                // marking `untouchedRestored` lets the completing regeneration seamlessly replace it
                // unless the user edits or sends first.
                val cached = draftState.generatedDraft
                val fromPriorWorkbench = workbenchInstanceId != null && draftState.workbenchInstanceId != workbenchInstanceId
                if (fromPriorWorkbench &&
                    !cached.isNullOrBlank() &&
                    !isAlreadySettled(itemId, draftState) &&
                    itemId !in replyEditRevisions &&
                    replyDrafts[itemId].isNullOrBlank() &&
                    (
                        (replyEditRevisions[itemId] ?: editRevisionFloor) == 0L ||
                            (draftState.guardToken.coordinatorManaged &&
                                mountTokenSeq > 0L &&
                                draftState.guardToken.tokenSeq < mountTokenSeq)
                        )
                ) {
                    markSettled(itemId, draftState)
                    replyDrafts[itemId] = cached
                    untouchedRestoredDraftIds?.add(itemId)
                    draftState.guardToken.markRestoredInWorkbench(workbenchInstanceId, cached)
                }
                return
            }
            val generated = draftState.generatedDraft
            if (isAlreadySettled(itemId, draftState) || generated.isNullOrBlank()) {
                return
            }

            val sameWorkbench = workbenchInstanceId != null && draftState.workbenchInstanceId == workbenchInstanceId
            val currentRev = replyEditRevisions[itemId] ?: editRevisionFloor
            val untouchedInThisWb = itemId !in replyEditRevisions && (
                currentRev == 0L ||
                    (draftState.guardToken.coordinatorManaged &&
                        mountTokenSeq > 0L &&
                        draftState.guardToken.tokenSeq < mountTokenSeq)
                )
            val matchesRevision = when {
                workbenchInstanceId == null ->
                    if (draftState.baseEditRevision != null) {
                        draftState.baseEditRevision == currentRev
                    } else {
                        currentRev == 0L
                    }
                sameWorkbench && draftState.baseEditRevision != null ->
                    if (draftState.guardToken.coordinatorManaged) {
                        itemId !in replyEditRevisions || replyEditRevisions[itemId] == draftState.baseEditRevision
                    } else {
                        draftState.baseEditRevision == currentRev
                    }
                !sameWorkbench ->
                    untouchedInThisWb && (
                        replyDrafts[itemId].isNullOrBlank() ||
                            (untouchedRestoredDraftIds != null && itemId in untouchedRestoredDraftIds) ||
                            (untouchedRestoredDraftIds == null &&
                                draftState.guardToken.isUntouchedRestoredInWorkbench(workbenchInstanceId, replyDrafts[itemId]))
                        )
                else -> currentRev == 0L && replyDrafts[itemId].isNullOrBlank()
            }

            markSettled(itemId, draftState)
            if (matchesRevision) {
                replyDrafts[itemId] = generated
                if (untouchedRestoredDraftIds != null) {
                    if (!sameWorkbench) {
                        untouchedRestoredDraftIds.add(itemId)
                    } else {
                        untouchedRestoredDraftIds.remove(itemId)
                    }
                }
                appliedNow[itemId] = draftState.draftEpoch
            } else {
                // Permanently invalidate rejected terminal token so it can never resurrect on a later remount.
                draftState.guardToken.invalidate()
                skippedEpochs[itemId] = draftState.draftEpoch
            }
        }

        if (candidateItemIds != null) {
            for (itemId in candidateItemIds) {
                val draftState = draftsByItemId[itemId]
                if (draftState == null) {
                    if (pruneMissingAppliedEpochs) appliedEpochs?.remove(itemId)
                } else {
                    processItem(itemId, draftState)
                }
            }
        } else {
            draftsByItemId.forEach { (itemId, draftState) ->
                processItem(itemId, draftState)
            }
        }
        if (appliedNow.isNotEmpty()) {
            onDraftsApplied?.invoke(java.util.Collections.unmodifiableMap(appliedNow))
        }
        if (skippedEpochs.isNotEmpty()) {
            onDraftsSkipped?.invoke(java.util.Collections.unmodifiableMap(skippedEpochs))
        }
    }

    fun redactError(err: Throwable, languageTag: String): String {
        val raw = SpatialErrorFormatting.formatUserFacingError(err, languageTag)
        val withoutBearer = BEARER_TOKEN_REGEX.replace(raw, "Bearer [redacted]")
        val redacted = ShareRedact.stripHubCredentialsInText(withoutBearer).trim()
        return SpatialKnowledgeWriteModel.truncateSurrogateSafe(redacted, 320)
    }

    fun redactText(raw: String?): String? =
        raw?.trim()?.takeIf(String::isNotEmpty)?.let {
            val withoutBearer = BEARER_TOKEN_REGEX.replace(it, "Bearer [redacted]")
            SpatialKnowledgeWriteModel.truncateSurrogateSafe(
                ShareRedact.stripHubCredentialsInText(withoutBearer).trim(),
                240,
            )
        }

    /** Seeded Demo active mutes so the Muted Sources panel is immediately inspectable in Demo mode. */
    fun demoInitialMutes(now: Instant = Instant.now()): List<SpatialInboxMuteEntry> = listOf(
        SpatialInboxMuteEntry(
            id = "demo-mute-1",
            source = "github",
            sourceName = "GitHub",
            tag = "repo",
            value = "example/demo-repo",
            name = "example/demo-repo",
            createdAt = now.minusSeconds(14_400L).toString(),
        ),
    )

    /** Seeded Demo personal to-do sections for the Create Personal To-do form. */
    val demoPersonalTodoSections: List<String> = listOf("Today", "Follow-ups", "Reading")
}

/**
 * Coordinates Wave 36 Deep Inbox Workbench actions on top of [InboxAssistantTransport] and
 * [InboxActionsTransport], with strict `hubStorageLock` / `hubGen` / connection / keyed-seq
 * fencing, multi-manager `RequestManager` scoping, and full stateful Demo mode parity.
 */
internal class SpatialInboxCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeInboxTransportLocked: () -> InboxAssistantTransport?,
    private val activeInboxActionsLocked: () -> InboxActionsTransport?,
    private val onInboxChanged: (hubGen: Long) -> Unit = {},
    private val onInboxAndTodosChanged: (hubGen: Long) -> Unit = {},
    private val transportProvider: ((hubGen: Long) -> InboxAssistantTransport?)? = null,
    private val actionsProvider: ((hubGen: Long) -> InboxActionsTransport?)? = null,
    private val nowProvider: () -> Instant = { Instant.now() },
) {
    private var collectSeq: Long = 0L
    private var collectJob: Job? = null
    private var foldersSeq: Long = 0L
    private var foldersJob: Job? = null
    private var mutesSeq: Long = 0L
    private var mutesJob: Job? = null
    private var bulkSeq: Long = 0L
    private var bulkJob: Job? = null
    private val sectionsSeqs = HashMap<String, Long>()
    private val sectionsJobs = HashMap<String, Job>()
    private var keyedOpSeq: Long = 0L
    private val itemActionSeqs = HashMap<String, Long>()
    private val itemActionJobs = HashMap<String, Job>()

    internal data class PendingOffMainCleanup(
        val itemId: String,
        val expectedHubGen: Long,
        val expectedEpoch: Long?,
        val targetToken: SpatialInboxDraftToken?,
        val cancelDrafting: Boolean,
        val keepTombstone: Boolean,
    )

    internal class CoalescedItemCleanup(
        var keepTombstone: Boolean,
        var cancelDrafting: Boolean,
    ) {
        var expectedEpochs: HashSet<Long>? = null
        /** Identity-backed set so value-transparent [SpatialInboxDraftToken] instances deduplicate strictly by object identity. */
        var targetTokens: MutableSet<SpatialInboxDraftToken>? = null
        fun addEpoch(epoch: Long?) {
            if (epoch != null) (expectedEpochs ?: HashSet<Long>().also { expectedEpochs = it }).add(epoch)
        }
        fun addToken(token: SpatialInboxDraftToken?) {
            if (token != null) {
                val set = targetTokens ?: java.util.Collections.newSetFromMap(
                    java.util.IdentityHashMap<SpatialInboxDraftToken, Boolean>(),
                ).also { targetTokens = it }
                set.add(token)
            }
        }
    }

    internal fun coalesceCleanupBatch(
        batch: List<PendingOffMainCleanup>,
        snapshotGen: Long,
    ): LinkedHashMap<String, CoalescedItemCleanup> {
        val applicable = LinkedHashMap<String, CoalescedItemCleanup>()
        for (req in batch) {
            if (req.expectedHubGen != snapshotGen) continue
            val coalesced = applicable[req.itemId]
            if (coalesced == null) {
                applicable[req.itemId] = CoalescedItemCleanup(
                    keepTombstone = req.keepTombstone,
                    cancelDrafting = req.cancelDrafting,
                ).apply {
                    addEpoch(req.expectedEpoch)
                    addToken(req.targetToken)
                }
            } else {
                coalesced.cancelDrafting = coalesced.cancelDrafting || req.cancelDrafting
                coalesced.keepTombstone = coalesced.keepTombstone && req.keepTombstone
                coalesced.addEpoch(req.expectedEpoch)
                coalesced.addToken(req.targetToken)
            }
        }
        return applicable
    }

    /** Bounded step delta; `changedIds == null` signals >64 overflow for O(1) lazy reconciliation (R4). */
    private data class DraftSnapshotStep(
        val snapId: Long,
        val mapRef: java.lang.ref.WeakReference<Map<String, SpatialInboxItemDraftState>>,
        val changedIds: Set<String>?,
    )

    private var draftSeqs = HashMap<String, Long>()
    private var draftJobs = HashMap<String, Job>()
    /** Lock-free registry of active in-flight tokens (hard-capped at <= 16, pre-sized to 32 so main-thread inserts never resize, R4). */
    @Volatile
    private var activeDraftTokens = java.util.concurrent.ConcurrentHashMap<String, SpatialInboxDraftToken>(32)
    private val pendingOffMainCleanups = java.util.concurrent.ConcurrentLinkedQueue<PendingOffMainCleanup>()
    private val offMainCleanupScheduled = java.util.concurrent.atomic.AtomicBoolean(false)
    /** O(1) generation-fenced ready-draft counter replacing an unbounded HashSet on main (R4). */
    private var readyBannerGen: Long = 1L
    private var readyDraftCount: Int = 0
    /** Bounded snapshot delta ring keyed by globally unique `draftsSnapshotId` (standard Map equality preserved). */
    private var lastPublishedSnapshotId: Long = 0L
    private var oldestRetainedPrevSnapId: Long = 0L
    private val recentDraftChanges = ArrayDeque<DraftSnapshotStep>()
    private var globalDraftEpoch: Long = 0L
    private var demoMutes: MutableList<SpatialInboxMuteEntry>? = null
    private var demoMuteSeq: Int = 2
    private var demoTaskSeq: Int = 1

    private companion object {
        const val MAX_RETAINED_CLEARED_DRAFTS: Int = 32
        const val MAX_RETAINED_ERROR_DRAFTS: Int = 16
        const val MAX_INLINE_DRAFT_MAP_MUTATION: Int = 64
        const val MAX_CLEANUP_BATCH: Int = 32
        const val MAX_CONCURRENT_ACTIVE_DRAFTS: Int = 16
        const val MAX_DRAFT_CHANGE_LOG: Int = 128
        val nextDraftsSnapshotId = java.util.concurrent.atomic.AtomicLong(1L)
    }

    @Volatile
    internal var lastOffMainBatchJobForTest: Job? = null
    @Volatile
    internal var lastOffMainCleanupJobForTest: Job? = null
    @Volatile
    internal var lastOffMainApplyJobForTest: Job? = null
    @Volatile
    internal var onCleanupCommitForTest: ((chunkItemCount: Int, threadName: String) -> Unit)? = null
    @Volatile
    internal var onApplyReadyChunkForTest: ((chunkSize: Int, threadName: String) -> Unit)? = null
    @Volatile
    internal var draftIoDispatcherForTest: kotlinx.coroutines.CoroutineDispatcher? = null
    @Volatile
    internal var cleanupDispatcherForTest: kotlinx.coroutines.CoroutineDispatcher? = null

    internal fun activeDraftJobForTest(itemId: String): Job? =
        synchronized(hubStorageLock) { draftJobs[itemId.trim()] }

    internal fun readyDraftCountForTest(): Int =
        synchronized(hubStorageLock) { readyDraftCount }

    private fun claimReadySlotLocked(token: SpatialInboxDraftToken): Boolean {
        if (token.tryClaimReadySlot(readyBannerGen)) {
            readyDraftCount += 1
            return true
        }
        return false
    }

    private fun releaseReadySlotLocked(token: SpatialInboxDraftToken?): Boolean {
        if (token != null && token.tryReleaseReadySlot(readyBannerGen)) {
            readyDraftCount = (readyDraftCount - 1).coerceAtLeast(0)
            return true
        }
        return false
    }

    private fun recordDraftSnapshotLocked(
        rawMap: Map<String, SpatialInboxItemDraftState>,
        changedIds: Collection<String>,
        evictedIds: Collection<String> = emptyList(),
    ): Pair<Map<String, SpatialInboxItemDraftState>, Long> {
        val publishedMap = if (rawMap.isEmpty()) LinkedHashMap<String, SpatialInboxItemDraftState>(0) else rawMap
        val snapId = nextDraftsSnapshotId.getAndIncrement()
        val total = changedIds.size + evictedIds.size
        val delta: Set<String>? = if (total > MAX_INLINE_DRAFT_MAP_MUTATION) {
            null
        } else {
            LinkedHashSet<String>(total).apply {
                addAll(changedIds)
                addAll(evictedIds)
            }
        }
        if (recentDraftChanges.isEmpty()) {
            oldestRetainedPrevSnapId = lastPublishedSnapshotId
        }
        recentDraftChanges.addLast(DraftSnapshotStep(snapId, java.lang.ref.WeakReference(publishedMap), delta))
        while (recentDraftChanges.size > MAX_DRAFT_CHANGE_LOG) {
            oldestRetainedPrevSnapId = recentDraftChanges.removeFirst().snapId
        }
        lastPublishedSnapshotId = snapId
        return publishedMap to snapId
    }

    private fun recordDraftSnapshotLocked(
        rawMap: Map<String, SpatialInboxItemDraftState>,
        changedId: String,
        evictedIds: Collection<String> = emptyList(),
    ): Pair<Map<String, SpatialInboxItemDraftState>, Long> {
        val publishedMap = if (rawMap.isEmpty()) LinkedHashMap<String, SpatialInboxItemDraftState>(0) else rawMap
        val snapId = nextDraftsSnapshotId.getAndIncrement()
        val total = 1 + evictedIds.size
        val delta: Set<String>? = if (total > MAX_INLINE_DRAFT_MAP_MUTATION) {
            null
        } else {
            LinkedHashSet<String>(total).apply {
                add(changedId)
                addAll(evictedIds)
            }
        }
        if (recentDraftChanges.isEmpty()) {
            oldestRetainedPrevSnapId = lastPublishedSnapshotId
        }
        recentDraftChanges.addLast(DraftSnapshotStep(snapId, java.lang.ref.WeakReference(publishedMap), delta))
        while (recentDraftChanges.size > MAX_DRAFT_CHANGE_LOG) {
            oldestRetainedPrevSnapId = recentDraftChanges.removeFirst().snapId
        }
        lastPublishedSnapshotId = snapId
        return publishedMap to snapId
    }

    /**
     * Snapshot-bound O(changed) incremental change query capped strictly at [MAX_INLINE_DRAFT_MAP_MUTATION]
     * (returning `snapId to null` on overflow and `snapId to emptySet()` for empty snapshots) so main-thread
     * delta accumulation is strictly bounded (R4).
     */
    fun changedDraftIdsForSnapshot(
        afterSeq: Long,
        snapshot: Map<String, SpatialInboxItemDraftState>,
        expectedHubGen: Long? = null,
    ): Pair<Long, Set<String>?> = synchronized(hubStorageLock) {
        if (expectedHubGen != null && currentGenLocked() != expectedHubGen) {
            return@synchronized afterSeq to emptySet()
        }
        var snapId = 0L
        for (idx in recentDraftChanges.lastIndex downTo 0) {
            val step = recentDraftChanges[idx]
            if (step.mapRef.get() === snapshot) {
                snapId = step.snapId
                break
            }
        }
        if (snapId == 0L) {
            return@synchronized afterSeq to null
        }
        if (snapshot.isEmpty() || snapId == afterSeq) {
            return@synchronized snapId to emptySet()
        }
        if (afterSeq <= 0L || snapId < afterSeq || afterSeq < oldestRetainedPrevSnapId) {
            return@synchronized snapId to null
        }
        val changed = LinkedHashSet<String>()
        for (step in recentDraftChanges) {
            if (step.snapId > afterSeq && step.snapId <= snapId) {
                val stepIds = step.changedIds ?: return@synchronized snapId to null
                for (id in stepIds) {
                    if (id !in changed && changed.size >= MAX_INLINE_DRAFT_MAP_MUTATION) {
                        return@synchronized snapId to null
                    }
                    changed.add(id)
                }
            }
        }
        snapId to changed
    }

    private fun scheduleOffMainCleanup() {
        if (offMainCleanupScheduled.compareAndSet(false, true)) {
            lastOffMainCleanupJobForTest = defaultScope.launch(cleanupDispatcherForTest ?: Dispatchers.Default) {
                drainOffMainCleanups()
            }
        }
    }

    private fun drainOffMainCleanups() {
        try {
            while (true) {
                // Bound each lock-held commit chunk to <= MAX_CLEANUP_BATCH entries so large discard
                // batches never stall main-thread lock readers (R4).
                val batch = ArrayList<PendingOffMainCleanup>(MAX_CLEANUP_BATCH)
                while (batch.size < MAX_CLEANUP_BATCH) {
                    val next = pendingOffMainCleanups.poll() ?: break
                    batch += next
                }
                if (batch.isEmpty()) return
                while (true) {
                    val snapshotMap = state.value.inboxWorkbench.draftsByItemId
                    val snapshotGen = synchronized(hubStorageLock) { currentGenLocked() }
                    val applicable = coalesceCleanupBatch(batch, snapshotGen)
                    if (applicable.isEmpty()) break
                    // Build replacement map OUTSIDE hubStorageLock so large retained maps never stall lock waiters (R4).
                    var mutable: LinkedHashMap<String, SpatialInboxItemDraftState>? = null
                    val changedIds = ArrayList<String>()
                    val evictedIds = ArrayList<String>()
                    for ((id, req) in applicable) {
                        val cur = snapshotMap[id] ?: continue
                        val tokenInvalidated = cur.guardToken.isInvalidated()
                        // Fence cached-payload discard by (hubGen, any discarded epoch in batch) even when a newer
                        // regeneration transferred that cached epoch onto a fresh loading token or an older batch
                        // arrived in the same drain, while preserving the newer in-flight `drafting = true` request!
                        val matchesEpochDiscard = req.expectedEpochs?.contains(cur.draftEpoch) == true
                        if (!tokenInvalidated && !matchesEpochDiscard) continue
                        val shouldClearDrafting = tokenInvalidated && cur.drafting
                        val shouldClearGenerated = cur.generatedDraft != null && (tokenInvalidated || matchesEpochDiscard)
                        if (!shouldClearDrafting && !shouldClearGenerated) continue
                        val target = mutable ?: LinkedHashMap(snapshotMap).also { mutable = it }
                        val nextDrafting = if (tokenInvalidated) false else cur.drafting
                        if (!nextDrafting && cur.error == null && !req.keepTombstone) {
                            target.remove(id)
                        } else {
                            target.remove(id)
                            target[id] = cur.copy(
                                drafting = nextDrafting,
                                generatedDraft = null,
                                baseEditRevision = null,
                                workbenchInstanceId = null,
                            )
                        }
                        changedIds += id
                    }
                    val builtMap = mutable?.let { pruneInactiveDrafts(it, evictedOut = evictedIds) }
                    val committed = synchronized(hubStorageLock) {
                        if (currentGenLocked() != snapshotGen) return@synchronized true
                        val wb = state.value.inboxWorkbench
                        if (wb.draftsByItemId !== snapshotMap) return@synchronized false
                        var nextPending = wb.pendingDraftTokens
                        for ((id, req) in applicable) {
                            val liveEntry = snapshotMap[id]
                            val liveInvalidated = liveEntry?.guardToken?.isInvalidated() == true
                            val tok = activeDraftTokens[id]
                            if (tok != null && tok.isInvalidated()) {
                                activeDraftTokens.remove(id, tok)
                                draftJobs.remove(id)?.cancel()
                                draftSeqs.remove(id)
                            }
                            val pendingTok = nextPending[id]
                            if (pendingTok != null) {
                                val currentActive = activeDraftTokens[id]
                                if (pendingTok.isInvalidated() || currentActive == null || currentActive.isInvalidated()) {
                                    nextPending = nextPending - id
                                }
                            }
                            val clearReady = liveInvalidated ||
                                (tok != null && tok.isInvalidated()) ||
                                (liveEntry != null && req.expectedEpochs?.contains(liveEntry.draftEpoch) == true)
                            if (clearReady) {
                                releaseReadySlotLocked(liveEntry?.guardToken)
                                releaseReadySlotLocked(tok)
                                req.targetTokens?.forEach { releaseReadySlotLocked(it) }
                                val coalescedEpochs = req.expectedEpochs
                                if (liveInvalidated || coalescedEpochs == null) {
                                    liveEntry?.guardToken?.clearPendingReady()
                                    tok?.clearPendingReady()
                                    req.targetTokens?.forEach { it.clearPendingReady() }
                                } else {
                                    for (ep in coalescedEpochs) {
                                        liveEntry?.guardToken?.clearPendingReady(ep)
                                        tok?.clearPendingReady(ep)
                                        req.targetTokens?.forEach { it.clearPendingReady(ep) }
                                    }
                                }
                            }
                        }
                        val published = if (builtMap != null) {
                            recordDraftSnapshotLocked(builtMap, changedIds, evictedIds)
                        } else {
                            null
                        }
                        val nextDrafts = published?.first ?: snapshotMap
                        val nextSnapId = published?.second ?: wb.draftsSnapshotId
                        val clearBanner = readyDraftCount == 0
                        val nextFeedback = if (clearBanner && wb.feedback?.noticeKind == SpatialInboxNoticeKind.DraftReady) {
                            null
                        } else {
                            wb.feedback
                        }
                        if (nextDrafts !== snapshotMap || nextFeedback !== wb.feedback || nextPending !== wb.pendingDraftTokens) {
                            state.update { current ->
                                current.copy(
                                    inboxWorkbench = current.inboxWorkbench.copy(
                                        draftsByItemId = nextDrafts,
                                        draftsSnapshotId = nextSnapId,
                                        pendingDraftTokens = nextPending,
                                        feedback = nextFeedback,
                                    ),
                                )
                            }
                        }
                        onCleanupCommitForTest?.invoke(applicable.size, Thread.currentThread().name)
                        true
                    }
                    if (committed) break
                }
            }
        } finally {
            offMainCleanupScheduled.set(false)
            if (!pendingOffMainCleanups.isEmpty()) {
                scheduleOffMainCleanup()
            }
        }
    }

    /** Caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        collectJob?.cancel(); collectJob = null; collectSeq++
        foldersJob?.cancel(); foldersJob = null; foldersSeq++
        mutesJob?.cancel(); mutesJob = null; mutesSeq++
        bulkJob?.cancel(); bulkJob = null; bulkSeq++
        sectionsJobs.values.forEach { it.cancel() }; sectionsJobs.clear(); sectionsSeqs.clear()
        keyedOpSeq++
        itemActionJobs.values.forEach { it.cancel() }; itemActionJobs.clear(); itemActionSeqs.clear()
        // O(1) bounded cleanup (<= MAX_CONCURRENT_ACTIVE_DRAFTS = 16); zero coroutine launch under hubStorageLock (R4).
        val oldTokens = activeDraftTokens
        activeDraftTokens = java.util.concurrent.ConcurrentHashMap(32)
        val oldDraftJobs = draftJobs
        draftJobs = HashMap()
        draftSeqs = HashMap()
        readyBannerGen += 1L
        readyDraftCount = 0
        lastPublishedSnapshotId = 0L
        oldestRetainedPrevSnapId = Long.MAX_VALUE
        recentDraftChanges.clear()
        globalDraftEpoch = 0L
        demoMutes = null
        demoMuteSeq = 2
        demoTaskSeq = 1
        oldTokens.values.forEach { it.invalidate() }
        oldDraftJobs.values.forEach { it.cancel() }
    }

    private fun activeTransportLocked(hubGen: Long): InboxAssistantTransport? {
        transportProvider?.let { return it(hubGen) }
        return activeInboxTransportLocked()
    }

    private fun activeActionsLocked(hubGen: Long): InboxActionsTransport? {
        actionsProvider?.let { return it(hubGen) }
        return activeInboxActionsLocked()
    }

    private fun isDemoLocked(): Boolean =
        activeDemoHubLocked() != null &&
            activeLiveConnectionLocked() == null &&
            transportProvider == null &&
            actionsProvider == null

    private fun isItemBusyLocked(itemId: String): Boolean =
        itemId in state.value.mutatingInboxIds ||
            itemId in state.value.inboxWorkbench.actingItemIds ||
            state.value.inboxWorkbench.bulkRunning

    private fun findItemLocked(itemId: String): InboxItemSummary? =
        state.value.hubParity.inboxItems.firstOrNull { it.id == itemId }
            ?: state.value.inboxDoneHistory.firstOrNull { it.id == itemId }

    /**
     * Bounds only non-recoverable inactive tombstones (`<= 32` cleared, `<= 16` error-only).
     * Never evicts active `drafting` entries or recoverable `generatedDraft != null` entries.
     * Reports any evicted item IDs into [evictedOut] so snapshot deltas prune them cleanly.
     * Pure function safe to execute off-lock on `Dispatchers.IO`/`Dispatchers.Default`.
     */
    private fun pruneInactiveDrafts(
        drafts: Map<String, SpatialInboxItemDraftState>,
        keepId: String? = null,
        evictedOut: MutableList<String>? = null,
    ): Map<String, SpatialInboxItemDraftState> {
        if (drafts.size <= MAX_RETAINED_ERROR_DRAFTS) return drafts
        var clearedCount = 0
        var errorOnlyCount = 0
        for ((_, entry) in drafts) {
            if (!entry.drafting && entry.generatedDraft == null) {
                if (entry.error == null) clearedCount++ else errorOnlyCount++
            }
        }
        var clearedToDrop = (clearedCount - MAX_RETAINED_CLEARED_DRAFTS).coerceAtLeast(0)
        var errorToDrop = (errorOnlyCount - MAX_RETAINED_ERROR_DRAFTS).coerceAtLeast(0)
        if (clearedToDrop == 0 && errorToDrop == 0) return drafts
        val pruned = LinkedHashMap<String, SpatialInboxItemDraftState>(
            (drafts.size - clearedToDrop - errorToDrop).coerceAtLeast(0),
        )
        for ((id, entry) in drafts) {
            if (id != keepId && !entry.drafting && entry.generatedDraft == null) {
                if (entry.error == null && clearedToDrop > 0) {
                    clearedToDrop--
                    evictedOut?.add(id)
                    continue
                }
                if (entry.error != null && errorToDrop > 0) {
                    errorToDrop--
                    evictedOut?.add(id)
                    continue
                }
            }
            pruned[id] = entry
        }
        return pruned
    }

    private fun activeManagersLocked(): List<String?> {
        val extras = state.value.hubParity.inboxItems
            .asSequence()
            .mapNotNull { it.manager?.trim()?.takeIf(String::isNotEmpty) }
            .distinct()
            .toList()
        return listOf<String?>(null) + extras
    }

    private data class ResolvedInboxManagers(
        val managers: List<String?>,
        val discoveryError: Throwable? = null,
    )

    private suspend fun resolveInboxManagers(
        transport: InboxAssistantTransport?,
        baseline: List<String?>,
    ): ResolvedInboxManagers {
        var discoveryError: Throwable? = null
        val fromHub = if (transport != null) {
            val res = runCatching { transport.inboxManagers() }
            val err = res.exceptionOrNull()
            if (err is CancellationException) throw err
            if (err != null && !isRouteUnsupported(err)) {
                discoveryError = err
            }
            res.getOrNull().orEmpty()
        } else {
            emptyList()
        }
        val seen = LinkedHashSet<String>()
        val merged = ArrayList<String?>()
        fun addMgr(raw: String?) {
            val clean = raw?.trim()?.takeIf {
                it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER
            }
            if (seen.add(clean.orEmpty())) merged += clean
        }
        addMgr(null)
        fromHub.forEach(::addMgr)
        baseline.forEach(::addMgr)
        return ResolvedInboxManagers(managers = merged, discoveryError = discoveryError)
    }

    /** Caller MUST hold [hubStorageLock]. Invalidates cached personal-to-do sections for [mgrKey] (or all when null). */
    private fun invalidatePersonalTodoSectionsLocked(mgrKey: String? = null) {
        if (mgrKey == null) {
            sectionsJobs.values.forEach { it.cancel() }
            sectionsJobs.clear()
            for (k in sectionsSeqs.keys.toList()) {
                sectionsSeqs[k] = (sectionsSeqs[k] ?: 0L) + 1L
            }
        } else {
            sectionsJobs.remove(mgrKey)?.cancel()
            sectionsSeqs[mgrKey] = (sectionsSeqs[mgrKey] ?: 0L) + 1L
        }
    }

    private fun ensureDemoMutesLocked(): MutableList<SpatialInboxMuteEntry> =
        demoMutes ?: SpatialInboxModel.demoInitialMutes(nowProvider()).toMutableList().also { demoMutes = it }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            readyBannerGen += 1L
            readyDraftCount = 0
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        feedback = null,
                        pendingBulkUndo = null,
                    ),
                )
            }
        }
    }

    private fun tokenMatchesExpectedHubGen(
        token: SpatialInboxDraftToken,
        expectedHubGen: Long?,
    ): Boolean {
        if (expectedHubGen == null) return true
        if (token.hubGen != 0L) return token.hubGen == expectedHubGen
        return synchronized(hubStorageLock) { currentGenLocked() == expectedHubGen }
    }

    /** Clears only the cached generated draft text after the user sends it, preserving in-flight drafting & epoch. */
    fun clearGeneratedDraft(itemId: String, expectedHubGen: Long? = null) {
        val cleanId = itemId.trim()
        if (cleanId.isEmpty()) return
        val quickSnapshot = state.value.inboxWorkbench.draftsByItemId
        if (quickSnapshot.size > MAX_INLINE_DRAFT_MAP_MUTATION) {
            val quickLive = quickSnapshot[cleanId] ?: return
            if (quickLive.generatedDraft == null) return
            if (!tokenMatchesExpectedHubGen(quickLive.guardToken, expectedHubGen)) return
            val (live, effectiveHubGen) = if (expectedHubGen != null) {
                quickLive to expectedHubGen
            } else if (quickLive.guardToken.hubGen != 0L) {
                quickLive to quickLive.guardToken.hubGen
            } else {
                // Capture untagged snapshot and effective generation coherently under hubStorageLock!
                synchronized(hubStorageLock) {
                    val coherentLive = state.value.inboxWorkbench.draftsByItemId[cleanId] ?: return
                    if (coherentLive.generatedDraft == null) return
                    coherentLive to currentGenLocked()
                }
            }
            if (!live.drafting) live.guardToken.invalidate()
            pendingOffMainCleanups.add(
                PendingOffMainCleanup(
                    itemId = cleanId,
                    expectedHubGen = effectiveHubGen,
                    expectedEpoch = live.draftEpoch,
                    targetToken = live.guardToken,
                    cancelDrafting = false,
                    keepTombstone = true,
                ),
            )
            scheduleOffMainCleanup()
            return
        }
        var shouldScheduleCleanup = false
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val wb = state.value.inboxWorkbench
            val prev = wb.draftsByItemId[cleanId] ?: return
            val hadReady = releaseReadySlotLocked(prev.guardToken)
            val hadPending = prev.guardToken.clearPendingReady()
            if (prev.generatedDraft == null && !hadReady && !hadPending) return
            if (wb.draftsByItemId.size > MAX_INLINE_DRAFT_MAP_MUTATION) {
                if (!prev.drafting) prev.guardToken.invalidate()
                pendingOffMainCleanups.add(
                    PendingOffMainCleanup(
                        itemId = cleanId,
                        expectedHubGen = currentGenLocked(),
                        expectedEpoch = prev.draftEpoch,
                        targetToken = prev.guardToken,
                        cancelDrafting = false,
                        keepTombstone = true,
                    ),
                )
                shouldScheduleCleanup = true
            } else {
                val evicted = ArrayList<String>()
                val pruned = pruneInactiveDrafts(
                    (wb.draftsByItemId - cleanId) + (
                        cleanId to prev.copy(
                            generatedDraft = null,
                            baseEditRevision = null,
                            workbenchInstanceId = null,
                        )
                        ),
                    keepId = cleanId,
                    evictedOut = evicted,
                )
                val (nextDrafts, nextSnapId) = recordDraftSnapshotLocked(pruned, cleanId, evicted)
                val clearBanner = readyDraftCount == 0
                val nextFeedback = if (clearBanner && wb.feedback?.noticeKind == SpatialInboxNoticeKind.DraftReady) {
                    null
                } else {
                    wb.feedback
                }
                state.update { current ->
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            draftsByItemId = nextDrafts,
                            draftsSnapshotId = nextSnapId,
                            feedback = nextFeedback,
                        ),
                    )
                }
            }
        }
        if (shouldScheduleCleanup) scheduleOffMainCleanup()
    }

    /**
     * Announces `DraftReady` only after the workbench populates the composer for a newly generated
     * epoch whose completion has not been superseded by newer feedback (never when remount-restoring
     * an older draft or after another item posted newer error/Unsupported feedback). Claims each
     * draft's O(1) ready slot independently so separate acknowledgements for A and B keep `DraftReady`
     * intact if only A is later regenerated.
     */
    fun markDraftsAppliedForEpochs(
        appliedEpochsByItemId: Map<String, Long>,
        expectedHubGen: Long? = null,
    ) {
        if (appliedEpochsByItemId.isEmpty()) return
        if (appliedEpochsByItemId.size > MAX_INLINE_DRAFT_MAP_MUTATION) {
            val effectiveHubGen = expectedHubGen ?: synchronized(hubStorageLock) { currentGenLocked() }
            lastOffMainApplyJobForTest = defaultScope.launch(Dispatchers.Default) {
                val chunk = ArrayList<Map.Entry<String, Long>>(MAX_CLEANUP_BATCH)
                for (entry in appliedEpochsByItemId.entries) {
                    chunk += entry
                    if (chunk.size >= MAX_CLEANUP_BATCH) {
                        applyDraftReadyChunk(chunk, effectiveHubGen)
                        chunk.clear()
                    }
                }
                if (chunk.isNotEmpty()) {
                    applyDraftReadyChunk(chunk, effectiveHubGen)
                }
            }
            return
        }
        applyDraftReadyChunk(appliedEpochsByItemId.entries, expectedHubGen)
    }

    private fun applyDraftReadyChunk(
        entries: Collection<Map.Entry<String, Long>>,
        expectedHubGen: Long?,
    ) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            onApplyReadyChunkForTest?.invoke(entries.size, Thread.currentThread().name)
            val currentDrafts = state.value.inboxWorkbench.draftsByItemId
            val currentFeedback = state.value.inboxWorkbench.feedback
            var announceBanner = false
            for ((rawId, appliedEpoch) in entries) {
                val cleanId = rawId.trim()
                if (cleanId.isEmpty()) continue
                val cur = currentDrafts[cleanId] ?: continue
                if (cur.guardToken.isInvalidated()) continue
                val pending = cur.guardToken.consumePendingReady(appliedEpoch)
                if (cur.draftEpoch == appliedEpoch &&
                    !cur.generatedDraft.isNullOrBlank() &&
                    pending != null
                ) {
                    // Check completion banner generation BEFORE claiming a ready slot or evaluating either
                    // feedback branch so explicit dismissal always suppresses prior pending acknowledgements.
                    if (readyBannerGen == pending.readyBannerGenAtCompletion) {
                        val sameOrAutoClearedReady = currentFeedback === pending.feedbackAtCompletion ||
                            currentFeedback?.noticeKind == SpatialInboxNoticeKind.DraftReady ||
                            (currentFeedback == null &&
                                pending.feedbackAtCompletion?.noticeKind == SpatialInboxNoticeKind.DraftReady)
                        if (sameOrAutoClearedReady && claimReadySlotLocked(cur.guardToken)) {
                            announceBanner = true
                        }
                    }
                }
            }
            if (!announceBanner) return
            state.update { current ->
                if (current.inboxWorkbench.feedback?.noticeKind == SpatialInboxNoticeKind.DraftReady) {
                    current
                } else {
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            feedback = SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.DraftReady),
                        ),
                    )
                }
            }
        }
    }

    /** Epoch-fenced discard for a single skipped generated draft so an older skip can never clear a newer epoch. */
    fun clearGeneratedDraftForEpoch(itemId: String, expectedHubGen: Long? = null, expectedDraftEpoch: Long) {
        clearGeneratedDraftsForEpochs(mapOf(itemId to expectedDraftEpoch), expectedHubGen)
    }

    private fun enqueueOffMainEpochDiscards(
        expectedEpochsByItemId: Map<String, Long>,
        expectedHubGen: Long,
        snapshotMap: Map<String, SpatialInboxItemDraftState>,
        hubGenChecked: Boolean,
        scheduleNow: Boolean = true,
    ): Boolean {
        var queued = false
        for ((rawId, expectedEpoch) in expectedEpochsByItemId) {
            val cleanId = rawId.trim()
            if (cleanId.isEmpty()) continue
            val cur = snapshotMap[cleanId] ?: continue
            if (cur.draftEpoch == expectedEpoch && cur.generatedDraft != null) {
                if (cur.guardToken.hubGen != 0L) {
                    if (cur.guardToken.hubGen != expectedHubGen) continue
                } else if (!hubGenChecked && synchronized(hubStorageLock) { currentGenLocked() != expectedHubGen }) {
                    continue
                }
                if (!cur.drafting) cur.guardToken.invalidate()
                pendingOffMainCleanups.add(
                    PendingOffMainCleanup(
                        itemId = cleanId,
                        expectedHubGen = expectedHubGen,
                        expectedEpoch = expectedEpoch,
                        targetToken = cur.guardToken,
                        cancelDrafting = false,
                        keepTombstone = false,
                    ),
                )
                queued = true
            }
        }
        if (queued && scheduleNow) scheduleOffMainCleanup()
        return queued
    }

    /**
     * Batched epoch-fenced discard offloading large batches or large retained maps off main and off lock (R4).
     * Callers pass an immutable batch snapshot [expectedEpochsByItemId]; large batches (>64) capture
     * the effective hub generation and draft snapshot in O(1) on the caller thread before dispatching
     * expansion to `Dispatchers.Default` so a subsequent hub switch can never invalidate a newer hub's draft.
     */
    fun clearGeneratedDraftsForEpochs(
        expectedEpochsByItemId: Map<String, Long>,
        expectedHubGen: Long? = null,
    ) {
        if (expectedEpochsByItemId.isEmpty()) return
        if (expectedEpochsByItemId.size > MAX_INLINE_DRAFT_MAP_MUTATION) {
            // Capture snapshot and effective hub generation coherently when expectedHubGen is omitted.
            val (capturedSnapshot, effectiveHubGen) = if (expectedHubGen != null) {
                state.value.inboxWorkbench.draftsByItemId to expectedHubGen
            } else {
                synchronized(hubStorageLock) {
                    state.value.inboxWorkbench.draftsByItemId to currentGenLocked()
                }
            }
            lastOffMainBatchJobForTest = defaultScope.launch(Dispatchers.Default) {
                if (synchronized(hubStorageLock) { currentGenLocked() != effectiveHubGen }) return@launch
                enqueueOffMainEpochDiscards(
                    expectedEpochsByItemId = expectedEpochsByItemId,
                    expectedHubGen = effectiveHubGen,
                    snapshotMap = capturedSnapshot,
                    hubGenChecked = true,
                )
            }
            return
        }
        val quickSnapshot = state.value.inboxWorkbench.draftsByItemId
        if (quickSnapshot.size > MAX_INLINE_DRAFT_MAP_MUTATION) {
            val (coherentSnapshot, effectiveHubGen) = if (expectedHubGen != null) {
                quickSnapshot to expectedHubGen
            } else {
                synchronized(hubStorageLock) {
                    state.value.inboxWorkbench.draftsByItemId to currentGenLocked()
                }
            }
            enqueueOffMainEpochDiscards(
                expectedEpochsByItemId = expectedEpochsByItemId,
                expectedHubGen = effectiveHubGen,
                snapshotMap = coherentSnapshot,
                hubGenChecked = false,
            )
            return
        }
        var shouldScheduleCleanup = false
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val wb = state.value.inboxWorkbench
            val curMap = wb.draftsByItemId
            // Recheck size under hubStorageLock in case async publication enlarged the map since quickSnapshot (R4).
            if (curMap.size > MAX_INLINE_DRAFT_MAP_MUTATION) {
                shouldScheduleCleanup = enqueueOffMainEpochDiscards(
                    expectedEpochsByItemId = expectedEpochsByItemId,
                    expectedHubGen = currentGenLocked(),
                    snapshotMap = curMap,
                    hubGenChecked = true,
                    scheduleNow = false,
                )
            } else {
                var mutable: LinkedHashMap<String, SpatialInboxItemDraftState>? = null
                val changedIds = ArrayList<String>()
                for ((rawId, expectedEpoch) in expectedEpochsByItemId) {
                    val cleanId = rawId.trim()
                    if (cleanId.isEmpty()) continue
                    val cur = curMap[cleanId] ?: continue
                    if (cur.draftEpoch != expectedEpoch || cur.generatedDraft == null) continue
                    releaseReadySlotLocked(cur.guardToken)
                    cur.guardToken.clearPendingReady(expectedEpoch)
                    val targetMap = mutable ?: LinkedHashMap(curMap).also { mutable = it }
                    if (!cur.drafting && cur.error == null) {
                        targetMap.remove(cleanId)
                    } else {
                        targetMap[cleanId] = cur.copy(
                            generatedDraft = null,
                            baseEditRevision = null,
                            workbenchInstanceId = null,
                        )
                    }
                    changedIds += cleanId
                }
                val evicted = ArrayList<String>()
                val pruned = mutable?.let { pruneInactiveDrafts(it, evictedOut = evicted) }
                if (pruned != null) {
                    val (nextDrafts, nextSnapId) = recordDraftSnapshotLocked(pruned, changedIds, evicted)
                    val clearBanner = readyDraftCount == 0
                    val nextFeedback = if (clearBanner && wb.feedback?.noticeKind == SpatialInboxNoticeKind.DraftReady) {
                        null
                    } else {
                        wb.feedback
                    }
                    state.update { current ->
                        current.copy(
                            inboxWorkbench = current.inboxWorkbench.copy(
                                draftsByItemId = nextDrafts,
                                draftsSnapshotId = nextSnapId,
                                feedback = nextFeedback,
                            ),
                        )
                    }
                }
            }
        }
        if (shouldScheduleCleanup) scheduleOffMainCleanup()
    }

    /**
     * Lock-free main-thread invalidation entry point (R4): reads `activeDraftTokens` BEFORE
     * `state.value` (matching writer order `state.update` -> `activeDraftTokens.remove` so
     * concurrent completions can never slip between lookups), enforces hub-generation fencing
     * for both tagged and untagged tokens, and offloads map cleanup to `Dispatchers.Default`.
     */
    fun invalidateDraft(itemId: String, expectedHubGen: Long? = null) {
        val cleanId = itemId.trim()
        if (cleanId.isEmpty()) return
        val targetToken: SpatialInboxDraftToken?
        val effectiveHubGen: Long
        if (expectedHubGen != null) {
            // Explicit hubGen (100% of MainCockpitWindow calls): pure wait-free Dekker order!
            val activeToken = activeDraftTokens[cleanId]
            val liveToken = state.value.inboxWorkbench.draftsByItemId[cleanId]?.guardToken
            val activeHit = activeToken != null && tokenMatchesExpectedHubGen(activeToken, expectedHubGen)
            val liveHit = liveToken != null && tokenMatchesExpectedHubGen(liveToken, expectedHubGen)
            if (activeHit) activeToken.invalidate()
            if (liveHit) liveToken.invalidate()
            val claimedActive = activeHit && activeToken.markCleanupEnqueued()
            val claimedLive = liveHit && liveToken.markCleanupEnqueued()
            if (!claimedActive && !claimedLive) return
            targetToken = if (liveHit) liveToken else activeToken
            effectiveHubGen = expectedHubGen
        } else {
            // Omitted default generation: capture activeToken, liveToken, and currentGen coherently
            // under hubStorageLock so a concurrent hub switch can NEVER mix Hub 1 and Hub 2 tokens!
            val (curActive, curLive, gen) = synchronized(hubStorageLock) {
                val g = currentGenLocked()
                val a = activeDraftTokens[cleanId]?.takeIf { it.hubGen == 0L || it.hubGen == g }
                val l = state.value.inboxWorkbench.draftsByItemId[cleanId]?.guardToken?.takeIf { it.hubGen == 0L || it.hubGen == g }
                Triple(a, l, g)
            }
            if (curActive != null) curActive.invalidate()
            if (curLive != null) curLive.invalidate()
            val claimedActive = curActive != null && curActive.markCleanupEnqueued()
            val claimedLive = curLive != null && curLive.markCleanupEnqueued()
            if (!claimedActive && !claimedLive) return
            targetToken = curLive ?: curActive
            effectiveHubGen = gen
        }
        pendingOffMainCleanups.add(
            PendingOffMainCleanup(
                itemId = cleanId,
                expectedHubGen = effectiveHubGen,
                expectedEpoch = null,
                targetToken = targetToken,
                cancelDrafting = true,
                keepTombstone = false,
            ),
        )
        scheduleOffMainCleanup()
    }

    fun setFolderFilter(rawFilter: String, expectedHubGen: Long? = null) {
        val clean = SpatialInboxModel.normalizeFolderFilter(rawFilter)
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(folderFilter = clean)) }
        }
    }

    fun setMutesPanelOpen(open: Boolean, expectedHubGen: Long? = null) {
        var shouldLoad = false
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val wb = state.value.inboxWorkbench
            shouldLoad = open && wb.mutes.isEmpty() && !wb.mutesLoading && wb.mutesSupported
            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(mutesPanelOpen = open)) }
        }
        if (shouldLoad) loadMutes(force = false, expectedHubGen = expectedHubGen)
    }

    // ---- 1. Explicit Collection (`POST /api/v1/inbox/refresh`) ----

    fun collectNow(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val actions: InboxActionsTransport?
        val transport: InboxAssistantTransport?
        val baselineManagers: List<String?>
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.inboxWorkbench.collecting || collectJob?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            actions = if (isDemo) null else activeActionsLocked(hubGen)
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            baselineManagers = activeManagersLocked()
            collectJob?.cancel()
            seq = ++collectSeq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        collecting = true,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || collectSeq != seq) return
                state.update {
                    it.copy(
                        inboxWorkbench = it.inboxWorkbench.copy(
                            collecting = false,
                            feedback = SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.Collected),
                        ),
                    )
                }
            }
            return
        }

        if (actions == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && collectSeq == seq) {
                    state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(collecting = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var succeededAny = false
            var firstFailure: Throwable? = null
            try {
                val resolved = resolveInboxManagers(transport, baselineManagers)
                for (mgr in resolved.managers) {
                    val res = runCatching {
                        withContext(RequestManager(mgr.orEmpty())) { actions.collectNow() }
                    }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    if (res.isSuccess) {
                        succeededAny = true
                    } else if (firstFailure == null) {
                        firstFailure = err
                    }
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || collectSeq != seq) {
                        return@launch
                    }
                    collectJob = null
                    if (succeededAny) {
                        invalidatePersonalTodoSectionsLocked(null)
                        val rosterFailure = resolved.discoveryError
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    collecting = false,
                                    personalTodoSectionsLoaded = false,
                                    personalTodoSectionsLoadedManagers = emptySet(),
                                    personalTodoSectionsErrorsByManager = emptyMap(),
                                    feedback = if (rosterFailure != null) {
                                        SpatialInboxFeedback(
                                            detail = SpatialInboxModel.redactError(rosterFailure, current.selectedLanguageTag),
                                            isError = true,
                                        )
                                    } else {
                                        SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.Collected)
                                    },
                                ),
                            )
                        }
                    } else {
                        val failure = firstFailure ?: IllegalStateException("Collect failed")
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    collecting = false,
                                    feedback = SpatialInboxFeedback(
                                        noticeKind = if (unsupported) SpatialInboxNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialInboxModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (succeededAny) {
                    onInboxChanged(hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && collectSeq == seq) {
                        collectJob = null
                        if (state.value.inboxWorkbench.collecting) {
                            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(collecting = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && collectSeq == seq) {
                if (job.isActive) collectJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- 2. Folders Load & Move (`GET /api/v1/inbox/folders`, `PUT /api/v1/inbox/{id}/folder`) ----

    fun loadFolders(force: Boolean = false, expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val wb = state.value.inboxWorkbench
            if (wb.foldersLoading || foldersJob?.isActive == true) return
            if (!force && (!wb.foldersSupported || wb.folders.isNotEmpty())) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            foldersJob?.cancel()
            seq = ++foldersSeq
            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(foldersLoading = true)) }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || foldersSeq != seq) return
                val derived = SpatialInboxModel.mergedFolders(emptyList(), state.value.hubParity.inboxItems)
                state.update {
                    it.copy(
                        inboxWorkbench = it.inboxWorkbench.copy(
                            foldersEnabled = true,
                            folders = derived,
                            foldersLoading = false,
                            foldersSupported = true,
                        ),
                    )
                }
            }
            return
        }

        if (transport == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && foldersSeq == seq) {
                    state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(foldersLoading = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val res = runCatching { withContext(RequestManager("")) { transport.inboxFolders(sources = "all") } }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || foldersSeq != seq) {
                        return@launch
                    }
                    foldersJob = null
                    res.onSuccess { body ->
                        val (enabled, folders) = SpatialInboxModel.parseFoldersResponse(body)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    foldersEnabled = enabled,
                                    folders = folders,
                                    foldersLoading = false,
                                    foldersSupported = true,
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    foldersLoading = false,
                                    foldersSupported = if (unsupported) false else current.inboxWorkbench.foldersSupported,
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && foldersSeq == seq) {
                        foldersJob = null
                        if (state.value.inboxWorkbench.foldersLoading) {
                            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(foldersLoading = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && foldersSeq == seq) {
                if (job.isActive) foldersJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun moveItemFolder(itemId: String, move: InboxFolderMove, expectedHubGen: Long? = null) {
        val cleanId = itemId.trim()
        if (cleanId.isEmpty()) return
        val normalizedMove = when (move) {
            is InboxFolderMove.Set -> {
                val norm = InboxFolders.normalizeFolder(move.path)
                if (norm.isEmpty()) return
                InboxFolderMove.Set(norm)
            }
            InboxFolderMove.Unfiled -> InboxFolderMove.Unfiled
            InboxFolderMove.LetAiDecide -> InboxFolderMove.LetAiDecide
        }
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            // Cancel stale folders read so an earlier GET cannot overwrite post-move counts.
            foldersJob?.cancel(); foldersJob = null; foldersSeq++
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        foldersLoading = false,
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        fun applyLocalFolder(item: InboxItemSummary): InboxItemSummary = when (normalizedMove) {
            is InboxFolderMove.Set -> item.copy(folder = normalizedMove.path, folderBy = InboxFolderBy.USER)
            InboxFolderMove.Unfiled -> item.copy(folder = null, folderBy = InboxFolderBy.USER)
            InboxFolderMove.LetAiDecide -> item.copy(folder = null, folderBy = InboxFolderBy.MODEL)
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                val updated = applyLocalFolder(target)
                applyUpdatedItemLocked(
                    itemId = cleanId,
                    updated = updated,
                    notice = SpatialInboxNoticeKind.FolderMoved,
                    bumpActionEpoch = true,
                    refreshDemoFolders = true,
                )
            }
            return
        }

        if (transport == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var refreshFolders = false
            try {
                val res = runCatching {
                    withContext(RequestManager(target.manager.orEmpty())) {
                        transport.moveInboxItemFolder(target.hubId, normalizedMove)
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { body ->
                        refreshFolders = true
                        val parsed = SpatialParityCodecs.parseSingleInboxItem(body, fallbackManager = target.manager)
                        val updated = if (parsed != null && parsed.id == cleanId) {
                            target.copy(
                                folder = parsed.folder,
                                folderBy = parsed.folderBy ?: applyLocalFolder(target).folderBy,
                                version = parsed.version ?: target.version,
                            )
                        } else {
                            applyLocalFolder(target)
                        }
                        applyUpdatedItemLocked(
                            itemId = cleanId,
                            updated = updated,
                            notice = SpatialInboxNoticeKind.FolderMoved,
                            bumpActionEpoch = true,
                        )
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(cleanId, failure)
                    }
                }
                if (refreshFolders) {
                    loadFolders(force = true, expectedHubGen = hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    // ---- 3. AI Draft Reply (`POST /api/v1/inbox/{id}/draft` — NEVER auto-sends) ----

    fun draftReply(itemId: String, instruction: String = "", expectedHubGen: Long? = null) {
        draftReplyWithRevision(
            itemId = itemId,
            instruction = instruction,
            expectedHubGen = expectedHubGen,
            baseEditRevision = null,
            workbenchInstanceId = null,
        )
    }

    fun draftReplyWithRevision(
        itemId: String,
        instruction: String = "",
        expectedHubGen: Long? = null,
        baseEditRevision: Long? = null,
        workbenchInstanceId: Long? = null,
    ): Boolean {
        val cleanId = itemId.trim()
        if (cleanId.isEmpty()) return false
        val cleanInstruction = instruction.trim()
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val actions: InboxActionsTransport?
        val publishLoadingOffMain: Boolean
        val requestToken: SpatialInboxDraftToken
        val keepCachedOnRegen: Boolean
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return false
            if (isItemBusyLocked(cleanId) || state.value.inboxThreads[cleanId]?.replying == true) return false
            target = findItemLocked(cleanId) ?: return false
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            actions = if (isDemo) null else activeActionsLocked(hubGen)
            if (!isDemo && actions == null) return false
            if (!isDemo && !scope.isActive) {
                state.update { current ->
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            feedback = SpatialInboxFeedback(detail = "hub_err_transport", isError = true),
                        ),
                    )
                }
                return false
            }
            val wb = state.value.inboxWorkbench
            // Guard against overlapping admission while a >64 off-main loading publication is still pending.
            val existingPending = wb.pendingDraftTokens[cleanId]
            if (existingPending != null && !existingPending.isCancelledOrInvalidated()) {
                return false
            }
            // Reclaim any just-invalidated slots (<= 16 entries, O(1)) across BOTH activeDraftTokens
            // and pendingDraftTokens before enforcing the hard concurrent admission cap (R4).
            if (!activeDraftTokens.containsKey(cleanId) && activeDraftTokens.size >= MAX_CONCURRENT_ACTIVE_DRAFTS) {
                val it = activeDraftTokens.entries.iterator()
                while (it.hasNext()) {
                    val (id, tok) = it.next()
                    if (tok.isCancelledOrInvalidated()) {
                        it.remove()
                        draftJobs.remove(id)?.cancel()
                        draftSeqs.remove(id)
                    }
                }
            }
            publishLoadingOffMain = !isDemo && wb.draftsByItemId.size > MAX_INLINE_DRAFT_MAP_MUTATION
            val livePendingTokens = if (publishLoadingOffMain && wb.pendingDraftTokens.size >= MAX_CONCURRENT_ACTIVE_DRAFTS) {
                wb.pendingDraftTokens.filterValues { !it.isCancelledOrInvalidated() }
            } else {
                wb.pendingDraftTokens
            }
            if ((!activeDraftTokens.containsKey(cleanId) && activeDraftTokens.size >= MAX_CONCURRENT_ACTIVE_DRAFTS) ||
                (publishLoadingOffMain &&
                    cleanId !in livePendingTokens &&
                    livePendingTokens.size >= MAX_CONCURRENT_ACTIVE_DRAFTS)
            ) {
                state.update { current ->
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            feedback = SpatialInboxFeedback(detail = "core_err_api_overloaded", isError = true),
                        ),
                    )
                }
                return false
            }
            val prevActiveToken = activeDraftTokens.remove(cleanId)
            prevActiveToken?.supersede()
            draftJobs.remove(cleanId)?.cancel()
            val prev = wb.draftsByItemId[cleanId]
            releaseReadySlotLocked(prev?.guardToken)
            releaseReadySlotLocked(prevActiveToken)
            prev?.guardToken?.clearPendingReady()
            prevActiveToken?.clearPendingReady()
            seq = ++keyedOpSeq
            draftSeqs[cleanId] = seq
            requestToken = SpatialInboxDraftToken(hubGen = hubGen, coordinatorManaged = true)
            activeDraftTokens[cleanId] = requestToken
            // Capture pending user invalidation BEFORE replacing the entry so an invalidated draft's
            // text can never survive a failed regeneration and reappear on remount! Also preserve prior
            // cached-epoch settlement so a failed regeneration in WB2 never discards a restored WB1 draft.
            keepCachedOnRegen = prev != null && prev.generatedDraft != null && !prev.guardToken.isInvalidated()
            if (keepCachedOnRegen) {
                requestToken.inheritSettlementFrom(prev.guardToken)
            }
            val clearBanner = readyDraftCount == 0
            if (publishLoadingOffMain) {
                // Immediately publish bounded O(1) pending-admission token (reclaiming any invalidated slots <= 16)
                // independently of the >64 draft map copy so the UI disables concurrent Generate submissions AND
                // checks live token invalidation synchronously (R4).
                state.update { current ->
                    val nextFeedback = if (clearBanner && current.inboxWorkbench.feedback?.noticeKind == SpatialInboxNoticeKind.DraftReady) {
                        null
                    } else {
                        current.inboxWorkbench.feedback
                    }
                    val prunedPending = if (current.inboxWorkbench.pendingDraftTokens.isEmpty()) {
                        emptyMap()
                    } else {
                        current.inboxWorkbench.pendingDraftTokens.filterValues { !it.isCancelledOrInvalidated() }
                    }
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            pendingDraftTokens = prunedPending + (cleanId to requestToken),
                            feedback = nextFeedback,
                        ),
                    )
                }
            } else {
                val evicted = ArrayList<String>()
                val nextEntry = buildDraftLoadingEntry(prev, keepCachedOnRegen, workbenchInstanceId, requestToken)
                val pruned = pruneInactiveDrafts(
                    (wb.draftsByItemId - cleanId) + (cleanId to nextEntry),
                    keepId = cleanId,
                    evictedOut = evicted,
                )
                val (nextDrafts, nextSnapId) = recordDraftSnapshotLocked(pruned, cleanId, evicted)
                val nextFeedback = if (clearBanner && wb.feedback?.noticeKind == SpatialInboxNoticeKind.DraftReady) {
                    null
                } else {
                    wb.feedback
                }
                state.update { current ->
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            draftsByItemId = nextDrafts,
                            draftsSnapshotId = nextSnapId,
                            feedback = nextFeedback,
                        ),
                    )
                }
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || draftSeqs[cleanId] != seq || requestToken.isCancelledOrInvalidated()) return true
                draftSeqs.remove(cleanId)
                val demoDraft = if (cleanInstruction.isNotEmpty()) {
                    "Thanks for the update on \"${target.title}\" — $cleanInstruction"
                } else {
                    "Thanks for flagging \"${target.title}\" — reviewing now and will confirm shortly."
                }
                applyDraftReadyInlineLocked(
                    itemId = cleanId,
                    text = demoDraft,
                    baseEditRevision = baseEditRevision,
                    workbenchInstanceId = workbenchInstanceId,
                    announceReady = baseEditRevision == null,
                    token = requestToken,
                )
                // Remove from activeDraftTokens AFTER state.update so concurrent invalidateDraft sees token without gap.
                activeDraftTokens.remove(cleanId, requestToken)
            }
            return true
        }

        val liveActions = actions ?: return false
        val bodyEntered = java.util.concurrent.atomic.AtomicBoolean(false)
        val job = scope.launch(draftIoDispatcherForTest ?: Dispatchers.IO) {
            bodyEntered.set(true)
            try {
                if (publishLoadingOffMain) {
                    commitDraftMutationOffLock(
                        hubGen = hubGen,
                        connection = connection,
                        itemId = cleanId,
                        seq = seq,
                        token = requestToken,
                        buildNext = { snapshotMap, evictedOut ->
                            val prev = snapshotMap[cleanId]
                            val keepCached = keepCachedOnRegen && prev != null && prev.generatedDraft != null && !prev.guardToken.isInvalidated()
                            val nextEntry = buildDraftLoadingEntry(prev, keepCached, workbenchInstanceId, requestToken)
                            pruneInactiveDrafts((snapshotMap - cleanId) + (cleanId to nextEntry), keepId = cleanId, evictedOut = evictedOut)
                        },
                    )
                }
                val res = runCatching {
                    withContext(RequestManager(target.manager.orEmpty())) {
                        liveActions.draft(target.hubId, cleanInstruction)
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                if (requestToken.isCancelledOrInvalidated()) {
                    clearDraftLoadingOffLock(hubGen, connection, cleanId, seq, requestToken)
                    return@launch
                }
                res.onSuccess { text ->
                    val trimmed = text.trim()
                    if (trimmed.isEmpty()) {
                        clearDraftLoadingOffLock(hubGen, connection, cleanId, seq, requestToken)
                    } else {
                        publishDraftReadyOffLock(
                            hubGen = hubGen,
                            connection = connection,
                            itemId = cleanId,
                            seq = seq,
                            token = requestToken,
                            text = trimmed,
                            baseEditRevision = baseEditRevision,
                            workbenchInstanceId = workbenchInstanceId,
                            announceReady = baseEditRevision == null,
                        )
                    }
                }.onFailure { failure ->
                    publishDraftFailureOffLock(
                        hubGen = hubGen,
                        connection = connection,
                        itemId = cleanId,
                        seq = seq,
                        token = requestToken,
                        failure = failure,
                    )
                }
            } finally {
                clearDraftLoadingOffLock(hubGen, connection, cleanId, seq, requestToken)
            }
        }
        job.invokeOnCompletion {
            if (!bodyEntered.get()) {
                // Coroutine was cancelled before first dispatch — clear pending admission & registries off main.
                defaultScope.launch(Dispatchers.Default) {
                    clearDraftLoadingOffLock(hubGen, connection, cleanId, seq, requestToken)
                }
            }
        }
        requestToken.attachCancelAction { job.cancel() }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && draftSeqs[cleanId] == seq && !requestToken.isCancelledOrInvalidated()) {
                if (job.isActive) draftJobs[cleanId] = job
            } else {
                job.cancel()
            }
        }
        return true
    }

    // ---- 4. Suggestion Governance (`POST /api/v1/inbox/{id}/suggestion`) ----

    fun actOnSuggestion(
        itemId: String,
        version: Long,
        action: String,
        text: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = itemId.trim()
        val cleanAction = action.trim().lowercase()
        val cleanText = text?.trim()?.takeIf(String::isNotEmpty)
        if (cleanId.isEmpty() || cleanAction !in setOf("confirm", "reject", "instruct")) return
        if (cleanAction == "instruct" && cleanText == null) return
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            if (target.suggestion == null || target.suggestion.version != version) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        val noticeKind = when (cleanAction) {
            "confirm" -> SpatialInboxNoticeKind.SuggestionConfirmed
            "reject" -> SpatialInboxNoticeKind.SuggestionRejected
            else -> SpatialInboxNoticeKind.SuggestionInstructed
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                val updated = when (cleanAction) {
                    "instruct" -> target.copy(
                        suggestion = target.suggestion?.copy(
                            version = version + 1L,
                            text = cleanText ?: target.suggestion.text,
                        ),
                    )
                    "confirm" -> target.copy(suggestion = null, unread = false)
                    else -> target.copy(suggestion = null)
                }
                applyUpdatedItemLocked(cleanId, updated, noticeKind, bumpActionEpoch = true)
            }
            return
        }

        if (transport == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val clientId = "sp-sug-${UUID.randomUUID()}"
        val payloadText = when (cleanAction) {
            "reject" -> null
            else -> cleanText
        }
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching {
                    withContext(RequestManager(target.manager.orEmpty())) {
                        transport.suggestion(
                            itemId = target.hubId,
                            version = version,
                            action = cleanAction,
                            text = payloadText,
                            clientId = clientId,
                        )
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { body ->
                        shouldRefresh = true
                        val parsed = SpatialParityCodecs.parseSingleInboxItem(body, fallbackManager = target.manager)
                        val updated = if (parsed != null && parsed.id == cleanId) {
                            parsed.copy(
                                folder = parsed.folder ?: target.folder,
                                folderBy = parsed.folderBy ?: target.folderBy,
                                muteOptions = parsed.muteOptions.ifEmpty { target.muteOptions },
                            )
                        } else {
                            target.copy(suggestion = if (cleanAction == "instruct") target.suggestion else null)
                        }
                        applyUpdatedItemLocked(cleanId, updated, noticeKind, bumpActionEpoch = true)
                    }.onFailure { failure ->
                        if (failure is InboxSuggestionStale) {
                            shouldRefresh = true
                            val fresh = failure.item?.let {
                                SpatialParityCodecs.parseSingleInboxItem(it, fallbackManager = target.manager)
                            }
                            if (fresh != null && fresh.id == cleanId) {
                                applyUpdatedItemLocked(
                                    itemId = cleanId,
                                    updated = fresh.copy(
                                        folder = fresh.folder ?: target.folder,
                                        folderBy = fresh.folderBy ?: target.folderBy,
                                        muteOptions = fresh.muteOptions.ifEmpty { target.muteOptions },
                                    ),
                                    notice = SpatialInboxNoticeKind.SuggestionStale,
                                    bumpActionEpoch = false,
                                )
                            } else {
                                state.update { current ->
                                    current.copy(
                                        inboxWorkbench = current.inboxWorkbench.copy(
                                            actingItemIds = current.inboxWorkbench.actingItemIds - cleanId,
                                            feedback = SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.SuggestionStale),
                                        ),
                                    )
                                }
                            }
                        } else {
                            applyItemActionFailureLocked(cleanId, failure)
                        }
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    // ---- 5. Bulk Triage & Undo (`POST /api/v1/inbox/bulk`) ----

    fun bulkActOnItems(itemIds: List<String>, action: InboxBulkAction, expectedHubGen: Long? = null) {
        if (itemIds.isEmpty() || action == InboxBulkAction.Reopen) return
        val hubGen: Long
        val seq: Long
        val selectedItems: List<InboxItemSummary>
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.inboxWorkbench.bulkRunning || bulkJob?.isActive == true) return
            val wanted = itemIds.toSet()
            selectedItems = state.value.hubParity.inboxItems.filter { item ->
                item.id in wanted &&
                    !item.done &&
                    item.id !in state.value.mutatingInboxIds &&
                    item.id !in state.value.inboxWorkbench.actingItemIds
            }
            if (selectedItems.isEmpty()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            bulkJob?.cancel()
            seq = ++bulkSeq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        bulkRunning = true,
                        feedback = null,
                    ),
                )
            }
        }

        val noticeKind = if (action == InboxBulkAction.Dismiss) {
            SpatialInboxNoticeKind.BulkDismissed
        } else {
            SpatialInboxNoticeKind.BulkDone
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || bulkSeq != seq) return
                val changedAppIds = selectedItems.mapTo(HashSet()) { it.id }
                val undoTargets = selectedItems.map { InboxDoneTarget(id = it.hubId, version = null, manager = it.manager) }
                applyBulkMutationLocked(
                    changedAppIds = changedAppIds,
                    action = action,
                    noticeKind = noticeKind,
                    skippedCount = 0,
                    undoToken = SpatialInboxUndoToken(action = action, targets = undoTargets, appIds = changedAppIds),
                    refreshDemoFolders = true,
                )
            }
            return
        }

        if (transport == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && bulkSeq == seq) {
                    state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(bulkRunning = false)) }
                }
            }
            return
        }

        val grouped = LinkedHashMap<String?, MutableList<InboxItemSummary>>()
        for (item in selectedItems) {
            grouped.getOrPut(item.manager) { mutableListOf() }.add(item)
        }
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val changedAppIds = HashSet<String>()
                val undoTargets = ArrayList<InboxDoneTarget>()
                val undoAppIdByTargetKey = LinkedHashMap<String, String>()
                var totalSkipped = 0
                var totalUnchanged = 0
                var succeededAny = false
                var firstFailure: Throwable? = null
                for ((mgr, groupItems) in grouped) {
                    val appIdByHubId = groupItems.associate { it.hubId to it.id }
                    val wireTargets = groupItems.map { InboxDoneTarget(id = it.hubId, version = it.version, manager = mgr) }
                    val res = runCatching {
                        withContext(RequestManager(mgr.orEmpty())) { transport.bulk(wireTargets, action) }
                    }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    res.onSuccess { body ->
                        succeededAny = true
                        val outcome = SpatialInboxModel.parseBulkOutcome(body)
                        totalSkipped += outcome.totalNotChanged
                        totalUnchanged += outcome.unchangedIds.size
                        for (hid in outcome.changedIds) {
                            val appId = appIdByHubId[hid] ?: SpatialParityCodecs.inboxAppId(hid, mgr)
                            if (changedAppIds.add(appId)) {
                                undoTargets += InboxDoneTarget(id = hid, version = null, manager = mgr)
                                undoAppIdByTargetKey[SpatialInboxModel.undoTargetKey(hid, mgr)] = appId
                            }
                        }
                    }.onFailure { failure ->
                        if (firstFailure == null) firstFailure = failure
                        totalSkipped += groupItems.size
                    }
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || bulkSeq != seq) {
                        return@launch
                    }
                    bulkJob = null
                    if (!succeededAny && firstFailure != null) {
                        val failure = firstFailure
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    bulkRunning = false,
                                    feedback = SpatialInboxFeedback(
                                        noticeKind = if (unsupported) SpatialInboxNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialInboxModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    } else {
                        shouldRefresh = changedAppIds.isNotEmpty() || totalSkipped > 0 || totalUnchanged > 0
                        val token = if (undoTargets.isNotEmpty()) {
                            SpatialInboxUndoToken(
                                action = action,
                                targets = undoTargets,
                                appIds = changedAppIds.toSet(),
                                appIdByTargetKey = undoAppIdByTargetKey,
                            )
                        } else {
                            null
                        }
                        applyBulkMutationLocked(
                            changedAppIds = changedAppIds,
                            action = action,
                            noticeKind = noticeKind,
                            skippedCount = totalSkipped,
                            undoToken = token,
                        )
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && bulkSeq == seq) {
                        bulkJob = null
                        if (state.value.inboxWorkbench.bulkRunning) {
                            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(bulkRunning = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && bulkSeq == seq) {
                if (job.isActive) bulkJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun undoLastBulk(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val token: SpatialInboxUndoToken
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        val appIdLookup = LinkedHashMap<String, String>()
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.inboxWorkbench.bulkRunning || bulkJob?.isActive == true) return
            token = state.value.inboxWorkbench.pendingBulkUndo ?: return
            if (token.targets.isEmpty()) return
            for (item in state.value.hubParity.inboxItems) {
                appIdLookup[SpatialInboxModel.undoTargetKey(item.hubId, item.manager)] = item.id
            }
            for (item in state.value.inboxDoneHistory) {
                appIdLookup.putIfAbsent(SpatialInboxModel.undoTargetKey(item.hubId, item.manager), item.id)
            }
            appIdLookup.putAll(token.appIdByTargetKey)
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            bulkJob?.cancel()
            seq = ++bulkSeq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        bulkRunning = true,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || bulkSeq != seq) return
                applyBulkMutationLocked(
                    changedAppIds = token.appIds,
                    action = InboxBulkAction.Reopen,
                    noticeKind = SpatialInboxNoticeKind.BulkUndone,
                    skippedCount = 0,
                    undoToken = null,
                    refreshDemoFolders = true,
                )
            }
            return
        }

        if (transport == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && bulkSeq == seq) {
                    state.update {
                        it.copy(
                            inboxWorkbench = it.inboxWorkbench.copy(
                                bulkRunning = false,
                                pendingBulkUndo = token,
                            ),
                        )
                    }
                }
            }
            return
        }

        val grouped = LinkedHashMap<String?, MutableList<InboxDoneTarget>>()
        for (target in token.targets) {
            grouped.getOrPut(target.manager) { mutableListOf() }.add(target)
        }
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val reopenedAppIds = HashSet<String>()
                val failedTargets = ArrayList<InboxDoneTarget>()
                val failedAppIds = HashSet<String>()
                val failedAppIdByTargetKey = LinkedHashMap<String, String>()
                var totalSkipped = 0
                var totalUnchanged = 0
                var succeededAny = false
                var firstFailure: Throwable? = null
                fun resolveLocalAppId(hubId: String, mgr: String?): String =
                    appIdLookup[SpatialInboxModel.undoTargetKey(hubId, mgr)] ?: SpatialParityCodecs.inboxAppId(hubId, mgr)
                for ((mgr, groupTargets) in grouped) {
                    val targetById = groupTargets.associateBy { it.id }
                    val res = runCatching {
                        withContext(RequestManager(mgr.orEmpty())) {
                            transport.bulk(groupTargets, InboxBulkAction.Reopen)
                        }
                    }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    res.onSuccess { body ->
                        succeededAny = true
                        val outcome = SpatialInboxModel.parseBulkOutcome(body)
                        totalSkipped += outcome.totalNotChanged
                        totalUnchanged += outcome.unchangedIds.size
                        for (hid in outcome.changedIds) {
                            reopenedAppIds += resolveLocalAppId(hid, mgr)
                        }
                        for (fid in outcome.failedIds) {
                            val appId = resolveLocalAppId(fid, mgr)
                            if (failedAppIds.add(appId)) {
                                failedTargets += targetById[fid] ?: InboxDoneTarget(id = fid, version = null, manager = mgr)
                                failedAppIdByTargetKey[SpatialInboxModel.undoTargetKey(fid, mgr)] = appId
                            }
                        }
                    }.onFailure { failure ->
                        if (firstFailure == null) firstFailure = failure
                        totalSkipped += groupTargets.size
                        for (target in groupTargets) {
                            val appId = resolveLocalAppId(target.id, mgr)
                            if (failedAppIds.add(appId)) {
                                failedTargets += target
                                failedAppIdByTargetKey[SpatialInboxModel.undoTargetKey(target.id, mgr)] = appId
                            }
                        }
                    }
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || bulkSeq != seq) {
                        return@launch
                    }
                    bulkJob = null
                    if (!succeededAny && firstFailure != null) {
                        val failure = firstFailure
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    bulkRunning = false,
                                    pendingBulkUndo = token,
                                    feedback = SpatialInboxFeedback(
                                        noticeKind = if (unsupported) SpatialInboxNoticeKind.Unsupported else null,
                                        detail = if (unsupported) null else SpatialInboxModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    } else {
                        shouldRefresh = reopenedAppIds.isNotEmpty() || totalSkipped > 0 || totalUnchanged > 0
                        val remainingUndo = if (failedTargets.isNotEmpty()) {
                            SpatialInboxUndoToken(
                                action = token.action,
                                targets = failedTargets,
                                appIds = failedAppIds,
                                appIdByTargetKey = failedAppIdByTargetKey,
                            )
                        } else {
                            null
                        }
                        applyBulkMutationLocked(
                            changedAppIds = reopenedAppIds,
                            action = InboxBulkAction.Reopen,
                            noticeKind = SpatialInboxNoticeKind.BulkUndone,
                            skippedCount = totalSkipped,
                            undoToken = remainingUndo,
                        )
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && bulkSeq == seq) {
                        bulkJob = null
                        if (state.value.inboxWorkbench.bulkRunning) {
                            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(bulkRunning = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && bulkSeq == seq) {
                if (job.isActive) bulkJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- 6. Mutes Management (`GET/POST/DELETE /api/v1/inbox/mutes`) ----

    fun loadMutes(force: Boolean = false, expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        val baselineManagers: List<String?>
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val wb = state.value.inboxWorkbench
            if (wb.mutesLoading || mutesJob?.isActive == true) return
            if (!force && !wb.mutesSupported) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            baselineManagers = activeManagersLocked()
            mutesJob?.cancel()
            seq = ++mutesSeq
            state.update {
                it.copy(inboxWorkbench = it.inboxWorkbench.copy(mutesLoading = true, mutesError = null))
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || mutesSeq != seq) return
                val list = ensureDemoMutesLocked().toList()
                state.update {
                    it.copy(
                        inboxWorkbench = it.inboxWorkbench.copy(
                            mutes = list,
                            mutesLoading = false,
                            mutesError = null,
                            mutesSupported = true,
                        ),
                    )
                }
            }
            return
        }

        if (transport == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && mutesSeq == seq) {
                    state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(mutesLoading = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val combined = ArrayList<SpatialInboxMuteEntry>()
                val seenKeys = HashSet<Pair<String?, String>>()
                var anySucceeded = false
                var firstFailure: Throwable? = null
                val resolved = resolveInboxManagers(transport, baselineManagers)
                for (mgr in resolved.managers) {
                    val res = runCatching {
                        withContext(RequestManager(mgr.orEmpty())) { transport.inboxMutes() }
                    }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    res.onSuccess { body ->
                        anySucceeded = true
                        for (entry in SpatialInboxModel.parseMutesResponse(body, manager = mgr)) {
                            if (seenKeys.add(entry.manager to entry.id)) {
                                combined += entry
                            }
                        }
                    }.onFailure { failure ->
                        if (firstFailure == null) firstFailure = failure
                    }
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || mutesSeq != seq) {
                        return@launch
                    }
                    mutesJob = null
                    if (anySucceeded) {
                        val sorted = combined.sortedByDescending { it.createdAt.orEmpty() }
                        val rosterErr = resolved.discoveryError
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    mutes = sorted,
                                    mutesLoading = false,
                                    mutesError = rosterErr?.let {
                                        SpatialInboxModel.redactError(it, current.selectedLanguageTag)
                                    },
                                    mutesSupported = true,
                                ),
                            )
                        }
                    } else {
                        val failure = firstFailure ?: IllegalStateException("Mutes failed")
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    mutesLoading = false,
                                    mutesSupported = if (unsupported) false else current.inboxWorkbench.mutesSupported,
                                    mutesError = if (unsupported) null else SpatialInboxModel.redactError(failure, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && mutesSeq == seq) {
                        mutesJob = null
                        if (state.value.inboxWorkbench.mutesLoading) {
                            state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(mutesLoading = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && mutesSeq == seq) {
                if (job.isActive) mutesJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun muteItem(itemId: String, tag: String, expectedHubGen: Long? = null) {
        val cleanId = itemId.trim()
        val cleanTag = tag.trim()
        if (cleanId.isEmpty() || cleanTag.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val option: SpatialInboxMuteOption?
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            option = target.muteOptions.firstOrNull { it.tag == cleanTag }
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            // Cancel stale mutes read so an older GET cannot drop the newly created mute.
            mutesJob?.cancel(); mutesJob = null; mutesSeq++
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        mutesLoading = false,
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                val created = SpatialInboxMuteEntry(
                    id = "demo-mute-${demoMuteSeq++}",
                    source = target.source,
                    sourceName = target.source,
                    tag = cleanTag,
                    value = option?.value ?: target.sender.orEmpty().ifBlank { target.title },
                    name = option?.name ?: target.sender.orEmpty().ifBlank { target.title },
                    createdAt = nowProvider().toString(),
                    manager = target.manager,
                )
                val list = ensureDemoMutesLocked()
                list.add(0, created)
                val settledIds = SpatialInboxModel.mutedItemAppIds(state.value.hubParity.inboxItems, target, option)
                applyMutedItemLocked(cleanId, created, settledIds, refreshDemoFolders = true)
            }
            return
        }

        if (transport == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching {
                    withContext(RequestManager(target.manager.orEmpty())) {
                        transport.muteInbox(target.hubId, cleanTag)
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { body ->
                        shouldRefresh = true
                        val created = (body["mute"] as? JsonObject)?.let {
                            SpatialInboxModel.parseSingleMute(it, manager = target.manager)
                        }
                        val settledIds = SpatialInboxModel.mutedItemAppIds(state.value.hubParity.inboxItems, target, option)
                        applyMutedItemLocked(cleanId, created, settledIds)
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(cleanId, failure)
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    fun unmute(muteId: String, manager: String? = null, expectedHubGen: Long? = null) {
        val cleanId = muteId.trim()
        if (cleanId.isEmpty()) return
        val cleanMgr = manager?.trim()?.takeIf(String::isNotEmpty)
        val opKey = "unmute:${cleanMgr.orEmpty()}:$cleanId"
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (opKey in state.value.inboxWorkbench.actingItemIds) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            // Cancel stale mutes read so an older GET cannot resurrect the removed mute.
            mutesJob?.cancel(); mutesJob = null; mutesSeq++
            itemActionJobs.remove(opKey)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[opKey] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        mutesLoading = false,
                        actingItemIds = it.inboxWorkbench.actingItemIds + opKey,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[opKey] != seq) return
                itemActionSeqs.remove(opKey)
                ensureDemoMutesLocked().removeAll { it.id == cleanId && it.manager == cleanMgr }
                state.update { current ->
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            actingItemIds = current.inboxWorkbench.actingItemIds - opKey,
                            mutes = current.inboxWorkbench.mutes.filterNot { it.id == cleanId && it.manager == cleanMgr },
                            feedback = SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.Unmuted),
                        ),
                    )
                }
            }
            return
        }

        if (transport == null) {
            clearItemActionLocked(hubGen, opKey, seq)
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching {
                    withContext(RequestManager(cleanMgr.orEmpty())) {
                        transport.unmuteInbox(cleanId)
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[opKey] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(opKey)
                    itemActionSeqs.remove(opKey)
                    res.onSuccess {
                        shouldRefresh = true
                        state.update { current ->
                            current.copy(
                                inboxWorkbench = current.inboxWorkbench.copy(
                                    actingItemIds = current.inboxWorkbench.actingItemIds - opKey,
                                    mutes = current.inboxWorkbench.mutes.filterNot { it.id == cleanId && it.manager == cleanMgr },
                                    feedback = SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.Unmuted),
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(opKey, failure)
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, opKey, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, opKey, seq, job)
    }

    // ---- 7. Create Task & Personal To-do from Inbox (`from-inbox`, `inbox/todo`) ----

    fun createTaskFromItem(
        itemId: String,
        title: String,
        notes: String = "",
        markDone: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = itemId.trim()
        val cleanTitle = title.trim()
        val cleanNotes = notes.trim().takeIf(String::isNotEmpty)
        if (cleanId.isEmpty() || cleanTitle.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val actions: InboxActionsTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            actions = if (isDemo) null else activeActionsLocked(hubGen)
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                val nowIso = nowProvider().toString()
                val newTodo = persona.core.contracts.Todo(
                    id = "demo-todo-inbox-${demoTaskSeq++}",
                    title = cleanTitle,
                    notes = cleanNotes.orEmpty(),
                    createdAt = nowIso,
                    updatedAt = nowIso,
                )
                state.update { current ->
                    val nextInbox = if (markDone) {
                        current.hubParity.inboxItems.map { item ->
                            if (item.id == cleanId) item.copy(done = true, unread = false, linkedStatusLine = cleanTitle)
                            else item
                        }
                    } else {
                        current.hubParity.inboxItems.map { item ->
                            if (item.id == cleanId) item.copy(linkedStatusLine = cleanTitle) else item
                        }
                    }
                    current.copy(
                        hubParity = current.hubParity.copy(
                            inboxItems = nextInbox,
                            todos = listOf(newTodo) + current.hubParity.todos,
                        ),
                        inboxWorkbench = current.inboxWorkbench.copy(
                            actingItemIds = current.inboxWorkbench.actingItemIds - cleanId,
                            actionEpoch = current.inboxWorkbench.actionEpoch + 1L,
                            feedback = SpatialInboxFeedback(
                                noticeKind = SpatialInboxNoticeKind.TaskCreated,
                                detail = cleanTitle,
                            ),
                        ),
                    )
                }
            }
            return
        }

        if (actions == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val request = InboxCreateTaskRequest(
            itemId = target.hubId,
            version = target.version,
            title = cleanTitle,
            notes = cleanNotes,
            markDone = markDone,
        )
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching { actions.createTaskFromInbox(request, manager = target.manager) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { created ->
                        shouldRefresh = true
                        val updated = if (markDone) {
                            target.copy(done = true, unread = false, linkedStatusLine = created.title)
                        } else {
                            target.copy(linkedStatusLine = created.title)
                        }
                        applyUpdatedItemLocked(
                            itemId = cleanId,
                            updated = updated,
                            notice = SpatialInboxNoticeKind.TaskCreated,
                            detail = created.title,
                            bumpActionEpoch = true,
                        )
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(cleanId, failure)
                    }
                }
                if (shouldRefresh) {
                    onInboxAndTodosChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    fun loadPersonalTodoSections(
        manager: String? = null,
        force: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanMgr = manager?.trim()?.takeIf {
            it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER
        }
        val mgrKey = cleanMgr.orEmpty()
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val actions: InboxActionsTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val wb = state.value.inboxWorkbench
            if (!force && (mgrKey in wb.personalTodoSectionsLoadedManagers || sectionsJobs[mgrKey]?.isActive == true)) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            actions = if (isDemo) null else activeActionsLocked(hubGen)
            if (force) {
                sectionsJobs.remove(mgrKey)?.cancel()
            }
            seq = (sectionsSeqs[mgrKey] ?: 0L) + 1L
            sectionsSeqs[mgrKey] = seq
            if (mgrKey in wb.personalTodoSectionsErrorsByManager) {
                state.update { cur ->
                    cur.copy(
                        inboxWorkbench = cur.inboxWorkbench.copy(
                            personalTodoSectionsErrorsByManager = cur.inboxWorkbench.personalTodoSectionsErrorsByManager - mgrKey,
                        ),
                    )
                }
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || sectionsSeqs[mgrKey] != seq) return
                val demoSections = SpatialInboxModel.demoPersonalTodoSections
                state.update {
                    val prev = it.inboxWorkbench
                    it.copy(
                        inboxWorkbench = prev.copy(
                            personalTodoSections = if (mgrKey.isEmpty()) demoSections else prev.personalTodoSections,
                            personalTodoSectionsLoaded = if (mgrKey.isEmpty()) true else prev.personalTodoSectionsLoaded,
                            personalTodoSectionsByManager = prev.personalTodoSectionsByManager + (mgrKey to demoSections),
                            personalTodoSectionsLoadedManagers = prev.personalTodoSectionsLoadedManagers + mgrKey,
                            personalTodoSectionsErrorsByManager = prev.personalTodoSectionsErrorsByManager - mgrKey,
                        ),
                    )
                }
            }
            return
        }

        if (actions == null) return

        val job = scope.launch(Dispatchers.IO) {
            try {
                val res = runCatching { actions.listPersonalTodoSections(manager = cleanMgr) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || sectionsSeqs[mgrKey] != seq) {
                        return@launch
                    }
                    sectionsJobs.remove(mgrKey)
                    res.onSuccess { raw ->
                        val sections = raw.map(String::trim).filter(String::isNotEmpty).distinct()
                        state.update {
                            val prev = it.inboxWorkbench
                            it.copy(
                                inboxWorkbench = prev.copy(
                                    personalTodoSections = if (mgrKey.isEmpty()) sections else prev.personalTodoSections,
                                    personalTodoSectionsLoaded = if (mgrKey.isEmpty()) true else prev.personalTodoSectionsLoaded,
                                    personalTodoSectionsByManager = prev.personalTodoSectionsByManager + (mgrKey to sections),
                                    personalTodoSectionsLoadedManagers = prev.personalTodoSectionsLoadedManagers + mgrKey,
                                    personalTodoSectionsErrorsByManager = prev.personalTodoSectionsErrorsByManager - mgrKey,
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        if (isRouteUnsupported(failure)) {
                            state.update {
                                val prev = it.inboxWorkbench
                                it.copy(
                                    inboxWorkbench = prev.copy(
                                        personalTodoSections = if (mgrKey.isEmpty()) emptyList() else prev.personalTodoSections,
                                        personalTodoSectionsLoaded = if (mgrKey.isEmpty()) true else prev.personalTodoSectionsLoaded,
                                        personalTodoSectionsByManager = prev.personalTodoSectionsByManager + (mgrKey to emptyList()),
                                        personalTodoSectionsLoadedManagers = prev.personalTodoSectionsLoadedManagers + mgrKey,
                                        personalTodoSectionsErrorsByManager = prev.personalTodoSectionsErrorsByManager - mgrKey,
                                    ),
                                )
                            }
                        } else {
                            state.update { current ->
                                val prev = current.inboxWorkbench
                                val msg = SpatialInboxModel.redactError(failure, current.selectedLanguageTag)
                                current.copy(
                                    inboxWorkbench = prev.copy(
                                        personalTodoSectionsErrorsByManager = prev.personalTodoSectionsErrorsByManager + (mgrKey to msg),
                                    ),
                                )
                            }
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && sectionsSeqs[mgrKey] == seq) {
                        sectionsJobs.remove(mgrKey)
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && sectionsSeqs[mgrKey] == seq) {
                if (job.isActive) sectionsJobs[mgrKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun createPersonalTodoFromItem(
        itemId: String,
        title: String,
        dueDate: String? = null,
        section: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = itemId.trim()
        val cleanTitle = title.trim()
        val cleanDue = dueDate?.trim()?.takeIf(String::isNotEmpty)
        if (cleanDue != null && SpatialTodosModel.parseIsoDateStrict(cleanDue) == null) return
        val cleanSection = section?.trim()?.takeIf(String::isNotEmpty)
        if (cleanId.isEmpty() || cleanTitle.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val actions: InboxActionsTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            actions = if (isDemo) null else activeActionsLocked(hubGen)
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                state.update { current ->
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            actingItemIds = current.inboxWorkbench.actingItemIds - cleanId,
                            actionEpoch = current.inboxWorkbench.actionEpoch + 1L,
                            feedback = SpatialInboxFeedback(
                                noticeKind = SpatialInboxNoticeKind.PersonalTodoCreated,
                                detail = cleanTitle,
                            ),
                        ),
                    )
                }
            }
            return
        }

        if (actions == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val request = InboxPersonalTodoRequest(
            itemId = target.hubId,
            version = target.version,
            title = cleanTitle,
            dueDate = cleanDue,
            section = cleanSection,
        )
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching { actions.createPersonalTodoFromInbox(request, manager = target.manager) }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { created ->
                        shouldRefresh = created != null
                        val mgrKey = target.manager?.trim()
                            ?.takeIf { it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER }
                            .orEmpty()
                        if (created != null) {
                            invalidatePersonalTodoSectionsLocked(mgrKey)
                        }
                        state.update { current ->
                            val prevWb = current.inboxWorkbench
                            current.copy(
                                inboxWorkbench = prevWb.copy(
                                    actingItemIds = prevWb.actingItemIds - cleanId,
                                    actionEpoch = prevWb.actionEpoch + 1L,
                                    personalTodoSectionsLoaded = if (created != null && mgrKey.isEmpty()) false else prevWb.personalTodoSectionsLoaded,
                                    personalTodoSectionsLoadedManagers = if (created != null) {
                                        prevWb.personalTodoSectionsLoadedManagers - mgrKey
                                    } else {
                                        prevWb.personalTodoSectionsLoadedManagers
                                    },
                                    personalTodoSectionsErrorsByManager = if (created != null) {
                                        prevWb.personalTodoSectionsErrorsByManager - mgrKey
                                    } else {
                                        prevWb.personalTodoSectionsErrorsByManager
                                    },
                                    feedback = if (created != null) {
                                        SpatialInboxFeedback(
                                            noticeKind = SpatialInboxNoticeKind.PersonalTodoCreated,
                                            detail = created.title,
                                        )
                                    } else {
                                        SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.PersonalTodoSkipped)
                                    },
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(cleanId, failure)
                    }
                }
                if (shouldRefresh) {
                    onInboxAndTodosChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    // ---- 8. Hand Off to Assistant (`POST /api/v1/inbox/{id}/handoff`) ----

    fun handOffItem(itemId: String, text: String, expectedHubGen: Long? = null) {
        val cleanId = itemId.trim()
        val cleanText = text.trim()
        if (cleanId.isEmpty() || cleanText.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val target: InboxItemSummary
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val transport: InboxAssistantTransport?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isItemBusyLocked(cleanId)) return
            target = findItemLocked(cleanId) ?: return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            transport = if (isDemo) null else activeTransportLocked(hubGen)
            itemActionJobs.remove(cleanId)?.cancel()
            seq = ++keyedOpSeq
            itemActionSeqs[cleanId] = seq
            state.update {
                it.copy(
                    inboxWorkbench = it.inboxWorkbench.copy(
                        actingItemIds = it.inboxWorkbench.actingItemIds + cleanId,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || itemActionSeqs[cleanId] != seq) return
                itemActionSeqs.remove(cleanId)
                val updated = target.copy(unread = false)
                applyUpdatedItemLocked(cleanId, updated, SpatialInboxNoticeKind.HandedOff, bumpActionEpoch = true)
            }
            return
        }

        if (transport == null) {
            clearItemActionLocked(hubGen, cleanId, seq)
            return
        }

        val clientId = "sp-ho-${UUID.randomUUID()}"
        val job = scope.launch(Dispatchers.IO) {
            var shouldRefresh = false
            try {
                val res = runCatching {
                    withContext(RequestManager(target.manager.orEmpty())) {
                        transport.handOff(target.hubId, cleanText, clientId)
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || itemActionSeqs[cleanId] != seq) {
                        return@launch
                    }
                    itemActionJobs.remove(cleanId)
                    itemActionSeqs.remove(cleanId)
                    res.onSuccess { body ->
                        shouldRefresh = true
                        val parsed = SpatialParityCodecs.parseSingleInboxItem(body, fallbackManager = target.manager)
                        val updated = if (parsed != null && parsed.id == cleanId) {
                            parsed.copy(
                                folder = parsed.folder ?: target.folder,
                                folderBy = parsed.folderBy ?: target.folderBy,
                                suggestion = parsed.suggestion ?: target.suggestion,
                                muteOptions = parsed.muteOptions.ifEmpty { target.muteOptions },
                            )
                        } else {
                            target
                        }
                        applyUpdatedItemLocked(cleanId, updated, SpatialInboxNoticeKind.HandedOff, bumpActionEpoch = true)
                    }.onFailure { failure ->
                        applyItemActionFailureLocked(cleanId, failure)
                    }
                }
                if (shouldRefresh) {
                    onInboxChanged(hubGen)
                }
            } finally {
                clearItemActionOnFinallyLocked(hubGen, connection, cleanId, seq)
            }
        }
        registerItemActionJobLocked(hubGen, connection, cleanId, seq, job)
    }

    // ---- Internal Atomic State Helpers (caller MUST hold hubStorageLock) ----

    private fun applyUpdatedItemLocked(
        itemId: String,
        updated: InboxItemSummary,
        notice: SpatialInboxNoticeKind,
        detail: String? = null,
        bumpActionEpoch: Boolean = false,
        refreshDemoFolders: Boolean = false,
    ) {
        state.update { current ->
            val nextMain = current.hubParity.inboxItems.map { if (it.id == itemId) updated else it }
            val nextHistory = current.inboxDoneHistory.map { if (it.id == itemId) updated else it }
            val nextFolders = if (refreshDemoFolders) {
                SpatialInboxModel.mergedFolders(emptyList(), nextMain)
            } else {
                current.inboxWorkbench.folders
            }
            current.copy(
                hubParity = current.hubParity.copy(inboxItems = nextMain),
                inboxDoneHistory = nextHistory,
                inboxWorkbench = current.inboxWorkbench.copy(
                    actingItemIds = current.inboxWorkbench.actingItemIds - itemId,
                    folders = nextFolders,
                    actionEpoch = if (bumpActionEpoch) current.inboxWorkbench.actionEpoch + 1L else current.inboxWorkbench.actionEpoch,
                    feedback = SpatialInboxFeedback(noticeKind = notice, detail = detail),
                ),
            )
        }
    }

    private fun applyBulkMutationLocked(
        changedAppIds: Set<String>,
        action: InboxBulkAction,
        noticeKind: SpatialInboxNoticeKind,
        skippedCount: Int,
        undoToken: SpatialInboxUndoToken?,
        refreshDemoFolders: Boolean = false,
    ) {
        val markDone = action != InboxBulkAction.Reopen
        state.update { current ->
            val nextMain: List<InboxItemSummary>
            val nextHistory: List<InboxItemSummary>
            if (markDone) {
                nextMain = current.hubParity.inboxItems.map { item ->
                    if (item.id in changedAppIds) {
                        item.copy(
                            done = true,
                            unread = false,
                            doneBy = if (action == InboxBulkAction.Dismiss) "dismissed" else item.doneBy,
                        )
                    } else {
                        item
                    }
                }
                nextHistory = current.inboxDoneHistory
            } else {
                val historyRestored = current.inboxDoneHistory
                    .filter { it.id in changedAppIds }
                    .map { it.copy(done = false, doneBy = null) }
                val mainIds = current.hubParity.inboxItems.mapTo(HashSet()) { it.id }
                val updatedMain = current.hubParity.inboxItems.map { item ->
                    if (item.id in changedAppIds) item.copy(done = false, doneBy = null) else item
                }
                nextMain = historyRestored.filter { it.id !in mainIds } + updatedMain
                nextHistory = current.inboxDoneHistory.filterNot { it.id in changedAppIds }
            }
            val nextFolders = if (refreshDemoFolders) {
                SpatialInboxModel.mergedFolders(emptyList(), nextMain)
            } else {
                current.inboxWorkbench.folders
            }
            current.copy(
                hubParity = current.hubParity.copy(inboxItems = nextMain),
                inboxDoneHistory = nextHistory,
                inboxWorkbench = current.inboxWorkbench.copy(
                    bulkRunning = false,
                    pendingBulkUndo = undoToken,
                    folders = nextFolders,
                    feedback = SpatialInboxFeedback(
                        noticeKind = noticeKind,
                        count = changedAppIds.size,
                        skippedCount = skippedCount,
                    ),
                ),
            )
        }
    }

    private fun applyMutedItemLocked(
        itemId: String,
        created: SpatialInboxMuteEntry?,
        settledAppIds: Set<String>,
        refreshDemoFolders: Boolean = false,
    ) {
        state.update { current ->
            val nextMain = current.hubParity.inboxItems.map { item ->
                if (item.id in settledAppIds) item.copy(done = true, unread = false, doneBy = "muted") else item
            }
            val nextMutes = if (created != null) {
                listOf(created) + current.inboxWorkbench.mutes.filterNot {
                    it.id == created.id && it.manager == created.manager
                }
            } else {
                current.inboxWorkbench.mutes
            }
            val nextFolders = if (refreshDemoFolders) {
                SpatialInboxModel.mergedFolders(emptyList(), nextMain)
            } else {
                current.inboxWorkbench.folders
            }
            current.copy(
                hubParity = current.hubParity.copy(inboxItems = nextMain),
                inboxWorkbench = current.inboxWorkbench.copy(
                    actingItemIds = current.inboxWorkbench.actingItemIds - itemId,
                    mutes = nextMutes,
                    folders = nextFolders,
                    actionEpoch = current.inboxWorkbench.actionEpoch + 1L,
                    feedback = SpatialInboxFeedback(
                        noticeKind = SpatialInboxNoticeKind.Muted,
                        count = settledAppIds.size,
                    ),
                ),
            )
        }
    }

    private fun buildDraftLoadingEntry(
        prev: SpatialInboxItemDraftState?,
        keepCached: Boolean,
        workbenchInstanceId: Long?,
        requestToken: SpatialInboxDraftToken,
    ): SpatialInboxItemDraftState = if (keepCached && prev != null) {
        // Keep prior cached metadata atomic with its text until replacement succeeds (`publishDraftReadyOffLock`).
        prev.copy(
            drafting = true,
            error = null,
            guardToken = requestToken,
        )
    } else {
        // Publish workbenchInstanceId on an uncached first generation (or after invalidation) so a remounted
        // workbench recognizes the in-flight WB1 request without resurrecting any previously invalidated text.
        SpatialInboxItemDraftState(
            drafting = true,
            generatedDraft = null,
            draftEpoch = prev?.draftEpoch ?: 0L,
            error = null,
            baseEditRevision = null,
            workbenchInstanceId = workbenchInstanceId,
            guardToken = requestToken,
        )
    }

    /** Builds replacement draft map OUTSIDE [hubStorageLock] and commits atomically on snapshot identity match (R4). */
    private fun commitDraftMutationOffLock(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        itemId: String,
        seq: Long,
        token: SpatialInboxDraftToken,
        buildNext: (Map<String, SpatialInboxItemDraftState>, MutableList<String>) -> Map<String, SpatialInboxItemDraftState>,
    ) {
        while (true) {
            val snapshotMap = state.value.inboxWorkbench.draftsByItemId
            val evicted = ArrayList<String>()
            val pruned = buildNext(snapshotMap, evicted)
            val done = synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen ||
                    activeLiveConnectionLocked() !== connection ||
                    draftSeqs[itemId] != seq ||
                    token.isCancelledOrInvalidated()
                ) {
                    return@synchronized true
                }
                val wb = state.value.inboxWorkbench
                if (wb.draftsByItemId !== snapshotMap) return@synchronized false
                val (nextDrafts, nextSnapId) = recordDraftSnapshotLocked(pruned, itemId, evicted)
                state.update { current ->
                    val nextPending = if (current.inboxWorkbench.pendingDraftTokens[itemId] === token) {
                        current.inboxWorkbench.pendingDraftTokens - itemId
                    } else {
                        current.inboxWorkbench.pendingDraftTokens
                    }
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            draftsByItemId = nextDrafts,
                            draftsSnapshotId = nextSnapId,
                            pendingDraftTokens = nextPending,
                        ),
                    )
                }
                true
            }
            if (done) return
        }
    }

    private fun applyDraftReadyInlineLocked(
        itemId: String,
        text: String,
        baseEditRevision: Long?,
        workbenchInstanceId: Long?,
        announceReady: Boolean,
        token: SpatialInboxDraftToken,
    ) {
        val nextEpoch = ++globalDraftEpoch
        token.detachCancelAction()
        val wb = state.value.inboxWorkbench
        val prev = wb.draftsByItemId[itemId] ?: SpatialInboxItemDraftState()
        // Reuse the request token so any concurrent user invalidation is preserved atomically and
        // original `tokenSeq` remains intact across completion!
        val nextEntry = prev.copy(
            drafting = false,
            generatedDraft = text,
            draftEpoch = nextEpoch,
            error = null,
            baseEditRevision = baseEditRevision,
            workbenchInstanceId = workbenchInstanceId,
            guardToken = token,
        )
        val evicted = ArrayList<String>()
        val pruned = pruneInactiveDrafts((wb.draftsByItemId - itemId) + (itemId to nextEntry), keepId = itemId, evictedOut = evicted)
        val (nextDrafts, nextSnapId) = recordDraftSnapshotLocked(pruned, itemId, evicted)
        val nextFeedback = if (announceReady) {
            SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.DraftReady)
        } else {
            wb.feedback
        }
        if (announceReady) {
            token.clearPendingReady()
            claimReadySlotLocked(token)
        } else {
            token.setPendingReady(
                epoch = nextEpoch,
                feedbackAtCompletion = nextFeedback,
                readyBannerGenAtCompletion = readyBannerGen,
            )
        }
        state.update { current ->
            val nextPending = if (current.inboxWorkbench.pendingDraftTokens[itemId] === token) {
                current.inboxWorkbench.pendingDraftTokens - itemId
            } else {
                current.inboxWorkbench.pendingDraftTokens
            }
            current.copy(
                inboxWorkbench = current.inboxWorkbench.copy(
                    draftsByItemId = nextDrafts,
                    draftsSnapshotId = nextSnapId,
                    pendingDraftTokens = nextPending,
                    feedback = nextFeedback,
                ),
            )
        }
    }

    private fun publishDraftReadyOffLock(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        itemId: String,
        seq: Long,
        token: SpatialInboxDraftToken,
        text: String,
        baseEditRevision: Long?,
        workbenchInstanceId: Long?,
        announceReady: Boolean,
    ) {
        val allocatedEpoch = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen ||
                activeLiveConnectionLocked() !== connection ||
                draftSeqs[itemId] != seq ||
                token.isCancelledOrInvalidated()
            ) {
                return
            }
            ++globalDraftEpoch
        }
        while (true) {
            val snapshotMap = state.value.inboxWorkbench.draftsByItemId
            val prev = snapshotMap[itemId] ?: SpatialInboxItemDraftState()
            // Preserve the exact request token through terminal publication so any concurrent user
            // edit before `state.update` stays invalidated AND original `tokenSeq` survives completion!
            val nextEntry = prev.copy(
                drafting = false,
                generatedDraft = text,
                draftEpoch = allocatedEpoch,
                error = null,
                baseEditRevision = baseEditRevision,
                workbenchInstanceId = workbenchInstanceId,
                guardToken = token,
            )
            val evicted = ArrayList<String>()
            val pruned = pruneInactiveDrafts((snapshotMap - itemId) + (itemId to nextEntry), keepId = itemId, evictedOut = evicted)
            val done = synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen ||
                    activeLiveConnectionLocked() !== connection ||
                    draftSeqs[itemId] != seq ||
                    token.isCancelledOrInvalidated()
                ) {
                    return@synchronized true
                }
                val wb = state.value.inboxWorkbench
                if (wb.draftsByItemId !== snapshotMap) return@synchronized false
                token.detachCancelAction()
                if (token.isCancelledOrInvalidated()) return@synchronized true
                draftJobs.remove(itemId)
                draftSeqs.remove(itemId)
                val (nextDrafts, nextSnapId) = recordDraftSnapshotLocked(pruned, itemId, evicted)
                val nextFeedback = if (announceReady && !token.isInvalidated()) {
                    SpatialInboxFeedback(noticeKind = SpatialInboxNoticeKind.DraftReady)
                } else {
                    wb.feedback
                }
                if (announceReady && !token.isInvalidated()) {
                    token.clearPendingReady()
                    claimReadySlotLocked(token)
                } else if (!token.isInvalidated()) {
                    token.setPendingReady(
                        epoch = allocatedEpoch,
                        feedbackAtCompletion = nextFeedback,
                        readyBannerGenAtCompletion = readyBannerGen,
                    )
                }
                state.update { current ->
                    val nextPending = if (current.inboxWorkbench.pendingDraftTokens[itemId] === token) {
                        current.inboxWorkbench.pendingDraftTokens - itemId
                    } else {
                        current.inboxWorkbench.pendingDraftTokens
                    }
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            draftsByItemId = nextDrafts,
                            draftsSnapshotId = nextSnapId,
                            pendingDraftTokens = nextPending,
                            feedback = nextFeedback,
                        ),
                    )
                }
                // Remove from activeDraftTokens AFTER publishing nextEntry so concurrent invalidateDraft
                // always observes `token` in either activeDraftTokens or state.value without a gap.
                activeDraftTokens.remove(itemId, token)
                true
            }
            if (done) return
        }
    }

    private fun publishDraftFailureOffLock(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        itemId: String,
        seq: Long,
        token: SpatialInboxDraftToken,
        failure: Throwable,
    ) {
        val unsupported = isRouteUnsupported(failure)
        val errText = if (unsupported) null else SpatialInboxModel.redactError(failure, state.value.selectedLanguageTag)
        val nextFeedback = SpatialInboxFeedback(
            noticeKind = if (unsupported) SpatialInboxNoticeKind.Unsupported else null,
            detail = errText,
            isError = true,
        )
        while (true) {
            val snapshotMap = state.value.inboxWorkbench.draftsByItemId
            val prev = snapshotMap[itemId]
            val keepCached = prev != null && prev.generatedDraft != null && !prev.guardToken.isInvalidated() && !token.isInvalidated()
            if (keepCached) {
                token.inheritSettlementFrom(prev.guardToken)
            }
            val evicted = ArrayList<String>()
            val pruned = if (errText == null && !keepCached) {
                snapshotMap - itemId
            } else {
                val base = if (keepCached) prev else SpatialInboxItemDraftState(
                    draftEpoch = prev?.draftEpoch ?: 0L,
                    guardToken = token,
                )
                pruneInactiveDrafts(
                    (snapshotMap - itemId) + (
                        itemId to base.copy(
                            drafting = false,
                            error = errText,
                            guardToken = token,
                        )
                        ),
                    keepId = itemId,
                    evictedOut = evicted,
                )
            }
            val done = synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen ||
                    activeLiveConnectionLocked() !== connection ||
                    draftSeqs[itemId] != seq ||
                    token.isCancelledOrInvalidated()
                ) {
                    return@synchronized true
                }
                val wb = state.value.inboxWorkbench
                if (wb.draftsByItemId !== snapshotMap) return@synchronized false
                token.detachCancelAction()
                if (token.isCancelledOrInvalidated()) return@synchronized true
                draftJobs.remove(itemId)
                draftSeqs.remove(itemId)
                token.clearPendingReady()
                val (nextDrafts, nextSnapId) = recordDraftSnapshotLocked(pruned, itemId, evicted)
                state.update { current ->
                    val nextPending = if (current.inboxWorkbench.pendingDraftTokens[itemId] === token) {
                        current.inboxWorkbench.pendingDraftTokens - itemId
                    } else {
                        current.inboxWorkbench.pendingDraftTokens
                    }
                    current.copy(
                        inboxWorkbench = current.inboxWorkbench.copy(
                            draftsByItemId = nextDrafts,
                            draftsSnapshotId = nextSnapId,
                            pendingDraftTokens = nextPending,
                            feedback = nextFeedback,
                        ),
                    )
                }
                activeDraftTokens.remove(itemId, token)
                true
            }
            if (done) return
        }
    }

    private fun clearDraftLoadingOffLock(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        itemId: String,
        seq: Long,
        token: SpatialInboxDraftToken,
    ) {
        while (true) {
            val snapshotMap = state.value.inboxWorkbench.draftsByItemId
            val prev = snapshotMap[itemId]
            val invalidated = token.isInvalidated() || prev?.guardToken?.isInvalidated() == true
            val keepCached = prev != null && prev.generatedDraft != null && !invalidated
            if (keepCached) {
                token.inheritSettlementFrom(prev.guardToken)
            }
            val evicted = ArrayList<String>()
            val pruned = if (prev == null || (!prev.drafting && !invalidated)) {
                snapshotMap
            } else if (!keepCached && prev.error == null) {
                snapshotMap - itemId
            } else {
                pruneInactiveDrafts(
                    (snapshotMap - itemId) + (
                        itemId to prev.copy(
                            drafting = false,
                            generatedDraft = if (keepCached) prev.generatedDraft else null,
                            baseEditRevision = if (keepCached) prev.baseEditRevision else null,
                            workbenchInstanceId = if (keepCached) prev.workbenchInstanceId else null,
                            guardToken = token,
                        )
                        ),
                    keepId = itemId,
                    evictedOut = evicted,
                )
            }
            val done = synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || draftSeqs[itemId] != seq) {
                    return@synchronized true
                }
                val wb = state.value.inboxWorkbench
                if (wb.draftsByItemId !== snapshotMap) return@synchronized false
                draftJobs.remove(itemId)
                draftSeqs.remove(itemId)
                token.detachCancelAction()
                if (invalidated) {
                    releaseReadySlotLocked(prev?.guardToken)
                    releaseReadySlotLocked(token)
                    prev?.guardToken?.clearPendingReady()
                    token.clearPendingReady()
                }
                val clearBanner = readyDraftCount == 0
                val nextFeedback = if (clearBanner && wb.feedback?.noticeKind == SpatialInboxNoticeKind.DraftReady) {
                    null
                } else {
                    wb.feedback
                }
                val nextPending = if (wb.pendingDraftTokens[itemId] === token) {
                    wb.pendingDraftTokens - itemId
                } else {
                    wb.pendingDraftTokens
                }
                if (pruned !== snapshotMap || nextFeedback !== wb.feedback || nextPending !== wb.pendingDraftTokens) {
                    val published = if (pruned !== snapshotMap) {
                        recordDraftSnapshotLocked(pruned, itemId, evicted)
                    } else {
                        null
                    }
                    val nextDrafts = published?.first ?: snapshotMap
                    val nextSnapId = published?.second ?: wb.draftsSnapshotId
                    state.update { current ->
                        current.copy(
                            inboxWorkbench = current.inboxWorkbench.copy(
                                draftsByItemId = nextDrafts,
                                draftsSnapshotId = nextSnapId,
                                pendingDraftTokens = nextPending,
                                feedback = nextFeedback,
                            ),
                        )
                    }
                }
                activeDraftTokens.remove(itemId, token)
                true
            }
            if (done) return
        }
    }

    private fun applyItemActionFailureLocked(opKey: String, failure: Throwable) {
        val unsupported = isRouteUnsupported(failure)
        state.update { current ->
            current.copy(
                inboxWorkbench = current.inboxWorkbench.copy(
                    actingItemIds = current.inboxWorkbench.actingItemIds - opKey,
                    feedback = SpatialInboxFeedback(
                        noticeKind = if (unsupported) SpatialInboxNoticeKind.Unsupported else null,
                        detail = if (unsupported) null else SpatialInboxModel.redactError(failure, current.selectedLanguageTag),
                        isError = true,
                    ),
                ),
            )
        }
    }

    private fun clearItemActionLocked(hubGen: Long, opKey: String, seq: Long) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && itemActionSeqs[opKey] == seq) {
                itemActionSeqs.remove(opKey)
                state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(actingItemIds = it.inboxWorkbench.actingItemIds - opKey)) }
            }
        }
    }

    private fun clearItemActionOnFinallyLocked(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        opKey: String,
        seq: Long,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && itemActionSeqs[opKey] == seq) {
                itemActionJobs.remove(opKey)
                itemActionSeqs.remove(opKey)
                if (opKey in state.value.inboxWorkbench.actingItemIds) {
                    state.update { it.copy(inboxWorkbench = it.inboxWorkbench.copy(actingItemIds = it.inboxWorkbench.actingItemIds - opKey)) }
                }
            }
        }
    }

    private fun registerItemActionJobLocked(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        opKey: String,
        seq: Long,
        job: Job,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && itemActionSeqs[opKey] == seq) {
                if (job.isActive) itemActionJobs[opKey] = job
            } else {
                job.cancel()
            }
        }
    }

    private fun isRouteUnsupported(err: Throwable): Boolean {
        if (err is UnsupportedOperationException) return true
        val hf = err as? HubFailure ?: return false
        return hf.status == 404 || hf.status == 405 || hf.status == 501
    }
}
