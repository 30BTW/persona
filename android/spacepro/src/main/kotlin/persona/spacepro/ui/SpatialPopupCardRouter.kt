package persona.spacepro.ui

import java.util.Locale
import persona.core.contracts.Interaction
import persona.core.contracts.NotifyEvent
import persona.core.contracts.parseTime
import persona.spacepro.state.PopupSuppression

/** Where a resident card appears in space. */
enum class PopupPlacement { AnchorSide, BelowGaze }

enum class PopupPriority { Normal, Urgent }

enum class PopupSource { Interaction, Notify }

enum class PopupDegradeReason { AnchorInvisible, OpenFailed, FirstFrameTimeout }

enum class PopupHideReason { Timeout, Resolved, Dismissed, Reopened, AnchorInvisible, Responded }

enum class PopupSuppressReason { QuietHours, LowDistraction, RecentUserAction }

/** How the user confirmed a response. L2 approvals only accept [Pinch]; voice can still deny or dismiss them. */
enum class ConfirmationMethod { Pinch, Voice }

enum class PopupResponse(val affirmative: Boolean) {
    Approve(true),
    Deny(false),
    Dismiss(false),
    Snooze(false),
}

enum class PopupVoiceCommand { Approve, Deny, Dismiss, Unrecognized }

enum class PopupRejectionReason {
    NoActiveCard,
    ItemMismatch,
    Expired,
    AlreadyResolved,
    L2RequiresPinch,
    Unrecognized,
}

/** One pending resident item (approval, question, alert or reminder) routed by [SpatialPopupCardRouter]. */
data class PopupItem(
    val id: String,
    val source: PopupSource,
    val kind: String,
    val machineId: String,
    val sessionId: String,
    val title: String,
    val body: String,
    val priority: PopupPriority,
    val placement: PopupPlacement,
    /** Auto-retract after first frame, or null to stay until handled or expired. */
    val timeoutMs: Long?,
    val expiresAtMs: Long? = null,
    /** L2 (outward send / high-risk approval): affirmative responses require a pinch confirmation. */
    val l2: Boolean = false,
    /** Password / sign-in card: content is neither shown nor spoken. */
    val secret: Boolean = false,
    val blocking: Boolean = false,
    val createdAtMs: Long,
    /** The hub's own `created_at` text, echoed unchanged in receipts: the alert lease is matched on the exact instant. */
    val createdAt: String? = null,
    /** Whether a single pinch can answer it. Everything else opens the full card instead. */
    val approvable: Boolean = false,
) {
    val requiresPinch: Boolean get() = l2

    /** Whether the hub can hold an alert for this card, so that showing it is worth a receipt. */
    val acceptsReceipt: Boolean
        get() = source == PopupSource.Interaction || kind == "interaction" ||
            id.startsWith(SpatialPopupCardRouter.TODO_ASK_CARD_PREFIX)

    /** Only a blocking approval (urgent, no timeout, not secret) auto-reopens once after 20 s. */
    val autoReopenEligible: Boolean get() = priority == PopupPriority.Urgent && timeoutMs == null && !secret
}

/** The one card currently open, with its first-frame receipt and auto-reopen bookkeeping. */
data class PopupCard(
    val item: PopupItem,
    val openedAtMs: Long,
    val firstFrameShownAtMs: Long? = null,
    val autoReopenCount: Int = 0,
) {
    val awaitingFirstFrame: Boolean get() = firstFrameShownAtMs == null
}

data class PopupRouterState(
    val activeCard: PopupCard? = null,
    /** Waiting for the single card slot, in arrival order (the highest priority is shown first). */
    val queue: List<PopupItem> = emptyList(),
    /** Held back by quiet hours / low-distraction / recent activity, or by an invisible anchor while immersive. */
    val deferred: List<PopupItem> = emptyList(),
    /** Still pending after being retracted, resolved-by-timeout or degraded; counted on the anchor, never auto-shown. */
    val hiddenPending: List<PopupItem> = emptyList(),
    val anchorVisible: Boolean = true,
    val immersive: Boolean = false,
    val suppression: PopupSuppression = PopupSuppression.None,
    val lastUserActionAtMs: Long? = null,
    val silentCompletionCount: Int = 0,
    val highlightedItemId: String? = null,
) {
    val pendingCount: Int
        get() = (if (activeCard != null) 1 else 0) + queue.size + deferred.size + hiddenPending.size

    val pendingItems: List<PopupItem>
        get() = listOfNotNull(activeCard?.item) + queue + deferred + hiddenPending
}

sealed interface PopupDecision {
    data class Shown(val card: PopupCard) : PopupDecision
    data class Queued(val item: PopupItem) : PopupDecision
    data class Degraded(val item: PopupItem, val reason: PopupDegradeReason) : PopupDecision
    data class Suppressed(val item: PopupItem, val reason: PopupSuppressReason) : PopupDecision
    data class Replaced(val item: PopupItem) : PopupDecision
    data class Duplicate(val id: String) : PopupDecision
    data class SilentUpdate(val completionCount: Int) : PopupDecision
    data class Ignored(val reason: String) : PopupDecision
}

sealed interface PopupCommandResult {
    data class Executed(val item: PopupItem, val response: PopupResponse, val method: ConfirmationMethod) : PopupCommandResult
    data class Rejected(val reason: PopupRejectionReason) : PopupCommandResult
    data object Unrecognized : PopupCommandResult
}

/** The single gate every resident card response passes through: L2 approvals can never be approved by voice. */
object SpatialPopupConfirmationPolicy {
    fun requiresPinch(item: PopupItem): Boolean = item.l2

    fun allowsVoiceAffirmative(item: PopupItem): Boolean = !item.l2

    fun allows(item: PopupItem, response: PopupResponse, method: ConfirmationMethod): Boolean =
        !(item.l2 && response.affirmative && method == ConfirmationMethod.Voice)
}

/**
 * Resident spatial popup state machine (E-track design):
 * - ordinary cards expand beside the anchor and retract after 12 s; high-priority alerts show below gaze for 8 s;
 * - blocking / L2 approvals show one at a time below gaze until handled or expired, auto-reopening once at 20 s;
 * - task completion only updates the anchor; duplicate deliveries and resolved / expired items never pop;
 * - quiet hours, low-distraction mode or a recent Persona action only update the anchor and defer the card;
 * - an invisible anchor (immersive app) degrades to notification/phone and re-pops one highest-priority card on exit;
 * - opening waits for a first-frame receipt; open failure or no receipt within 1 s degrades instead of dropping;
 * - gaze hover only highlights; every L2 approval requires a pinch confirmation.
 *
 * Pure Kotlin (no Compose / Android dependencies) so the whole transition table is JVM-testable.
 */
class SpatialPopupCardRouter(
    private val openWindow: (PopupItem) -> Boolean = { true },
    private val onFirstFrameShownReceipt: (PopupItem) -> Unit = {},
    private val onDegrade: (PopupItem, PopupDegradeReason) -> Unit = { _, _ -> },
    private val onCardShown: (PopupCard) -> Unit = {},
    private val onCardHidden: (PopupItem, PopupHideReason) -> Unit = { _, _ -> },
    private val onResponded: (PopupItem, PopupResponse, ConfirmationMethod) -> Unit = { _, _, _ -> },
    private val onStateChanged: (PopupRouterState) -> Unit = {},
) {
    var state: PopupRouterState = PopupRouterState()
        private set

    private val seenDeliveryIds = LinkedHashSet<String>()
    private val resolvedIds = LinkedHashSet<String>()
    private var syntheticSeq = 0L

    @Synchronized
    fun onNotifyEvent(
        event: NotifyEvent,
        nowMs: Long,
        pendingInteractions: List<Interaction> = emptyList(),
        suppression: PopupSuppression = state.suppression,
    ): PopupDecision {
        val deliveryId = event.deliveryId?.trim()?.takeIf { it.isNotEmpty() }
        if (deliveryId != null && deliveryId in seenDeliveryIds) return PopupDecision.Duplicate(deliveryId)
        if (deliveryId != null) seenDeliveryIds.add(deliveryId)
        val kind = event.kind.trim().lowercase(Locale.ROOT)
        when (kind) {
            "done" -> {
                val next = state.copy(silentCompletionCount = state.silentCompletionCount + 1)
                publish(next)
                return PopupDecision.SilentUpdate(next.silentCompletionCount)
            }
            "unknown", "" -> return PopupDecision.Ignored("unknown_kind")
        }
        if (kind == "interaction") {
            val interactionId = event.interactionId?.trim().orEmpty()
            val interaction = pendingInteractions.firstOrNull { it.id == interactionId }
            // The hub broadcasts the interaction first and opens the alert lease with this event. A receipt sent for a
            // card that was already on screen arrived before the lease existed, so it is repeated here.
            repeatReceiptIfShown(interactionId)
            if (interaction != null) {
                val item = popupItemFromInteraction(interaction, nowMs)
                    ?: return PopupDecision.Ignored("filtered_interaction")
                return enqueue(item, nowMs, suppression)
            }
            val id = interactionId.takeIf { it.isNotEmpty() }
                ?: event.id?.trim()?.takeIf { it.isNotEmpty() }
                ?: deliveryId
                ?: nextSyntheticId("interaction")
            val item = PopupItem(
                id = id,
                source = PopupSource.Notify,
                kind = "interaction",
                machineId = event.machineId,
                sessionId = event.sessionId,
                title = event.title,
                body = event.body,
                priority = PopupPriority.Normal,
                placement = PopupPlacement.AnchorSide,
                timeoutMs = NORMAL_CARD_TIMEOUT_MS,
                l2 = true,
                createdAtMs = nowMs,
            )
            return enqueue(item, nowMs, suppression)
        }
        if (kind == "alert") {
            val id = event.id?.trim()?.takeIf { it.isNotEmpty() } ?: deliveryId ?: nextSyntheticId("alert")
            val existing = state.pendingItems.firstOrNull { it.id == id }
            val replacement = PopupItem(
                id = id,
                source = PopupSource.Notify,
                kind = "alert",
                machineId = event.machineId,
                sessionId = event.sessionId,
                title = event.title,
                body = event.body,
                priority = PopupPriority.Urgent,
                placement = PopupPlacement.BelowGaze,
                timeoutMs = URGENT_ALERT_TIMEOUT_MS,
                createdAtMs = existing?.createdAtMs ?: nowMs,
            )
            if (existing != null) {
                replacePending(id, replacement)
                return PopupDecision.Replaced(replacement)
            }
            return enqueue(replacement, nowMs, suppression)
        }
        val todoCardId = event.todoId?.trim()?.takeIf { it.isNotEmpty() }?.let { TODO_ASK_CARD_PREFIX + it }
        val id = todoCardId ?: event.id?.trim()?.takeIf { it.isNotEmpty() } ?: deliveryId ?: nextSyntheticId(kind)
        if (state.pendingItems.any { it.id == id }) return PopupDecision.Duplicate(id)
        val item = PopupItem(
            id = id,
            source = PopupSource.Notify,
            kind = kind,
            machineId = event.machineId,
            sessionId = event.sessionId,
            title = event.title,
            body = event.body,
            priority = PopupPriority.Normal,
            placement = PopupPlacement.AnchorSide,
            timeoutMs = NORMAL_CARD_TIMEOUT_MS,
            createdAtMs = nowMs,
        )
        return enqueue(item, nowMs, suppression)
    }

    @Synchronized
    fun onInteractionEvent(
        interaction: Interaction,
        nowMs: Long,
        suppression: PopupSuppression = state.suppression,
    ): PopupDecision {
        val item = popupItemFromInteraction(interaction, nowMs) ?: return PopupDecision.Ignored("filtered_interaction")
        val existing = state.pendingItems.firstOrNull { it.id == item.id }
        if (existing != null) {
            // A notify frame can overtake the interaction; its placeholder has no actions, so the full card replaces it.
            if (existing.source == PopupSource.Interaction) return PopupDecision.Duplicate(item.id)
            replacePending(item.id, item)
            return PopupDecision.Replaced(item)
        }
        return enqueue(item, nowMs, suppression)
    }

    @Synchronized
    fun onInteractionResolved(id: String, nowMs: Long): Boolean = removeItem(id, PopupHideReason.Resolved, nowMs)

    /** Marks an item resolved from outside (mobile / another client) and removes any card showing it. */
    @Synchronized
    fun resolveItem(id: String, nowMs: Long): Boolean = removeItem(id, PopupHideReason.Resolved, nowMs)

    /** Called by the card window once its first frame is actually on screen; relays the receipt. */
    @Synchronized
    fun reportFirstFrameShown(itemId: String, nowMs: Long): Boolean {
        val card = state.activeCard ?: return false
        if (card.item.id != itemId || card.firstFrameShownAtMs != null) return false
        val updated = card.copy(firstFrameShownAtMs = nowMs)
        publish(state.copy(activeCard = updated))
        onFirstFrameShownReceipt(updated.item)
        return true
    }

    /** Drops cards the hub no longer lists as pending, e.g. answered elsewhere while this socket was down. */
    @Synchronized
    fun reconcile(pendingIds: Set<String>, nowMs: Long): Int {
        val gone = state.pendingItems.filter { it.source == PopupSource.Interaction && it.id !in pendingIds }
        return gone.count { removeItem(it.id, PopupHideReason.Resolved, nowMs) }
    }

    /** One card that stands for the whole backlog collected while the headset was off. */
    @Synchronized
    fun showBacklogSummary(count: Int, nowMs: Long): PopupDecision {
        val _ = removeItem(BACKLOG_SUMMARY_ID, PopupHideReason.Resolved, nowMs)
        return enqueue(
            PopupItem(
                id = BACKLOG_SUMMARY_ID,
                source = PopupSource.Notify,
                kind = BACKLOG_SUMMARY_KIND,
                machineId = "",
                sessionId = "",
                title = count.toString(),
                body = "",
                priority = PopupPriority.Normal,
                placement = PopupPlacement.BelowGaze,
                timeoutMs = NORMAL_CARD_TIMEOUT_MS,
                createdAtMs = nowMs,
            ),
            nowMs,
            state.suppression,
        )
    }

    private fun repeatReceiptIfShown(itemId: String) {
        val card = state.activeCard ?: return
        if (card.item.id == itemId && card.firstFrameShownAtMs != null) onFirstFrameShownReceipt(card.item)
    }

    /** Gaze hover only highlights the card; it never triggers an action. */
    @Synchronized
    fun onGazeHover(itemId: String) {
        val exists = state.pendingItems.any { it.id == itemId }
        if (!exists) return
        if (state.highlightedItemId == itemId) return
        publish(state.copy(highlightedItemId = itemId))
    }

    @Synchronized
    fun onGazeLeave() {
        if (state.highlightedItemId == null) return
        publish(state.copy(highlightedItemId = null))
    }

    /** Records a Persona interaction so ordinary cards wait for the short cooldown before popping. */
    @Synchronized
    fun noteUserAction(nowMs: Long) {
        publish(state.copy(lastUserActionAtMs = nowMs))
    }

    @Synchronized
    fun updateSuppression(suppression: PopupSuppression, nowMs: Long) {
        if (state.suppression != suppression) publish(state.copy(suppression = suppression))
        if (suppression == PopupSuppression.None && state.activeCard == null) {
            showNextIfPossible(nowMs, suppression)
        }
    }

    /**
     * Enters or leaves the immersive state. With no visible anchor, queued/active cards degrade to notification/phone and
     * are kept for one supplementary popup; on exit only the single highest-priority unexpired card pops again and the
     * rest stay counted on the anchor.
     */
    @Synchronized
    fun setAnchorVisible(
        visible: Boolean,
        nowMs: Long,
        suppression: PopupSuppression = state.suppression,
    ): PopupCard? {
        if (!visible) {
            if (!state.anchorVisible && state.immersive) return null
            val active = state.activeCard
            val queued = state.queue
            val deferred = state.deferred + queued + listOfNotNull(active?.item)
            publish(
                state.copy(
                    anchorVisible = false,
                    immersive = true,
                    activeCard = null,
                    queue = emptyList(),
                    deferred = deferred,
                    suppression = suppression,
                    highlightedItemId = null,
                ),
            )
            if (active != null) {
                onCardHidden(active.item, PopupHideReason.AnchorInvisible)
                onDegrade(active.item, PopupDegradeReason.AnchorInvisible)
            }
            queued.forEach { onDegrade(it, PopupDegradeReason.AnchorInvisible) }
            return null
        }
        if (state.anchorVisible && !state.immersive) return state.activeCard
        val unexpired = state.deferred.filterNot { it.expiresAtMs != null && it.expiresAtMs <= nowMs }
        val chosen = pickHighestPriority(unexpired)
        val rest = unexpired.filterNot { it.id == chosen?.id }
        val nextQueue = if (chosen != null) state.queue + chosen else state.queue
        publish(
            state.copy(
                anchorVisible = true,
                immersive = false,
                deferred = emptyList(),
                hiddenPending = state.hiddenPending + rest,
                queue = nextQueue,
                suppression = suppression,
            ),
        )
        if (state.activeCard != null) return state.activeCard
        showNextIfPossible(nowMs, suppression)
        return state.activeCard
    }

    @Synchronized
    fun setImmersive(immersive: Boolean, nowMs: Long, suppression: PopupSuppression = state.suppression): PopupCard? =
        setAnchorVisible(!immersive, nowMs, suppression)

    /** Advances timers: expiry, first-frame deadline, retract timeouts, 20 s auto-reopen and deferred flush. */
    @Synchronized
    fun tick(nowMs: Long, suppression: PopupSuppression = state.suppression): PopupRouterState {
        val expiredIds = state.pendingItems
            .filter { it.expiresAtMs != null && it.expiresAtMs <= nowMs }
            .map { it.id }
            .toSet()
        if (expiredIds.isNotEmpty()) {
            val activeExpired = state.activeCard?.takeIf { it.item.id in expiredIds }
            publish(
                state.copy(
                    activeCard = if (activeExpired != null) null else state.activeCard,
                    queue = state.queue.filterNot { it.id in expiredIds },
                    deferred = state.deferred.filterNot { it.id in expiredIds },
                    hiddenPending = state.hiddenPending.filterNot { it.id in expiredIds },
                    highlightedItemId = state.highlightedItemId?.takeIf { it !in expiredIds },
                ),
            )
            if (activeExpired != null) onCardHidden(activeExpired.item, PopupHideReason.Resolved)
        }
        if (state.suppression != suppression) publish(state.copy(suppression = suppression))
        val card = state.activeCard
        if (card != null) {
            val shownAt = card.firstFrameShownAtMs
            if (shownAt == null) {
                if (nowMs - card.openedAtMs >= FIRST_FRAME_TIMEOUT_MS) {
                    degradeActive(PopupDegradeReason.FirstFrameTimeout, nowMs, suppression)
                }
            } else {
                val timeoutMs = card.item.timeoutMs
                when {
                    timeoutMs != null && nowMs - shownAt >= timeoutMs ->
                        hideActiveAfterTimeout(card.item, nowMs, suppression)
                    card.item.autoReopenEligible &&
                        card.autoReopenCount < MAX_AUTO_REOPEN &&
                        nowMs - shownAt >= URGENT_REOPEN_AFTER_MS ->
                        reopenActiveCard(card, nowMs, suppression, automatic = true)
                }
            }
        } else {
            showNextIfPossible(nowMs, suppression)
        }
        return state
    }

    /** "Bring it over" / user recall: close and reopen the active card in front of the user. */
    @Synchronized
    fun recallActiveCard(nowMs: Long, suppression: PopupSuppression = state.suppression): Boolean {
        val card = state.activeCard ?: return false
        reopenActiveCard(card, nowMs, suppression, automatic = false)
        return state.activeCard != null
    }

    /** Submits a card response. L2 approvals reject voice approvals without changing state or firing callbacks. */
    @Synchronized
    fun respond(
        response: PopupResponse,
        method: ConfirmationMethod,
        nowMs: Long,
        itemId: String? = null,
    ): PopupCommandResult {
        val card = state.activeCard ?: return PopupCommandResult.Rejected(PopupRejectionReason.NoActiveCard)
        if (itemId != null && card.item.id != itemId) {
            return PopupCommandResult.Rejected(PopupRejectionReason.ItemMismatch)
        }
        val item = card.item
        if (item.expiresAtMs != null && item.expiresAtMs <= nowMs) {
            removeItem(item.id, PopupHideReason.Resolved, nowMs)
            return PopupCommandResult.Rejected(PopupRejectionReason.Expired)
        }
        if (item.id in resolvedIds) return PopupCommandResult.Rejected(PopupRejectionReason.AlreadyResolved)
        if (!SpatialPopupConfirmationPolicy.allows(item, response, method)) {
            return PopupCommandResult.Rejected(PopupRejectionReason.L2RequiresPinch)
        }
        val next = state.copy(
            activeCard = null,
            queue = state.queue.filterNot { it.id == item.id },
            deferred = state.deferred.filterNot { it.id == item.id },
            hiddenPending = state.hiddenPending.filterNot { it.id == item.id },
            highlightedItemId = state.highlightedItemId?.takeIf { it != item.id },
        )
        resolvedIds.add(item.id)
        publish(next)
        onCardHidden(item, PopupHideReason.Responded)
        onResponded(item, response, method)
        showNextIfPossible(nowMs, state.suppression)
        return PopupCommandResult.Executed(item, response, method)
    }

    /**
     * Voice handling for the single active card. Exact whole-sentence tokens only (never substring matching), negation
     * checked first, and no card means a rejection rather than guessing.
     */
    @Synchronized
    fun handleVoiceCommand(text: String, nowMs: Long): PopupCommandResult {
        if (state.activeCard == null) return PopupCommandResult.Rejected(PopupRejectionReason.NoActiveCard)
        return when (parsePopupVoiceCommand(text)) {
            PopupVoiceCommand.Approve -> respond(PopupResponse.Approve, ConfirmationMethod.Voice, nowMs)
            PopupVoiceCommand.Deny -> respond(PopupResponse.Deny, ConfirmationMethod.Voice, nowMs)
            PopupVoiceCommand.Dismiss -> respond(PopupResponse.Dismiss, ConfirmationMethod.Voice, nowMs)
            PopupVoiceCommand.Unrecognized -> PopupCommandResult.Unrecognized
        }
    }

    private fun enqueue(item: PopupItem, nowMs: Long, suppression: PopupSuppression): PopupDecision {
        if (item.expiresAtMs != null && item.expiresAtMs <= nowMs) return PopupDecision.Ignored("expired")
        if (state.pendingItems.any { it.id == item.id }) return PopupDecision.Duplicate(item.id)
        resolvedIds.remove(item.id)
        if (!state.anchorVisible || state.immersive) {
            publish(state.copy(deferred = state.deferred + item, suppression = suppression))
            onDegrade(item, PopupDegradeReason.AnchorInvisible)
            return PopupDecision.Degraded(item, PopupDegradeReason.AnchorInvisible)
        }
        val suppressReason = effectiveSuppression(suppression, nowMs)
        if (suppressReason != null) {
            publish(state.copy(deferred = state.deferred + item, suppression = suppression))
            return PopupDecision.Suppressed(item, suppressReason)
        }
        publish(state.copy(queue = state.queue + item, suppression = suppression))
        val card = showNextIfPossible(nowMs, suppression)
        return when {
            card?.item?.id == item.id -> PopupDecision.Shown(card)
            state.queue.any { it.id == item.id } -> PopupDecision.Queued(item)
            else -> PopupDecision.Degraded(item, PopupDegradeReason.OpenFailed)
        }
    }

    private fun replacePending(id: String, replacement: PopupItem) {
        val active = state.activeCard
        val next = state.copy(
            activeCard = if (active?.item?.id == id) active.copy(item = replacement) else active,
            queue = state.queue.map { if (it.id == id) replacement else it },
            deferred = state.deferred.map { if (it.id == id) replacement else it },
            hiddenPending = state.hiddenPending.map { if (it.id == id) replacement else it },
        )
        publish(next)
    }

    private fun removeItem(id: String, hideReason: PopupHideReason, nowMs: Long): Boolean {
        val active = state.activeCard
        val activeMatches = active?.item?.id == id
        val present = activeMatches ||
            state.queue.any { it.id == id } ||
            state.deferred.any { it.id == id } ||
            state.hiddenPending.any { it.id == id }
        if (!present) return false
        resolvedIds.add(id)
        val next = state.copy(
            activeCard = if (activeMatches) null else active,
            queue = state.queue.filterNot { it.id == id },
            deferred = state.deferred.filterNot { it.id == id },
            hiddenPending = state.hiddenPending.filterNot { it.id == id },
            highlightedItemId = state.highlightedItemId?.takeIf { it != id },
        )
        publish(next)
        if (active != null && activeMatches) {
            onCardHidden(active.item, hideReason)
            showNextIfPossible(nowMs, state.suppression)
        }
        return true
    }

    private fun showNextIfPossible(nowMs: Long, suppression: PopupSuppression): PopupCard? {
        if (state.activeCard != null) return null
        if (!state.anchorVisible || state.immersive) return null
        if (effectiveSuppression(suppression, nowMs) != null) return null
        var candidate = pickHighestPriority(state.queue)
        if (candidate == null) {
            val deferred = state.deferred.filterNot { it.expiresAtMs != null && it.expiresAtMs <= nowMs }
            if (deferred != state.deferred) publish(state.copy(deferred = deferred))
            candidate = pickHighestPriority(deferred)
            if (candidate == null) return null
            publish(
                state.copy(
                    deferred = state.deferred.filterNot { it.id == candidate.id },
                    queue = state.queue + candidate,
                ),
            )
        }
        val chosen: PopupItem = candidate
        val remaining = state.queue.filterNot { it.id == chosen.id }
        publish(state.copy(queue = remaining))
        if (chosen.expiresAtMs != null && chosen.expiresAtMs <= nowMs) {
            return showNextIfPossible(nowMs, suppression)
        }
        return openCard(chosen, nowMs, suppression)
    }

    private fun openCard(item: PopupItem, nowMs: Long, suppression: PopupSuppression): PopupCard? {
        val opened = try {
            openWindow(item)
        } catch (_: RuntimeException) {
            false
        }
        if (!opened) {
            publish(state.copy(activeCard = null, hiddenPending = state.hiddenPending + item))
            onDegrade(item, PopupDegradeReason.OpenFailed)
            return null
        }
        val card = PopupCard(item = item, openedAtMs = nowMs)
        publish(state.copy(activeCard = card, suppression = suppression))
        onCardShown(card)
        return card
    }

    private fun hideActiveAfterTimeout(item: PopupItem, nowMs: Long, suppression: PopupSuppression) {
        val card = state.activeCard ?: return
        publish(
            state.copy(
                activeCard = null,
                hiddenPending = state.hiddenPending + card.item,
                highlightedItemId = state.highlightedItemId?.takeIf { it != item.id },
            ),
        )
        onCardHidden(card.item, PopupHideReason.Timeout)
        showNextIfPossible(nowMs, suppression)
    }

    private fun degradeActive(reason: PopupDegradeReason, nowMs: Long, suppression: PopupSuppression) {
        val card = state.activeCard ?: return
        publish(
            state.copy(
                activeCard = null,
                hiddenPending = state.hiddenPending + card.item,
                highlightedItemId = state.highlightedItemId?.takeIf { it != card.item.id },
            ),
        )
        onCardHidden(card.item, PopupHideReason.Dismissed)
        onDegrade(card.item, reason)
        showNextIfPossible(nowMs, suppression)
    }

    private fun reopenActiveCard(
        card: PopupCard,
        nowMs: Long,
        suppression: PopupSuppression,
        automatic: Boolean,
    ) {
        val nextCount = if (automatic) card.autoReopenCount + 1 else card.autoReopenCount
        onCardHidden(card.item, PopupHideReason.Reopened)
        val opened = try {
            openWindow(card.item)
        } catch (_: RuntimeException) {
            false
        }
        if (!opened) {
            publish(state.copy(activeCard = null, hiddenPending = state.hiddenPending + card.item))
            onDegrade(card.item, PopupDegradeReason.OpenFailed)
            showNextIfPossible(nowMs, suppression)
            return
        }
        val reopened = PopupCard(item = card.item, openedAtMs = nowMs, autoReopenCount = nextCount)
        publish(state.copy(activeCard = reopened, suppression = suppression))
        onCardShown(reopened)
    }

    private fun effectiveSuppression(suppression: PopupSuppression, nowMs: Long): PopupSuppressReason? = when {
        suppression == PopupSuppression.QuietHours -> PopupSuppressReason.QuietHours
        suppression == PopupSuppression.LowDistraction -> PopupSuppressReason.LowDistraction
        state.lastUserActionAtMs?.let { nowMs - it < RECENT_USER_ACTION_MS } == true -> PopupSuppressReason.RecentUserAction
        else -> null
    }

    private fun pickHighestPriority(items: List<PopupItem>): PopupItem? =
        items.minWithOrNull(
            compareBy<PopupItem>(
                { if (it.priority == PopupPriority.Urgent) 0 else 1 },
                { if (it.priority == PopupPriority.Urgent && it.timeoutMs == null) 0 else 1 },
                { it.createdAtMs },
                { it.id },
            ),
        )

    private fun nextSyntheticId(prefix: String): String {
        syntheticSeq += 1L
        return "$prefix-local-$syntheticSeq"
    }

    private fun publish(next: PopupRouterState) {
        if (next == state) return
        state = next
        onStateChanged(next)
    }

    companion object {
        const val NORMAL_CARD_TIMEOUT_MS = 12_000L
        const val URGENT_ALERT_TIMEOUT_MS = 8_000L
        const val FIRST_FRAME_TIMEOUT_MS = 1_000L
        const val URGENT_REOPEN_AFTER_MS = 20_000L
        const val MAX_AUTO_REOPEN = 1
        const val RECENT_USER_ACTION_MS = 5_000L
        /** The hub's card id for a to-do decision (`assistantwire.TodoAskCardID`); receipts must name it. */
        const val TODO_ASK_CARD_PREFIX = "todo-ask:"
        const val BACKLOG_SUMMARY_ID = "resident-backlog-summary"
        const val BACKLOG_SUMMARY_KIND = "backlog_summary"

        private val APPROVE_PHRASES = setOf(
            "同意", "允许", "批准", "确认", "确认同意", "可以", "好", "好的", "approve", "allow", "yes", "ok", // i18n-ignore: on-device popup voice command tokens
        )
        private val DENY_PHRASES = setOf(
            "不同意", "不允许", "先别允许", "先别同意", "不要", "拒绝", "不行", "deny", "reject", "no", // i18n-ignore: on-device popup voice command tokens
            "don't allow", "dont allow",
        )
        private val DISMISS_PHRASES = setOf("跳过", "先不管", "关闭", "dismiss", "skip", "close") // i18n-ignore: on-device popup voice command tokens

        /** Exact whole-sentence voice token; negation is checked before approval and there is no substring matching. */
        fun parsePopupVoiceCommand(text: String): PopupVoiceCommand {
            val normalized = text.trim().lowercase(Locale.ROOT).trimEnd('。', '.', '！', '!', '，', ',') // i18n-ignore: CJK/ASCII punctuation trimming for voice input
            if (normalized.isEmpty()) return PopupVoiceCommand.Unrecognized
            return when {
                normalized in DENY_PHRASES -> PopupVoiceCommand.Deny
                normalized in APPROVE_PHRASES -> PopupVoiceCommand.Approve
                normalized in DISMISS_PHRASES -> PopupVoiceCommand.Dismiss
                else -> PopupVoiceCommand.Unrecognized
            }
        }
    }
}

/**
 * Projects an actionable hub interaction into a resident card item, or null when the interaction is a display mirror or
 * supervisor-held copy. Secret (password / sign-in) cards never carry their title or body.
 */
internal fun popupItemFromInteraction(interaction: Interaction, nowMs: Long): PopupItem? {
    if (interaction.isDisplayMirror || interaction.isSupervisorHeld) return null
    val secret = interaction.secret == true ||
        interaction.isSecretRun ||
        interaction.isSecretHandoff ||
        (interaction.fields?.any { it.secret } == true)
    val l2 = isL2Interaction(interaction)
    val kind = interaction.kind.ifBlank { "unknown" }
    val priority: PopupPriority
    val placement: PopupPlacement
    val timeoutMs: Long?
    when {
        secret -> {
            priority = PopupPriority.Normal
            placement = PopupPlacement.AnchorSide
            timeoutMs = null
        }
        l2 || kind == "plan" -> {
            priority = PopupPriority.Urgent
            placement = PopupPlacement.BelowGaze
            timeoutMs = null
        }
        else -> {
            priority = PopupPriority.Normal
            placement = PopupPlacement.AnchorSide
            timeoutMs = SpatialPopupCardRouter.NORMAL_CARD_TIMEOUT_MS
        }
    }
    val title = if (secret) {
        "Action on computer"
    } else {
        interaction.taskTitle
            ?: interaction.sessionTitle
            ?: interaction.toolTitle
            ?: interaction.summary
            ?: kind
    }
    val body = if (secret) "" else interaction.summary.orEmpty()
    return PopupItem(
        id = interaction.id,
        source = PopupSource.Interaction,
        kind = kind,
        machineId = interaction.machineId,
        sessionId = interaction.sessionId,
        title = title,
        body = body,
        priority = priority,
        placement = placement,
        timeoutMs = timeoutMs,
        expiresAtMs = parseTime(interaction.expiresAt)?.toEpochMilli(),
        l2 = l2,
        secret = secret,
        blocking = priority == PopupPriority.Urgent && timeoutMs == null,
        createdAtMs = parseTime(interaction.createdAt)?.toEpochMilli() ?: nowMs,
        createdAt = interaction.createdAt?.takeIf(String::isNotBlank),
        approvable = kind == "permission" && !secret &&
            interaction.editableText.isNullOrEmpty() && interaction.senderOptions.isNullOrEmpty(),
    )
}

/**
 * Whether [interaction] may only be approved with a pinch. This mirrors the hub's `voiceInteractionIsL2`
 * (`server/internal/hub/headset_presence.go`) so both gates refuse the same cards: every permission, plan and screen
 * card, anything outward, secret or irreversible, and any decision class this build does not know.
 */
internal fun isL2Interaction(interaction: Interaction): Boolean {
    if (interaction.kind in L2_KINDS) return true
    if (interaction.outwardWrite == true || interaction.secret == true || interaction.ownerProposal == true) return true
    if (interaction.isSecretRun || interaction.isSecretHandoff) return true
    if (interaction.reversible == false) return true
    if (!interaction.editableText.isNullOrEmpty() || !interaction.senderOptions.isNullOrEmpty()) return true
    val decisionClass = interaction.decisionClass
    if (!decisionClass.isNullOrEmpty() && decisionClass !in LOCAL_DECISION_CLASSES) return true
    return interaction.toolName?.lowercase(Locale.ROOT) in GESTURE_ONLY_TOOLS
}

private val L2_KINDS = setOf("permission", "plan", "screen")
private val LOCAL_DECISION_CLASSES = setOf("direction", "owner_knows")
private val GESTURE_ONLY_TOOLS =
    setOf("secret_run", "secret_handoff", "command_input", "secret_store", "personal_unlock", "auth_relay", "ui_confirm")
